// Package imap is LowMail's IMAP client: sign-in, capabilities, the selected
// folder, what the engine does with folders and messages, and a small pool
// of connections, so the list, the reading pane and background work do not
// wait on each other.
//
// It speaks IMAP4rev1 (RFC 3501) and uses, when the server has them,
// LITERAL+, IDLE, UIDPLUS, MOVE, SORT, THREAD, CONDSTORE and QRESYNC, QUOTA,
// SPECIAL-USE and LIST-STATUS. A server is not trusted: what it sends is
// bounded in size and depth, and an answer that makes no sense ends the
// connection.
package imap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

const (
	// CommandTimeout is how long an operation may take before the
	// connection is considered dead. A command gets as long when its
	// context has no deadline.
	CommandTimeout = 120 * time.Second
	// logoutTimeout is how long a goodbye may take.
	logoutTimeout = 3 * time.Second
	// chunkSize is the most UIDs per command, to keep command lines
	// reasonable.
	chunkSize = 500
)

// Caps are the capabilities of a server.
type Caps struct{ names map[string]bool }

func newCaps(names []string) Caps {
	c := Caps{make(map[string]bool, len(names))}
	for _, name := range names {
		c.names[name] = true
	}
	return c
}

// Has reports whether the server has a capability, written in any case. A
// SASL mechanism is AUTH=PLAIN.
func (c Caps) Has(name string) bool { return c.names[upperASCII(name)] }

// List is all of them in upper case, sorted.
func (c Caps) List() []string {
	out := make([]string, 0, len(c.names))
	for name := range c.names {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// Conn is one signed-in connection. Use it from one goroutine at a time.
//
// A command that is interrupted by its context, or that the connection
// fails, closes the connection, since the rest of its answer could still
// arrive: every later command fails and the pool does not keep it.
type Conn struct {
	sock net.Conn
	in   *reader
	// tags counts the commands.
	tags int
	caps Caps
	// selected is nil when no folder is.
	selected *Selected
	// news counts the times messages came to or went from the selected folder.
	news int
	// verdicts are shared by the account's connections.
	verdicts *verdicts
	// condStore: SELECT reports HIGHESTMODSEQ and FETCH takes CHANGEDSINCE
	// (RFC 7162).
	condStore bool
	// qResync: SELECT takes the QRESYNC parameter and removals come as
	// VANISHED instead of EXPUNGE.
	qResync bool
	closed  bool
	// bye is the server's goodbye, if it said one.
	bye string
	// lastUsed is when the pool got it back.
	lastUsed time.Time
}

func newConn(sock net.Conn) *Conn {
	return &Conn{sock: sock, in: newReader(sock), verdicts: &verdicts{}}
}

// Caps are the capabilities the server announced after sign-in.
func (c *Conn) Caps() Caps { return c.caps }

// CondStore reports that the connection tells mod-sequences: Selected has
// HighestModSeq and ChangedSince works.
func (c *Conn) CondStore() bool { return c.condStore }

// QResync reports that SelectQResync works and that ChangedSince tells the
// messages removed.
func (c *Conn) QResync() bool { return c.qResync }

// Close closes the connection without a goodbye.
func (c *Conn) Close() {
	if !c.closed {
		c.closed = true
		c.sock.Close()
	}
}

// Logout says goodbye, which takes at most three seconds, and closes the
// connection. It has no context because it is what is left to do when the
// one of the work has ended.
func (c *Conn) Logout() {
	if !c.closed {
		ctx, cancel := context.WithTimeout(context.Background(), logoutTimeout)
		defer cancel()
		_, _ = c.exec(ctx, "LOGOUT", nil)
	}
	c.Close()
}

// Noop lets the server tell what changed. Only a lost connection is an
// error.
func (c *Conn) Noop(ctx context.Context) error {
	_, err := c.exec(ctx, "NOOP", nil)
	return err
}

// exec runs a command: it hands each response that comes before the
// command's end to each (which may be nil) and returns the end, which can be
// a refusal.
func (c *Conn) exec(ctx context.Context, command string, each func(response)) (*statusData, error) {
	if err := checkCommand(command); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, apperr.From(err)
	}
	defer c.limit(ctx)()
	tag, err := c.send(ctx, command)
	if err != nil {
		return nil, err
	}
	return c.finish(ctx, tag, each)
}

// run is exec for commands that must succeed. each gets the tagged OK too,
// after the rest: it may carry a code.
func (c *Conn) run(ctx context.Context, command string, each func(response)) error {
	done, err := c.exec(ctx, command, each)
	if err != nil {
		return err
	}
	if done.word != "ok" {
		return refused(done)
	}
	if each != nil {
		each(done)
	}
	return nil
}

func refused(done *statusData) error {
	return apperr.NewServer("The server refused the operation.").WithDetail(done.text)
}

func rejected(done *statusData) error {
	return apperr.NewServer("The server rejected the command.").WithDetail(done.text)
}

// limit bounds the reads and writes that follow by ctx, or by CommandTimeout
// when it has no deadline, until the function returned is called. The end of
// ctx interrupts them at once.
func (c *Conn) limit(ctx context.Context) (release func()) {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(CommandTimeout)
	}
	_ = c.sock.SetDeadline(deadline)
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = c.sock.SetDeadline(longAgo)
		close(interrupted)
	})
	return func() {
		// Wait for an interruption under way, or it could hit the next
		// command.
		if !stop() {
			<-interrupted
		}
	}
}

var longAgo = time.Unix(1, 0)

// send writes a command under a new tag, which it returns.
func (c *Conn) send(ctx context.Context, command string) (string, error) {
	c.tags++
	tag := fmt.Sprintf("A%04d", c.tags)
	return tag, c.write(ctx, []byte(tag+" "+command+"\r\n"))
}

func (c *Conn) write(ctx context.Context, b []byte) error {
	if _, err := c.sock.Write(b); err != nil {
		return c.fail(ctx, err)
	}
	return nil
}

// receive is the next response; nil for a line that is none. What it says
// about the number of messages in the selected folder is kept.
func (c *Conn) receive() (response, error) {
	line, err := c.in.next()
	if err != nil {
		return nil, err
	}
	r, err := parseResponse(line)
	if err != nil {
		return nil, err
	}
	if d, ok := r.(*statusData); ok && d.word == "bye" {
		c.bye = d.text
	}
	if c.selected != nil && c.selected.track(r) {
		c.news++
	}
	return r, nil
}

// next is receive for when a response must come.
func (c *Conn) next(ctx context.Context) (response, error) {
	r, err := c.receive()
	if err != nil {
		return nil, c.fail(ctx, err)
	}
	return r, nil
}

// finish reads up to the end of the command with this tag. Ends of others
// are skipped: they can only be left over.
func (c *Conn) finish(ctx context.Context, tag string, each func(response)) (*statusData, error) {
	for {
		r, err := c.next(ctx)
		if err != nil {
			return nil, err
		}
		if d, ok := r.(*statusData); ok {
			if d.tag == tag {
				return d, nil
			}
			if d.tag != "*" {
				continue
			}
		}
		if each != nil && r != nil {
			each(r)
		}
	}
}

// fail closes the connection after a read or write that failed and says why
// it did.
func (c *Conn) fail(ctx context.Context, err error) error {
	c.Close()
	var malformed syntaxError
	switch {
	case ctx.Err() != nil:
		return apperr.From(ctx.Err())
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return apperr.New(apperr.Network, "The server closed the connection.").WithDetail(c.bye)
	case errors.As(err, &malformed):
		return apperr.New(apperr.Network, "Unexpected answer from the server.").WithDetail(err.Error())
	}
	e := apperr.From(err)
	if !e.IsConnection() {
		e = apperr.New(apperr.Network, "Connection to the server failed.").WithDetail(err.Error())
	}
	return e
}

// checkCommand refuses a command with a line break outside a literal: a name
// or a word that came from outside could otherwise add a command of its own.
func checkCommand(command string) error {
	quoted := false
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case c == '"':
			quoted = !quoted
		case c == '\\' && quoted && i+1 < len(command) && !isLineBreak(command[i+1]):
			i++
		case c == '\r' && !quoted:
			size, ok := inlineLiteral(command, i)
			if !ok {
				return invalidCharacter(c)
			}
			i += 1 + size
		case isLineBreak(c):
			return invalidCharacter(c)
		}
	}
	return nil
}

// inlineLiteral is the size of the literal ({5+}) after the line break at i,
// when there is one.
func inlineLiteral(command string, i int) (int, bool) {
	before, after := command[:i], command[i:]
	if !strings.HasSuffix(before, "+}") || !strings.HasPrefix(after, "\r\n") {
		return 0, false
	}
	size, ok := announcedLiteral([]byte(before))
	if !ok || size > uint64(len(after)-2) {
		return 0, false
	}
	return int(size), true
}

func isLineBreak(c byte) bool { return c == '\r' || c == '\n' || c == 0 }

func invalidCharacter(c byte) error {
	return apperr.NewInvalid("Invalid characters in the request.").
		WithDetail("invalid character in input: " + strconv.QuoteRune(rune(c)))
}

// Quote writes a string as an IMAP quoted string. Folder names are 7-bit
// (modified UTF-7), so it always works for them.
func Quote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

// uidSet writes UIDs as a compact sequence set: 1:4,7,9:12.
func uidSet(uids []uint32) string {
	sorted := slices.Compact(slices.Sorted(slices.Values(uids)))
	var out strings.Builder
	for i := 0; i < len(sorted); {
		end := i
		for end+1 < len(sorted) && sorted[end+1] == sorted[end]+1 {
			end++
		}
		if i > 0 {
			out.WriteByte(',')
		}
		fmt.Fprint(&out, sorted[i])
		if end > i {
			fmt.Fprintf(&out, ":%d", sorted[end])
		}
		i = end + 1
	}
	return out.String()
}

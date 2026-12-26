package smtp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

// How long the server may take (RFC 5321, section 4.5.3.2, asks for these
// minimums where somebody is not waiting for the answer).
const (
	replyTimeout = 60 * time.Second
	// envelopeTimeout is for each command of a mail transaction: servers
	// look up senders and recipients.
	envelopeTimeout = 5 * time.Minute
	// writeTimeout is for each piece of the message.
	writeTimeout = 3 * time.Minute
	// deliveryTimeout is for the answer to the whole message, which many
	// servers scan first. Giving up early means sending it twice.
	deliveryTimeout = 10 * time.Minute
	quitTimeout     = 5 * time.Second
)

const (
	maxLine  = 16 << 10
	maxReply = 100_000
)

// client is one connection to a submission server.
type client struct {
	ctx    context.Context
	conn   net.Conn
	r      *bufio.Reader
	detach func() bool // stops following ctx
	// broken: the connection failed or is in the middle of something, so
	// not even QUIT can go.
	broken bool
	offers offers
}

// newClient takes over conn. When ctx ends, what is waiting fails.
func newClient(ctx context.Context, conn net.Conn) *client {
	c := &client{ctx: ctx}
	c.use(conn)
	return c
}

func (c *client) use(conn net.Conn) {
	if c.detach != nil {
		c.detach()
	}
	c.conn, c.r = conn, bufio.NewReaderSize(conn, maxLine)
	c.detach = context.AfterFunc(c.ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })
}

// allow gives what comes next some time.
func (c *client) allow(d time.Duration) {
	c.conn.SetDeadline(time.Now().Add(d))
	if c.ctx.Err() != nil { // it may have ended just before
		c.conn.SetDeadline(time.Unix(1, 0))
	}
}

// close ends the session politely when it can.
func (c *client) close() {
	if !c.broken && c.ctx.Err() == nil {
		c.allow(quitTimeout)
		if c.write("QUIT\r\n") == nil {
			c.readReply()
		}
	}
	c.detach()
	c.conn.Close()
}

// offers are the extensions of the server that LowMail uses.
type offers struct {
	startTLS, eightBit, utf8 bool
	mechanisms               []string
}

func (o *offers) mechanism(name string) bool { return slices.Contains(o.mechanisms, name) }

func readOffers(r reply) (o offers) {
	for _, line := range r.lines[1:] {
		words := strings.Fields(upperASCII(line))
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "STARTTLS":
			o.startTLS = true
		case "8BITMIME":
			o.eightBit = true
		case "SMTPUTF8":
			o.utf8 = true
		case "AUTH":
			o.mechanisms = append(o.mechanisms, words[1:]...)
		}
	}
	return o
}

func upperASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if 'a' <= r && r <= 'z' {
			r -= 'a' - 'A'
		}
		return r
	}, s)
}

// greet reads the server's greeting and says hello.
func (c *client) greet() error {
	c.allow(replyTimeout)
	if _, err := c.expect(2); err != nil {
		return err
	}
	return c.hello()
}

func (c *client) hello() error {
	r, err := c.command("EHLO " + helloName())
	if err != nil {
		return err
	}
	c.offers = readOffers(r)
	return nil
}

// helloName is this computer's name, or the loopback address when it is not
// one that can be sent (RFC 5321, section 4.1.4).
func helloName() string {
	name, err := os.Hostname()
	if err != nil || name == "" || strings.ContainsFunc(name, func(r rune) bool {
		return !(r == '-' || r == '.' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) {
		return "[127.0.0.1]"
	}
	return name
}

func (c *client) startTLS(ep *model.Endpoint) error {
	if !c.offers.startTLS {
		return errNoStartTLS
	}
	if _, err := c.command("STARTTLS"); err != nil {
		return err
	}
	// What came in clear after the reply is not the server's word: somebody
	// on the way put it there to be taken for part of the secure session.
	if c.r.Buffered() > 0 {
		c.broken = true
		return apperr.New(apperr.TLS, "Secure connection to the outgoing server failed.").WithDetail("data after STARTTLS")
	}
	conn, err := secure(c.ctx, c.conn, ep)
	if err != nil {
		c.broken = true
		return err
	}
	c.use(conn)
	return c.hello()
}

// secure is netx.Upgrade with the outgoing server's name on its failures.
func secure(ctx context.Context, conn net.Conn, ep *model.Endpoint) (net.Conn, error) {
	conn, err := netx.Upgrade(ctx, conn, ep.Host, ep.AcceptInvalidCerts)
	if e := apperr.From(err); err != nil && e.Kind == apperr.TLS {
		detail := e.Detail
		if detail == "" {
			detail = e.Message
		}
		return nil, apperr.New(apperr.TLS, "Secure connection to the outgoing server failed.").WithDetail("Connection error: " + detail)
	}
	return conn, err
}

// command sends a line and reads the reply. A refusal is an error.
func (c *client) command(line string) (reply, error) {
	limit := replyTimeout
	if strings.HasPrefix(line, "MAIL ") || strings.HasPrefix(line, "RCPT ") {
		limit = envelopeTimeout
	}
	c.allow(limit)
	if err := c.write(line + "\r\n"); err != nil {
		return reply{}, err
	}
	return c.expect(2, 3)
}

// data sends the message itself. From its last dot on, only a refusal says
// that the server did not take it.
func (c *client) data(raw []byte) error {
	c.allow(envelopeTimeout)
	if err := c.write("DATA\r\n"); err != nil {
		return err
	}
	// Any other answer means that the server is still reading commands, and
	// the message is not to be taken for them.
	if _, err := c.expect(3); err != nil {
		return err
	}
	if err := writeMessage(messageWriter{c}, raw); err != nil {
		return err
	}
	c.allow(deliveryTimeout)
	_, err := c.expect(2)
	if _, refused := errors.AsType[*refusal](err); err != nil && !refused {
		return unanswered{err}
	}
	return err
}

// messageWriter gives each piece of the message its own time, so a slow line
// is no reason to give up.
type messageWriter struct{ c *client }

func (w messageWriter) Write(b []byte) (int, error) {
	for piece := range slices.Chunk(b, 32<<10) {
		w.c.allow(writeTimeout)
		if err := w.c.write(piece); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

func (c *client) write[T string | []byte](b T) error {
	if _, err := c.conn.Write([]byte(b)); err != nil {
		return c.failed(err)
	}
	return nil
}

func (c *client) failed(err error) error {
	c.broken = true
	return fmt.Errorf("network error: %w", err)
}

// reply is what the server answers to a command.
type reply struct {
	code  int
	lines []string
}

// expect reads a reply whose code begins with one of digits.
func (c *client) expect(digits ...int) (reply, error) {
	r, err := c.readReply()
	switch {
	case err != nil:
		return reply{}, err
	case r.code >= 400:
		return reply{}, &refusal{code: r.code, text: r.text()}
	case !slices.Contains(digits, r.code/100):
		c.broken = true
		return reply{}, fmt.Errorf("response error: unexpected reply %d: %s", r.code, r.text())
	}
	return r, nil
}

func (c *client) readReply() (reply, error) {
	var r reply
	size := 0
	for {
		line, err := c.r.ReadSlice('\n')
		if size += len(line); errors.Is(err, bufio.ErrBufferFull) || size > maxReply {
			return r, c.badReply("SMTP response too large")
		}
		if err != nil {
			if err == io.EOF {
				return r, c.badReply("incomplete response")
			}
			return r, c.failed(err)
		}
		text := strings.TrimRight(strings.ToValidUTF8(string(line), "\uFFFD"), "\r\n")
		code, last, ok := cutCode(&text)
		if !ok || len(r.lines) > 0 && code != r.code {
			return r, c.badReply("invalid response")
		}
		r.code, r.lines = code, append(r.lines, text)
		if last {
			return r, nil
		}
	}
}

// cutCode takes the code and what follows it off a line of a reply; last
// says that no other line follows.
func cutCode(line *string) (code int, last, ok bool) {
	s := *line
	if len(s) < 3 {
		return 0, false, false
	}
	for _, c := range []byte(s[:3]) {
		if c < '0' || c > '9' {
			return 0, false, false
		}
		code = code*10 + int(c-'0')
	}
	if code < 200 || code > 599 {
		return 0, false, false
	}
	if *line = s[3:]; *line == "" {
		return code, true, true
	}
	*line = s[4:]
	return code, s[3] == ' ', s[3] == ' ' || s[3] == '-'
}

func (c *client) badReply(why string) error {
	c.broken = true
	return errors.New("response error: " + why)
}

// text is the reply on one line. Servers begin every line of a long refusal
// with the same enhanced status code (RFC 2034); it stays on the first only.
func (r reply) text() string {
	lines := slices.Clone(r.lines)
	if words := strings.Fields(lines[0]); len(words) > 0 && isEnhanced(words[0], r.code/100) {
		for i, line := range lines[1:] {
			if rest, ok := strings.CutPrefix(line, words[0]+" "); ok {
				lines[i+1] = strings.TrimLeft(rest, " \t")
			}
		}
	}
	return strings.Join(lines, " ")
}

// isEnhanced reports a status code like 5.7.25, of the class of the reply.
func isEnhanced(s string, class int) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 || parts[0] != fmt.Sprint(class) {
		return false
	}
	for _, p := range parts[1:] {
		if len(p) < 1 || len(p) > 3 || strings.Trim(p, "0123456789") != "" {
			return false
		}
	}
	return true
}

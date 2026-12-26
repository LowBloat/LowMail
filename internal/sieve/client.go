package sieve

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/oauth"
)

// ScriptName is the script LowMail writes. It leaves the others alone.
const ScriptName = "lowmail"

const (
	// replyTimeout is how long the server may take for each answer.
	replyTimeout = 60 * time.Second
	closeTimeout = 5 * time.Second
	// maxAnswer bounds the answer to one command: servers take scripts of
	// a megabyte or so.
	maxAnswer = 16 << 20
)

// Load reads the filters, and the active script when LowMail did not write
// it.
func Load(ctx context.Context, account *model.AccountConfig, credentials oauth.Credentials) (*State, error) {
	c, err := connect(ctx, account, credentials)
	if err != nil {
		return nil, err
	}
	defer c.close()
	scripts, err := c.list()
	if err != nil {
		return nil, err
	}
	state := &State{Filters: NoFilters(), Extensions: c.extensions}
	if slices.ContainsFunc(scripts, func(s script) bool { return s.name == ScriptName }) {
		text, err := c.get(ScriptName)
		if err != nil {
			return nil, err
		}
		if f, ok := ParseMeta(text); ok {
			state.Filters = f
		}
	}
	if i := slices.IndexFunc(scripts, func(s script) bool { return s.active }); i >= 0 && scripts[i].name != ScriptName {
		state.ForeignScript = &scripts[i].name
		if text, err := c.get(scripts[i].name); err == nil {
			state.ForeignContent = &text
		}
	}
	return state, nil
}

// Save writes and activates LowMail's script.
func Save(ctx context.Context, account *model.AccountConfig, credentials oauth.Credentials, filters *Filters) error {
	text, err := Generate(filters)
	if err != nil {
		return err
	}
	c, err := connect(ctx, account, credentials)
	if err != nil {
		return err
	}
	defer c.close()
	if err := c.put(ScriptName, text); err != nil {
		return err
	}
	return c.activate(ScriptName)
}

// client is a signed-in ManageSieve connection.
type client struct {
	ctx        context.Context
	conn       net.Conn
	r          *bufio.Reader
	detach     func() bool // stops following ctx
	budget     int         // bytes left of maxAnswer
	extensions []string
	mechanisms []string
}

func connect(ctx context.Context, account *model.AccountConfig, credentials oauth.Credentials) (*client, error) {
	if account.Sieve == nil {
		return nil, apperr.NewUnsupported("Filters are not available for this account.")
	}
	return oauth.SignIn(ctx, credentials, func(ctx context.Context, secret oauth.Secret) (*client, error) {
		return open(ctx, account.Sieve, account.Username, secret)
	})
}

func open(ctx context.Context, ep *model.Endpoint, user string, secret oauth.Secret) (*client, error) {
	conn, err := netx.ConnectTCP(ctx, ep.Host, ep.Port)
	if err != nil {
		return nil, err
	}
	if ep.Security == model.SecurityTLS {
		if conn, err = netx.Upgrade(ctx, conn, ep.Host, ep.AcceptInvalidCerts); err != nil {
			return nil, err
		}
	}
	c := &client{ctx: ctx}
	c.use(conn)
	if err := c.start(ep, user, secret); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

// use takes over conn. When ctx ends, what is waiting fails.
func (c *client) use(conn net.Conn) {
	if c.detach != nil {
		c.detach()
	}
	c.conn, c.r, c.budget = conn, bufio.NewReader(conn), maxAnswer
	c.detach = context.AfterFunc(c.ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })
}

// close says goodbye without waiting for the answer.
func (c *client) close() {
	c.allow(closeTimeout)
	io.WriteString(c.conn, "LOGOUT\r\n")
	c.detach()
	c.conn.Close()
}

// start gets the connection from the server's greeting to signed in.
func (c *client) start(ep *model.Endpoint, user string, secret oauth.Secret) error {
	if err := c.readCapabilities(); err != nil {
		return err
	}
	if ep.Security == model.SecurityStartTLS {
		if _, err := c.command("STARTTLS"); err != nil {
			return err
		}
		// What came in clear after the answer is dropped with c.r.
		conn, err := netx.Upgrade(c.ctx, c.conn, ep.Host, ep.AcceptInvalidCerts)
		if err != nil {
			return err
		}
		c.use(conn)
		// The server sends its capabilities again.
		if err := c.readCapabilities(); err != nil {
			return err
		}
	}
	if secret.Bearer {
		return c.authToken(ep, user, secret.Value)
	}
	auth := base64.StdEncoding.EncodeToString([]byte("\x00" + user + "\x00" + secret.Value))
	_, err := c.command(`AUTHENTICATE "PLAIN" "` + auth + `"`)
	if err != nil && apperr.Is(err, apperr.Server) {
		return apperr.New(apperr.Auth, "The filter server rejected the sign-in.").WithDetail(apperr.From(err).Detail)
	}
	return err
}

func (c *client) readCapabilities() error {
	c.extensions, c.mechanisms = nil, nil
	lines, err := c.answer()
	for _, line := range lines {
		words := parseStrings(line)
		if len(words) < 2 {
			continue
		}
		switch netx.LowerASCII(words[0]) {
		case "sieve":
			c.extensions = strings.Fields(words[1])
		case "sasl":
			c.mechanisms = strings.Fields(words[1])
		}
	}
	return err
}

func (c *client) authToken(ep *model.Endpoint, user, token string) error {
	mechanism, ok := oauth.PickMechanism(c.mechanisms)
	if !ok {
		return apperr.New(apperr.Auth, "The filter server does not offer OAuth sign-in (XOAUTH2 or OAUTHBEARER).").WithCode(oauth.CodeUnsupported)
	}
	encode := base64.StdEncoding.EncodeToString
	first := encode(mechanism.InitialResponse(user, token, ep.Host, ep.Port))
	if err := c.send(`AUTHENTICATE "` + string(mechanism) + `" "` + first + `"`); err != nil {
		return err
	}
	// A refusal comes as a challenge (a string with the JSON error) that
	// takes a dummy answer before the NO (RFC 7628, section 3.2.3).
	var challenge []byte
	for challenged := false; ; challenged = true {
		line, err := c.readLine()
		switch {
		case err != nil:
			return err
		case line.kind == lineOK:
			return nil
		case line.kind == lineNo:
			return oauth.Refused("filter server", oauth.ParseSASLError(challenge), line.reason())
		case line.kind == lineBye:
			return errClosed.WithDetail(line.text)
		case challenged:
			return apperr.NewServer("Unexpected answer from the filter server.")
		}
		if words := parseStrings(line.text); len(words) > 0 {
			challenge, _ = base64.StdEncoding.DecodeString(strings.TrimSpace(words[0]))
		}
		if err := c.send(`"` + encode(mechanism.AfterError()) + `"`); err != nil {
			return err
		}
	}
}

var errClosed = apperr.New(apperr.Network, "The filter server closed the connection.")

// allow gives what comes next some time.
func (c *client) allow(d time.Duration) {
	c.conn.SetDeadline(time.Now().Add(d))
	if c.ctx.Err() != nil { // it may have ended just before
		c.conn.SetDeadline(time.Unix(1, 0))
	}
}

func (c *client) send(line string) error {
	c.allow(replyTimeout)
	c.budget = maxAnswer
	_, err := io.WriteString(c.conn, line+"\r\n")
	return c.failure(err)
}

func (c *client) failure(err error) error {
	switch {
	case err == nil:
		return nil
	case c.ctx.Err() != nil:
		return apperr.From(c.ctx.Err())
	}
	return apperr.From(err)
}

type lineKind int

const (
	lineData lineKind = iota
	lineOK
	lineNo
	lineBye
)

// line of an answer. Literals in it became quoted strings.
type line struct {
	kind lineKind
	text string // after the OK, NO or BYE
}

// reason is the text for people in a refusal: its last string.
func (l line) reason() string {
	if words := parseStrings(l.text); len(words) > 0 {
		return words[len(words)-1]
	}
	return l.text
}

func (c *client) readLine() (line, error) {
	var whole strings.Builder
	for {
		piece, err := c.readText()
		if err != nil {
			return line{}, err
		}
		size, ok := literalSize(piece)
		if !ok {
			whole.WriteString(piece)
			break
		}
		if size > c.budget {
			return line{}, errTooLong
		}
		c.budget -= size
		data := make([]byte, size)
		c.allow(replyTimeout)
		if _, err := io.ReadFull(c.r, data); err != nil {
			return line{}, c.failure(err)
		}
		whole.WriteString(piece[:strings.LastIndexByte(piece, '{')])
		whole.WriteString(quote(validText(data)))
	}
	text := whole.String()
	for _, status := range []struct {
		word string
		kind lineKind
	}{{"ok", lineOK}, {"no", lineNo}, {"bye", lineBye}} {
		if n := len(status.word); len(text) >= n && netx.LowerASCII(text[:n]) == status.word {
			return line{status.kind, strings.TrimSpace(text[n:])}, nil
		}
	}
	return line{lineData, text}, nil
}

var errTooLong = apperr.NewServer("The filter server's answer is too long.")

// readText reads up to the end of a line.
func (c *client) readText() (string, error) {
	var b []byte
	for {
		c.allow(replyTimeout)
		piece, err := c.r.ReadSlice('\n')
		if c.budget -= len(piece); c.budget < 0 {
			return "", errTooLong
		}
		b = append(b, piece...)
		switch {
		case err == nil:
			return strings.TrimRight(validText(b), "\r\n"), nil
		case errors.Is(err, io.EOF):
			return "", errClosed
		case !errors.Is(err, bufio.ErrBufferFull):
			return "", c.failure(err)
		}
	}
}

// validText is b with U+FFFD for each byte that is not UTF-8.
func validText(b []byte) string { return string([]rune(string(b))) }

// answer reads the lines of data up to the OK.
func (c *client) answer() ([]string, error) {
	var data []string
	for {
		l, err := c.readLine()
		if err != nil {
			return nil, err
		}
		switch l.kind {
		case lineOK:
			return data, nil
		case lineNo:
			return nil, apperr.NewServer("The filter server refused the operation.").WithDetail(l.reason())
		case lineBye:
			return nil, errClosed.WithDetail(l.text)
		}
		data = append(data, l.text)
	}
}

func (c *client) command(line string) ([]string, error) {
	if err := c.send(line); err != nil {
		return nil, err
	}
	return c.answer()
}

type script struct {
	name   string
	active bool
}

func (c *client) list() ([]script, error) {
	lines, err := c.command("LISTSCRIPTS")
	var out []script
	for _, l := range lines {
		if words := parseStrings(l); len(words) > 0 {
			out = append(out, script{words[0], strings.HasSuffix(netx.LowerASCII(strings.TrimRight(l, " \t")), "active")})
		}
	}
	return out, err
}

func (c *client) get(name string) (string, error) {
	lines, err := c.command("GETSCRIPT " + argument(name))
	var out []string
	for _, l := range lines {
		out = append(out, parseStrings(l)...)
	}
	return strings.Join(out, "\n"), err
}

func (c *client) put(name, text string) error {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	_, err := c.command("PUTSCRIPT " + argument(name) + " " + literal(text))
	return err
}

func (c *client) activate(name string) error {
	_, err := c.command("SETACTIVE " + argument(name))
	return err
}

func literal(s string) string { return "{" + strconv.Itoa(len(s)) + "+}\r\n" + s }

// argument is a name as a quoted string, or as a literal when it has what
// would end the line.
func argument(s string) string {
	if strings.ContainsAny(s, "\r\n\x00") {
		return literal(s)
	}
	return quote(s)
}

// literalSize reports the literal that a line announces at its end ({n},
// {n+}).
func literalSize(line string) (int, bool) {
	open := strings.LastIndexByte(line, '{')
	inner, ok := strings.CutSuffix(line[open+1:], "}")
	if open < 0 || !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimRight(inner, "+"), 10, 31)
	return int(n), err == nil
}

// parseStrings are the quoted strings of a line, unescaped, and the bare
// words between them.
func parseStrings(line string) []string {
	var out []string
	var word strings.Builder
	quoted, escaped, inWord := false, false, false
	end := func() {
		if inWord {
			out = append(out, word.String())
			word.Reset()
		}
		quoted, escaped, inWord = false, false, false
	}
	for _, r := range line {
		switch {
		case escaped:
			word.WriteRune(r)
			escaped = false
		case quoted && r == '\\':
			escaped = true
		case r == '"':
			opens := !quoted
			end()
			quoted, inWord = opens, opens
		case !quoted && unicode.IsSpace(r):
			end()
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	end()
	return out
}

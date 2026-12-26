package imapd

import (
	"errors"
	"fmt"
	"log/slog"
	"net"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

const (
	// maxLine is the longest line of a command, without its literals.
	maxLine = 8 << 20
	// maxCommand is the longest command with its literals.
	maxCommand = 64 << 20
	// keepBuffer is how much memory for responses a connection keeps when it
	// has nothing to say.
	keepBuffer = 1 << 20
)

// refusal is the text of a NO response. Every other error of a command is a
// wire.ParseError, whose text goes into a BAD response.
type refusal string

func (r refusal) Error() string { return string(r) }

const (
	connectionLost  refusal = "Connection lost"
	missingMailbox  refusal = "[NONEXISTENT] Mailbox does not exist"
	invalidMailbox  refusal = "Invalid mailbox name"
	readOnlyMailbox refusal = "Mailbox is read-only"
)

func bad(format string, args ...any) error { return wire.ParseError(fmt.Sprintf(format, args...)) }

// errLiteral is for a literal that is too large and that the client has not
// sent yet: the command fails, the connection goes on.
var errLiteral = errors.New("literal too large")

// session is one connection.
type session struct {
	conn   net.Conn
	reader *wire.LineReader
	store  *mailstore.Store
	// out has the responses that flush sends.
	out []byte

	// user is the login, "" before the authentication.
	user string
	// selected is nil when no mailbox is selected.
	selected *selection

	// offersCondstore says that CONDSTORE and QRESYNC are announced. It stays
	// as it was when the connection was opened.
	offersCondstore bool
	// condstore says that CONDSTORE is enabled (RFC 7162 section 3.1): FETCH
	// responses have MODSEQ, and SELECT says HIGHESTMODSEQ.
	condstore bool
	// qresync says that QRESYNC is enabled: messages are reported as VANISHED
	// and not as EXPUNGE.
	qresync bool
}

func newSession(conn net.Conn, store *mailstore.Store) *session {
	offered := store.Lock().Condstore
	store.Unlock()
	return &session{conn: conn, reader: wire.NewLineReader(conn), store: store, offersCondstore: offered}
}

func (s *session) run() {
	s.untagged("OK [CAPABILITY %s] LowMail test IMAP server ready", capabilities(s.offersCondstore))
	for s.flush() == nil {
		command, err := s.readCommand()
		if err == errLiteral {
			tag, err := wire.NewParser(command).Tag()
			if err != nil {
				tag = "*"
			}
			s.respond(tag, "BAD", "Literal too large")
			continue
		}
		if err == wire.ErrTooLong {
			s.untagged("BYE Command too long")
		}
		if err != nil || s.handle(command) {
			_ = s.flush()
			break
		}
	}
	slog.Debug("imap connection closed", "user", s.user)
}

func (s *session) flush() error {
	if len(s.out) == 0 {
		return nil
	}
	_, err := s.conn.Write(s.out)
	s.out = s.out[:0]
	if cap(s.out) > keepBuffer {
		s.out = nil
	}
	return err
}

// untagged adds an untagged response.
func (s *session) untagged(format string, args ...any) {
	s.out = append(s.out, "* "...)
	s.out = fmt.Appendf(s.out, format, args...)
	s.out = append(s.out, "\r\n"...)
}

// respond adds the response that ends a command.
func (s *session) respond(tag, status, text string) {
	s.out = fmt.Appendf(s.out, "%s %s %s\r\n", tag, status, text)
}

// readCommand reads a command with its literals in place, and gives the
// go-ahead for those that the client asks about. With errLiteral it returns
// the command up to the literal.
func (s *session) readCommand() ([]byte, error) {
	var command []byte
	for {
		line, err := s.reader.ReadLine(maxLine)
		if err != nil {
			return nil, err
		}
		content := wire.TrimEOL(line)
		if len(command) == 0 && len(content) == 0 {
			continue
		}
		command = append(command, line...)
		size, synchronizing, ok := wire.LiteralMarker(content)
		if !ok {
			return command, nil
		}
		if size > maxCommand-len(command) {
			if synchronizing {
				return command, errLiteral
			}
			// The literal is on its way: there is no telling where the next
			// command starts without reading all of it.
			return nil, wire.ErrTooLong
		}
		if synchronizing {
			s.out = append(s.out, "+ Ready for literal data\r\n"...)
			if err := s.flush(); err != nil {
				return nil, err
			}
		}
		literal, err := s.reader.ReadExact(size)
		if err != nil {
			return nil, err
		}
		command = append(command, literal...)
	}
}

// handle runs a command and adds its responses. It says whether the
// connection is over.
func (s *session) handle(command []byte) (logout bool) {
	p := wire.NewParser(wire.TrimEOL(command))
	tag, err := p.Tag()
	if err != nil {
		s.untagged("BAD Missing command tag")
		return false
	}
	name, err := wordArg(p)
	if err != nil {
		s.respond(tag, "BAD", "Missing command")
		return false
	}
	uid := name == "UID"
	if uid {
		if name, err = wordArg(p); err != nil {
			s.respond(tag, "BAD", "Missing UID command")
			return false
		}
	}
	slog.Debug("imap command", "user", s.user, "tag", tag, "command", name, "uid", uid)
	if name == "LOGOUT" && !uid {
		s.untagged("BYE LowMail test server logging out")
		s.respond(tag, "OK", "LOGOUT completed")
		return true
	}

	text, err := s.dispatch(name, uid, p)
	status := "OK"
	if err != nil {
		text = err.Error()
		status = "NO"
		if _, ok := err.(refusal); !ok {
			s.respond(tag, "BAD", text)
			return false
		}
	}
	// An EXPUNGE changes the sequence numbers, so it must not come during a
	// command that uses them (RFC 3501 section 7.4.1).
	allowExpunge := true
	switch name {
	case "FETCH", "STORE", "SEARCH", "SORT", "THREAD", "COPY":
		allowExpunge = uid
	}
	s.sync(allowExpunge)
	s.respond(tag, status, text)
	return false
}

// dispatch runs a command and returns the text of its OK response.
func (s *session) dispatch(name string, uid bool, p *wire.Parser) (string, error) {
	if uid {
		switch name {
		case "FETCH", "STORE", "COPY", "MOVE", "SEARCH", "SORT", "THREAD", "EXPUNGE":
		default:
			return "", bad("Unknown UID command")
		}
	}
	switch name {
	case "CAPABILITY":
		if err := p.End(); err != nil {
			return "", err
		}
		s.untagged("CAPABILITY %s", capabilities(s.offersCondstore))
		return "CAPABILITY completed", nil
	case "NOOP":
		return "NOOP completed", nil
	case "ID":
		return s.id(p)
	case "LOGIN":
		return s.login(p)
	case "AUTHENTICATE":
		return s.authenticate(p)
	case "STARTTLS":
		return "", bad("STARTTLS is not supported by this test server")
	case "ENABLE":
		return s.enable(p)
	}
	if s.user == "" {
		return "", bad("Not authenticated or unknown command")
	}
	switch name {
	case "CHECK", "CLOSE", "UNSELECT", "EXPUNGE", "SEARCH", "SORT", "THREAD", "FETCH", "STORE", "COPY", "MOVE":
		if s.selected == nil {
			return "", bad("No mailbox selected")
		}
	}
	switch name {
	case "SELECT":
		return s.selectMailbox(p, false)
	case "EXAMINE":
		return s.selectMailbox(p, true)
	case "CREATE":
		return s.create(p)
	case "DELETE":
		return s.delete(p)
	case "RENAME":
		return s.rename(p)
	case "SUBSCRIBE":
		return s.subscribe(p, true)
	case "UNSUBSCRIBE":
		return s.subscribe(p, false)
	case "LIST":
		return s.list(p, false)
	case "LSUB":
		return s.list(p, true)
	case "STATUS":
		return s.status(p)
	case "APPEND":
		return s.append(p)
	case "NAMESPACE":
		if err := p.End(); err != nil {
			return "", err
		}
		s.untagged(`NAMESPACE (("" "/")) NIL NIL`)
		return "NAMESPACE completed", nil
	case "GETQUOTAROOT":
		return s.quotaRoot(p)
	case "GETQUOTA":
		return s.quota(p)
	case "SETQUOTA":
		return "", refusal("Quota cannot be changed")
	case "IDLE":
		return s.idle(p)
	case "CHECK":
		return "CHECK completed", nil
	case "CLOSE":
		return s.close()
	case "UNSELECT":
		s.selected = nil
		return "UNSELECT completed", nil
	case "EXPUNGE":
		return s.expunge(p, uid)
	case "SEARCH":
		return s.search(p, uid)
	case "SORT":
		return s.sort(p, uid)
	case "THREAD":
		return s.thread(p, uid)
	case "FETCH":
		return s.fetch(p, uid)
	case "STORE":
		return s.storeFlags(p, uid)
	case "COPY":
		return s.copy(p, uid)
	case "MOVE":
		return s.move(p, uid)
	}
	return "", bad("Unknown command")
}

// Arguments, each with the space before it.

// wordArg reads an atom and makes it upper case.
func wordArg(p *wire.Parser) (string, error) {
	if err := p.Space(); err != nil {
		return "", err
	}
	a, err := p.Atom()
	return wire.Upper(a), err
}

func textArg(p *wire.Parser) (string, error) {
	if err := p.Space(); err != nil {
		return "", err
	}
	return p.AStringText()
}

// mailboxArg reads the name of a mailbox as the store has it.
func mailboxArg(p *wire.Parser) (string, error) {
	name, err := textArg(p)
	return mailstore.NormalizeMailbox(name), err
}

// lastMailboxArg reads the only argument of a command.
func lastMailboxArg(p *wire.Parser) (string, error) {
	name, err := mailboxArg(p)
	if err != nil {
		return "", err
	}
	return name, p.End()
}

func setArg(p *wire.Parser) (wire.SeqSet, error) {
	if err := p.Space(); err != nil {
		return nil, err
	}
	return p.SequenceSet()
}

// Before the authentication.

// id answers ID (RFC 2971) and ignores what the client says about itself.
func (s *session) id(p *wire.Parser) (string, error) {
	if err := p.Space(); err != nil {
		return "", err
	}
	if !p.Keyword("NIL") {
		if err := p.Expect('('); err != nil {
			return "", err
		}
		for {
			p.SkipSpace()
			if p.Eat(')') {
				break
			}
			if !p.Keyword("NIL") {
				if _, err := p.QuotedOrLiteral(); err != nil {
					return "", err
				}
			}
			if p.AtEnd() {
				return "", bad("Unterminated ID list")
			}
		}
	}
	if err := p.End(); err != nil {
		return "", err
	}
	s.untagged(`ID ("name" "LowMail Test" "vendor" "LowBloat")`)
	return "ID completed", nil
}

// enable turns on CONDSTORE and QRESYNC when they are offered; QRESYNC needs
// CONDSTORE. Other names are ignored, as RFC 5161 wants it.
func (s *session) enable(p *wire.Parser) (string, error) {
	if s.user == "" {
		return "", bad("Not authenticated")
	}
	var names []string
	for p.SkipSpace() && !p.AtEnd() {
		name, err := p.Atom()
		if err != nil {
			return "", err
		}
		names = append(names, wire.Upper(name))
	}
	if err := p.End(); err != nil {
		return "", err
	}
	if len(names) == 0 {
		return "", bad("ENABLE needs capability names")
	}
	enabled := "ENABLED"
	for _, name := range names {
		switch {
		case name == "CONDSTORE" && s.offersCondstore && !s.condstore:
			s.condstore = true
		case name == "QRESYNC" && s.offersCondstore && !s.qresync:
			s.condstore, s.qresync = true, true
		default:
			continue
		}
		enabled += " " + name
	}
	s.untagged("%s", enabled)
	return "ENABLE completed", nil
}

func (s *session) login(p *wire.Parser) (string, error) {
	if s.user != "" {
		return "", bad("Already authenticated")
	}
	user, err := textArg(p)
	if err != nil {
		return "", err
	}
	password, err := textArg(p)
	if err != nil {
		return "", err
	}
	if err := p.End(); err != nil {
		return "", err
	}
	if !s.authenticated(s.store.Authenticate(user, password)) {
		return "", refusal("[AUTHENTICATIONFAILED] Invalid credentials")
	}
	return "LOGIN completed", nil
}

func (s *session) authenticated(login string, ok bool) bool {
	if ok {
		slog.Debug("imap login", "login", login)
		s.user = login
	}
	return ok
}

// authenticate is AUTHENTICATE with PLAIN or an OAuth token, with the first
// message in the command (SASL-IR, RFC 4959) or after a "+".
func (s *session) authenticate(p *wire.Parser) (string, error) {
	if s.user != "" {
		return "", bad("Already authenticated")
	}
	name, err := wordArg(p)
	if err != nil {
		return "", err
	}
	mechanism, token := wire.ParseTokenMechanism(name)
	if name != "PLAIN" && !token {
		return "", refusal("Unsupported authentication mechanism")
	}
	response, err := s.saslResponse(p)
	if err != nil {
		return "", err
	}
	if string(response) == "*" {
		return "", bad("AUTHENTICATE cancelled")
	}
	if token {
		return s.authenticateToken(mechanism, response)
	}
	user, password, ok := wire.DecodePlain(response)
	if !ok || !s.authenticated(s.store.Authenticate(user, password)) {
		return "", refusal("[AUTHENTICATIONFAILED] Invalid credentials")
	}
	return "AUTHENTICATE completed", nil
}

// saslResponse is the first message of the client, still in base64.
func (s *session) saslResponse(p *wire.Parser) ([]byte, error) {
	if !p.SkipSpace() || p.AtEnd() {
		return s.challenge("")
	}
	initial := p.TakeWhile(func(c byte) bool { return c != ' ' })
	if string(initial) == "=" {
		// How SASL-IR writes a message that is there but empty.
		initial = nil
	}
	return initial, p.End()
}

// challenge sends a message to the client, in base64, and reads its answer.
func (s *session) challenge(text string) ([]byte, error) {
	s.out = fmt.Appendf(s.out, "+ %s\r\n", text)
	if err := s.flush(); err != nil {
		return nil, connectionLost
	}
	line, err := s.reader.ReadLine(maxLine)
	if err != nil {
		return nil, connectionLost
	}
	return wire.TrimEOL(line), nil
}

func (s *session) authenticateToken(mechanism wire.TokenMechanism, response []byte) (string, error) {
	if user, token, ok := mechanism.Decode(response); ok {
		login, refused := s.store.AuthenticateBearer(user, token)
		if s.authenticated(login, refused == "") {
			return "AUTHENTICATE completed", nil
		}
		// The client gets the error as a challenge, and has to answer it with
		// a message that says nothing before the NO (RFC 7628 section 3.2.3).
		if _, err := s.challenge(wire.EncodeBase64([]byte(refused.Challenge()))); err != nil {
			return "", err
		}
	}
	return "", refusal("[AUTHENTICATIONFAILED] Invalid token")
}

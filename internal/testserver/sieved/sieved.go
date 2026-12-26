// Package sieved is the ManageSieve server (RFC 5804) of the test server. It
// keeps scripts and never runs them.
package sieved

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

const (
	maxLine   = 64 * 1024
	maxScript = 1 << 20
)

const capabilities = `"IMPLEMENTATION" "LowMail Test"` + "\r\n" +
	`"SASL" "PLAIN XOAUTH2 OAUTHBEARER"` + "\r\n" +
	`"SIEVE" "fileinto reject envelope vacation imap4flags copy body variables date relational regex"` + "\r\n" +
	`"VERSION" "1.0"` + "\r\n" +
	`"MAXREDIRECTS" "5"` + "\r\n"

// Handle serves one connection until LOGOUT or until either side closes it.
// The caller closes conn, before Handle returns when the server hangs up (ctx
// ends at the same time) and else after it.
func Handle(ctx context.Context, conn net.Conn, store *mailstore.Store) {
	s := &session{conn: conn, reader: wire.NewLineReader(conn), store: store}
	if err := s.run(); err != nil && err != io.EOF {
		slog.DebugContext(ctx, "sieve connection ended", "err", err)
	}
}

type session struct {
	conn   net.Conn
	reader *wire.LineReader
	store  *mailstore.Store
	// user is the login, "" before the authentication.
	user string
}

func (s *session) send(text string) error {
	_, err := io.WriteString(s.conn, text)
	return err
}

// readCommand reads a line with the literals it announces ("{n+}"), without
// the last line end.
func (s *session) readCommand() ([]byte, error) {
	var command []byte
	for {
		line, err := s.reader.ReadLine(maxLine)
		if err != nil {
			return nil, err
		}
		size, _, ok := wire.LiteralMarker(wire.TrimEOL(line))
		if !ok {
			return append(command, wire.TrimEOL(line)...), nil
		}
		if size > maxScript {
			return nil, errors.New("literal too large")
		}
		data, err := s.reader.ReadExact(size)
		if err != nil {
			return nil, err
		}
		command = append(append(command, line...), data...)
	}
}

func (s *session) run() error {
	if err := s.send(capabilities + ok("LowMail ManageSieve ready")); err != nil {
		return err
	}
	for {
		line, err := s.readCommand()
		if err != nil {
			return err
		}
		if len(line) == 0 {
			continue
		}
		p := wire.NewParser(line)
		atom, _ := p.Atom()
		command := wire.Upper(atom)
		slog.Debug("sieve command", "command", command)
		var reply string
		switch command {
		case "LOGOUT":
			return s.send(ok("Logout completed"))
		case "CAPABILITY":
			reply = capabilities + ok("Capability completed")
		case "NOOP":
			reply = ok("Done")
			if tag, err := argument(p); err == nil {
				reply = "OK (TAG " + quote(tag) + ") \"Done\"\r\n"
			}
		case "AUTHENTICATE":
			if reply, err = s.authenticate(p); err != nil {
				return err
			}
		case "UNAUTHENTICATE":
			s.user = ""
			reply = ok("Unauthenticate completed")
		case "STARTTLS":
			reply = no("", "TLS is not supported by this test server")
		default:
			if s.user == "" {
				reply = no("", "Authenticate first")
			} else if reply, err = s.authenticated(command, p); err != nil {
				reply = no("", "Syntax error: "+err.Error())
			}
		}
		if err := s.send(reply); err != nil {
			return err
		}
	}
}

// authenticate returns the reply to the command. The error is that of the
// connection.
func (s *session) authenticate(p *wire.Parser) (string, error) {
	if s.user != "" {
		return no("", "Already authenticated"), nil
	}
	mechanism, err := argument(p)
	if err != nil {
		return no("", `Syntax: AUTHENTICATE "PLAIN" [initial-response]`), nil
	}
	tokenMechanism, isToken := wire.ParseTokenMechanism(mechanism)
	if !isToken && !wire.EqualFold(mechanism, "PLAIN") {
		return no("", "Unsupported SASL mechanism"), nil
	}
	if !p.SkipSpace() || p.AtEnd() {
		if err := s.send("\"\"\r\n"); err != nil {
			return "", err
		}
		line, err := s.readCommand()
		if err != nil {
			return "", err
		}
		p = wire.NewParser(line)
	}
	response, err := p.QuotedOrLiteral()
	if err != nil {
		return no("", "Invalid SASL response"), nil
	}
	if string(response) == "*" {
		return no("", "Authentication aborted"), nil
	}
	if isToken {
		return s.authenticateToken(tokenMechanism, response)
	}
	if user, password, valid := wire.DecodePlain(response); valid {
		if login, found := s.store.Authenticate(user, password); found {
			s.user = login
			return ok("Authenticated"), nil
		}
	}
	return no("", "Authentication failed"), nil
}

func (s *session) authenticateToken(mechanism wire.TokenMechanism, response []byte) (string, error) {
	if user, token, valid := mechanism.Decode(response); valid {
		login, refusal := s.store.AuthenticateBearer(user, token)
		if refusal == "" {
			s.user = login
			return ok("Authenticated"), nil
		}
		// The error comes as a challenge, and the client answers it with a
		// dummy message before the NO.
		if err := s.send(quote(wire.EncodeBase64([]byte(refusal.Challenge()))) + "\r\n"); err != nil {
			return "", err
		}
		if _, err := s.readCommand(); err != nil {
			return "", err
		}
	}
	return no("", "Authentication failed"), nil
}

// Replies that more than one command gives.
var (
	replyMissing = no("NONEXISTENT", "There is no script by that name")
	replyEmpty   = no("", "Script is empty")
)

// authenticated returns the reply to a command that needs a user. The error is
// a wire.ParseError.
func (s *session) authenticated(command string, p *wire.Parser) (string, error) {
	state := s.store.Lock()
	defer s.store.Unlock()
	account := state.Account(s.user)
	find := func(name string) int {
		return slices.IndexFunc(account.Scripts, func(script mailstore.SieveScript) bool { return script.Name == name })
	}
	switch command {
	case "LISTSCRIPTS":
		var out strings.Builder
		for _, script := range account.Scripts {
			out.WriteString(quote(script.Name))
			if script.Active {
				out.WriteString(" ACTIVE")
			}
			out.WriteString("\r\n")
		}
		return out.String() + ok("Listscripts completed"), nil
	case "GETSCRIPT":
		name, err := argument(p)
		if err != nil {
			return "", err
		}
		i := find(name)
		if i < 0 {
			return replyMissing, nil
		}
		return string(wire.AppendLiteral(nil, account.Scripts[i].Content)) + "\r\n" + ok("Getscript completed"), nil
	case "PUTSCRIPT":
		name, content, err := twoArguments(p)
		if err == nil {
			err = p.End()
		}
		if err != nil {
			return "", err
		}
		if name == "" {
			return no("", "Script name must not be empty"), nil
		}
		if strings.TrimSpace(content) == "" {
			return replyEmpty, nil
		}
		if i := find(name); i >= 0 {
			account.Scripts[i].Content = content
		} else {
			account.Scripts = append(account.Scripts, mailstore.SieveScript{Name: name, Content: content})
		}
		return ok("Putscript completed"), nil
	case "CHECKSCRIPT":
		content, err := argument(p)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(content) == "" {
			return replyEmpty, nil
		}
		return ok("Script is valid"), nil
	case "SETACTIVE":
		name, err := argument(p)
		if err != nil {
			return "", err
		}
		active, done := -1, "No script is active now"
		if name != "" {
			active, done = find(name), "Setactive completed"
			if active < 0 {
				return replyMissing, nil
			}
		}
		for i := range account.Scripts {
			account.Scripts[i].Active = i == active
		}
		return ok(done), nil
	case "DELETESCRIPT":
		name, err := argument(p)
		if err != nil {
			return "", err
		}
		i := find(name)
		if i < 0 {
			return replyMissing, nil
		}
		if account.Scripts[i].Active {
			return no("ACTIVE", "You may not delete an active script"), nil
		}
		account.Scripts = slices.Delete(account.Scripts, i, i+1)
		return ok("Deletescript completed"), nil
	case "RENAMESCRIPT":
		name, newName, err := twoArguments(p)
		if err != nil {
			return "", err
		}
		if find(newName) >= 0 {
			return no("ALREADYEXISTS", "A script with that name already exists"), nil
		}
		i := find(name)
		if i < 0 {
			return replyMissing, nil
		}
		account.Scripts[i].Name = newName
		return ok("Renamescript completed"), nil
	case "HAVESPACE":
		if _, err := argument(p); err != nil {
			return "", err
		}
		if err := p.Space(); err != nil {
			return "", err
		}
		size, err := p.Number64()
		if err != nil {
			return "", err
		}
		if size > maxScript {
			return no("QUOTA/MAXSIZE", "Script too large"), nil
		}
		return ok("Putscript would succeed"), nil
	}
	return no("", "Unknown command"), nil
}

// argument reads the next string, in quotes or as a literal.
func argument(p *wire.Parser) (string, error) {
	if err := p.Space(); err != nil {
		return "", err
	}
	s, err := p.QuotedOrLiteral()
	return wire.Text(s), err
}

func twoArguments(p *wire.Parser) (first, second string, err error) {
	if first, err = argument(p); err != nil {
		return "", "", err
	}
	second, err = argument(p)
	return first, second, err
}

// quote writes a string in quotes, which cannot have line ends.
func quote(text string) string { return `"` + quoteReplacer.Replace(text) + `"` }

var quoteReplacer = strings.NewReplacer(`"`, `\"`, `\`, `\\`, "\r", "", "\n", "")

func ok(text string) string { return "OK " + quote(text) + "\r\n" }

// no refuses a command, with a response code for the client unless it is "".
func no(code, text string) string {
	if code != "" {
		code = "(" + code + ") "
	}
	return "NO " + code + quote(text) + "\r\n"
}

// Package smtpd is the SMTP submission server (RFC 5321) of the test server.
// It delivers to the accounts of the store and keeps the rest as outbound
// mail.
package smtpd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

const (
	hostname      = "lowmail.test"
	maxSize       = 52_428_800
	maxLine       = 64 * 1024
	maxRecipients = 100
)

// Replies that more than one command gives.
const (
	replyOK            = "250 2.0.0 OK"
	replyAuthenticated = "235 2.7.0 Authentication successful"
	replyCancelled     = "501 5.7.0 Authentication cancelled"
	replyRefused       = "535 5.7.8 Authentication credentials invalid"
	replyNeedMail      = "503 5.5.1 Need MAIL command"
	replyTooBig        = "552 5.3.4 Message size exceeds fixed maximum message size"
)

// Handle serves one connection until QUIT or until either side closes it. The
// caller closes conn, before Handle returns when the server hangs up (ctx ends
// at the same time) and else after it.
func Handle(ctx context.Context, conn net.Conn, store *mailstore.Store) {
	s := &session{conn: conn, reader: wire.NewLineReader(conn), store: store, helo: "unknown"}
	if err := s.run(); err != nil && err != io.EOF {
		slog.DebugContext(ctx, "smtp connection ended", "err", err)
	}
}

type session struct {
	conn   net.Conn
	reader *wire.LineReader
	store  *mailstore.Store

	helo string
	// user is the login, "" before the authentication.
	user string
	// mail is set between MAIL and the end of the transaction. The sender may
	// be "", as in bounces.
	mail   bool
	from   string
	rcpts  []string
	queued int
}

func (s *session) reply(text string) error {
	_, err := io.WriteString(s.conn, text+"\r\n")
	return err
}

func (s *session) readLine() (string, error) {
	line, err := s.reader.ReadLine(maxLine)
	return wire.Text(wire.TrimEOL(line)), err
}

// reset ends the transaction.
func (s *session) reset() { s.mail, s.from, s.rcpts = false, "", nil }

func (s *session) run() error {
	if err := s.reply("220 " + hostname + " ESMTP LowMail Test"); err != nil {
		return err
	}
	for {
		line, err := s.readLine()
		if errors.Is(err, wire.ErrTooLong) {
			return s.reply("500 5.5.2 Line too long")
		}
		if err != nil {
			return err
		}
		verb, arg, found := strings.Cut(line, " ")
		if !found {
			verb = strings.TrimSpace(verb)
		}
		verb, arg = wire.Upper(verb), strings.TrimSpace(arg)
		slog.Debug("smtp command", "verb", verb)
		switch verb {
		case "EHLO":
			s.helo = arg
			s.reset()
			err = s.reply("250-" + hostname + " Hello " + arg + "\r\n" +
				"250-AUTH PLAIN LOGIN XOAUTH2 OAUTHBEARER\r\n" +
				"250-SIZE " + strconv.Itoa(maxSize) + "\r\n" +
				"250-8BITMIME\r\n" +
				"250-SMTPUTF8\r\n" +
				"250 ENHANCEDSTATUSCODES")
		case "HELO":
			s.helo = arg
			s.reset()
			err = s.reply("250 " + hostname)
		case "AUTH":
			err = s.auth(arg)
		case "MAIL":
			err = s.reply(s.mailFrom(arg))
		case "RCPT":
			err = s.reply(s.rcptTo(arg))
		case "DATA":
			err = s.data()
		case "RSET":
			s.reset()
			err = s.reply(replyOK)
		case "NOOP":
			err = s.reply(replyOK)
		case "VRFY":
			err = s.reply("252 2.5.0 Cannot VRFY user")
		case "HELP":
			err = s.reply("214 2.0.0 See RFC 5321")
		case "QUIT":
			return s.reply("221 2.0.0 " + hostname + " closing connection")
		case "STARTTLS", "BDAT", "EXPN", "ETRN":
			err = s.reply("502 5.5.1 Command not implemented")
		default:
			err = s.reply("500 5.5.2 Command not recognized")
		}
		if err != nil {
			return err
		}
	}
}

func (s *session) auth(arg string) error {
	if s.user != "" {
		return s.reply("503 5.5.1 Already authenticated")
	}
	mechanism, initial := "", ""
	if words := strings.Fields(arg); len(words) > 0 {
		mechanism = wire.Upper(words[0])
		if len(words) > 1 {
			initial = words[1]
		}
	}
	switch mechanism {
	case "PLAIN":
		return s.authPlain(initial)
	case "LOGIN":
		return s.authLogin(initial)
	}
	if m, ok := wire.ParseTokenMechanism(mechanism); ok {
		return s.authToken(m, initial)
	}
	return s.reply("504 5.5.4 Unrecognized authentication type")
}

// response is what the client says next in an authentication: the initial
// response if it came with the command, or else the answer to a challenge.
func (s *session) response(initial, challenge string) (string, error) {
	if initial != "" {
		return initial, nil
	}
	if err := s.reply("334 " + challenge); err != nil {
		return "", err
	}
	return s.readLine()
}

func (s *session) authPlain(initial string) error {
	response, err := s.response(initial, "")
	if err != nil {
		return err
	}
	if response == "*" {
		return s.reply(replyCancelled)
	}
	user, password, ok := wire.DecodePlain([]byte(response))
	return s.login(user, password, ok)
}

func (s *session) authLogin(initial string) error {
	var answers [2]string
	valid := true
	for i, challenge := range []string{"Username:", "Password:"} {
		response, err := s.response(initial, wire.EncodeBase64([]byte(challenge)))
		if err != nil {
			return err
		}
		if response == "*" {
			return s.reply(replyCancelled)
		}
		raw, ok := wire.DecodeBase64([]byte(response))
		answers[i] = string(raw)
		valid = valid && ok && utf8.Valid(raw)
		initial = ""
	}
	return s.login(answers[0], answers[1], valid)
}

// login ends an authentication with a password. Without valid, the client sent
// something that cannot be read.
func (s *session) login(user, password string, valid bool) error {
	if valid {
		if login, ok := s.store.Authenticate(user, password); ok {
			s.user = login
			return s.reply(replyAuthenticated)
		}
	}
	return s.reply(replyRefused)
}

func (s *session) authToken(mechanism wire.TokenMechanism, initial string) error {
	response, err := s.response(initial, "")
	if err != nil {
		return err
	}
	if response == "*" {
		return s.reply(replyCancelled)
	}
	user, token, ok := mechanism.Decode([]byte(response))
	if !ok {
		return s.reply(replyRefused)
	}
	login, refusal := s.store.AuthenticateBearer(user, token)
	if refusal == "" {
		s.user = login
		return s.reply(replyAuthenticated)
	}
	// The error comes as a challenge, and the client answers it with a dummy
	// message before the refusal itself.
	if _, err := s.response("", wire.EncodeBase64([]byte(refusal.Challenge()))); err != nil {
		return err
	}
	return s.reply(replyRefused)
}

// mailFrom begins a transaction, or says why not.
func (s *session) mailFrom(arg string) string {
	if s.user == "" {
		return "530 5.7.0 Authentication required"
	}
	if s.mail {
		return "503 5.5.1 Nested MAIL command"
	}
	from, ok := parsePath(arg, "FROM:")
	if !ok {
		return "501 5.5.4 Syntax: MAIL FROM:<address>"
	}
	for _, param := range strings.Fields(arg) {
		if key, value, ok := strings.Cut(param, "="); ok && wire.EqualFold(key, "SIZE") {
			if size, err := strconv.ParseUint(value, 10, 64); err == nil && size > maxSize {
				return replyTooBig
			}
			break
		}
	}
	s.mail, s.from = true, from
	return "250 2.1.0 OK"
}

func (s *session) rcptTo(arg string) string {
	if !s.mail {
		return replyNeedMail
	}
	rcpt, ok := parsePath(arg, "TO:")
	if !ok || rcpt == "" {
		return "501 5.5.4 Syntax: RCPT TO:<address>"
	}
	if len(s.rcpts) >= maxRecipients {
		return "452 4.5.3 Too many recipients"
	}
	s.rcpts = append(s.rcpts, rcpt)
	return "250 2.1.5 OK"
}

// parsePath takes the address out of "FROM:<address> PARAMETERS" or
// "TO:<address>"; the angle brackets may be missing.
func parsePath(arg, prefix string) (string, bool) {
	if len(arg) < len(prefix) || !wire.EqualFold(arg[:len(prefix)], prefix) {
		return "", false
	}
	arg = strings.TrimLeftFunc(arg[len(prefix):], unicode.IsSpace)
	if inner, ok := strings.CutPrefix(arg, "<"); ok {
		address, _, ok := strings.Cut(inner, ">")
		return strings.TrimSpace(address), ok
	}
	if words := strings.Fields(arg); len(words) > 0 {
		return words[0], true
	}
	return "", false
}

func (s *session) data() error {
	if !s.mail {
		return s.reply(replyNeedMail)
	}
	if len(s.rcpts) == 0 {
		return s.reply("503 5.5.1 Need RCPT command")
	}
	if err := s.reply("354 End data with <CR><LF>.<CR><LF>"); err != nil {
		return err
	}
	var body []byte
	for {
		line, err := s.reader.ReadLine(maxSize)
		if err != nil {
			return err
		}
		line = wire.TrimEOL(line)
		if string(line) == "." {
			break
		}
		// What comes after the limit is read and forgotten.
		if len(body) <= maxSize {
			body = append(append(body, bytes.TrimPrefix(line, []byte("."))...), "\r\n"...)
		}
	}
	defer s.reset()
	if len(body) > maxSize {
		return s.reply(replyTooBig)
	}
	return s.reply("250 2.0.0 OK: queued as " + s.deliver(body))
}

// deliver puts the message into the inbox of the recipients that have an
// account, records the others as outbound mail and returns the queue id.
func (s *session) deliver(body []byte) string {
	now := time.Now()
	s.queued++
	id := fmt.Sprintf("LM%08X%d", uint32(now.Nanosecond())^uint32(os.Getpid()), s.queued)

	state := s.store.Lock()
	var delivered, remote []string
	for _, rcpt := range s.rcpts {
		login := wire.Lower(rcpt)
		if state.Account(login) == nil {
			remote = append(remote, rcpt)
			continue
		}
		if slices.Contains(delivered, login) {
			continue
		}
		delivered = append(delivered, login)
		// A user can have deleted the inbox.
		if inbox := state.Mailbox(login, "INBOX"); inbox != nil {
			raw := fmt.Appendf(nil, "Return-Path: <%s>\r\nReceived: from %s by %s (LowMail Test) with ESMTP id %s\r\n for <%s>; %s\r\n",
				s.from, s.helo, hostname, id, rcpt, now.Format("Mon, 2 Jan 2006 15:04:05 -0700"))
			inbox.Append(mailstore.NewMessageData(append(raw, body...)), nil, now)
		}
	}
	if len(remote) > 0 {
		state.Outbound = append(state.Outbound, mailstore.OutboundMail{From: s.from, Rcpt: remote, Raw: body})
	}
	s.store.Unlock()
	s.store.Notify()
	slog.Info("smtp message accepted", "id", id, "from", s.from, "rcpts", s.rcpts)
	return id
}

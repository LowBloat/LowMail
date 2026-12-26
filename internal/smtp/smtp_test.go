package smtp

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
)

// fakeServer answers each command with the reply set for the longest prefix
// of it, and notes what it was sent.
type fakeServer struct {
	addr    string
	offers  []string // after the first line of the EHLO reply
	greet   string
	replies map[string]string
	config  *tls.Config
	// implicit: TLS from the first byte.
	implicit bool
	// inject is sent in clear right after the reply to STARTTLS.
	inject string
	// received is called when the message is, in place of an answer.
	received func()

	mu       sync.Mutex
	commands []string
	data     string
	conns    int
}

func (s *fakeServer) start(t *testing.T) *fakeServer {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.addr = l.Addr().String()
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { s.serve(conn) })
		}
	})
	t.Cleanup(func() { l.Close(); wg.Wait() })
	return s
}

func (s *fakeServer) serve(conn net.Conn) {
	defer func() { conn.Close() }()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	s.mu.Lock()
	s.conns++
	s.mu.Unlock()
	if s.implicit {
		conn = tls.Server(conn, s.config)
	}
	r := bufio.NewReader(conn)
	say := func(text string) { conn.Write([]byte(text + "\r\n")) }
	if s.greet == "" {
		say("220 mail.test ESMTP")
	} else {
		say(s.greet)
	}
	offers := s.offers
	if s.config != nil && !s.implicit {
		offers = []string{"STARTTLS"}
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSuffix(line, "\r\n")
		s.mu.Lock()
		s.commands = append(s.commands, line)
		s.mu.Unlock()
		answer, best := "250 2.0.0 OK", -1
		for prefix, reply := range s.replies {
			if strings.HasPrefix(line, prefix) && len(prefix) > best {
				answer, best = reply, len(prefix)
			}
		}
		if best >= 0 {
			if answer == "" { // hangs up
				return
			}
			say(answer)
			if line != "DATA" || answer[0] != '3' {
				continue
			}
		}
		switch {
		case best >= 0 && line != "DATA":
		case strings.HasPrefix(line, "EHLO "):
			lines := append([]string{"mail.test at your service"}, offers...)
			for i, l := range lines {
				if i < len(lines)-1 {
					say("250-" + l)
				} else {
					say("250 " + l)
				}
			}
		case line == "STARTTLS":
			conn.Write([]byte("220 2.0.0 Go ahead\r\n" + s.inject))
			conn = tls.Server(conn, s.config)
			r = bufio.NewReader(conn)
			offers = s.offers
		case strings.HasPrefix(line, "AUTH "):
			say("235 2.7.0 OK")
		case line == "DATA":
			if best < 0 {
				say("354 Go on")
			}
			var data strings.Builder
			for line := ""; line != ".\r\n"; data.WriteString(line) {
				if line, err = r.ReadString('\n'); err != nil {
					return
				}
			}
			s.mu.Lock()
			s.data = data.String()
			s.mu.Unlock()
			reply, set := s.replies["."]
			if s.received != nil {
				s.received()
				continue
			}
			if set && reply == "" { // hangs up
				return
			}
			if set {
				say(reply)
			} else {
				say("250 2.0.0 Queued")
			}
		case line == "QUIT":
			say("221 2.0.0 Bye")
			return
		default:
			say(answer)
		}
	}
}

func (s *fakeServer) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.commands)
}

func (s *fakeServer) account(t *testing.T) *model.AccountConfig {
	t.Helper()
	addr, err := net.ResolveTCPAddr("tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	security := model.SecurityNone
	if s.config != nil {
		security = model.SecurityStartTLS
	}
	if s.implicit {
		security = model.SecurityTLS
	}
	return &model.AccountConfig{
		Username: "ana@example.com",
		SMTP:     model.Endpoint{Host: "127.0.0.1", Port: uint16(addr.Port), Security: security},
		SMTPAuth: true,
	}
}

var everything = []string{"AUTH PLAIN LOGIN XOAUTH2 OAUTHBEARER", "SIZE 1000", "8BITMIME", "SMTPUTF8", "ENHANCEDSTATUSCODES"}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func testTLS(t *testing.T) *tls.Config {
	t.Helper()
	s := httptest.NewTLSServer(nil)
	defer s.Close()
	return &tls.Config{Certificates: s.TLS.Certificates}
}

func wantError(t *testing.T, err error, kind apperr.Kind, message, detail string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want %s %q", kind, message)
	}
	if e := apperr.From(err); e.Kind != kind || e.Message != message || !strings.Contains(e.Detail, detail) {
		t.Fatalf("got %s %q %q, want %s %q %q", e.Kind, e.Message, e.Detail, kind, message, detail)
	}
}

func TestSend(t *testing.T) {
	s := (&fakeServer{offers: everything}).start(t)
	err := Send(t.Context(), s.account(t), oauth.WithPassword("s3cret"), "ana@example.com",
		[]string{"bob@example.com", "carla@example.net"}, []byte("Subject: Hi\r\n\r\nHello\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"EHLO " + helloName(), "AUTH PLAIN " + b64("\x00ana@example.com\x00s3cret"), "MAIL FROM:<ana@example.com>",
		"RCPT TO:<bob@example.com>", "RCPT TO:<carla@example.net>", "DATA", "QUIT",
	}
	if got := s.sent(); !slices.Equal(got, want) {
		t.Errorf("sent %q\nwant %q", got, want)
	}
	if want := "Subject: Hi\r\n\r\nHello\r\n.\r\n"; s.data != want {
		t.Errorf("data %q, want %q", s.data, want)
	}
}

func TestNoSignInWhenTheServerWantsNone(t *testing.T) {
	s := (&fakeServer{offers: everything}).start(t)
	account := s.account(t)
	account.SMTPAuth = false
	if err := Test(t.Context(), account, oauth.WithPassword("x")); err != nil {
		t.Fatal(err)
	}
	if got, want := s.sent(), []string{"EHLO " + helloName(), "NOOP", "QUIT"}; !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
}

func TestMessageBytes(t *testing.T) {
	for _, c := range []struct{ name, raw, want string }{
		{"empty", "", ".\r\n"},
		{"no line end", "a", "a\r\n.\r\n"},
		{"dots", ".\r\n..\r\na.b\r\n.c", "..\r\n...\r\na.b\r\n..c\r\n.\r\n"},
		{"lone LF and CR end lines", "a\nb\rc\r\n", "a\r\nb\r\nc\r\n.\r\n"},
		{"CR before CRLF", "a\r\r\nb", "a\r\n\r\nb\r\n.\r\n"},
		{"LF before CR", "a\n\rb\n", "a\r\n\r\nb\r\n.\r\n"},
		{"smuggled after LF", "a\n.\r\nMAIL FROM:<x@y>\r\n", "a\r\n..\r\nMAIL FROM:<x@y>\r\n.\r\n"},
		{"smuggled between LFs", "a\n.\nMAIL FROM:<x@y>", "a\r\n..\r\nMAIL FROM:<x@y>\r\n.\r\n"},
		{"smuggled between CRs", "a\r.\rMAIL FROM:<x@y>", "a\r\n..\r\nMAIL FROM:<x@y>\r\n.\r\n"},
		{"smuggled after CRLF", "a\r\n.\r\nMAIL FROM:<x@y>", "a\r\n..\r\nMAIL FROM:<x@y>\r\n.\r\n"},
		{"ends in CR", "a\r", "a\r\n.\r\n"},
	} {
		var got strings.Builder
		if err := writeMessage(&got, []byte(c.raw)); err != nil || got.String() != c.want {
			t.Errorf("%s: %q, %v, want %q", c.name, got.String(), err, c.want)
		}
	}
}

func TestLargeMessage(t *testing.T) {
	s := (&fakeServer{offers: everything}).start(t)
	raw := strings.Repeat(strings.Repeat("x", 76)+"\r\n", 20_000)
	if err := Send(t.Context(), s.account(t), oauth.WithPassword("x"), "a@example.com", []string{"b@example.com"}, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	if s.data != raw+".\r\n" {
		t.Errorf("%d bytes arrived, want %d", len(s.data), len(raw)+3)
	}
}

func TestAddresses(t *testing.T) {
	s := (&fakeServer{offers: everything}).start(t)
	send := func(from string, to ...string) error {
		return Send(t.Context(), s.account(t), oauth.WithPassword("x"), from, to, []byte("x"))
	}
	wantError(t, send("ana@example.com"), apperr.Invalid, "Add at least one recipient.", "")
	for address, detail := range map[string]string{
		"":                             "Missing domain or user",
		"ana":                          "Missing domain or user",
		"a b@example.com":              "Invalid email user",
		"ana@exa mple.com":             "Invalid email domain",
		"a@b.com>\r\nRCPT TO:<c@d.com": "Invalid email user",
		"ana\r\n@example.com":          "Invalid email user",
		"\"a\r\nDATA\"@example.com":    "Invalid email user",
		"ana@example.com\r\nDATA":      "Invalid email domain",
		"ana@example.com\nDATA":        "Invalid email domain",
	} {
		wantError(t, send("ana@example.com", "bob@example.com", address), apperr.Invalid, "Invalid e-mail address.", detail)
		wantError(t, send(address, "bob@example.com"), apperr.Invalid, "Invalid e-mail address.", detail)
	}
	if got := s.sent(); len(got) > 0 {
		t.Errorf("the server was sent %q", got)
	}
}

func TestExtensions(t *testing.T) {
	mail := func(offers []string, from, to, raw string) (string, error) {
		s := (&fakeServer{offers: append([]string{"auth plain"}, offers...)}).start(t)
		err := Send(t.Context(), s.account(t), oauth.WithPassword("x"), from, []string{to}, []byte(raw))
		for _, line := range s.sent() {
			if strings.HasPrefix(line, "MAIL ") {
				return line, err
			}
		}
		return "", err
	}
	both := []string{"8bitmime", "SMTPUTF8"}
	for _, c := range []struct{ from, to, raw, want string }{
		{"a@example.com", "b@example.com", "x", "MAIL FROM:<a@example.com>"},
		{"a@example.com", "b@example.com", "é", "MAIL FROM:<a@example.com> BODY=8BITMIME"},
		{"a@example.com", "zoé@example.com", "x", "MAIL FROM:<a@example.com> SMTPUTF8"},
		{"zoé@example.com", "b@example.com", "é", "MAIL FROM:<zoé@example.com> SMTPUTF8 BODY=8BITMIME"},
	} {
		if got, err := mail(both, c.from, c.to, c.raw); err != nil || got != c.want {
			t.Errorf("%q, %v, want %q", got, err, c.want)
		}
	}
	const message = "Could not reach the outgoing server."
	_, err := mail([]string{"SMTPUTF8"}, "a@example.com", "b@example.com", "é")
	wantError(t, err, apperr.Network, message, "internal client error: Message contains non-ascii chars but server does not support 8BITMIME")
	_, err = mail([]string{"8BITMIME"}, "a@example.com", "zoé@example.com", "é")
	wantError(t, err, apperr.Network, message, "internal client error: Envelope contains non-ascii chars but server does not support SMTPUTF8")
}

func TestPasswordMechanisms(t *testing.T) {
	user, password := b64("ana@example.com"), b64("pa ss")
	for _, c := range []struct {
		offer string
		want  []string
	}{
		{"AUTH LOGIN PLAIN", []string{"AUTH PLAIN " + b64("\x00ana@example.com\x00pa ss")}},
		{"AUTH CRAM-MD5 LOGIN", []string{"AUTH LOGIN", user, password}},
	} {
		s := (&fakeServer{offers: []string{c.offer}, replies: map[string]string{
			"AUTH LOGIN": "334 VXNlcm5hbWU6", user: "334 UGFzc3dvcmQ6", password: "235 OK",
		}}).start(t)
		if err := Test(t.Context(), s.account(t), oauth.WithPassword("pa ss")); err != nil {
			t.Errorf("%s: %v", c.offer, err)
		}
		if got := s.sent(); !slices.Equal(got[1:len(got)-2], c.want) {
			t.Errorf("%s: sent %q, want %q", c.offer, got, c.want)
		}
	}
	for _, offer := range []string{"SIZE", "AUTH", "AUTH CRAM-MD5", "AUTH XOAUTH2"} {
		s := (&fakeServer{offers: []string{offer}}).start(t)
		wantError(t, Test(t.Context(), s.account(t), oauth.WithPassword("x")), apperr.Network,
			"Could not reach the outgoing server.", "internal client error: No compatible authentication mechanism was found")
	}
}

func TestRefusedPassword(t *testing.T) {
	for _, reply := range []string{
		"535 5.7.8 Error: authentication failed",
		"534 5.7.9 Application-specific password required",
		"454 4.7.0 Temporary authentication failure",
	} {
		s := (&fakeServer{offers: everything, replies: map[string]string{"AUTH": reply}}).start(t)
		wantError(t, Test(t.Context(), s.account(t), oauth.WithPassword("wrong")), apperr.Auth,
			"The outgoing server rejected the sign-in.", "error ("+reply[:3]+"): "+reply[4:])
	}
	s := (&fakeServer{offers: everything, replies: map[string]string{"AUTH": "421 4.3.2 Too many connections"}}).start(t)
	wantError(t, Test(t.Context(), s.account(t), oauth.WithPassword("x")), apperr.Server,
		"The outgoing server refused the message.", "transient error (421): 4.3.2 Too many connections")
	s = (&fakeServer{offers: everything, replies: map[string]string{"NOOP": "500 no"}}).start(t)
	wantError(t, Test(t.Context(), s.account(t), oauth.WithPassword("x")), apperr.Server,
		"The outgoing server did not accept the connection.", "")
}

// tokens gives "old" first and "new" after a refresh.
func tokens(t *testing.T) oauth.Credentials {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"access_token":"new","token_type":"Bearer","expires_in":3600}`))
	}))
	t.Cleanup(s.Close)
	provider := oauth.NewGeneric("Test", "client", "", oauth.Endpoints{AuthURL: s.URL + "/authorize", TokenURL: s.URL + "/token"}, nil)
	return oauth.WithTokens(oauth.NewTokenSource(provider, "refresh", &oauth.Grant{AccessToken: "old", ExpiresIn: time.Hour}, nil))
}

func token(value string) string {
	return "AUTH XOAUTH2 " + b64("user=ana@example.com\x01auth=Bearer "+value+"\x01\x01")
}

func TestTokenRefusedOnce(t *testing.T) {
	s := (&fakeServer{offers: everything, replies: map[string]string{
		token("old"): "334 " + b64(`{"status":"401","schemes":"bearer"}`), "": "535 5.7.8 No",
		"EHLO": "250-mail.test\r\n250-AUTH XOAUTH2\r\n250 SIZE", token("new"): "235 OK", "MAIL": "250 OK", "RCPT": "250 OK", "DATA": "354 go", "QUIT": "221 bye",
	}}).start(t)
	if err := Send(t.Context(), s.account(t), tokens(t), "ana@example.com", []string{"b@example.com"}, []byte("x")); err != nil {
		t.Fatal(err)
	}
	hello := "EHLO " + helloName()
	want := []string{hello, token("old"), "", "QUIT", hello, token("new"), "MAIL FROM:<ana@example.com>", "RCPT TO:<b@example.com>", "DATA", "QUIT"}
	if got := s.sent(); !slices.Equal(got, want) {
		t.Errorf("sent %q\nwant %q", got, want)
	}
}

func TestTokenRefused(t *testing.T) {
	for _, c := range []struct {
		name    string
		replies map[string]string
		message string
		code    string
		detail  string
		conns   int
	}{
		{"challenge", map[string]string{"AUTH": "334 " + b64(`{"status":"401"}`), "": "535 5.7.8 Bad token", "NOOP": "250 OK"},
			"The outgoing server refused the sign-in token.", oauth.CodeRejected, "permanent error (535): 5.7.8 Bad token", 2},
		{"scope", map[string]string{"AUTH": "334 " + b64(`{"status":"403"}`), "": "535 5.7.8 Bad token"},
			"The outgoing server says the sign-in lacks the mail permissions.", oauth.CodeScope, "535", 1},
		{"at once", map[string]string{"AUTH": "535 5.7.3 Authentication unsuccessful"},
			"The outgoing server refused the sign-in token.", oauth.CodeRejected, "5.7.3 Authentication unsuccessful", 2},
		{"hangs up", map[string]string{"AUTH": "334 e30=", "": ""},
			"The outgoing server refused the sign-in token.", oauth.CodeRejected, "", 2},
	} {
		c.replies["EHLO"] = "250-mail.test\r\n250 AUTH XOAUTH2"
		s := (&fakeServer{replies: c.replies}).start(t)
		err := Test(t.Context(), s.account(t), tokens(t))
		wantError(t, err, apperr.Auth, c.message, c.detail)
		if e := apperr.From(err); e.Code != c.code || s.conns != c.conns {
			t.Errorf("%s: code %q after %d connections, want %q and %d", c.name, e.Code, s.conns, c.code, c.conns)
		}
	}
	s := (&fakeServer{offers: []string{"AUTH PLAIN OAUTHBEARER"}}).start(t)
	err := Test(t.Context(), s.account(t), tokens(t))
	wantError(t, err, apperr.Auth, "The outgoing server does not offer OAuth sign-in (XOAUTH2).", "No compatible authentication mechanism")
	if e := apperr.From(err); e.Code != oauth.CodeUnsupported {
		t.Errorf("code %q", e.Code)
	}
}

// One refused recipient stops the message for all of them.
func TestRefusals(t *testing.T) {
	const refused = "The outgoing server refused the message."
	for _, c := range []struct {
		replies map[string]string
		kind    apperr.Kind
		message string
		detail  string
		last    string // command before QUIT
	}{
		{map[string]string{"MAIL": "550 5.7.1 Not yours"}, apperr.Server, refused, "permanent error (550): 5.7.1 Not yours", "MAIL FROM:<author@example.com>"},
		{map[string]string{"MAIL": "530 5.7.0 Authentication required"}, apperr.Auth, "The outgoing server rejected the sign-in.", "permanent error (530): 5.7.0 Authentication required", "MAIL FROM:<author@example.com>"},
		{map[string]string{"RCPT TO:<c@": "550-5.1.1 <c@example.com>:\r\n550-5.1.1 no such\r\n550 5.1.1 user"}, apperr.Server, refused, "permanent error (550): 5.1.1 <c@example.com>: no such user", "RCPT TO:<c@example.com>"},
		{map[string]string{"RCPT TO:<c@": "450 4.2.1 <Author@Example.com> is too fast"}, apperr.Server, refused, "transient error (450): 4.2.1 <Author@Example.com> is too fast", "RCPT TO:<c@example.com>"},
		{map[string]string{"DATA": "554 5.5.1 No valid recipients"}, apperr.Server, refused, "permanent error (554)", "DATA"},
		{map[string]string{".": "552 5.3.4 Too big"}, apperr.Server, refused, "permanent error (552): 5.3.4 Too big", "DATA"},
		{map[string]string{".": "554"}, apperr.Server, refused, "permanent error (554)", "DATA"},
	} {
		s := (&fakeServer{offers: everything, replies: c.replies}).start(t)
		err := Send(t.Context(), s.account(t), oauth.WithPassword("x"), "author@example.com",
			[]string{"b@example.com", "c@example.com", "d@example.com"}, []byte("x"))
		wantError(t, err, c.kind, c.message, c.detail)
		if got := s.sent(); got[len(got)-1] != "QUIT" || got[len(got)-2] != c.last {
			t.Errorf("%v: sent %q", c.replies, got)
		}
	}
}

// Only after the whole message is there a doubt about where it went.
func TestUnanswered(t *testing.T) {
	const message = "Could not reach the outgoing server."
	for _, c := range []struct {
		command, reply string
		kind           apperr.Kind
		message        string
		detail         string
		inDoubt        bool
	}{
		{".", "", apperr.Network, message, "response error: incomplete response", true},
		{".", "what", apperr.Network, message, "response error: invalid response", true},
		{".", "354 go on", apperr.Network, message, "response error: unexpected reply 354: go on", true},
		{".", "451 4.3.0 Later", apperr.Server, "The outgoing server refused the message.", "transient error (451): 4.3.0 Later", false},
		{"DATA", "", apperr.Network, message, "response error: incomplete response", false},
		{"RCPT", "", apperr.Network, message, "response error: incomplete response", false},
	} {
		s := (&fakeServer{offers: everything, replies: map[string]string{c.command: c.reply}}).start(t)
		err := Send(t.Context(), s.account(t), oauth.WithPassword("x"), "a@example.com", []string{"b@example.com"}, []byte("x"))
		wantError(t, err, c.kind, c.message, c.detail)
		if errors.Is(err, ErrUnanswered) != c.inDoubt {
			t.Errorf("%s answered %q: in doubt is %v", c.command, c.reply, !c.inDoubt)
		}
	}
}

// The user who gives up waiting does not know either.
func TestUnansweredWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := (&fakeServer{offers: everything, received: cancel}).start(t)
	err := Send(ctx, s.account(t), oauth.WithPassword("x"), "a@example.com", []string{"b@example.com"}, []byte("x"))
	wantError(t, err, apperr.Network, "Connection to the server failed.", "context canceled")
	if !errors.Is(err, ErrUnanswered) {
		t.Error("not in doubt")
	}
}

// A server that is still reading commands must not be sent the message.
func TestDataNeedsItsReply(t *testing.T) {
	s := (&fakeServer{offers: everything, replies: map[string]string{"DATA": "250 OK"}}).start(t)
	err := Send(t.Context(), s.account(t), oauth.WithPassword("x"), "a@example.com", []string{"b@example.com"}, []byte("MAIL FROM:<x@y>\r\n"))
	wantError(t, err, apperr.Network, "Could not reach the outgoing server.", "response error: unexpected reply 250: OK")
	if got := s.sent(); got[len(got)-1] != "DATA" {
		t.Errorf("sent %q", got)
	}
}

func TestBadReplies(t *testing.T) {
	const message = "Could not reach the outgoing server."
	for greeting, detail := range map[string]string{
		"hello":                             "response error: invalid response",
		"999 what":                          "response error: invalid response",
		"220_x":                             "response error: invalid response",
		"220-a\r\n221 b":                    "response error: invalid response",
		"354 go":                            "response error: unexpected reply 354: go",
		"220 " + strings.Repeat("x", 20000): "response error: SMTP response too large",
		strings.TrimSuffix(strings.Repeat("220-"+strings.Repeat("x", 1000)+"\r\n", 200), "\r\n"): "response error: SMTP response too large",
	} {
		s := (&fakeServer{greet: greeting}).start(t)
		wantError(t, Test(t.Context(), s.account(t), oauth.WithPassword("x")), apperr.Network, message, detail)
	}
	s := (&fakeServer{replies: map[string]string{"EHLO": ""}}).start(t)
	wantError(t, Test(t.Context(), s.account(t), oauth.WithPassword("x")), apperr.Network, message, "response error: incomplete response")
	s = (&fakeServer{greet: "554 5.3.2 Closed"}).start(t)
	wantError(t, Test(t.Context(), s.account(t), oauth.WithPassword("x")), apperr.Server, "The outgoing server refused the message.", "permanent error (554): 5.3.2 Closed")
}

func TestReplyText(t *testing.T) {
	for _, c := range []struct {
		code  int
		lines []string
		want  string
	}{
		{550, []string{"5.7.25 No PTR", "5.7.25 record", "5.7.2 for you"}, "5.7.25 No PTR record 5.7.2 for you"},
		{550, []string{"4.7.25 a", "4.7.25 b"}, "4.7.25 a 4.7.25 b"},
		{550, []string{"5.7 a", "5.7 b"}, "5.7 a 5.7 b"},
		{550, []string{" 5.7.25  a", "5.7.25   b"}, " 5.7.25  a b"},
		{550, []string{"", "b"}, " b"},
	} {
		if got := (reply{c.code, c.lines}).text(); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}

func TestTLS(t *testing.T) {
	config := testTLS(t)
	for _, implicit := range []bool{true, false} {
		s := (&fakeServer{offers: everything, config: config, implicit: implicit}).start(t)
		account := s.account(t)
		account.SMTP.AcceptInvalidCerts = true
		if err := Test(t.Context(), account, oauth.WithPassword("x")); err != nil {
			t.Fatalf("implicit %v: %v", implicit, err)
		}
		hello, auth := "EHLO "+helloName(), "AUTH PLAIN "+b64("\x00ana@example.com\x00x")
		want := []string{hello, auth, "NOOP", "QUIT"}
		if !implicit {
			want = []string{hello, "STARTTLS", hello, auth, "NOOP", "QUIT"}
		}
		if got := s.sent(); !slices.Equal(got, want) {
			t.Errorf("sent %q, want %q", got, want)
		}
		// A self-signed certificate is refused unless the account allows it.
		account.SMTP.AcceptInvalidCerts = false
		err := Test(t.Context(), account, oauth.WithPassword("x"))
		wantError(t, err, apperr.TLS, "Secure connection to the outgoing server failed.", "certificate")
	}
}

func TestStartTLSCannotBeSkipped(t *testing.T) {
	const message = "Secure connection to the outgoing server failed."
	// Somebody on the way took STARTTLS out of the reply.
	s := (&fakeServer{offers: everything}).start(t)
	account := s.account(t)
	account.SMTP.Security = model.SecurityStartTLS
	wantError(t, Test(t.Context(), account, oauth.WithPassword("x")), apperr.TLS, message, "STARTTLS is not supported on this server")
	if got := s.sent(); !slices.Equal(got, []string{"EHLO " + helloName(), "QUIT"}) {
		t.Errorf("sent %q", got)
	}
	// Or put a reply of their own before the handshake.
	s = (&fakeServer{offers: everything, config: testTLS(t), inject: "250 AUTH PLAIN\r\n"}).start(t)
	account = s.account(t)
	account.SMTP.AcceptInvalidCerts = true
	if err := Test(t.Context(), account, oauth.WithPassword("x")); !apperr.Is(err, apperr.TLS) {
		t.Errorf("%v", err)
	}
	if got := s.sent(); len(got) != 2 {
		t.Errorf("sent %q", got)
	}
}

// A server may think for minutes about a recipient, and longer about the
// whole message: sending it again too early would deliver it twice.
func TestPatience(t *testing.T) {
	for _, c := range []struct {
		name  string
		delay map[string]time.Duration // before the answer to a command
		after time.Duration            // when it fails; 0: it does not
	}{
		{"slow", map[string]time.Duration{"NOOP": 59 * time.Second, "MAIL": 4 * time.Minute, "RCPT": 4 * time.Minute, "DATA": 4 * time.Minute, ".": 9 * time.Minute}, 0},
		{"silent", map[string]time.Duration{"NOOP": time.Hour}, time.Minute},
		{"silent recipient", map[string]time.Duration{"RCPT": time.Hour}, 5 * time.Minute},
		{"silent about the message", map[string]time.Duration{".": time.Hour}, 10 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				here, there := net.Pipe()
				defer there.Close()
				go func() {
					r, inMessage := bufio.NewReader(there), false
					for {
						line, err := r.ReadString('\n')
						if err != nil {
							return
						}
						line = strings.TrimSpace(line)
						if inMessage && line != "." {
							continue
						}
						word, _, _ := strings.Cut(line, " ")
						select {
						case <-time.After(c.delay[word]):
						case <-t.Context().Done():
							return
						}
						if inMessage = word == "DATA"; inMessage {
							there.Write([]byte("354 go\r\n"))
						} else {
							there.Write([]byte("250 ok\r\n"))
						}
					}
				}()
				client := newClient(t.Context(), here)
				started := time.Now()
				_, err := client.command("NOOP")
				if err == nil {
					err = client.send("a@example.com", []string{"b@example.com"}, []byte("x"))
				}
				if took := time.Since(started); (err != nil) != (c.after > 0) || err != nil && took != c.after {
					t.Errorf("%v after %v, want %v", err, took, c.after)
				}
				client.close()
			})
		})
	}
}

func TestCancelled(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0") // accepts, and never greets
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	account := (&fakeServer{addr: l.Addr().String()}).account(t)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	wantError(t, Test(ctx, account, oauth.WithPassword("x")), apperr.Network, "The server did not answer in time.", "")
	if time.Since(started) > 5*time.Second {
		t.Error("it went on after the context ended")
	}
}

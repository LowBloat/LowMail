package sieve

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
)

// fakeServer answers each command with the text set for the longest prefix
// of it, "OK" by default, and notes what it was sent.
type fakeServer struct {
	capabilities string
	replies      map[string]string
	config       *tls.Config // for STARTTLS

	addr     *net.TCPAddr
	mu       sync.Mutex
	commands []string
}

const capabilities = "\"IMPLEMENTATION\" \"Test\"\r\n\"SASL\" \"PLAIN XOAUTH2 OAUTHBEARER\"\r\n\"sieve\" \"fileinto  vacation\"\r\n\"VERSION\"\r\nOK \"ready\"\r\n"

func (s *fakeServer) start(t *testing.T) *fakeServer {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.addr = l.Addr().(*net.TCPAddr)
	if s.capabilities == "" {
		s.capabilities = capabilities
	}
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
	r := bufio.NewReader(conn)
	conn.Write([]byte(s.capabilities))
	for {
		command, err := r.ReadString('\n')
		if err != nil {
			return
		}
		for {
			size, ok := literalSize(strings.TrimRight(command, "\r\n"))
			if !ok || !strings.HasSuffix(command, "+}\r\n") {
				break
			}
			data := make([]byte, size)
			for i := range data {
				data[i], _ = r.ReadByte()
			}
			rest, err := r.ReadString('\n')
			if err != nil {
				return
			}
			command += string(data) + rest
		}
		command = strings.TrimSuffix(command, "\r\n")
		s.mu.Lock()
		s.commands = append(s.commands, command)
		s.mu.Unlock()
		answer, best := "OK\r\n", -1
		for prefix, reply := range s.replies {
			if strings.HasPrefix(command, prefix) && len(prefix) > best {
				answer, best = reply, len(prefix)
			}
		}
		conn.Write([]byte(answer))
		switch {
		case command == "LOGOUT", answer == "":
			return
		case command == "STARTTLS" && s.config != nil:
			conn = tls.Server(conn, s.config)
			r = bufio.NewReader(conn)
			conn.Write([]byte(s.capabilities))
		}
	}
}

func (s *fakeServer) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.commands), func(c string) bool { return c == "LOGOUT" })
}

func (s *fakeServer) account() *model.AccountConfig {
	security := model.SecurityNone
	if s.config != nil {
		security = model.SecurityStartTLS
	}
	return &model.AccountConfig{
		Username: "ana@example.com",
		Sieve:    &model.Endpoint{Host: "127.0.0.1", Port: uint16(s.addr.Port), Security: security, AcceptInvalidCerts: true},
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func wantError(t *testing.T, err error, kind apperr.Kind, message, detail string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want %s %q", kind, message)
	}
	if e := apperr.From(err); e.Kind != kind || e.Message != message || !strings.Contains(e.Detail, detail) {
		t.Fatalf("got %s %q %q, want %s %q %q", e.Kind, e.Message, e.Detail, kind, message, detail)
	}
}

var signIn = `AUTHENTICATE "PLAIN" "` + b64("\x00ana@example.com\x00s3cret") + `"`

func TestSaveAndLoad(t *testing.T) {
	s := (&fakeServer{}).start(t)
	filters := newsletters()
	if err := Save(t.Context(), s.account(), oauth.WithPassword("s3cret"), filters); err != nil {
		t.Fatal(err)
	}
	script, _ := Generate(filters)
	onWire := strings.ReplaceAll(script, "\n", "\r\n")
	want := []string{signIn, `PUTSCRIPT "lowmail" ` + literal(onWire), `SETACTIVE "lowmail"`}
	if got := s.sent(); !slices.Equal(got, want) {
		t.Errorf("sent %q\nwant %q", got, want)
	}

	s = (&fakeServer{replies: map[string]string{
		"LISTSCRIPTS": "\"other\"\r\n{7}\r\nlowmail ACTIVE\r\nOK\r\n",
		"GETSCRIPT":   strings.Replace(literal(onWire), "+", "", 1) + "\r\nOK (WARNINGS) \"done\"\r\n",
	}}).start(t)
	state, err := Load(t.Context(), s.account(), oauth.WithPassword("s3cret"))
	if err != nil {
		t.Fatal(err)
	}
	if state.ForeignScript != nil || !slices.Equal(state.Extensions, []string{"fileinto", "vacation"}) {
		t.Errorf("%+v", state)
	}
	if again, _ := Generate(&state.Filters); again != script {
		t.Errorf("read back %+v", state.Filters)
	}
}

func TestForeignScript(t *testing.T) {
	s := (&fakeServer{replies: map[string]string{
		"LISTSCRIPTS":         "\"my \\\"one\\\"\" ACTIVE\r\n\"active\"\r\nOK\r\n",
		`GETSCRIPT "my \"one`: "{20}\r\nif \"a\\\\b\" {\r\n keep;}\r\nOK\r\n",
	}}).start(t)
	state, err := Load(t.Context(), s.account(), oauth.WithPassword("s3cret"))
	if err != nil {
		t.Fatal(err)
	}
	if model.Str(state.ForeignScript) != `my "one"` || model.Str(state.ForeignContent) != "if \"a\\\\b\" {\r\n keep;}" || len(state.Filters.Rules) > 0 {
		t.Errorf("%q %q %+v", model.Str(state.ForeignScript), model.Str(state.ForeignContent), state.Filters)
	}
	// One that cannot be read is still named.
	s = (&fakeServer{replies: map[string]string{"LISTSCRIPTS": "\"x\" active\r\nOK\r\n", "GETSCRIPT": "NO \"no\"\r\n"}}).start(t)
	if state, err = Load(t.Context(), s.account(), oauth.WithPassword("s3cret")); err != nil || model.Str(state.ForeignScript) != "x" || state.ForeignContent != nil {
		t.Errorf("%+v, %v", state, err)
	}
}

func TestRefusals(t *testing.T) {
	account := &model.AccountConfig{}
	_, err := Load(t.Context(), account, oauth.WithPassword("x"))
	wantError(t, err, apperr.Unsupported, "Filters are not available for this account.", "")
	for _, c := range []struct {
		replies map[string]string
		kind    apperr.Kind
		message string
		detail  string
	}{
		{map[string]string{"AUTH": "NO (AUTH-TOO-WEAK) \"Wrong \\\"password\\\"\"\r\n"}, apperr.Auth, "The filter server rejected the sign-in.", `Wrong "password"`},
		{map[string]string{"AUTH": "BYE \"Too many\"\r\n"}, apperr.Network, "The filter server closed the connection.", `"Too many"`},
		{map[string]string{"AUTH": ""}, apperr.Network, "The filter server closed the connection.", ""},
		{map[string]string{"PUT": "NO {5}\r\nline \r\n"}, apperr.Server, "The filter server refused the operation.", "line "},
		{map[string]string{"PUT": "NO\r\n"}, apperr.Server, "The filter server refused the operation.", ""},
		{map[string]string{"SETACTIVE": "no (QUOTA)\r\n"}, apperr.Server, "The filter server refused the operation.", "(QUOTA)"},
		{map[string]string{"PUT": "{999999999}\r\n"}, apperr.Server, "The filter server's answer is too long.", ""},
	} {
		s := (&fakeServer{replies: c.replies}).start(t)
		wantError(t, Save(t.Context(), s.account(), oauth.WithPassword("s3cret"), newsletters()), c.kind, c.message, c.detail)
	}
}

func TestEndlessAnswer(t *testing.T) {
	c := &client{r: bufio.NewReader(endless{}), conn: nullConn{}, ctx: t.Context(), budget: 1 << 20}
	if _, err := c.answer(); err != errTooLong {
		t.Errorf("%v", err)
	}
}

// Text comes back whole around its literals, however many there are.
func TestManyLiterals(t *testing.T) {
	const n = 200_000
	answer := "a {3}\r\n\"b{b {0}\r\n" + strings.Repeat("{0}\r\n", n) + " c\r\nOK\r\n"
	c := &client{r: bufio.NewReader(strings.NewReader(answer)), conn: nullConn{}, ctx: t.Context(), budget: maxAnswer}
	started := time.Now()
	lines, err := c.answer()
	if err != nil || len(lines) != 1 {
		t.Fatalf("%d lines, %v", len(lines), err)
	}
	if want := `a "\"b{"b ""` + strings.Repeat(`""`, n) + " c"; lines[0] != want {
		t.Errorf("%.40q, want %.40q", lines[0], want)
	}
	// The time must not grow with the square of the number.
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("took %v", took)
	}
}

type endless struct{}

func (endless) Read(b []byte) (int, error) { return copy(b, "\"a script\"\r\n"), nil }

type nullConn struct{ net.Conn }

func (nullConn) SetDeadline(time.Time) error { return nil }

func tokens(t *testing.T) oauth.Credentials {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"access_token":"new","token_type":"Bearer","expires_in":3600}`))
	}))
	t.Cleanup(s.Close)
	provider := oauth.NewGeneric("Test", "client", "", oauth.Endpoints{AuthURL: s.URL + "/authorize", TokenURL: s.URL + "/token"}, nil)
	return oauth.WithTokens(oauth.NewTokenSource(provider, "refresh", &oauth.Grant{AccessToken: "old", ExpiresIn: time.Hour}, nil))
}

func TestTokens(t *testing.T) {
	for _, m := range []struct {
		offered string
		used    oauth.Mechanism
		dummy   string
	}{{"PLAIN XOAUTH2 OAUTHBEARER", oauth.OAuthBearer, "AQ=="}, {"xoauth2", oauth.XOAuth2, ""}} {
		s := &fakeServer{capabilities: "\"SASL\" \"" + m.offered + "\"\r\nOK\r\n"}
		s.start(t)
		command := func(token string) string {
			first := m.used.InitialResponse("ana@example.com", token, "127.0.0.1", uint16(s.addr.Port))
			return `AUTHENTICATE "` + string(m.used) + `" "` + base64.StdEncoding.EncodeToString(first) + `"`
		}
		s.replies = map[string]string{
			command("old"): "\"" + b64(`{"status":"invalid_token"}`) + "\"\r\n", `"`: "NO \"Expired\"\r\n",
			"LISTSCRIPTS": "OK\r\n",
		}
		if _, err := Load(t.Context(), s.account(), tokens(t)); err != nil {
			t.Fatal(err)
		}
		want := []string{command("old"), `"` + m.dummy + `"`, command("new"), "LISTSCRIPTS"}
		if got := s.sent(); !slices.Equal(got, want) {
			t.Errorf("sent %q\nwant %q", got, want)
		}
	}
	for _, c := range []struct {
		replies map[string]string
		message string
		code    string
	}{
		{map[string]string{"AUTH": "NO \"Bad\"\r\n"}, "The filter server refused the sign-in token.", oauth.CodeRejected},
		{map[string]string{"AUTH": "{" + "20}\r\n" + b64(`{"status":"403"}`)[:20] + "\r\n", `"`: "NO\r\n"}, "The filter server refused the sign-in token.", oauth.CodeRejected},
		{map[string]string{"AUTH": "\"" + b64(`{"status":"insufficient_scope"}`) + "\"\r\n", `"`: "NO\r\n"},
			"The filter server says the sign-in lacks the mail permissions.", oauth.CodeScope},
	} {
		s := (&fakeServer{replies: c.replies}).start(t)
		_, err := Load(t.Context(), s.account(), tokens(t))
		wantError(t, err, apperr.Auth, c.message, "")
		if e := apperr.From(err); e.Code != c.code {
			t.Errorf("code %q, want %q", e.Code, c.code)
		}
	}
	s := (&fakeServer{replies: map[string]string{"AUTH": "\"e30=\"\r\n", `"`: "\"again\"\r\n"}}).start(t)
	_, err := Load(t.Context(), s.account(), tokens(t))
	wantError(t, err, apperr.Server, "Unexpected answer from the filter server.", "")
	s = (&fakeServer{capabilities: "OK\r\n"}).start(t)
	_, err = Load(t.Context(), s.account(), tokens(t))
	wantError(t, err, apperr.Auth, "The filter server does not offer OAuth sign-in (XOAUTH2 or OAUTHBEARER).", "")
	if e := apperr.From(err); e.Code != oauth.CodeUnsupported {
		t.Errorf("code %q", e.Code)
	}
}

func TestStartTLS(t *testing.T) {
	https := httptest.NewTLSServer(nil)
	defer https.Close()
	s := (&fakeServer{config: &tls.Config{Certificates: https.TLS.Certificates}}).start(t)
	account := s.account()
	if err := Save(t.Context(), account, oauth.WithPassword("s3cret"), newsletters()); err != nil {
		t.Fatal(err)
	}
	if got := s.sent(); len(got) != 4 || got[0] != "STARTTLS" || got[1] != signIn {
		t.Errorf("sent %q", got)
	}
	// A self-signed certificate is refused unless the account allows it.
	account.Sieve.AcceptInvalidCerts = false
	if err := Save(t.Context(), account, oauth.WithPassword("s3cret"), newsletters()); !apperr.Is(err, apperr.TLS) {
		t.Errorf("%v", err)
	}
	// Without STARTTLS on the server the password stays here.
	s = (&fakeServer{replies: map[string]string{"STARTTLS": "NO \"unknown\"\r\n"}}).start(t)
	account = s.account()
	account.Sieve.Security = model.SecurityStartTLS
	wantError(t, Save(t.Context(), account, oauth.WithPassword("s3cret"), newsletters()), apperr.Server, "The filter server refused the operation.", "unknown")
	if got := s.sent(); !slices.Equal(got, []string{"STARTTLS"}) {
		t.Errorf("sent %q", got)
	}
}

func TestCancelled(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0") // accepts, and says nothing
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	account := (&fakeServer{addr: l.Addr().(*net.TCPAddr)}).account()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err = Load(ctx, account, oauth.WithPassword("x"))
	wantError(t, err, apperr.Network, "The server did not answer in time.", "")
}

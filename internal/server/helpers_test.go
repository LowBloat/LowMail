package server

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/events"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/store"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// fakeClient is a mail client without a mailbox.
type fakeClient struct {
	options  service.Options
	bus      *events.Bus[model.MailEvent]
	watching atomic.Bool
	closed   atomic.Bool
	// onClose runs as the client closes, before its events end.
	onClose func()
	// answers are what Dispatch says, by method: a value or an error.
	answers map[string]any

	mu      sync.Mutex
	uploads []service.File
	file    service.File
}

func (c *fakeClient) Owner() string       { return c.options.Owner }
func (c *fakeClient) Store() *store.Store { return c.options.Store }
func (c *fakeClient) StartWatching()      { c.watching.Store(true) }
func (c *fakeClient) Info() service.AccountInfo {
	a := c.options.Account
	return service.AccountInfo{ID: a.ID, Email: a.Email, Name: a.Name, Filters: a.Sieve != nil}
}
func (c *fakeClient) Subscribe() (<-chan model.MailEvent, func()) { return c.bus.Subscribe() }

func (c *fakeClient) Close() {
	if c.closed.CompareAndSwap(false, true) {
		if c.onClose != nil {
			c.onClose()
		}
		c.bus.Close()
	}
}

func (c *fakeClient) Dispatch(ctx context.Context, method string, params jsontext.Value) (any, error) {
	if answer, ok := c.answers[method]; ok {
		if err, ok := answer.(error); ok {
			return nil, err
		}
		if f, ok := answer.(func(params string) any); ok {
			return f(string(params)), nil
		}
		return answer, nil
	}
	switch method {
	case "echo":
		return params, nil
	case "nothing":
		return nil, nil
	case "latin1":
		return map[string]string{"subject": "caf\xe9"}, nil
	case "wait":
		<-ctx.Done()
		return nil, ctx.Err()
	case "panic":
		panic("oops")
	}
	if kind, ok := strings.CutPrefix(method, "fail."); ok {
		return nil, apperr.New(apperr.Kind(kind), "It failed.").WithDetail("why")
	}
	return nil, apperr.NewNotFound("Unknown method: " + method)
}

func (c *fakeClient) AddUpload(filename, contentType string, data []byte) (model.Upload, error) {
	if len(data) > service.MaxUpload {
		return model.Upload{}, apperr.New(apperr.TooLarge, "Files can have at most 50 MB.")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.uploads = append(c.uploads, service.File{Name: filename, ContentType: contentType, Data: data})
	return model.Upload{ID: fmt.Sprint(len(c.uploads)), Filename: filename, ContentType: contentType, Size: uint64(len(data))}, nil
}

func (c *fakeClient) Attachment(ctx context.Context, folder string, uid uint32, part string) (service.File, error) {
	if folder != "INBOX" || uid != 7 || part != "2" {
		return service.File{}, apperr.NewNotFound("Not there.")
	}
	return c.file, nil
}

func (c *fakeClient) Raw(ctx context.Context, folder string, uid uint32) ([]byte, error) {
	return []byte("Subject: Oi\r\n\r\n" + strings.Repeat("Texto. ", 20)), nil
}

// webmail is a running server.
type webmail struct {
	t    *testing.T
	base string
	*Server
	// stop ends it as Ctrl+C does; served has the end.
	stop   context.CancelFunc
	served chan error

	mu      sync.Mutex
	clients []*fakeClient
}

// last is the mail client of the last sign-in.
func (e *webmail) last() *fakeClient {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.clients[len(e.clients)-1]
}

// fakeSignIn has no servers: a password is right when it is the user's name.
func (e *webmail) fakeSignIn(ctx context.Context, o service.Options) (mailClient, error) {
	name, _, _ := strings.Cut(o.Account.Email, "@")
	if o.Credentials.Password() != name {
		return nil, apperr.New(apperr.Auth, "Wrong user name or password.").WithDetail("no")
	}
	return e.open(o), nil
}

func (e *webmail) open(o service.Options) *fakeClient {
	c := &fakeClient{options: o, bus: events.NewBus[model.MailEvent](16)}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clients = append(e.clients, c)
	return c
}

func testConfig(t *testing.T) Config {
	return Config{
		Listen: netip.MustParseAddrPort("127.0.0.1:0"), DataDir: t.TempDir(), DefaultDomain: "lowmail.test", AllowedDomains: []string{"lowmail.test"},
		SessionIdle: 10 * time.Minute, ProductName: "LowMail", PoolSize: 2, SMTPAuth: true, WebPush: true, PushGuard: netx.LocalTest,
		IMAP: ServerTemplate{Host: "mail.lowmail.test"}, SMTP: ServerTemplate{Host: "mail.lowmail.test"}, Sieve: &ServerTemplate{Host: "mail.lowmail.test"},
	}
}

// prepare makes a server that does not listen yet, with fake mail clients.
func prepare(t *testing.T, config Config) *webmail {
	t.Helper()
	s, err := New(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := &webmail{t: t, Server: s, served: make(chan error, 1)}
	s.signIn = e.fakeSignIn
	return e
}

func (e *webmail) listen(l net.Listener) {
	ctx, stop := context.WithCancel(context.Background())
	e.stop, e.base = stop, "http://"+l.Addr().String()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		e.served <- e.serve(ctx, l)
	}()
	e.t.Cleanup(func() {
		stop()
		<-ended
		if err := e.Close(); err != nil {
			e.t.Error(err)
		}
	})
}

func start(t *testing.T, configure ...func(*Config)) *webmail {
	t.Helper()
	config := testConfig(t)
	for _, f := range configure {
		f(&config)
	}
	e := prepare(t, config)
	e.listen(local(t))
	return e
}

func local(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// browser keeps cookies and does not follow redirects.
type browser struct {
	t    *testing.T
	base string
	http *http.Client
}

func (e *webmail) browser() *browser {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Transport: &http.Transport{MaxConnsPerHost: 32}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	e.t.Cleanup(c.CloseIdleConnections)
	return &browser{e.t, e.base, c}
}

func (b *browser) cookies() []*http.Cookie {
	u, err := url.Parse(b.base)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.http.Jar.Cookies(u)
}

type reply struct {
	status int
	header http.Header
	body   string
}

// json is a field of a JSON answer, by its path: "account.email".
func (r reply) json(path string) string {
	v := jsontext.Value(r.body)
	for name := range strings.SplitSeq(path, ".") {
		var fields map[string]jsontext.Value
		if json.Unmarshal(v, &fields) != nil {
			return ""
		}
		v = fields[name]
	}
	var text string
	if json.Unmarshal(v, &text) == nil {
		return text
	}
	return string(v)
}

// do sends a request; headers are "Name: value", and the body may be a
// string, bytes, a reader or anything that becomes JSON.
func (b *browser) do(method, path string, body any, headers ...string) reply {
	b.t.Helper()
	resp := b.open(method, path, body, headers...)
	defer resp.Body.Close()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, path, err)
	}
	return reply{resp.StatusCode, resp.Header, string(text)}
}

func (b *browser) open(method, path string, body any, headers ...string) *http.Response {
	b.t.Helper()
	var reader io.Reader
	switch v := body.(type) {
	case nil:
	case io.Reader:
		reader = v
	case string:
		reader = strings.NewReader(v)
	case []byte:
		reader = bytes.NewReader(v)
	default:
		text, err := json.Marshal(v)
		if err != nil {
			b.t.Fatal(err)
		}
		reader = bytes.NewReader(text)
	}
	if !strings.HasPrefix(path, "http") {
		path = b.base + path
	}
	r, err := http.NewRequest(method, path, reader)
	if err != nil {
		b.t.Fatal(err)
	}
	for _, h := range headers {
		name, value, _ := strings.Cut(h, ": ")
		r.Header.Add(name, value)
	}
	resp, err := b.http.Do(r)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func (b *browser) get(path string, headers ...string) reply {
	b.t.Helper()
	return b.do("GET", path, nil, headers...)
}

// post sends JSON as the interface does.
func (b *browser) post(path string, body any, headers ...string) reply {
	b.t.Helper()
	return b.do("POST", path, body, append([]string{"X-LowMail: 1", "Content-Type: application/json"}, headers...)...)
}

type object = map[string]any

func (b *browser) login(user, password string) reply {
	b.t.Helper()
	return b.post("/api/login", object{"email": user, "password": password})
}

// as is a browser with a session of the user.
func (e *webmail) as(user string) *browser {
	e.t.Helper()
	b := e.browser()
	if r := b.login(user, user); r.status != http.StatusOK {
		e.t.Fatalf("signing in: %d %s", r.status, r.body)
	}
	return b
}

func (r reply) want(t *testing.T, status int, body string) {
	t.Helper()
	if r.status != status || r.body != body {
		t.Errorf("%d %q, not %d %q", r.status, r.body, status, body)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited too long for %s", what)
		}
	}
}

// openFor makes the client of a user without signing in.
func (e *webmail) openFor(owner string) *fakeClient { return e.open(service.Options{Owner: owner}) }

func decodeInto(t *testing.T, text string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), v); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
}

func itoa(n uint32) string { return strconv.FormatUint(uint64(n), 10) }

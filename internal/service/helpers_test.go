package service

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// The users of the test server.
const (
	alice = "alice@lowmail.test"
	bob   = "bob@lowmail.test"
)

// patience is how long a test waits for what happens in the background.
const patience = 20 * time.Second

// startServer starts the mail server for the tests, with the demo data.
func startServer(t *testing.T, configure ...func(*testserver.Config)) *testserver.Server {
	t.Helper()
	config := testserver.DefaultConfig()
	config.IMAPPort, config.SMTPPort, config.SievePort = 0, 0, 0
	for _, f := range configure {
		f(&config)
	}
	server, err := testserver.Start(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Shutdown)
	return server
}

func endpoint(at netip.AddrPort) model.Endpoint {
	return model.Endpoint{Host: at.Addr().String(), Port: at.Port(), Security: model.SecurityNone}
}

// options sign email in to server: a store in memory, three connections, no
// local copy, and no assistant, calendars or contacts sync.
func options(t *testing.T, server *testserver.Server, email string, change ...func(*Options)) Options {
	t.Helper()
	name, _, _ := strings.Cut(email, "@")
	o := Options{
		Account: model.AccountConfig{
			ID: email, Name: strings.ToUpper(name[:1]) + name[1:], Email: email, Username: email,
			IMAP: endpoint(server.IMAPAddr()), SMTP: endpoint(server.SMTPAddr()), Sieve: new(endpoint(server.SieveAddr())),
			SMTPAuth: true,
		},
		Credentials: oauth.WithPassword(name),
		Owner:       email,
		PoolSize:    3,
	}
	o.AI.Off, o.DAV.Off = true, true
	for _, f := range change {
		f(&o)
	}
	if o.Store == nil {
		o.Store = newStore(t)
	}
	return o
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Memory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// withCopy keeps a local copy in dir ("": in memory), as the desktop does.
func withCopy(dir string) func(*Options) {
	return func(o *Options) { o.Cache = &cache.Policy{Dir: dir, DefaultOn: true, OfflineStart: true} }
}

// open signs in; the client closes with the test.
func open(t *testing.T, o Options) *Client {
	t.Helper()
	c, err := SignIn(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// signIn is alice on a server of its own.
func signIn(t *testing.T, change ...func(*Options)) (*Client, *testserver.Server) {
	t.Helper()
	server := startServer(t)
	return open(t, options(t, server, alice, change...)), server
}

// unreachable is the address of a server that hangs up on everyone: a network
// error, without the seconds that Windows takes to refuse a connection.
func unreachable(t *testing.T) model.Endpoint {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	return endpoint(l.Addr().(*net.TCPAddr).AddrPort())
}

// between is a way to a server that shows heard what the client and the server
// say, before it arrives, and hangs up where heard says so.
func between(t *testing.T, to model.Endpoint, heard func(client bool, text string) (hangUp bool)) model.Endpoint {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	pass := func(from, to net.Conn, client bool) {
		defer from.Close()
		defer to.Close()
		b := make([]byte, 32<<10)
		for {
			n, err := from.Read(b)
			if err != nil || heard(client, string(b[:n])) {
				return
			}
			if _, err := to.Write(b[:n]); err != nil {
				return
			}
		}
	}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", net.JoinHostPort(to.Host, fmt.Sprint(to.Port)))
			if err != nil {
				client.Close()
				continue
			}
			go pass(client, server, true)
			go pass(server, client, false)
		}
	}()
	return endpoint(l.Addr().(*net.TCPAddr).AddrPort())
}

// must is the value of a call that has to work.
func must[T any](v T, err error) func(t *testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(describe(err))
		}
		return v
	}
}

// describe has all of an error, detail included.
func describe(err error) string {
	e := apperr.From(err)
	return strings.Join([]string{string(e.Kind), e.Message, e.Detail, e.Code}, " | ")
}

// wantError checks the kind of an error and that its message has text.
func wantError(t *testing.T, err error, kind apperr.Kind, text string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want %s %q", kind, text)
	}
	if e := apperr.From(err); e.Kind != kind || !strings.Contains(e.Message, text) {
		t.Fatalf("error %s, want %s %q", describe(err), kind, text)
	}
}

// rpc calls a method as the interface does, parameters and result through
// JSON.
func rpc[T any](t *testing.T, c *Client, method, params string) T {
	t.Helper()
	result, err := c.Dispatch(t.Context(), method, jsontext.Value(params))
	if err != nil {
		t.Fatalf("%s %s: %s", method, params, describe(err))
	}
	return through[T](t, result)
}

// through encodes v as JSON, as the shells do, and reads it as a T.
func through[T any](t *testing.T, v any) (out T) {
	t.Helper()
	b, err := json.Marshal(v, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &out, jsontext.AllowInvalidUTF8(true)); err != nil {
		t.Fatalf("%v in %s", err, b)
	}
	return out
}

// rpcError is the error of a call that has to fail.
func rpcError(t *testing.T, c *Client, method, params string) *apperr.Error {
	t.Helper()
	result, err := c.Dispatch(t.Context(), method, jsontext.Value(params))
	if err == nil {
		t.Fatalf("%s %s worked: %v", method, params, result)
	}
	return apperr.From(err)
}

// waitFor waits until done reports true. To wait for something the client
// announces, waitEvent is better.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(patience); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

// waitEvent returns the next event of type E that wanted accepts (nil: any).
// Subscribe before doing what causes it.
func waitEvent[E model.MailEvent](t *testing.T, events <-chan model.MailEvent, wanted func(E) bool) E {
	t.Helper()
	timeout := time.After(patience)
	for {
		select {
		case event, open := <-events:
			if !open {
				t.Fatalf("the client closed before a %T", *new(E))
			}
			if e, ok := event.(E); ok && (wanted == nil || wanted(e)) {
				return e
			}
		case <-timeout:
			t.Fatalf("waited in vain for a %T", *new(E))
		}
	}
}

// folderNames asks the server for the folders on a connection of the pool.
func folderNames(t *testing.T, c *Client) []string {
	t.Helper()
	list := must(c.withConn(t.Context(), twice, listFoldersOn))(t)
	var names []string
	for _, f := range list.Folders {
		names = append(names, f.DisplayPath)
	}
	return names
}

var ourGoroutine = regexp.MustCompile(`LowMail/internal/(service|scheduled|outbox|imap|smtp|sieve|dav|ai|cache|store)[./(]`)

// noGoroutines checks that nothing of the engine is running any more, besides
// the test itself. Not for parallel tests.
func noGoroutines(t *testing.T) {
	t.Helper()
	var left []string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		left = nil
		stacks := make([]byte, 1<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		// The first one is the test's.
		for _, stack := range strings.Split(string(stacks), "\n\n")[1:] {
			if ourGoroutine.MatchString(stack) && !strings.Contains(stack, "testing.tRunner") {
				left = append(left, stack)
			}
		}
		if left == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines left:\n%s", len(left), strings.Join(left, "\n\n"))
		}
	}
}

package server

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/model"
)

// pipes is a network inside the process, whose time is the test's.
type pipes struct {
	conns chan net.Conn
	once  sync.Once
}

func (p *pipes) Accept() (net.Conn, error) {
	c, ok := <-p.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (p *pipes) Close() error   { p.once.Do(func() { close(p.conns) }); return nil }
func (p *pipes) Addr() net.Addr { return &net.TCPAddr{} }

// wire is a client that writes and reads its connection by hand.
type wire struct {
	t *testing.T
	net.Conn
	r *bufio.Reader
}

func (p *pipes) dial(t *testing.T) *wire {
	client, server := net.Pipe()
	p.conns <- server
	t.Cleanup(func() { client.Close() })
	return &wire{t, client, bufio.NewReader(client)}
}

func (w *wire) send(text string) {
	w.t.Helper()
	if _, err := io.WriteString(w, text); err != nil {
		w.t.Fatal(err)
	}
}

func (w *wire) answer() *http.Response {
	w.t.Helper()
	r, err := http.ReadResponse(w.r, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

func (w *wire) text() (int, string) {
	w.t.Helper()
	r := w.answer()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.t.Fatal(err)
	}
	return r.StatusCode, string(body)
}

// closed waits for the server to hang up and returns how long that took.
func (w *wire) closed() time.Duration {
	w.t.Helper()
	started := time.Now()
	if rest, err := io.ReadAll(w.r); err != nil || len(rest) > 0 {
		w.t.Errorf("%q, %v instead of the end", rest, err)
	}
	return time.Since(started)
}

const post = "POST %s HTTP/1.1\r\nHost: x\r\nX-LowMail: 1\r\n"

// inBubble runs a test with a signed-in client, whose cookie header it gets.
func inBubble(t *testing.T, idle time.Duration, test func(t *testing.T, e *webmail, p *pipes, cookie string)) {
	synctest.Test(t, func(t *testing.T) {
		config := testConfig(t)
		config.SessionIdle = idle
		e := prepare(t, config)
		p := &pipes{conns: make(chan net.Conn)}
		e.listen(p)
		w := p.dial(t)
		const login = `{"email":"alice","password":"alice"}`
		w.send(fmt.Sprintf(post+"Connection: close\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", "/api/login", len(login), login))
		r := w.answer()
		io.Copy(io.Discard, r.Body)
		if r.StatusCode != 200 {
			t.Fatal(r.Status)
		}
		test(t, e, p, "Cookie: "+sessionCookie+"="+r.Cookies()[0].Value+"\r\n")
	})
}

func TestStreamKeepsTheSessionAlive(t *testing.T) {
	inBubble(t, 10*time.Minute, func(t *testing.T, e *webmail, p *pipes, cookie string) {
		w := p.dial(t)
		w.send("GET /api/events HTTP/1.1\r\nHost: x\r\n" + cookie + "\r\n")
		body := bufio.NewReader(w.answer().Body)
		next := func() string {
			line, err := body.ReadString('\n')
			if blank, _ := body.ReadString('\n'); err != nil || blank != "\n" {
				t.Fatalf("%q, %v", line, err)
			}
			return line
		}
		if got := next(); got != ": ping\n" {
			t.Errorf("%q", got)
		}
		for range 240 {
			started := time.Now()
			if got := next(); got != ": ping\n" || time.Since(started) != keepAlive {
				t.Fatalf("%q after %v", got, time.Since(started))
			}
		}
		if e.sessions.count() != 1 {
			t.Fatal("the session ended with its tab open")
		}
		// The session ends elsewhere: the stream stays, for the tab to learn
		// about it from its next request.
		for id := range e.sessions.byID {
			e.sessions.remove(id)
		}
		if got := next(); got != ": ping\n" {
			t.Errorf("%q", got)
		}
	})
}

func TestIdleSessionsEnd(t *testing.T) {
	inBubble(t, 10*time.Minute, func(t *testing.T, e *webmail, p *pipes, cookie string) {
		w := p.dial(t)
		w.send("GET /api/events HTTP/1.1\r\nHost: x\r\n" + cookie + "\r\n")
		w.answer()
		w.Close()
		time.Sleep(e.config.SessionIdle)
		if e.sessions.count() != 1 {
			t.Error("too early")
		}
		time.Sleep(reapEvery + keepAlive)
		synctest.Wait()
		if e.sessions.count() != 0 || !e.last().closed.Load() {
			t.Error("the session goes on")
		}
	})
}

func TestClientsThatStall(t *testing.T) {
	inBubble(t, 24*time.Hour, func(t *testing.T, e *webmail, p *pipes, cookie string) {
		between := func(what string, took, from, to time.Duration) {
			t.Helper()
			if took < from || took > to {
				t.Errorf("%s: %v", what, took)
			}
		}

		// Half a header.
		w := p.dial(t)
		w.send("GET / HTTP/1.1\r\nHost:")
		started := time.Now()
		io.Copy(io.Discard, w)
		between("a header", time.Since(started), 15*time.Second, 25*time.Second)

		// A connection nobody uses.
		w = p.dial(t)
		w.send("GET /healthz HTTP/1.1\r\nHost: x\r\n\r\n")
		w.text()
		between("an idle connection", w.closed(), 2*time.Minute, 4*time.Minute)

		// Someone who has not signed in gets little time in all, however
		// steady the drops are.
		w = p.dial(t)
		w.send(fmt.Sprintf(post+"Content-Type: application/json\r\nContent-Length: 1000\r\n\r\n", "/api/login"))
		started = time.Now()
		go func(conn net.Conn) {
			for {
				if _, err := io.WriteString(conn, " "); err != nil {
					return
				}
				time.Sleep(time.Second)
			}
		}(w.Conn)
		if status, text := w.text(); status != 408 {
			t.Errorf("a slow sign-in: %d %s", status, text)
		}
		between("a slow sign-in", time.Since(started), 25*time.Second, 45*time.Second)
		w.Close()

		// The same for the rest of a request that is refused at once, and
		// nothing at all for a client that asks first.
		w = p.dial(t)
		w.send(fmt.Sprintf(post+"Content-Type: multipart/form-data; boundary=x\r\nContent-Length: 1000\r\n\r\n", "/api/upload"))
		started = time.Now()
		if status, _ := w.text(); status != 401 {
			t.Errorf("status %d", status)
		}
		w.closed()
		between("an upload without a session", time.Since(started), strangerTimeout, strangerTimeout+time.Second)
		w = p.dial(t)
		w.send(fmt.Sprintf(post+"Expect: 100-continue\r\nContent-Type: multipart/form-data; boundary=x\r\nContent-Length: 1000\r\n\r\n", "/api/upload"))
		started = time.Now()
		if status, _ := w.text(); status != 401 {
			t.Errorf("status %d", status)
		}
		between("a polite upload without a session", time.Since(started), 0, 0)
		w.Close()

		// An upload that stops.
		w = p.dial(t)
		w.send(fmt.Sprintf(post+cookie+"Content-Type: multipart/form-data; boundary=x\r\nContent-Length: 1000\r\n\r\n--x\r\n", "/api/upload"))
		w.send("Content-Disposition: form-data; name=\"file\"; filename=\"a\"\r\n\r\nabc")
		started = time.Now()
		if status, text := w.text(); status != 413 {
			t.Errorf("a stalled upload: %d %s", status, text)
		}
		w.closed()
		between("a stalled upload", time.Since(started), stallTimeout, stallTimeout+time.Second)

		// A tab that no longer takes its events.
		w = p.dial(t)
		w.send("GET /api/events HTTP/1.1\r\nHost: x\r\n" + cookie + "\r\n")
		w.answer()
		if e.last().bus.Subscribers() != 2 {
			t.Error("nobody listens")
		}
		e.last().bus.Emit(model.EventNewMail{Folder: "INBOX"})
		time.Sleep(2 * stallTimeout)
		synctest.Wait()
		if n := e.last().bus.Subscribers(); n != 1 {
			t.Errorf("%d listeners after a stall", n)
		}
	})
}

// Browsers look at an answer once they have sent the whole request: one that
// is refused before is read to its end.
func TestRefusedRequestsAreReadWhole(t *testing.T) {
	e := start(t)
	session := ""
	for _, c := range e.as("alice").cookies() {
		session = "Cookie: " + c.String() + "\r\n"
	}
	const upload = "Content-Type: multipart/form-data; boundary=x\r\n"
	const file = "--x\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a\"\r\n\r\n"
	for _, c := range []struct {
		what, path, header, body string
		size, status             int
	}{
		{"a call after the session ended", "/api/rpc/echo", "Content-Type: application/json\r\n", `"`, 10 << 20, 401},
		{"an upload after the session ended", "/api/upload", upload, file, 10 << 20, 401},
		{"a call that is too large", "/api/rpc/echo", session + "Content-Type: application/json\r\n", `"`, maxCall + 5<<20, 413},
		{"an upload that is too large", "/api/upload", session + upload, file, maxUpload + 5<<20, 413},
		{"nowhere", "/nothing", "", "", 10 << 20, 405},
	} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(e.base, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		w := &wire{t, conn, bufio.NewReader(conn)}
		w.send(fmt.Sprintf(post+c.header+"Content-Length: %d\r\n\r\n%s", c.path, len(c.body)+c.size, c.body))
		if _, err := io.CopyN(conn, zeros{}, int64(c.size)); err != nil {
			t.Errorf("%s: %v", c.what, err)
		} else if status, text := w.text(); status != c.status {
			t.Errorf("%s: %d %s", c.what, status, text)
		}
		// The connection goes on.
		w.send("GET /healthz HTTP/1.1\r\nHost: x\r\n\r\n")
		if status, _ := w.text(); status != 200 {
			t.Errorf("after %s: %d", c.what, status)
		}
		conn.Close()
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

// Slow is fine as long as something moves.
func TestClientsThatAreSlow(t *testing.T) {
	inBubble(t, 24*time.Hour, func(t *testing.T, e *webmail, p *pipes, cookie string) {
		const pause = stallTimeout - 5*time.Second
		w := p.dial(t)
		started := time.Now()
		w.send(fmt.Sprintf(post+cookie+"Content-Type: application/json\r\nContent-Length: %d\r\n\r\n", "/api/rpc/echo", 2+20*1000))
		w.send(`"`)
		for range 20 {
			w.send(strings.Repeat("a", 1000))
			time.Sleep(pause)
		}
		w.send(`"`)
		if status, text := w.text(); status != 200 || len(text) != 2+20*1000 {
			t.Errorf("%d, %d bytes", status, len(text))
		}
		if time.Since(started) < 20*pause {
			t.Error("not slow at all")
		}

		// The same connection after a while, with a body the client asks
		// about first, and a large answer taken slowly.
		time.Sleep(2 * stallTimeout)
		text := `"` + strings.Repeat("b", 1<<20) + `"`
		w.send(fmt.Sprintf(post+cookie+"Expect: 100-continue\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", "/api/rpc/echo", len(text)))
		if r := w.answer(); r.StatusCode != 100 {
			t.Fatal(r.Status)
		}
		time.Sleep(pause)
		w.send(text)
		r := w.answer()
		var got strings.Builder
		for {
			n, err := io.CopyN(&got, r.Body, writeSize)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("after %d bytes, %d more: %v", got.Len(), n, err)
			}
			time.Sleep(pause / 2)
		}
		if got.String() != text {
			t.Errorf("%d bytes", got.Len())
		}
		w.Close()

		// The call itself may take long too.
		w = p.dial(t)
		w.send(fmt.Sprintf(post+cookie+"Content-Length: 0\r\n\r\n", "/api/rpc/wait"))
		time.Sleep(5 * time.Minute)
		w.Close()
	})
}

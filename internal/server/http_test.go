package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/andybalholm/brotli"
)

func TestSignInAndCSRF(t *testing.T) {
	e := start(t)
	b := e.browser()
	r := b.get("/api/config")
	if r.status != 200 || r.json("domain") != "lowmail.test" || r.json("productName") != "LowMail" || r.json("filters") != "true" ||
		r.json("push") != "true" || r.json("oauth") != "[]" || r.json("version") == "" {
		t.Errorf("%d %s", r.status, r.body)
	}

	// No CSRF header: refused before anything else.
	const refused = `{"kind":"invalid","message":"Missing request header."}`
	b.do("POST", "/api/login", `{"email":"alice","password":"alice"}`, "Content-Type: application/json").want(t, 403, refused)
	b.do("PUT", "/api/config", nil).want(t, 403, refused)

	for _, c := range []struct {
		email, password string
		status          int
		body            string
	}{
		{" ", "x", 400, `{"kind":"invalid","message":"Enter your e-mail address."}`},
		{"@lowmail.test", "x", 400, `{"kind":"invalid","message":"Enter your full e-mail address."}`},
		{"alice", "", 400, `{"kind":"invalid","message":"Enter your password."}`},
		{"x@evil.example", "x", 400, `{"kind":"invalid","message":"This server does not handle that domain."}`},
		{"alice", "wrong", 401, `{"kind":"auth","message":"Wrong user name or password.","detail":"no"}`},
	} {
		b.login(c.email, c.password).want(t, c.status, c.body)
	}

	// Not signed in yet.
	const ended = `{"kind":"sessionExpired","message":"Your session ended. Sign in again."}`
	b.post("/api/rpc/echo", object{}).want(t, 401, ended)
	b.get("/api/session").want(t, 401, ended)
	b.get("/api/session", "Cookie: lowmail_session=made-up").want(t, 401, ended)

	r = b.login(" Alice@LowMail.test", "alice")
	const account = `{"account":{"id":"alice@lowmail.test","email":"alice@lowmail.test","name":"","capabilities":[],"filters":true}}`
	r.want(t, 200, account)
	cookie := r.header.Get("Set-Cookie")
	value, attributes, _ := strings.Cut(strings.TrimPrefix(cookie, "lowmail_session="), "; ")
	if len(value) != 43 || attributes != "Path=/; HttpOnly; SameSite=Strict" {
		t.Errorf("cookie %s", cookie)
	}
	b.get("/api/session").want(t, 200, account)
	b.post("/api/rpc/no.such", object{}).want(t, 404, `{"kind":"notFound","message":"Unknown method: no.such"}`)

	r = b.post("/api/logout", nil)
	r.want(t, 200, "{}")
	if got := r.header.Get("Set-Cookie"); got != "lowmail_session=; Path=/; Max-Age=0" {
		t.Errorf("cookie %s", got)
	}
	if !e.last().closed.Load() || e.sessions.count() != 0 {
		t.Error("the session goes on")
	}
	b.get("/api/session").want(t, 401, ended)
	if r = b.post("/api/logout", nil); r.status != 200 || r.header.Get("Set-Cookie") != "" {
		t.Errorf("%d %v", r.status, r.header)
	}
}

func TestSecureCookies(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		setting   *bool
		forwarded string
		secure    bool
	}{{nil, "", false}, {nil, "http", false}, {nil, "HTTPS", true}, {&yes, "", true}, {&no, "https", false}} {
		e := start(t, func(config *Config) { config.SecureCookies = c.setting })
		r := e.browser().post("/api/login", object{"email": "alice", "password": "alice"}, "X-Forwarded-Proto: "+c.forwarded)
		if got := strings.Contains(r.header.Get("Set-Cookie"), "; Secure"); got != c.secure {
			t.Errorf("%+v: %s", c, r.header.Get("Set-Cookie"))
		}
	}
}

func TestPasswordGuessingIsSlowedDown(t *testing.T) {
	e := start(t)
	b := e.browser()
	for i := range 10 {
		want := 401
		if i >= maxFailsPerUser {
			want = 429
		}
		if r := b.login("bob", "nope"); r.status != want {
			t.Errorf("try %d: %d %s", i, r.status, r.body)
		}
	}
	// Even the right password waits; other users do not.
	b.login("bob", "bob").want(t, 429, `{"kind":"auth","message":"Too many failed attempts. Wait a few minutes and try again."}`)
	e.as("alice")
	// Unless it is always the same address that fails.
	for i := range maxFailsPerIP {
		b.login(fmt.Sprintf("user%d", i), "nope")
	}
	if r := b.login("alice", "alice"); r.status != 429 {
		t.Errorf("%d %s", r.status, r.body)
	}
}

func TestPasswordsGuessedAtOnce(t *testing.T) {
	e := start(t)
	const guesses = 3 * maxFailsPerUser
	var tried atomic.Int32
	release := make(chan struct{})
	e.signIn = func(ctx context.Context, o service.Options) (mailClient, error) {
		tried.Add(1)
		<-release
		return e.fakeSignIn(ctx, o)
	}
	answers := make(chan int, guesses)
	for range guesses {
		go func() { answers <- e.browser().login("bob", "nope").status }()
	}
	// The mail server answers none before all had the time to come.
	eventually(t, "the first guesses", func() bool { return tried.Load() >= maxFailsPerUser })
	time.Sleep(50 * time.Millisecond)
	close(release)
	count := map[int]int{}
	for range guesses {
		count[<-answers]++
	}
	if tried.Load() != maxFailsPerUser || count[401] != maxFailsPerUser || count[429] != guesses-maxFailsPerUser {
		t.Errorf("tried %d times: %v", tried.Load(), count)
	}
	// A name of any length is not remembered.
	if r := e.browser().login(strings.Repeat("a", maxLogin), "nope"); r.status != 413 {
		t.Errorf("%d %s", r.status, r.body)
	}
}

func TestSignInsThatPanicAreOver(t *testing.T) {
	e := start(t)
	e.signIn = func(context.Context, service.Options) (mailClient, error) { panic("oops") }
	b := e.browser()
	for range maxFailsPerUser {
		if r := b.login("bob", "bob"); r.status != 500 {
			t.Fatalf("%d %s", r.status, r.body)
		}
	}
	// One that is not over makes the next ones wait.
	if len(e.limiter.trying) != 0 {
		t.Fatal(e.limiter.trying)
	}
	e.signIn = e.fakeSignIn
	if r := b.login("bob", "bob"); r.status != 200 {
		t.Errorf("%d %s", r.status, r.body)
	}
}

func TestClientIP(t *testing.T) {
	for _, c := range []struct {
		trust     bool
		forwarded []string
		want      string
	}{
		{false, []string{"203.0.113.9"}, "192.0.2.1"},
		{true, nil, "192.0.2.1"},
		{true, []string{"203.0.113.9"}, "203.0.113.9"},
		// Only the last one is the proxy's word.
		{true, []string{"198.51.100.1, 203.0.113.9"}, "203.0.113.9"},
		{true, []string{"198.51.100.1", "203.0.113.9"}, "203.0.113.9"},
		{true, []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
		{true, []string{"2001:db8::1"}, "2001:db8::1"},
		{true, []string{"203.0.113.9, unknown"}, "192.0.2.1"},
	} {
		s := &Server{config: Config{TrustProxy: c.trust}}
		r := &http.Request{RemoteAddr: "[::ffff:192.0.2.1]:4000", Header: http.Header{"X-Forwarded-For": c.forwarded}}
		if got := s.clientIP(r); got.String() != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	e := start(t)
	b := e.browser()
	for _, path := range []string{"/healthz", "/", "/api/config", "/api/session", "/api/nope", "/assets/nope.js"} {
		h := b.get(path).header
		for name, want := range map[string]string{
			"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer",
			"Permissions-Policy": "camera=(), microphone=(), geolocation=(), interest-cohort=()",
		} {
			if got := h.Get(name); got != want {
				t.Errorf("%s: %s: %q", path, name, got)
			}
		}
		if api := path == "/api/config" || path == "/api/session"; api != (h.Get("Cache-Control") == "no-store") {
			t.Errorf("%s: Cache-Control: %q", path, h.Get("Cache-Control"))
		}
	}
	r := b.get("/healthz")
	r.want(t, 200, "ok")
	if r.header.Get("Content-Type") != "text/plain; charset=utf-8" || r.header.Get("Vary") != "" {
		t.Errorf("%v", r.header)
	}
}

func TestMethodsAndPaths(t *testing.T) {
	e := start(t)
	b := e.as("alice")
	page := b.get("/")
	for _, c := range []struct {
		method, path string
		status       int
		allow        string
	}{
		{"GET", "/api/login", 405, "POST"},
		{"HEAD", "/api/login", 405, "POST"},
		{"OPTIONS", "/api/login", 405, "POST"},
		{"POST", "/api/config", 405, "GET,HEAD"},
		{"DELETE", "/api/rpc/echo", 405, "POST"},
		{"POST", "/healthz", 405, "GET,HEAD"},
		{"HEAD", "/healthz", 200, ""},
		{"HEAD", "/api/config", 200, ""},
		// The rest is the interface's.
		{"POST", "/", 405, "GET,HEAD"},
		{"POST", "/api/nope", 405, "GET,HEAD"},
		{"POST", "/api/rpc/", 405, "GET,HEAD"},
		{"POST", "/api/rpc/a/b", 405, "GET,HEAD"},
		{"POST", "//api/config", 405, "GET,HEAD"},
		{"POST", "/x/../api/config", 405, "GET,HEAD"},
	} {
		r := b.do(c.method, c.path, nil, "X-LowMail: 1")
		if r.status != c.status || r.header.Get("Allow") != c.allow || c.status == 405 && r.body != "" {
			t.Errorf("%s %s: %d %v %q", c.method, c.path, r.status, r.header, r.body)
		}
	}
	for _, path := range []string{"//", "/api", "/api/", "/api/nope", "/api/./config", "/healthz/", "/mail/INBOX", "/%2e%2e/etc/passwd", "/a%00b"} {
		b.get(path).want(t, page.status, page.body)
	}
	// An escaped name of a method is still that method.
	b.do("POST", "/api/rpc/%65cho", nil, "X-LowMail: 1").want(t, 200, "{}")
}

func TestCalls(t *testing.T) {
	e := start(t)
	b := e.as("alice")
	b.post("/api/rpc/echo", `{"a":[1,"é"]}`).want(t, 200, `{"a":[1,"é"]}`)
	b.post("/api/rpc/echo", ` null `).want(t, 200, `{}`)
	b.do("POST", "/api/rpc/echo", nil, "X-LowMail: 1").want(t, 200, `{}`)
	b.post("/api/rpc/nothing", object{}).want(t, 200, `null`)
	b.post("/api/rpc/latin1", object{}).want(t, 200, "{\"subject\":\"caf\uFFFD\"}")
	for kind, status := range map[string]int{
		"auth": 401, "sessionExpired": 401, "invalid": 400, "notFound": 404, "tooLarge": 413, "unsupported": 501, "server": 422,
		"network": 502, "tls": 502, "internal": 500,
	} {
		b.post("/api/rpc/fail."+kind, object{}).want(t, status, `{"kind":"`+kind+`","message":"It failed.","detail":"why"}`)
	}

	// A large message with its pictures goes through; a larger one does not.
	big := `"` + strings.Repeat("a", 40<<20) + `"`
	if r := b.post("/api/rpc/echo", big); r.status != 200 || len(r.body) != len(big) {
		t.Errorf("%d, %d bytes", r.status, len(r.body))
	}
	const tooLong = "Failed to buffer the request body: length limit exceeded"
	b.post("/api/rpc/echo", strings.Repeat(" ", maxCall+1)).want(t, 413, tooLong)
	b.post("/api/rpc/echo", io.MultiReader(strings.NewReader(strings.Repeat(" ", maxCall+1)))).want(t, 413, tooLong)
}

func TestBadBodies(t *testing.T) {
	e := start(t)
	alice := e.as("alice")
	const syntax, shape = "Failed to parse the request body as JSON: ", "Failed to deserialize the JSON body into the target type: "
	const contentType = "Expected request with `Content-Type: application/json`"
	for _, c := range []struct {
		path, contentType, body string
		status                  int
		answer                  string
	}{
		{"/api/login", "", "{}", 415, contentType},
		{"/api/login", "text/plain", "{}", 415, contentType},
		{"/api/rpc/echo", "application/x-www-form-urlencoded", "{}", 415, contentType},
		{"/api/login", "application/json", "", 400, syntax},
		{"/api/login", "application/json", "{", 400, syntax},
		{"/api/login", "application/json", `{"email":"a","password":"b"} x`, 400, syntax},
		{"/api/login", "application/json", `{"email":"a"}`, 422, shape + "missing field `password`"},
		{"/api/login", "application/json; charset=utf-8", `{"password":"a"}`, 422, shape},
		{"/api/login", "application/vnd.x+json", `{"email":1,"password":"b"}`, 422, shape + `unexpected number at "/email"`},
		{"/api/login", "application/json", `[]`, 422, shape},
		{"/api/login", "application/json", strings.Repeat(" ", maxSmall+1), 413, "Failed to buffer the request body: length limit exceeded"},
		{"/api/rpc/echo", "application/json", "", 400, syntax},
		{"/api/rpc/echo", "application/json", "{]", 400, syntax},
		{"/api/push/status", "application/json", "{}", 422, shape},
		{"/api/push/unsubscribe", "application/json", "{}", 422, shape},
		{"/api/push/subscribe", "application/json", `{"endpoint":"x"}`, 422, shape + "missing field `keys`"},
	} {
		headers := []string{"X-LowMail: 1"}
		if c.contentType != "" {
			headers = append(headers, "Content-Type: "+c.contentType)
		}
		r := alice.do("POST", c.path, c.body, headers...)
		if r.status != c.status || !strings.HasPrefix(r.body, c.answer) || r.header.Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("%s %.40q: %d %s", c.path, c.body, r.status, r.body)
		}
	}
	// Fields nobody asked for are fine.
	if r := e.browser().login("alice", "alice"); r.status != 200 {
		t.Error(r.body)
	}
	r := e.browser().post("/api/login", object{"email": "alice", "password": "alice", "remember": true})
	if r.status != 200 {
		t.Error(r.body)
	}
}

// form is a multipart body with a file for each name.
func form(files ...[3]string) (body []byte, contentType string) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, f := range files {
		h := textproto.MIMEHeader{"Content-Disposition": {`form-data; name="file"; filename="` + f[0] + `"`}}
		if f[1] != "" {
			h.Set("Content-Type", f[1])
		}
		p, _ := w.CreatePart(h)
		io.WriteString(p, f[2])
	}
	w.Close()
	return b.Bytes(), "Content-Type: " + w.FormDataContentType()
}

func TestUploads(t *testing.T) {
	e := start(t)
	b := e.as("alice")
	upload := func(body any, headers ...string) reply {
		t.Helper()
		return b.do("POST", "/api/upload", body, append(headers, "X-LowMail: 1")...)
	}
	body, contentType := form([3]string{"nota fiscal.txt", "text/plain", "conteudo"}, [3]string{"relatório ação.pdf", "application/pdf", "\x00\xff"},
		[3]string{`../a/b \"c\".txt`, "", ""})
	upload(body, contentType).want(t, 200, `{"uploads":[{"id":"1","filename":"nota fiscal.txt","contentType":"text/plain","size":8},`+
		`{"id":"2","filename":"relatório ação.pdf","contentType":"application/pdf","size":2},`+
		`{"id":"3","filename":"../a/b \"c\".txt","contentType":"","size":0}]}`)
	if got := e.last().uploads; string(got[0].Data) != "conteudo" || string(got[1].Data) != "\x00\xff" {
		t.Errorf("%q", got)
	}
	body, contentType = form()
	upload(body, contentType).want(t, 200, `{"uploads":[]}`)
	upload("--x\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\nabc\r\n--x--\r\n", "Content-Type: multipart/form-data; boundary=x").
		want(t, 200, `{"uploads":[{"id":"4","filename":"file","contentType":"","size":3}]}`)

	const boundary = "Invalid `boundary` for `multipart/form-data` request"
	upload("x").want(t, 400, boundary)
	upload("x", "Content-Type: application/json").want(t, 400, boundary)
	upload("x", "Content-Type: multipart/form-data").want(t, 400, boundary)
	for _, c := range []struct {
		body   string
		status int
		answer string
	}{
		{"", 400, `{"kind":"invalid","message":"The upload was interrupted."`},
		{"nonsense", 400, `{"kind":"invalid","message":"The upload was interrupted."`},
		{"--x\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a\"\r\n\r\nabc", 413,
			`{"kind":"tooLarge","message":"The file is too large or the upload was interrupted."`},
	} {
		if r := upload(c.body, "Content-Type: multipart/form-data; boundary=x"); r.status != c.status || !strings.HasPrefix(r.body, c.answer) {
			t.Errorf("%q: %d %s", c.body, r.status, r.body)
		}
	}
}

func TestLargeUploads(t *testing.T) {
	e := start(t)
	b := e.as("alice")
	size := func(n int) (any, string) {
		body, contentType := form([3]string{"a.bin", "application/octet-stream", strings.Repeat("a", n)})
		return body, contentType
	}
	body, contentType := size(service.MaxUpload)
	if r := b.do("POST", "/api/upload", body, contentType, "X-LowMail: 1"); r.status != 200 {
		t.Errorf("the largest file: %d %s", r.status, r.body)
	}
	body, contentType = size(service.MaxUpload + 1)
	b.do("POST", "/api/upload", body, contentType, "X-LowMail: 1").want(t, 413, `{"kind":"tooLarge","message":"Files can have at most 50 MB."}`)
	body, contentType = size(maxUpload)
	for _, reader := range []any{body, io.MultiReader(bytes.NewReader(body.([]byte)))} {
		if r := b.do("POST", "/api/upload", reader, contentType, "X-LowMail: 1", "Expect: 100-continue"); r.status != 413 ||
			!strings.HasPrefix(r.body, `{"kind":"tooLarge","message":"The file is too large or the upload was interrupted."`) {
			t.Errorf("%d %s", r.status, r.body)
		}
	}
}

func TestDownloads(t *testing.T) {
	e := start(t)
	b := e.as("alice")
	const sandbox = "sandbox; default-src 'none'; img-src data:; media-src 'self'; style-src 'unsafe-inline'"
	const path = "/api/download/attachment?folder=INBOX&uid=7&part=2"
	for _, c := range []struct {
		file, contentType, inline string
		served, disposition, csp  string
	}{
		{"nota fiscal.txt", "text/plain", "", "application/octet-stream", `attachment; filename="nota fiscal.txt"; filename*=UTF-8''nota%20fiscal%2Etxt`, sandbox},
		{"a.txt", "text/plain", "&inline=0", "application/octet-stream", `attachment; filename="a.txt"; filename*=UTF-8''a%2Etxt`, sandbox},
		{"a.txt", "Text/Plain", "&inline=1", "text/plain; charset=utf-8", `inline; filename="a.txt"; filename*=UTF-8''a%2Etxt`, sandbox},
		{"a.png", "image/png", "&inline=1", "image/png", `inline; filename="a.png"; filename*=UTF-8''a%2Epng`, sandbox},
		{"a.mp4", "video/mp4", "&inline=1", "video/mp4", `inline; filename="a.mp4"; filename*=UTF-8''a%2Emp4`, sandbox},
		{"a.pdf", "application/pdf", "&inline=1", "application/pdf", `inline; filename="a.pdf"; filename*=UTF-8''a%2Epdf`, ""},
		// Nothing that runs is shown.
		{"a.html", "text/html", "&inline=1", "application/octet-stream", `attachment; filename="a.html"; filename*=UTF-8''a%2Ehtml`, sandbox},
		{"a.svg", "image/svg+xml", "&inline=1", "application/octet-stream", `attachment; filename="a.svg"; filename*=UTF-8''a%2Esvg`, sandbox},
		{"a", "audio/x\r\nx-evil: 1", "&inline=1", "application/octet-stream", `inline; filename="a"; filename*=UTF-8''a`, sandbox},
		// Names are only names.
		{"ação \"x\"\\\r\n.txt", "", "", "application/octet-stream",
			`attachment; filename="a__o _x____.txt"; filename*=UTF-8''a%C3%A7%C3%A3o%20%22x%22%5C%0D%0A%2Etxt`, sandbox},
	} {
		e.last().file = service.File{Name: c.file, ContentType: c.contentType, Data: []byte("conteudo")}
		r := b.get(path + c.inline)
		r.want(t, 200, "conteudo")
		h := r.header
		if h.Get("Content-Type") != c.served || h.Get("Content-Disposition") != c.disposition || h.Get("Content-Security-Policy") != c.csp ||
			h.Get("Cache-Control") != "no-store" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Length") != "8" || h.Get("X-Evil") != "" {
			t.Errorf("%s: %v", c.file, h)
		}
	}
	if _, params, err := mime.ParseMediaType(disposition("attachment", "ação 😀.txt")); err != nil || params["filename"] != "ação 😀.txt" {
		t.Errorf("%v, %v", params, err)
	}

	const query = "Failed to deserialize query string: "
	for path, answer := range map[string]string{
		"/api/download/attachment":                                      query + "missing field `folder`",
		"/api/download/attachment?folder=INBOX&uid=7":                   query + "missing field `part`",
		"/api/download/attachment?folder=INBOX&uid=x&part=2":            query + "uid: not a number",
		"/api/download/attachment?folder=INBOX&uid=-7&part=2":           query + "uid: not a number",
		"/api/download/attachment?folder=INBOX&uid=4294967296&part=2":   query + "uid: not a number",
		"/api/download/attachment?folder=INBOX&uid=7&part=2&part=3":     query + "duplicate field `part`",
		"/api/download/attachment?folder=INBOX&uid=7&part=2&inline=x":   query + "inline: not a number",
		"/api/download/attachment?folder=INBOX&uid=7&part=2&inline=999": query + "inline: not a number",
		"/api/download/message?folder=INBOX":                            query + "missing field `uid`",
	} {
		b.get(path).want(t, 400, answer)
	}
	b.get("/api/download/attachment?folder=INBOX&uid=8&part=2").want(t, 404, `{"kind":"notFound","message":"Not there."}`)

	r := b.get("/api/download/message?folder=INBOX&uid=7")
	if r.status != 200 || !strings.HasPrefix(r.body, "Subject: Oi") || r.header.Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(r.header.Get("Content-Disposition"), "attachment; ") || r.header.Get("Content-Security-Policy") != sandbox {
		t.Errorf("%d %v %s", r.status, r.header, r.body)
	}

	if _, err := e.store.SaveContact("alice@lowmail.test", model.Contact{Name: "Bruno", Emails: []string{"bruno@example.com"}}); err != nil {
		t.Fatal(err)
	}
	r = b.get("/api/download/contacts")
	if r.status != 200 || !strings.HasPrefix(r.body, "BEGIN:VCARD") || !strings.Contains(r.body, "bruno@example.com") ||
		r.header.Get("Content-Type") != "text/vcard; charset=utf-8" ||
		r.header.Get("Content-Disposition") != `attachment; filename="contacts.vcf"; filename*=UTF-8''contacts%2Evcf` {
		t.Errorf("%d %v %s", r.status, r.header, r.body)
	}
	// Another browser without the cookie cannot download.
	if r := e.browser().get(path); r.status != 401 {
		t.Errorf("%d %s", r.status, r.body)
	}
}

func TestCompression(t *testing.T) {
	e := start(t)
	b := e.as("alice")
	text := `"` + strings.Repeat("abc ", 5000) + `"`
	for _, c := range []struct{ accept, encoding string }{
		{"gzip, deflate, br, zstd", "br"}, {"gzip", "gzip"}, {"GZIP;q=0.5, br;q=0.1", "gzip"}, {"br;q=0, gzip;q=0", ""}, {"identity", ""},
		{"zstd, *", ""}, {"identity, gzip;q=0.5", ""}, {"br;q=x", ""}, {"identity;q=0.5, gzip", "gzip"},
	} {
		r := b.post("/api/rpc/echo", text, "Accept-Encoding: "+c.accept)
		if r.header.Get("Content-Encoding") != c.encoding || r.header.Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s: %v", c.accept, r.header)
		}
		body := r.body
		switch c.encoding {
		case "br":
			plain, err := io.ReadAll(brotli.NewReader(strings.NewReader(body)))
			if err != nil {
				t.Error(err)
			}
			body = string(plain)
		case "gzip":
			z, err := gzip.NewReader(strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			plain, err := io.ReadAll(z)
			if err != nil {
				t.Error(err)
			}
			body = string(plain)
		}
		if body != text || c.encoding != "" && len(r.body) > len(text)/10 {
			t.Errorf("%s: %d bytes, %d plain", c.accept, len(r.body), len(body))
		}
	}
	// Small answers and data that does not shrink go as they are, with their
	// length.
	r := b.post("/api/rpc/echo", `"short"`, "Accept-Encoding: br")
	if r.body != `"short"` || r.header.Get("Vary") != "" {
		t.Errorf("%v %q", r.header, r.body)
	}
	data := strings.Repeat("abc ", 1000)
	for contentType, compressed := range map[string]bool{
		"image/png": false, "application/pdf": false, "application/zip": false, "": false, "text/csv": true, "application/ld+json": true, "message/rfc822": true,
	} {
		e.last().file = service.File{Name: "a", ContentType: contentType, Data: []byte(data)}
		r := b.get("/api/download/attachment?folder=INBOX&uid=7&part=2", "Accept-Encoding: br")
		if got := r.header.Get("Content-Encoding") == "br"; got != compressed || !compressed && r.body != data {
			t.Errorf("%s: %v", contentType, r.header)
		}
	}
	// HEAD has the headers of GET.
	r = b.do("HEAD", "/api/download/message?folder=INBOX&uid=7", nil, "Accept-Encoding: gzip")
	if r.status != 200 || r.header.Get("Content-Encoding") != "gzip" || r.body != "" {
		t.Errorf("%d %v %q", r.status, r.header, r.body)
	}
}

func TestManyAtOnce(t *testing.T) {
	e := start(t)
	b := e.as("alice")
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() {
			text := fmt.Sprintf(`"%d %s"`, i, strings.Repeat("x", i*50))
			r, err := http.NewRequest("POST", b.base+"/api/rpc/echo", strings.NewReader(text))
			if err != nil {
				t.Error(err)
				return
			}
			r.Header = http.Header{"X-Lowmail": {"1"}, "Content-Type": {"application/json"}}
			resp, err := b.http.Do(r)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			// The transport asked for gzip and unpacks it.
			if body, err := io.ReadAll(resp.Body); err != nil || string(body) != text {
				t.Errorf("%d: %d bytes, %v", i, len(body), err)
			}
		})
	}
	wg.Wait()
}

func TestSessionsOfAUser(t *testing.T) {
	e := start(t)
	first := e.as("alice")
	bob := e.as("bob")
	for range maxSessionsPerUser {
		e.as("alice")
	}
	if r := first.get("/api/session"); r.status != 401 {
		t.Errorf("%d: the oldest session goes", r.status)
	}
	if r := bob.get("/api/session"); r.status != 200 {
		t.Errorf("%d: other users stay", r.status)
	}
	if n := e.sessions.count(); n != maxSessionsPerUser+1 {
		t.Errorf("%d sessions", n)
	}
	eventually(t, "the oldest client to close", e.clients[0].closed.Load)
}

func TestPanicsStayInTheirRequest(t *testing.T) {
	var log syncBuffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	e := start(t)
	b := e.as("alice")
	b.post("/api/rpc/panic?secret=1", object{}).want(t, 500, `{"kind":"internal","message":"Something went wrong."}`)
	b.post("/api/rpc/echo", object{}).want(t, 200, "{}")
	if text := log.String(); !strings.Contains(text, "oops") || !strings.Contains(text, "/api/rpc/panic") || strings.Contains(text, "secret") {
		t.Errorf("log: %s", text)
	}

	// Half an answer does not look like a whole one.
	e.handler = protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "half")
		http.NewResponseController(w).Flush()
		panic("oops")
	}))
	l := local(t)
	srv := &http.Server{Handler: e.handler, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)}
	go srv.Serve(l)
	defer srv.Close()
	resp, err := http.Get("http://" + l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err == nil {
		t.Errorf("read %q to the end", body)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// The log names users and what went wrong, never a password, a session or
// what a request was about.
func TestNothingSecretInTheLog(t *testing.T) {
	var log syncBuffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	e := start(t)
	b := e.browser()
	b.login("alice", "wr0ng-secret")
	r := b.login("alice", "alice")
	session, _, _ := strings.Cut(strings.TrimPrefix(r.header.Get("Set-Cookie"), "lowmail_session="), ";")
	b.post("/api/rpc/fail.internal", object{"body": "private-text"})
	b.get("/api/download/attachment?folder=private-text&uid=1&part=1")
	b.post("/api/logout", nil)
	text := log.String()
	if !strings.Contains(text, "sign-in failed") || !strings.Contains(text, "alice@lowmail.test") || !strings.Contains(text, "It failed.") {
		t.Errorf("log: %s", text)
	}
	for _, secret := range []string{"wr0ng-secret", session, "private-text"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q is in the log: %s", secret, text)
		}
	}
}

// stream reads an event stream line by line.
func (b *browser) stream() (next func() string, close func()) {
	b.t.Helper()
	resp := b.open("GET", "/api/events", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("Cache-Control") != "no-store" ||
		resp.Header.Get("Vary") != "" {
		b.t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	reader := bufio.NewReader(resp.Body)
	return func() string {
		text := ""
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return "end: " + err.Error()
			}
			if line == "\n" {
				return text
			}
			text += line
		}
	}, func() { resp.Body.Close() }
}

func TestEvents(t *testing.T) {
	e := start(t)
	b := e.as("alice")
	if e.last().watching.Load() {
		t.Error("watched without anyone listening")
	}
	if r := b.do("HEAD", "/api/events", nil); r.status != 200 || r.header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("%d %v", r.status, r.header)
	}
	next, closeStream := b.stream()
	defer closeStream()
	if got := next(); got != ": ping\n" {
		t.Errorf("first %q", got)
	}
	if !e.last().watching.Load() {
		t.Error("new mail is not watched for")
	}
	e.last().bus.Emit(model.EventNewMail{Folder: "INBOX", Unread: 2})
	if got, want := next(), `data: {"type":"newMail","folder":"INBOX","unread":2,"latest":[]}`+"\n"; got != want {
		t.Errorf("%q", got)
	}
	closeStream()
	eventually(t, "the stream to end", func() bool { return e.last().bus.Subscribers() == 1 })
}

func TestShutdownWithATabOpen(t *testing.T) {
	e := start(t)
	b := e.as("alice")
	next, closeStream := b.stream()
	defer closeStream()
	next()
	client := e.last()
	client.onClose = func() {
		// While the held messages go out the server still answers, but
		// nobody signs in.
		b.get("/healthz").want(t, 200, "ok")
		if r := e.browser().login("alice", "alice"); r.status != 502 || r.json("message") != "The server is restarting. Try again in a moment." {
			t.Errorf("%d %s", r.status, r.body)
		}
		client.bus.Emit(model.EventNewMail{Folder: "Sent"})
	}
	e.stop()
	// The tab hears about it before its stream ends.
	if got := next(); !strings.Contains(got, `"folder":"Sent"`) {
		t.Errorf("%q", got)
	}
	if got := next(); got != "end: EOF" {
		t.Errorf("%q", got)
	}
	select {
	case err := <-e.served:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the server goes on")
	}
	if !client.closed.Load() {
		t.Error("the session was not closed")
	}
}

// A sign-in on its way as the server stops leaves nothing behind.
func TestSignInDuringShutdown(t *testing.T) {
	e := start(t)
	reached, release := make(chan struct{}), make(chan struct{})
	e.signIn = func(ctx context.Context, o service.Options) (mailClient, error) {
		close(reached)
		<-release
		return e.fakeSignIn(ctx, o)
	}
	answer := make(chan reply, 1)
	b := e.browser()
	go func() { answer <- b.login("alice", "alice") }()
	<-reached
	e.stop()
	eventually(t, "the sessions to close", func() bool {
		select {
		case <-e.stopped:
			return true
		default:
			return false
		}
	})
	close(release)
	if r := <-answer; r.status != 502 || r.header.Get("Set-Cookie") != "" {
		t.Errorf("%d %v", r.status, r.header)
	}
	if !e.last().closed.Load() || e.sessions.count() != 0 {
		t.Error("the client stays open")
	}
}

func TestLostRequestsEnd(t *testing.T) {
	e := start(t)
	b := e.as("alice")
	ctx, cancel := context.WithCancel(t.Context())
	r, _ := http.NewRequestWithContext(ctx, "POST", b.base+"/api/rpc/wait", strings.NewReader("{}"))
	r.Header = http.Header{"X-Lowmail": {"1"}, "Content-Type": {"application/json"}}
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := b.http.Do(r); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	// The engine's call ends with it, or stopping would take ten seconds.
	started := time.Now()
	e.stop()
	<-e.served
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("stopping took %v", took)
	}
}

func TestLongHeaders(t *testing.T) {
	e := start(t)
	if r := e.browser().get("/healthz", "Cookie: "+strings.Repeat("a", 32<<10)); r.status != 200 {
		t.Errorf("%d", r.status)
	}
	if r := e.browser().get("/healthz", "Cookie: "+strings.Repeat("a", 128<<10)); r.status != 431 {
		t.Errorf("%d", r.status)
	}
}

func TestHealthcheck(t *testing.T) {
	e := start(t)
	port := netip.MustParseAddrPort(strings.TrimPrefix(e.base, "http://")).Port()
	for _, host := range []string{"127.0.0.1", "0.0.0.0"} {
		if err := Healthcheck(t.Context(), fmt.Sprintf("%s:%d", host, port)); err != nil {
			t.Error(err)
		}
	}
	l := local(t)
	l.Close()
	if err := Healthcheck(t.Context(), l.Addr().String()); err == nil {
		t.Error("nobody is there")
	}
	if err := Healthcheck(t.Context(), "nonsense"); err == nil {
		t.Error("not an address")
	}
	sick := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })}
	l = local(t)
	go sick.Serve(l)
	defer sick.Close()
	if err := Healthcheck(t.Context(), l.Addr().String()); err == nil {
		t.Error("503 is not healthy")
	}
}

// Serve, from its settings to its end.
func TestServe(t *testing.T) {
	config := testConfig(t)
	config.MailCache = MailCacheSession
	l := local(t)
	config.Listen = netip.MustParseAddrPort(l.Addr().String())
	if err := Serve(t.Context(), config, nil); err == nil || !strings.Contains(err.Error(), "listening on 127.0.0.1:") {
		t.Errorf("a taken port: %v", err)
	}
	l.Close()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, config, nil) }()
	eventually(t, "the server", func() bool { return Healthcheck(ctx, config.Listen.String()) == nil })
	stop()
	if err := <-served; err != nil {
		t.Error(err)
	}
	if _, err := net.Dial("tcp", config.Listen.String()); err == nil {
		t.Error("it still listens")
	}
}

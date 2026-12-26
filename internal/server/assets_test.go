package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/LowBloat/LowMail/internal/webui"
	"github.com/andybalholm/brotli"
)

func TestInlineScripts(t *testing.T) {
	for html, want := range map[string][]string{
		`<head><script>a()</script><script type="module" src="/x.js"></script><script>b</script></head>`: {"a()", "b"},
		"":                               nil,
		"<script":                        nil,
		"<script>a":                      nil,
		"<script type=x>\n a\n</script>": {"\n a\n"},
	} {
		if got := inlineScripts(html); !slices.Equal(got, want) {
			t.Errorf("%s: %q", html, got)
		}
	}
	// The hash as browsers compute it.
	if got := pagePolicy("<script>alert('Hello, world.');</script>"); !strings.Contains(got, "; script-src 'self' 'sha256-qznLcsROx4GACP2dm0UCKCzCG+HiZ1guq6ZZDob/Tng='; ") {
		t.Error(got)
	}
}

func TestLineEndingsDoNotChangeTheHash(t *testing.T) {
	if pagePolicy("<script>a\r\nb</script>") != pagePolicy("<script>a\nb</script>") {
		t.Error("another hash")
	}
}

func serveFiles(t *testing.T, files fstest.MapFS) func(method, path string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	a, err := loadAssets(files)
	if err != nil {
		t.Fatal(err)
	}
	return func(method, path string, headers ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		for _, h := range headers {
			name, value, _ := strings.Cut(h, ": ")
			r.Header.Set(name, value)
		}
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w
	}
}

func TestFiles(t *testing.T) {
	const index = "<!doctype html><script>theme()</script><p>LowMail"
	script := strings.Repeat("let a = 1;\n", 1000)
	do := serveFiles(t, fstest.MapFS{
		"index.html": {Data: []byte(index)}, "assets/app-abc.js": {Data: []byte(script)}, "assets/app-abc.js.map": {Data: []byte("{}")},
		"icons/a.png": {Data: bytes.Repeat([]byte("p"), 100)}, "sw.js": {Data: []byte("self")}, "manifest.webmanifest": {Data: []byte("{}")},
		"favicon.svg": {Data: []byte("<svg/>")}, "assets/f.woff2": {Data: []byte("f")}, "odd.xyz": {Data: []byte("x")}, "version.json": {Data: []byte("{}")},
	})
	for _, c := range []struct {
		path, contentType, cache, body string
	}{
		{"/", "text/html", "no-cache", index},
		{"/index.html", "text/html", "no-cache", index},
		{"/mail/INBOX/7", "text/html", "no-cache", index},
		{"/assets/app-abc.js", "text/javascript", "public, max-age=31536000, immutable", script},
		{"//assets/app-abc.js", "text/javascript", "public, max-age=31536000, immutable", script},
		{"/assets/f.woff2", "font/woff2", "public, max-age=31536000, immutable", "f"},
		{"/sw.js", "text/javascript; charset=utf-8", "no-cache", "self"},
		{"/favicon.svg", "image/svg+xml", "no-cache", "<svg/>"},
		{"/manifest.webmanifest", "application/manifest+json", "no-cache", "{}"},
		{"/version.json", "application/json", "no-cache", "{}"},
		{"/odd.xyz", "application/octet-stream", "no-cache", "x"},
	} {
		w := do("GET", c.path)
		h := w.Result().Header
		if w.Code != 200 || w.Body.String() != c.body || h.Get("Content-Type") != c.contentType || h.Get("Cache-Control") != c.cache {
			t.Errorf("%s: %d %v %.60q", c.path, w.Code, h, w.Body)
		}
		if head := do("HEAD", c.path); head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != h.Get("Content-Length") {
			t.Errorf("HEAD %s: %d %v", c.path, head.Code, head.Header())
		}
		again := do("GET", c.path, `If-None-Match: "x", `+strings.TrimPrefix(h.Get("Etag"), "W/"))
		if again.Code != 304 || again.Body.Len() != 0 || again.Header().Get("Cache-Control") != c.cache ||
			again.Header().Get("Content-Security-Policy") != h.Get("Content-Security-Policy") {
			t.Errorf("again %s: %d %v", c.path, again.Code, again.Header())
		}
		if other := do("GET", c.path, `If-None-Match: W/"x"`); other.Code != 200 {
			t.Errorf("another version of %s: %d", c.path, other.Code)
		}
	}
	if got := do("GET", "/").Header().Get("Content-Security-Policy"); !strings.Contains(got, "script-src 'self' 'sha256-") || !strings.Contains(got, "frame-ancestors 'none'") {
		t.Error(got)
	}
	if got := do("GET", "/sw.js").Header().Get("Content-Security-Policy"); got != "default-src 'self'; object-src 'none'" {
		t.Error(got)
	}
	for _, path := range []string{"/assets/old.js", "/assets/app-abc.js.map", "/assets/"} {
		if w := do("GET", path); w.Code != 404 || w.Body.String() != "Not found" {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := do("POST", "/"); w.Code != 405 || w.Header().Get("Allow") != "GET,HEAD" {
		t.Errorf("%d %v", w.Code, w.Header())
	}

	// Compressed, always the same way.
	for encoding, unpack := range map[string]func(io.Reader) io.Reader{
		"br": func(r io.Reader) io.Reader { return brotli.NewReader(r) },
		"gzip": func(r io.Reader) io.Reader {
			z, err := gzip.NewReader(r)
			if err != nil {
				t.Fatal(err)
			}
			return z
		},
	} {
		for range 2 {
			w := do("GET", "/assets/app-abc.js", "Accept-Encoding: "+encoding)
			if w.Header().Get("Content-Encoding") != encoding || w.Header().Get("Vary") != "Accept-Encoding" || w.Body.Len() > len(script)/10 {
				t.Errorf("%s: %v", encoding, w.Header())
			}
			if got, err := io.ReadAll(unpack(w.Body)); err != nil || string(got) != script {
				t.Errorf("%s: %d bytes, %v", encoding, len(got), err)
			}
		}
	}
	if w := do("GET", "/icons/a.png", "Accept-Encoding: br"); w.Header().Get("Content-Encoding") != "" || w.Body.Len() != 100 {
		t.Errorf("a picture: %v", w.Header())
	}
}

func TestWithoutAnInterface(t *testing.T) {
	do := serveFiles(t, fstest.MapFS{})
	for _, path := range []string{"/", "/sw.js", "/assets/a.js"} {
		if w := do("GET", path); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "bun run build") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

// The interface as it was built, if it was.
func TestBuiltInterface(t *testing.T) {
	if !webui.Built() {
		t.Skip("the interface is not built")
	}
	e := start(t)
	b := e.browser()
	r := b.get("/")
	if csp := r.header.Get("Content-Security-Policy"); r.status != 200 || !strings.Contains(csp, "object-src 'none'") ||
		strings.Contains(r.body, "<script>") && !strings.Contains(csp, "script-src 'self' 'sha256-") {
		t.Errorf("%d %v", r.status, r.header)
	}
	r = b.get("/sw.js")
	if r.status != 200 || r.header.Get("Cache-Control") != "no-cache" || r.header.Get("Service-Worker-Allowed") != "" ||
		!strings.Contains(r.body, "lowmail-shell-") || strings.Contains(r.body, "__LOWMAIL_") {
		t.Errorf("%d %v", r.status, r.header)
	}
	for name := range e.assets.files {
		if r := b.get("/" + name); r.status != 200 || r.header.Get("Content-Type") == "application/octet-stream" {
			t.Errorf("%s: %d %v", name, r.status, r.header)
		}
	}
}

package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/andybalholm/brotli"
)

// serviceWorker is the file the build writes next to index.html.
const serviceWorker = "sw.js"

// mimeTypes of the files a build has. Not mime.TypeByExtension: it asks the
// system, which may call a script plain text.
var mimeTypes = map[string]string{
	".css":         "text/css",
	".gif":         "image/gif",
	".html":        "text/html",
	".ico":         "image/x-icon",
	".jpg":         "image/jpeg",
	".js":          "text/javascript",
	".json":        "application/json",
	".mjs":         "text/javascript",
	".png":         "image/png",
	".svg":         "image/svg+xml",
	".ttf":         "font/ttf",
	".txt":         "text/plain",
	".wasm":        "application/wasm",
	".webmanifest": "application/manifest+json",
	".webp":        "image/webp",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
}

// assets is the web interface, ready to be served.
type assets struct {
	files map[string]*asset
}

type asset struct {
	header http.Header
	etag   string
	body   []byte
	// encoded are the compressed forms by encoding, made when first asked
	// for; empty for files that do not shrink.
	encoded map[string]func() []byte
}

func loadAssets(files fs.FS) (*assets, error) {
	a := &assets{files: map[string]*asset{}}
	err := fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			// No interface was built.
			if name == "." {
				return nil
			}
			return err
		}
		if d.IsDir() || strings.HasSuffix(name, ".map") {
			return nil
		}
		body, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		a.files[name] = newAsset(name, body)
		return nil
	})
	return a, err
}

func newAsset(name string, body []byte) *asset {
	contentType := mimeTypes[path.Ext(name)]
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	h := http.Header{"Content-Type": {contentType}, "Cache-Control": {"no-cache"}}
	if strings.HasPrefix(name, "assets/") {
		// Their names have a hash of what is in them.
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	if strings.HasSuffix(name, ".html") {
		h.Set("Content-Security-Policy", pagePolicy(string(body)))
	}
	if name == serviceWorker {
		// Always checked with the server (no-cache above), so a new build is
		// found on the next visit; its scope is the folder it is served from
		// (the app's), and it only reaches this origin.
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'self'; object-src 'none'")
	}
	f := &asset{header: h, body: body}
	// The policy counts too: a browser that has the file gets new headers.
	digest := sha256.New()
	digest.Write(body)
	digest.Write([]byte(h.Get("Content-Security-Policy")))
	// Weak: it is the same for the compressed forms.
	f.etag = `W/"` + base64.RawURLEncoding.EncodeToString(digest.Sum(nil)[:12]) + `"`
	h.Set("Etag", f.etag)
	if compressible(contentType) && len(body) >= compressFrom {
		h.Set("Vary", "Accept-Encoding")
		f.encoded = map[string]func() []byte{
			"br": sync.OnceValue(func() []byte {
				var out bytes.Buffer
				w := brotli.NewWriterLevel(&out, bestBrotli)
				w.Write(body)
				w.Close()
				return out.Bytes()
			}),
			"gzip": sync.OnceValue(func() []byte {
				var out bytes.Buffer
				w, _ := gzip.NewWriterLevel(&out, bestGzip)
				w.Write(body)
				w.Close()
				return out.Bytes()
			}),
		}
	}
	return f
}

// pagePolicy is the Content-Security-Policy of an app page. Its inline
// scripts (the theme bootstrap) are allowed by hash; message bodies render
// in sandboxed frames with their own, stricter policy.
func pagePolicy(html string) string {
	hashes := ""
	// Browsers read any line ending as \n before they compute the hash.
	for _, script := range inlineScripts(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(html)) {
		digest := sha256.Sum256([]byte(script))
		hashes += " 'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'"
	}
	return "default-src 'self'; script-src 'self'" + hashes + "; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob: https: http:; font-src 'self' data:; connect-src 'self'; frame-src 'self' blob: data:; " +
		"media-src 'self' blob: data:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
}

func inlineScripts(html string) (scripts []string) {
	for {
		_, rest, ok := strings.Cut(html, "<script")
		if !ok {
			return scripts
		}
		tag, rest, ok := strings.Cut(rest, ">")
		if !ok {
			return scripts
		}
		script, rest, ok := strings.Cut(rest, "</script>")
		if !ok {
			return scripts
		}
		if !strings.Contains(tag, "src=") {
			scripts = append(scripts, script)
		}
		html = rest
	}
}

func (a *assets) built() bool { return a.files["index.html"] != nil }

// ServeHTTP answers everything that is not the API: the files of the
// interface, and its page for the rest.
func (a *assets) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notAllowed(w, "GET,HEAD")
		return
	}
	name := strings.TrimLeft(r.URL.Path, "/")
	f := a.files[name]
	if f == nil && !strings.HasPrefix(name, "assets/") && name != serviceWorker {
		// Unknown paths get the app, which routes on the client; a missing
		// service worker is a 404, so browsers drop an old registration.
		f = a.files["index.html"]
	}
	h := w.Header()
	if f == nil {
		text := "Not found"
		if !a.built() {
			text = "The web interface was not built. Run `bun run build` in the project folder and restart."
		}
		h.Set("Content-Type", "text/plain; charset=utf-8")
		send(w, r, http.StatusNotFound, []byte(text))
		return
	}
	for key, values := range f.header {
		h[key] = values
	}
	if matches(r.Header.Values("If-None-Match"), f.etag) {
		h.Del("Content-Type")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := f.body
	if encoding := encodingFor(r); encoding != "" && f.encoded != nil {
		h.Set("Content-Encoding", encoding)
		body = f.encoded[encoding]()
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

// matches reports whether an If-None-Match has the tag (or "*"); a proxy
// may have made it strong or weak.
func matches(header []string, etag string) bool {
	for tag := range strings.SplitSeq(strings.Join(header, ","), ",") {
		if tag = strings.TrimSpace(tag); tag == "*" || strings.TrimPrefix(tag, "W/") == strings.TrimPrefix(etag, "W/") {
			return true
		}
	}
	return false
}

func notAllowed(w http.ResponseWriter, allowed string) {
	h := w.Header()
	h.Set("Allow", allowed)
	h.Set("Content-Length", "0")
	w.WriteHeader(http.StatusMethodNotAllowed)
}

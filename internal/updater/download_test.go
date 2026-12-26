package updater

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// releaseServer serves latest.json and one package signed with the
// throwaway key, the way GitHub Releases does (the asset behind a redirect).
type releaseServer struct {
	*httptest.Server
	mu       sync.Mutex
	asset    []byte
	sig      string
	tamper   bool
	cut      bool          // the connection breaks in the middle of the package
	stall    chan struct{} // the server waits for it in the middle of the package
	requests int
}

func newReleaseServer(t *testing.T, version string) *releaseServer {
	t.Helper()
	asset := make([]byte, 300<<10)
	_, _ = rand.Read(asset)
	asset[0], asset[1] = 'M', 'Z'
	file := filepath.Join(t.TempDir(), "LowMail-"+version+"-windows-x64-setup.exe")
	if err := os.WriteFile(file, asset, 0o644); err != nil {
		t.Fatal(err)
	}
	sig, err := SignFile(throwawayKey(t), file, version, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rs := &releaseServer{asset: asset, sig: sig}
	mux := http.NewServeMux()
	mux.HandleFunc("/latest.json", func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		p := Platform{URL: base + "/download/" + filepath.Base(file), Signature: rs.sig}
		_ = json.MarshalWrite(w, Manifest{Version: version, Notes: "notes", Platforms: map[string]Platform{
			"windows-x86_64": p, "windows-x86_64-nsis": p, "linux-x86_64-deb": p,
		}})
	})
	mux.HandleFunc("/download/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/assets/"+filepath.Base(r.URL.Path), http.StatusFound)
	})
	mux.HandleFunc("/assets/", func(w http.ResponseWriter, r *http.Request) {
		if ua := r.UserAgent(); ua != userAgent {
			t.Errorf("user agent %q", ua)
		}
		rs.mu.Lock()
		rs.requests++
		rs.mu.Unlock()
		body := append([]byte(nil), rs.asset...)
		if rs.tamper {
			body[len(body)/2] ^= 0xff
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if rs.cut {
			_, _ = w.Write(body[:len(body)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		rs.mu.Lock()
		stall := rs.stall
		rs.mu.Unlock()
		if stall != nil {
			_, _ = w.Write(body[:1000])
			w.(http.Flusher).Flush()
			body = body[1000:]
			select {
			case <-stall:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = w.Write(body)
	})
	rs.Server = httptest.NewServer(mux)
	t.Cleanup(rs.Close)
	return rs
}

func (rs *releaseServer) manifest(t *testing.T) *Manifest {
	t.Helper()
	m, err := fetchManifest(context.Background(), rs.Client(), rs.URL+"/latest.json")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (rs *releaseServer) fetched() int {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.requests
}

func (rs *releaseServer) download(t *testing.T, target string) download {
	t.Helper()
	return download{
		client: newClient(), manifest: rs.manifest(t), target: target, dir: filepath.Join(t.TempDir(), "2.0.0"),
		publicKey: readTestdata(t, "throwaway-public.txt"), stall: 20 * time.Second,
		progress: func(int64, int64) {},
	}
}

func left(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestDownload(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	d := rs.download(t, "linux-x86_64-deb")
	var received, total int64
	reports := 0
	d.progress = func(r, t int64) { received, total, reports = r, t, reports+1 }
	pkg, err := d.run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if pkg.version != "2.0.0" || pkg.notes != "notes" || pkg.path != filepath.Join(d.dir, "LowMail-2.0.0-windows-x64-setup.exe") {
		t.Fatalf("%+v", pkg)
	}
	if got, _ := os.ReadFile(pkg.path); !bytes.Equal(got, rs.asset) {
		t.Fatalf("%d bytes", len(got))
	}
	if size := int64(len(rs.asset)); reports < 2 || received != size || total != size {
		t.Fatalf("%d reports, the last of %d/%d", reports, received, total)
	}
	if e := left(t, d.dir); len(e) != 1 {
		t.Fatalf("left behind: %v", e)
	}

	// Downloaded already: kept without a request.
	before := rs.fetched()
	if _, err := d.run(t.Context()); err != nil || rs.fetched() != before {
		t.Fatalf("second download: %v, %d requests", err, rs.fetched()-before)
	}
	// Changed since: downloaded again.
	if err := os.WriteFile(pkg.path, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.run(t.Context()); err != nil || rs.fetched() != before+1 {
		t.Fatalf("after a change: %v, %d requests", err, rs.fetched()-before)
	}
}

func TestDownloadRejects(t *testing.T) {
	for name, change := range map[string]func(*releaseServer, *download){
		"a changed package": func(rs *releaseServer, _ *download) { rs.tamper = true },
		"half a package":    func(rs *releaseServer, _ *download) { rs.cut = true },
		// The key every release is checked with.
		"another key": func(_ *releaseServer, d *download) { d.publicKey = PublicKey },
		// A manifest that pairs a new number with an old package.
		"another version": func(_ *releaseServer, d *download) { d.manifest.Version = "3.0.0" },
		"no https": func(_ *releaseServer, d *download) {
			p := d.manifest.Platforms["windows-x86_64"]
			p.URL = "http://updates.example/LowMail-setup.exe"
			d.manifest.Platforms["windows-x86_64"] = p
		},
		"no name": func(_ *releaseServer, d *download) {
			p := d.manifest.Platforms["windows-x86_64"]
			p.URL = "https://updates.example/x/.."
			d.manifest.Platforms["windows-x86_64"] = p
		},
	} {
		t.Run(name, func(t *testing.T) {
			rs := newReleaseServer(t, "2.0.0")
			d := rs.download(t, "windows-x86_64")
			change(rs, &d)
			pkg, err := d.run(t.Context())
			if err == nil {
				t.Fatalf("accepted: %+v", pkg)
			}
			t.Log(err)
			if fileExists(d.dir) || len(glob(d.dir)) != 0 {
				t.Fatalf("left behind: %v", glob(d.dir))
			}
		})
	}
}

func glob(dir string) []string {
	found, _ := filepath.Glob(filepath.Join(dir, "*"))
	return found
}

func TestDownloadStallAndCancel(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	rs.stall = make(chan struct{})
	defer close(rs.stall)
	d := rs.download(t, "windows-x86_64")
	d.stall = 300 * time.Millisecond
	if _, err := d.run(t.Context()); !errors.Is(err, errStalled) {
		t.Fatalf("stall: %v", err)
	}

	d.stall = time.Minute
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	if _, err := d.run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if e := left(t, d.dir); len(e) != 0 {
		t.Fatalf("left behind: %v", e)
	}
}

func TestRedirectsStayOnHTTPS(t *testing.T) {
	srv := httptest.NewServer(http.RedirectHandler("http://updates.example/latest.json", http.StatusFound))
	defer srv.Close()
	if _, err := fetchManifest(t.Context(), newClient(), srv.URL); err == nil || !strings.Contains(err.Error(), "not https") {
		t.Fatalf("got %v", err)
	}
}

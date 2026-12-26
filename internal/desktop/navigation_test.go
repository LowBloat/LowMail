package desktop

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestDecide(t *testing.T) {
	const main, frame = true, false
	for _, tt := range []struct {
		address         string
		mainFrame       bool
		clicked, onOwn  decision
		clickedInWindow decision
	}{
		{"http://wails.localhost/", main, allow, allow, block},
		{"https://wails.localhost/index.html", main, allow, allow, block},
		{"wails://localhost/", main, allow, allow, block},
		{"about:blank", main, allow, allow, block},
		{"about:srcdoc", frame, allow, allow, block},
		{"data:text/html,x", frame, allow, allow, block},
		{"data:text/html,x", main, block, block, block},
		{"blob:http://wails.localhost/1", frame, allow, allow, block},
		{"https://example.com/", main, openOutside, block, openOutside},
		{"HTTPS://EXAMPLE.COM/", main, openOutside, block, openOutside},
		{"http://wails.localhost.example.com/", main, openOutside, block, openOutside},
		{"http://wails.localhost@example.com/", main, openOutside, block, openOutside},
		{"https://example.com/", frame, openOutside, block, openOutside},
		{"mailto:ana@example.com", main, openOutside, block, openOutside},
		{"tel:+55", main, openOutside, block, openOutside},
		{"file:///etc/passwd", main, block, block, block},
		{"ms-settings:", main, block, block, block},
		{"javascript:alert(1)", main, block, block, block},
		{"", main, block, block, block},
		{"https://exa mple.com/", main, block, block, block},
	} {
		if got := decide(tt.address, tt.mainFrame, true); got != tt.clicked {
			t.Errorf("%s clicked: %d", tt.address, got)
		}
		if got := decide(tt.address, tt.mainFrame, false); got != tt.onOwn {
			t.Errorf("%s by itself: %d", tt.address, got)
		}
		if got := decideWindow(tt.address, true); got != tt.clickedInWindow {
			t.Errorf("%s in a new window: %d", tt.address, got)
		}
		if got := decideWindow(tt.address, false); got != block {
			t.Errorf("%s in a new window by itself: %d", tt.address, got)
		}
	}
}

func TestFollowLink(t *testing.T) {
	a := newTestApp(t)
	a.mustCall("startup_urls", "")
	a.followLink("mailto:ana@example.com")
	if got := <-a.native.events; got != `open-url "mailto:ana@example.com"` {
		t.Errorf("an e-mail address: %s", got)
	}
	a.followLink("https://example.com/")
	for deadline := time.Now().Add(5 * time.Second); !slices.Contains(a.native.recorded(), "open https://example.com/"); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a web address did not open")
		}
	}
}

func TestPagePolicy(t *testing.T) {
	page := "<script id=\"theme\">a()\r\nb()</script><script type=\"module\" src=\"./x.js\"></script>"
	policy := pagePolicy(fstest.MapFS{"index.html": {Data: []byte(page)}})
	// The hash of "a()\nb()".
	if !strings.Contains(policy, "; script-src 'self' 'sha256-ibDq25dfxIOXFsZCi7JYnQkIbM0rgaCZ1K4jOsB5hdI='; ") {
		t.Errorf("policy %s", policy)
	}
	if strings.Count(policy, "sha256-") != 1 || strings.Contains(policy, "script-src 'self' 'unsafe") {
		t.Errorf("policy %s", policy)
	}
	if policy := pagePolicy(fstest.MapFS{}); !strings.Contains(policy, "script-src 'self'; ") {
		t.Errorf("without a page: %s", policy)
	}
}

func TestRecordLink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.txt")
	for _, address := range []string{"https://example.com/a", "mailto:ana@example.com"} {
		if err := recordLink(path, address); err != nil {
			t.Fatal(err)
		}
	}
	if err := recordLink(path, "file:///etc/passwd"); err == nil {
		t.Error("a file was opened")
	}
	if got, _ := os.ReadFile(path); string(got) != "https://example.com/a\nmailto:ana@example.com\n" {
		t.Errorf("recorded %q", got)
	}
}

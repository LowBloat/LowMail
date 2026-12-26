package openurl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.com":                         "https://example.com",
		"http://example.com/a?b=1&c=%20d#e":           "http://example.com/a?b=1&c=%20d#e",
		"HTTPS://Example.COM/Path?Q=A":                "https://example.com/Path?Q=A",
		" https://example.com/x \r\n":                 "https://example.com/x",
		"ht\ntps://exa\tmple.com/x":                   "https://example.com/x",
		"https:example.com":                           "https://example.com",
		`https:\\example.com\a?b=\c`:                  "https://example.com/a?b=%5Cc",
		"https:///example.com/":                       "https://example.com/",
		"https://example.com:8443/x":                  "https://example.com:8443/x",
		"https://example.com:/x":                      "https://example.com:/x",
		"https://[2001:db8::1]:8080/x":                "https://[2001:db8::1]:8080/x",
		"https://user:p@ss@example.com/x":             "https://user:p@ss@example.com/x",
		"https://bücher.example/größe?q=ação#ú":       "https://xn--bcher-kva.example/gr%C3%B6%C3%9Fe?q=a%C3%A7%C3%A3o#%C3%BA",
		"https://ex%61mple.com/x":                     "https://example.com/x",
		"https://under_score.example.com/x":           "https://under_score.example.com/x",
		"https://example.com/100%?p=%NAME%&q=%zz":     "https://example.com/100%?p=%NAME%&q=%zz",
		`https://example.com/a b"c'd<e>f` + "`g{h}|i": "https://example.com/a%20b%22c'd%3Ce%3Ef%60g%7Bh%7D%7Ci",
		"\x01https://example.com/\x00\x01/\x00":       "https://example.com/%00%01/",
		"mailto:a@b.example?subject=Ol%C3%A1&body=x":  "mailto:a@b.example?subject=Ol%C3%A1&body=x",
		`Mailto:"a b"@c.example`:                      "mailto:%22a%20b%22@c.example",
		"tel:+55 11 99999-0000":                       "tel:+55%2011%2099999-0000",
		"SMS:+5511999990000?body=oi":                  "sms:+5511999990000?body=oi",
	} {
		got, err := Clean(in)
		if err != nil || got != want {
			t.Errorf("Clean(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestCleanRefuses(t *testing.T) {
	for _, in := range []string{
		"", " ", "example.com", "www.example.com/x", "/etc/passwd", `C:\folder\program.exe`, `\\server\share`, "//server/share",
		"file:///etc/passwd", "FILE:///c:/x", `file:\\server\share\x`, "javascript:alert(1)", " java\nscript:alert(1)", "data:text/html,x",
		"ms-settings:", "about:blank", "blob:https://x/y", "ftp://x/y", "http",
		"https:", "https://", "https:///", "https://?x", "https://#x", "https://user@/x", "https://:80/",
		"https://exa mple.com/", `https://ex"ample.com/`, "https://ex%22ample.com/", "https://ex%00ample.com/", "https://%zz.example/",
		"https://example.com:80a/", "https://example.com:-1/", "https://[::1/x", "https://[]/", "https://[::1%eth0]/",
		"https://a&b.example/", "https://xn--\xff/", "https://example.com/\xff",
		"mailto:", "tel: ", "sms:",
	} {
		got, err := Clean(in)
		if err == nil {
			t.Errorf("Clean(%q) = %q", in, got)
			continue
		}
		if !apperr.Is(err, apperr.Invalid) {
			t.Errorf("Clean(%q): %v", in, err)
		}
	}
	// Nothing is started for them.
	if err := Open("file:///etc/passwd"); !apperr.Is(err, apperr.Invalid) {
		t.Errorf("Open: %v", err)
	}
}

// Whatever a message holds, what leaves is one argument in ASCII.
func FuzzClean(f *testing.F) {
	for _, s := range []string{"https://a.example/x", `http:\\u:p@h:1?q`, "mailto:a@b", "tel:1", "https://é.example"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out, err := Clean(in)
		if err != nil {
			return
		}
		for _, c := range []byte(out) {
			if c <= ' ' || c >= 0x7f || c == '"' {
				t.Fatalf("%q became %q", in, out)
			}
		}
		if again, err := Clean(out); err != nil || again != out {
			t.Fatalf("%q became %q, then %q, %v", in, out, again, err)
		}
	})
}

func TestOpenFileRefuses(t *testing.T) {
	if err := OpenFile("relative.pdf"); !apperr.Is(err, apperr.Invalid) {
		t.Errorf("relative path: %v", err)
	}
	if err := OpenFile(filepath.Join(t.TempDir(), "missing.pdf")); !apperr.Is(err, apperr.Internal) {
		t.Errorf("missing file: %v", err)
	}
}

// The test binary stands in for the openers: OPENURL_TEST_HELPER says what it
// does with its last argument.
func TestMain(m *testing.M) {
	if runHandler() {
		return
	}
	switch os.Getenv("OPENURL_TEST_HELPER") {
	case "record":
		if err := os.WriteFile(os.Getenv("OPENURL_TEST_OUT"), []byte(os.Args[len(os.Args)-1]), 0o600); err != nil {
			os.Exit(1)
		}
		return
	case "fail":
		os.Stderr.WriteString("no application is registered\n")
		os.Exit(4)
	case "stay":
		time.Sleep(3 * time.Second)
		return
	}
	os.Exit(m.Run())
}

func helper(t *testing.T, does string) (openers [][]string, environ []string, out string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out = filepath.Join(t.TempDir(), "out")
	return [][]string{{"no-such-opener"}, {exe, "open"}}, append(os.Environ(), "OPENURL_TEST_HELPER="+does, "OPENURL_TEST_OUT="+out), out
}

func TestLaunch(t *testing.T) {
	const address = "https://example.com/?a=1&b=%20$HOME"
	openers, environ, out := helper(t, "record")
	if err := launch(openers, environ, address); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != address {
		t.Fatalf("got %q, %v", got, err)
	}

	openers, environ, _ = helper(t, "fail")
	err := launch(openers, environ, address)
	if err == nil || !strings.Contains(err.Error(), "no-such-opener") || !strings.Contains(err.Error(), "no application is registered") {
		t.Fatalf("got %v", err)
	}
}

// An opener that stays with the browser it started has worked.
func TestLaunchDoesNotWaitForTheBrowser(t *testing.T) {
	defer func(d time.Duration) { settle = d }(settle)
	settle = 200 * time.Millisecond
	openers, environ, _ := helper(t, "stay")
	began := time.Now()
	if err := launch(openers, environ, "https://example.com"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("took %v", took)
	}
}

func TestLookPathUsesTheGivenEnvironment(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, name := filepath.Split(exe)
	if got, err := lookPath(name, []string{"PATH=" + filepath.Clean(dir)}); err != nil || got != exe {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, err := lookPath(name, []string{"PATH=."}); err == nil {
		t.Fatalf("relative PATH: %q", got)
	}
	if got, err := lookPath(name, nil); err == nil {
		t.Fatalf("no PATH: %q", got)
	}
}

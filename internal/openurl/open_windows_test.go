package openurl

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

const handlerFlag = "openurl-test-handler"

// runHandler is the app registered for the test's scheme: it writes the
// address it was started with and its folder.
func runHandler() bool {
	if len(os.Args) < 4 || os.Args[1] != handlerFlag {
		return false
	}
	dir, _ := os.Getwd()
	tmp := os.Args[2] + ".tmp"
	_ = os.WriteFile(tmp, []byte(strings.Join(os.Args[3:], "\x00")+"\n"+dir), 0o600)
	_ = os.Rename(tmp, os.Args[2])
	return true
}

// register makes the test binary the current user's handler of a throwaway
// scheme, as a browser is for https. The user's own browser is never started.
func register(t *testing.T) (scheme, out string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scheme = fmt.Sprintf("lowmail-test-%08x", rand.Uint32())
	out = filepath.Join(t.TempDir(), "opened.txt")
	root := `Software\Classes\` + scheme
	paths := []string{root + `\shell\open\command`, root + `\shell\open`, root + `\shell`, root}
	t.Cleanup(func() {
		for _, p := range paths {
			if err := registry.DeleteKey(registry.CURRENT_USER, p); err != nil {
				t.Errorf("removing %s: %v", p, err)
			}
		}
	})
	command, _, err := registry.CreateKey(registry.CURRENT_USER, paths[0], registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer command.Close()
	class, err := registry.OpenKey(registry.CURRENT_USER, root, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer class.Close()
	if err := errors.Join(
		command.SetStringValue("", fmt.Sprintf(`"%s" %s "%s" "%%1"`, exe, handlerFlag, out)),
		class.SetStringValue("", "URL:LowMail test"),
		class.SetStringValue("URL Protocol", ""),
	); err != nil {
		t.Fatal(err)
	}
	return scheme, out
}

func TestWindowsOpensTheHandler(t *testing.T) {
	scheme, out := register(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// Tracking links run to thousands of characters.
	for _, rest := range []string{
		"//example.com/a?b=1&c=%20d&e=%NAME%&f=^|()!'#g",
		"//example.com/?" + strings.Repeat("x", 2100),
		"//example.com/?" + strings.Repeat("a=1&b=%2F&", 2500),
	} {
		_ = os.Remove(out)
		address := scheme + ":" + rest
		if err := open(address); err != nil {
			t.Fatalf("%d characters: %v", len(address), err)
		}
		var got []byte
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if got, err = os.ReadFile(out); err == nil {
				break
			}
		}
		opened, dir, _ := strings.Cut(string(got), "\n")
		if opened != address {
			t.Fatalf("%d characters: the handler got %d (%.80q), %v", len(address), len(opened), opened, err)
		}
		if !strings.EqualFold(dir, home) {
			t.Errorf("the handler started in %s, not in %s", dir, home)
		}
	}
}

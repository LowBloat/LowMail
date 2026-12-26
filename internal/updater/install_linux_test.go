//go:build linux && !android

package updater

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakePkexec puts a pkexec in the PATH that runs script instead of asking for
// a password.
func fakePkexec(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pkexec"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestInstallPackage(t *testing.T) {
	pkg := &verified{version: "2.0.0", path: "/home/u/.cache/LowMail 2.0.0.deb"}
	for channel, want := range map[string]string{
		"deb": "dpkg|-i|" + pkg.path + "|",
		"rpm": "rpm|-U|" + pkg.path + "|",
	} {
		log := filepath.Join(t.TempDir(), "args")
		t.Setenv("ARGS_LOG", log)
		fakePkexec(t, `printf '%s|' "$@" > "$ARGS_LOG"`)
		if err := install(pkg, Policy{Channel: channel}); err != nil {
			t.Fatalf("%s: %v", channel, err)
		}
		if got, _ := os.ReadFile(log); string(got) != want {
			t.Errorf("%s ran %q", channel, got)
		}
	}
}

func TestInstallPackageFails(t *testing.T) {
	pkg := &verified{version: "2.0.0", path: "/x.deb"}
	for script, want := range map[string]string{
		"exit 126": "password, which was not given",
		// Not the user's doing: the session has nothing that asks.
		"echo 'Error creating textual authentication agent' >&2; exit 127": "textual authentication agent",
		"echo 'dependency problems' >&2; exit 1":                           "dependency problems",
	} {
		fakePkexec(t, script)
		err := install(pkg, Policy{Channel: "deb"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", script, err)
		}
	}
}

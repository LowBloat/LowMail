//go:build linux && !android

package updater

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

// The AppImage the user starts through a link is replaced, not the link.
func TestInstallAppImage(t *testing.T) {
	image := filepath.Join(t.TempDir(), "LowMail-1.0.0.AppImage")
	if err := os.WriteFile(image, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "LowMail.AppImage")
	if err := os.Symlink(image, link); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(t.TempDir(), "LowMail-2.0.0.AppImage")
	if err := os.WriteFile(next, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := install(&verified{version: "2.0.0", path: next}, Policy{Channel: "appimage", path: link}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(image); string(b) != "new" {
		t.Errorf("content %q", b)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is gone: %v, %v", info, err)
	}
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
		"exit 126": errNoPassword.Error(),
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

func TestDownloadToAFullDisk(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	d := rs.download(t, "linux-x86_64-deb")
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Every write to /dev/full fails for lack of space.
	if err := os.Symlink("/dev/full", filepath.Join(d.dir, "LowMail-2.0.0-windows-x64-setup.exe.part")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.run(t.Context()); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("got %v", err)
	}
	if e := left(t, d.dir); len(e) != 0 {
		t.Errorf("left behind: %v", e)
	}
}

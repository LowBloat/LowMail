package updater

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstallBundle(t *testing.T) {
	apps := t.TempDir()
	bundle := filepath.Join(apps, "LowMail.app")
	exe := filepath.Join(bundle, "Contents", "MacOS", "lowmail-desktop")
	touch(t, exe)
	touch(t, filepath.Join(bundle, "Contents", "Resources", "old-file"))
	archive := filepath.Join(t.TempDir(), "LowMail.app.tar.gz")
	writeTarGz(t, archive, []tarEntry{
		{name: "LowMail.app/", dir: true},
		{name: "LowMail.app/Contents/MacOS/lowmail-desktop", body: "new", mode: 0o755},
	})
	policy := Policy{Channel: "installer", CanInstall: true, path: bundle}
	if err := install(&verified{version: "2.0.0", path: archive}, policy); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(exe); err != nil || string(b) != "new" {
		t.Fatalf("%q, %v", b, err)
	}
	if info, err := os.Stat(exe); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("the program is not executable: %v, %v", info, err)
	}
	if info, err := os.Stat(bundle); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("other users cannot open the app: %v, %v", info, err)
	}
	if fileExists(filepath.Join(bundle, "Contents", "Resources", "old-file")) {
		t.Error("the old bundle was not replaced")
	}
	if entries, _ := os.ReadDir(apps); len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}

	// A package that does not unpack leaves the app as it is.
	writeTarGz(t, archive, []tarEntry{{name: "LowMail.app/../../x", body: "bad"}})
	if err := install(&verified{version: "2.0.0", path: archive}, policy); err == nil {
		t.Error("installed a bad archive")
	}
	if b, _ := os.ReadFile(exe); string(b) != "new" {
		t.Errorf("the app was touched: %q", b)
	}
	if entries, _ := os.ReadDir(apps); len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestMovable(t *testing.T) {
	bundle := t.TempDir()
	if !movable(bundle) {
		t.Error("a bundle of this user")
	}
	if os.Getuid() == 0 {
		t.Skip("root may move everything")
	}
	if movable("/System/Applications/Mail.app") {
		t.Error("a bundle of the system")
	}
}

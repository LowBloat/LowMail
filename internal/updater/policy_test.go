package updater

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

func target(p Policy) string {
	if p.Target == nil {
		return ""
	}
	return *p.Target
}

func TestDetectWindows(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "LowMail")
	exe := filepath.Join(dir, "lowmail-desktop.exe")
	touch(t, exe)
	env := func(locations ...string) environment {
		return environment{goos: "windows", goarch: "amd64", exe: exe, installLocations: func() []string { return locations }}
	}

	// No uninstall.exe: a copied folder, even if registered.
	if p := detect(env(dir)); p.Channel != "portable" || p.CanInstall {
		t.Fatalf("without uninstall.exe: %+v", p)
	}
	touch(t, filepath.Join(dir, "uninstall.exe"))
	// The setup writes InstallLocation in quotes.
	for _, loc := range []string{dir, `"` + dir + `"`, dir + string(filepath.Separator)} {
		p := detect(env(loc))
		if p.Channel != "installer" || !p.CanInstall || p.Target != nil || p.path != dir {
			t.Fatalf("registered at %s: %+v", loc, p)
		}
	}
	// Registered somewhere else, or not at all.
	if p := detect(env(filepath.Join(t.TempDir(), "Other"))); p.Channel != "portable" {
		t.Fatalf("other location: %+v", p)
	}
	if p := detect(env()); p.Channel != "portable" {
		t.Fatalf("unregistered: %+v", p)
	}
}

// The path of the running program has its links resolved, the one the setup
// registered does not: a profile moved to another disk is reached through one.
func TestDetectWindowsThroughALink(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "disk", "LowMail")
	exe := filepath.Join(dir, "lowmail-desktop.exe")
	touch(t, exe)
	touch(t, filepath.Join(dir, "uninstall.exe"))
	link := filepath.Join(root, "profile")
	if runtime.GOOS == "windows" {
		// A junction, which needs no privilege.
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, filepath.Join(root, "disk")).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	} else if err := os.Symlink(filepath.Join(root, "disk"), link); err != nil {
		t.Fatal(err)
	}
	registered := filepath.Join(link, "LowMail")
	p := detect(environment{goos: "windows", goarch: "amd64", exe: exe, installLocations: func() []string { return []string{registered} }})
	if p.Channel != "installer" || !p.CanInstall {
		t.Fatalf("registered at %s: %+v", registered, p)
	}
}

func TestDetectMac(t *testing.T) {
	apps := t.TempDir()
	exe := filepath.Join(apps, "LowMail.app", "Contents", "MacOS", "lowmail-desktop")
	writable, movable := true, true
	env := environment{goos: "darwin", goarch: "arm64", exe: exe, writable: func(dir string) bool {
		if dir != apps {
			t.Errorf("probed %s, want %s", dir, apps)
		}
		return writable
	}, movable: func(bundle string) bool {
		if bundle != filepath.Join(apps, "LowMail.app") {
			t.Errorf("asked about %s", bundle)
		}
		return movable
	}}
	if p := detect(env); p.Channel != "installer" || !p.CanInstall || p.path != filepath.Join(apps, "LowMail.app") || p.Target != nil {
		t.Fatalf("writable: %+v", p)
	}
	writable = false
	if p := detect(env); p.Channel != "installer" || p.CanInstall {
		t.Fatalf("read-only folder: %+v", p)
	}
	// Installed by another administrator of the Mac.
	writable, movable = true, false
	if p := detect(env); p.Channel != "installer" || p.CanInstall {
		t.Fatalf("bundle of another user: %+v", p)
	}
	env.exe = filepath.Join(apps, "lowmail-desktop")
	if p := detect(env); p.Channel != "portable" || p.CanInstall {
		t.Fatalf("outside a bundle: %+v", p)
	}
}

func TestDetectLinux(t *testing.T) {
	vars := map[string]string{}
	owner := ""
	writable := true
	pkexec := true
	env := environment{
		goos: "linux", goarch: "amd64", exe: "/usr/bin/lowmail-desktop",
		getenv:   func(k string) string { return vars[k] },
		writable: func(string) bool { return writable },
		succeeds: func(program string, args ...string) bool {
			return strings.Join(append([]string{program}, args...), " ") == owner+" /usr/bin/lowmail-desktop"
		},
		installed: func(program string) bool { return program == "pkexec" && pkexec },
	}

	vars["APPIMAGE"] = "/home/u/Apps/LowMail.AppImage"
	if p := detect(env); p.Channel != "appimage" || !p.CanInstall || target(p) != "linux-x86_64-appimage" || p.path != vars["APPIMAGE"] {
		t.Fatalf("appimage: %+v", p)
	}
	writable = false
	if p := detect(env); p.Channel != "appimage" || p.CanInstall {
		t.Fatalf("read-only appimage: %+v", p)
	}
	writable = true

	owner = "dpkg-query -S"
	// Started by a program that runs from an AppImage of its own: an update
	// must not write over that one.
	vars["APPIMAGE"], vars["APPDIR"] = "/home/u/Apps/Editor.AppImage", "/tmp/.mount_EditorAbCd"
	if p := detect(env); p.Channel != "deb" || p.path != env.exe {
		t.Fatalf("deb with the variables of another AppImage: %+v", p)
	}
	clear(vars)
	if p := detect(env); p.Channel != "deb" || !p.CanInstall || target(p) != "linux-x86_64-deb" {
		t.Fatalf("deb: %+v", p)
	}
	owner = "rpm -qf"
	if p := detect(env); p.Channel != "rpm" || !p.CanInstall || target(p) != "linux-x86_64-rpm" {
		t.Fatalf("rpm: %+v", p)
	}
	// Without polkit there is no way to ask for the password: the user installs
	// the package.
	pkexec = false
	if p := detect(env); p.Channel != "package" || p.CanInstall || p.Target != nil {
		t.Fatalf("rpm without pkexec: %+v", p)
	}
	pkexec = true
	env.goarch = "arm64"
	if p := detect(env); target(p) != "linux-aarch64-rpm" {
		t.Fatalf("arm64 rpm: %+v", p)
	}
	// Installed by another package manager (pacman).
	owner = ""
	if p := detect(env); p.Channel != "package" || p.CanInstall || p.Target != nil {
		t.Fatalf("package: %+v", p)
	}
	env.exe = "/home/u/bin/LowMail"
	if p := detect(env); p.Channel != "portable" || p.CanInstall {
		t.Fatalf("portable: %+v", p)
	}
}

func TestDetectAndroid(t *testing.T) {
	if p := detect(environment{goos: "android", goarch: "arm64"}); p.Channel != "mobile" || p.CanInstall || p.Target != nil {
		t.Fatalf("%+v", p)
	}
}

// The interface reads the policy as JSON.
func TestPolicyJSON(t *testing.T) {
	b, err := json.Marshal(Policy{Channel: "deb", CanInstall: true, Target: new("linux-x86_64-deb"), path: "/usr/bin/x"})
	if err != nil || string(b) != `{"channel":"deb","canInstall":true,"target":"linux-x86_64-deb"}` {
		t.Fatalf("%s %v", b, err)
	}
	if b, _ := json.Marshal(Policy{Channel: "mobile"}); string(b) != `{"channel":"mobile","canInstall":false,"target":null}` {
		t.Fatalf("%s", b)
	}
}

func TestDirWritable(t *testing.T) {
	dir := t.TempDir()
	if !dirWritable(dir) {
		t.Fatal("temp dir not writable")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatal("probe file left behind")
	}
	if dirWritable(filepath.Join(dir, "missing")) {
		t.Fatal("missing dir writable")
	}
}

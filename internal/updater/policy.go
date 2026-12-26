package updater

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/appimage"
)

// Policy says whether this copy can update itself. Installs of the Windows
// setup, macOS app bundles in a writable folder, writable AppImages and
// .deb/.rpm installs download the signed update, install it and restart. For
// .deb and .rpm the package goes to dpkg or rpm through pkexec, which asks for
// the administrator password. The Arch package (pacman owns it), packages on a
// system without pkexec and portable copies are only told that a new version
// exists.
type Policy struct {
	// installer, appimage, deb, rpm, package, portable or mobile.
	Channel    string `json:"channel"`
	CanInstall bool   `json:"canInstall"`
	// Target is the manifest key when the default one does not apply.
	Target *string `json:"target"`

	// path is what an install replaces or restarts: the install folder
	// (Windows), the .app bundle (macOS), the AppImage, or the executable.
	path string
}

// environment is what detect looks at; tests replace its functions.
type environment struct {
	goos   string
	goarch string
	// exe is the running executable.
	exe    string
	getenv func(string) string
	// writable reports whether files can be created in dir.
	writable func(dir string) bool
	// movable reports whether this user can move the bundle (macOS).
	movable func(bundle string) bool
	// installLocations are the folders the Windows setup registered.
	installLocations func() []string
	// succeeds reports whether a program is installed and ends with 0.
	succeeds func(program string, args ...string) bool
	// installed reports whether a program is in the PATH.
	installed func(program string) bool
}

// detectPolicy works out the policy of this process.
func detectPolicy() Policy {
	exe, err := os.Executable()
	if err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
	}
	return detect(environment{
		goos:             runtime.GOOS,
		goarch:           runtime.GOARCH,
		exe:              exe,
		getenv:           os.Getenv,
		writable:         dirWritable,
		movable:          movable,
		installLocations: registeredInstallLocations,
		succeeds:         succeeds,
		installed: func(program string) bool {
			_, err := exec.LookPath(program)
			return err == nil
		},
	})
}

func detect(env environment) Policy {
	portable := Policy{Channel: "portable", path: env.exe}
	// Android installs and updates come from the APK, or from a store.
	if env.goos == "android" {
		portable.Channel = "mobile"
		return portable
	}
	if env.exe == "" {
		return portable
	}
	switch env.goos {
	case "windows":
		if dir := filepath.Dir(env.exe); installedBySetup(env, dir) {
			return Policy{Channel: "installer", CanInstall: true, path: dir}
		}
	case "darwin":
		// The folder that holds the bundle must be writable to swap the
		// bundle for the new one. It is not for an app that macOS runs from
		// the disk image or from quarantine. Any administrator writes in
		// /Applications, but only moves the bundles of their own.
		if bundle := appBundle(env.exe); bundle != "" {
			return Policy{Channel: "installer", CanInstall: env.writable(filepath.Dir(bundle)) && env.movable(bundle), path: bundle}
		}
	case "linux":
		return detectLinux(env)
	}
	return portable
}

// installedBySetup: the setup registers its folder under Uninstall\LowMail and
// puts uninstall.exe in it. That is the layout of the Tauri setup, which ours
// keeps. A copy of the folder elsewhere is a portable one.
func installedBySetup(env environment, dir string) bool {
	if !fileExists(filepath.Join(dir, "uninstall.exe")) {
		return false
	}
	for _, loc := range env.installLocations() {
		if sameFolder(strings.Trim(strings.TrimSpace(loc), `"`), dir) {
			return true
		}
	}
	return false
}

// sameFolder compares the folders, not their paths: one of them may go through
// a link (a profile moved to another disk).
func sameFolder(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// appBundle is the .app bundle holding exe (Foo.app/Contents/MacOS/foo), or "".
func appBundle(exe string) string {
	macos := filepath.Dir(exe)
	contents := filepath.Dir(macos)
	bundle := filepath.Dir(contents)
	if filepath.Base(macos) != "MacOS" || filepath.Base(contents) != "Contents" ||
		!strings.HasSuffix(strings.ToLower(bundle), ".app") {
		return ""
	}
	return bundle
}

func detectLinux(env environment) Policy {
	target := func(channel string) *string {
		return new(fmt.Sprintf("linux-%s-%s", targetArch(env.goarch), channel))
	}
	if image := appimage.File(env.getenv, env.exe); image != "" {
		return Policy{Channel: "appimage", CanInstall: env.writable(filepath.Dir(image)), Target: target("appimage"), path: image}
	}
	// The package manager that owns the executable installs its updates.
	channel := ""
	switch {
	case env.succeeds("dpkg-query", "-S", env.exe):
		channel = "deb"
	case env.succeeds("rpm", "-qf", env.exe):
		channel = "rpm"
	case strings.HasPrefix(env.exe, "/usr/"), strings.HasPrefix(env.exe, "/opt/"):
		return Policy{Channel: "package", path: env.exe}
	default:
		return Policy{Channel: "portable", path: env.exe}
	}
	if !env.installed("pkexec") {
		return Policy{Channel: "package", path: env.exe}
	}
	return Policy{Channel: channel, CanInstall: true, Target: target(channel), path: env.exe}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// dirWritable creates and removes a probe file in dir.
func dirWritable(dir string) bool {
	probe := filepath.Join(dir, fmt.Sprintf(".lowmail-update-check-%d", os.Getpid()))
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	f.Close()
	_ = os.Remove(probe)
	return true
}

func succeeds(program string, args ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, program, args...).Run() == nil
}

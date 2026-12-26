// Package appimage gives the programs LowMail starts from an AppImage the
// environment of the system instead of the image's own.
//
// The AppImage's launcher points the loader, GTK and WebKit at the libraries
// it carries. A browser or a mail program that inherits those variables loads
// the image's libraries instead of the system's and often does not start: a
// click on a link then does nothing. The relaunch after an update would look
// for them in the mount of the version that just quit.
package appimage

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// The variables set by the AppImage runtime, by the launcher Wails writes and
// by linuxdeploy's GTK plugin that are about this app alone, whatever their
// value. The GTK theme and backend forced on the image are not the user's
// choice either: the plugin overwrites them before the app sees them.
var own = map[string]bool{
	"APPDIR": true, "APPIMAGE": true, "ARGV0": true, "OWD": true,
	"APPIMAGE_GTK_THEME": true, "GDK_BACKEND": true, "GTK_THEME": true,
}

// Environ is os.Environ without what the AppImage added. Outside an AppImage
// it is os.Environ.
func Environ() []string { return Clean(os.Environ()) }

// Clean removes from environ what an AppImage's launcher added: its own
// variables, and the entries of any list that lie inside the image. Variables
// left empty are dropped, so the program sees its defaults.
func Clean(environ []string) []string {
	var dir string
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "APPDIR="); ok {
			dir = v
		}
	}
	// The launcher sets an absolute path; anything else is not an AppImage's
	// variable, and "/" would match every path.
	dir = path.Clean(dir)
	if !path.IsAbs(dir) || dir == "/" {
		return environ
	}
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, value, _ := strings.Cut(kv, "=")
		if own[name] {
			continue
		}
		if !strings.Contains(value, dir) {
			out = append(out, kv)
			continue
		}
		var kept []string
		for entry := range strings.SplitSeq(value, ":") {
			if !within(dir, entry) {
				kept = append(kept, entry)
			}
		}
		if rest := strings.Join(kept, ":"); strings.Trim(rest, ":") != "" {
			out = append(out, name+"="+rest)
		}
	}
	return out
}

// File is the AppImage that the program exe runs from, or "". The variables
// alone do not tell: a program that was installed in another way inherits them
// from one that runs from an AppImage.
func File(getenv func(string) string, exe string) string {
	if dir := getenv("APPDIR"); dir != "" {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		if !within(path.Clean(dir), exe) {
			return ""
		}
	}
	return getenv("APPIMAGE")
}

// within reports whether the path p is dir or lies inside it.
func within(dir, p string) bool {
	p = path.Clean(p)
	return p == dir || strings.HasPrefix(p, dir+"/")
}

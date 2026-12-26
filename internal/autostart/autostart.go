// Package autostart is the setting "Start with the system": it adds LowMail to
// the programs that start at sign-in, under the names the versions up to 0.3.0
// used, so a setting made in those stays and can be turned off.
//
//   - Windows: value LowMail of HKCU\Software\Microsoft\Windows\CurrentVersion\Run;
//   - macOS: ~/Library/LaunchAgents/LowMail.plist;
//   - Linux: ~/.config/autostart/LowMail.desktop.
//
// Wails has a manager for this too, but it cannot say Arg on macOS 13 and later
// (SMAppService) or starts a second copy at once there, registers the
// temporary mount of an AppImage on Linux, and does not see that the Task
// Manager turned the entry off on Windows.
package autostart

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// Arg is the argument LowMail is started with at sign-in: it then stays in the
// tray.
const Arg = "--autostart"

// name is what the entry is called on every system.
const name = "LowMail"

// entry is where a system keeps the setting. command returns the program that
// is registered now, or "" when there is none.
type entry interface {
	enabled() (bool, error)
	enable(program string) error
	disable() error
	command() (program string, current bool, err error)
}

// Enabled reports whether LowMail starts with the system.
func Enabled() bool {
	e, _, err := system()
	if err != nil {
		return false
	}
	on, err := e.enabled()
	if err != nil {
		slog.Warn("could not read whether LowMail starts with the system", "err", err)
	}
	return on
}

// Set adds LowMail to the programs the system starts at sign-in, or removes it.
func Set(on bool) error {
	e, program, err := system()
	if err == nil {
		if on {
			err = e.enable(program)
		} else {
			err = e.disable()
		}
	}
	if err != nil {
		return apperr.NewInternal("Could not change whether LowMail starts with the system.").WithDetail(err.Error())
	}
	return nil
}

// Refresh corrects an entry that is on but would no longer start LowMail: the
// AppImage was renamed, or the setup replaced a copy in Program Files. Call it
// when the app starts. An entry of another copy that still exists is left
// alone.
func Refresh() {
	e, program, err := system()
	if err == nil {
		err = refresh(e, program)
	}
	if err != nil && !errors.Is(err, errUnsupported) {
		slog.Warn("could not update the entry that starts LowMail with the system", "err", err)
	}
}

var errUnsupported = errors.New("not on this system")

func refresh(e entry, program string) error {
	on, err := e.enabled()
	if err != nil || !on {
		return err
	}
	registered, current, err := e.command()
	if err != nil || current {
		return err
	}
	if registered != program {
		if _, err := os.Stat(registered); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return e.enable(program)
}

// executable is the file to start at sign-in.
func executable() (string, error) {
	program, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(program); err == nil {
		program = resolved
	}
	return program, nil
}

// file is an entry that is a file of its own, as on macOS and Linux.
type file struct {
	path string
	// write makes the file's text, and read finds the program in it: false
	// when the entry is turned off.
	write func(program string) string
	read  func(text string) (program string, on bool)
}

func (f file) load() (string, error) {
	b, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

func (f file) enabled() (bool, error) {
	text, err := f.load()
	if text == "" {
		return false, err
	}
	_, on := f.read(text)
	return on, err
}

func (f file) command() (string, bool, error) {
	text, err := f.load()
	if err != nil {
		return "", false, err
	}
	program, _ := f.read(text)
	return program, text == f.write(program), nil
}

func (f file) enable(program string) error {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(f.path, []byte(f.write(program)), 0o644)
}

func (f file) disable() error {
	if err := os.Remove(f.path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// launchAgent is the property list macOS reads at sign-in.
func launchAgent(program string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + name + `</string>
	<key>AssociatedBundleIdentifiers</key>
	<string>dev.lowbloat.lowmail</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + escapeXML.Replace(program) + `</string>
		<string>` + Arg + `</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
</dict>
</plist>
`
}

var (
	escapeXML   = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	unescapeXML = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'", "&amp;", "&")
)

func readLaunchAgent(text string) (string, bool) {
	_, arguments, _ := strings.Cut(text, "<key>ProgramArguments</key>")
	_, arguments, _ = strings.Cut(arguments, "<string>")
	program, _, _ := strings.Cut(arguments, "</string>")
	return unescapeXML.Replace(program), true
}

// desktopEntry is the file Linux desktops read at sign-in.
func desktopEntry(program string) string {
	return `[Desktop Entry]
Type=Application
Version=1.0
Name=` + name + `
Comment=Light e-mail client for your own mail server
Exec=` + quoteExec(program) + ` ` + Arg + `
StartupNotify=false
Terminal=false
`
}

// quoteExec quotes an argument of an Exec key. Backslashes are escaped twice:
// for the quoted argument, and for the string values of desktop files.
func quoteExec(s string) string {
	s = strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`, `%`, `%%`).Replace(s)
	return `"` + s + `"`
}

func readDesktopEntry(text string) (program string, on bool) {
	on = true
	for line := range strings.Lines(text) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "Exec":
			program = unquoteExec(strings.TrimSpace(strings.TrimSuffix(value, Arg)))
		case "Hidden":
			on = on && value != "true"
		case "X-GNOME-Autostart-enabled":
			on = on && value != "false"
		}
	}
	return program, on
}

func unquoteExec(s string) string {
	// The versions up to 0.3.0 wrote the path as it was.
	quoted, ok := strings.CutPrefix(s, `"`)
	quoted, ok2 := strings.CutSuffix(quoted, `"`)
	if !ok || !ok2 {
		return s
	}
	return strings.NewReplacer(`\\\\`, `\`, `\\"`, `"`, "\\\\`", "`", `\\$`, `$`, `%%`, `%`).Replace(quoted)
}

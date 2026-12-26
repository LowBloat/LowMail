package autostart

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func files(t *testing.T) map[string]file {
	dir := t.TempDir()
	return map[string]file{
		"launch agent":  {path: filepath.Join(dir, "LaunchAgents", "LowMail.plist"), write: launchAgent, read: readLaunchAgent},
		"desktop entry": {path: filepath.Join(dir, "autostart", "LowMail.desktop"), write: desktopEntry, read: readDesktopEntry},
	}
}

func check(t *testing.T, e entry, on bool, program string) {
	t.Helper()
	if got, err := e.enabled(); err != nil || got != on {
		t.Fatalf("enabled: %v, %v; want %v", got, err, on)
	}
	if !on {
		return
	}
	if got, current, err := e.command(); err != nil || !current || got != program {
		t.Fatalf("starts %q (current %v), %v; want %q", got, current, err, program)
	}
}

func TestFiles(t *testing.T) {
	for kind, f := range files(t) {
		t.Run(kind, func(t *testing.T) {
			check(t, f, false, "")
			if err := f.disable(); err != nil {
				t.Fatal(err)
			}
			for _, program := range []string{"/usr/bin/lowmail-desktop", "/home/u/My Apps/LowMail & <co> 100% \"$x\" `y` \\z.AppImage"} {
				if err := f.enable(program); err != nil {
					t.Fatal(err)
				}
				check(t, f, true, program)
			}
			if err := f.disable(); err != nil {
				t.Fatal(err)
			}
			check(t, f, false, "")
		})
	}
}

func TestDesktopEntry(t *testing.T) {
	text := desktopEntry(`/a b/50%$.AppImage`)
	if !strings.Contains(text, "\nExec=\"/a b/50%%\\\\$.AppImage\" --autostart\n") {
		t.Errorf("%s", text)
	}
	// Turned off in the desktop's own settings.
	for _, line := range []string{"Hidden=true", "X-GNOME-Autostart-enabled=false"} {
		if _, on := readDesktopEntry(text + line + "\n"); on {
			t.Errorf("%s: on", line)
		}
	}
}

func TestLaunchAgentIsXML(t *testing.T) {
	var plist struct {
		Arguments []string `xml:"dict>array>string"`
		Strings   []string `xml:"dict>string"`
	}
	if err := xml.Unmarshal([]byte(launchAgent("/A & B/<x>")), &plist); err != nil {
		t.Fatal(err)
	}
	if strings.Join(plist.Arguments, "|") != "/A & B/<x>|--autostart" || plist.Strings[0] != "LowMail" {
		t.Fatalf("%+v", plist)
	}
}

// Entries as the versions up to 0.3.0 wrote them (crate auto-launch).
const (
	tauriDesktopEntry = "[Desktop Entry]\nType=Application\nVersion=1.0\nName=LowMail\nComment=LowMail startup script\nExec=%s --autostart\nStartupNotify=false\nTerminal=false"
	tauriLaunchAgent  = "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<plist version=\"1.0\">\n  <dict>\n  <key>Label</key>\n  <string>LowMail</string>\n  <key>ProgramArguments</key>\n  <array><string>%s</string><string>--autostart</string></array>\n  <key>RunAtLoad</key>\n  <true/>\n  </dict>\n</plist>"
)

func TestRefresh(t *testing.T) {
	dir := t.TempDir()
	here, other, gone := filepath.Join(dir, "new copy"), filepath.Join(dir, "other copy"), filepath.Join(dir, "gone copy")
	for _, p := range []string{here, other} {
		if err := os.WriteFile(p, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for kind, f := range files(t) {
		t.Run(kind, func(t *testing.T) {
			old := map[string]string{"launch agent": tauriLaunchAgent, "desktop entry": tauriDesktopEntry}[kind]
			// Off: it stays off.
			if err := refresh(f, here); err != nil {
				t.Fatal(err)
			}
			check(t, f, false, "")
			if err := f.enable(here); err != nil {
				t.Fatal(err)
			}
			for registered, want := range map[string]string{here: here, gone: here, other: other} {
				if err := os.WriteFile(f.path, []byte(strings.Replace(old, "%s", registered, 1)), 0o644); err != nil {
					t.Fatal(err)
				}
				if on, err := f.enabled(); !on || err != nil {
					t.Fatalf("entry of 0.3.0: %v, %v", on, err)
				}
				if err := refresh(f, here); err != nil {
					t.Fatal(err)
				}
				if got, current, err := f.command(); err != nil || got != want || current != (want == here) {
					t.Errorf("%s: starts %q (current %v), %v", filepath.Base(registered), got, current, err)
				}
			}
		})
	}
}

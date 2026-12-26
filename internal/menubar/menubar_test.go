package menubar

import (
	"encoding/json/v2"
	"reflect"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// labels names the nodes: "-" for a separator, the role's number for standard
// items.
func labels(nodes []node) []any {
	out := make([]any, len(nodes))
	for i, n := range nodes {
		switch n.kind {
		case separator:
			out[i] = "-"
		case standard:
			out[i] = n.role
		default:
			out[i] = n.label
		}
	}
	return out
}

// The description the interface sends.
const described = `{
	"about": {"id": "about", "label": "Sobre o LowMail"},
	"menus": [
		{"label": "File", "entries": [
			{"separator": true},
			{"id": "file/New message", "label": "New message", "accelerator": "CmdOrCtrl+N"},
			{"separator": true},
			{"separator": true},
			{"id": "file/Print", "label": "Print", "accelerator": "CmdOrCtrl+P", "disabled": true},
			{"id": "file/Bad", "label": "Bad", "accelerator": "Hyper+K"},
			{"id": "", "label": "No id"},
			{"separator": true}
		]},
		{"label": "View", "entries": [
			{"id": "view/Refresh", "label": "Refresh", "accelerator": "F5"},
			{"id": "view/Unread", "label": "Unread", "checked": true, "disabled": true},
			{"id": "view/Off", "label": "Off", "checked": false}
		]},
		{"label": "", "entries": []}
	]
}`

func description(t *testing.T) Description {
	t.Helper()
	var d Description
	if err := json.Unmarshal([]byte(described), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestLayout(t *testing.T) {
	bar := layout("LowMail", description(t))
	if got, want := labels(bar), []any{"LowMail", "Edit", "File", "View", "Window"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("menus %v, want %v", got, want)
	}
	for _, m := range bar {
		if m.kind != submenu {
			t.Errorf("%s is not a submenu", m.label)
		}
	}
	for i, want := range map[int][]any{
		0: {"Sobre o LowMail", "-", application.ServicesMenu, "-", application.Hide, application.HideOthers, application.ShowAll, "-", application.Quit},
		1: {application.Undo, application.Redo, "-", application.Cut, application.Copy, application.Paste, application.SelectAll},
		4: {application.Minimise, application.Zoom, application.ToggleFullscreen, "-", application.BringAllToFront},
	} {
		if got := labels(bar[i].children); !reflect.DeepEqual(got, want) {
			t.Errorf("menu %s: %v, want %v", bar[i].label, got, want)
		}
	}
	if bar[0].children[0].id != "about" {
		t.Errorf("about id %q", bar[0].children[0].id)
	}
	wantFile := []node{
		{kind: item, id: "file/New message", label: "New message", accelerator: "CmdOrCtrl+N"},
		{kind: separator},
		{kind: item, id: "file/Print", label: "Print", accelerator: "CmdOrCtrl+P", disabled: true},
		// An accelerator Wails cannot parse is dropped, not the item.
		{kind: item, id: "file/Bad", label: "Bad"},
	}
	if got := bar[2].children; !reflect.DeepEqual(got, wantFile) {
		t.Errorf("file menu\n%+v\nwant\n%+v", got, wantFile)
	}
	wantView := []node{
		{kind: item, id: "view/Refresh", label: "Refresh", accelerator: "F5"},
		{kind: checkbox, id: "view/Unread", label: "Unread", checked: true, disabled: true},
		{kind: checkbox, id: "view/Off", label: "Off"},
	}
	if got := bar[3].children; !reflect.DeepEqual(got, wantView) {
		t.Errorf("view menu\n%+v\nwant\n%+v", got, wantView)
	}
}

func TestLayoutWithoutDescription(t *testing.T) {
	bar := layout("LowMail", Description{})
	if got, want := labels(bar), []any{"LowMail", "Edit", "Window"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("menus %v, want %v", got, want)
	}
	if got := labels(bar[0].children)[0]; got != application.ServicesMenu {
		t.Errorf("first app menu item %v", got)
	}
}

func TestValidAccelerator(t *testing.T) {
	for s, want := range map[string]bool{
		"CmdOrCtrl+N":           true,
		"CmdOrCtrl+Shift+Enter": true,
		"F5":                    true,
		"F35":                   true,
		"F36":                   false,
		"F0":                    false,
		"F05":                   false,
		"f":                     true,
		",":                     true,
		"Alt+Page Up":           true,
		"Ctrl+Plus":             true,
		"CmdOrCtrl+":            false,
		"Hyper+K":               false,
		"PageUp":                false,
		"":                      false,
	} {
		if got := validAccelerator(s); got != want {
			t.Errorf("%q: %v, want %v", s, got, want)
		}
	}
}

// Standard items need a running Wails app (their labels use its name), so the
// native menu is checked on the app's own menus.
func TestBuild(t *testing.T) {
	bar := layout("LowMail", description(t))
	menu := build(bar[2:4], func(string) {})
	file := menu.ItemAt(0)
	if file == nil || !file.IsSubmenu() || file.Label() != "File" {
		t.Fatalf("first menu %+v", file)
	}
	sub := file.GetSubmenu()
	compose, sep, print, bad := sub.ItemAt(0), sub.ItemAt(1), sub.ItemAt(2), sub.ItemAt(3)
	if compose.Label() != "New message" || !compose.Enabled() || compose.IsCheckbox() || compose.GetAccelerator() == "" {
		t.Errorf("new message: %q enabled=%v accelerator=%q", compose.Label(), compose.Enabled(), compose.GetAccelerator())
	}
	if !sep.IsSeparator() {
		t.Error("second item is not a separator")
	}
	if print.Enabled() {
		t.Error("print is enabled")
	}
	if bad.GetAccelerator() != "" || sub.ItemAt(4) != nil {
		t.Errorf("last item %q", bad.GetAccelerator())
	}
	unread := menu.ItemAt(1).GetSubmenu().ItemAt(1)
	if !unread.IsCheckbox() || !unread.Checked() || unread.Enabled() {
		t.Errorf("unread: checkbox=%v checked=%v enabled=%v", unread.IsCheckbox(), unread.Checked(), unread.Enabled())
	}
}

func TestBarKeepsOnePreviousMenu(t *testing.T) {
	var installed []*application.Menu
	b := New("LowMail", func(m *application.Menu) { installed = append(installed, m) }, func(string) {})
	for range 2 {
		b.install(build([]node{{kind: item, id: "x", label: "X"}}, b.onClick))
	}
	if len(installed) != 2 || installed[0] == installed[1] {
		t.Fatalf("installed %d menus", len(installed))
	}
	if b.current != installed[1] || b.previous != installed[0] {
		t.Error("current and previous menus not kept")
	}
}

// Package menubar is the macOS menu bar. The interface describes its menus
// (command set_app_menu) and sends the description again whenever their state
// changes; a Bar replaces the native menu bar with it and reports clicks with
// the entry's id. Windows and Linux keep the menus the page draws in its title
// bar and have no menu bar to set, but the code builds on every OS so that it
// is compiled and tested everywhere.
package menubar

import (
	"log/slog"
	"strconv"
	"strings"
	"unicode"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// Event is emitted with a Click when an entry of the menu bar is chosen.
const Event = "app-menu"

// Click is the payload of Event.
type Click struct {
	ID string `json:"id"`
}

// Description is what set_app_menu receives: the About item and the app's own
// menus, which go between the standard Edit and Window menus.
type Description struct {
	About Entry  `json:"about"`
	Menus []Menu `json:"menus"`
}

// Menu is one menu of the bar.
type Menu struct {
	Label   string  `json:"label"`
	Entries []Entry `json:"entries"`
}

// Entry is an item, a check box (Checked set) or a separator.
type Entry struct {
	Separator bool   `json:"separator,omitempty"`
	ID        string `json:"id,omitempty"`
	Label     string `json:"label,omitempty"`
	// Accelerator in Wails notation: "CmdOrCtrl+Shift+Enter", "F5".
	Accelerator string `json:"accelerator,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
	Checked     *bool  `json:"checked,omitempty"`
}

type kind int

const (
	item kind = iota
	checkbox
	separator
	submenu
	// standard is an item the system implements (Copy, Hide, Quit...).
	standard
)

// node is one entry of the native menu bar.
type node struct {
	kind        kind
	role        application.Role
	id          string
	label       string
	accelerator string
	disabled    bool
	checked     bool
	children    []node
}

// standards makes the nodes of standard items; NoRole stands for a separator.
func standards(roles ...application.Role) []node {
	out := make([]node, len(roles))
	for i, r := range roles {
		if r == application.NoRole {
			out[i] = node{kind: separator}
		} else {
			out[i] = node{kind: standard, role: r}
		}
	}
	return out
}

// layout makes the macOS menu bar: the application menu (About, Services,
// Hide, Quit), the standard Edit menu, so Command+C and friends keep working in
// text fields, the described menus, and the standard Window menu.
func layout(appName string, d Description) []node {
	var app []node
	if d.About.ID != "" {
		label := d.About.Label
		if label == "" {
			label = "About " + appName
		}
		app = append(app, node{kind: item, id: d.About.ID, label: label}, node{kind: separator})
	}
	app = append(app, standards(
		application.ServicesMenu, application.NoRole,
		application.Hide, application.HideOthers, application.ShowAll, application.NoRole,
		application.Quit)...)

	bar := []node{
		{kind: submenu, label: appName, children: app},
		{kind: submenu, label: "Edit", children: standards(
			application.Undo, application.Redo, application.NoRole,
			application.Cut, application.Copy, application.Paste, application.SelectAll)},
	}
	for _, m := range d.Menus {
		if strings.TrimSpace(m.Label) != "" {
			bar = append(bar, node{kind: submenu, label: m.Label, children: entries(m.Entries)})
		}
	}
	return append(bar, node{kind: submenu, label: "Window", children: standards(
		application.Minimise, application.Zoom, application.ToggleFullscreen, application.NoRole,
		application.BringAllToFront)})
}

// entries translates described entries, dropping those without an id or label
// and separators at the edges or next to each other.
func entries(described []Entry) []node {
	var out []node
	for _, e := range described {
		if e.Separator {
			if len(out) > 0 && out[len(out)-1].kind != separator {
				out = append(out, node{kind: separator})
			}
			continue
		}
		if e.ID == "" || e.Label == "" {
			continue
		}
		n := node{kind: item, id: e.ID, label: e.Label, disabled: e.Disabled}
		if e.Checked != nil {
			n.kind, n.checked = checkbox, *e.Checked
		}
		switch {
		case e.Accelerator == "":
		case validAccelerator(e.Accelerator):
			n.accelerator = e.Accelerator
		default:
			slog.Warn("menu bar: ignoring an invalid accelerator", "item", e.Label, "accelerator", e.Accelerator)
		}
		out = append(out, n)
	}
	if n := len(out); n > 0 && out[n-1].kind == separator {
		out = out[:n-1]
	}
	return out
}

// Modifiers and named keys Wails accepts in an accelerator
// (pkg/application/keys.go); it reports any other as an error.
var (
	modifiers = map[string]bool{
		"cmdorctrl": true, "cmd": true, "command": true, "ctrl": true,
		"optionoralt": true, "alt": true, "option": true, "shift": true, "super": true,
	}
	namedKeys = map[string]bool{
		"plus": true, "backspace": true, "tab": true, "return": true, "enter": true,
		"escape": true, "left": true, "right": true, "up": true, "down": true,
		"space": true, "delete": true, "forward delete": true, "home": true,
		"end": true, "page up": true, "page down": true, "numlock": true,
	}
)

// validAccelerator reports whether Wails can parse s: modifiers joined by "+",
// then a named key, a function key F1-F35 or one printable character.
func validAccelerator(s string) bool {
	parts := strings.Split(strings.ToLower(s), "+")
	key := parts[len(parts)-1]
	for _, m := range parts[:len(parts)-1] {
		if !modifiers[m] {
			return false
		}
	}
	if namedKeys[key] {
		return true
	}
	if number, ok := strings.CutPrefix(key, "f"); ok && number != "" && number[0] != '0' {
		n, err := strconv.ParseUint(number, 10, 8)
		return err == nil && n <= 35
	}
	return len(key) == 1 && unicode.IsPrint(rune(key[0]))
}

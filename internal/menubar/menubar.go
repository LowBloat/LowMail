package menubar

import (
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// Bar replaces the application menu each time the interface describes it.
type Bar struct {
	appName string
	set     func(*application.Menu)
	onClick func(id string)

	mu sync.Mutex
	// The menu on screen and the one before it. The one before is released
	// on the next change rather than at once, so a click already on its way
	// from the replaced menu still finds its item.
	current, previous *application.Menu
}

// New returns a Bar that installs menus with set (the Menu.SetApplicationMenu
// of the Wails app) and reports clicks to onClick, which sends Event to the
// interface.
func New(appName string, set func(*application.Menu), onClick func(id string)) *Bar {
	return &Bar{appName: appName, set: set, onClick: onClick}
}

// Set replaces the menu bar with the described one. The zero Description
// leaves only the standard menus: set it before the app runs, or macOS shows
// Wails' default menu, with Reload and developer tools, until the page loads.
func (b *Bar) Set(d Description) { b.install(build(layout(b.appName, d), b.onClick)) }

func (b *Bar) install(menu *application.Menu) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.set(menu)
	if old := b.previous; old != nil {
		// Releasing native items belongs on the main thread.
		application.InvokeAsync(old.Destroy)
	}
	b.previous, b.current = b.current, menu
}

// build makes the Wails menu for nodes; choosing an item calls onClick with
// its id.
func build(nodes []node, onClick func(id string)) *application.Menu {
	menu := application.NewMenu()
	add(menu, nodes, onClick)
	return menu
}

func add(menu *application.Menu, nodes []node, onClick func(id string)) {
	for _, n := range nodes {
		switch n.kind {
		case separator:
			menu.AddSeparator()
		case submenu:
			add(menu.AddSubmenu(n.label), n.children, onClick)
		case standard:
			menu.AddRole(n.role)
		case item, checkbox:
			var entry *application.MenuItem
			if n.kind == checkbox {
				entry = menu.AddCheckbox(n.label, n.checked)
			} else {
				entry = menu.Add(n.label)
			}
			entry.SetEnabled(!n.disabled)
			if n.accelerator != "" {
				entry.SetAccelerator(n.accelerator)
			}
			entry.OnClick(func(*application.Context) { onClick(n.id) })
		}
	}
}

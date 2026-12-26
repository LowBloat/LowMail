package desktop

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/autostart"
)

const (
	// The interface has one database owner of its own, beside the accounts.
	appOwner = "app"
	// desktopKey is the database key of preferences.
	desktopKey = "desktop"

	appName = "LowMail"
)

// The window starts hidden and shows once the page has drawn itself, so it
// never flashes a blank one. A page that never does is shown after a while.

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// windowPainted: the page drew itself, now or again with another theme.
func (a *App) windowPainted(background string) error {
	if !hexColor.MatchString(background) {
		return apperr.NewInvalid("Invalid arguments.").WithDetail("background is not #rrggbb")
	}
	a.host.setBackground(background)
	a.showFirst()
	return nil
}

// waitsForPage says whether the window has not been shown, or left hidden, yet.
func (a *App) waitsForPage() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.shown
}

// showFirst shows the window as the app opens, once, unless the app starts in
// the tray.
func (a *App) showFirst() {
	a.mu.Lock()
	first, show := !a.shown, !a.startsHidden && !a.exiting
	a.shown = true
	a.mu.Unlock()
	switch {
	case first && show:
		a.host.showWindow()
	case first:
		// The page was awake to draw itself: it rests now, as after a close
		// to the tray.
		a.host.hideWindow()
	}
}

// show brings the window back: from the tray, or for a second launch. One the
// page has not drawn yet waits for showFirst.
func (a *App) show() {
	a.mu.Lock()
	show := a.shown && !a.exiting
	a.startsHidden = false
	a.mu.Unlock()
	if show {
		a.host.showWindow()
	}
}

// startsInTray: launched by the system at log-in, for an app that lives in
// the tray.
func (a *App) startsInTray(args []string) bool {
	return !a.mobile && a.closeToTray && slices.Contains(args, autostart.Arg)
}

// mailtoLinks are the addresses among the arguments of a launch.
func mailtoLinks(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(arg string) bool {
		return len(arg) < len("mailto:") || !strings.EqualFold(arg[:len("mailto:")], "mailto:")
	})
}

// openLinks hands mailto: addresses to the page, for the compose window: at
// once when it is there, else when it asks (startupLinks).
func (a *App) openLinks(links []string) {
	a.mu.Lock()
	ready := a.linksAsked
	if !ready {
		a.links = append(a.links, links...)
	}
	a.mu.Unlock()
	if ready {
		for _, link := range links {
			a.send("open-url", link)
		}
	}
}

// startupLinks are the addresses the app was started with, given once.
func (a *App) startupLinks() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	links := a.links
	a.links, a.linksAsked = nil, true
	return links
}

// secondLaunch: the app was started again; the copy that runs shows itself
// and takes over what the new one was given.
func (a *App) secondLaunch(args []string) {
	a.openLinks(mailtoLinks(args))
	a.show()
}

// preferences of the desktop shell. They apply before any account signs in,
// so they are not among an account's settings.
type preferences struct {
	// CloseToTray: closing the window keeps the app in the tray, with alerts
	// for new mail.
	CloseToTray bool `json:"closeToTray"`
}

func (a *App) loadPreferences() preferences {
	saved, _, _ := a.store.Value[struct {
		CloseToTray *bool `json:"closeToTray"`
	}](appOwner, desktopKey)
	on := true
	return preferences{CloseToTray: *cmp.Or(saved.CloseToTray, &on)}
}

func (a *App) setCloseToTray(on bool) error {
	if err := a.store.SetValue(appOwner, desktopKey, preferences{CloseToTray: on}); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closeToTray = on
	return nil
}

type desktopSettings struct {
	CloseToTray bool `json:"closeToTray"`
	Autostart   bool `json:"autostart"`
}

func (a *App) desktopSettings() desktopSettings {
	autostart := a.autostartOn()
	a.mu.Lock()
	defer a.mu.Unlock()
	return desktopSettings{CloseToTray: a.closeToTray, Autostart: autostart}
}

func (a *App) startWithSystem(on bool) error {
	if err := a.setAutostart(on); err != nil {
		return apperr.NewInternal("Could not change whether LowMail starts with the system.").WithDetail(errorText(err))
	}
	return nil
}

// trayLabels are those of the tray's menu, in the language of the interface.
func trayLabels(language string) (open, quit string) {
	switch language = strings.ToLower(language); {
	case strings.HasPrefix(language, "pt"):
		return "Abrir o LowMail", "Sair do LowMail"
	case strings.HasPrefix(language, "vi"):
		return "Mở LowMail", "Thoát LowMail"
	}
	return "Open LowMail", "Quit LowMail"
}

// trayTooltip has the unread count, in words the interface chose.
func trayTooltip(count uint32, text string) string {
	text = strings.TrimSpace(text)
	if count == 0 || text == "" {
		return appName
	}
	// Windows cuts a tooltip at 127 characters.
	return firstRunes(text, 120)
}

func firstRunes(text string, n int) string {
	if long := []rune(text); len(long) > n {
		return string(long[:n])
	}
	return text
}

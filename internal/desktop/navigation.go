package desktop

import (
	"log/slog"
	"net/url"
	"strings"
)

// The page opens links itself, through open_external. This is the second line
// of defence: whatever a message holds, or the page gets wrong, the window
// never leaves the app and never opens another one. WebView2, WKWebView and
// WebKitGTK all follow a link by default, and Wails leaves it at that; so the
// app asks each of them first (guardNavigation).

// decision about an address the webview wants to load.
type decision int

const (
	// allow it to load.
	allow decision = iota
	// block it: nothing happens.
	block
	// openOutside blocks it and hands it to the user's default app.
	openOutside
)

// decide judges a navigation of the window, or of a frame in it. clicked: the
// user followed a link. A message can also navigate by itself (a refresh, a
// form, a frame in it), which must not reach the browser.
func decide(address string, mainFrame, clicked bool) decision {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil {
		return block
	}
	switch strings.ToLower(u.Scheme) {
	case "wails":
		return allow
	case "about":
		return allow // about:blank and about:srcdoc, the frame of a message.
	case "data", "blob":
		if !mainFrame {
			return allow
		}
	case "http", "https":
		if u.Hostname() == "wails.localhost" {
			return allow
		}
		if clicked {
			return openOutside
		}
	case "mailto", "tel", "sms":
		if clicked {
			return openOutside
		}
	}
	return block
}

// decideWindow judges a request for a new window. None opens, ever.
func decideWindow(address string, clicked bool) decision {
	if decide(address, true, clicked) == openOutside {
		return openOutside
	}
	return block
}

// followLink follows a link the webview was about to: an e-mail address in the
// composer, as the page does, the rest in the user's default app.
func (a *App) followLink(address string) {
	go func() {
		if mail := mailtoLinks([]string{address}); len(mail) > 0 {
			a.openLinks(mail)
		} else if err := a.openURL(address); err != nil {
			slog.Warn("a link could not be opened", "error", errorText(err))
		}
	}()
}

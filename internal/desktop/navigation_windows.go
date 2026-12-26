package desktop

import (
	"errors"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// Positions in the tables of WebView2 (WebView2.h).
const (
	addNavigationStarting      = 7
	addFrameNavigationStarting = 17
	addNewWindowRequested      = 44

	navigationURI           = 3
	navigationUserInitiated = 4
	navigationCancel        = 8

	newWindowURI           = 3
	newWindowHandled       = 6
	newWindowUserInitiated = 8

	addLaunchingExternalURIScheme = 117 // ICoreWebView2_18
	externalURI                   = 3
	externalUserInitiated         = 5
	externalCancel                = 7
)

var (
	iidNavigationStarting = guid("{9ADBE429-F36D-432B-9DDC-F8881FBD76E3}")
	iidNewWindowRequested = guid("{D4C185FE-C81C-4989-97AF-2D3FA7AB5651}")
	iidExternalURIScheme  = guid("{74F712E0-8165-43A9-A13F-0CCE597E75DF}")
	iidWebView2V18        = guid("{7A626017-28BE-49B2-B865-3BA2B3522D90}")
)

// guardNavigation keeps the window on the app's page, and links out of it. The
// first page is the app's own. If the webview is not found, the page's own
// handling of links is left.
func guardNavigation(win *application.WebviewWindow, open func(address string)) {
	guard := &navigationGuard{open: open}
	eachWebview(win, "links are not kept out of the window", guard.install)
}

type navigationGuard struct {
	open func(address string)
	// handlers must stay reachable, those of a webview that went away too.
	handlers []*eventHandler
}

func (g *navigationGuard) install(webview, _ *comObject) error {
	navigation := func(mainFrame bool) *eventHandler {
		return newEventHandler(iidNavigationStarting, func(args *comObject) {
			address := args.text(navigationURI)
			// In a frame, "by the user" also covers what loads by itself soon
			// after any click: such as a frame in the message just opened.
			clicked := mainFrame && args.flag(navigationUserInitiated)
			decided := decide(address, mainFrame, clicked)
			if decided != allow {
				_ = args.call(navigationCancel, 1)
			}
			if decided == openOutside {
				g.open(address)
			}
		})
	}
	newWindow := newEventHandler(iidNewWindowRequested, func(args *comObject) {
		// Handled without a window of ours means none opens.
		_ = args.call(newWindowHandled, 1)
		address := args.text(newWindowURI)
		if decideWindow(address, args.flag(newWindowUserInitiated)) == openOutside {
			g.open(address)
		}
	})
	// Addresses of other apps (mailto:, tel:) are no navigation to WebView2: it
	// would ask Windows to open them.
	external := newEventHandler(iidExternalURIScheme, func(args *comObject) {
		_ = args.call(externalCancel, 1)
		address := args.text(externalURI)
		if decide(address, true, args.flag(externalUserInitiated)) == openOutside {
			g.open(address)
		}
	})
	add := func(to *comObject, method int, handler *eventHandler) error {
		g.handlers = append(g.handlers, handler)
		var token int64
		return to.call(method, uintptr(unsafe.Pointer(handler)), uintptr(unsafe.Pointer(&token)))
	}
	err := errors.Join(
		add(webview, addNavigationStarting, navigation(true)),
		add(webview, addFrameNavigationStarting, navigation(false)),
		add(webview, addNewWindowRequested, newWindow),
	)
	// WebView2 has this one since 2023.
	if webview18, missing := webview.as(&iidWebView2V18); missing == nil {
		defer webview18.release()
		err = errors.Join(err, add(webview18, addLaunchingExternalURIScheme, external))
	}
	return err
}

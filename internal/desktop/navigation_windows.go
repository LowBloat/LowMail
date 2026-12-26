package desktop

import (
	"errors"
	"log/slog"
	"reflect"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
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

// guardNavigation keeps the window on the app's page, and links out of it.
// Wails gives no access to the webview, so it is found by reflection; if that
// fails after an update of Wails, the page's own handling of links is left.
func guardNavigation(win *application.WebviewWindow, open func(address string)) {
	guard := &navigationGuard{open: open}
	// The first page is the app's own. A webview that Wails makes anew, after
	// a crash, loads it again.
	win.OnWindowEvent(events.Windows.WebViewNavigationCompleted, func(*application.WindowEvent) {
		application.InvokeSync(func() {
			if err := guard.install(win); err != nil {
				slog.Error("links are not kept out of the window", "error", err)
			}
		})
	})
}

type navigationGuard struct {
	open func(address string)
	// webview is the one with the handlers now.
	webview *comObject
	// handlers must stay reachable, those of a webview that went away too.
	handlers []*eventHandler
}

func (g *navigationGuard) install(win *application.WebviewWindow) error {
	webview := webview2Of(win)
	if webview == nil {
		return errors.New("Wails' WebView2 was not found")
	}
	if webview == g.webview {
		return nil
	}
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
	g.webview = webview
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

// webview2Of is the ICoreWebView2 of a window; nil when it is not there.
func webview2Of(win *application.WebviewWindow) *comObject {
	window := reflect.ValueOf(win).Elem().FieldByName("impl")
	if !window.IsValid() || window.Kind() != reflect.Interface || window.IsNil() {
		return nil
	}
	browser := pointerField(window.Elem(), "chromium")
	core := pointerField(browser, "webview")
	if !core.IsValid() {
		return nil
	}
	return (*comObject)(core.UnsafePointer())
}

// pointerField is a field, itself a pointer that is set, of a struct behind a
// pointer; the zero Value when there is none.
func pointerField(v reflect.Value, name string) reflect.Value {
	if !v.IsValid() || v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return reflect.Value{}
	}
	field := v.Elem().FieldByName(name)
	if !field.IsValid() || field.Kind() != reflect.Pointer || field.IsNil() {
		return reflect.Value{}
	}
	return field
}

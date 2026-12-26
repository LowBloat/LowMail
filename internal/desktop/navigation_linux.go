//go:build !android

package desktop

import (
	"errors"
	"log/slog"
	"reflect"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

// WebKitPolicyDecisionType.
const (
	navigationAction = 0
	newWindowAction  = 1

	linkClicked = 0 // WEBKIT_NAVIGATION_TYPE_LINK_CLICKED
)

// guardNavigation keeps the window on the app's page, and links out of it, by
// answering WebKitGTK's decide-policy signal. The functions are those of the
// WebKitGTK Wails loaded already, whichever version that is. The webview is
// found by reflection; without it, the page's own handling of links is left.
func guardNavigation(win *application.WebviewWindow, open func(address string)) {
	guard := &navigationGuard{open: open}
	// The first page is the app's own.
	install := sync.OnceFunc(func() {
		application.InvokeSync(func() {
			if err := guard.install(win); err != nil {
				slog.Error("links are not kept out of the window", "error", err)
			}
		})
	})
	win.OnWindowEvent(events.Linux.WindowLoadFinished, func(*application.WindowEvent) { install() })
}

type navigationGuard struct {
	open func(address string)

	actionOf       func(decision uintptr) uintptr
	requestOf      func(action uintptr) uintptr
	uriOf          func(request uintptr) string
	navigationType func(action uintptr) int32
	ignore         func(decision uintptr)
}

func (g *navigationGuard) install(win *application.WebviewWindow) error {
	var connect func(instance uintptr, signal string, handler, data, destroyData uintptr, flags int32) uint64
	for name, function := range map[string]any{
		"g_signal_connect_data":                                   &connect,
		"webkit_navigation_policy_decision_get_navigation_action": &g.actionOf,
		"webkit_navigation_action_get_request":                    &g.requestOf,
		"webkit_uri_request_get_uri":                              &g.uriOf,
		"webkit_navigation_action_get_navigation_type":            &g.navigationType,
		"webkit_policy_decision_ignore":                           &g.ignore,
	} {
		symbol, err := purego.Dlsym(purego.RTLD_DEFAULT, name)
		if err != nil {
			return err
		}
		purego.RegisterFunc(function, symbol)
	}
	webview := webviewOf(win)
	if webview == 0 {
		return errors.New("Wails' WebKitWebView was not found")
	}
	connect(webview, "decide-policy", purego.NewCallback(g.decidePolicy), 0, 0, 0)
	return nil
}

// decidePolicy answers the signal: 1 when the decision is taken here, 0 to let
// WebKit go on.
func (g *navigationGuard) decidePolicy(_, policy uintptr, kind int32, _ uintptr) uintptr {
	if kind != navigationAction && kind != newWindowAction {
		return 0
	}
	action := g.actionOf(policy)
	address := g.uriOf(g.requestOf(action))
	clicked := g.navigationType(action) == linkClicked
	var decided decision
	if kind == newWindowAction {
		decided = decideWindow(address, clicked)
	} else {
		// WebKitGTK does not say which frame it is. That only matters for
		// data: and blob:, which WebKit itself keeps out of the main frame.
		decided = decide(address, false, clicked)
	}
	if decided == allow {
		return 0
	}
	g.ignore(policy)
	if decided == openOutside {
		g.open(address)
	}
	return 1
}

// webviewOf is the WebKitWebView of a window; 0 when it is not there. Wails
// has it as a pointer or, without cgo, as a number.
func webviewOf(win *application.WebviewWindow) uintptr {
	window := reflect.ValueOf(win).Elem().FieldByName("impl")
	if !window.IsValid() || window.Kind() != reflect.Interface || window.IsNil() {
		return 0
	}
	implementation := window.Elem()
	if implementation.Kind() != reflect.Pointer || implementation.IsNil() || implementation.Elem().Kind() != reflect.Struct {
		return 0
	}
	switch field := implementation.Elem().FieldByName("webview"); field.Kind() {
	case reflect.UnsafePointer, reflect.Pointer:
		return uintptr(unsafe.Pointer(field.UnsafePointer()))
	case reflect.Uintptr:
		return uintptr(field.Uint())
	}
	return 0
}

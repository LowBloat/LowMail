package desktop

import (
	"errors"
	"log/slog"
	"reflect"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"golang.org/x/sys/windows"
)

// Positions in the tables of WebView2 (WebView2.h).
const (
	callDevToolsProtocolMethod = 36 // ICoreWebView2
	putIsVisible               = 4  // ICoreWebView2Controller
)

// eachWebview calls use on the main thread with the webview of a window, and
// its controller, when its first page has loaded, and again with each one Wails
// makes anew after a crash. Wails gives no access to them, so they are found by
// reflection, which an update of Wails can break; the log then says what is
// missing.
func eachWebview(win *application.WebviewWindow, missing string, use func(webview, controller *comObject) error) {
	var known *comObject
	win.OnWindowEvent(events.Windows.WebViewNavigationCompleted, func(*application.WindowEvent) {
		// The main thread is done with that event by then.
		application.InvokeSync(func() {
			webview, controller := webviewPart(win, "webview"), webviewPart(win, "controller")
			if webview != nil && webview == known {
				return
			}
			err := errors.New("Wails' WebView2 was not found")
			if webview != nil && controller != nil {
				// Held for good: the next one never has the same address.
				webview.hold()
				known = webview
				err = use(webview, controller)
			}
			if err != nil {
				slog.Error(missing, "error", err)
			}
		})
	})
}

// tuneWebview undoes two things Wails does to the webview. waits says whether
// the window still waits for its page to draw itself.
func tuneWebview(win *application.WebviewWindow, waits func() bool) {
	eachWebview(win, "the window opens late or is slow", func(webview, controller *comObject) error {
		// Wails hides the webview of a hidden window once its page loaded,
		// and a hidden page never draws: it would not say window_painted,
		// and the window would open at firstShowLimit.
		var err error
		if waits() {
			err = controller.call(putIsVisible, 1)
		}
		// Wails watches the requests of the page through DevTools, to
		// cancel those the page gives up. All of them come with their body
		// to the main thread, several times: attaching a file took three
		// times as long. No call of LowMail is cancelled that way.
		// Those on their way are still Wails' to let go.
		return errors.Join(err,
			callDevTools(webview, "Fetch.enable", `{"patterns":[{"urlPattern":"none:"}]}`),
			callDevTools(webview, "Network.disable", "{}"))
	})
}

// callDevTools runs a method of the DevTools protocol without waiting for it.
func callDevTools(webview *comObject, method, parameters string) error {
	name, nameErr := windows.UTF16PtrFromString(method)
	args, argsErr := windows.UTF16PtrFromString(parameters)
	if err := errors.Join(nameErr, argsErr); err != nil {
		return err
	}
	return webview.call(callDevToolsProtocolMethod, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(args)), 0)
}

// webviewPart is a COM object Wails keeps about the webview of a window; nil
// when it is not there.
func webviewPart(win *application.WebviewWindow, field string) *comObject {
	window := reflect.ValueOf(win).Elem().FieldByName("impl")
	if !window.IsValid() || window.Kind() != reflect.Interface || window.IsNil() {
		return nil
	}
	part := pointerField(pointerField(window.Elem(), "chromium"), field)
	if !part.IsValid() {
		return nil
	}
	return (*comObject)(part.UnsafePointer())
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

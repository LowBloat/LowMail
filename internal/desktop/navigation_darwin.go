package desktop

import (
	"log/slog"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	linkActivated = 0 // WKNavigationTypeLinkActivated

	policyCancel = 0 // WKNavigationActionPolicyCancel
	policyAllow  = 1 // WKNavigationActionPolicyAllow
)

// guardNavigation keeps the window on the app's page, and links out of it, by
// giving the delegate of Wails' webview the method WebKit asks first. WebKit
// looks for it when the webview is made, so it must be there before the app
// runs. A new window never opens: Wails implements no method that makes one.
func guardNavigation(_ *application.WebviewWindow, open func(address string)) {
	class := objc.GetClass("WebviewWindowDelegate")
	if class == 0 {
		// Wails without cgo makes the class later; the releases use cgo.
		slog.Error("links are not kept out of the window: no delegate")
		return
	}
	var (
		request        = objc.RegisterName("request")
		url            = objc.RegisterName("URL")
		absoluteString = objc.RegisterName("absoluteString")
		utf8           = objc.RegisterName("UTF8String")
		navigationType = objc.RegisterName("navigationType")
		targetFrame    = objc.RegisterName("targetFrame")
		isMainFrame    = objc.RegisterName("isMainFrame")
	)
	decidePolicy := objc.NewIMP(func(_ objc.ID, _ objc.SEL, _, action objc.ID, answer objc.Block) {
		var address string
		if text := action.Send(request).Send(url).Send(absoluteString); text != 0 {
			address = objc.Send[string](text, utf8)
		}
		clicked := objc.Send[int](action, navigationType) == linkActivated
		var decided decision
		if frame := action.Send(targetFrame); frame == 0 {
			decided = decideWindow(address, clicked)
		} else {
			decided = decide(address, objc.Send[bool](frame, isMainFrame), clicked)
		}
		if decided == openOutside {
			open(address)
		}
		if decided == allow {
			callBlock(answer, policyAllow)
		} else {
			callBlock(answer, policyCancel)
		}
	})
	selector := objc.RegisterName("webView:decidePolicyForNavigationAction:decisionHandler:")
	if !class.AddMethod(selector, decidePolicy, "v@:@@@?") {
		slog.Error("links are not kept out of the window: the delegate decides by itself")
	}
}

// callBlock calls a block that WebKit made: void (^)(NSInteger). Its own
// Invoke knows only the blocks made in Go.
func callBlock(block objc.Block, argument uintptr) {
	// The beginning of every block, as the compilers lay it out
	// (https://clang.llvm.org/docs/Block-ABI-Apple.html).
	type layout struct {
		isa             uintptr
		flags, reserved int32
		invoke          uintptr
	}
	literal := *(**layout)(unsafe.Pointer(&block))
	purego.SyscallN(literal.invoke, uintptr(block), argument)
}

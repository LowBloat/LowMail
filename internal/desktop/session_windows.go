package desktop

import (
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/LowBloat/LowMail/internal/winshell"
)

const (
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
)

var (
	user32                    = windows.NewLazySystemDLL("user32.dll")
	shutdownBlockReasonCreate = user32.NewProc("ShutdownBlockReasonCreate")
)

// sessionEnd sends the held messages when Windows shuts down or the user logs
// off. The process ends once every window has answered WM_ENDSESSION, so the
// answer waits for them, with a reason Windows shows if that takes long. Wails
// alone would quit as soon as asked, even if the shutdown is called off.
func sessionEnd(a *App) func(hwnd uintptr, msg uint32, wParam, lParam uintptr) (uintptr, bool) {
	return func(hwnd uintptr, msg uint32, wParam, _ uintptr) (uintptr, bool) {
		switch msg {
		case wmQueryEndSession:
			return 1, true
		case wmEndSession:
			if wParam == 0 {
				return 0, true // Called off.
			}
			if reason, err := windows.UTF16PtrFromString("Sending messages"); err == nil {
				_, _, _ = shutdownBlockReasonCreate.Call(hwnd, uintptr(unsafe.Pointer(reason)))
			}
			a.flushBeforeExit()
		}
		return 0, false
	}
}

func giveForeground() { winshell.GiveForeground() }

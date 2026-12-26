//go:build !windows

package desktop

// sessionEnd is only for Windows: macOS asks App.mayQuit when the user logs
// off, and on Linux the session ends the app with a signal, which quits it.
func sessionEnd(*App) func(hwnd uintptr, msg uint32, wParam, lParam uintptr) (uintptr, bool) {
	return nil
}

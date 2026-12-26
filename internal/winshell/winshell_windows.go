package winshell

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shellExecuteEx           = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")
	allowSetForegroundWindow = windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow")
)

const (
	// Wait for the launch to finish instead of leaving it to a thread that
	// needs this one to stay alive and pump messages.
	seeMaskNoAsync = 0x00000100
	// Report errors to the caller, not in a dialog without an owner window.
	seeMaskFlagNoUI = 0x00000400

	anyProcess = ^uintptr(0) // ASFW_ANY
)

// ErrNoApp reports a target that no installed app opens.
var ErrNoApp = errors.New("no app is set to open it")

// SHELLEXECUTEINFOW. Go lays it out as C does on every architecture.
type shellExecuteInfo struct {
	size       uint32
	mask       uint32
	window     windows.Handle
	verb       *uint16
	file       *uint16
	parameters *uint16
	directory  *uint16
	show       int32
	instApp    windows.Handle
	idList     uintptr
	class      *uint16
	classKey   windows.Handle
	hotKey     uint32
	icon       windows.Handle
	process    windows.Handle
}

// GiveForeground passes on the right to come to the front, which this process
// has when the user's click started it: any other program may take it until the
// user clicks elsewhere.
func GiveForeground() { _, _, _ = allowSetForegroundWindow.Call(anyProcess) }

// Execute does what a double click on target (a file, a program or an address)
// does. verb is "open" unless given; arguments are for programs only. It
// returns once the program has started, so the caller may quit right after.
func Execute(verb, target, arguments string) error {
	if verb == "" {
		verb = "open"
	}
	info := shellExecuteInfo{mask: seeMaskNoAsync | seeMaskFlagNoUI, show: windows.SW_SHOWNORMAL}
	info.size = uint32(unsafe.Sizeof(info))
	// The program starts in the user's folder. In LowMail's own it would
	// keep that folder from being removed for as long as it runs.
	home, _ := os.UserHomeDir()
	for _, s := range []struct {
		to    **uint16
		value string
	}{{&info.verb, verb}, {&info.file, target}, {&info.parameters, arguments}, {&info.directory, home}} {
		if s.value == "" {
			continue
		}
		p, err := windows.UTF16PtrFromString(s.value)
		if err != nil {
			return err
		}
		*s.to = p
	}

	// Handlers that are COM objects, as those of Store apps, need COM on
	// this thread, single-threaded and without the old DDE.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE)
	if err == nil || errors.Is(err, syscall.Errno(windows.S_FALSE)) {
		defer windows.CoUninitialize()
	}

	// A browser that is running already gets the address from the process
	// started here and would open it behind LowMail's window.
	GiveForeground()

	ok, _, err := shellExecuteEx.Call(uintptr(unsafe.Pointer(&info)))
	if ok != 0 {
		return nil
	}
	if errors.Is(err, windows.ERROR_NO_ASSOCIATION) {
		return ErrNoApp
	}
	return err
}

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Start menu shortcut the setup creates carries this ID, as the Tauri
// builds' did: a window started at login then groups with a pinned shortcut,
// and notifications come from LowMail.
const appUserModelID = "dev.lowbloat.lowmail"

func init() {
	id, err := windows.UTF16PtrFromString(appUserModelID)
	if err != nil {
		return
	}
	setID := windows.NewLazySystemDLL("shell32.dll").NewProc("SetCurrentProcessExplicitAppUserModelID")
	if setID.Find() == nil {
		_, _, _ = setID.Call(uintptr(unsafe.Pointer(id)))
	}
}

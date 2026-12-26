package desktop

import (
	"fmt"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The little COM that Wails has no way to for: WebView2's navigation events
// and the notifications of Windows.

// comObject is a pointer to a COM object: to a pointer to its table of
// methods.
type comObject struct{ methods *[128]uintptr }

// call calls the method at a position of the table. The pointers among args stay
// where they are until it returns.
//
//go:uintptrescapes
func (o *comObject) call(method int, args ...uintptr) error {
	all := append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)
	if result, _, _ := syscall.SyscallN(o.methods[method], all...); int32(result) < 0 {
		return comError(result)
	}
	return nil
}

// as is the same object by another of its interfaces.
func (o *comObject) as(iid *windows.GUID) (*comObject, error) {
	var other *comObject
	err := o.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&other)))
	return other, err
}

// hold keeps the object, and so its address, until as many calls of release.
func (o *comObject) hold() { _, _, _ = syscall.SyscallN(o.methods[1], uintptr(unsafe.Pointer(o))) }

func (o *comObject) release() {
	if o != nil {
		_, _, _ = syscall.SyscallN(o.methods[2], uintptr(unsafe.Pointer(o)))
	}
}

// flag is a BOOL property.
func (o *comObject) flag(getter int) bool {
	var value int32
	return o.call(getter, uintptr(unsafe.Pointer(&value))) == nil && value != 0
}

// text is a string property.
func (o *comObject) text(getter int) string {
	var value *uint16
	if o.call(getter, uintptr(unsafe.Pointer(&value))) != nil || value == nil {
		return ""
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(value))
	return windows.UTF16PtrToString(value)
}

type comError uint32

func (e comError) Error() string {
	return fmt.Sprintf("%v (0x%08x)", syscall.Errno(e), uint32(e))
}

// eventHandler is a COM object that WebView2 or Windows calls on an event.
// Whoever makes one keeps it reachable for as long as it is registered.
type eventHandler struct {
	methods    *[4]uintptr
	references atomic.Int32
	iid        windows.GUID
	invoke     func(args *comObject)
}

var (
	iidUnknown = windows.GUID{Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	// Handlers may be called from any thread.
	iidAgileObject = windows.GUID{Data1: 0x94ea2b94, Data2: 0xe9cc, Data3: 0x49e0, Data4: [8]byte{0xc0, 0xff, 0xee, 0x64, 0xca, 0x8f, 0x5b, 0x90}}
)

var eventHandlerMethods = [4]uintptr{
	syscall.NewCallback(func(h *eventHandler, iid *windows.GUID, object **eventHandler) uintptr {
		if object == nil || iid == nil {
			return uintptr(windows.E_POINTER)
		}
		*object = nil
		if *iid != h.iid && *iid != iidUnknown && *iid != iidAgileObject {
			return uintptr(windows.E_NOINTERFACE)
		}
		h.references.Add(1)
		*object = h
		return 0
	}),
	syscall.NewCallback(func(h *eventHandler) uintptr { return uintptr(h.references.Add(1)) }),
	syscall.NewCallback(func(h *eventHandler) uintptr { return uintptr(h.references.Add(-1)) }),
	syscall.NewCallback(func(h *eventHandler, _ uintptr, args *comObject) uintptr {
		h.invoke(args)
		return 0
	}),
}

func newEventHandler(iid windows.GUID, invoke func(args *comObject)) *eventHandler {
	return &eventHandler{methods: &eventHandlerMethods, iid: iid, invoke: invoke}
}

func guid(text string) windows.GUID {
	id, err := windows.GUIDFromString(text)
	if err != nil {
		panic(err) // only for a mistyped constant
	}
	return id
}

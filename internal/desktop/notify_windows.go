package desktop

import (
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Notifications of Windows, straight from its runtime: Wails' service for them
// starts a COM server for buttons in notifications, which LowMail has none of,
// and depends on a library for it.

// Positions in the tables of Windows.UI.Notifications and
// Windows.Data.Xml.Dom.
const (
	createNotifierWithID = 7  // IToastNotificationManagerStatics
	notifierShow         = 6  // IToastNotifier
	notifierSetting      = 8  // IToastNotifier
	createToast          = 6  // IToastNotificationFactory
	toastAddActivated    = 11 // IToastNotification
	toastPutTag          = 6  // IToastNotification2
	documentLoadXML      = 6  // IXmlDocumentIO
)

var (
	iidToastManager   = guid("{50AC103F-D235-4598-BBEF-98FE4D1A3AD4}")
	iidToastFactory   = guid("{04124B20-82C6-4229-B109-FD9ED4662B53}")
	iidToast2         = guid("{9DFB9FD1-143A-490E-90BF-B9FBA7132DE7}")
	iidToastActivated = guid("{AB54DE2D-97D9-5528-B6AD-105AFE156530}")
	iidXMLDocument    = guid("{F7F3A506-1E87-42D6-BCFB-B8C809FA5494}")
	iidXMLDocumentIO  = guid("{6CD0E74E-EE65-4489-9EBF-CA43E87BA637}")
)

var (
	combase                = windows.NewLazySystemDLL("combase.dll")
	coIncrementMTAUsage    = combase.NewProc("CoIncrementMTAUsage")
	roGetActivationFactory = combase.NewProc("RoGetActivationFactory")
	roActivateInstance     = combase.NewProc("RoActivateInstance")
	windowsCreateString    = combase.NewProc("WindowsCreateString")
	windowsDeleteString    = combase.NewProc("WindowsDeleteString")
)

const (
	// errElementNotFound: Windows does not know the app's ID.
	errElementNotFound = comError(0x80070490)

	// Windows shows a few lines and refuses more than 5 KB.
	longestTitle = 200
	longestBody  = 1000
	longestTag   = 64
)

// toastNotifier shows notifications as the app with an AppUserModelID.
type toastNotifier struct {
	id      string
	clicked *eventHandler

	mu sync.Mutex
	// shown are the notifications by tag: a click reaches the app only while
	// it has them.
	shown map[string]*comObject
}

func newNotifier(test bool, clicked func()) notifier {
	id := appID
	if test {
		id += ".test"
	}
	return &toastNotifier{
		id:      id,
		clicked: newEventHandler(iidToastActivated, func(*comObject) { clicked() }),
		shown:   map[string]*comObject{},
	}
}

// enterRuntime lets any thread of the process use COM objects, which it does
// as one of the multithreaded apartment.
var enterRuntime = sync.OnceValue(func() error {
	if err := combase.Load(); err != nil {
		return err
	}
	var cookie uintptr
	if result, _, _ := coIncrementMTAUsage.Call(uintptr(unsafe.Pointer(&cookie))); int32(result) < 0 {
		return comError(result)
	}
	return nil
})

func (t *toastNotifier) allowed() (bool, error) {
	n, err := t.open()
	if err != nil {
		return false, err
	}
	defer n.release()
	return t.enabled(n)
}

// enabled reports whether the user lets the app show notifications. Windows
// knows no setting for an app that never showed one: nothing is off then.
func (t *toastNotifier) enabled(notifier *comObject) (bool, error) {
	var setting int32
	err := notifier.call(notifierSetting, uintptr(unsafe.Pointer(&setting)))
	if errors.Is(err, errElementNotFound) {
		return true, nil
	}
	return err == nil && setting == 0, err
}

// open is the notifier of the app. Windows drops the notifications of an ID it
// does not know, without an error. The setup's shortcut in the Start menu
// tells it; a copy without one registers itself.
func (t *toastNotifier) open() (*comObject, error) {
	if err := enterRuntime(); err != nil {
		return nil, err
	}
	if t.id != appID || !inStartMenu() {
		if err := registerAppID(t.id); err != nil {
			return nil, err
		}
	}
	return t.create()
}

func inStartMenu() bool {
	for _, folder := range []*windows.KNOWNFOLDERID{windows.FOLDERID_Programs, windows.FOLDERID_CommonPrograms} {
		if dir, err := windows.KnownFolderPath(folder, 0); err == nil {
			if _, err := os.Stat(filepath.Join(dir, appName+".lnk")); err == nil {
				return true
			}
		}
	}
	return false
}

func (t *toastNotifier) create() (*comObject, error) {
	manager, err := factory("Windows.UI.Notifications.ToastNotificationManager", &iidToastManager)
	if err != nil {
		return nil, err
	}
	defer manager.release()
	id, err := newString(t.id)
	if err != nil {
		return nil, err
	}
	defer id.delete()
	var notifier *comObject
	err = manager.call(createNotifierWithID, uintptr(id), uintptr(unsafe.Pointer(&notifier)))
	return notifier, err
}

func registerAppID(id string) error {
	key, existed, err := registry.CreateKey(registry.CURRENT_USER, `Software\Classes\AppUserModelId\`+id, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if existed {
		return nil
	}
	return key.SetStringValue("DisplayName", appName)
}

func (t *toastNotifier) notify(title, body, tag string) error {
	n, err := t.open()
	if err != nil {
		return err
	}
	defer n.release()
	if enabled, err := t.enabled(n); err != nil || !enabled {
		return err // Turned off in the settings of Windows: that is an answer.
	}
	if tag == "" {
		tag = uuid.NewString()
	}
	tag = firstRunes(tag, longestTag)
	toast, err := newToast(toastXML(title, body))
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			toast.release()
		}
	}()
	var token int64
	if err := toast.call(toastAddActivated, uintptr(unsafe.Pointer(t.clicked)), uintptr(unsafe.Pointer(&token))); err != nil {
		return err
	}
	if err := setTag(toast, tag); err != nil {
		return err
	}
	if err := n.call(notifierShow, uintptr(unsafe.Pointer(toast))); err != nil {
		return err
	}
	keep = true
	t.mu.Lock()
	defer t.mu.Unlock()
	t.shown[tag].release()
	t.shown[tag] = toast
	return nil
}

// setTag: Windows replaces a notification with the next of the same tag.
func setTag(toast *comObject, tag string) error {
	toast2, err := toast.as(&iidToast2)
	if err != nil {
		return err
	}
	defer toast2.release()
	text, err := newString(tag)
	if err != nil {
		return err
	}
	defer text.delete()
	return toast2.call(toastPutTag, uintptr(text))
}

func newToast(content string) (*comObject, error) {
	class, err := newString("Windows.Data.Xml.Dom.XmlDocument")
	if err != nil {
		return nil, err
	}
	defer class.delete()
	var instance *comObject
	if result, _, _ := roActivateInstance.Call(uintptr(class), uintptr(unsafe.Pointer(&instance))); int32(result) < 0 {
		return nil, comError(result)
	}
	defer instance.release()
	loader, err := instance.as(&iidXMLDocumentIO)
	if err != nil {
		return nil, err
	}
	defer loader.release()
	text, err := newString(content)
	if err != nil {
		return nil, err
	}
	defer text.delete()
	if err := loader.call(documentLoadXML, uintptr(text)); err != nil {
		return nil, err
	}
	document, err := instance.as(&iidXMLDocument)
	if err != nil {
		return nil, err
	}
	defer document.release()
	toasts, err := factory("Windows.UI.Notifications.ToastNotification", &iidToastFactory)
	if err != nil {
		return nil, err
	}
	defer toasts.release()
	var toast *comObject
	err = toasts.call(createToast, uintptr(unsafe.Pointer(document)), uintptr(unsafe.Pointer(&toast)))
	return toast, err
}

func toastXML(title, body string) string {
	var b strings.Builder
	b.WriteString(`<toast><visual><binding template="ToastGeneric"><text>`)
	_ = xml.EscapeText(&b, []byte(firstRunes(title, longestTitle)))
	b.WriteString(`</text><text>`)
	_ = xml.EscapeText(&b, []byte(firstRunes(body, longestBody)))
	b.WriteString(`</text></binding></visual></toast>`)
	return b.String()
}

func factory(class string, iid *windows.GUID) (*comObject, error) {
	name, err := newString(class)
	if err != nil {
		return nil, err
	}
	defer name.delete()
	var object *comObject
	if result, _, _ := roGetActivationFactory.Call(uintptr(name), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&object))); int32(result) < 0 {
		return nil, comError(result)
	}
	return object, nil
}

// runtimeString is an HSTRING.
type runtimeString uintptr

func newString(s string) (runtimeString, error) {
	text, err := windows.UTF16FromString(strings.ReplaceAll(s, "\x00", ""))
	if err != nil {
		return 0, err
	}
	var h runtimeString
	result, _, _ := windowsCreateString.Call(uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)-1), uintptr(unsafe.Pointer(&h)))
	runtime.KeepAlive(text)
	if int32(result) < 0 {
		return 0, comError(result)
	}
	return h, nil
}

func (s runtimeString) delete() { _, _, _ = windowsDeleteString.Call(uintptr(s)) }

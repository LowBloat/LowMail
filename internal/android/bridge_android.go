package android

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// request is one thing asked of GoRequests.java, by the name in Op.
type request struct {
	Op string `json:"op"`

	// save: the file at Path becomes a document named Name.
	Name string `json:"name,omitzero"`
	MIME string `json:"mime,omitzero"`
	Path string `json:"path,omitzero"`

	// open
	URL string `json:"url,omitzero"`

	// notify
	Title string `json:"title,omitzero"`
	Body  string `json:"body,omitzero"`
	Tag   string `json:"tag,omitzero"`

	// policy
	Policy string `json:"policy,omitzero"`

	// background
	Color string `json:"color,omitzero"`
}

// ask sends a request and waits for its answer; ok is false when the person
// cancelled.
//
// Wails exports one call that hands a string to Java and returns one, for its
// secure storage. LowMail keeps its passwords itself, so WailsBridge.java
// gives that call to GoRequests instead: nothing is stored.
func ask(r request) (answer string, ok bool, err error) {
	b, err := json.Marshal(r, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return "", false, err
	}
	answer, ok, err = application.Android.SecureGet(string(b))
	if err != nil {
		err = errors.New(strings.TrimPrefix(err.Error(), "secure storage: "))
	}
	return answer, ok, err
}

type info struct {
	DataDir   string `json:"dataDir"`
	CacheDir  string `json:"cacheDir"`
	TimeZone  string `json:"timeZone"`
	UTCOffset int    `json:"utcOffset"`
}

var system = sync.OnceValues(func() (info, error) {
	var i info
	answer, _, err := ask(request{Op: "info"})
	if err != nil {
		return i, err
	}
	if err := json.Unmarshal([]byte(answer), &i); err != nil {
		return i, err
	}
	if i.DataDir == "" || i.CacheDir == "" {
		return i, errors.New("android did not tell the folders of the app")
	}
	return i, nil
})

// Start gives the process what Go does not find on Android: a log, a folder
// for temporary files and the time zone. Call it first thing in main.
func Start() error {
	// Standard error leads nowhere; `adb logcat` shows this, under "Wails".
	slog.SetDefault(application.DefaultLogger(slog.LevelInfo))
	i, err := system()
	if err != nil {
		return err
	}
	time.Local = location(i.TimeZone, i.UTCOffset)

	// Go's own choice, /data/local/tmp, is not open to apps, and SQLite asks
	// for a folder too. What an earlier run left there is of no use, nor are
	// the copies of the files chosen in the open dialog (Documents.java).
	temp := filepath.Join(i.CacheDir, "tmp")
	for _, dir := range []string{temp, filepath.Join(i.CacheDir, "wails-picker")} {
		if err := os.RemoveAll(dir); err != nil {
			slog.Warn("A temporary folder could not be emptied", "error", err)
		}
	}
	if err := os.MkdirAll(temp, 0o700); err != nil {
		return err
	}
	return os.Setenv("TMPDIR", temp)
}

// DataDir is the private folder of the app, /data/user/0/dev.lowbloat.lowmail
// as a rule. The Tauri builds kept lowmail.db, secrets/ and cache/ right in
// it, and so must this one to find them. It is not application.StoragePath
// nor $HOME, which are the files/ folder inside it.
func DataDir() (string, error) {
	i, err := system()
	return i.DataDir, err
}

// SaveFile asks where to save data, in Android's own dialog, and writes it
// there. It returns false when the person cancelled. The type matters only
// for a name without an extension, which then gets the type's.
func SaveFile(name, mime string, data []byte) (bool, error) {
	failed := func(err error) (bool, error) {
		return false, apperr.NewInternal("The file could not be saved.").WithDetail(err.Error())
	}
	// Java reads the data from a file: it is too big for a string.
	f, err := os.CreateTemp("", "save-*")
	if err != nil {
		return failed(err)
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := errors.Join(err, f.Close()); err != nil {
		return failed(err)
	}
	_, saved, err := ask(request{Op: "save", Name: name, MIME: mime, Path: f.Name()})
	if err != nil {
		return failed(err)
	}
	return saved, nil
}

// OpenURL opens an http, https, mailto, tel or sms address in the browser or
// the app for it. Unlike application.Android.OpenURL, it says when it failed.
func OpenURL(address string) error {
	_, _, err := ask(request{Op: "open", URL: address})
	return err
}

// Notify shows a notification, which takes the place of the last one with the
// same tag. Touching it opens LowMail. Without the permission nothing shows.
func Notify(title, body, tag string) error {
	_, _, err := ask(request{Op: "notify", Title: title, Body: body, Tag: tag})
	return err
}

// NotificationsAllowed reports whether notifications would show. When Android
// wants the person asked first (from version 13) and LowMail is on screen, it
// asks them; Android stops asking after two refusals.
func NotificationsAllowed() (bool, error) {
	answer, _, err := ask(request{Op: "notifications"})
	return answer == "true", err
}

// SetContentSecurityPolicy sets the policy of the interface's page. Set it
// before application.Run: on Android the headers of Go's asset server do not
// reach the WebView, only the files do.
func SetContentSecurityPolicy(policy string) error {
	_, _, err := ask(request{Op: "policy", Policy: policy})
	return err
}

// SetBackground paints what is around the page (the status and navigation
// bars) and behind it, and picks the colour of the bars' icons to match.
// color is the page's background, as "#rrggbb".
func SetBackground(color string) error {
	_, _, err := ask(request{Op: "background", Color: color})
	return err
}

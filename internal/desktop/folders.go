package desktop

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/LowBloat/LowMail/internal/android"
)

const (
	// OnAndroid: one window, no tray, and the system decides when the app ends.
	OnAndroid = runtime.GOOS == "android"

	// appID names the app to the system: its folders, its single instance, the
	// AppUserModelID of its windows and notifications (as in the setup).
	appID = "dev.lowbloat.lowmail"
)

// folders are where the app keeps things, as the versions before did.
type folders struct {
	// data has lowmail.db and cache/, the copies of the mail.
	data string
	// attachments has those opened with another app, each in a folder of its
	// own.
	attachments string
	// webview is the profile of WebView2 (local storage, cache) on Windows. The
	// Tauri builds' is beside it, in EBWebView: legacystore reads it.
	webview string
	// test: this copy was started with folders of its own, to run beside the
	// one in use.
	test bool
}

func findFolders() (folders, error) {
	if data := os.Getenv("LOWMAIL_DATA_DIR"); data != "" {
		data, err := filepath.Abs(data)
		if err != nil {
			return folders{}, err
		}
		return folders{
			data:        data,
			attachments: filepath.Join(data, "attachments"),
			webview:     webviewFolder(filepath.Join(data, "WebView")),
			test:        true,
		}, nil
	}
	data, err := dataFolder()
	if err != nil {
		return folders{}, err
	}
	if OnAndroid {
		// Attachments are saved there, never opened from a folder of the app.
		return folders{data: data}, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return folders{}, err
	}
	cache = filepath.Join(cache, appID)
	return folders{
		data:        data,
		attachments: filepath.Join(cache, "attachments"),
		webview:     webviewFolder(filepath.Join(cache, "WebView")),
	}, nil
}

func webviewFolder(usual string) string {
	if dir := os.Getenv("LOWMAIL_WEBVIEW_DATA"); dir != "" {
		return dir
	}
	return usual
}

func dataFolder() (string, error) {
	switch runtime.GOOS {
	case "android":
		return android.DataDir()
	case "windows", "darwin":
		// %APPDATA% and ~/Library/Application Support.
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, appID), nil
	}
	if dir := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, appID), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", appID), nil
}

// attachmentsKept is how long an opened attachment stays after its last
// change: someone may have edited it in the other app and only then noticed
// where it is.
const attachmentsKept = 7 * 24 * time.Hour

// cleanAttachments removes the folders of attachments opened long ago.
func cleanAttachments(dir string, now time.Time) {
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("opened attachments could not be listed", "error", err)
		}
		return
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() && now.Sub(lastChange(path)) > attachmentsKept {
			// A file still open on Windows stays until the next time.
			_ = os.RemoveAll(path)
		}
	}
}

// lastChange is when a folder or anything right in it was last written.
func lastChange(dir string) time.Time {
	var last time.Time
	if info, err := os.Stat(dir); err == nil {
		last = info.ModTime()
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return last
}

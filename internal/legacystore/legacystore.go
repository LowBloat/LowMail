// Package legacystore reads what the Tauri builds of LowMail (up to 0.3.0)
// kept in their webview's localStorage (pane sizes, folded folders, the last
// account), so this build, which runs on another origin, can carry it over on
// its first start.
//
// Where the Tauri builds kept it:
//
//   - Windows (WebView2, origin http://tauri.localhost): a Chromium LevelDB at
//     %LOCALAPPDATA%\dev.lowbloat.lowmail\EBWebView\Default\Local Storage\leveldb.
//   - macOS (WKWebView, origin tauri://localhost): SQLite files under
//     ~/Library/WebKit/dev.lowbloat.lowmail/WebsiteData, either the legacy
//     LocalStorage/tauri_localhost_0.localstorage or, with WebKit's unified
//     origin storage, Default/<hash>/<hash>/LocalStorage/localstorage.sqlite3.
//   - Linux (WebKitGTK, origin tauri://localhost): the same SQLite files under
//     ~/.local/share/dev.lowbloat.lowmail (localstorage/ or storage/).
//   - Android (System WebView, origin http://tauri.localhost): a Chromium
//     LevelDB at app_webview/Default/Local Storage/leveldb of the app's
//     private folder, which this build shares.
//
// Every source is read from a temporary copy, never in place: the old app
// may still be running and holding it.
package legacystore

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf16"
)

// Keys are the localStorage entries carried over, and the only ones read.
var Keys = []string{
	"lowmail.account",           // account shown last (src/lib/state/app.svelte.ts)
	"lowmail.folders.collapsed", // folded folders (FolderPane.svelte)
	"lowmail.folders.width",     // pane sizes (MailView.svelte)
	"lowmail.list.width",
	"lowmail.list.height",
	"lowmail.palette.recent", // commands used lately (src/lib/state/palette.svelte.ts)
	"ca-scheme",              // light, dark or system (@codeatlasdev/ui), read before the settings load
}

// identifier is the Tauri bundle identifier, which named the data folders.
const identifier = "dev.lowbloat.lowmail"

// Read returns the Keys found in the Tauri builds' storage on this machine,
// or an empty map. It never fails: problems are logged. dataDir is the app's
// private data folder on Android and is not used elsewhere.
func Read(dataDir string) map[string]string {
	e := environment()
	e.appData = dataDir
	found, err := read(runtime.GOOS, e)
	if err != nil {
		slog.Warn("could not read the interface state of an older LowMail", "err", err)
	}
	if found == nil {
		found = map[string]string{}
	}
	return found
}

// env holds the folders the sources are found from.
type env struct {
	home, localAppData, xdgDataHome, appData string
}

func environment() env {
	home, _ := os.UserHomeDir()
	return env{home: home, localAppData: os.Getenv("LOCALAPPDATA"), xdgDataHome: os.Getenv("XDG_DATA_HOME")}
}

func read(goos string, e env) (map[string]string, error) {
	switch goos {
	case "windows":
		if e.localAppData == "" {
			return nil, nil
		}
		dir := filepath.Join(e.localAppData, identifier, "EBWebView", "Default", "Local Storage", "leveldb")
		return ReadLevelDB(dir, ChromiumOrigins)
	case "android":
		if e.appData == "" {
			return nil, nil
		}
		// The webview's folder is next to files/, which some callers name.
		root := e.appData
		if filepath.Base(root) == "files" {
			root = filepath.Dir(root)
		}
		return ReadLevelDB(filepath.Join(root, "app_webview", "Default", "Local Storage", "leveldb"), ChromiumOrigins)
	case "darwin", "linux":
		found := map[string]string{}
		var errs []error
		for _, db := range FindWebKitDatabases(webKitRoots(goos, e)) {
			values, err := ReadWebKit(db)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for k, v := range values {
				if _, seen := found[k]; !seen {
					found[k] = v
				}
			}
		}
		return found, errors.Join(errs...)
	}
	return nil, nil
}

// webKitRoots are the folders that may hold the WebKit storage of the Tauri
// builds, most likely first.
func webKitRoots(goos string, e env) []string {
	if e.home == "" {
		return nil
	}
	if goos == "darwin" {
		// WebKit names the folder after the bundle identifier; an unbundled
		// binary gets its process name instead.
		lib := filepath.Join(e.home, "Library", "WebKit")
		return []string{filepath.Join(lib, identifier), filepath.Join(lib, "lowmail-desktop")}
	}
	data := e.xdgDataHome
	if data == "" {
		data = filepath.Join(e.home, ".local", "share")
	}
	return []string{filepath.Join(data, identifier), filepath.Join(data, "lowmail-desktop")}
}

// wanted reports whether key is one of Keys.
func wanted(key string) bool {
	return slices.Contains(Keys, key)
}

// decodeUTF16LE decodes little-endian UTF-16, the encoding WebKit and
// Chromium store strings in.
func decodeUTF16LE(b []byte) (string, error) {
	if len(b)%2 != 0 {
		return "", fmt.Errorf("odd UTF-16 length %d", len(b))
	}
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return string(utf16.Decode(units)), nil
}

// decodeLatin1 decodes ISO-8859-1: each byte is the code point.
func decodeLatin1(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

// copyFile copies src to dst. A missing source is not an error when
// optional is set.
func copyFile(src, dst string, optional bool) error {
	in, err := os.Open(src)
	if err != nil {
		if optional && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// containsFold reports whether b contains s, ignoring ASCII case.
func containsFold(b []byte, s string) bool {
	return bytes.Contains(bytes.ToLower(b), []byte(strings.ToLower(s)))
}

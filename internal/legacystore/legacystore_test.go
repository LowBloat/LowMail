package legacystore

import (
	"archive/zip"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/ncruces/go-sqlite3"
	"github.com/syndtr/goleveldb/leveldb"
)

const folded = `["Trabalho/Ação","✓ feito"]`

func utf16le(s string) []byte {
	units := utf16.Encode([]rune(s))
	b := make([]byte, 2*len(units))
	for i, u := range units {
		b[2*i], b[2*i+1] = byte(u), byte(u>>8)
	}
	return b
}

func latin1(s string) []byte {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		b = append(b, byte(r))
	}
	return b
}

// chromium encodes s the way Chromium's localStorage does: Latin-1 when it
// fits, UTF-16LE otherwise.
func chromium(s string) []byte {
	for _, r := range s {
		if r > 0xff {
			return append([]byte{chromiumUTF16}, utf16le(s)...)
		}
	}
	return append([]byte{chromiumLatin1}, latin1(s)...)
}

func chromiumKey(origin, key string) []byte {
	return append([]byte("_"+origin+"\x00"), chromium(key)...)
}

func writeLevelDB(t *testing.T, dir string, entries map[string][]byte) {
	t.Helper()
	db, err := leveldb.OpenFile(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range entries {
		if err := db.Put([]byte(k), v, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReadLevelDB(t *testing.T) {
	dir := t.TempDir()
	writeLevelDB(t, dir, map[string][]byte{
		"VERSION":                     []byte("1"),
		"META:http://tauri.localhost": {0x08, 0x01},
		string(chromiumKey("http://tauri.localhost", "lowmail.folders.collapsed")): chromium(folded),
		string(chromiumKey("http://tauri.localhost", "lowmail.folders.width")):     chromium("312"),
		string(chromiumKey("http://tauri.localhost", "lowmail.other")):             chromium("dark"),
		// Another origin's value for a wanted key is not ours.
		string(chromiumKey("http://localhost:1420", "lowmail.palette.recent")): chromium(`["compose"]`),
		// A UTF-16 key.
		"_http://tauri.localhost\x00\x00" + string(utf16le("lowmail.palette.recent")): chromium(`["search","compose"]`),
	})
	got, err := ReadLevelDB(dir, ChromiumOrigins)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"lowmail.folders.collapsed": folded,
		"lowmail.folders.width":     "312",
		"lowmail.palette.recent":    `["search","compose"]`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	// The original is read through a copy: its lock stays as it was.
	if _, err := os.Stat(filepath.Join(dir, "LOCK")); err != nil {
		t.Fatal(err)
	}
}

// The old app may be running and hold the database: the copy leaves its
// LOCK out, and the latest writes are still in the unflushed log.
func TestReadLevelDBWhileOpen(t *testing.T) {
	dir := t.TempDir()
	db, err := leveldb.OpenFile(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Put(chromiumKey("http://tauri.localhost", "lowmail.folders.width"), chromium("300"), nil); err != nil {
		t.Fatal(err)
	}
	got, err := ReadLevelDB(dir, ChromiumOrigins)
	if err != nil {
		t.Fatal(err)
	}
	if got["lowmail.folders.width"] != "300" {
		t.Fatalf("got %q", got)
	}
}

func TestReadLevelDBMissing(t *testing.T) {
	got, err := ReadLevelDB(filepath.Join(t.TempDir(), "none"), ChromiumOrigins)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestDecodeChromium(t *testing.T) {
	for _, s := range []string{"", "plain", "ação", "✓ 漢字 😀"} {
		got, err := decodeChromium(chromium(s))
		if err != nil || got != s {
			t.Errorf("%q: got %q, %v", s, got, err)
		}
	}
	if _, err := decodeChromium([]byte{0x07, 'x'}); err == nil {
		t.Error("unknown format accepted")
	}
	if _, err := decodeChromium([]byte{chromiumUTF16, 'x'}); err == nil {
		t.Error("odd UTF-16 accepted")
	}
}

// writeWebKit creates a WebKit localStorage database with values stored the
// way WebKit stores them: key as TEXT, value as a UTF-16LE BLOB.
func writeWebKit(t *testing.T, path string, items map[string]string, wal bool) (closeDB func()) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	conn, err := sqlite3.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if wal {
		if err := conn.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0`); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Exec(`CREATE TABLE ItemTable (key TEXT UNIQUE ON CONFLICT REPLACE, value BLOB NOT NULL ON CONFLICT FAIL)`); err != nil {
		t.Fatal(err)
	}
	stmt, _, err := conn.Prepare(`INSERT INTO ItemTable VALUES (?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range items {
		if err := stmt.BindText(1, k); err != nil {
			t.Fatal(err)
		}
		if err := stmt.BindBlob(2, utf16le(v)); err != nil {
			t.Fatal(err)
		}
		if err := stmt.Exec(); err != nil {
			t.Fatal(err)
		}
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	return func() { conn.Close() }
}

func TestReadWebKit(t *testing.T) {
	path := filepath.Join(t.TempDir(), legacyFileName)
	writeWebKit(t, path, map[string]string{
		"lowmail.folders.collapsed": folded,
		"lowmail.palette.recent":    `["compose"]`,
		"lowmail.folders.width":     "250",
		"other":                     "x",
	}, false)()
	got, err := ReadWebKit(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"lowmail.folders.collapsed": folded,
		"lowmail.palette.recent":    `["compose"]`,
		"lowmail.folders.width":     "250",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// With the old app running, or killed, the latest writes may be only in the
// WAL, and its index (-shm) may be missing.
func TestReadWebKitWAL(t *testing.T) {
	open := filepath.Join(t.TempDir(), unifiedFileName)
	closeDB := writeWebKit(t, open, map[string]string{"lowmail.folders.width": "222"}, true)
	defer closeDB()
	killed := filepath.Join(t.TempDir(), unifiedFileName)
	for _, suffix := range []string{"", "-wal"} {
		if err := copyFile(open+suffix, killed+suffix, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{open, killed} {
		got, err := ReadWebKit(path)
		if err != nil {
			t.Fatal(err)
		}
		if got["lowmail.folders.width"] != "222" {
			t.Fatalf("got %q", got)
		}
	}
}

// Killed while it wrote, the old app leaves a half-written file and the
// journal that takes it back.
func TestReadWebKitJournal(t *testing.T) {
	open := filepath.Join(t.TempDir(), legacyFileName)
	writeWebKit(t, open, map[string]string{"lowmail.folders.width": "222"}, false)()
	conn, err := sqlite3.Open(open)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// More than the page cache holds goes to the file before the commit: here
	// the changed values, since the rows are already on pages of their own.
	if err := conn.Exec(`PRAGMA journal_mode=DELETE; PRAGMA cache_size=5;
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 200)
		INSERT INTO ItemTable SELECT 'k' || i, zeroblob(2000) FROM n;
		BEGIN; UPDATE ItemTable SET value = CAST('x' AS BLOB)`); err != nil {
		t.Fatal(err)
	}
	killed := filepath.Join(t.TempDir(), legacyFileName)
	for _, suffix := range []string{"", "-journal"} {
		if err := copyFile(open+suffix, killed+suffix, false); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadWebKit(killed)
	if err != nil {
		t.Fatal(err)
	}
	if got["lowmail.folders.width"] != "222" {
		t.Fatalf("got %q", got)
	}
}

func TestFindWebKitDatabases(t *testing.T) {
	home := t.TempDir()
	mac := filepath.Join(home, "Library", "WebKit", identifier, "WebsiteData")
	legacy := filepath.Join(mac, "LocalStorage", legacyFileName)
	unified := filepath.Join(mac, "Default", "XXsalted", "YYsalted", "LocalStorage", unifiedFileName)
	other := filepath.Join(mac, "Default", "AAother", "BBother", "LocalStorage", unifiedFileName)
	unknown := filepath.Join(mac, "Default", "CC", "DD", "LocalStorage", unifiedFileName)
	for _, p := range []string{legacy, unified, other, unknown} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// WebKit's serialized origins: protocol, host and port of the top and
	// frame origins.
	origin := func(dir string, s string) {
		if err := os.WriteFile(filepath.Join(dir, "origin"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	origin(filepath.Join(mac, "Default", "XXsalted", "YYsalted"), "\x05\x00\x00\x00tauri\x09\x00\x00\x00localhost\x00\x05\x00\x00\x00tauri\x09\x00\x00\x00localhost\x00")
	origin(filepath.Join(mac, "Default", "AAother", "BBother"), "\x05\x00\x00\x00https\x0b\x00\x00\x00example.com\x00")

	got := FindWebKitDatabases(webKitRoots("darwin", env{home: home}))
	want := []string{unified, legacy, unknown}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestReadMacAndLinux(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			home := t.TempDir()
			var legacyPath, unifiedDir string
			if goos == "darwin" {
				base := filepath.Join(home, "Library", "WebKit", identifier, "WebsiteData")
				legacyPath = filepath.Join(base, "LocalStorage", legacyFileName)
				unifiedDir = filepath.Join(base, "Default", "h1", "h2")
			} else {
				base := filepath.Join(home, ".local", "share", identifier)
				legacyPath = filepath.Join(base, "localstorage", legacyFileName)
				unifiedDir = filepath.Join(base, "storage", "h1", "h2")
			}
			// The unified database wins for a key both have; the legacy file
			// fills in what it lacks.
			writeWebKit(t, filepath.Join(unifiedDir, "LocalStorage", unifiedFileName), map[string]string{"lowmail.folders.collapsed": folded}, false)()
			if err := os.WriteFile(filepath.Join(unifiedDir, "origin"), []byte("tauri localhost"), 0o644); err != nil {
				t.Fatal(err)
			}
			writeWebKit(t, legacyPath, map[string]string{"lowmail.folders.collapsed": "old", "lowmail.folders.width": "260"}, false)()

			got, err := read(goos, env{home: home})
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"lowmail.folders.collapsed": folded, "lowmail.folders.width": "260"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %q\nwant %q", got, want)
			}
		})
	}
}

func TestReadWindows(t *testing.T) {
	local := t.TempDir()
	dir := filepath.Join(local, identifier, "EBWebView", "Default", "Local Storage", "leveldb")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeLevelDB(t, dir, map[string][]byte{string(chromiumKey("http://tauri.localhost", "lowmail.folders.collapsed")): chromium(folded)})
	got, err := read("windows", env{localAppData: local})
	if err != nil || got["lowmail.folders.collapsed"] != folded {
		t.Fatalf("got %q, %v", got, err)
	}
	// Nothing installed: empty, no error.
	got, err = read("windows", env{localAppData: t.TempDir()})
	if err != nil || len(got) != 0 {
		t.Fatalf("got %q, %v", got, err)
	}
}

// Profiles that WebView2 159 wrote for wry 0.57 (what 0.3.0 used). "leveldb"
// is after a few runs. "sqlite" is a profile whose storage went on in the
// SQLite file, left by a process that was killed: all of it is in the
// write-ahead log, and there is no -shm file.
func TestReadWebView2(t *testing.T) {
	files, err := zip.OpenReader(filepath.Join("testdata", "webview2-159.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	for name, want := range map[string]map[string]string{
		"leveldb": {"lowmail.account": "0a4c", "lowmail.folders.width": "333"},
		"sqlite":  {"lowmail.account": "b7d2", "lowmail.folders.width": "400"},
	} {
		maps.Copy(want, map[string]string{
			"lowmail.folders.collapsed": folded, "lowmail.list.width": "455", "lowmail.list.height": "300",
			"lowmail.palette.recent": `["compose"]`, "ca-scheme": `"dark"`,
		})
		profile, err := fs.Sub(files, name)
		if err != nil {
			t.Fatal(err)
		}
		local, data := t.TempDir(), t.TempDir()
		for goos, dir := range map[string]string{
			"windows": filepath.Join(local, identifier, "EBWebView", "Default"),
			"android": filepath.Join(data, "app_webview", "Default"),
		} {
			if err := os.CopyFS(dir, profile); err != nil {
				t.Fatal(err)
			}
			got, err := read(goos, env{localAppData: local, appData: data})
			if err != nil || !maps.Equal(got, want) {
				t.Errorf("%s, %s: got %q, %v\nwant %q", name, goos, got, err, want)
			}
		}
	}
}

// TestRealLevelDB checks a copy of a real Tauri WebView2 localStorage folder,
// named by LOWMAIL_LEGACY_LEVELDB. It prints key names and value sizes only:
// folder names are the user's.
func TestRealLevelDB(t *testing.T) {
	dir := os.Getenv("LOWMAIL_LEGACY_LEVELDB")
	if dir == "" {
		t.Skip("LOWMAIL_LEGACY_LEVELDB not set")
	}
	got, err := ReadLevelDB(dir, ChromiumOrigins)
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("%s: %d characters", k, len([]rune(got[k])))
	}
	if len(got) == 0 {
		t.Error("no keys found")
	}
	if v, ok := got["lowmail.folders.collapsed"]; ok && !strings.HasPrefix(v, "[") {
		t.Error("folded folders are not JSON")
	}
}

func TestReadAndroid(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "app_webview", "Default", "Local Storage", "leveldb")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeLevelDB(t, dir, map[string][]byte{string(chromiumKey("http://tauri.localhost", "lowmail.account")): chromium("acc-1")})
	for _, folder := range []string{data, filepath.Join(data, "files")} {
		got, err := read("android", env{appData: folder})
		if err != nil || got["lowmail.account"] != "acc-1" {
			t.Fatalf("%s: got %q, %v", folder, got, err)
		}
	}
	if got, err := read("android", env{}); err != nil || len(got) != 0 {
		t.Fatalf("no folder: got %q, %v", got, err)
	}
}

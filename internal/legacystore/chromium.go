package legacystore

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/ncruces/go-sqlite3"
)

// readChromium returns the Keys in the localStorage of the Chromium profile
// folder at dir (WebView2, Android System WebView).
//
// It is a LevelDB in "Local Storage/leveldb". Chromium is moving it to the
// SQLite file "LocalStorage" (seen in WebView2 159, where Microsoft can turn
// it on from afar): what that one has is newer.
func readChromium(dir string) (map[string]string, error) {
	found, err := readChromiumSQLite(filepath.Join(dir, "LocalStorage"))
	older, olderErr := ReadLevelDB(filepath.Join(dir, "Local Storage", "leveldb"), ChromiumOrigins)
	for k, v := range older {
		if _, seen := found[k]; !seen {
			found[k] = v
		}
	}
	return found, errors.Join(err, olderErr)
}

// readChromiumSQLite reads the tables
//
//	maps(row_id, storage_key, ...)       storage_key: "http://tauri.localhost/"
//	map_entries(map_id, value_compression_type, key, value)
//
// where keys and values are encoded as in the LevelDB. Values of more than a
// few hundred bytes are compressed with zstd (type 1), which nothing here can
// read: only a long list of folded folders gets there, and it stays behind.
func readChromiumSQLite(path string) (map[string]string, error) {
	found := map[string]string{}
	err := readSQLite(path, func(conn *sqlite3.Conn) error {
		stmt, _, err := conn.Prepare(`SELECT e.key, e.value FROM maps m JOIN map_entries e ON e.map_id = m.row_id
			WHERE m.storage_key = ? AND e.value_compression_type = 0`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, origin := range ChromiumOrigins {
			if err := errors.Join(stmt.Reset(), stmt.BindBlob(1, []byte(origin+"/"))); err != nil {
				return err
			}
			for stmt.Step() {
				key, err := decodeChromium(stmt.ColumnRawBlob(0))
				if err != nil || !wanted(key) {
					continue
				}
				if _, seen := found[key]; seen {
					continue
				}
				value, err := decodeChromium(stmt.ColumnRawBlob(1))
				if err != nil {
					return fmt.Errorf("value of %s: %w", key, err)
				}
				found[key] = value
			}
			if err := stmt.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return found, err
}

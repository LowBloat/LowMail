package sqlite

import (
	"net/url"
	"path/filepath"

	"github.com/ncruces/go-sqlite3/vfs"
)

// files is the file system of the SQLite library, but for how it resolves a
// path. The library follows links with filepath.EvalSymlinks, which on Windows
// fails when a folder above the file cannot be listed: that of a share with
// everyone's profiles, or one above the folder of a service. SQLite itself
// opens files there, and so did the versions up to 0.3.0.
type files struct{ vfs.VFSFilename }

const filesName = "lowmail"

func init() { vfs.Register(filesName, files{vfs.Find("").(vfs.VFSFilename)}) }

func (f files) FullPathname(name string) (string, error) {
	// Besides the path, err may say that there was a link.
	if full, err := f.VFSFilename.FullPathname(name); full != "" {
		return full, err
	}
	return filepath.Abs(name)
}

// uri names the file at path to SQLite, opened with files.
func uri(path string) string { return "file:" + url.PathEscape(path) + "?vfs=" + filesName }

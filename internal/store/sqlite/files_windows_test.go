package sqlite

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func insert(t *testing.T, db *DB, value any) {
	t.Helper()
	if err := db.Do(func(c *Conn) error {
		_, err := c.Exec("INSERT INTO t (v) VALUES (?1)", value)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A company may keep %APPDATA% on a server. The connections to a file there
// cannot share memory.
func TestNetworkDrive(t *testing.T) {
	dir := t.TempDir()
	share := `\\localhost\` + dir[:1] + `$` + dir[2:]
	if _, err := os.Stat(share); err != nil {
		t.Skip("this computer does not share its drives with itself:", err)
	}
	// What a program that was killed leaves: everything is in the log.
	local := filepath.Join(t.TempDir(), "x.db")
	insert(t, openTest(t, local), "old")
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(local + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "x.db"+suffix), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	a := openTest(t, filepath.Join(share, "x.db"))
	b := openTest(t, filepath.Join(share, "x.db"))
	insert(t, a, "a")
	insert(t, b, "b")
	insert(t, a, make([]byte, bigValue)) // the next call makes a new connection
	insert(t, a, "a")
	insert(t, b, "b")
	if n, m := a.count(t), b.count(t); n != 6 || m != 6 {
		t.Errorf("%d and %d rows", n, m)
	}
	a.Close()
	b.Close()
	if n := openTest(t, filepath.Join(dir, "x.db")).count(t); n != 6 {
		t.Errorf("%d rows after going back to the drive", n)
	}
}

func TestBelowAFolderThatCannotBeListed(t *testing.T) {
	parent := t.TempDir()
	// The characters have a meaning in the names SQLite takes.
	path := filepath.Join(parent, "José #1 100%25 & x", "x.db")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const everyone = "*S-1-1-0"
	if out, err := exec.Command("icacls", parent, "/deny", everyone+":(RD)").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	defer exec.Command("icacls", parent, "/remove:d", everyone).Run()
	if _, err := os.ReadDir(parent); err == nil {
		t.Skip("this user can list every folder")
	}
	insert(t, openTest(t, path), "a")
	if _, err := os.Stat(path); err != nil {
		t.Error(err)
	}
}

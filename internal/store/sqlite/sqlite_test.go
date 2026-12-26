package sqlite

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/ncruces/go-sqlite3"
)

func openTest(t *testing.T, path string) *DB {
	t.Helper()
	db, err := Open(path, Options{WAL: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Do(func(c *Conn) error { return c.Script("CREATE TABLE IF NOT EXISTS t (id INTEGER PRIMARY KEY, v)") }); err != nil {
		t.Fatal(err)
	}
	return db
}

func (db *DB) count(t *testing.T) (n int64) {
	t.Helper()
	if err := db.Do(func(c *Conn) (err error) {
		n, _, err = c.First(Int64, "SELECT COUNT(*) FROM t")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestArgumentsAndColumns(t *testing.T) {
	db := openTest(t, "")
	text, number := "text", int64(-7)
	type row struct {
		text  string
		textP *string
		n     int64
		nP    *int64
		u     uint32
		b     bool
		blob  []byte
		typ   string
	}
	read := func(r Row) row {
		return row{r.Text(0), r.TextPtr(0), r.Int64(0), r.Int64Ptr(0), r.Uint32(0), r.Bool(0), r.Blob(0), r.Text(1)}
	}
	for _, c := range []struct {
		arg  any
		typ  string
		text string
		n    int64
		u    uint32
	}{
		{"text", "text", "text", 0, 0},
		{&text, "text", "text", 0, 0},
		{"", "text", "", 0, 0},
		{"a\x00b\xffc", "text", "a\x00b\uFFFDc", 0, 0},
		{(*string)(nil), "null", "", 0, 0},
		{int64(1 << 40), "integer", "1099511627776", 1 << 40, 1<<32 - 1},
		{&number, "integer", "-7", -7, 0},
		{(*int64)(nil), "null", "", 0, 0},
		{12, "integer", "12", 12, 12},
		{uint32(1<<32 - 1), "integer", "4294967295", 1<<32 - 1, 1<<32 - 1},
		{true, "integer", "1", 1, 1},
		{[]byte{0, 1, 'x'}, "blob", "\x00\x01x", 0, 0},
		{[]byte(nil), "blob", "", 0, 0},
	} {
		err := db.Do(func(q *Conn) error {
			got, ok, err := q.First(read, "SELECT ?1, typeof(?1)", c.arg)
			if err != nil || !ok {
				t.Errorf("%v: %v, %v", c.arg, ok, err)
			}
			if got.typ != c.typ || got.text != c.text || got.n != c.n || got.u != c.u || got.b != (c.n != 0) ||
				(got.textP == nil) != (c.typ == "null") || (got.nP == nil) != (c.typ == "null") || !bytes.Equal(got.blob, []byte(c.text)) {
				t.Errorf("%#v read as %+v", c.arg, got)
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}
	if err := db.Do(func(q *Conn) error { _, err := q.Exec("SELECT ?1", 1.5); return err }); err == nil {
		t.Error("an argument of an unknown type passed")
	}
}

func TestTransactions(t *testing.T) {
	db := openTest(t, "")
	insert := func(c *Conn) error { _, err := c.Exec("INSERT INTO t (v) VALUES (?1)", "x"); return err }
	if err := db.Tx(insert); err != nil || db.count(t) != 1 {
		t.Fatal("not kept", err)
	}
	stop := errors.New("stop")
	if err := db.Tx(func(c *Conn) error { insert(c); return stop }); err != stop || db.count(t) != 1 {
		t.Error("a failed transaction was kept", err)
	}
	func() {
		defer func() {
			if recover() != "boom" {
				t.Error("the panic was lost")
			}
		}()
		db.Tx(func(c *Conn) error { insert(c); panic("boom") })
	}()
	if db.count(t) != 1 {
		t.Error("a transaction that panicked was kept")
	}
	if err := db.Tx(insert); err != nil || db.count(t) != 2 {
		t.Error("not usable after a panic", err)
	}
	// Stopping early leaves nothing open that would block a write.
	err := db.Do(func(c *Conn) error {
		if id, ok, err := c.First(Int64, "SELECT id FROM t ORDER BY id"); id != 1 || !ok || err != nil {
			t.Error(id, ok, err)
		}
		if _, ok, err := c.First(Int64, "SELECT id FROM t WHERE id = 99"); ok || err != nil {
			t.Error("a row that is not there", err)
		}
		if err := c.Script("VACUUM"); err != nil {
			t.Error(err)
		}
		n, err := c.Exec("DELETE FROM t")
		if n != 2 {
			t.Error("changed", n)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

func TestStatementsAreBounded(t *testing.T) {
	db := openTest(t, "")
	err := db.Do(func(c *Conn) error {
		for i := range maxStatements * 3 {
			if _, _, err := c.First(Int64, "SELECT 1"+strings.Repeat(" ", i)); err != nil {
				return err
			}
			if len(c.stmts) > maxStatements {
				t.Fatal("statements", len(c.stmts))
			}
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

func TestManyGoroutinesAndTwoConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	dbs := []*DB{openTest(t, path), openTest(t, path)}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 25 {
				if err := dbs[i%2].Tx(func(c *Conn) error {
					n, _, err := c.First(Int64, "SELECT COUNT(*) FROM t")
					if err == nil {
						_, err = c.Exec("INSERT INTO t (v) VALUES (?1)", n)
					}
					return err
				}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if n := dbs[0].count(t); n != 200 {
		t.Error("rows", n)
	}
}

func TestCloseReleasesTheFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "é # & %20.db")
	db := openTest(t, path)
	db.count(t)
	if _, err := os.Stat(path); err != nil {
		t.Error("the path was read as something else:", err)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}
	if err := db.Close(); err != nil {
		t.Error("closed twice:", err)
	}
	if err := db.Do(func(*Conn) error { return nil }); err != ErrClosed {
		t.Error("after Close:", err)
	}
	RemoveFiles(path)
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("left behind:", left)
	}
}

func TestBigValuesGiveTheirMemoryBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	db := openTest(t, path)
	big := bytes.Repeat([]byte("0123456789abcdef"), 10<<20/16)
	if err := db.Tx(func(c *Conn) error { _, err := c.Exec("INSERT INTO t (v) VALUES (?1)", big); return err }); err != nil {
		t.Fatal(err)
	}
	if db.conn != nil {
		t.Error("the connection was kept after writing a big value")
	}
	err := db.Do(func(c *Conn) error {
		got, _, err := c.First(func(r Row) []byte { return r.Blob(0) }, "SELECT v FROM t")
		if !bytes.Equal(got, big) {
			t.Error("another value came back:", len(got))
		}
		return err
	})
	if err != nil || db.conn != nil {
		t.Error("reading a big value:", err)
	}
	if db.count(t) != 1 || db.conn == nil {
		t.Error("the next call connects again")
	}
}

func TestTooLargeIsAnError(t *testing.T) {
	for _, path := range []string{"", filepath.Join(t.TempDir(), "x.db")} {
		db := &DB{path: path, memory: 16 << 20}
		t.Cleanup(func() { db.Close() })
		db.Do(func(c *Conn) error { return c.Script("CREATE TABLE t (v)") })
		insert := func(size int) error {
			return db.Tx(func(c *Conn) error {
				if _, err := c.Exec("INSERT INTO t (v) VALUES (1)"); err != nil {
					return err
				}
				_, err := c.Exec("INSERT INTO t (v) VALUES (?1)", make([]byte, size))
				return err
			})
		}
		if err := insert(32 << 20); err != sqlite3.TOOBIG {
			t.Errorf("out of memory: %v", err)
		}
		if n := db.count(t); n != 0 {
			t.Errorf("%d rows were kept", n)
		}
		if err := insert(1 << 10); err != nil || db.count(t) != 2 {
			t.Errorf("not usable afterwards: %v", err)
		}
	}
}

func TestOpenErrorsThatPass(t *testing.T) {
	// More memory than there can be: the library panics.
	db := &DB{memory: 8 << 30}
	if err := db.Do(func(*Conn) error { return nil }); !Temporary(err) || !errors.Is(err, sqlite3.NOMEM) {
		t.Error("no memory:", err)
	}
	path := filepath.Join(t.TempDir(), "x.db")
	if err := os.WriteFile(path, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, Options{WAL: true}); err == nil || Temporary(err) {
		t.Error("a damaged file does not get better:", err)
	}
	if Temporary(nil) || Temporary(ErrClosed) {
		t.Error("closed for good")
	}
}

func TestAppError(t *testing.T) {
	db := openTest(t, "")
	err := AppError(db.Do(func(c *Conn) error { return c.Script("nonsense") }), "Broken.")
	e, _ := errors.AsType[*apperr.Error](err)
	if e == nil || e.Kind != apperr.Internal || e.Message != "Broken." || !strings.HasPrefix(e.Detail, "SQL logic error") {
		t.Errorf("%+v", e)
	}
	if own := apperr.NewInvalid("No."); AppError(own, "Broken.") != error(own) || AppError(nil, "") != nil {
		t.Error("the engine's own errors stay")
	}
}

// Two sessions of an account may be the first to open its file.
func TestNewFileOpenedAtTheSameTime(t *testing.T) {
	for range 20 {
		path := filepath.Join(t.TempDir(), "x.db")
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				db, err := Open(path, Options{WAL: true})
				if err != nil {
					t.Error(err)
					return
				}
				db.Close()
			})
		}
		wg.Wait()
	}
}

// Package sqlite shares one SQLite connection between goroutines, with its
// prepared statements kept: what the engine's databases (the store, the mail
// cache, the web server's push subscriptions) need, and nothing else.
package sqlite

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

const (
	// busyTimeout is how long a call waits while another connection (or
	// program) holds the file locked.
	busyTimeout = 5 * time.Second
	// bigValue is the size from which a value's connection is not kept: the
	// memory SQLite took for it is only given back by closing.
	bigValue = 8 << 20
	// maxStatements prepared at once; beyond that they are prepared again.
	maxStatements = 200
)

// ErrClosed is returned by a database that was closed.
var ErrClosed = errors.New("the database is closed")

// Temporary reports whether err says that the database cannot be used now
// (another connection holds it, or memory ran out), and nothing about the
// file itself.
func Temporary(err error) bool { return errors.Is(err, sqlite3.BUSY) || errors.Is(err, sqlite3.NOMEM) }

// Damaged reports whether err says that what the file holds makes no sense.
func Damaged(err error) bool {
	return errors.Is(err, sqlite3.CORRUPT) || errors.Is(err, sqlite3.NOTADB)
}

// Options of a database.
type Options struct {
	// WAL keeps a write-ahead log: readers and a writer do not wait for each
	// other.
	WAL bool
	// Pragmas run on every connection made to the file.
	Pragmas string
	// FTS5 adds the full-text search module.
	FTS5 bool
}

// DB is a database file, or one in memory. Its methods can be called from
// any number of goroutines; calls run one at a time.
type DB struct {
	path string
	opts Options
	// memory is the most one connection may take, in bytes.
	memory int64

	mu     sync.Mutex
	conn   *Conn // nil until the next call after a big value
	closed bool
}

// opening keeps connections from being made at the same time. SQLite does not
// wait to change the journal mode: of two sessions that make the same file,
// one would be told that it is locked.
var opening = struct {
	sync.Mutex
	// unshared are the folders where connections cannot share memory.
	unshared map[string]bool
}{unshared: map[string]bool{}}

// Open opens (or creates) the database at path; in memory when it is "".
// What a program that stopped half-way left in the write-ahead log is read.
func Open(path string, opts Options) (*DB, error) {
	// The library's own limit (256 MB) is less than SQLite takes to store a
	// very large message. This only reserves addresses, not memory.
	memory := int64(4 << 30)
	if bits.UintSize < 64 {
		// Every account has a connection, and they share less than 4 GB of
		// addresses with the rest of the program.
		memory = 128 << 20
	}
	db := &DB{path: path, opts: opts, memory: memory}
	if _, err := db.connect(); err != nil {
		return nil, err
	}
	return db, nil
}

// Close waits for the call running and releases the files; later calls
// return ErrClosed.
func (db *DB) Close() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.closed = true
	return db.release()
}

// StartAgain empties a damaged database and runs f on it. It is done inside
// the file, never by deleting it: another connection may be using it, and
// would go on with files that nobody else sees.
func (db *DB) StartAgain(f func(c *Conn) error) error {
	return db.Do(func(c *Conn) error {
		// https://sqlite.org/c3ref/c_dbconfig_defensive.html#sqlitedbconfigresetdatabase
		if _, err := c.db.Config(sqlite3.DBCONFIG_RESET_DATABASE, true); err != nil {
			return err
		}
		err := c.db.Exec("VACUUM")
		_, off := c.db.Config(sqlite3.DBCONFIG_RESET_DATABASE, false)
		if err := errors.Join(err, off); err != nil {
			return err
		}
		return f(c)
	})
}

// Do runs f with the connection for itself. Each statement is a transaction
// of its own. f must not call the DB again.
func (db *DB) Do(f func(c *Conn) error) (err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	c, err := db.connect()
	if err != nil {
		return err
	}
	defer db.settle(&err)
	return f(c)
}

// Tx is Do in one transaction, kept only when f returns nil.
func (db *DB) Tx(f func(c *Conn) error) error {
	return db.Do(func(c *Conn) error {
		if _, err := c.Exec("BEGIN IMMEDIATE"); err != nil {
			return err
		}
		done := false
		defer func() {
			// SQLite has already rolled back after some errors.
			if !done && !c.db.GetAutocommit() {
				c.Exec("ROLLBACK")
			}
		}()
		if err := f(c); err != nil {
			return err
		}
		_, err := c.Exec("COMMIT")
		done = err == nil
		return err
	})
}

func (db *DB) connect() (c *Conn, err error) {
	if db.closed {
		return nil, ErrClosed
	}
	if db.conn != nil {
		return db.conn, nil
	}
	defer func() {
		// The library panics when the system refuses it memory.
		switch r := recover().(type) {
		case nil:
		case runtime.Error:
			panic(r)
		case error:
			c, err = nil, fmt.Errorf("%w: %v", sqlite3.NOMEM, r)
		default:
			panic(r)
		}
	}()
	opening.Lock()
	defer opening.Unlock()
	folder := filepath.Dir(db.path)
	conn, err := db.open(opening.unshared[folder])
	if errors.Is(err, sqlite3.IOERR) && !opening.unshared[folder] {
		if conn, err = db.open(true); err == nil {
			opening.unshared[folder] = true
		}
	}
	if err != nil {
		return nil, err
	}
	if db.opts.FTS5 {
		if err := fts5.Register(conn); err != nil {
			conn.Close()
			return nil, err
		}
	}
	db.conn = &Conn{db: conn, stmts: map[string]*sqlite3.Stmt{}}
	return db.conn, nil
}

// open makes a connection, for which the pragmas have run. Connections to a
// write-ahead log share memory, a file next to the database. Where they
// cannot (unshared: Windows before 1803, or a network drive on any Windows),
// the log is brought in and a rollback journal takes its place, for which no
// memory is shared.
func (db *DB) open(unshared bool) (*sqlite3.Conn, error) {
	name := ":memory:"
	if db.path != "" {
		name = uri(db.path)
	}
	conn, err := sqlite3.OpenContext(sqlite3.WithMaxMemory(context.Background(), db.memory), name)
	if err != nil {
		return nil, err
	}
	mode := ""
	switch {
	case unshared:
		mode = "PRAGMA locking_mode = EXCLUSIVE; PRAGMA journal_mode = DELETE; PRAGMA locking_mode = NORMAL;"
	case db.opts.WAL:
		mode = "PRAGMA journal_mode = WAL;"
	}
	err = errors.Join(conn.BusyTimeout(busyTimeout), conn.Exec(mode+db.opts.Pragmas))
	if err == nil {
		// The memory is shared at the first query. What else that finds wrong is
		// for the caller to see.
		if first := conn.Exec("SELECT count(*) FROM sqlite_schema"); errors.Is(first, sqlite3.IOERR) {
			err = first
		}
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func (db *DB) release() error {
	if db.conn == nil {
		return nil
	}
	db.conn.forget()
	err := db.conn.db.Close()
	db.conn = nil
	return err
}

// settle ends a call: a value too large for SQLite's memory is an error of
// that call only, and the memory a big one took is given back.
func (db *DB) settle(err *error) {
	big := db.conn.big
	db.conn.big = false
	if r := recover(); r != nil {
		if e, ok := r.(error); !ok || e.Error() != sqlite3.NOMEM.Error() {
			panic(r)
		}
		*err, big = sqlite3.TOOBIG, true
	}
	if big && db.path != "" {
		db.release()
	}
}

// Conn is the connection inside Do and Tx.
type Conn struct {
	db    *sqlite3.Conn
	stmts map[string]*sqlite3.Stmt
	big   bool
}

func (c *Conn) forget() {
	for _, s := range c.stmts {
		s.Close()
	}
	clear(c.stmts)
}

// Script runs several statements without arguments.
func (c *Conn) Script(sql string) error { return c.db.Exec(sql) }

// Exec runs one statement and returns how many rows it changed. Arguments
// are strings, integers, booleans, pointers to those (nil is NULL) and byte
// slices (never NULL).
func (c *Conn) Exec(sql string, args ...any) (int64, error) {
	s, err := c.prepare(sql, args)
	if err != nil {
		return 0, err
	}
	defer s.ClearBindings()
	if err := s.Exec(); err != nil {
		return 0, err
	}
	return c.db.Changes(), nil
}

// LastInsertRowID is the rowid of the last row inserted.
func (c *Conn) LastInsertRowID() int64 { return c.db.LastInsertRowID() }

// All returns every row of a query as scan reads it. scan must not use the
// connection.
func (c *Conn) All[T any](scan func(Row) T, sql string, args ...any) ([]T, error) {
	var out []T
	err := c.each(sql, args, func(r Row) bool {
		out = append(out, scan(r))
		return true
	})
	return out, err
}

// First returns the first row of a query as scan reads it; false when there
// is none.
func (c *Conn) First[T any](scan func(Row) T, sql string, args ...any) (out T, ok bool, err error) {
	err = c.each(sql, args, func(r Row) bool {
		out, ok = scan(r), true
		return false
	})
	return out, ok, err
}

func (c *Conn) each(sql string, args []any, row func(Row) bool) (err error) {
	s, err := c.prepare(sql, args)
	if err != nil {
		return err
	}
	defer func() {
		// Until it is reset the statement holds its snapshot of the file.
		s.Reset()
		s.ClearBindings()
	}()
	for s.Step() {
		if !row(Row{s: s, c: c}) {
			return nil
		}
	}
	return s.Err()
}

func (c *Conn) prepare(sql string, args []any) (*sqlite3.Stmt, error) {
	s := c.stmts[sql]
	if s == nil {
		if len(c.stmts) >= maxStatements {
			c.forget()
		}
		var err error
		if s, _, err = c.db.PrepareFlags(sql, sqlite3.PREPARE_PERSISTENT); err != nil {
			return nil, err
		}
		c.stmts[sql] = s
	}
	for i, a := range args {
		if err := c.bind(s, i+1, a); err != nil {
			s.ClearBindings()
			return nil, err
		}
	}
	return s, nil
}

func (c *Conn) bind(s *sqlite3.Stmt, i int, arg any) error {
	switch v := arg.(type) {
	case string:
		c.weigh(len(v))
		// Text in the file is always valid UTF-8, whatever a server sent.
		return s.BindText(i, strings.ToValidUTF8(v, "\uFFFD"))
	case *string:
		if v == nil {
			return s.BindNull(i)
		}
		return c.bind(s, i, *v)
	case int64:
		return s.BindInt64(i, v)
	case *int64:
		if v == nil {
			return s.BindNull(i)
		}
		return s.BindInt64(i, *v)
	case int:
		return s.BindInt(i, v)
	case uint32:
		return s.BindInt64(i, int64(v))
	case bool:
		return s.BindBool(i, v)
	case []byte:
		c.weigh(len(v))
		if len(v) == 0 {
			return s.BindZeroBlob(i, 0)
		}
		return s.BindBlob(i, v)
	}
	return fmt.Errorf("sqlite: a %T cannot be an argument", arg)
}

func (c *Conn) weigh(size int) {
	if size >= bigValue {
		c.big = true
	}
}

// Row is the current row of a query; columns count from 0. A NULL reads as
// the zero value.
type Row struct {
	s *sqlite3.Stmt
	c *Conn
}

// Text of column i.
func (r Row) Text(i int) string {
	v := r.s.ColumnText(i)
	r.c.weigh(len(v))
	return v
}

// TextPtr is the text of column i; nil for NULL.
func (r Row) TextPtr(i int) *string {
	if r.s.ColumnType(i) == sqlite3.NULL {
		return nil
	}
	v := r.Text(i)
	return &v
}

// Blob is a copy of the bytes of column i.
func (r Row) Blob(i int) []byte {
	v := r.s.ColumnBlob(i, []byte{})
	r.c.weigh(len(v))
	return v
}

// Int64 of column i.
func (r Row) Int64(i int) int64 { return r.s.ColumnInt64(i) }

// Int64Ptr is the integer of column i; nil for NULL.
func (r Row) Int64Ptr(i int) *int64 {
	if r.s.ColumnType(i) == sqlite3.NULL {
		return nil
	}
	v := r.s.ColumnInt64(i)
	return &v
}

// Uint32 of column i, within its range.
func (r Row) Uint32(i int) uint32 {
	return uint32(min(max(r.s.ColumnInt64(i), 0), 1<<32-1))
}

// Bool of column i: not zero.
func (r Row) Bool(i int) bool { return r.s.ColumnInt64(i) != 0 }

// Text, Int64 and Uint32 read a query of one column.
func Text(r Row) string   { return r.Text(0) }
func Int64(r Row) int64   { return r.Int64(0) }
func Uint32(r Row) uint32 { return r.Uint32(0) }

// AppError is err as the interface shows it: the engine's own errors as they
// are, SQLite's as message with what it said in the detail.
func AppError(err error, message string) error {
	if err == nil {
		return nil
	}
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e
	}
	return apperr.NewInternal(message).WithDetail(strings.TrimPrefix(err.Error(), "sqlite3: "))
}

// Encode is the JSON kept in a column. Text a server sent may not be valid
// UTF-8: it is stored with replacement characters rather than refused.
func Encode(v any) (string, error) {
	b, err := json.Marshal(v, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return "", apperr.InvalidData(err)
	}
	return string(b), nil
}

// Decode reads a column's JSON; false (and the zero value) when it is not a
// T or is null.
func Decode[T any](text string) (v T, ok bool) {
	if text == "null" || json.Unmarshal([]byte(text), &v) != nil {
		return *new(T), false
	}
	return v, true
}

// RemoveFiles deletes the database at path with its write-ahead log. On
// Windows they can only go once the database is closed.
func RemoveFiles(path string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(path + suffix)
	}
}

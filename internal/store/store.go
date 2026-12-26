// Package store keeps local data in SQLite: preferences, identities and
// contacts per owner (an e-mail address on the web server, an account id on
// the desktop), messages waiting for their time (scheduled, snoozed,
// follow-ups), CalDAV and CardDAV state, OpenPGP keys, and the desktop's
// account list. Passwords are never stored here.
//
// Calls take no context: they are short, local, and what they record must
// not be lost because the request that led to it was cancelled.
package store

import (
	"os"
	"path/filepath"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS kv (
    owner TEXT NOT NULL,
    key TEXT NOT NULL,
    value TEXT NOT NULL,
    PRIMARY KEY (owner, key)
);
CREATE TABLE IF NOT EXISTS identities (
    owner TEXT NOT NULL,
    id TEXT NOT NULL,
    position INTEGER NOT NULL DEFAULT 0,
    data TEXT NOT NULL,
    PRIMARY KEY (owner, id)
);
CREATE TABLE IF NOT EXISTS contacts (
    owner TEXT NOT NULL,
    id TEXT NOT NULL,
    name TEXT NOT NULL,
    emails TEXT NOT NULL,
    collected INTEGER NOT NULL DEFAULT 0,
    uses INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL,
    data TEXT NOT NULL,
    PRIMARY KEY (owner, id)
);
CREATE INDEX IF NOT EXISTS contacts_owner_name ON contacts (owner, name);
CREATE TABLE IF NOT EXISTS unsubscribed (
    owner TEXT NOT NULL,
    list TEXT NOT NULL,
    method TEXT NOT NULL,
    at INTEGER NOT NULL,
    PRIMARY KEY (owner, list)
);
CREATE TABLE IF NOT EXISTS accounts (
    id TEXT PRIMARY KEY,
    position INTEGER NOT NULL DEFAULT 0,
    data TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS scheduled (
    owner TEXT NOT NULL,
    id TEXT NOT NULL,
    send_at INTEGER NOT NULL,
    retry_at INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL,
    claimed_at INTEGER,
    save_copy INTEGER NOT NULL,
    draft TEXT NOT NULL,
    error TEXT,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (owner, id)
);
CREATE TABLE IF NOT EXISTS scheduled_files (
    owner TEXT NOT NULL,
    id TEXT NOT NULL,
    idx INTEGER NOT NULL,
    data BLOB NOT NULL,
    PRIMARY KEY (owner, id, idx)
);
CREATE TABLE IF NOT EXISTS snoozed (
    owner TEXT NOT NULL,
    id TEXT NOT NULL,
    message_id TEXT,
    folder TEXT NOT NULL,
    uid INTEGER NOT NULL,
    origin TEXT NOT NULL,
    wake_at INTEGER NOT NULL,
    retry_at INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL,
    claimed_at INTEGER,
    PRIMARY KEY (owner, id)
);
`

// ownerTables have one owner's data in every row, removed with the account.
var ownerTables = []string{
	"kv", "identities", "contacts", "unsubscribed", "scheduled", "scheduled_files", "snoozed", "followups",
	"pgp_secret", "pgp_public", "dav_collections", "dav_cards", "dav_events",
}

// StaleClaimMs is the age, in milliseconds, from which a claim (a message
// being sent, woken or checked) belongs to a client that stopped half-way.
const StaleClaimMs int64 = 15 * 60 * 1000

// Store is the engine's database. Its methods can be called from any number
// of goroutines.
type Store struct {
	db *sqlite.DB
}

// Open opens the database at path, creating it and its folder if needed.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return nil, apperr.NewInternal("Could not create the data folder.").WithDetail(err.Error())
	}
	return open(path)
}

// Memory opens an empty database that goes away when it is closed.
func Memory() (*Store, error) { return open("") }

func open(path string) (*Store, error) {
	db, err := sqlite.Open(path, sqlite.Options{
		// A message the user scheduled is on the disk when the call returns:
		// WAL alone (synchronous NORMAL) can lose the last ones in a power cut.
		Pragmas: "PRAGMA journal_mode = WAL; PRAGMA synchronous = FULL; PRAGMA foreign_keys = ON;",
	})
	if err != nil {
		return nil, dbError(err)
	}
	err = db.Do(func(c *sqlite.Conn) error { return c.Script(schema + followUpSchema + davSchema + pgpSchema) })
	if err != nil {
		db.Close()
		return nil, dbError(err)
	}
	return &Store{db: db}, nil
}

// Close waits for the call running and releases the files. Later calls
// fail.
func (s *Store) Close() error { return dbError(s.db.Close()) }

func dbError(err error) error { return sqlite.AppError(err, "Local database error.") }

// do and tx run f with the connection, tx in one transaction.
func (s *Store) do(f func(c *sqlite.Conn) error) error { return dbError(s.db.Do(f)) }
func (s *Store) tx(f func(c *sqlite.Conn) error) error { return dbError(s.db.Tx(f)) }

// exec runs one statement and returns how many rows it changed.
func (s *Store) exec(sql string, args ...any) (n int64, err error) {
	err = s.do(func(c *sqlite.Conn) error {
		n, err = c.Exec(sql, args...)
		return err
	})
	return n, err
}

// all returns the rows of a query.
func (s *Store) all[T any](scan func(sqlite.Row) T, sql string, args ...any) (out []T, err error) {
	err = s.do(func(c *sqlite.Conn) error {
		out, err = c.All(scan, sql, args...)
		return err
	})
	return out, err
}

// first returns the first row of a query; false when there is none.
func (s *Store) first[T any](scan func(sqlite.Row) T, sql string, args ...any) (out T, ok bool, err error) {
	err = s.do(func(c *sqlite.Conn) error {
		out, ok, err = c.First(scan, sql, args...)
		return err
	})
	return out, ok, err
}

// present are the values of the rows that could be decoded.
func present[T any](rows []*T) []T {
	out := make([]T, 0, len(rows))
	for _, r := range rows {
		if r != nil {
			out = append(out, *r)
		}
	}
	return out
}

func nowMs() int64 { return time.Now().UnixMilli() }

// lower lower-cases s with the full Unicode rules.
func lower(s string) string { return cases.Lower(language.Und).String(s) }

// ---- key/value -------------------------------------------------------------

const (
	getValue = "SELECT value FROM kv WHERE owner = ?1 AND key = ?2"
	setValue = `INSERT INTO kv (owner, key, value) VALUES (?1, ?2, ?3)
		ON CONFLICT (owner, key) DO UPDATE SET value = excluded.value`
)

// Value reads a value; false when there is none, or it is null or not a T
// (jsontext.Value takes any). With an owner's settings: s.Value[Settings](owner, key).
func (s *Store) Value[T any](owner, key string) (v T, ok bool, err error) {
	text, ok, err := s.first(sqlite.Text, getValue, owner, key)
	if ok {
		v, ok = sqlite.Decode[T](text)
	}
	return v, ok, err
}

// SetValue keeps value as JSON.
func (s *Store) SetValue(owner, key string, value any) error {
	text, err := sqlite.Encode(value)
	if err != nil {
		return err
	}
	_, err = s.exec(setValue, owner, key, text)
	return err
}

// UpdateValue reads, changes and writes one value under a single lock, so
// two changes at the same time do not lose one another. change gets the zero
// value when Value would find none; when it fails nothing is written. It
// must not call the store.
func (s *Store) UpdateValue[T any](owner, key string, change func(v *T) error) error {
	return s.tx(func(c *sqlite.Conn) error {
		text, _, err := c.First(sqlite.Text, getValue, owner, key)
		if err != nil {
			return err
		}
		v, _ := sqlite.Decode[T](text)
		if err := change(&v); err != nil {
			return err
		}
		if text, err = sqlite.Encode(v); err != nil {
			return err
		}
		_, err = c.Exec(setValue, owner, key, text)
		return err
	})
}

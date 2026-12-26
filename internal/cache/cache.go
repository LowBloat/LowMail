// Package cache is the local copy of an account's mail: message summaries
// and flags per folder (keyed by UIDVALIDITY), the bodies of messages opened
// (up to a size, least recently used first out) and an FTS5 index of
// subjects, people and body text, for lists that show at once, search that
// answers before the server does, and reading saved mail without a
// connection.
//
// There is one SQLite file per account (<dir>/<owner>-<hash>.db), apart from
// the store: it grows with the mail and is thrown away as a whole (clearing
// it, turning it off, signing out of a web session), it is written much more
// often than the store and has its own lock, and a damaged copy is simply
// started again. Bodies are kept as the server sent them; the index holds
// plain text only (the text part, or the HTML turned into text), never HTML.
//
// The cache never decides what the server says: lists and searches online
// come from the server, and the cache only answers first or when the server
// cannot be reached.
//
// Calls take no context: they are short and local.
package cache

import (
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
	"github.com/LowBloat/LowMail/internal/threads"
)

const (
	// DefaultMaxMB is the default size limit of the saved bodies, in
	// megabytes.
	DefaultMaxMB = 500
	// MinMaxMB and MaxMaxMB are the limits a user can pick.
	MinMaxMB = 50
	MaxMaxMB = 20_000

	// maxText is the body text indexed per message, in bytes.
	maxText = 64 << 10
	// maxMessages is how many summaries an account keeps; beyond that the
	// oldest go.
	maxMessages = 300_000

	schemaVersion = "1"
)

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS folders (
    path TEXT PRIMARY KEY,
    uid_validity INTEGER NOT NULL,
    modseq INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS messages (
    id INTEGER PRIMARY KEY,
    folder TEXT NOT NULL,
    uid INTEGER NOT NULL,
    date INTEGER NOT NULL,
    size INTEGER NOT NULL,
    seen INTEGER NOT NULL,
    flagged INTEGER NOT NULL,
    answered INTEGER NOT NULL,
    deleted INTEGER NOT NULL,
    has_files INTEGER NOT NULL,
    keywords TEXT NOT NULL,
    sort_from TEXT NOT NULL,
    sort_to TEXT NOT NULL,
    sort_subject TEXT NOT NULL,
    flags TEXT NOT NULL,
    summary TEXT NOT NULL,
    UNIQUE (folder, uid)
);
CREATE INDEX IF NOT EXISTS messages_date ON messages (folder, date);
CREATE INDEX IF NOT EXISTS messages_all_date ON messages (date);
CREATE TABLE IF NOT EXISTS bodies (
    id INTEGER PRIMARY KEY REFERENCES messages (id) ON DELETE CASCADE,
    raw BLOB NOT NULL,
    size INTEGER NOT NULL,
    used_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS bodies_used ON bodies (used_at);
CREATE TABLE IF NOT EXISTS kv (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE VIRTUAL TABLE IF NOT EXISTS search USING fts5 (
    subject, sender, recipients, body,
    tokenize = 'unicode61 remove_diacritics 2'
);
`

// dropAll empties the database: schema makes the tables again. It is much
// faster than deleting the rows, and leaves no words of deleted mail in the
// index.
const dropAll = `
DROP TABLE IF EXISTS search;
DROP TABLE IF EXISTS bodies;
DROP TABLE IF EXISTS messages;
DROP TABLE IF EXISTS folders;
DROP TABLE IF EXISTS kv;
`

// Policy is what a shell allows: where the files go, whether the cache is on
// until the user says otherwise, and whether it is wiped when the account
// closes.
type Policy struct {
	// Dir is the folder of the cache files; "" keeps the cache in memory.
	Dir       string
	DefaultOn bool
	// WipeOnClose empties it when the client closes (web sessions that must
	// not leave mail on the server's disk).
	WipeOnClose bool
	// OfflineStart lets the account open from the cache when the server
	// cannot be reached at sign-in (desktop, whose password was checked
	// before; never the web server, where sign-in is the password check).
	OfflineStart bool
}

// Settings are the user's choices, kept in the store (key "cache").
type Settings struct {
	// Enabled is nil until the user chooses: the policy decides.
	Enabled *bool   `json:"enabled"`
	MaxMB   *uint32 `json:"maxMb"`
}

// Limit is the size limit of the saved bodies in megabytes, within what a
// user can pick.
func (s Settings) Limit() uint32 {
	if s.MaxMB == nil {
		return DefaultMaxMB
	}
	return min(max(*s.MaxMB, MinMaxMB), MaxMaxMB)
}

// Status is what the settings page shows.
type Status struct {
	// Available: this shell (or the server's administrator) allows a cache.
	Available bool   `json:"available"`
	Enabled   bool   `json:"enabled"`
	MaxMB     uint32 `json:"maxMb"`
	Usage
	// WipedOnClose: emptied when the session ends (web).
	WipedOnClose bool `json:"wipedOnClose"`
	// Offline: the server could not be reached the last time it was asked.
	Offline bool `json:"offline"`
}

// Usage is what a cache holds.
type Usage struct {
	// UsedBytes is the size of the cache file.
	UsedBytes uint64 `json:"usedBytes"`
	Messages  uint64 `json:"messages"`
	Bodies    uint64 `json:"bodies"`
	BodyBytes uint64 `json:"bodyBytes"`
}

// FolderState is a folder as the cache knows it.
type FolderState struct {
	UIDValidity uint32
	// ModSeq: every change up to this mod-sequence is in the cache (0:
	// unknown).
	ModSeq uint64
}

// FileFor is the file of owner's cache in dir: a readable part of the owner
// and a hash, so no name typed at sign-in becomes a path.
func FileFor(dir, owner string) string {
	readable := make([]byte, 0, 64)
	// İ is two characters in lower case (an i and its dot).
	for _, c := range strings.ToLower(strings.ReplaceAll(owner, "İ", "i\u0307")) {
		if len(readable) == cap(readable) {
			break
		}
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '@' || c == '.' || c == '-' || c == '_' {
			readable = append(readable, byte(c))
		} else {
			readable = append(readable, '_')
		}
	}
	// FNV-1a. The names of the files users already have depend on it.
	h := uint64(0xcbf29ce484222325)
	for i := range len(owner) {
		h = (h ^ uint64(owner[i])) * 0x100000001b3
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%016x.db", readable, h))
}

// RemoveFiles removes owner's cache files (the account was deleted). Close
// the cache first: Windows keeps files that are open.
func RemoveFiles(dir, owner string) { sqlite.RemoveFiles(FileFor(dir, owner)) }

// Cache is one account's local copy. Its methods can be called from any
// number of goroutines.
type Cache struct {
	db       *sqlite.DB
	maxBytes atomic.Int64
}

// Open opens (or creates) the cache at path with a limit of maxMB for the
// bodies; in memory when path is "". A file that cannot be used is started
// again, unless that is only for now: another session of the account may be
// using it. So is one whose damage shows later, by the call that met it.
func Open(path string, maxMB uint32) (*Cache, error) {
	if path != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			return nil, apperr.NewInternal("Could not create the cache folder.").WithDetail(err.Error())
		}
	}
	db, err := open(path)
	if err != nil && path != "" && !sqlite.Temporary(err) {
		slog.Warn("cache file started again", "err", err)
		sqlite.RemoveFiles(path)
		db, err = open(path)
	}
	if err != nil {
		return nil, dbError(err)
	}
	c := &Cache{db: db}
	c.maxBytes.Store(int64(maxMB) << 20)
	return c, nil
}

// pragmas of every connection. Freed pages are overwritten, so cleared mail
// does not linger in the file.
var pragmas = "PRAGMA synchronous = NORMAL; PRAGMA foreign_keys = ON; PRAGMA secure_delete = ON;"

func open(path string) (*sqlite.DB, error) {
	db, err := sqlite.Open(path, sqlite.Options{WAL: true, Pragmas: pragmas, FTS5: true})
	if err != nil {
		return nil, err
	}
	if err := db.Do(prepare); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// prepare makes the tables that are missing, all of them for another version.
func prepare(c *sqlite.Conn) error {
	if err := c.Script("CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);"); err != nil {
		return err
	}
	version, _, err := c.First(sqlite.Text, "SELECT value FROM meta WHERE key = 'version'")
	if err != nil {
		return err
	}
	if version != schemaVersion {
		if err := c.Script(dropAll); err != nil {
			return err
		}
	}
	if err := c.Script(schema); err != nil {
		return err
	}
	_, err = c.Exec("INSERT INTO meta (key, value) VALUES ('version', ?1) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
		schemaVersion)
	return err
}

func dbError(err error) error {
	return sqlite.AppError(err, "The local copy of the mail could not be read.")
}

func (c *Cache) do(f func(q *sqlite.Conn) error) error { return dbError(c.mend(c.db.Do(f))) }
func (c *Cache) tx(f func(q *sqlite.Conn) error) error { return dbError(c.mend(c.db.Tx(f))) }

// mend starts the file again when err says that it is damaged. The call fails
// all the same: what it was to read is gone.
func (c *Cache) mend(err error) error {
	if sqlite.Damaged(err) {
		slog.Warn("cache file started again", "err", err)
		if err := c.db.StartAgain(prepare); err != nil {
			slog.Warn("the damaged cache file stays", "err", err)
		}
	}
	return err
}

// Close waits for the call running and releases the files, which can be
// deleted then. Later calls fail.
func (c *Cache) Close() error { return dbError(c.db.Close()) }

// SetMaxMB changes the size limit of the bodies.
func (c *Cache) SetMaxMB(maxMB uint32) {
	c.maxBytes.Store(int64(maxMB) << 20)
	if err := c.do(c.evict); err != nil {
		slog.Warn("cache eviction failed", "err", err)
	}
}

// ---- folders ---------------------------------------------------------------

// FolderState is what is known of a folder; false when it is not kept.
func (c *Cache) FolderState(folder string) (state FolderState, ok bool, err error) {
	err = c.do(func(q *sqlite.Conn) error {
		state, ok, err = q.First(func(r sqlite.Row) FolderState {
			return FolderState{UIDValidity: r.Uint32(0), ModSeq: uint64(r.Int64(1))}
		}, "SELECT uid_validity, modseq FROM folders WHERE path = ?1", folder)
		return err
	})
	return state, ok, err
}

// ResetFolder starts the folder over under validity: its messages under any
// other UIDVALIDITY are gone.
func (c *Cache) ResetFolder(folder string, validity uint32) error {
	return c.tx(func(q *sqlite.Conn) error { return resetFolder(q, folder, validity) })
}

func resetFolder(q *sqlite.Conn, folder string, validity uint32) error {
	if err := deleteMessagesOf(q, folder); err != nil {
		return err
	}
	_, err := q.Exec(`INSERT INTO folders (path, uid_validity, modseq) VALUES (?1, ?2, 0)
		ON CONFLICT (path) DO UPDATE SET uid_validity = excluded.uid_validity, modseq = 0`, folder, validity)
	return err
}

// SetModSeq records that every change up to modSeq is in the cache.
func (c *Cache) SetModSeq(folder string, validity uint32, modSeq uint64) error {
	return c.do(func(q *sqlite.Conn) error {
		_, err := q.Exec("UPDATE folders SET modseq = ?3 WHERE path = ?1 AND uid_validity = ?2", folder, validity, int64(modSeq))
		return err
	})
}

// ForgetFolders forgets folders (deleted, renamed or emptied).
func (c *Cache) ForgetFolders(folders ...string) error {
	return c.tx(func(q *sqlite.Conn) error {
		for _, f := range folders {
			if err := deleteMessagesOf(q, f); err != nil {
				return err
			}
			if _, err := q.Exec("DELETE FROM folders WHERE path = ?1", f); err != nil {
				return err
			}
		}
		return nil
	})
}

func deleteMessagesOf(q *sqlite.Conn, folder string) error {
	if _, err := q.Exec("DELETE FROM search WHERE rowid IN (SELECT id FROM messages WHERE folder = ?1)", folder); err != nil {
		return err
	}
	_, err := q.Exec("DELETE FROM messages WHERE folder = ?1", folder)
	return err
}

// validityOf is the UIDVALIDITY a folder is kept under; false when it is not
// kept.
func validityOf(q *sqlite.Conn, folder string) (uint32, bool, error) {
	return q.First(sqlite.Uint32, "SELECT uid_validity FROM folders WHERE path = ?1", folder)
}

// current reports whether the folder is kept under validity.
func current(q *sqlite.Conn, folder string, validity uint32) (bool, error) {
	known, ok, err := validityOf(q, folder)
	return ok && known == validity && validity != 0, err
}

// inFolder runs f when the folder is kept under validity.
func (c *Cache) inFolder(folder string, validity uint32, f func(q *sqlite.Conn) error) error {
	return c.do(func(q *sqlite.Conn) error {
		if ok, err := current(q, folder, validity); err != nil || !ok {
			return err
		}
		return f(q)
	})
}

// idOf is the row of a message; false when it is not kept.
func idOf(q *sqlite.Conn, folder string, uid uint32) (int64, bool, error) {
	return q.First(sqlite.Int64, "SELECT id FROM messages WHERE folder = ?1 AND uid = ?2", folder, uid)
}

// ---- summaries and flags ---------------------------------------------------

// PutSummaries keeps the summaries of messages of folder under validity (the
// folder starts over when the cache knew it under another one). Rows already
// kept only get their flags updated: a message never changes under its UID.
func (c *Cache) PutSummaries(folder string, validity uint32, items []model.MessageSummary) error {
	if len(items) == 0 || validity == 0 {
		return nil
	}
	return c.tx(func(q *sqlite.Conn) error {
		known, ok, err := validityOf(q, folder)
		if err != nil {
			return err
		}
		if !ok || known != validity {
			if err := resetFolder(q, folder, validity); err != nil {
				return err
			}
		}
		for i := range items {
			id, kept, err := idOf(q, folder, items[i].UID)
			if err != nil {
				return err
			}
			if kept {
				err = writeFlags(q, id, &items[i].Flags)
			} else {
				err = insert(q, folder, items[i])
			}
			if err != nil {
				return err
			}
		}
		count, _, err := q.First(sqlite.Int64, "SELECT COUNT(*) FROM messages")
		if err != nil || count <= maxMessages {
			return err
		}
		const oldest = "(SELECT id FROM messages ORDER BY date LIMIT ?1)"
		if _, err := q.Exec("DELETE FROM search WHERE rowid IN "+oldest, count-maxMessages); err != nil {
			return err
		}
		_, err = q.Exec("DELETE FROM messages WHERE id IN "+oldest, count-maxMessages)
		return err
	})
}

func insert(q *sqlite.Conn, folder string, s model.MessageSummary) error {
	// The store knows which messages are snoozed.
	s.Snooze = nil
	summary, err := sqlite.Encode(s)
	if err != nil {
		return err
	}
	flags, err := sqlite.Encode(s.Flags)
	if err != nil {
		return err
	}
	if _, err := q.Exec(`INSERT INTO messages (folder, uid, date, size, seen, flagged, answered, deleted, has_files, keywords,
			sort_from, sort_to, sort_subject, flags, summary)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15)`,
		folder, s.UID, s.Date, s.Size, s.Flags.Seen, s.Flags.Flagged, s.Flags.Answered, s.Flags.Deleted, s.HasAttachments,
		keywordsColumn(&s.Flags), firstPerson(s.From), firstPerson(s.To), threads.BaseSubject(s.Subject), flags, summary); err != nil {
		return err
	}
	_, err = q.Exec("INSERT INTO search (rowid, subject, sender, recipients, body) VALUES (?1, ?2, ?3, ?4, '')",
		q.LastInsertRowID(), s.Subject, people(s.From), people(s.To)+" "+people(s.Cc))
	return err
}

// firstPerson is what a list sorted by people compares.
func firstPerson(list []model.Address) string {
	if len(list) == 0 {
		return ""
	}
	if list[0].Name != nil {
		return lower(*list[0].Name)
	}
	return lower(list[0].Email)
}

// lower lower-cases s with the full Unicode rules, as in the rows of the
// copies users already have.
func lower(s string) string { return cases.Lower(language.Und).String(s) }

// people is the text of a list of addresses for the index.
func people(list []model.Address) string {
	parts := make([]string, len(list))
	for i, a := range list {
		parts[i] = model.Str(a.Name) + " " + a.Email
	}
	return strings.Join(parts, " ")
}

// keywordsColumn is the keywords as " a b " in lower case, so one is found
// with instr.
func keywordsColumn(flags *model.Flags) string {
	var out strings.Builder
	out.WriteByte(' ')
	for _, k := range flags.Keywords {
		out.WriteString(strings.ToLower(k))
		out.WriteByte(' ')
	}
	return out.String()
}

func writeFlags(q *sqlite.Conn, id int64, flags *model.Flags) error {
	text, err := sqlite.Encode(flags)
	if err != nil {
		return err
	}
	_, err = q.Exec("UPDATE messages SET seen = ?2, flagged = ?3, answered = ?4, deleted = ?5, keywords = ?6, flags = ?7 WHERE id = ?1",
		id, flags.Seen, flags.Flagged, flags.Answered, flags.Deleted, keywordsColumn(flags), text)
	return err
}

// readSummary reads the columns summary and flags; nil when they cannot be
// decoded.
func readSummary(r sqlite.Row) *model.MessageSummary {
	s, ok := sqlite.Decode[model.MessageSummary](r.Text(0))
	if !ok {
		return nil
	}
	if flags, ok := sqlite.Decode[model.Flags](r.Text(1)); ok {
		s.Flags = flags
	}
	s.Snooze = nil
	return &s
}

// Summaries are the kept summaries of uids (flags as last known), by UID.
func (c *Cache) Summaries(folder string, validity uint32, uids []uint32) (map[uint32]model.MessageSummary, error) {
	out := make(map[uint32]model.MessageSummary, len(uids))
	err := c.inFolder(folder, validity, func(q *sqlite.Conn) error {
		for _, uid := range uids {
			s, _, err := q.First(readSummary, "SELECT summary, flags FROM messages WHERE folder = ?1 AND uid = ?2", folder, uid)
			if err != nil {
				return err
			}
			if s != nil {
				out[s.UID] = *s
			}
		}
		return nil
	})
	return out, err
}

// SetFlags sets the flags of kept messages (from the server), by UID.
func (c *Cache) SetFlags(folder string, validity uint32, flags map[uint32]model.Flags) error {
	if len(flags) == 0 {
		return nil
	}
	return c.tx(func(q *sqlite.Conn) error {
		if ok, err := current(q, folder, validity); err != nil || !ok {
			return err
		}
		// In order: thousands of them in any order read the whole file many times over.
		for _, uid := range slices.Sorted(maps.Keys(flags)) {
			f := flags[uid]
			id, ok, err := idOf(q, folder, uid)
			if err != nil {
				return err
			}
			if ok {
				if err := writeFlags(q, id, &f); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ChangeFlags changes flags of kept messages the way the user just did.
// change must not call the cache.
func (c *Cache) ChangeFlags(folder string, uids []uint32, change func(f *model.Flags)) error {
	type row struct {
		id    int64
		flags model.Flags
	}
	return c.tx(func(q *sqlite.Conn) error {
		for _, uid := range uids {
			m, ok, err := q.First(func(r sqlite.Row) row {
				flags, _ := sqlite.Decode[model.Flags](r.Text(1))
				return row{id: r.Int64(0), flags: flags}
			}, "SELECT id, flags FROM messages WHERE folder = ?1 AND uid = ?2", folder, uid)
			if err != nil {
				return err
			}
			if ok {
				change(&m.flags)
				if err := writeFlags(q, m.id, &m.flags); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// Remove forgets messages that left the folder.
func (c *Cache) Remove(folder string, uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	return c.tx(func(q *sqlite.Conn) error { return remove(q, folder, uids) })
}

func remove(q *sqlite.Conn, folder string, uids []uint32) error {
	for _, uid := range uids {
		id, ok, err := idOf(q, folder, uid)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if _, err := q.Exec("DELETE FROM search WHERE rowid = ?1", id); err != nil {
			return err
		}
		if _, err := q.Exec("DELETE FROM messages WHERE id = ?1", id); err != nil {
			return err
		}
	}
	return nil
}

func uidsOf(q *sqlite.Conn, folder string) ([]uint32, error) {
	return q.All(sqlite.Uint32, "SELECT uid FROM messages WHERE folder = ?1 ORDER BY uid", folder)
}

// UIDs kept for folder under validity, in ascending order.
func (c *Cache) UIDs(folder string, validity uint32) (uids []uint32, err error) {
	err = c.inFolder(folder, validity, func(q *sqlite.Conn) error {
		uids, err = uidsOf(q, folder)
		return err
	})
	return uids, err
}

// Retain forgets the kept messages of folder that are not in present (the
// server's every UID).
func (c *Cache) Retain(folder string, validity uint32, present []uint32) error {
	keep := make(map[uint32]bool, len(present))
	for _, uid := range present {
		keep[uid] = true
	}
	return c.tx(func(q *sqlite.Conn) error {
		if ok, err := current(q, folder, validity); err != nil || !ok {
			return err
		}
		uids, err := uidsOf(q, folder)
		if err != nil {
			return err
		}
		var gone []uint32
		for _, uid := range uids {
			if !keep[uid] {
				gone = append(gone, uid)
			}
		}
		return remove(q, folder, gone)
	})
}

// ---- bodies ----------------------------------------------------------------

// Body is the saved message as the server sent it, which becomes the most
// recently used; false when it is not saved.
func (c *Cache) Body(folder string, validity, uid uint32) (raw []byte, ok bool, err error) {
	err = c.inFolder(folder, validity, func(q *sqlite.Conn) error {
		var id int64
		raw, ok, err = q.First(func(r sqlite.Row) []byte {
			id = r.Int64(0)
			return r.Blob(1)
		}, "SELECT b.id, b.raw FROM bodies b JOIN messages m ON m.id = b.id WHERE m.folder = ?1 AND m.uid = ?2", folder, uid)
		if err != nil || !ok {
			return err
		}
		_, err := q.Exec("UPDATE bodies SET used_at = ?2 WHERE id = ?1", id, time.Now().UnixMilli())
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return raw, ok, nil
}

// PutBody saves a message as the server sent it, when its summary is kept;
// the least recently used bodies go when the limit is passed. Bodies larger
// than a quarter of the limit are not saved.
func (c *Cache) PutBody(folder string, validity, uid uint32, raw []byte) error {
	if int64(len(raw)) > c.maxBytes.Load()/4 {
		return nil
	}
	return c.inFolder(folder, validity, func(q *sqlite.Conn) error {
		id, ok, err := idOf(q, folder, uid)
		if err != nil || !ok {
			return err
		}
		if _, err := q.Exec(`INSERT INTO bodies (id, raw, size, used_at) VALUES (?1, ?2, ?3, ?4)
			ON CONFLICT (id) DO UPDATE SET used_at = excluded.used_at`, id, raw, len(raw), time.Now().UnixMilli()); err != nil {
			return err
		}
		return c.evict(q)
	})
}

// bodyBytes is the size of every body together. The length of a body is known
// from the start of its row; the column size comes after the body, and SQLite
// reads all of it to get there.
const bodyBytes = "COALESCE(SUM(length(raw)), 0)"

// evict drops the least recently used bodies until they fit the limit.
func (c *Cache) evict(q *sqlite.Conn) error {
	total, _, err := q.First(sqlite.Int64, "SELECT "+bodyBytes+" FROM bodies")
	if err != nil {
		return err
	}
	for excess := total - c.maxBytes.Load(); excess > 0; {
		var id int64
		size, ok, err := q.First(func(r sqlite.Row) int64 {
			id = r.Int64(0)
			return r.Int64(1)
		}, "SELECT id, length(raw) FROM bodies ORDER BY used_at, id LIMIT 1")
		if err != nil || !ok {
			return err
		}
		if _, err := q.Exec("DELETE FROM bodies WHERE id = ?1", id); err != nil {
			return err
		}
		excess -= size
	}
	return nil
}

// SetText indexes the plain text of a message's body for search.
func (c *Cache) SetText(folder string, validity, uid uint32, text string) error {
	if len(text) > maxText {
		text = strings.ToValidUTF8(text[:maxText], "")
	}
	return c.inFolder(folder, validity, func(q *sqlite.Conn) error {
		_, err := q.Exec("UPDATE search SET body = ?3 WHERE rowid = (SELECT id FROM messages WHERE folder = ?1 AND uid = ?2)",
			folder, uid, text)
		return err
	})
}

// HasText reports whether the body text of a message is indexed.
func (c *Cache) HasText(folder string, uid uint32) bool {
	var has bool
	err := c.do(func(q *sqlite.Conn) (err error) {
		has, _, err = q.First(func(r sqlite.Row) bool { return r.Bool(0) },
			"SELECT length(s.body) > 0 FROM search s JOIN messages m ON m.id = s.rowid WHERE m.folder = ?1 AND m.uid = ?2", folder, uid)
		return err
	})
	return err == nil && has
}

// ---- other values ----------------------------------------------------------

// Value reads a value kept next to the mail; false when there is none, or it
// cannot be read as a T.
func (c *Cache) Value[T any](key string) (T, bool) {
	var text string
	var ok bool
	err := c.do(func(q *sqlite.Conn) (err error) {
		text, ok, err = q.First(sqlite.Text, "SELECT value FROM kv WHERE key = ?1", key)
		return err
	})
	if err != nil || !ok {
		return *new(T), false
	}
	return sqlite.Decode[T](text)
}

// SetValue keeps value as JSON.
func (c *Cache) SetValue(key string, value any) error {
	text, err := sqlite.Encode(value)
	if err != nil {
		return err
	}
	return c.do(func(q *sqlite.Conn) error {
		_, err := q.Exec("INSERT INTO kv (key, value) VALUES (?1, ?2) ON CONFLICT (key) DO UPDATE SET value = excluded.value", key, text)
		return err
	})
}

// ---- size and clearing -----------------------------------------------------

// Usage is the size of the file and what is in it.
func (c *Cache) Usage() (Usage, error) {
	var u Usage
	err := c.do(func(q *sqlite.Conn) error {
		count := func(r sqlite.Row) uint64 { return uint64(r.Int64(0)) }
		pages, _, err := q.First(count, "PRAGMA page_count")
		if err != nil {
			return err
		}
		pageSize, _, err := q.First(count, "PRAGMA page_size")
		if err != nil {
			return err
		}
		u.UsedBytes = pages * pageSize
		if u.Messages, _, err = q.First(count, "SELECT COUNT(*) FROM messages"); err != nil {
			return err
		}
		u.Bodies, _, err = q.First(func(r sqlite.Row) uint64 {
			u.BodyBytes = uint64(r.Int64(1))
			return count(r)
		}, "SELECT COUNT(*), "+bodyBytes+" FROM bodies")
		return err
	})
	return u, err
}

// Clear empties the cache and shrinks the file and its log.
func (c *Cache) Clear() error {
	err := c.db.Tx(func(q *sqlite.Conn) error { return q.Script(dropAll + schema) })
	if sqlite.Damaged(err) {
		err = c.db.StartAgain(prepare)
	}
	if err != nil {
		return dbError(err)
	}
	return c.do(func(q *sqlite.Conn) error { return q.Script("VACUUM; PRAGMA wal_checkpoint(TRUNCATE)") })
}

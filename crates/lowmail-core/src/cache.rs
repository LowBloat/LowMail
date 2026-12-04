//! The local copy of an account's mail: message summaries and flags per
//! folder (keyed by UIDVALIDITY), the bodies of messages opened (up to a
//! size, least recently used first out) and an FTS5 index of subjects,
//! people and body text, for lists that show at once, search that answers
//! before the server does, and reading saved mail without a connection.
//!
//! One SQLite file per account (`<dir>/<owner>-<hash>.db`), apart from the
//! engine store: it grows with the mail and is thrown away as a whole
//! (clearing it, turning it off, signing out of a web session), it is
//! written much more often than the store and has its own lock, and a
//! damaged copy is simply started again. Bodies are kept as the server
//! sent them; the index holds plain text only (the text part, or the HTML
//! turned into text), never HTML.
//!
//! The cache never decides what the server says: lists and searches online
//! come from the server, and the cache only answers first (`cached`) or when
//! the server cannot be reached (`offline`).

use std::collections::{HashMap, HashSet};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};

use chrono::{Days, NaiveDate, TimeZone};
use parking_lot::Mutex;
use rusqlite::types::Value;
use rusqlite::{Connection, OptionalExtension, params, params_from_iter};
use serde::{Deserialize, Serialize};

use crate::error::{Error, Result};
use crate::model::{Filter, Flags, MessageSummary, Query, SearchScope, Sort, SortField};

/// Default size limit of the saved bodies, in megabytes.
pub const DEFAULT_MAX_MB: u32 = 500;
/// The limits a user can pick.
pub const MIN_MAX_MB: u32 = 50;
pub const MAX_MAX_MB: u32 = 20_000;
/// Body text indexed per message, in bytes.
const MAX_TEXT: usize = 64 * 1024;
/// Summaries kept per account; beyond that the oldest go.
const MAX_MESSAGES: i64 = 300_000;
const SCHEMA_VERSION: i64 = 1;
/// Rows per `IN (...)` list.
const CHUNK: usize = 500;

const SCHEMA: &str = r#"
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
"#;

/// What a shell allows: where the files go, whether the cache is on until
/// the user says otherwise, and whether it is wiped when the account closes.
#[derive(Debug, Clone)]
pub struct CachePolicy {
    /// Folder of the cache files; `None` keeps the cache in memory (tests).
    pub dir: Option<PathBuf>,
    pub default_on: bool,
    /// Emptied when the client closes (web sessions that must not leave
    /// mail on the server's disk).
    pub wipe_on_close: bool,
    /// The account may open from the cache when the server cannot be
    /// reached at sign-in (desktop, whose password was checked before; never
    /// the web server, where sign-in is the password check).
    pub offline_start: bool,
}

/// The user's choices, kept in the engine store (`kv` key `cache`).
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CacheSettings {
    #[serde(default)]
    pub enabled: Option<bool>,
    #[serde(default)]
    pub max_mb: Option<u32>,
}

impl CacheSettings {
    pub fn max_mb(&self) -> u32 {
        self.max_mb.unwrap_or(DEFAULT_MAX_MB).clamp(MIN_MAX_MB, MAX_MAX_MB)
    }
}

/// What the settings page shows.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct CacheStatus {
    /// This shell (or the server's administrator) allows a cache.
    pub available: bool,
    pub enabled: bool,
    pub max_mb: u32,
    /// Size of the cache file.
    pub used_bytes: u64,
    pub messages: u64,
    pub bodies: u64,
    pub body_bytes: u64,
    /// Emptied when the session ends (web).
    pub wiped_on_close: bool,
    /// The server could not be reached the last time it was asked.
    pub offline: bool,
}

/// A folder as the cache knows it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct FolderState {
    pub uid_validity: u32,
    /// Every change up to this mod-sequence is in the cache (0: unknown).
    pub modseq: u64,
}

/// The file of `owner`'s cache in `dir`: a readable part of the owner and a
/// hash, so no name typed at sign-in becomes a path.
pub fn file_for(dir: &Path, owner: &str) -> PathBuf {
    let readable: String =
        owner.to_lowercase().chars().map(|c| if c.is_ascii_alphanumeric() || "@.-_".contains(c) { c } else { '_' }).take(64).collect();
    dir.join(format!("{readable}-{:016x}.db", fnv(owner.as_bytes())))
}

/// Removes `owner`'s cache files (the account was deleted).
pub fn remove_files(dir: &Path, owner: &str) {
    let base = file_for(dir, owner);
    for suffix in ["", "-wal", "-shm"] {
        let mut p = base.clone().into_os_string();
        p.push(suffix);
        let _ = std::fs::remove_file(PathBuf::from(p));
    }
}

/// FNV-1a: stable across Rust versions, unlike `DefaultHasher`.
fn fnv(bytes: &[u8]) -> u64 {
    let mut h: u64 = 0xcbf2_9ce4_8422_2325;
    for b in bytes {
        h ^= u64::from(*b);
        h = h.wrapping_mul(0x0100_0000_01b3);
    }
    h
}

pub struct MailCache {
    db: Mutex<Connection>,
    max_bytes: AtomicU64,
}

fn now_ms() -> i64 {
    chrono::Utc::now().timestamp_millis()
}

fn db_error(e: rusqlite::Error) -> Error {
    Error::internal("The local copy of the mail could not be read.").with_detail(e.to_string())
}

impl MailCache {
    /// Opens (or creates) the cache at `path`, in memory without one. A file
    /// that cannot be used is started again.
    pub fn open(path: Option<&Path>, max_mb: u32) -> Result<MailCache> {
        let db = match path {
            None => Self::init(Connection::open_in_memory().map_err(db_error)?)?,
            Some(path) => {
                if let Some(dir) = path.parent() {
                    std::fs::create_dir_all(dir)
                        .map_err(|e| Error::internal("Could not create the cache folder.").with_detail(e.to_string()))?;
                }
                match Connection::open(path).map_err(db_error).and_then(Self::init) {
                    Ok(db) => db,
                    Err(e) => {
                        tracing::warn!("cache file started again: {}", e.detail.as_deref().unwrap_or(&e.message));
                        for suffix in ["", "-wal", "-shm"] {
                            let mut p = path.as_os_str().to_owned();
                            p.push(suffix);
                            let _ = std::fs::remove_file(PathBuf::from(p));
                        }
                        Self::init(Connection::open(path).map_err(db_error)?)?
                    }
                }
            }
        };
        Ok(MailCache { db: Mutex::new(db), max_bytes: AtomicU64::new(u64::from(max_mb) * 1024 * 1024) })
    }

    fn init(db: Connection) -> Result<Connection> {
        db.pragma_update(None, "journal_mode", "WAL").map_err(db_error)?;
        db.pragma_update(None, "synchronous", "NORMAL").map_err(db_error)?;
        db.pragma_update(None, "foreign_keys", "ON").map_err(db_error)?;
        // Freed pages are overwritten, so cleared mail does not linger in the file.
        db.pragma_update(None, "secure_delete", "ON").map_err(db_error)?;
        db.busy_timeout(std::time::Duration::from_secs(5)).map_err(db_error)?;
        db.execute_batch("CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);").map_err(db_error)?;
        let version: Option<String> =
            db.query_row("SELECT value FROM meta WHERE key = 'version'", [], |r| r.get(0)).optional().map_err(db_error)?;
        if version.as_deref() != Some(&SCHEMA_VERSION.to_string()) {
            db.execute_batch(
                "DROP TABLE IF EXISTS search; DROP TABLE IF EXISTS bodies; DROP TABLE IF EXISTS messages;
                 DROP TABLE IF EXISTS folders; DROP TABLE IF EXISTS kv;",
            )
            .map_err(db_error)?;
        }
        db.execute_batch(SCHEMA).map_err(db_error)?;
        db.execute(
            "INSERT INTO meta (key, value) VALUES ('version', ?1) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
            params![SCHEMA_VERSION.to_string()],
        )
        .map_err(db_error)?;
        Ok(db)
    }

    pub fn set_max_mb(&self, max_mb: u32) {
        self.max_bytes.store(u64::from(max_mb) * 1024 * 1024, Ordering::Relaxed);
        let db = self.db.lock();
        if let Err(e) = self.evict(&db) {
            tracing::warn!("cache eviction failed: {e}");
        }
    }

    // ---- folders -----------------------------------------------------------

    pub fn folder_state(&self, folder: &str) -> Result<Option<FolderState>> {
        let db = self.db.lock();
        db.query_row("SELECT uid_validity, modseq FROM folders WHERE path = ?1", params![folder], |r| {
            Ok(FolderState { uid_validity: r.get::<_, i64>(0)? as u32, modseq: r.get::<_, i64>(1)? as u64 })
        })
        .optional()
        .map_err(db_error)
    }

    /// Starts the folder over under `uid_validity`: its messages under any
    /// other UIDVALIDITY are gone.
    pub fn reset_folder(&self, folder: &str, uid_validity: u32) -> Result<()> {
        let mut db = self.db.lock();
        let tx = db.transaction().map_err(db_error)?;
        Self::delete_folder_rows(&tx, folder)?;
        tx.execute(
            "INSERT INTO folders (path, uid_validity, modseq) VALUES (?1, ?2, 0)
             ON CONFLICT (path) DO UPDATE SET uid_validity = excluded.uid_validity, modseq = 0",
            params![folder, i64::from(uid_validity)],
        )
        .map_err(db_error)?;
        tx.commit().map_err(db_error)
    }

    /// Records that every change up to `modseq` is in the cache.
    pub fn set_modseq(&self, folder: &str, uid_validity: u32, modseq: u64) -> Result<()> {
        self.db
            .lock()
            .execute(
                "UPDATE folders SET modseq = ?3 WHERE path = ?1 AND uid_validity = ?2",
                params![folder, i64::from(uid_validity), modseq as i64],
            )
            .map_err(db_error)?;
        Ok(())
    }

    /// Forgets folders (deleted, renamed or emptied).
    pub fn forget_folders(&self, folders: &[String]) -> Result<()> {
        let mut db = self.db.lock();
        let tx = db.transaction().map_err(db_error)?;
        for f in folders {
            Self::delete_folder_rows(&tx, f)?;
            tx.execute("DELETE FROM folders WHERE path = ?1", params![f]).map_err(db_error)?;
        }
        tx.commit().map_err(db_error)
    }

    fn delete_folder_rows(tx: &rusqlite::Transaction<'_>, folder: &str) -> Result<()> {
        tx.execute("DELETE FROM search WHERE rowid IN (SELECT id FROM messages WHERE folder = ?1)", params![folder]).map_err(db_error)?;
        tx.execute("DELETE FROM messages WHERE folder = ?1", params![folder]).map_err(db_error)?;
        Ok(())
    }

    /// The folder's UIDVALIDITY when the cache holds it under `uid_validity`.
    fn current(db: &Connection, folder: &str, uid_validity: u32) -> Result<bool> {
        let v: Option<i64> =
            db.query_row("SELECT uid_validity FROM folders WHERE path = ?1", params![folder], |r| r.get(0)).optional().map_err(db_error)?;
        Ok(v == Some(i64::from(uid_validity)) && uid_validity != 0)
    }

    // ---- summaries and flags -----------------------------------------------

    /// Keeps the summaries of messages of `folder` under `uid_validity` (the
    /// folder starts over when the cache knew it under another one). Rows
    /// already kept only get their flags updated: a message never changes
    /// under its UID.
    pub fn put_summaries(&self, folder: &str, uid_validity: u32, items: &[MessageSummary]) -> Result<()> {
        if items.is_empty() || uid_validity == 0 {
            return Ok(());
        }
        let mut db = self.db.lock();
        let tx = db.transaction().map_err(db_error)?;
        let known: Option<i64> =
            tx.query_row("SELECT uid_validity FROM folders WHERE path = ?1", params![folder], |r| r.get(0)).optional().map_err(db_error)?;
        if known != Some(i64::from(uid_validity)) {
            Self::delete_folder_rows(&tx, folder)?;
            tx.execute(
                "INSERT INTO folders (path, uid_validity, modseq) VALUES (?1, ?2, 0)
                 ON CONFLICT (path) DO UPDATE SET uid_validity = excluded.uid_validity, modseq = 0",
                params![folder, i64::from(uid_validity)],
            )
            .map_err(db_error)?;
        }
        for s in items {
            let id: Option<i64> = tx
                .query_row("SELECT id FROM messages WHERE folder = ?1 AND uid = ?2", params![folder, s.uid], |r| r.get(0))
                .optional()
                .map_err(db_error)?;
            match id {
                Some(id) => Self::write_flags(&tx, id, &s.flags)?,
                None => {
                    let mut stored = s.clone();
                    stored.snooze = None;
                    let first = |list: &[crate::model::Address]| {
                        list.first().map(|a| a.name.clone().unwrap_or_else(|| a.email.clone()).to_lowercase()).unwrap_or_default()
                    };
                    tx.execute(
                        "INSERT INTO messages (folder, uid, date, size, seen, flagged, answered, deleted, has_files, keywords,
                             sort_from, sort_to, sort_subject, flags, summary)
                         VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15)",
                        params![
                            folder,
                            s.uid,
                            s.date,
                            s.size,
                            s.flags.seen,
                            s.flags.flagged,
                            s.flags.answered,
                            s.flags.deleted,
                            s.has_attachments,
                            keywords_column(&s.flags),
                            first(&s.from),
                            first(&s.to),
                            mail_parser::thread_name(&s.subject).trim().to_lowercase(),
                            serde_json::to_string(&s.flags)?,
                            serde_json::to_string(&stored)?,
                        ],
                    )
                    .map_err(db_error)?;
                    let id = tx.last_insert_rowid();
                    let people = |list: &[crate::model::Address]| {
                        list.iter().map(|a| format!("{} {}", a.name.as_deref().unwrap_or(""), a.email)).collect::<Vec<_>>().join(" ")
                    };
                    let recipients = format!("{} {}", people(&s.to), people(&s.cc));
                    tx.execute(
                        "INSERT INTO search (rowid, subject, sender, recipients, body) VALUES (?1, ?2, ?3, ?4, '')",
                        params![id, s.subject, people(&s.from), recipients],
                    )
                    .map_err(db_error)?;
                }
            }
        }
        let count: i64 = tx.query_row("SELECT COUNT(*) FROM messages", [], |r| r.get(0)).map_err(db_error)?;
        if count > MAX_MESSAGES {
            let excess = count - MAX_MESSAGES;
            tx.execute("DELETE FROM search WHERE rowid IN (SELECT id FROM messages ORDER BY date LIMIT ?1)", params![excess])
                .map_err(db_error)?;
            tx.execute("DELETE FROM messages WHERE id IN (SELECT id FROM messages ORDER BY date LIMIT ?1)", params![excess])
                .map_err(db_error)?;
        }
        tx.commit().map_err(db_error)
    }

    fn write_flags(tx: &Connection, id: i64, flags: &Flags) -> Result<()> {
        tx.execute(
            "UPDATE messages SET seen = ?2, flagged = ?3, answered = ?4, deleted = ?5, keywords = ?6, flags = ?7 WHERE id = ?1",
            params![id, flags.seen, flags.flagged, flags.answered, flags.deleted, keywords_column(flags), serde_json::to_string(flags)?],
        )
        .map_err(db_error)?;
        Ok(())
    }

    /// The kept summaries of `uids` (flags as last known).
    pub fn summaries(&self, folder: &str, uid_validity: u32, uids: &[u32]) -> Result<HashMap<u32, MessageSummary>> {
        let db = self.db.lock();
        let mut out = HashMap::new();
        if !Self::current(&db, folder, uid_validity)? {
            return Ok(out);
        }
        for chunk in uids.chunks(CHUNK) {
            let marks = vec!["?"; chunk.len()].join(",");
            let mut stmt =
                db.prepare(&format!("SELECT summary, flags FROM messages WHERE folder = ? AND uid IN ({marks})")).map_err(db_error)?;
            let mut args: Vec<Value> = vec![Value::Text(folder.to_string())];
            args.extend(chunk.iter().map(|u| Value::Integer(i64::from(*u))));
            let rows =
                stmt.query_map(params_from_iter(args), |r| Ok((r.get::<_, String>(0)?, r.get::<_, String>(1)?))).map_err(db_error)?;
            for row in rows {
                let (summary, flags) = row.map_err(db_error)?;
                if let Some(s) = decode(&summary, &flags) {
                    out.insert(s.uid, s);
                }
            }
        }
        Ok(out)
    }

    /// Sets the flags of kept messages (from the server).
    pub fn set_flags(&self, folder: &str, uid_validity: u32, flags: &[(u32, Flags)]) -> Result<()> {
        if flags.is_empty() {
            return Ok(());
        }
        let mut db = self.db.lock();
        if !Self::current(&db, folder, uid_validity)? {
            return Ok(());
        }
        let tx = db.transaction().map_err(db_error)?;
        for (uid, f) in flags {
            let id: Option<i64> = tx
                .query_row("SELECT id FROM messages WHERE folder = ?1 AND uid = ?2", params![folder, uid], |r| r.get(0))
                .optional()
                .map_err(db_error)?;
            if let Some(id) = id {
                Self::write_flags(&tx, id, f)?;
            }
        }
        tx.commit().map_err(db_error)
    }

    /// Changes flags of kept messages the way the user just did.
    pub fn change_flags(&self, folder: &str, uids: &[u32], change: impl Fn(&mut Flags)) -> Result<()> {
        let mut db = self.db.lock();
        let tx = db.transaction().map_err(db_error)?;
        for uid in uids {
            let row: Option<(i64, String)> = tx
                .query_row("SELECT id, flags FROM messages WHERE folder = ?1 AND uid = ?2", params![folder, uid], |r| {
                    Ok((r.get(0)?, r.get(1)?))
                })
                .optional()
                .map_err(db_error)?;
            if let Some((id, flags)) = row {
                let mut flags: Flags = serde_json::from_str(&flags).unwrap_or_default();
                change(&mut flags);
                Self::write_flags(&tx, id, &flags)?;
            }
        }
        tx.commit().map_err(db_error)
    }

    /// Forgets messages that left the folder.
    pub fn remove(&self, folder: &str, uids: &[u32]) -> Result<()> {
        if uids.is_empty() {
            return Ok(());
        }
        let mut db = self.db.lock();
        let tx = db.transaction().map_err(db_error)?;
        for chunk in uids.chunks(CHUNK) {
            let marks = vec!["?"; chunk.len()].join(",");
            let mut args: Vec<Value> = vec![Value::Text(folder.to_string())];
            args.extend(chunk.iter().map(|u| Value::Integer(i64::from(*u))));
            tx.execute(
                &format!("DELETE FROM search WHERE rowid IN (SELECT id FROM messages WHERE folder = ? AND uid IN ({marks}))"),
                params_from_iter(args.clone()),
            )
            .map_err(db_error)?;
            tx.execute(&format!("DELETE FROM messages WHERE folder = ? AND uid IN ({marks})"), params_from_iter(args)).map_err(db_error)?;
        }
        tx.commit().map_err(db_error)
    }

    /// UIDs kept for `folder` under `uid_validity`.
    pub fn uids(&self, folder: &str, uid_validity: u32) -> Result<Vec<u32>> {
        let db = self.db.lock();
        if !Self::current(&db, folder, uid_validity)? {
            return Ok(Vec::new());
        }
        let mut stmt = db.prepare("SELECT uid FROM messages WHERE folder = ?1 ORDER BY uid").map_err(db_error)?;
        let rows = stmt.query_map(params![folder], |r| r.get::<_, i64>(0)).map_err(db_error)?;
        rows.map(|r| r.map(|u| u as u32).map_err(db_error)).collect()
    }

    /// Forgets the kept messages of `folder` that are not in `present` (the
    /// server's every UID).
    pub fn retain(&self, folder: &str, uid_validity: u32, present: &[u32]) -> Result<()> {
        let present: HashSet<u32> = present.iter().copied().collect();
        let gone: Vec<u32> = self.uids(folder, uid_validity)?.into_iter().filter(|u| !present.contains(u)).collect();
        self.remove(folder, &gone)
    }

    // ---- bodies ------------------------------------------------------------

    /// The saved message, when there is one; it becomes the most recently used.
    pub fn body(&self, folder: &str, uid_validity: u32, uid: u32) -> Result<Option<Vec<u8>>> {
        let db = self.db.lock();
        if !Self::current(&db, folder, uid_validity)? {
            return Ok(None);
        }
        let row: Option<(i64, Vec<u8>)> = db
            .query_row(
                "SELECT b.id, b.raw FROM bodies b JOIN messages m ON m.id = b.id WHERE m.folder = ?1 AND m.uid = ?2",
                params![folder, uid],
                |r| Ok((r.get(0)?, r.get(1)?)),
            )
            .optional()
            .map_err(db_error)?;
        if let Some((id, _)) = &row {
            db.execute("UPDATE bodies SET used_at = ?2 WHERE id = ?1", params![id, now_ms()]).map_err(db_error)?;
        }
        Ok(row.map(|(_, raw)| raw))
    }

    /// Saves a message as the server sent it, when its summary is kept;
    /// the least recently used bodies go when the limit is passed. Bodies
    /// larger than a quarter of the limit are not saved.
    pub fn put_body(&self, folder: &str, uid_validity: u32, uid: u32, raw: &[u8]) -> Result<()> {
        if raw.len() as u64 > self.max_bytes.load(Ordering::Relaxed) / 4 {
            return Ok(());
        }
        let db = self.db.lock();
        if !Self::current(&db, folder, uid_validity)? {
            return Ok(());
        }
        let id: Option<i64> = db
            .query_row("SELECT id FROM messages WHERE folder = ?1 AND uid = ?2", params![folder, uid], |r| r.get(0))
            .optional()
            .map_err(db_error)?;
        let Some(id) = id else { return Ok(()) };
        db.execute(
            "INSERT INTO bodies (id, raw, size, used_at) VALUES (?1, ?2, ?3, ?4)
             ON CONFLICT (id) DO UPDATE SET used_at = excluded.used_at",
            params![id, raw, raw.len() as i64, now_ms()],
        )
        .map_err(db_error)?;
        self.evict(&db)
    }

    /// Indexes the plain text of a message's body for search.
    pub fn set_text(&self, folder: &str, uid_validity: u32, uid: u32, text: &str) -> Result<()> {
        let db = self.db.lock();
        if !Self::current(&db, folder, uid_validity)? {
            return Ok(());
        }
        let mut end = text.len().min(MAX_TEXT);
        while !text.is_char_boundary(end) {
            end -= 1;
        }
        db.execute(
            "UPDATE search SET body = ?3 WHERE rowid = (SELECT id FROM messages WHERE folder = ?1 AND uid = ?2)",
            params![folder, uid, &text[..end]],
        )
        .map_err(db_error)?;
        Ok(())
    }

    /// Whether the body text of a message is indexed.
    pub fn has_text(&self, folder: &str, uid: u32) -> bool {
        let db = self.db.lock();
        db.query_row(
            "SELECT length(s.body) > 0 FROM search s JOIN messages m ON m.id = s.rowid WHERE m.folder = ?1 AND m.uid = ?2",
            params![folder, uid],
            |r| r.get::<_, bool>(0),
        )
        .unwrap_or(false)
    }

    /// Drops the least recently used bodies until they fit the limit.
    fn evict(&self, db: &Connection) -> Result<()> {
        let max = self.max_bytes.load(Ordering::Relaxed).min(i64::MAX as u64) as i64;
        let total: i64 = db.query_row("SELECT COALESCE(SUM(size), 0) FROM bodies", [], |r| r.get(0)).map_err(db_error)?;
        if total <= max {
            return Ok(());
        }
        let mut excess = total - max;
        let mut doomed: Vec<i64> = Vec::new();
        {
            let mut stmt = db.prepare("SELECT id, size FROM bodies ORDER BY used_at, id").map_err(db_error)?;
            let rows = stmt.query_map([], |r| Ok((r.get::<_, i64>(0)?, r.get::<_, i64>(1)?))).map_err(db_error)?;
            for row in rows {
                if excess <= 0 {
                    break;
                }
                let (id, size) = row.map_err(db_error)?;
                doomed.push(id);
                excess -= size;
            }
        }
        for chunk in doomed.chunks(CHUNK) {
            let marks = vec!["?"; chunk.len()].join(",");
            db.execute(&format!("DELETE FROM bodies WHERE id IN ({marks})"), params_from_iter(chunk.iter())).map_err(db_error)?;
        }
        Ok(())
    }

    // ---- lists and search --------------------------------------------------

    /// UIDs of `folder` matching `filter` in `sort` order, from what is kept;
    /// `None` when the folder is not kept. With the folder's UIDVALIDITY.
    pub fn list(&self, folder: &str, sort: &Sort, filter: &Filter) -> Result<Option<(u32, Vec<u32>)>> {
        let db = self.db.lock();
        let validity: Option<i64> =
            db.query_row("SELECT uid_validity FROM folders WHERE path = ?1", params![folder], |r| r.get(0)).optional().map_err(db_error)?;
        let Some(validity) = validity else { return Ok(None) };
        let mut sql = String::from("SELECT uid FROM messages WHERE folder = ? AND deleted = 0");
        let mut args: Vec<Value> = vec![Value::Text(folder.to_string())];
        filter_sql(filter, &mut sql, &mut args);
        let dir = if sort.descending { "DESC" } else { "ASC" };
        let order = match sort.field {
            SortField::Date => format!("date {dir}, uid {dir}"),
            SortField::Arrival => format!("uid {dir}"),
            SortField::From => format!("sort_from {dir}, date DESC"),
            SortField::To => format!("sort_to {dir}, date DESC"),
            SortField::Subject => format!("sort_subject {dir}, date DESC"),
            SortField::Size => format!("size {dir}, uid {dir}"),
        };
        sql.push_str(&format!(" ORDER BY {order}"));
        let mut stmt = db.prepare(&sql).map_err(db_error)?;
        let rows = stmt.query_map(params_from_iter(args), |r| r.get::<_, i64>(0)).map_err(db_error)?;
        let uids = rows.map(|r| r.map(|u| u as u32).map_err(db_error)).collect::<Result<Vec<u32>>>()?;
        Ok(Some((validity as u32, uids)))
    }

    /// Kept messages matching `filter` in `folders` (all when `None`),
    /// newest first, at most `limit`.
    pub fn search(&self, folders: Option<&[String]>, filter: &Filter, limit: usize) -> Result<Vec<MessageSummary>> {
        let db = self.db.lock();
        let mut sql = String::from("SELECT summary, flags FROM messages WHERE deleted = 0");
        let mut args: Vec<Value> = Vec::new();
        if let Some(folders) = folders {
            if folders.is_empty() {
                return Ok(Vec::new());
            }
            sql.push_str(&format!(" AND folder IN ({})", vec!["?"; folders.len()].join(",")));
            args.extend(folders.iter().map(|f| Value::Text(f.clone())));
        }
        filter_sql(filter, &mut sql, &mut args);
        sql.push_str(" ORDER BY date DESC, id DESC LIMIT ?");
        args.push(Value::Integer(limit as i64));
        let mut stmt = db.prepare(&sql).map_err(db_error)?;
        let rows = stmt.query_map(params_from_iter(args), |r| Ok((r.get::<_, String>(0)?, r.get::<_, String>(1)?))).map_err(db_error)?;
        let mut out = Vec::new();
        for row in rows {
            let (summary, flags) = row.map_err(db_error)?;
            if let Some(s) = decode(&summary, &flags) {
                out.push(s);
            }
        }
        Ok(out)
    }

    // ---- other values ------------------------------------------------------

    pub fn value<T: serde::de::DeserializeOwned>(&self, key: &str) -> Option<T> {
        let db = self.db.lock();
        let text: String = db.query_row("SELECT value FROM kv WHERE key = ?1", params![key], |r| r.get(0)).optional().ok()??;
        serde_json::from_str(&text).ok()
    }

    pub fn set_value<T: Serialize>(&self, key: &str, value: &T) -> Result<()> {
        self.db
            .lock()
            .execute(
                "INSERT INTO kv (key, value) VALUES (?1, ?2) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
                params![key, serde_json::to_string(value)?],
            )
            .map_err(db_error)?;
        Ok(())
    }

    // ---- size and clearing -------------------------------------------------

    /// File size, messages, bodies and their bytes.
    pub fn usage(&self) -> Result<(u64, u64, u64, u64)> {
        let db = self.db.lock();
        let pages: i64 = db.query_row("PRAGMA page_count", [], |r| r.get(0)).map_err(db_error)?;
        let page_size: i64 = db.query_row("PRAGMA page_size", [], |r| r.get(0)).map_err(db_error)?;
        let messages: i64 = db.query_row("SELECT COUNT(*) FROM messages", [], |r| r.get(0)).map_err(db_error)?;
        let (bodies, body_bytes): (i64, i64) =
            db.query_row("SELECT COUNT(*), COALESCE(SUM(size), 0) FROM bodies", [], |r| Ok((r.get(0)?, r.get(1)?))).map_err(db_error)?;
        Ok(((pages * page_size) as u64, messages as u64, bodies as u64, body_bytes as u64))
    }

    /// Empties the cache and shrinks the file (and its journal).
    pub fn clear(&self) -> Result<()> {
        let db = self.db.lock();
        db.execute_batch("DELETE FROM search; DELETE FROM bodies; DELETE FROM messages; DELETE FROM folders; DELETE FROM kv;")
            .map_err(db_error)?;
        db.execute_batch("VACUUM;").map_err(db_error)?;
        // An in-memory database has no journal to truncate.
        let _ = db.query_row("PRAGMA wal_checkpoint(TRUNCATE)", [], |_| Ok(()));
        Ok(())
    }
}

fn decode(summary: &str, flags: &str) -> Option<MessageSummary> {
    let mut s: MessageSummary = serde_json::from_str(summary).ok()?;
    if let Ok(f) = serde_json::from_str(flags) {
        s.flags = f;
    }
    Some(s)
}

/// Keywords as ` a b ` (lowercase), so one is found with `instr`.
fn keywords_column(flags: &Flags) -> String {
    let mut out = String::from(" ");
    for k in &flags.keywords {
        out.push_str(&k.to_lowercase());
        out.push(' ');
    }
    out
}

// ---- search operators in SQL ------------------------------------------------
//
// The filter and the search operators (`model::Query`) become SQL over the
// kept rows: words through the FTS5 index, flags, dates and sizes through
// columns. Differences from the server's search (IMAP SEARCH), which stays
// the truth online:
// - words match whole words and the start of words ("rel" finds "relatório"),
//   not any part of a word, and accents are ignored;
// - the body is searched only in messages opened before (their text is
//   indexed then);
// - `cc:` matches any recipient (To and Cc are indexed together);
// - dates are the message's date in this computer's (or server's) time zone.

/// The FTS columns a text term searches.
fn columns(scope: SearchScope) -> &'static str {
    match scope {
        SearchScope::Headers => "{subject sender recipients} : ",
        SearchScope::From => "{sender} : ",
        SearchScope::To => "{recipients} : ",
        SearchScope::Subject => "{subject} : ",
        SearchScope::Body => "{body} : ",
        SearchScope::Everything => "",
    }
}

/// `id IN (rows whose columns have the words of value, the last one as a prefix)`.
fn text_sql(cols: &str, value: &str, sql: &mut String, args: &mut Vec<Value>) {
    // Without a letter or digit there are no words: like the server's
    // substring search of punctuation, it does not narrow anything here.
    if !value.chars().any(char::is_alphanumeric) {
        sql.push('1');
        return;
    }
    sql.push_str("id IN (SELECT rowid FROM search WHERE search MATCH ?)");
    args.push(Value::Text(format!("{cols}\"{}\"*", value.replace('"', "\"\""))));
}

/// Start of a `YYYY-MM-DD` day in local time, in milliseconds.
fn day_start(date: &str, add_days: u64) -> Option<i64> {
    let d = NaiveDate::parse_from_str(date.trim(), "%Y-%m-%d").ok()?.checked_add_days(Days::new(add_days))?;
    let start = d.and_hms_opt(0, 0, 0)?;
    chrono::Local.from_local_datetime(&start).earliest().map(|t| t.timestamp_millis())
}

fn filter_sql(filter: &Filter, sql: &mut String, args: &mut Vec<Value>) {
    let text = filter.text.trim();
    if !text.is_empty() {
        sql.push_str(" AND ");
        text_sql(columns(filter.scope), text, sql, args);
    }
    for (on, clause) in [
        (filter.unread, "seen = 0"),
        (filter.flagged, "flagged = 1"),
        (filter.answered, "answered = 1"),
        (filter.unanswered, "answered = 0"),
    ] {
        if on {
            sql.push_str(" AND ");
            sql.push_str(clause);
        }
    }
    if let Some(t) = filter.since.as_deref().and_then(|d| day_start(d, 0)) {
        sql.push_str(" AND date >= ?");
        args.push(Value::Integer(t));
    }
    if let Some(t) = filter.before.as_deref().and_then(|d| day_start(d, 1)) {
        sql.push_str(" AND date < ?");
        args.push(Value::Integer(t));
    }
    if let Some(n) = filter.larger {
        sql.push_str(" AND size > ?");
        args.push(Value::Integer(i64::from(n)));
    }
    if let Some(q) = &filter.query {
        sql.push_str(" AND ");
        query_sql(q, filter.scope, sql, args);
    }
}

fn query_sql(q: &Query, scope: SearchScope, sql: &mut String, args: &mut Vec<Value>) {
    let join = |terms: &[Query], op: &str, empty: &str, sql: &mut String, args: &mut Vec<Value>| {
        if terms.is_empty() {
            sql.push_str(empty);
            return;
        }
        sql.push('(');
        for (i, t) in terms.iter().enumerate() {
            if i > 0 {
                sql.push_str(op);
            }
            query_sql(t, scope, sql, args);
        }
        sql.push(')');
    };
    match q {
        Query::And { terms } => join(terms, " AND ", "1", sql, args),
        // An empty OR matches nothing, as on the server.
        Query::Or { terms } => join(terms, " OR ", "0", sql, args),
        Query::Not { term } => {
            sql.push_str("NOT (");
            query_sql(term, scope, sql, args);
            sql.push(')');
        }
        Query::Text { value } => text_sql(columns(scope), value, sql, args),
        Query::From { value } => text_sql(columns(SearchScope::From), value, sql, args),
        Query::To { value } | Query::Cc { value } => text_sql(columns(SearchScope::To), value, sql, args),
        Query::Subject { value } => text_sql(columns(SearchScope::Subject), value, sql, args),
        Query::Body { value } => text_sql(columns(SearchScope::Body), value, sql, args),
        Query::HasAttachment => sql.push_str("has_files = 1"),
        Query::Unread => sql.push_str("seen = 0"),
        Query::Read => sql.push_str("seen = 1"),
        Query::Flagged => sql.push_str("flagged = 1"),
        Query::Unflagged => sql.push_str("flagged = 0"),
        Query::Answered => sql.push_str("answered = 1"),
        Query::Unanswered => sql.push_str("answered = 0"),
        Query::Before { date } => match day_start(date, 0) {
            Some(t) => {
                sql.push_str("date < ?");
                args.push(Value::Integer(t));
            }
            None => sql.push('0'),
        },
        Query::After { date } => match day_start(date, 0) {
            Some(t) => {
                sql.push_str("date >= ?");
                args.push(Value::Integer(t));
            }
            None => sql.push('0'),
        },
        Query::On { date } => match (day_start(date, 0), day_start(date, 1)) {
            (Some(a), Some(b)) => {
                sql.push_str("(date >= ? AND date < ?)");
                args.push(Value::Integer(a));
                args.push(Value::Integer(b));
            }
            _ => sql.push('0'),
        },
        Query::Larger { bytes } => {
            sql.push_str("size > ?");
            args.push(Value::Integer((*bytes).min(i64::MAX as u64) as i64));
        }
        Query::Smaller { bytes } => {
            sql.push_str("size < ?");
            args.push(Value::Integer((*bytes).min(i64::MAX as u64) as i64));
        }
        Query::Keyword { value } => {
            sql.push_str("instr(keywords, ?) > 0");
            args.push(Value::Text(format!(" {} ", value.to_lowercase())));
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::model::{Address, Priority};

    fn summary(uid: u32, subject: &str, from: (&str, &str), date: i64) -> MessageSummary {
        MessageSummary {
            uid,
            folder: "INBOX".into(),
            message_id: Some(format!("m{uid}@x")),
            subject: subject.into(),
            from: vec![Address::new(Some(from.0.into()), from.1)],
            to: vec![Address::new(Some("Alice".into()), "alice@lowmail.test")],
            cc: Vec::new(),
            date,
            size: 1000 * uid,
            flags: Flags::default(),
            has_attachments: false,
            priority: Priority::Normal,
            in_reply_to: None,
            references: Vec::new(),
            list_unsubscribe: false,
            snooze: None,
        }
    }

    fn day(d: &str) -> i64 {
        day_start(d, 0).unwrap() + 12 * 3600 * 1000
    }

    fn seeded() -> MailCache {
        let c = MailCache::open(None, 100).unwrap();
        let mut a = summary(1, "Relatório mensal de vendas", ("Ana Souza", "ana@empresa.com.br"), day("2026-01-05"));
        a.has_attachments = true;
        let mut b = summary(2, "Re: almoço sexta", ("Bruno", "bruno@example.org"), day("2026-02-10"));
        b.flags.seen = true;
        b.flags.keywords = vec!["$label_work".into()];
        let mut c3 = summary(3, "Fatura de março", ("Banco", "faturas@banco.com"), day("2026-03-01"));
        c3.flags.flagged = true;
        c.put_summaries("INBOX", 7, &[a, b, c3]).unwrap();
        c
    }

    fn uids(c: &MailCache, filter: &Filter) -> Vec<u32> {
        c.list("INBOX", &Sort::default(), filter).unwrap().unwrap().1
    }

    fn q(query: Query) -> Filter {
        Filter { query: Some(query), ..Default::default() }
    }

    fn text(v: &str) -> Query {
        Query::Text { value: v.into() }
    }

    #[test]
    fn summaries_follow_uidvalidity() {
        let c = seeded();
        assert_eq!(c.folder_state("INBOX").unwrap(), Some(FolderState { uid_validity: 7, modseq: 0 }));
        assert_eq!(c.summaries("INBOX", 7, &[1, 2, 9]).unwrap().len(), 2);
        assert!(c.summaries("INBOX", 8, &[1]).unwrap().is_empty(), "another UIDVALIDITY knows nothing");
        c.set_modseq("INBOX", 7, 42).unwrap();
        assert_eq!(c.folder_state("INBOX").unwrap().unwrap().modseq, 42);

        // Flags change; the rest of a kept summary does not.
        let mut flags = Flags { seen: true, ..Default::default() };
        c.set_flags("INBOX", 7, &[(1, flags.clone())]).unwrap();
        assert!(c.summaries("INBOX", 7, &[1]).unwrap()[&1].flags.seen);
        c.change_flags("INBOX", &[1], |f| f.flagged = true).unwrap();
        flags.flagged = true;
        let s = &c.summaries("INBOX", 7, &[1]).unwrap()[&1];
        assert!(s.flags.seen && s.flags.flagged);
        assert_eq!(s.subject, "Relatório mensal de vendas");

        // Removed and retained.
        c.retain("INBOX", 7, &[1, 3]).unwrap();
        assert_eq!(c.uids("INBOX", 7).unwrap(), vec![1, 3]);
        c.remove("INBOX", &[3]).unwrap();
        assert_eq!(c.uids("INBOX", 7).unwrap(), vec![1]);
        assert!(uids(&c, &q(text("fatura"))).is_empty(), "the index forgets removed messages");

        // A new UIDVALIDITY starts the folder over.
        c.put_summaries("INBOX", 8, &[summary(5, "Novo", ("X", "x@x.com"), day("2026-04-01"))]).unwrap();
        assert_eq!(c.uids("INBOX", 8).unwrap(), vec![5]);
        assert_eq!(c.folder_state("INBOX").unwrap(), Some(FolderState { uid_validity: 8, modseq: 0 }));
        assert!(uids(&c, &q(text("relatório"))).is_empty());
        c.reset_folder("INBOX", 9).unwrap();
        assert!(c.uids("INBOX", 9).unwrap().is_empty());
        c.forget_folders(&["INBOX".into()]).unwrap();
        assert!(c.list("INBOX", &Sort::default(), &Filter::default()).unwrap().is_none());
    }

    #[test]
    fn lists_sort_and_filter() {
        let c = seeded();
        assert_eq!(uids(&c, &Filter::default()), vec![3, 2, 1], "newest first");
        assert_eq!(
            c.list("INBOX", &Sort { field: SortField::Size, descending: false }, &Filter::default()).unwrap().unwrap().1,
            vec![1, 2, 3]
        );
        assert_eq!(
            c.list("INBOX", &Sort { field: SortField::From, descending: false }, &Filter::default()).unwrap().unwrap().1,
            vec![1, 3, 2]
        );
        assert_eq!(uids(&c, &Filter { unread: true, ..Default::default() }), vec![3, 1]);
        assert_eq!(uids(&c, &Filter { flagged: true, ..Default::default() }), vec![3]);
        assert_eq!(uids(&c, &Filter { since: Some("2026-02-10".into()), ..Default::default() }), vec![3, 2]);
        assert_eq!(uids(&c, &Filter { before: Some("2026-02-10".into()), ..Default::default() }), vec![2, 1], "inclusive");
        assert_eq!(uids(&c, &Filter { larger: Some(1500), ..Default::default() }), vec![3, 2]);
        assert!(c.list("Sent", &Sort::default(), &Filter::default()).unwrap().is_none());
    }

    #[test]
    fn full_text_queries() {
        let c = seeded();
        // Words, prefixes, accents and case.
        assert_eq!(uids(&c, &q(text("relat"))), vec![1]);
        assert_eq!(uids(&c, &q(text("MARCO"))), vec![3], "accents are ignored");
        assert_eq!(uids(&c, &q(text("ana@empresa.com.br"))), vec![1], "an address");
        assert_eq!(uids(&c, &Filter { text: "souza".into(), ..Default::default() }), vec![1], "sender names");
        assert!(uids(&c, &q(text("inexistente"))).is_empty());
        // Scopes and operators.
        assert_eq!(uids(&c, &q(Query::From { value: "bruno".into() })), vec![2]);
        assert!(uids(&c, &q(Query::Subject { value: "bruno".into() })).is_empty());
        assert_eq!(uids(&c, &q(Query::To { value: "alice".into() })), vec![3, 2, 1]);
        let either = Query::Or { terms: vec![text("fatura"), text("almoço")] };
        assert_eq!(uids(&c, &q(either)), vec![3, 2]);
        let not = Query::And { terms: vec![Query::To { value: "alice".into() }, Query::Not { term: Box::new(Query::Read) }] };
        assert_eq!(uids(&c, &q(not)), vec![3, 1]);
        assert_eq!(uids(&c, &q(Query::HasAttachment)), vec![1]);
        assert_eq!(uids(&c, &q(Query::Keyword { value: "$label_work".into() })), vec![2]);
        assert_eq!(uids(&c, &q(Query::On { date: "2026-02-10".into() })), vec![2]);
        assert_eq!(uids(&c, &q(Query::After { date: "2026-02-11".into() })), vec![3]);
        assert_eq!(uids(&c, &q(Query::Smaller { bytes: 2500 })), vec![2, 1]);
        assert_eq!(uids(&c, &q(text("\"quoted"))), Vec::<u32>::new(), "quotes cannot break the query");
        assert_eq!(uids(&c, &q(text("@"))), vec![3, 2, 1], "no words: nothing to narrow");
        // The body only once its text is indexed.
        assert!(uids(&c, &q(Query::Body { value: "planilha".into() })).is_empty());
        c.set_text("INBOX", 7, 1, "Segue a planilha com os números.").unwrap();
        assert!(c.has_text("INBOX", 1));
        assert_eq!(uids(&c, &q(Query::Body { value: "planilha".into() })), vec![1]);
        assert_eq!(uids(&c, &Filter { text: "planilha".into(), scope: SearchScope::Everything, ..Default::default() }), vec![1]);
        assert!(uids(&c, &Filter { text: "planilha".into(), scope: SearchScope::Headers, ..Default::default() }).is_empty());
        // Every folder, newest first.
        c.put_summaries("Archive", 3, &[summary(9, "Fatura antiga", ("Banco", "faturas@banco.com"), day("2025-01-01"))]).unwrap();
        let found = c.search(None, &q(text("fatura")), 10).unwrap();
        assert_eq!(found.iter().map(|m| m.uid).collect::<Vec<_>>(), vec![3, 9]);
        assert_eq!(c.search(Some(&["Archive".into()]), &q(text("fatura")), 10).unwrap().len(), 1);
        assert_eq!(c.search(None, &q(text("fatura")), 1).unwrap().len(), 1);
    }

    #[test]
    fn bodies_are_evicted_least_recently_used_first() {
        // 1 MB: bodies of 200 KB, at most a quarter of the limit each.
        let c = MailCache::open(None, 1).unwrap();
        let items: Vec<MessageSummary> = (1..=8).map(|u| summary(u, "x", ("A", "a@a.com"), day("2026-01-01") + i64::from(u))).collect();
        c.put_summaries("INBOX", 1, &items).unwrap();
        let body = vec![b'x'; 200 * 1024];
        for uid in 1..=4 {
            c.put_body("INBOX", 1, uid, &body).unwrap();
            std::thread::sleep(std::time::Duration::from_millis(3));
        }
        // Reading 1 makes it the most recently used.
        assert!(c.body("INBOX", 1, 1).unwrap().is_some());
        std::thread::sleep(std::time::Duration::from_millis(3));
        for uid in 5..=6 {
            c.put_body("INBOX", 1, uid, &body).unwrap();
            std::thread::sleep(std::time::Duration::from_millis(3));
        }
        // Six bodies pass the limit: the least recently used one goes (2).
        let kept: Vec<u32> = (1..=6).filter(|&u| c.body("INBOX", 1, u).unwrap().is_some()).collect();
        assert_eq!(kept, vec![1, 3, 4, 5, 6]);
        let (_, messages, bodies, bytes) = c.usage().unwrap();
        assert_eq!((messages, bodies), (8, 5));
        assert!(bytes <= 1024 * 1024);
        // Too large for the limit: not kept. Unknown message: not kept.
        c.put_body("INBOX", 1, 7, &vec![b'y'; 300 * 1024]).unwrap();
        c.put_body("INBOX", 1, 99, b"tiny").unwrap();
        assert!(c.body("INBOX", 1, 7).unwrap().is_none() && c.body("INBOX", 1, 99).unwrap().is_none());
        // A smaller limit evicts at once; removing a message drops its body.
        c.set_max_mb(0);
        assert_eq!(c.usage().unwrap().2, 0);
        c.set_max_mb(1);
        c.put_body("INBOX", 1, 8, b"hello").unwrap();
        c.remove("INBOX", &[8]).unwrap();
        assert_eq!(c.usage().unwrap().2, 0);
        // Clearing empties everything.
        c.set_value("folders", &vec!["INBOX"]).unwrap();
        c.clear().unwrap();
        assert_eq!(c.usage().unwrap().1, 0);
        assert!(c.value::<Vec<String>>("folders").is_none());
    }

    #[test]
    fn files_per_owner() {
        let dir = std::env::temp_dir().join(format!("lowmail-cache-test-{}", uuid::Uuid::new_v4()));
        let a = file_for(&dir, "Ana@Example.com");
        let b = file_for(&dir, "../../etc/passwd");
        assert!(a.file_name().unwrap().to_string_lossy().starts_with("ana@example.com-"));
        assert_eq!(b.parent(), Some(dir.as_path()), "names never leave the folder");
        assert_ne!(file_for(&dir, "a/b"), file_for(&dir, "a_b"));
        {
            let c = MailCache::open(Some(&a), 10).unwrap();
            c.put_summaries("INBOX", 1, &[summary(1, "kept", ("A", "a@a.com"), 1)]).unwrap();
        }
        // Reopened: still there.
        assert_eq!(MailCache::open(Some(&a), 10).unwrap().uids("INBOX", 1).unwrap(), vec![1]);
        // A damaged file starts again.
        std::fs::write(&b, b"not a database").unwrap();
        assert!(MailCache::open(Some(&b), 10).unwrap().uids("INBOX", 1).unwrap().is_empty());
        remove_files(&dir, "Ana@Example.com");
        assert!(!a.exists());
        let _ = std::fs::remove_dir_all(&dir);
    }
}

//! Local data in SQLite: preferences, identities and contacts per owner (an
//! e-mail address on the web server, an account id on the desktop), and the
//! desktop's account list. Passwords are never stored here.

use std::path::Path;

use parking_lot::Mutex;
use rusqlite::{Connection, OptionalExtension, params};

use crate::error::{Error, Result};
use crate::model::{AccountConfig, Address, Contact, Draft, Identity, Label, SavedSearch};

// Follow-up reminders (unified-followup).
mod followups;
// CalDAV and CardDAV (dav).
mod dav;
pub use dav::{CardRow, CollectionRow, EventRow};
// OpenPGP keys (pgp).
mod pgp;
pub use pgp::{PublicKeyRecord, SecretKeyRecord};

pub struct Store {
    db: Mutex<Connection>,
}

/// The kv key of the saved searches (next to `settings`).
const SAVED_SEARCHES: &str = "savedSearches";
const MAX_SAVED_SEARCHES: usize = 100;

const SCHEMA: &str = r#"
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
"#;

/// The kv key of the label definitions (next to `settings`).
const LABELS: &str = "labels";

/// A message scheduled to be sent, as stored. The files' bytes are kept
/// apart (`scheduled_files`), in the order of `draft.attachments`.
#[derive(Debug, Clone)]
pub struct ScheduledRecord {
    pub id: String,
    pub send_at: i64,
    /// After a failure that may pass (the server could not be reached), the
    /// next try; 0 otherwise.
    pub retry_at: i64,
    pub attempts: u32,
    pub state: ScheduledState,
    pub save_copy: bool,
    pub draft: Draft,
    pub error: Option<Error>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ScheduledState {
    Waiting,
    /// Claimed by a client that is sending it now.
    Sending,
    Failed,
}

impl ScheduledState {
    fn as_str(self) -> &'static str {
        match self {
            ScheduledState::Waiting => "waiting",
            ScheduledState::Sending => "sending",
            ScheduledState::Failed => "failed",
        }
    }

    fn parse(s: &str) -> ScheduledState {
        match s {
            "waiting" => ScheduledState::Waiting,
            "sending" => ScheduledState::Sending,
            _ => ScheduledState::Failed,
        }
    }
}

/// A snoozed message, as stored.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SnoozeRecord {
    pub id: String,
    pub message_id: Option<String>,
    /// Where the message is: the Snoozed folder, or its folder once back.
    pub folder: String,
    pub uid: u32,
    /// Where it goes back to.
    pub origin: String,
    pub wake_at: i64,
    pub state: SnoozeState,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SnoozeState {
    Snoozed,
    /// Claimed by a client that is moving it back now.
    Waking,
    /// Back in its folder, shown on top until read.
    Back,
}

impl SnoozeState {
    fn as_str(self) -> &'static str {
        match self {
            SnoozeState::Snoozed => "snoozed",
            SnoozeState::Waking => "waking",
            SnoozeState::Back => "back",
        }
    }

    fn parse(s: &str) -> SnoozeState {
        match s {
            "waking" => SnoozeState::Waking,
            "back" => SnoozeState::Back,
            _ => SnoozeState::Snoozed,
        }
    }
}

/// A claim older than this belongs to a client that stopped half-way.
pub const STALE_CLAIM_MS: i64 = 15 * 60 * 1000;

/// A `scheduled` row as read: id, send_at, retry_at, attempts, state,
/// save_copy, draft JSON, error JSON.
type ScheduledRow = (String, i64, i64, i64, String, bool, String, Option<String>);

impl Store {
    pub fn open(path: &Path) -> Result<Store> {
        if let Some(dir) = path.parent() {
            std::fs::create_dir_all(dir).map_err(|e| Error::internal("Could not create the data folder.").with_detail(e.to_string()))?;
        }
        let db = Connection::open(path)?;
        Self::init(db)
    }

    pub fn memory() -> Result<Store> {
        Self::init(Connection::open_in_memory()?)
    }

    fn init(db: Connection) -> Result<Store> {
        db.pragma_update(None, "journal_mode", "WAL")?;
        db.pragma_update(None, "foreign_keys", "ON")?;
        db.busy_timeout(std::time::Duration::from_secs(5))?;
        db.execute_batch(SCHEMA)?;
        db.execute_batch(followups::SCHEMA)?;
        db.execute_batch(dav::SCHEMA)?;
        db.execute_batch(pgp::SCHEMA)?;
        Ok(Store { db: Mutex::new(db) })
    }

    // ---- key/value ---------------------------------------------------------

    pub fn get_value(&self, owner: &str, key: &str) -> Result<Option<serde_json::Value>> {
        let db = self.db.lock();
        let text: Option<String> =
            db.query_row("SELECT value FROM kv WHERE owner = ?1 AND key = ?2", params![owner, key], |r| r.get(0)).optional()?;
        Ok(text.and_then(|t| serde_json::from_str(&t).ok()))
    }

    pub fn set_value(&self, owner: &str, key: &str, value: &serde_json::Value) -> Result<()> {
        self.db.lock().execute(
            "INSERT INTO kv (owner, key, value) VALUES (?1, ?2, ?3)
             ON CONFLICT (owner, key) DO UPDATE SET value = excluded.value",
            params![owner, key, value.to_string()],
        )?;
        Ok(())
    }

    /// Reads, changes and writes one value under a single lock, so two
    /// changes at the same time do not lose one another.
    pub(crate) fn update_value<T, R>(&self, owner: &str, key: &str, change: impl FnOnce(&mut T) -> Result<R>) -> Result<R>
    where
        T: serde::de::DeserializeOwned + serde::Serialize + Default,
    {
        let db = self.db.lock();
        let text: Option<String> =
            db.query_row("SELECT value FROM kv WHERE owner = ?1 AND key = ?2", params![owner, key], |r| r.get(0)).optional()?;
        let mut value: T = text.and_then(|t| serde_json::from_str(&t).ok()).unwrap_or_default();
        let out = change(&mut value)?;
        db.execute(
            "INSERT INTO kv (owner, key, value) VALUES (?1, ?2, ?3)
             ON CONFLICT (owner, key) DO UPDATE SET value = excluded.value",
            params![owner, key, serde_json::to_string(&value)?],
        )?;
        Ok(out)
    }

    // ---- saved searches ----------------------------------------------------

    pub fn saved_searches(&self, owner: &str) -> Result<Vec<SavedSearch>> {
        Ok(self.get_value(owner, SAVED_SEARCHES)?.and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default())
    }

    /// Adds a saved search, or replaces the one with the same id (rename).
    pub fn save_search(&self, owner: &str, mut search: SavedSearch) -> Result<SavedSearch> {
        search.name = search.name.trim().to_string();
        search.query = search.query.trim().to_string();
        if search.name.is_empty() {
            return Err(Error::invalid("Give the search a name."));
        }
        if search.name.chars().count() > 100 {
            return Err(Error::invalid("The name is too long."));
        }
        if search.query.is_empty() {
            return Err(Error::invalid("The search is empty."));
        }
        if search.query.len() > 2000 {
            return Err(Error::invalid("The search is too long."));
        }
        self.update_value(owner, SAVED_SEARCHES, |list: &mut Vec<SavedSearch>| {
            let name = search.name.to_lowercase();
            if list.iter().any(|s| s.id != search.id && s.name.to_lowercase() == name) {
                return Err(Error::invalid("A saved search with this name already exists."));
            }
            match list.iter_mut().find(|s| !search.id.is_empty() && s.id == search.id) {
                Some(existing) => *existing = search.clone(),
                None => {
                    if list.len() >= MAX_SAVED_SEARCHES {
                        return Err(Error::invalid(format!("Keep at most {MAX_SAVED_SEARCHES} saved searches.")));
                    }
                    search.id = uuid::Uuid::new_v4().to_string();
                    list.push(search.clone());
                }
            }
            Ok(search)
        })
    }

    pub fn delete_search(&self, owner: &str, id: &str) -> Result<()> {
        self.update_value(owner, SAVED_SEARCHES, |list: &mut Vec<SavedSearch>| {
            list.retain(|s| s.id != id);
            Ok(())
        })
    }

    // ---- identities --------------------------------------------------------

    pub fn identities(&self, owner: &str) -> Result<Vec<Identity>> {
        let db = self.db.lock();
        let mut stmt = db.prepare("SELECT data FROM identities WHERE owner = ?1 ORDER BY position, rowid")?;
        let rows = stmt.query_map(params![owner], |r| r.get::<_, String>(0))?;
        let mut out = Vec::new();
        for row in rows {
            if let Ok(identity) = serde_json::from_str::<Identity>(&row?) {
                out.push(identity);
            }
        }
        Ok(out)
    }

    /// Identities of `owner`, creating the default one from the account
    /// address on first use.
    pub fn identities_or_default(&self, owner: &str, email: &str, name: &str) -> Result<Vec<Identity>> {
        let list = self.identities(owner)?;
        if !list.is_empty() {
            return Ok(list);
        }
        let identity = Identity {
            id: uuid::Uuid::new_v4().to_string(),
            name: name.to_string(),
            email: email.to_string(),
            reply_to: None,
            bcc: None,
            signature: String::new(),
            is_default: true,
        };
        self.save_identity(owner, identity)?;
        self.identities(owner)
    }

    pub fn save_identity(&self, owner: &str, mut identity: Identity) -> Result<Identity> {
        identity.email = identity.email.trim().to_string();
        crate::compose::validate_address(&identity.email)?;
        if identity.id.is_empty() {
            identity.id = uuid::Uuid::new_v4().to_string();
        }
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        let count: i64 = tx.query_row("SELECT COUNT(*) FROM identities WHERE owner = ?1", params![owner], |r| r.get(0))?;
        if count == 0 {
            identity.is_default = true;
        }
        if identity.is_default {
            // Only one default: clear the flag on the others.
            let mut stmt = tx.prepare("SELECT id, data FROM identities WHERE owner = ?1 AND id != ?2")?;
            let others: Vec<(String, String)> =
                stmt.query_map(params![owner, identity.id], |r| Ok((r.get(0)?, r.get(1)?)))?.filter_map(|r| r.ok()).collect();
            drop(stmt);
            for (id, data) in others {
                if let Ok(mut other) = serde_json::from_str::<Identity>(&data)
                    && other.is_default
                {
                    other.is_default = false;
                    tx.execute(
                        "UPDATE identities SET data = ?3 WHERE owner = ?1 AND id = ?2",
                        params![owner, id, serde_json::to_string(&other)?],
                    )?;
                }
            }
        }
        tx.execute(
            "INSERT INTO identities (owner, id, position, data) VALUES (?1, ?2, ?3, ?4)
             ON CONFLICT (owner, id) DO UPDATE SET data = excluded.data",
            params![owner, identity.id, count, serde_json::to_string(&identity)?],
        )?;
        tx.commit()?;
        Ok(identity)
    }

    pub fn delete_identity(&self, owner: &str, id: &str) -> Result<()> {
        let list = self.identities(owner)?;
        if list.len() <= 1 {
            return Err(Error::invalid("Keep at least one identity."));
        }
        let was_default = list.iter().any(|i| i.id == id && i.is_default);
        self.db.lock().execute("DELETE FROM identities WHERE owner = ?1 AND id = ?2", params![owner, id])?;
        if was_default && let Some(mut first) = self.identities(owner)?.into_iter().next() {
            first.is_default = true;
            self.save_identity(owner, first)?;
        }
        Ok(())
    }

    // ---- contacts ----------------------------------------------------------

    fn row_to_contact(data: String, collected: bool, updated_at: i64, id: String) -> Option<Contact> {
        let mut c: Contact = serde_json::from_str(&data).ok()?;
        c.id = id;
        c.collected = collected;
        c.updated_at = updated_at;
        Some(c)
    }

    pub fn contacts(&self, owner: &str, query: &str, include_collected: bool, limit: usize) -> Result<Vec<Contact>> {
        let db = self.db.lock();
        let like = format!("%{}%", query.trim().to_lowercase().replace('%', "\\%").replace('_', "\\_"));
        let mut stmt = db.prepare(
            "SELECT id, data, collected, updated_at FROM contacts
             WHERE owner = ?1 AND (?2 = 1 OR collected = 0)
               AND (lower(name) LIKE ?3 ESCAPE '\\' OR lower(emails) LIKE ?3 ESCAPE '\\')
             ORDER BY collected, lower(name), lower(emails) LIMIT ?4",
        )?;
        let rows = stmt.query_map(params![owner, include_collected as i64, like, limit as i64], |r| {
            Ok((r.get::<_, String>(0)?, r.get::<_, String>(1)?, r.get::<_, i64>(2)? != 0, r.get::<_, i64>(3)?))
        })?;
        Ok(rows.filter_map(|r| r.ok()).filter_map(|(id, data, col, at)| Self::row_to_contact(data, col, at, id)).collect())
    }

    /// Recipients for the address field: saved contacts first, then
    /// addresses collected from sent mail, most used first.
    pub fn suggest(&self, owner: &str, query: &str, limit: usize) -> Result<Vec<Address>> {
        let db = self.db.lock();
        let q = query.trim().to_lowercase();
        if q.is_empty() {
            return Ok(Vec::new());
        }
        let like = format!("%{}%", q.replace('%', "\\%").replace('_', "\\_"));
        let mut stmt = db.prepare(
            "SELECT data FROM contacts WHERE owner = ?1
               AND (lower(name) LIKE ?2 ESCAPE '\\' OR lower(emails) LIKE ?2 ESCAPE '\\')
             ORDER BY collected, uses DESC, lower(name) LIMIT ?3",
        )?;
        let rows = stmt.query_map(params![owner, like, (limit * 2) as i64], |r| r.get::<_, String>(0))?;
        let mut out: Vec<Address> = Vec::new();
        for data in rows.filter_map(|r| r.ok()) {
            let Ok(c) = serde_json::from_str::<Contact>(&data) else { continue };
            let name_match = c.name.to_lowercase().contains(&q);
            for email in &c.emails {
                if (name_match || email.to_lowercase().contains(&q)) && !out.iter().any(|a| a.email.eq_ignore_ascii_case(email)) {
                    out.push(Address::new(Some(c.name.clone()), email.clone()));
                }
            }
            if out.len() >= limit {
                break;
            }
        }
        out.truncate(limit);
        Ok(out)
    }

    pub fn contact(&self, owner: &str, id: &str) -> Result<Contact> {
        let db = self.db.lock();
        let (data, collected, at): (String, bool, i64) =
            db.query_row("SELECT data, collected, updated_at FROM contacts WHERE owner = ?1 AND id = ?2", params![owner, id], |r| {
                Ok((r.get(0)?, r.get::<_, i64>(1)? != 0, r.get(2)?))
            })?;
        Self::row_to_contact(data, collected, at, id.to_string()).ok_or_else(|| Error::not_found("Contact not found."))
    }

    pub fn save_contact(&self, owner: &str, mut contact: Contact) -> Result<Contact> {
        contact.emails = contact.emails.iter().map(|e| e.trim().to_string()).filter(|e| !e.is_empty()).collect();
        contact.phones = contact.phones.iter().map(|e| e.trim().to_string()).filter(|e| !e.is_empty()).collect();
        contact.name = contact.name.trim().to_string();
        for e in &contact.emails {
            crate::compose::validate_address(e)?;
        }
        if contact.name.is_empty() && contact.emails.is_empty() {
            return Err(Error::invalid("Enter a name or an e-mail address."));
        }
        if contact.id.is_empty() {
            contact.id = uuid::Uuid::new_v4().to_string();
        }
        contact.updated_at = chrono::Utc::now().timestamp_millis();
        let emails = contact.emails.join(" ").to_lowercase();
        let db = self.db.lock();
        // Saving a contact replaces the collected entries for its addresses.
        for e in &contact.emails {
            db.execute(
                "DELETE FROM contacts WHERE owner = ?1 AND collected = 1 AND lower(emails) = ?2 AND id != ?3",
                params![owner, e.to_lowercase(), contact.id],
            )?;
        }
        db.execute(
            "INSERT INTO contacts (owner, id, name, emails, collected, uses, updated_at, data)
             VALUES (?1, ?2, ?3, ?4, ?5, 0, ?6, ?7)
             ON CONFLICT (owner, id) DO UPDATE SET name = excluded.name, emails = excluded.emails,
               collected = excluded.collected, updated_at = excluded.updated_at, data = excluded.data",
            params![
                owner,
                contact.id,
                contact.name,
                emails,
                contact.collected as i64,
                contact.updated_at,
                serde_json::to_string(&contact)?
            ],
        )?;
        Ok(contact)
    }

    pub fn delete_contacts(&self, owner: &str, ids: &[String]) -> Result<()> {
        let db = self.db.lock();
        for id in ids {
            db.execute("DELETE FROM contacts WHERE owner = ?1 AND id = ?2", params![owner, id])?;
        }
        Ok(())
    }

    /// The domains of every contact, saved or collected from sent mail
    /// (the people the user writes to), lowercase and without repeats.
    pub fn contact_domains(&self, owner: &str) -> Result<Vec<String>> {
        let db = self.db.lock();
        let mut stmt = db.prepare("SELECT emails FROM contacts WHERE owner = ?1")?;
        let rows = stmt.query_map(params![owner], |r| r.get::<_, String>(0))?;
        let mut domains: Vec<String> = rows
            .filter_map(|r| r.ok())
            .flat_map(|emails| emails.split_whitespace().filter_map(crate::trust::domain_of).collect::<Vec<_>>())
            .collect();
        domains.sort();
        domains.dedup();
        Ok(domains)
    }

    /// Remembers recipients of sent mail for address suggestions.
    pub fn collect(&self, owner: &str, addresses: &[Address]) -> Result<()> {
        let db = self.db.lock();
        for a in addresses {
            let email = a.email.trim().to_lowercase();
            if email.is_empty() {
                continue;
            }
            let existing: Option<(String, i64)> = db
                .query_row(
                    "SELECT id, collected FROM contacts WHERE owner = ?1 AND (' ' || lower(emails) || ' ') LIKE ?2",
                    params![owner, format!("% {email} %")],
                    |r| Ok((r.get(0)?, r.get(1)?)),
                )
                .optional()?;
            match existing {
                Some((id, _)) => {
                    db.execute("UPDATE contacts SET uses = uses + 1 WHERE owner = ?1 AND id = ?2", params![owner, id])?;
                }
                None => {
                    let contact = Contact {
                        id: uuid::Uuid::new_v4().to_string(),
                        name: a.name.clone().unwrap_or_default(),
                        emails: vec![a.email.trim().to_string()],
                        collected: true,
                        updated_at: chrono::Utc::now().timestamp_millis(),
                        ..Default::default()
                    };
                    db.execute(
                        "INSERT INTO contacts (owner, id, name, emails, collected, uses, updated_at, data)
                         VALUES (?1, ?2, ?3, ?4, 1, 1, ?5, ?6)",
                        params![owner, contact.id, contact.name, email, contact.updated_at, serde_json::to_string(&contact)?],
                    )?;
                }
            }
        }
        Ok(())
    }

    pub fn contact_groups(&self, owner: &str) -> Result<Vec<String>> {
        let mut groups: Vec<String> = self.contacts(owner, "", false, 100_000)?.into_iter().flat_map(|c| c.groups).collect();
        groups.sort_by_key(|g| g.to_lowercase());
        groups.dedup();
        Ok(groups)
    }

    // ---- mailing lists left ------------------------------------------------

    /// Remembers that the user unsubscribed from `list` (see
    /// `unsubscribe::list_key`); returns when, in milliseconds.
    pub fn mark_unsubscribed(&self, owner: &str, list: &str, method: &str) -> Result<i64> {
        let at = chrono::Utc::now().timestamp_millis();
        self.db.lock().execute(
            "INSERT INTO unsubscribed (owner, list, method, at) VALUES (?1, ?2, ?3, ?4)
             ON CONFLICT (owner, list) DO UPDATE SET method = excluded.method, at = excluded.at",
            params![owner, list, method, at],
        )?;
        Ok(at)
    }

    /// When the user unsubscribed from `list`, if they did.
    pub fn unsubscribed_at(&self, owner: &str, list: &str) -> Result<Option<i64>> {
        let db = self.db.lock();
        Ok(db.query_row("SELECT at FROM unsubscribed WHERE owner = ?1 AND list = ?2", params![owner, list], |r| r.get(0)).optional()?)
    }

    // ---- labels ------------------------------------------------------------

    pub fn labels(&self, owner: &str) -> Result<Vec<Label>> {
        Ok(self.get_value(owner, LABELS)?.and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default())
    }

    /// Adds a label, or renames and recolours the one with the same id
    /// (its keyword stays). See `labels::prepare`.
    pub fn save_label(&self, owner: &str, label: Label) -> Result<Label> {
        self.update_value(owner, LABELS, |list: &mut Vec<Label>| {
            let label = crate::labels::prepare(label, list)?;
            match list.iter_mut().find(|l| l.id == label.id) {
                Some(existing) => *existing = label.clone(),
                None => list.push(label.clone()),
            }
            Ok(label)
        })
    }

    /// Removes a label's definition; returns it, if it was there.
    pub fn delete_label(&self, owner: &str, id: &str) -> Result<Option<Label>> {
        self.update_value(owner, LABELS, |list: &mut Vec<Label>| {
            let found = list.iter().position(|l| l.id == id).map(|i| list.remove(i));
            Ok(found)
        })
    }

    // ---- scheduled messages ------------------------------------------------

    fn row_to_scheduled(r: &rusqlite::Row<'_>) -> rusqlite::Result<ScheduledRow> {
        Ok((r.get(0)?, r.get(1)?, r.get(2)?, r.get(3)?, r.get(4)?, r.get::<_, i64>(5)? != 0, r.get(6)?, r.get(7)?))
    }

    fn scheduled_record((id, send_at, retry_at, attempts, state, save_copy, draft, error): ScheduledRow) -> Option<ScheduledRecord> {
        Some(ScheduledRecord {
            id,
            send_at,
            retry_at,
            attempts: attempts.max(0) as u32,
            state: ScheduledState::parse(&state),
            save_copy,
            draft: serde_json::from_str(&draft).ok()?,
            error: error.and_then(|e| serde_json::from_str(&e).ok()),
        })
    }

    const SCHEDULED_COLUMNS: &'static str = "id, send_at, retry_at, attempts, state, save_copy, draft, error";

    /// Keeps a scheduled message and the bytes of its files.
    pub fn add_scheduled(&self, owner: &str, record: &ScheduledRecord, files: &[Vec<u8>]) -> Result<()> {
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        tx.execute(
            "INSERT INTO scheduled (owner, id, send_at, retry_at, attempts, state, save_copy, draft, error, created_at)
             VALUES (?1, ?2, ?3, 0, 0, ?4, ?5, ?6, NULL, ?7)",
            params![
                owner,
                record.id,
                record.send_at,
                record.state.as_str(),
                record.save_copy as i64,
                serde_json::to_string(&record.draft)?,
                chrono::Utc::now().timestamp_millis()
            ],
        )?;
        for (i, data) in files.iter().enumerate() {
            tx.execute(
                "INSERT INTO scheduled_files (owner, id, idx, data) VALUES (?1, ?2, ?3, ?4)",
                params![owner, record.id, i as i64, data],
            )?;
        }
        tx.commit()?;
        Ok(())
    }

    /// The scheduled messages of `owner`, the next to go first.
    pub fn scheduled(&self, owner: &str) -> Result<Vec<ScheduledRecord>> {
        let db = self.db.lock();
        let mut stmt =
            db.prepare(&format!("SELECT {} FROM scheduled WHERE owner = ?1 ORDER BY send_at, created_at", Self::SCHEDULED_COLUMNS))?;
        let rows = stmt.query_map(params![owner], Self::row_to_scheduled)?;
        Ok(rows.filter_map(|r| r.ok()).filter_map(Self::scheduled_record).collect())
    }

    /// The bytes of a scheduled message's files, in order.
    pub fn scheduled_files(&self, owner: &str, id: &str) -> Result<Vec<Vec<u8>>> {
        let db = self.db.lock();
        let mut stmt = db.prepare("SELECT data FROM scheduled_files WHERE owner = ?1 AND id = ?2 ORDER BY idx")?;
        let rows = stmt.query_map(params![owner, id], |r| r.get::<_, Vec<u8>>(0))?;
        Ok(rows.collect::<rusqlite::Result<Vec<_>>>()?)
    }

    /// Ids of the waiting messages due at `now`.
    pub fn due_scheduled(&self, owner: &str, now: i64) -> Result<Vec<String>> {
        let db = self.db.lock();
        let mut stmt = db
            .prepare("SELECT id FROM scheduled WHERE owner = ?1 AND state = 'waiting' AND max(send_at, retry_at) <= ?2 ORDER BY send_at")?;
        let rows = stmt.query_map(params![owner, now], |r| r.get::<_, String>(0))?;
        Ok(rows.filter_map(|r| r.ok()).collect())
    }

    /// When the next waiting message is due.
    pub fn next_scheduled(&self, owner: &str) -> Result<Option<i64>> {
        let db = self.db.lock();
        Ok(db.query_row(
            "SELECT min(max(send_at, retry_at)) FROM scheduled WHERE owner = ?1 AND state = 'waiting'",
            params![owner],
            |r| r.get::<_, Option<i64>>(0),
        )?)
    }

    /// Marks a due waiting message as being sent by the caller. Only one
    /// caller gets it, whatever the number of clients (web sessions) of the
    /// same owner looking at the same time.
    pub fn claim_scheduled(&self, owner: &str, id: &str, now: i64) -> Result<Option<ScheduledRecord>> {
        let db = self.db.lock();
        let changed = db.execute(
            "UPDATE scheduled SET state = 'sending', claimed_at = ?3
             WHERE owner = ?1 AND id = ?2 AND state = 'waiting' AND max(send_at, retry_at) <= ?3",
            params![owner, id, now],
        )?;
        if changed == 0 {
            return Ok(None);
        }
        let row = db
            .query_row(
                &format!("SELECT {} FROM scheduled WHERE owner = ?1 AND id = ?2", Self::SCHEDULED_COLUMNS),
                params![owner, id],
                Self::row_to_scheduled,
            )
            .optional()?;
        Ok(row.and_then(Self::scheduled_record))
    }

    /// Forgets a scheduled message and its files (sent).
    pub fn delete_scheduled(&self, owner: &str, id: &str) -> Result<()> {
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        tx.execute("DELETE FROM scheduled WHERE owner = ?1 AND id = ?2", params![owner, id])?;
        tx.execute("DELETE FROM scheduled_files WHERE owner = ?1 AND id = ?2", params![owner, id])?;
        tx.commit()?;
        Ok(())
    }

    /// A send that did not work: tried again at `retry_at`, or failed for
    /// good when that is `None`.
    pub fn fail_scheduled(&self, owner: &str, id: &str, error: &Error, retry_at: Option<i64>) -> Result<()> {
        let error = serde_json::to_string(error)?;
        let db = self.db.lock();
        match retry_at {
            Some(at) => db.execute(
                "UPDATE scheduled SET state = 'waiting', retry_at = ?3, attempts = attempts + 1, error = ?4, claimed_at = NULL
                 WHERE owner = ?1 AND id = ?2",
                params![owner, id, at, error],
            )?,
            None => db.execute(
                "UPDATE scheduled SET state = 'failed', attempts = attempts + 1, error = ?3, claimed_at = NULL WHERE owner = ?1 AND id = ?2",
                params![owner, id, error],
            )?,
        };
        Ok(())
    }

    /// Takes a scheduled message back (cancel): its record and files, now
    /// deleted. A message being sent stays.
    pub fn take_scheduled(&self, owner: &str, id: &str) -> Result<(ScheduledRecord, Vec<Vec<u8>>)> {
        let record = {
            let db = self.db.lock();
            db.query_row(
                &format!("SELECT {} FROM scheduled WHERE owner = ?1 AND id = ?2", Self::SCHEDULED_COLUMNS),
                params![owner, id],
                Self::row_to_scheduled,
            )
            .optional()?
            .and_then(Self::scheduled_record)
        };
        let record = record.ok_or_else(|| Error::not_found("The message was already sent."))?;
        if record.state == ScheduledState::Sending {
            return Err(Error::invalid("The message is being sent."));
        }
        let files = self.scheduled_files(owner, id)?;
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        let gone = tx.execute("DELETE FROM scheduled WHERE owner = ?1 AND id = ?2 AND state != 'sending'", params![owner, id])?;
        tx.execute("DELETE FROM scheduled_files WHERE owner = ?1 AND id = ?2", params![owner, id])?;
        if gone == 0 {
            // Claimed between the two reads.
            return Err(Error::invalid("The message is being sent."));
        }
        tx.commit()?;
        Ok((record, files))
    }

    /// Changes when a waiting or failed message goes out (a failed one
    /// waits again).
    pub fn reschedule(&self, owner: &str, id: &str, send_at: i64) -> Result<()> {
        let db = self.db.lock();
        let changed = db.execute(
            "UPDATE scheduled SET send_at = ?3, state = 'waiting', retry_at = 0, attempts = 0, error = NULL
             WHERE owner = ?1 AND id = ?2 AND state != 'sending'",
            params![owner, id, send_at],
        )?;
        if changed == 0 {
            let exists: Option<String> =
                db.query_row("SELECT state FROM scheduled WHERE owner = ?1 AND id = ?2", params![owner, id], |r| r.get(0)).optional()?;
            return Err(match exists {
                Some(_) => Error::invalid("The message is being sent."),
                None => Error::not_found("The message was already sent."),
            });
        }
        Ok(())
    }

    /// Sends claimed by a client that stopped half-way (a crash) become
    /// failures: they may or may not have gone out, so the user decides.
    pub fn recover_scheduled(&self, owner: &str, now: i64, error: &Error) -> Result<usize> {
        let db = self.db.lock();
        Ok(db.execute(
            "UPDATE scheduled SET state = 'failed', error = ?3, claimed_at = NULL
             WHERE owner = ?1 AND state = 'sending' AND claimed_at < ?2",
            params![owner, now - STALE_CLAIM_MS, serde_json::to_string(error)?],
        )?)
    }

    // ---- snoozed messages --------------------------------------------------

    fn row_to_snooze(r: &rusqlite::Row<'_>) -> rusqlite::Result<SnoozeRecord> {
        Ok(SnoozeRecord {
            id: r.get(0)?,
            message_id: r.get(1)?,
            folder: r.get(2)?,
            uid: r.get::<_, i64>(3)?.clamp(0, u32::MAX as i64) as u32,
            origin: r.get(4)?,
            wake_at: r.get(5)?,
            state: SnoozeState::parse(&r.get::<_, String>(6)?),
        })
    }

    const SNOOZE_COLUMNS: &'static str = "id, message_id, folder, uid, origin, wake_at, state";

    /// Keeps a snoozed message, replacing an earlier record of the same
    /// message (snoozed again, or snoozed after coming back).
    pub fn add_snooze(&self, owner: &str, record: &SnoozeRecord) -> Result<()> {
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        tx.execute("DELETE FROM snoozed WHERE owner = ?1 AND folder = ?2 AND uid = ?3", params![owner, record.folder, record.uid])?;
        tx.execute(
            "INSERT INTO snoozed (owner, id, message_id, folder, uid, origin, wake_at, retry_at, state)
             VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, 0, ?8)
             ON CONFLICT (owner, id) DO UPDATE SET message_id = excluded.message_id, folder = excluded.folder,
               uid = excluded.uid, origin = excluded.origin, wake_at = excluded.wake_at, retry_at = 0, state = excluded.state",
            params![
                owner,
                record.id,
                record.message_id,
                record.folder,
                record.uid as i64,
                record.origin,
                record.wake_at,
                record.state.as_str()
            ],
        )?;
        tx.commit()?;
        Ok(())
    }

    /// Records of messages now in `folder` (snoozed there, or back there).
    pub fn snoozes_in(&self, owner: &str, folder: &str) -> Result<Vec<SnoozeRecord>> {
        let db = self.db.lock();
        let mut stmt = db.prepare(&format!("SELECT {} FROM snoozed WHERE owner = ?1 AND folder = ?2", Self::SNOOZE_COLUMNS))?;
        let rows = stmt.query_map(params![owner, folder], Self::row_to_snooze)?;
        Ok(rows.filter_map(|r| r.ok()).collect())
    }

    /// Every record of `owner`.
    pub fn snoozes(&self, owner: &str) -> Result<Vec<SnoozeRecord>> {
        let db = self.db.lock();
        let mut stmt = db.prepare(&format!("SELECT {} FROM snoozed WHERE owner = ?1 ORDER BY wake_at", Self::SNOOZE_COLUMNS))?;
        let rows = stmt.query_map(params![owner], Self::row_to_snooze)?;
        Ok(rows.filter_map(|r| r.ok()).collect())
    }

    /// Snoozed messages due at `now`, claimed for the caller (one client
    /// only wakes each).
    pub fn claim_due_snoozes(&self, owner: &str, now: i64) -> Result<Vec<SnoozeRecord>> {
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        let due: Vec<SnoozeRecord> = {
            let mut stmt = tx.prepare(&format!(
                "SELECT {} FROM snoozed WHERE owner = ?1 AND state = 'snoozed' AND max(wake_at, retry_at) <= ?2 ORDER BY wake_at",
                Self::SNOOZE_COLUMNS
            ))?;
            let rows = stmt.query_map(params![owner, now], Self::row_to_snooze)?;
            rows.filter_map(|r| r.ok()).collect()
        };
        for r in &due {
            tx.execute("UPDATE snoozed SET state = 'waking', claimed_at = ?3 WHERE owner = ?1 AND id = ?2", params![owner, r.id, now])?;
        }
        tx.commit()?;
        Ok(due)
    }

    /// When the next snoozed message is due.
    pub fn next_snooze(&self, owner: &str) -> Result<Option<i64>> {
        let db = self.db.lock();
        Ok(db.query_row("SELECT min(max(wake_at, retry_at)) FROM snoozed WHERE owner = ?1 AND state = 'snoozed'", params![owner], |r| {
            r.get::<_, Option<i64>>(0)
        })?)
    }

    /// The message is back in `folder` under `uid`.
    pub fn snooze_back(&self, owner: &str, id: &str, folder: &str, uid: u32) -> Result<()> {
        self.db.lock().execute(
            "UPDATE snoozed SET state = 'back', folder = ?3, uid = ?4, claimed_at = NULL WHERE owner = ?1 AND id = ?2",
            params![owner, id, folder, uid as i64],
        )?;
        Ok(())
    }

    /// Waking failed (the server could not be reached): try again at `at`.
    pub fn snooze_retry(&self, owner: &str, id: &str, at: i64) -> Result<()> {
        self.db.lock().execute(
            "UPDATE snoozed SET state = 'snoozed', retry_at = ?3, claimed_at = NULL WHERE owner = ?1 AND id = ?2",
            params![owner, id, at],
        )?;
        Ok(())
    }

    /// Forgets the records of messages at `folder`/`uids` (they moved on).
    pub fn forget_snoozes_at(&self, owner: &str, folder: &str, uids: &[u32]) -> Result<()> {
        let db = self.db.lock();
        for uid in uids {
            db.execute("DELETE FROM snoozed WHERE owner = ?1 AND folder = ?2 AND uid = ?3", params![owner, folder, *uid as i64])?;
        }
        Ok(())
    }

    pub fn delete_snooze(&self, owner: &str, id: &str) -> Result<()> {
        self.db.lock().execute("DELETE FROM snoozed WHERE owner = ?1 AND id = ?2", params![owner, id])?;
        Ok(())
    }

    /// Housekeeping: messages back for longer than `back_ms` lose their
    /// mark, and wakes claimed by a client that stopped are tried again.
    pub fn tidy_snoozes(&self, owner: &str, now: i64, back_ms: i64) -> Result<()> {
        let db = self.db.lock();
        db.execute("DELETE FROM snoozed WHERE owner = ?1 AND state = 'back' AND wake_at < ?2", params![owner, now - back_ms])?;
        db.execute(
            "UPDATE snoozed SET state = 'snoozed', claimed_at = NULL WHERE owner = ?1 AND state = 'waking' AND claimed_at < ?2",
            params![owner, now - STALE_CLAIM_MS],
        )?;
        Ok(())
    }

    /// Owners with scheduled messages waiting, snoozed messages or follow-up
    /// reminders waiting, so the desktop signs them in at startup.
    pub fn owners_with_timers(&self) -> Result<Vec<String>> {
        let db = self.db.lock();
        let mut stmt = db.prepare(
            "SELECT owner FROM scheduled WHERE state = 'waiting' UNION SELECT owner FROM snoozed WHERE state IN ('snoozed', 'waking')
             UNION SELECT owner FROM followups WHERE state IN ('waiting', 'checking')",
        )?;
        let rows = stmt.query_map([], |r| r.get::<_, String>(0))?;
        Ok(rows.filter_map(|r| r.ok()).collect())
    }

    // ---- desktop accounts --------------------------------------------------

    pub fn accounts(&self) -> Result<Vec<AccountConfig>> {
        let db = self.db.lock();
        let mut stmt = db.prepare("SELECT data FROM accounts ORDER BY position, rowid")?;
        let rows = stmt.query_map([], |r| r.get::<_, String>(0))?;
        Ok(rows.filter_map(|r| r.ok()).filter_map(|d| serde_json::from_str(&d).ok()).collect())
    }

    pub fn save_account(&self, account: &AccountConfig) -> Result<()> {
        let db = self.db.lock();
        let count: i64 = db.query_row("SELECT COUNT(*) FROM accounts", [], |r| r.get(0))?;
        db.execute(
            "INSERT INTO accounts (id, position, data) VALUES (?1, ?2, ?3)
             ON CONFLICT (id) DO UPDATE SET data = excluded.data",
            params![account.id, count, serde_json::to_string(account)?],
        )?;
        Ok(())
    }

    pub fn delete_account(&self, id: &str) -> Result<()> {
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        tx.execute("DELETE FROM accounts WHERE id = ?1", params![id])?;
        for table in [
            "kv",
            "identities",
            "contacts",
            "unsubscribed",
            "scheduled",
            "scheduled_files",
            "snoozed",
            "followups",
            "pgp_secret",
            "pgp_public",
        ]
        .into_iter()
        .chain(dav::TABLES)
        {
            tx.execute(&format!("DELETE FROM {table} WHERE owner = ?1"), params![id])?;
        }
        tx.commit()?;
        Ok(())
    }

    pub fn reorder_accounts(&self, ids: &[String]) -> Result<()> {
        let db = self.db.lock();
        for (i, id) in ids.iter().enumerate() {
            db.execute("UPDATE accounts SET position = ?2 WHERE id = ?1", params![id, i as i64])?;
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn contacts_and_suggestions() {
        let s = Store::memory().unwrap();
        s.collect("me", &[Address::new(Some("Ana".into()), "ana@example.com"), Address::new(None, "bob@example.com")]).unwrap();
        s.collect("me", &[Address::new(None, "ana@example.com")]).unwrap();
        let saved = s
            .save_contact(
                "me",
                Contact {
                    name: "Ana Souza".into(),
                    emails: vec!["ana@example.com".into()],
                    groups: vec!["Trabalho".into()],
                    ..Default::default()
                },
            )
            .unwrap();
        assert!(!saved.id.is_empty());
        let all = s.contacts("me", "", true, 100).unwrap();
        assert_eq!(all.len(), 2, "collected Ana replaced by the saved contact");
        assert_eq!(s.contacts("me", "", false, 100).unwrap().len(), 1);
        let sug = s.suggest("me", "an", 10).unwrap();
        assert_eq!(sug[0].name.as_deref(), Some("Ana Souza"));
        assert!(s.suggest("other", "an", 10).unwrap().is_empty());
        assert_eq!(s.contact_groups("me").unwrap(), vec!["Trabalho"]);
        s.collect("me", &[Address::new(None, "Carla@Mail.Example.org")]).unwrap();
        assert_eq!(s.contact_domains("me").unwrap(), vec!["example.com", "mail.example.org"]);
        assert!(s.contact_domains("other").unwrap().is_empty());
    }

    #[test]
    fn unsubscribed_lists() {
        let s = Store::memory().unwrap();
        assert_eq!(s.unsubscribed_at("me", "list:news.example").unwrap(), None);
        let at = s.mark_unsubscribed("me", "list:news.example", "oneClick").unwrap();
        assert_eq!(s.unsubscribed_at("me", "list:news.example").unwrap(), Some(at));
        assert_eq!(s.unsubscribed_at("other", "list:news.example").unwrap(), None);
        let again = s.mark_unsubscribed("me", "list:news.example", "mail").unwrap();
        assert!(again >= at);
        s.delete_account("me").unwrap();
        assert_eq!(s.unsubscribed_at("me", "list:news.example").unwrap(), None);
    }

    #[test]
    fn saved_searches() {
        let s = Store::memory().unwrap();
        assert!(s.saved_searches("me").unwrap().is_empty());
        let search = |name: &str, query: &str| SavedSearch {
            id: String::new(),
            name: name.into(),
            query: query.into(),
            scope: crate::model::SearchScope::Headers,
        };
        let a = s.save_search("me", search(" Clientes ", "from:cliente is:unread")).unwrap();
        assert!(!a.id.is_empty());
        assert_eq!(a.name, "Clientes");
        let b = s.save_search("me", search("Grandes", "larger:5M")).unwrap();
        assert_eq!(s.saved_searches("me").unwrap().len(), 2);
        assert!(s.saved_searches("other").unwrap().is_empty());
        // Names are unique, ignoring case; renaming keeps the id and position.
        assert!(s.save_search("me", search("clientes", "x")).is_err());
        let renamed = s.save_search("me", SavedSearch { name: "Clientes VIP".into(), ..a.clone() }).unwrap();
        assert_eq!(renamed.id, a.id);
        let list = s.saved_searches("me").unwrap();
        assert_eq!(list[0].name, "Clientes VIP");
        assert_eq!(list[0].query, "from:cliente is:unread");
        assert!(s.save_search("me", search("", "x")).is_err());
        assert!(s.save_search("me", search("Vazia", "   ")).is_err());
        s.delete_search("me", &b.id).unwrap();
        assert_eq!(s.saved_searches("me").unwrap(), vec![renamed]);
        // The settings next to them are untouched.
        s.set_value("me", "settings", &serde_json::json!({ "density": "compact" })).unwrap();
        s.delete_search("me", "missing").unwrap();
        assert_eq!(s.get_value("me", "settings").unwrap().unwrap()["density"], "compact");
    }

    #[test]
    fn identities_default() {
        let s = Store::memory().unwrap();
        let ids = s.identities_or_default("me", "me@example.com", "Me").unwrap();
        assert_eq!(ids.len(), 1);
        assert!(ids[0].is_default);
        let second = s
            .save_identity(
                "me",
                Identity {
                    id: String::new(),
                    name: "Sales".into(),
                    email: "sales@example.com".into(),
                    reply_to: None,
                    bcc: None,
                    signature: String::new(),
                    is_default: true,
                },
            )
            .unwrap();
        let ids = s.identities("me").unwrap();
        assert_eq!(ids.iter().filter(|i| i.is_default).count(), 1);
        assert!(ids.iter().find(|i| i.id == second.id).unwrap().is_default);
        s.delete_identity("me", &second.id).unwrap();
        assert!(s.identities("me").unwrap()[0].is_default);
    }
}

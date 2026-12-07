//! CalDAV and CardDAV state (`dav`): the server's collections with their
//! sync marks, which contact is which address-book card, and the events of
//! the calendars inside the stored window.

use rusqlite::{OptionalExtension, params};

use super::Store;
use crate::error::Result;

pub(super) const SCHEMA: &str = r#"
CREATE TABLE IF NOT EXISTS dav_collections (
    owner TEXT NOT NULL,
    href TEXT NOT NULL,
    kind TEXT NOT NULL,
    name TEXT NOT NULL,
    color TEXT,
    readonly INTEGER NOT NULL DEFAULT 0,
    position INTEGER NOT NULL DEFAULT 0,
    sync_token TEXT,
    ctag TEXT,
    full_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (owner, href)
);
CREATE TABLE IF NOT EXISTS dav_cards (
    owner TEXT NOT NULL,
    contact_id TEXT NOT NULL,
    href TEXT NOT NULL,
    etag TEXT,
    raw TEXT NOT NULL,
    snapshot TEXT NOT NULL,
    PRIMARY KEY (owner, contact_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS dav_cards_href ON dav_cards (owner, href);
CREATE TABLE IF NOT EXISTS dav_events (
    owner TEXT NOT NULL,
    href TEXT NOT NULL,
    calendar TEXT NOT NULL,
    etag TEXT,
    uid TEXT NOT NULL,
    data TEXT NOT NULL,
    start_ms INTEGER NOT NULL,
    end_ms INTEGER NOT NULL,
    PRIMARY KEY (owner, href)
);
CREATE INDEX IF NOT EXISTS dav_events_uid ON dav_events (owner, uid);
CREATE INDEX IF NOT EXISTS dav_events_calendar ON dav_events (owner, calendar);
"#;

/// The tables of one owner, removed with the account.
pub(super) const TABLES: [&str; 3] = ["dav_collections", "dav_cards", "dav_events"];

/// A calendar or address book on the server, as last listed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CollectionRow {
    pub href: String,
    /// `calendar` or `addressbook`.
    pub kind: String,
    pub name: String,
    pub color: Option<String>,
    pub readonly: bool,
    pub sync_token: Option<String>,
    pub ctag: Option<String>,
    /// When the calendar's window was last compared whole.
    pub full_at: i64,
}

/// A contact that is a card of the address book.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CardRow {
    pub contact_id: String,
    pub href: String,
    /// `None`: not known (the server gave none after a write).
    pub etag: Option<String>,
    /// The card as the server last had it (properties LowMail does not
    /// show are kept from it when the contact is written back).
    pub raw: String,
    /// The contact's synced fields when they last matched the card.
    pub snapshot: String,
}

/// A calendar object (one event with its exceptions).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EventRow {
    pub href: String,
    pub calendar: String,
    pub etag: Option<String>,
    pub uid: String,
    pub data: String,
    /// Bounds of every occurrence, in milliseconds (a day of margin for
    /// times whose zone the engine cannot resolve).
    pub start_ms: i64,
    pub end_ms: i64,
}

fn event_row(r: &rusqlite::Row<'_>) -> rusqlite::Result<EventRow> {
    Ok(EventRow {
        href: r.get(0)?,
        calendar: r.get(1)?,
        etag: r.get(2)?,
        uid: r.get(3)?,
        data: r.get(4)?,
        start_ms: r.get(5)?,
        end_ms: r.get(6)?,
    })
}

const EVENT_COLUMNS: &str = "href, calendar, etag, uid, data, start_ms, end_ms";

fn card_row(r: &rusqlite::Row<'_>) -> rusqlite::Result<CardRow> {
    Ok(CardRow { contact_id: r.get(0)?, href: r.get(1)?, etag: r.get(2)?, raw: r.get(3)?, snapshot: r.get(4)? })
}

impl Store {
    // ---- collections ---------------------------------------------------------

    pub fn dav_collections(&self, owner: &str) -> Result<Vec<CollectionRow>> {
        let db = self.db.lock();
        let mut stmt = db.prepare(
            "SELECT href, kind, name, color, readonly, sync_token, ctag, full_at FROM dav_collections
             WHERE owner = ?1 ORDER BY kind, position, lower(name)",
        )?;
        let rows = stmt.query_map(params![owner], |r| {
            Ok(CollectionRow {
                href: r.get(0)?,
                kind: r.get(1)?,
                name: r.get(2)?,
                color: r.get(3)?,
                readonly: r.get::<_, i64>(4)? != 0,
                sync_token: r.get(5)?,
                ctag: r.get(6)?,
                full_at: r.get(7)?,
            })
        })?;
        Ok(rows.filter_map(|r| r.ok()).collect())
    }

    /// Replaces the listed collections of `kind`, keeping the sync marks of
    /// the ones still there; returns the hrefs that are gone.
    pub fn set_dav_collections(&self, owner: &str, kind: &str, list: &[CollectionRow]) -> Result<Vec<String>> {
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        let old: Vec<String> = {
            let mut stmt = tx.prepare("SELECT href FROM dav_collections WHERE owner = ?1 AND kind = ?2")?;
            stmt.query_map(params![owner, kind], |r| r.get::<_, String>(0))?.filter_map(|r| r.ok()).collect()
        };
        let gone: Vec<String> = old.into_iter().filter(|h| !list.iter().any(|c| &c.href == h)).collect();
        for href in &gone {
            tx.execute("DELETE FROM dav_collections WHERE owner = ?1 AND href = ?2", params![owner, href])?;
        }
        for (i, c) in list.iter().enumerate() {
            tx.execute(
                "INSERT INTO dav_collections (owner, href, kind, name, color, readonly, position) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7)
                 ON CONFLICT (owner, href) DO UPDATE SET kind = excluded.kind, name = excluded.name, color = excluded.color,
                   readonly = excluded.readonly, position = excluded.position",
                params![owner, c.href, kind, c.name, c.color, c.readonly as i64, i as i64],
            )?;
        }
        tx.commit()?;
        Ok(gone)
    }

    pub fn set_dav_marks(&self, owner: &str, href: &str, sync_token: Option<&str>, ctag: Option<&str>, full_at: Option<i64>) -> Result<()> {
        let db = self.db.lock();
        db.execute(
            "UPDATE dav_collections SET sync_token = ?3, ctag = ?4, full_at = COALESCE(?5, full_at) WHERE owner = ?1 AND href = ?2",
            params![owner, href, sync_token, ctag, full_at],
        )?;
        Ok(())
    }

    /// Forgets the sync marks of a collection (the next sync compares it whole).
    pub fn reset_dav_marks(&self, owner: &str, href: &str) -> Result<()> {
        self.db.lock().execute(
            "UPDATE dav_collections SET sync_token = NULL, ctag = NULL, full_at = 0 WHERE owner = ?1 AND href = ?2",
            params![owner, href],
        )?;
        Ok(())
    }

    // ---- cards ---------------------------------------------------------------

    pub fn dav_cards(&self, owner: &str) -> Result<Vec<CardRow>> {
        let db = self.db.lock();
        let mut stmt = db.prepare("SELECT contact_id, href, etag, raw, snapshot FROM dav_cards WHERE owner = ?1")?;
        let rows = stmt.query_map(params![owner], card_row)?;
        Ok(rows.filter_map(|r| r.ok()).collect())
    }

    pub fn dav_card_by_href(&self, owner: &str, href: &str) -> Result<Option<CardRow>> {
        let db = self.db.lock();
        Ok(db
            .query_row(
                "SELECT contact_id, href, etag, raw, snapshot FROM dav_cards WHERE owner = ?1 AND href = ?2",
                params![owner, href],
                card_row,
            )
            .optional()?)
    }

    /// Records a contact as a card (replacing what either had).
    pub fn put_dav_card(&self, owner: &str, card: &CardRow) -> Result<()> {
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        tx.execute(
            "DELETE FROM dav_cards WHERE owner = ?1 AND (contact_id = ?2 OR href = ?3)",
            params![owner, card.contact_id, card.href],
        )?;
        tx.execute(
            "INSERT INTO dav_cards (owner, contact_id, href, etag, raw, snapshot) VALUES (?1, ?2, ?3, ?4, ?5, ?6)",
            params![owner, card.contact_id, card.href, card.etag, card.raw, card.snapshot],
        )?;
        tx.commit()?;
        Ok(())
    }

    pub fn delete_dav_card(&self, owner: &str, contact_id: &str) -> Result<()> {
        self.db.lock().execute("DELETE FROM dav_cards WHERE owner = ?1 AND contact_id = ?2", params![owner, contact_id])?;
        Ok(())
    }

    /// Forgets which contacts are cards (another address book, or sync off).
    /// The contacts themselves stay.
    pub fn clear_dav_cards(&self, owner: &str) -> Result<()> {
        self.db.lock().execute("DELETE FROM dav_cards WHERE owner = ?1", params![owner])?;
        Ok(())
    }

    // ---- events --------------------------------------------------------------

    /// href -> etag of the stored events of a calendar.
    pub fn dav_event_tags(&self, owner: &str, calendar: &str) -> Result<Vec<(String, Option<String>)>> {
        let db = self.db.lock();
        let mut stmt = db.prepare("SELECT href, etag FROM dav_events WHERE owner = ?1 AND calendar = ?2")?;
        let rows = stmt.query_map(params![owner, calendar], |r| Ok((r.get::<_, String>(0)?, r.get::<_, Option<String>>(1)?)))?;
        Ok(rows.filter_map(|r| r.ok()).collect())
    }

    pub fn dav_event(&self, owner: &str, href: &str) -> Result<Option<EventRow>> {
        let db = self.db.lock();
        Ok(db
            .query_row(&format!("SELECT {EVENT_COLUMNS} FROM dav_events WHERE owner = ?1 AND href = ?2"), params![owner, href], event_row)
            .optional()?)
    }

    pub fn dav_events_by_uid(&self, owner: &str, uid: &str) -> Result<Vec<EventRow>> {
        let db = self.db.lock();
        let mut stmt = db.prepare(&format!("SELECT {EVENT_COLUMNS} FROM dav_events WHERE owner = ?1 AND uid = ?2"))?;
        let rows = stmt.query_map(params![owner, uid], event_row)?;
        Ok(rows.filter_map(|r| r.ok()).collect())
    }

    /// The events whose occurrences may fall between `from` and `to`.
    pub fn dav_events_between(&self, owner: &str, from: i64, to: i64) -> Result<Vec<EventRow>> {
        let db = self.db.lock();
        let mut stmt = db.prepare(&format!(
            "SELECT {EVENT_COLUMNS} FROM dav_events WHERE owner = ?1 AND start_ms < ?3 AND end_ms > ?2 ORDER BY start_ms"
        ))?;
        let rows = stmt.query_map(params![owner, from, to], event_row)?;
        Ok(rows.filter_map(|r| r.ok()).collect())
    }

    pub fn put_dav_event(&self, owner: &str, e: &EventRow) -> Result<()> {
        self.db.lock().execute(
            "INSERT INTO dav_events (owner, href, calendar, etag, uid, data, start_ms, end_ms) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)
             ON CONFLICT (owner, href) DO UPDATE SET calendar = excluded.calendar, etag = excluded.etag, uid = excluded.uid,
               data = excluded.data, start_ms = excluded.start_ms, end_ms = excluded.end_ms",
            params![owner, e.href, e.calendar, e.etag, e.uid, e.data, e.start_ms, e.end_ms],
        )?;
        Ok(())
    }

    pub fn delete_dav_event(&self, owner: &str, href: &str) -> Result<()> {
        self.db.lock().execute("DELETE FROM dav_events WHERE owner = ?1 AND href = ?2", params![owner, href])?;
        Ok(())
    }

    /// Forgets the events of calendars no longer kept (`None`: all of them).
    pub fn delete_dav_events_of(&self, owner: &str, calendar: Option<&str>) -> Result<()> {
        let db = self.db.lock();
        match calendar {
            Some(c) => db.execute("DELETE FROM dav_events WHERE owner = ?1 AND calendar = ?2", params![owner, c])?,
            None => db.execute("DELETE FROM dav_events WHERE owner = ?1", params![owner])?,
        };
        Ok(())
    }

    /// Everything CalDAV and CardDAV kept for an owner, contacts aside.
    pub fn clear_dav(&self, owner: &str) -> Result<()> {
        let db = self.db.lock();
        for table in TABLES {
            db.execute(&format!("DELETE FROM {table} WHERE owner = ?1"), params![owner])?;
        }
        Ok(())
    }
}

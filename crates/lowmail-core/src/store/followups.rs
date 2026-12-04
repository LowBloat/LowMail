//! The `followups` table: follow-up reminders (`followup.rs`).

use rusqlite::{OptionalExtension, params};

use super::{STALE_CLAIM_MS, Store};
use crate::error::Result;
use crate::followup::{FollowUpKind, FollowUpRecord, FollowUpState};

pub(super) const SCHEMA: &str = r#"
CREATE TABLE IF NOT EXISTS followups (
    owner TEXT NOT NULL,
    id TEXT NOT NULL,
    kind TEXT NOT NULL,
    message_id TEXT,
    folder TEXT NOT NULL,
    uid INTEGER NOT NULL,
    subject TEXT NOT NULL,
    people TEXT NOT NULL,
    sent_at INTEGER NOT NULL,
    due_at INTEGER NOT NULL,
    retry_at INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL,
    claimed_at INTEGER,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (owner, id)
);
"#;

const COLUMNS: &str = "id, kind, message_id, folder, uid, subject, people, sent_at, due_at, state, created_at";

fn row(r: &rusqlite::Row<'_>) -> rusqlite::Result<FollowUpRecord> {
    Ok(FollowUpRecord {
        id: r.get(0)?,
        kind: FollowUpKind::parse(&r.get::<_, String>(1)?),
        message_id: r.get(2)?,
        folder: r.get(3)?,
        uid: r.get::<_, i64>(4)?.clamp(0, u32::MAX as i64) as u32,
        subject: r.get(5)?,
        people: serde_json::from_str(&r.get::<_, String>(6)?).unwrap_or_default(),
        sent_at: r.get(7)?,
        due_at: r.get(8)?,
        state: FollowUpState::parse(&r.get::<_, String>(9)?),
        created_at: r.get(10)?,
    })
}

impl Store {
    /// Keeps a reminder, removing the ones it replaces (`replaces`, ids).
    pub fn add_followup(&self, owner: &str, record: &FollowUpRecord, replaces: &[String]) -> Result<()> {
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        for id in replaces {
            tx.execute("DELETE FROM followups WHERE owner = ?1 AND id = ?2", params![owner, id])?;
        }
        tx.execute(
            "INSERT INTO followups (owner, id, kind, message_id, folder, uid, subject, people, sent_at, due_at, retry_at, state, created_at)
             VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, 0, ?11, ?12)",
            params![
                owner,
                record.id,
                record.kind.as_str(),
                record.message_id,
                record.folder,
                record.uid as i64,
                record.subject,
                serde_json::to_string(&record.people)?,
                record.sent_at,
                record.due_at,
                record.state.as_str(),
                record.created_at
            ],
        )?;
        tx.commit()?;
        Ok(())
    }

    /// Every reminder of `owner`: the due ones first, then by time.
    pub fn followups(&self, owner: &str) -> Result<Vec<FollowUpRecord>> {
        let db = self.db.lock();
        let mut stmt =
            db.prepare(&format!("SELECT {COLUMNS} FROM followups WHERE owner = ?1 ORDER BY state = 'due' DESC, due_at, created_at"))?;
        let rows = stmt.query_map(params![owner], row)?;
        Ok(rows.filter_map(|r| r.ok()).collect())
    }

    pub fn followup(&self, owner: &str, id: &str) -> Result<Option<FollowUpRecord>> {
        let db = self.db.lock();
        Ok(db.query_row(&format!("SELECT {COLUMNS} FROM followups WHERE owner = ?1 AND id = ?2"), params![owner, id], row).optional()?)
    }

    pub fn delete_followup(&self, owner: &str, id: &str) -> Result<bool> {
        Ok(self.db.lock().execute("DELETE FROM followups WHERE owner = ?1 AND id = ?2", params![owner, id])? > 0)
    }

    /// A new time: the reminder waits again. False when it is gone.
    pub fn reschedule_followup(&self, owner: &str, id: &str, due_at: i64) -> Result<bool> {
        Ok(self.db.lock().execute(
            "UPDATE followups SET due_at = ?3, retry_at = 0, state = 'waiting', claimed_at = NULL WHERE owner = ?1 AND id = ?2",
            params![owner, id, due_at],
        )? > 0)
    }

    /// Reminders due at `now`, claimed for the caller (one client only
    /// handles each).
    pub fn claim_due_followups(&self, owner: &str, now: i64) -> Result<Vec<FollowUpRecord>> {
        let mut db = self.db.lock();
        let tx = db.transaction()?;
        let due: Vec<FollowUpRecord> = {
            let mut stmt = tx.prepare(&format!(
                "SELECT {COLUMNS} FROM followups WHERE owner = ?1 AND state = 'waiting' AND max(due_at, retry_at) <= ?2 ORDER BY due_at"
            ))?;
            let rows = stmt.query_map(params![owner, now], row)?;
            rows.filter_map(|r| r.ok()).collect()
        };
        for r in &due {
            tx.execute("UPDATE followups SET state = 'checking', claimed_at = ?3 WHERE owner = ?1 AND id = ?2", params![owner, r.id, now])?;
        }
        tx.commit()?;
        Ok(due)
    }

    /// The check could not reach the server: try again at `at`.
    pub fn followup_retry(&self, owner: &str, id: &str, at: i64) -> Result<()> {
        self.db.lock().execute(
            "UPDATE followups SET state = 'waiting', retry_at = ?3, claimed_at = NULL WHERE owner = ?1 AND id = ?2",
            params![owner, id, at],
        )?;
        Ok(())
    }

    /// The reminder shows in the Follow up list.
    pub fn followup_due(&self, owner: &str, id: &str) -> Result<()> {
        self.db.lock().execute("UPDATE followups SET state = 'due', claimed_at = NULL WHERE owner = ?1 AND id = ?2", params![owner, id])?;
        Ok(())
    }

    /// The message moved: where it is now.
    pub fn move_followup(&self, owner: &str, id: &str, folder: &str, uid: u32) -> Result<()> {
        self.db
            .lock()
            .execute("UPDATE followups SET folder = ?3, uid = ?4 WHERE owner = ?1 AND id = ?2", params![owner, id, folder, uid as i64])?;
        Ok(())
    }

    /// Checks claimed by a client that stopped half-way wait again.
    pub fn recover_followups(&self, owner: &str, now: i64) -> Result<usize> {
        Ok(self.db.lock().execute(
            "UPDATE followups SET state = 'waiting', claimed_at = NULL WHERE owner = ?1 AND state = 'checking' AND claimed_at < ?2",
            params![owner, now - STALE_CLAIM_MS],
        )?)
    }

    /// When the next reminder is due.
    pub fn next_followup(&self, owner: &str) -> Result<Option<i64>> {
        let db = self.db.lock();
        Ok(db.query_row(
            "SELECT min(max(due_at, retry_at)) FROM followups WHERE owner = ?1 AND state = 'waiting'",
            params![owner],
            |r| r.get::<_, Option<i64>>(0),
        )?)
    }
}

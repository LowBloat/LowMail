//! Timed work of a signed-in account: scheduled sending (`scheduled.rs`),
//! follow-up reminders (`followup.rs`) and snooze.
//!
//! Snoozing moves messages to the Snoozed folder (found by name, created on
//! first use) and records where they came from and when they wake in the
//! store. The timer loop moves them back at that time, marked unread, and
//! the list shows them on top until they are read. The wake time is kept by
//! this LowMail instance (the desktop machine, or the web server while the
//! user has a session), not by the IMAP server: other mail apps see the
//! message in Snoozed until LowMail wakes it.

use std::collections::{HashMap, HashSet};
use std::sync::Arc;
use std::time::Duration;

use futures::future::BoxFuture;
use tokio::sync::watch;

use super::{MailClient, Moved};
use crate::error::{Error, ErrorKind, Result};
use crate::model::*;
use crate::scheduled::{self, Clock, Timers};
use crate::store::{SnoozeRecord, SnoozeState};

/// How long messages back from snooze keep their mark.
const BACK_FOR: Duration = Duration::from_secs(3 * 24 * 3600);
/// After a wake that failed (server away), the next try.
const WAKE_RETRY: Duration = Duration::from_secs(2 * 60);
/// The earliest a message can be snoozed until, from now.
const MIN_SNOOZE: Duration = Duration::from_secs(30);

impl Timers for MailClient {
    fn run_due(&self, now: i64) -> BoxFuture<'_, Option<i64>> {
        Box::pin(async move {
            let sends = self.scheduled.run_due(now).await;
            let wakes = self.wake_snoozed(now).await;
            let reminders = self.followups.run_due(now).await;
            [sends, wakes, reminders].into_iter().flatten().min()
        })
    }
}

impl MailClient {
    /// Starts the timer loop: overdue work runs at once (sign-in), the rest
    /// when due, until `close`.
    pub(super) fn start_timers(self: &Arc<Self>) {
        let (tx, rx) = watch::channel(false);
        *self.stop_timers.lock() = Some(tx);
        scheduled::spawn_loop(Arc::downgrade(self), self.scheduled.wake.clone(), rx, Clock::default());
    }

    /// Looks for due work now rather than at the next planned time (the
    /// store was changed by someone else, or the machine woke up).
    pub fn check_timers(&self) {
        self.scheduled.wake.notify_one();
    }

    // ---- scheduled sending ---------------------------------------------

    /// Schedules a message for `send_at` (milliseconds since the epoch). It is
    /// checked now, its files are read now (uploads do not last), and its
    /// copy in Drafts goes: the Scheduled list holds it from here on.
    pub async fn schedule_send(&self, draft: Draft, save_copy: bool, send_at: i64) -> Result<ScheduledItem> {
        self.envelope(&mut draft.clone())?;
        let files = self.resolve_attachments(&draft.attachments).await?;
        let draft_ref = draft.draft_ref.clone();
        let uploads: Vec<String> = draft
            .attachments
            .iter()
            .filter_map(|a| match &a.source {
                AttachmentSource::Upload { id } => Some(id.clone()),
                _ => None,
            })
            .collect();
        let item = self.scheduled.create(draft, files, save_copy, send_at, crate::outbox::now_ms())?;
        if let Some(old) = draft_ref {
            let _ = self.delete_messages(&old.folder, &[old.uid], true).await;
            self.emit(MailEvent::FolderChanged { folder: old.folder });
        }
        for id in uploads {
            self.delete_upload(&id);
        }
        Ok(item)
    }

    pub fn scheduled(&self) -> Result<Vec<ScheduledItem>> {
        self.scheduled.list()
    }

    /// Takes a scheduled message back for the editor, its files uploaded
    /// again for this session.
    pub fn cancel_scheduled(&self, id: &str) -> Result<Draft> {
        let (mut draft, files) = self.scheduled.peek(id)?;
        let mut ids = Vec::new();
        for (a, file) in draft.attachments.iter_mut().zip(files) {
            match self.add_upload(&file.filename, &file.content_type, file.bytes) {
                Ok(up) => {
                    a.source = AttachmentSource::Upload { id: up.id.clone() };
                    a.size = up.size;
                    ids.push(up.id);
                }
                Err(e) => {
                    ids.iter().for_each(|id| self.delete_upload(id));
                    return Err(e);
                }
            }
        }
        if let Err(e) = self.scheduled.take(id) {
            ids.iter().for_each(|id| self.delete_upload(id));
            return Err(e);
        }
        Ok(draft)
    }

    pub fn reschedule(&self, id: &str, send_at: i64) -> Result<ScheduledItem> {
        self.scheduled.reschedule(id, send_at, crate::outbox::now_ms())
    }

    // ---- snooze ----------------------------------------------------------

    /// The Snoozed folder, created on first use.
    async fn snoozed_folder(&self) -> Result<String> {
        self.ensure_role(FolderRole::Snoozed).await
    }

    /// Snoozes messages of `folder` until `until` (milliseconds since the
    /// epoch): they go to the Snoozed folder and come back then. Messages
    /// already snoozed get the new time.
    pub async fn snooze(&self, folder: &str, uids: &[u32], until: i64) -> Result<Moved> {
        let now = crate::outbox::now_ms();
        if until < now + MIN_SNOOZE.as_millis() as i64 {
            return Err(Error::invalid("Pick a time in the future."));
        }
        if until > now + scheduled::MAX_AHEAD.as_millis() as i64 {
            return Err(Error::invalid("Pick a date within the next five years."));
        }
        let snoozed = self.snoozed_folder().await?;
        if uids.is_empty() {
            return Ok(Moved { folder: snoozed, uids: Vec::new() });
        }
        let mut sources: Vec<u32> = uids.to_vec();
        sources.sort_unstable();
        sources.dedup();
        let summaries = self.summaries(folder, &sources).await?;
        if folder == snoozed {
            // Snoozed again: a new time, the same way back.
            let known: HashMap<u32, SnoozeRecord> = self.store.snoozes_in(&self.owner, &snoozed)?.into_iter().map(|r| (r.uid, r)).collect();
            for s in &summaries {
                let record = match known.get(&s.uid) {
                    Some(r) => SnoozeRecord { wake_at: until, state: SnoozeState::Snoozed, ..r.clone() },
                    None => self.snooze_record(s, &snoozed, s.uid, "INBOX", until),
                };
                self.store.add_snooze(&self.owner, &record)?;
            }
            self.scheduled.wake.notify_one();
            self.emit(MailEvent::FolderChanged { folder: snoozed.clone() });
            return Ok(Moved { folder: snoozed, uids: Vec::new() });
        }
        let moved = self.move_messages(folder, &sources, &snoozed).await?;
        // COPYUID lists the new UIDs in the order of the (sorted) old ones.
        let by_order: HashMap<u32, u32> = if moved.uids.len() == sources.len() {
            sources.iter().copied().zip(moved.uids.iter().copied()).collect()
        } else {
            HashMap::new()
        };
        for s in &summaries {
            let uid = match by_order.get(&s.uid) {
                Some(&u) => Some(u),
                None => match &s.message_id {
                    Some(id) => {
                        let (path, id) = (snoozed.clone(), id.clone());
                        with_conn!(self.pool, true, |conn| {
                            conn.select(&path).await?;
                            conn.find_by_message_id(&id).await
                        })?
                    }
                    None => None,
                },
            };
            match uid {
                Some(uid) => {
                    self.store.forget_snoozes_at(&self.owner, folder, &[s.uid])?;
                    self.store.add_snooze(&self.owner, &self.snooze_record(s, &snoozed, uid, folder, until))?;
                }
                // Without UIDPLUS nor a Message-ID the message cannot be found again.
                None => tracing::warn!("snoozed message cannot be tracked; it stays in the Snoozed folder"),
            }
        }
        self.scheduled.wake.notify_one();
        self.emit(MailEvent::FolderChanged { folder: folder.to_string() });
        Ok(moved)
    }

    fn snooze_record(&self, s: &MessageSummary, folder: &str, uid: u32, origin: &str, until: i64) -> SnoozeRecord {
        SnoozeRecord {
            id: uuid::Uuid::new_v4().to_string(),
            message_id: s.message_id.clone(),
            folder: folder.to_string(),
            uid,
            origin: origin.to_string(),
            wake_at: until,
            state: SnoozeState::Snoozed,
        }
    }

    /// Moves snoozed messages back to their folders now ("unsnooze").
    pub async fn unsnooze(&self, folder: &str, uids: &[u32]) -> Result<()> {
        let records: HashMap<u32, SnoozeRecord> = self
            .store
            .snoozes_in(&self.owner, folder)?
            .into_iter()
            .filter(|r| r.state == SnoozeState::Snoozed)
            .map(|r| (r.uid, r))
            .collect();
        let list = self.folder_list().await?;
        let mut by_origin: HashMap<String, Vec<u32>> = HashMap::new();
        for uid in uids {
            let origin = records.get(uid).map(|r| r.origin.clone()).filter(|o| list.get(o).is_some()).unwrap_or_else(|| "INBOX".into());
            by_origin.entry(origin).or_default().push(*uid);
        }
        for (origin, uids) in by_origin {
            self.move_messages(folder, &uids, &origin).await?;
            for uid in &uids {
                if let Some(r) = records.get(uid) {
                    self.store.delete_snooze(&self.owner, &r.id)?;
                }
            }
        }
        self.emit(MailEvent::FolderChanged { folder: folder.to_string() });
        Ok(())
    }

    /// Wakes the snoozed messages due at `now`: back to their folder,
    /// unread. Returns when the next one is due.
    async fn wake_snoozed(&self, now: i64) -> Option<i64> {
        let _ = self.store.tidy_snoozes(&self.owner, now, BACK_FOR.as_millis() as i64);
        let due = self.store.claim_due_snoozes(&self.owner, now).unwrap_or_default();
        if !due.is_empty() {
            let mut groups: HashMap<(String, String), Vec<SnoozeRecord>> = HashMap::new();
            let list = self.folder_list().await.ok();
            for r in due {
                // A folder deleted meanwhile: back to the inbox.
                let origin = match &list {
                    Some(l) if l.get(&r.origin).is_none() => "INBOX".to_string(),
                    _ => r.origin.clone(),
                };
                groups.entry((r.folder.clone(), origin)).or_default().push(r);
            }
            for ((folder, origin), records) in groups {
                match self.wake_group(&folder, &origin, &records).await {
                    Ok(n) if n > 0 => {
                        self.emit(MailEvent::FolderChanged { folder: folder.clone() });
                        self.emit(MailEvent::SnoozeWoke { folder: origin.clone(), count: n });
                    }
                    Ok(_) => {}
                    Err(e) => {
                        tracing::warn!("snoozed messages not woken: {}", e.detail.as_deref().unwrap_or(&e.message));
                        let again = now + WAKE_RETRY.as_millis() as i64;
                        for r in &records {
                            let _ = self.store.snooze_retry(&self.owner, &r.id, again);
                        }
                    }
                }
            }
        }
        self.store.next_snooze(&self.owner).ok().flatten()
    }

    /// Moves one folder's due messages back to `origin`, unread, and records
    /// where they are now. Messages no longer in the Snoozed folder (moved
    /// or deleted by the user) are forgotten. Returns how many came back.
    async fn wake_group(&self, folder: &str, origin: &str, records: &[SnoozeRecord]) -> Result<u32> {
        let uids: Vec<u32> = records.iter().map(|r| r.uid).collect();
        let present = self.summaries(folder, &uids).await?;
        let mut found: Vec<(&SnoozeRecord, u32)> = Vec::new();
        for r in records {
            let same = present.iter().find(|s| s.uid == r.uid && (r.message_id.is_none() || s.message_id == r.message_id));
            let uid = match (same, &r.message_id) {
                (Some(s), _) => Some(s.uid),
                // Another client moved it and back: look for it by Message-ID.
                (None, Some(id)) => {
                    let (path, id) = (folder.to_string(), id.clone());
                    with_conn!(self.pool, true, |conn| {
                        conn.select(&path).await?;
                        conn.find_by_message_id(&id).await
                    })?
                }
                (None, None) => None,
            };
            match uid {
                Some(uid) => found.push((r, uid)),
                None => self.store.delete_snooze(&self.owner, &r.id)?,
            }
        }
        if found.is_empty() {
            return Ok(0);
        }
        let mut sources: Vec<u32> = found.iter().map(|(_, u)| *u).collect();
        sources.sort_unstable();
        sources.dedup();
        let moved = self.move_messages(folder, &sources, origin).await?;
        let new_uid: HashMap<u32, u32> = if moved.uids.len() == sources.len() {
            sources.iter().copied().zip(moved.uids.iter().copied()).collect()
        } else {
            HashMap::new()
        };
        let mut back: Vec<(&SnoozeRecord, u32)> = Vec::new();
        for (r, old) in &found {
            let uid = match (new_uid.get(old), &r.message_id) {
                (Some(&u), _) => Some(u),
                (None, Some(id)) => {
                    let (path, id) = (origin.to_string(), id.clone());
                    with_conn!(self.pool, true, |conn| {
                        conn.select(&path).await?;
                        conn.find_by_message_id(&id).await
                    })
                    .ok()
                    .flatten()
                }
                (None, None) => None,
            };
            match uid {
                Some(uid) => back.push((r, uid)),
                None => self.store.delete_snooze(&self.owner, &r.id)?,
            }
        }
        let unread: Vec<u32> = back.iter().map(|(_, u)| *u).collect();
        if !unread.is_empty() {
            let path = origin.to_string();
            let _ = with_conn!(self.pool, true, |conn| {
                conn.select(&path).await?;
                conn.store_flags(&unread, &[], &["\\Seen"]).await
            });
        }
        for (r, uid) in &back {
            self.store.snooze_back(&self.owner, &r.id, origin, *uid)?;
        }
        Ok(found.len() as u32)
    }

    /// UIDs of messages back from snooze in `folder`, when `sort` shows the
    /// newest first (the only order where "on top" means something).
    pub(super) fn back_from_snooze(&self, folder: &str, sort: &Sort) -> HashSet<u32> {
        if !sort.descending || !matches!(sort.field, SortField::Date | SortField::Arrival) {
            return HashSet::new();
        }
        self.store
            .snoozes_in(&self.owner, folder)
            .unwrap_or_default()
            .into_iter()
            .filter(|r| r.state == SnoozeState::Back)
            .map(|r| r.uid)
            .collect()
    }

    /// Fills `snooze` of the summaries LowMail snoozed or woke.
    pub(super) fn mark_snoozed(&self, items: &mut [MessageSummary]) {
        let mut cache: HashMap<String, Vec<SnoozeRecord>> = HashMap::new();
        for m in items.iter_mut() {
            let records =
                cache.entry(m.folder.clone()).or_insert_with(|| self.store.snoozes_in(&self.owner, &m.folder).unwrap_or_default());
            if let Some(r) = records
                .iter()
                .find(|r| r.uid == m.uid && (r.message_id.is_none() || m.message_id.is_none() || r.message_id == m.message_id))
            {
                m.snooze = Some(SnoozeMark { until: r.wake_at, back: r.state == SnoozeState::Back });
            }
        }
    }
}

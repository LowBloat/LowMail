//! Follow-up reminders: "remind me if nobody replies" on a message being
//! sent, and "remind me about this" on any message, at a date and time,
//! without moving it (unlike snooze).
//!
//! Reminders are kept per owner in the store (`followups` table): the
//! Message-ID, where the message is (the copy in Sent for a sent one), its
//! subject and people, and the due time. The timer loop of a signed-in
//! `MailClient` (`scheduled::spawn_loop`, the one of scheduled sending and
//! snooze) runs [`FollowUps::run_due`]: each due reminder is claimed in the
//! store first, so two sessions of one owner never handle it twice. A
//! "no reply" reminder first looks for a reply ([`MailClient::has_reply`]):
//! a message in the inbox, Archive or Snoozed whose `In-Reply-To` or
//! `References` names the sent message, or a later message of the
//! conversation from one of its recipients (same subject, a reply without
//! links); if one exists the reminder is dropped silently. Otherwise, and
//! always for "remind me about this", the reminder becomes due: it is listed
//! in the Follow up list until the user is done with it, and a
//! `followUpDue` event tells the interface (and the web server's push).
//!
//! The same rule as scheduled sending applies: the desktop checks while it
//! runs (and signs in the accounts with reminders at startup); the web
//! server only while the user has a session, otherwise at the next sign-in.

use std::collections::HashSet;
use std::sync::Arc;
use std::time::Duration;

use async_imap::imap_proto::{MailboxDatum, Response};
use futures::future::BoxFuture;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tokio::sync::{Notify, broadcast};

use crate::error::{Error, ErrorKind, Result};
use crate::model::{Address, Draft, Filter, FolderRole, MailEvent, MessageRef, MessageSummary, Query};
use crate::service::{MailClient, with_conn};
use crate::store::Store;

/// Most reminders per account.
pub const MAX_FOLLOWUPS: usize = 500;
/// After a check that could not reach the server, the next try.
pub const CHECK_RETRY: Duration = Duration::from_secs(2 * 60);
/// The earliest a reminder can be set for, from now.
pub const MIN_AHEAD: Duration = Duration::from_secs(60);
/// Messages with the conversation's subject looked at per folder.
const SUBJECT_MATCHES: usize = 200;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum FollowUpKind {
    /// A sent message: due unless somebody replied.
    NoReply,
    /// Any message: due at its time.
    Remind,
}

impl FollowUpKind {
    pub(crate) fn as_str(self) -> &'static str {
        match self {
            FollowUpKind::NoReply => "noReply",
            FollowUpKind::Remind => "remind",
        }
    }

    pub(crate) fn parse(s: &str) -> FollowUpKind {
        if s == "noReply" { FollowUpKind::NoReply } else { FollowUpKind::Remind }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum FollowUpState {
    Waiting,
    /// Claimed by a client that is checking it now.
    Checking,
    /// Shown in the Follow up list.
    Due,
}

impl FollowUpState {
    pub(crate) fn as_str(self) -> &'static str {
        match self {
            FollowUpState::Waiting => "waiting",
            FollowUpState::Checking => "checking",
            FollowUpState::Due => "due",
        }
    }

    pub(crate) fn parse(s: &str) -> FollowUpState {
        match s {
            "checking" => FollowUpState::Checking,
            "due" => FollowUpState::Due,
            _ => FollowUpState::Waiting,
        }
    }
}

/// What the editor asks for with "remind me if nobody replies": a time, or
/// how long after the message goes out (so a scheduled message counts from
/// when it is sent).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub struct FollowUpAsk {
    /// Milliseconds since the epoch.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub at: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub after_ms: Option<i64>,
}

impl FollowUpAsk {
    /// When it is due for a message sent at `sent_at`.
    pub fn due(&self, sent_at: i64) -> Option<i64> {
        self.at.or_else(|| self.after_ms.map(|d| sent_at.saturating_add(d.max(0))))
    }
}

/// A reminder, as stored.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct FollowUpRecord {
    pub id: String,
    pub kind: FollowUpKind,
    /// Without angle brackets.
    pub message_id: Option<String>,
    /// Where the message is; empty (and `uid` 0) when unknown (no copy in Sent).
    pub folder: String,
    pub uid: u32,
    pub subject: String,
    /// The recipients of a sent message, the sender of another.
    pub people: Vec<Address>,
    /// When the message was sent (or dated), milliseconds since the epoch.
    pub sent_at: i64,
    pub due_at: i64,
    pub state: FollowUpState,
    pub created_at: i64,
}

/// A reminder as the interface lists it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct FollowUpItem {
    pub id: String,
    pub kind: FollowUpKind,
    pub due_at: i64,
    /// In the Follow up list now (otherwise still waiting for its time).
    pub due: bool,
    pub subject: String,
    pub people: Vec<Address>,
    pub folder: String,
    pub uid: u32,
    pub message_id: Option<String>,
    pub sent_at: i64,
}

fn item(r: &FollowUpRecord) -> FollowUpItem {
    FollowUpItem {
        id: r.id.clone(),
        kind: r.kind,
        due_at: r.due_at,
        due: r.state == FollowUpState::Due,
        subject: r.subject.clone(),
        people: r.people.clone(),
        folder: r.folder.clone(),
        uid: r.uid,
        message_id: r.message_id.clone(),
        sent_at: r.sent_at,
    }
}

/// Looks for a reply to a "no reply" reminder: `Ok(true)` drops it.
pub type CheckFn = Arc<dyn Fn(FollowUpRecord) -> BoxFuture<'static, Result<bool>> + Send + Sync>;

/// A [`CheckFn`] from an async function or closure.
pub fn checker<F, Fut>(f: F) -> CheckFn
where
    F: Fn(FollowUpRecord) -> Fut + Send + Sync + 'static,
    Fut: std::future::Future<Output = Result<bool>> + Send + 'static,
{
    Arc::new(move |r| Box::pin(f(r)))
}

fn check_due(due_at: i64, now: i64) -> Result<()> {
    if due_at < now + MIN_AHEAD.as_millis() as i64 {
        return Err(Error::invalid("Pick a time in the future."));
    }
    if due_at > now + crate::scheduled::MAX_AHEAD.as_millis() as i64 {
        return Err(Error::invalid("Pick a date within the next five years."));
    }
    Ok(())
}

/// The same message, for a reminder of the same kind.
fn same_message(a: &FollowUpRecord, b: &FollowUpRecord) -> bool {
    a.kind == b.kind
        && match (&a.message_id, &b.message_id) {
            (Some(x), Some(y)) => x == y,
            (None, None) => a.folder == b.folder && a.uid == b.uid,
            _ => false,
        }
}

/// The reminders of one owner and their timer.
pub struct FollowUps {
    store: Arc<Store>,
    owner: String,
    check: CheckFn,
    events: broadcast::Sender<MailEvent>,
    /// The timer loop's (shared with scheduled sending and snooze).
    wake: Arc<Notify>,
}

impl FollowUps {
    pub fn new(store: Arc<Store>, owner: String, check: CheckFn, events: broadcast::Sender<MailEvent>, wake: Arc<Notify>) -> Self {
        FollowUps { store, owner, check, events, wake }
    }

    fn changed(&self) {
        let _ = self.events.send(MailEvent::FollowUpsChanged);
        self.wake.notify_one();
    }

    /// Keeps a reminder, replacing one of the same kind for the same message.
    pub fn add(&self, mut record: FollowUpRecord, now: i64) -> Result<FollowUpItem> {
        check_due(record.due_at, now)?;
        let existing = self.store.followups(&self.owner)?;
        let replaced: Vec<&FollowUpRecord> = existing.iter().filter(|r| same_message(r, &record)).collect();
        if replaced.is_empty() && existing.len() >= MAX_FOLLOWUPS {
            return Err(Error::new(ErrorKind::TooLarge, format!("At most {MAX_FOLLOWUPS} reminders can wait.")));
        }
        record.state = FollowUpState::Waiting;
        let gone: Vec<String> = replaced.iter().map(|r| r.id.clone()).collect();
        self.store.add_followup(&self.owner, &record, &gone)?;
        self.changed();
        Ok(item(&record))
    }

    /// Every reminder: the due ones first, then by time.
    pub fn list(&self) -> Result<Vec<FollowUpItem>> {
        Ok(self.store.followups(&self.owner)?.iter().map(item).collect())
    }

    pub fn get(&self, id: &str) -> Result<FollowUpRecord> {
        self.store.followup(&self.owner, id)?.ok_or_else(|| Error::not_found("The reminder no longer exists."))
    }

    /// Done with a reminder (or cancelled before its time).
    pub fn delete(&self, id: &str) -> Result<()> {
        self.store.delete_followup(&self.owner, id)?;
        self.changed();
        Ok(())
    }

    /// A new time; a due reminder waits again ("remind me again later").
    pub fn reschedule(&self, id: &str, due_at: i64, now: i64) -> Result<FollowUpItem> {
        check_due(due_at, now)?;
        if !self.store.reschedule_followup(&self.owner, id, due_at)? {
            return Err(Error::not_found("The reminder no longer exists."));
        }
        self.changed();
        self.get(id).map(|r| item(&r))
    }

    /// Handles every reminder due at `now` and returns when the next one is.
    pub async fn run_due(&self, now: i64) -> Option<i64> {
        let _ = self.store.recover_followups(&self.owner, now);
        let due = self.store.claim_due_followups(&self.owner, now).unwrap_or_default();
        for r in due {
            match r.kind {
                FollowUpKind::Remind => self.surface(&r),
                FollowUpKind::NoReply => match (self.check)(r.clone()).await {
                    Ok(true) => {
                        // Somebody answered: nothing to remind of.
                        let _ = self.store.delete_followup(&self.owner, &r.id);
                        let _ = self.events.send(MailEvent::FollowUpsChanged);
                    }
                    Ok(false) => self.surface(&r),
                    Err(e) if e.is_connection_error() => {
                        let _ = self.store.followup_retry(&self.owner, &r.id, now + CHECK_RETRY.as_millis() as i64);
                    }
                    Err(e) => {
                        // Better a reminder too many than one lost.
                        tracing::warn!("follow-up not checked for replies: {}", e.detail.as_deref().unwrap_or(&e.message));
                        self.surface(&r);
                    }
                },
            }
        }
        self.store.next_followup(&self.owner).ok().flatten()
    }

    fn surface(&self, r: &FollowUpRecord) {
        if let Err(e) = self.store.followup_due(&self.owner, &r.id) {
            tracing::warn!("follow-up not marked due: {}", e.message);
            return;
        }
        let _ = self.events.send(MailEvent::FollowUpDue {
            id: r.id.clone(),
            kind: r.kind,
            subject: r.subject.clone(),
            folder: r.folder.clone(),
            uid: r.uid,
        });
        let _ = self.events.send(MailEvent::FollowUpsChanged);
    }
}

/// A Message-ID without its angle brackets and spaces.
fn bare_id(id: &str) -> String {
    id.trim().trim_start_matches('<').trim_end_matches('>').trim().to_string()
}

/// A Message-ID that can go inside a quoted IMAP string as it is.
fn quotable(id: &str) -> bool {
    !id.is_empty() && id.len() <= 900 && id.bytes().all(|b| (0x21..0x7f).contains(&b) && b != b'"' && b != b'\\')
}

fn base_subject(subject: &str) -> String {
    mail_parser::thread_name(subject).trim().to_lowercase()
}

/// `m` answers the reminder's message: it names it, or it is a later message
/// of the conversation from one of its recipients (a reply without links).
fn answers(m: &MessageSummary, r: &FollowUpRecord, id: &str, base: &str, mine: &HashSet<String>, people: &HashSet<String>) -> bool {
    let Some(from) = m.from.first().map(|a| a.email.to_lowercase()) else { return false };
    if from.is_empty() || mine.contains(&from) || m.message_id.as_deref().map(bare_id).as_deref() == Some(id) {
        return false;
    }
    let names = |x: &str| bare_id(x) == id;
    if m.in_reply_to.as_deref().is_some_and(names) || m.references.iter().any(|x| names(x)) {
        return true;
    }
    let unlinked = m.in_reply_to.is_none() && m.references.is_empty();
    m.date > r.sent_at
        && people.contains(&from)
        && !base.is_empty()
        && base_subject(&m.subject) == base
        && (unlinked || crate::threads::is_reply(&m.subject))
}

impl MailClient {
    /// The account's addresses and its identities', lowercase.
    fn own_addresses(&self) -> HashSet<String> {
        let mut mine: HashSet<String> = self.identities().unwrap_or_default().into_iter().map(|i| i.email.to_lowercase()).collect();
        mine.insert(self.account().email.to_lowercase());
        mine
    }

    /// Paths of the folders with `roles` that exist, after `first`, without repeats.
    async fn folders_with(&self, first: &[&str], roles: &[FolderRole]) -> Result<Vec<String>> {
        let mut out: Vec<String> = first.iter().filter(|f| !f.is_empty()).map(|f| f.to_string()).collect();
        for role in roles {
            if let Some(path) = self.role_path(*role).await?
                && !out.contains(&path)
            {
                out.push(path);
            }
        }
        out.dedup();
        Ok(out)
    }

    /// Whether somebody replied to the reminder's message (see the module
    /// documentation). Without a Message-ID nothing can be found: `false`.
    pub async fn has_reply(&self, r: &FollowUpRecord) -> Result<bool> {
        let Some(id) = r.message_id.as_deref().map(bare_id).filter(|id| quotable(id)) else { return Ok(false) };
        let mine = self.own_addresses();
        let people: HashSet<String> = r.people.iter().map(|a| a.email.to_lowercase()).collect();
        let base = base_subject(&r.subject);
        // A day earlier: SINCE has no time and the server's day may differ.
        let since = chrono::DateTime::from_timestamp_millis(r.sent_at - 24 * 3600 * 1000)
            .map(|d| d.format("%Y-%m-%d").to_string())
            .unwrap_or_else(|| "1970-01-01".into());
        let by_subject = (!base.is_empty()).then(|| Filter {
            query: Some(Query::And { terms: vec![Query::Subject { value: base.clone() }, Query::After { date: since }] }),
            ..Filter::default()
        });
        let folders = self.folders_with(&["INBOX"], &[FolderRole::Archive, FolderRole::Snoozed]).await?;
        for folder in folders {
            let command = format!("UID SEARCH UNDELETED OR HEADER In-Reply-To \"<{id}>\" HEADER References \"<{id}>\"");
            let found = with_conn!(self.pool(), true, |conn| {
                let sel = conn.select(&folder).await?;
                if sel.exists == 0 {
                    return Ok(Vec::new());
                }
                let mut uids: Vec<u32> = Vec::new();
                conn.raw_each(&command, |resp| {
                    if let Response::MailboxData(MailboxDatum::Search(list)) = resp {
                        uids.extend_from_slice(list);
                    }
                })
                .await?;
                if let Some(filter) = &by_subject {
                    uids.extend(conn.newest_uids(filter, SUBJECT_MATCHES).await?);
                }
                uids.sort_unstable();
                uids.dedup();
                conn.fetch_summaries(&folder, &uids).await
            });
            match found {
                Ok(list) => {
                    if list.iter().any(|m| answers(m, r, &id, &base, &mine, &people)) {
                        return Ok(true);
                    }
                }
                Err(e) if e.is_connection_error() => return Err(e),
                // A folder that went away (or refused the search): the others decide.
                Err(e) => tracing::debug!("follow-up check skipped {folder}: {}", e.message),
            }
        }
        Ok(false)
    }

    /// Records the "remind me if nobody replies" of a message just sent
    /// (`sent`: its copy in Sent, when saved). The message already went, so
    /// a failure here is only logged.
    pub(crate) fn record_sent_followup(&self, draft: &Draft, message_id: &str, sent: Option<MessageRef>) {
        let Some(ask) = draft.follow_up else { return };
        let now = crate::outbox::now_ms();
        let Some(due) = ask.due(now) else { return };
        let due = due.clamp(now + MIN_AHEAD.as_millis() as i64, now + crate::scheduled::MAX_AHEAD.as_millis() as i64);
        let mut people = draft.to.clone();
        people.extend(draft.cc.iter().cloned());
        people.extend(draft.bcc.iter().cloned());
        let (folder, uid) = sent.map(|s| (s.folder, s.uid)).unwrap_or_default();
        let record = FollowUpRecord {
            id: uuid::Uuid::new_v4().to_string(),
            kind: FollowUpKind::NoReply,
            message_id: Some(bare_id(message_id)).filter(|id| !id.is_empty()),
            folder,
            uid,
            subject: draft.subject.clone(),
            people,
            sent_at: now,
            due_at: due,
            state: FollowUpState::Waiting,
            created_at: now,
        };
        if let Err(e) = self.followups().add(record, now) {
            tracing::warn!("follow-up reminder not kept: {}", e.message);
        }
    }

    /// "Remind me about this": the message at `folder`/`uid` comes up in the
    /// Follow up list at `due_at` (milliseconds since the epoch), where it is.
    pub async fn remind_about(&self, folder: &str, uid: u32, due_at: i64) -> Result<FollowUpItem> {
        let now = crate::outbox::now_ms();
        check_due(due_at, now)?;
        let summary = self
            .summaries(folder, &[uid])
            .await?
            .into_iter()
            .next()
            .ok_or_else(|| Error::not_found("The message no longer exists. It may have been moved or deleted."))?;
        let record = FollowUpRecord {
            id: uuid::Uuid::new_v4().to_string(),
            kind: FollowUpKind::Remind,
            message_id: summary.message_id.as_deref().map(bare_id).filter(|id| !id.is_empty()),
            folder: folder.to_string(),
            uid,
            subject: summary.subject.clone(),
            people: summary.from.clone(),
            sent_at: summary.date,
            due_at,
            state: FollowUpState::Waiting,
            created_at: now,
        };
        self.followups().add(record, now)
    }

    pub fn followup_list(&self) -> Result<Vec<FollowUpItem>> {
        self.followups().list()
    }

    /// Where the reminder's message is now: where it was recorded, else
    /// found by Message-ID there, in Sent, the inbox or Archive. `None` when
    /// it cannot be found (deleted).
    pub async fn locate_followup(&self, id: &str) -> Result<Option<MessageRef>> {
        let r = self.followups().get(id)?;
        if r.uid != 0 && !r.folder.is_empty() {
            let here = self.summaries(&r.folder, &[r.uid]).await.unwrap_or_default();
            if here.first().is_some_and(|s| r.message_id.is_none() || s.message_id.as_deref().map(bare_id) == r.message_id) {
                return Ok(Some(MessageRef { folder: r.folder, uid: r.uid }));
            }
        }
        let Some(message_id) = r.message_id.clone() else { return Ok(None) };
        let folders = self.folders_with(&[r.folder.as_str()], &[FolderRole::Sent, FolderRole::Inbox, FolderRole::Archive]).await?;
        let folders = if folders.iter().any(|f| f == "INBOX") { folders } else { [folders, vec!["INBOX".into()]].concat() };
        for folder in folders {
            let found = with_conn!(self.pool(), true, |conn| {
                let sel = conn.select(&folder).await?;
                if sel.exists == 0 {
                    return Ok(None);
                }
                conn.find_by_message_id(&message_id).await
            });
            match found {
                Ok(Some(uid)) => {
                    let _ = self.store().move_followup(self.owner(), &r.id, &folder, uid);
                    return Ok(Some(MessageRef { folder, uid }));
                }
                Ok(None) => {}
                Err(e) if e.is_connection_error() => return Err(e),
                Err(_) => {}
            }
        }
        Ok(None)
    }
}

/// The `followups.*` methods of `rpc::dispatch`.
pub(crate) async fn dispatch(client: &MailClient, method: &str, p: Value) -> Result<Value> {
    use crate::rpc::{ok, params};
    #[derive(Deserialize)]
    struct Id {
        id: String,
    }
    match method {
        "followups.list" => ok(client.followup_list()?),
        "followups.remind" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                folder: String,
                uid: u32,
                due_at: i64,
            }
            let a: A = params(p)?;
            ok(client.remind_about(&a.folder, a.uid, a.due_at).await?)
        }
        "followups.reschedule" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                id: String,
                due_at: i64,
            }
            let a: A = params(p)?;
            ok(client.followups().reschedule(&a.id, a.due_at, crate::outbox::now_ms())?)
        }
        "followups.delete" => {
            let a: Id = params(p)?;
            client.followups().delete(&a.id)?;
            ok(())
        }
        "followups.locate" => {
            let a: Id = params(p)?;
            ok(client.locate_followup(&a.id).await?)
        }
        _ => Err(Error::not_found(format!("Unknown method: {method}"))),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::scheduled::{Clock, Timers, spawn_loop};
    use parking_lot::Mutex;
    use tokio::sync::watch;

    struct Running {
        followups: Arc<FollowUps>,
        stop: watch::Sender<bool>,
        events: broadcast::Receiver<MailEvent>,
    }

    impl Timers for FollowUps {
        fn run_due(&self, now: i64) -> BoxFuture<'_, Option<i64>> {
            Box::pin(FollowUps::run_due(self, now))
        }
    }

    /// Reminders with their timer loop, as a `MailClient` runs them; `replied`
    /// says whether the check finds a reply (`None`: the server is away).
    fn start(store: &Arc<Store>, replied: Arc<Mutex<Option<bool>>>, checks: Arc<Mutex<u32>>, clock: &Clock) -> Running {
        let (events, rx) = broadcast::channel(64);
        let check = checker(move |_r: FollowUpRecord| {
            *checks.lock() += 1;
            let answer = *replied.lock();
            async move { answer.ok_or_else(|| Error::new(ErrorKind::Network, "The server cannot be reached.")) }
        });
        let followups = Arc::new(FollowUps::new(store.clone(), "me".into(), check, events, Arc::new(Notify::new())));
        let (stop, stop_rx) = watch::channel(false);
        spawn_loop(Arc::downgrade(&followups), followups.wake.clone(), stop_rx, clock.clone());
        Running { followups, stop, events: rx }
    }

    fn record(kind: FollowUpKind, message_id: &str, due_at: i64, now: i64) -> FollowUpRecord {
        FollowUpRecord {
            id: uuid::Uuid::new_v4().to_string(),
            kind,
            message_id: Some(message_id.into()),
            folder: "Sent".into(),
            uid: 7,
            subject: "Proposta".into(),
            people: vec![Address::new(Some("Bob".into()), "bob@example.com")],
            sent_at: now,
            due_at,
            state: FollowUpState::Waiting,
            created_at: now,
        }
    }

    fn due_events(events: &mut broadcast::Receiver<MailEvent>) -> Vec<String> {
        let mut out = Vec::new();
        while let Ok(e) = events.try_recv() {
            if let MailEvent::FollowUpDue { id, .. } = e {
                out.push(id);
            }
        }
        out
    }

    const HOUR: i64 = 3600 * 1000;

    #[tokio::test(start_paused = true)]
    async fn a_reply_drops_the_reminder_silently() {
        let store = Arc::new(Store::memory().unwrap());
        let clock = Clock::default();
        let (replied, checks) = (Arc::new(Mutex::new(Some(true))), Arc::new(Mutex::new(0)));
        let mut r = start(&store, replied, checks.clone(), &clock);
        let now = clock.now();
        let added = r.followups.add(record(FollowUpKind::NoReply, "a@x", now + 3 * 24 * HOUR, now), now).unwrap();
        assert!(!added.due);
        tokio::time::sleep(Duration::from_secs(3 * 24 * 3600 - 60)).await;
        assert_eq!(*checks.lock(), 0, "not before its time");
        tokio::time::sleep(Duration::from_secs(120)).await;
        assert_eq!(*checks.lock(), 1);
        assert!(r.followups.list().unwrap().is_empty(), "dropped");
        assert!(due_events(&mut r.events).is_empty(), "silently");
        r.stop.send_replace(true);
    }

    #[tokio::test(start_paused = true)]
    async fn no_reply_surfaces_and_stays_until_done() {
        let store = Arc::new(Store::memory().unwrap());
        let clock = Clock::default();
        let (replied, checks) = (Arc::new(Mutex::new(Some(false))), Arc::new(Mutex::new(0)));
        let mut r = start(&store, replied, checks.clone(), &clock);
        let now = clock.now();
        let added = r.followups.add(record(FollowUpKind::NoReply, "b@x", now + 24 * HOUR, now), now).unwrap();
        tokio::time::sleep(Duration::from_secs(24 * 3600 + 61)).await;
        assert_eq!(due_events(&mut r.events), vec![added.id.clone()]);
        let list = r.followups.list().unwrap();
        assert_eq!((list.len(), list[0].due), (1, true));
        // Due once: later looks leave it be.
        tokio::time::sleep(Duration::from_secs(600)).await;
        assert_eq!(*checks.lock(), 1);
        assert!(due_events(&mut r.events).is_empty());
        // "Remind me again later" waits again; done removes it.
        let later = clock.now() + 2 * HOUR;
        assert!(!r.followups.reschedule(&added.id, later, clock.now()).unwrap().due);
        tokio::time::sleep(Duration::from_secs(2 * 3600 + 61)).await;
        assert_eq!(due_events(&mut r.events), vec![added.id.clone()]);
        r.followups.delete(&added.id).unwrap();
        assert!(r.followups.list().unwrap().is_empty());
    }

    #[tokio::test(start_paused = true)]
    async fn plain_reminders_surface_without_a_check_and_survive_a_restart() {
        let store = Arc::new(Store::memory().unwrap());
        let clock = Clock::default();
        let (replied, checks) = (Arc::new(Mutex::new(Some(true))), Arc::new(Mutex::new(0)));
        let first = start(&store, replied.clone(), checks.clone(), &clock);
        let now = clock.now();
        let added = first.followups.add(record(FollowUpKind::Remind, "c@x", now + HOUR, now), now).unwrap();
        // The same message again: one reminder, the new time.
        let again = first.followups.add(record(FollowUpKind::Remind, "c@x", now + 2 * HOUR, now), now).unwrap();
        assert_eq!(first.followups.list().unwrap().len(), 1);
        assert_ne!(added.id, again.id);
        first.stop.send_replace(true);
        drop(first);
        tokio::time::sleep(Duration::from_secs(3 * 3600)).await;
        assert_ne!(store.followups("me").unwrap()[0].state, FollowUpState::Due, "nobody signed in: still waiting");
        assert_eq!(store.owners_with_timers().unwrap(), vec!["me".to_string()]);

        let mut second = start(&store, replied, checks.clone(), &clock);
        tokio::time::sleep(Duration::from_millis(10)).await;
        assert_eq!(due_events(&mut second.events), vec![again.id]);
        assert_eq!(*checks.lock(), 0, "no reply check for a plain reminder");
    }

    #[tokio::test(start_paused = true)]
    async fn an_unreachable_server_tries_again_later() {
        let store = Arc::new(Store::memory().unwrap());
        let clock = Clock::default();
        let (replied, checks) = (Arc::new(Mutex::new(None)), Arc::new(Mutex::new(0)));
        let mut r = start(&store, replied.clone(), checks.clone(), &clock);
        let now = clock.now();
        r.followups.add(record(FollowUpKind::NoReply, "d@x", now + HOUR, now), now).unwrap();
        tokio::time::sleep(Duration::from_secs(3600 + 61)).await;
        assert_eq!(*checks.lock(), 1);
        assert!(!r.followups.list().unwrap()[0].due, "not shown: unknown yet");
        *replied.lock() = Some(false);
        tokio::time::sleep(CHECK_RETRY + Duration::from_secs(61)).await;
        assert_eq!(*checks.lock(), 2);
        assert_eq!(due_events(&mut r.events).len(), 1);
    }

    #[test]
    fn times_and_limits() {
        let store = Arc::new(Store::memory().unwrap());
        let (events, _rx) = broadcast::channel(4);
        let f = FollowUps::new(store.clone(), "me".into(), checker(|_| async { Ok(false) }), events, Arc::new(Notify::new()));
        let now = 1_000_000_000_000;
        assert_eq!(f.add(record(FollowUpKind::Remind, "e@x", now + 1000, now), now).unwrap_err().kind, ErrorKind::Invalid);
        assert_eq!(f.add(record(FollowUpKind::Remind, "e@x", now + 6 * 366 * 24 * HOUR, now), now).unwrap_err().kind, ErrorKind::Invalid);
        let ok = f.add(record(FollowUpKind::Remind, "e@x", now + HOUR, now), now).unwrap();
        // Both kinds for one message are kept apart.
        f.add(record(FollowUpKind::NoReply, "e@x", now + HOUR, now), now).unwrap();
        assert_eq!(f.list().unwrap().len(), 2);
        assert_eq!(f.reschedule("nope", now + HOUR, now).unwrap_err().kind, ErrorKind::NotFound);
        assert_eq!(f.get(&ok.id).unwrap().people[0].email, "bob@example.com");
        // Claimed by a client that stopped: tried again later.
        assert_eq!(store.claim_due_followups("me", now + 2 * HOUR).unwrap().len(), 2);
        assert!(store.claim_due_followups("me", now + 2 * HOUR).unwrap().is_empty(), "claimed once");
        store.recover_followups("me", now + 2 * HOUR + crate::store::STALE_CLAIM_MS + 1).unwrap();
        assert_eq!(store.claim_due_followups("me", now + 3 * HOUR).unwrap().len(), 2);
        assert_eq!(FollowUpAsk { at: None, after_ms: Some(10) }.due(5), Some(15));
        assert_eq!(FollowUpAsk { at: Some(3), after_ms: Some(10) }.due(5), Some(3));
        assert_eq!(FollowUpAsk::default().due(5), None);
    }

    #[test]
    fn replies_are_told_apart() {
        let now = 1_700_000_000_000;
        let r = record(FollowUpKind::NoReply, "sent@x", now + HOUR, now);
        let mine: HashSet<String> = ["me@example.com".to_string()].into();
        let people: HashSet<String> = ["bob@example.com".to_string()].into();
        let summary = |from: &str, subject: &str, irt: Option<&str>, refs: &[&str], date: i64| MessageSummary {
            uid: 1,
            folder: "INBOX".into(),
            message_id: Some("other@x".into()),
            subject: subject.into(),
            from: vec![Address::new(None, from)],
            to: vec![],
            cc: vec![],
            date,
            size: 0,
            flags: Default::default(),
            has_attachments: false,
            priority: Default::default(),
            in_reply_to: irt.map(str::to_string),
            references: refs.iter().map(|s| s.to_string()).collect(),
            list_unsubscribe: false,
            snooze: None,
        };
        let base = base_subject(&r.subject);
        let check = |m: &MessageSummary| answers(m, &r, "sent@x", &base, &mine, &people);
        assert!(check(&summary("carol@example.com", "Re: Proposta", Some("<sent@x>"), &[], now + 1)), "names it");
        assert!(check(&summary("carol@example.com", "whatever", None, &["first@x", "sent@x"], now + 1)), "in References");
        assert!(!check(&summary("me@example.com", "Re: Proposta", Some("sent@x"), &[], now + 1)), "my own follow-up");
        assert!(check(&summary("bob@example.com", "RE: Proposta", None, &[], now + 1)), "a reply without links");
        assert!(!check(&summary("bob@example.com", "RE: Proposta", None, &[], now - 1)), "older");
        assert!(!check(&summary("dave@example.com", "RE: Proposta", None, &[], now + 1)), "not a recipient");
        assert!(!check(&summary("bob@example.com", "Re: Outra coisa", None, &[], now + 1)), "another subject");
        assert!(check(&summary("bob@example.com", "Re: Proposta", Some("elsewhere@x"), &[], now + 1)), "a later reply in the conversation");
        assert!(!check(&summary("bob@example.com", "Proposta", Some("elsewhere@x"), &[], now + 1)), "linked elsewhere, not a reply");
        assert!(quotable("abc.123@host") && !quotable("a\"b@x") && !quotable("") && !quotable("a b@x"));
    }
}

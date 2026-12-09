//! Messages scheduled to be sent at a date and time ("schedule send").
//!
//! This extends the outbox (`outbox.rs`) for long waits: where the outbox
//! holds a message in memory for the seconds of "undo send", a scheduled
//! message is written to the store with everything needed to send it
//! without the page — the draft and the bytes of its files, resolved when it
//! was scheduled, since uploads only live 24 hours in memory — and survives
//! restarts. Closing the account (sign-out, expired session) does not send
//! it early: it stays in the store.
//!
//! Every signed-in `MailClient` runs a timer loop ([`spawn_loop`]) that
//! sends what is due through [`Scheduled::run_due`]. Each message is
//! claimed in the store before it goes out, so several clients of the same
//! owner (two browser sessions) never send it twice. The web server only
//! has the password while a session exists, so a message whose time passed
//! with nobody signed in goes out at the next sign-in; the desktop keeps its
//! accounts signed in and signs in those with scheduled messages at startup.

use std::sync::{Arc, Weak};
use std::time::Duration;

use futures::future::BoxFuture;
use tokio::sync::{Notify, broadcast, watch};

use crate::compose::ResolvedAttachment;
use crate::error::{Error, ErrorKind, Result};
use crate::model::{AttachmentSource, Draft, DraftAttachment, MailEvent, OutboxStatus, ScheduledItem, SendResult};
use crate::store::{ScheduledRecord, ScheduledState, Store};

/// Most messages waiting per account.
pub const MAX_SCHEDULED: usize = 200;
/// How far ahead a message can be scheduled.
pub const MAX_AHEAD: Duration = Duration::from_secs(5 * 366 * 24 * 3600);
/// After a failure that may pass (the server could not be reached), the
/// next try comes this much later...
pub const RETRY_AFTER: Duration = Duration::from_secs(5 * 60);
/// ...at most this many times in all.
pub const MAX_ATTEMPTS: u32 = 4;
/// The timer loop looks at the store at least this often, so messages
/// scheduled by another session of the same owner are not missed.
pub const MAX_NAP: Duration = Duration::from_secs(60);
const MIN_NAP: Duration = Duration::from_millis(250);

/// Sends a scheduled message: `(draft, files, save_copy)`.
pub type SendFn = Arc<dyn Fn(Draft, Vec<ResolvedAttachment>, bool) -> BoxFuture<'static, Result<SendResult>> + Send + Sync>;

/// A [`SendFn`] from an async function or closure.
pub fn sender<F, Fut>(f: F) -> SendFn
where
    F: Fn(Draft, Vec<ResolvedAttachment>, bool) -> Fut + Send + Sync + 'static,
    Fut: std::future::Future<Output = Result<SendResult>> + Send + 'static,
{
    Arc::new(move |draft, files, save_copy| Box::pin(f(draft, files, save_copy)))
}

/// Milliseconds since the epoch that follow tokio's clock as well as the
/// system's: the later of the two. In production they agree (and the system
/// clock wins after the machine slept); in tests with paused time the
/// tokio clock moves the timers forward.
#[derive(Clone)]
pub struct Clock {
    wall: i64,
    at: tokio::time::Instant,
}

impl Default for Clock {
    fn default() -> Self {
        Clock { wall: chrono::Utc::now().timestamp_millis(), at: tokio::time::Instant::now() }
    }
}

impl Clock {
    pub fn now(&self) -> i64 {
        let ticked = self.wall + self.at.elapsed().as_millis() as i64;
        chrono::Utc::now().timestamp_millis().max(ticked)
    }
}

/// Something with timed work: runs what is due at `now` and says when to
/// look again (milliseconds since the epoch), if anything waits.
pub trait Timers: Send + Sync + 'static {
    fn run_due(&self, now: i64) -> BoxFuture<'_, Option<i64>>;
}

/// Runs `target`'s timers until `stop` turns true or `target` is gone:
/// right away (overdue work at sign-in), then at the next due time, when
/// `wake` is notified (something was scheduled), and at least every
/// [`MAX_NAP`].
pub fn spawn_loop<T: Timers>(target: Weak<T>, wake: Arc<Notify>, mut stop: watch::Receiver<bool>, clock: Clock) {
    tokio::spawn(async move {
        loop {
            if *stop.borrow() {
                return;
            }
            let Some(t) = target.upgrade() else { return };
            let next = t.run_due(clock.now()).await;
            drop(t);
            let wait = match next {
                Some(at) => Duration::from_millis(at.saturating_sub(clock.now()).max(0) as u64).clamp(MIN_NAP, MAX_NAP),
                None => MAX_NAP,
            };
            tokio::select! {
                _ = tokio::time::sleep(wait) => {}
                _ = wake.notified() => {}
                changed = stop.changed() => if changed.is_err() || *stop.borrow() { return },
            }
        }
    });
}

/// The scheduled messages of one owner.
pub struct Scheduled {
    store: Arc<Store>,
    owner: String,
    send: SendFn,
    events: broadcast::Sender<MailEvent>,
    /// Wakes the timer loop when something was scheduled or rescheduled.
    pub wake: Arc<Notify>,
}

fn item(r: &ScheduledRecord) -> ScheduledItem {
    let mut recipients = r.draft.to.clone();
    recipients.extend(r.draft.cc.iter().cloned());
    recipients.extend(r.draft.bcc.iter().cloned());
    ScheduledItem {
        id: r.id.clone(),
        send_at: r.send_at,
        status: match r.state {
            ScheduledState::Waiting => OutboxStatus::Waiting,
            ScheduledState::Sending => OutboxStatus::Sending,
            ScheduledState::Failed => OutboxStatus::Failed,
        },
        subject: r.draft.subject.clone(),
        recipients,
        files: r.draft.attachments.len() as u32,
        // A retry still waiting shows why the last try failed.
        error: r.error.clone(),
    }
}

impl Scheduled {
    pub fn new(store: Arc<Store>, owner: String, send: SendFn, events: broadcast::Sender<MailEvent>) -> Self {
        Scheduled { store, owner, send, events, wake: Arc::new(Notify::new()) }
    }

    fn changed(&self) {
        let _ = self.events.send(MailEvent::ScheduledChanged);
        self.wake.notify_one();
    }

    /// Keeps `draft` with its resolved `files` (in the order of its
    /// attachments) to be sent at `send_at`, milliseconds since the epoch;
    /// a time already past sends at the next look. The caller has checked
    /// the message.
    pub fn create(
        &self,
        mut draft: Draft,
        files: Vec<ResolvedAttachment>,
        save_copy: bool,
        send_at: i64,
        now: i64,
    ) -> Result<ScheduledItem> {
        if send_at > now + MAX_AHEAD.as_millis() as i64 {
            return Err(Error::invalid("Pick a date within the next five years."));
        }
        // The key may be locked when the time comes, and the message would
        // wait unencrypted in the store: OpenPGP messages are sent now.
        if !draft.pgp.is_off() {
            return Err(Error::invalid("Signed or encrypted messages cannot be scheduled. Send them now.").with_detail("pgp-scheduled"));
        }
        let waiting = self.store.scheduled(&self.owner)?.iter().filter(|r| r.state != ScheduledState::Failed).count();
        if waiting >= MAX_SCHEDULED {
            return Err(Error::new(ErrorKind::TooLarge, format!("At most {MAX_SCHEDULED} messages can wait to be sent.")));
        }
        // The files travel as bytes; the draft keeps what describes them.
        draft.attachments = files
            .iter()
            .map(|f| DraftAttachment {
                source: AttachmentSource::Upload { id: String::new() },
                filename: f.filename.clone(),
                content_type: f.content_type.clone(),
                size: f.bytes.len() as u64,
                inline: f.inline,
                content_id: f.content_id.clone(),
            })
            .collect();
        // The copy in Drafts was removed when it was scheduled.
        draft.draft_ref = None;
        let record = ScheduledRecord {
            id: uuid::Uuid::new_v4().to_string(),
            send_at,
            retry_at: 0,
            attempts: 0,
            state: ScheduledState::Waiting,
            save_copy,
            draft,
            error: None,
        };
        let bytes: Vec<Vec<u8>> = files.into_iter().map(|f| f.bytes).collect();
        self.store.add_scheduled(&self.owner, &record, &bytes)?;
        self.changed();
        Ok(item(&record))
    }

    /// The scheduled messages, the next to go first.
    pub fn list(&self) -> Result<Vec<ScheduledItem>> {
        Ok(self.store.scheduled(&self.owner)?.iter().map(item).collect())
    }

    /// Takes a message back before it goes out (or after it failed): the
    /// draft as it was scheduled and its files, in the order of its
    /// attachments.
    pub fn take(&self, id: &str) -> Result<(Draft, Vec<ResolvedAttachment>)> {
        let (record, bytes) = self.store.take_scheduled(&self.owner, id)?;
        self.changed();
        Ok(Self::with_files(record.draft, bytes))
    }

    /// A message and its files as `take` would return them, left in place
    /// (so a cancel that fails half-way loses nothing).
    pub fn peek(&self, id: &str) -> Result<(Draft, Vec<ResolvedAttachment>)> {
        let record = self
            .store
            .scheduled(&self.owner)?
            .into_iter()
            .find(|r| r.id == id)
            .ok_or_else(|| Error::not_found("The message was already sent."))?;
        if record.state == ScheduledState::Sending {
            return Err(Error::invalid("The message is being sent."));
        }
        let bytes = self.store.scheduled_files(&self.owner, id)?;
        Ok(Self::with_files(record.draft, bytes))
    }

    /// Changes when a message goes out; a failed one waits again.
    pub fn reschedule(&self, id: &str, send_at: i64, now: i64) -> Result<ScheduledItem> {
        if send_at > now + MAX_AHEAD.as_millis() as i64 {
            return Err(Error::invalid("Pick a date within the next five years."));
        }
        self.store.reschedule(&self.owner, id, send_at)?;
        self.changed();
        self.store
            .scheduled(&self.owner)?
            .iter()
            .find(|r| r.id == id)
            .map(item)
            .ok_or_else(|| Error::not_found("The message was already sent."))
    }

    fn with_files(draft: Draft, bytes: Vec<Vec<u8>>) -> (Draft, Vec<ResolvedAttachment>) {
        let files = draft
            .attachments
            .iter()
            .zip(bytes)
            .map(|(a, bytes)| ResolvedAttachment {
                filename: a.filename.clone(),
                content_type: a.content_type.clone(),
                bytes,
                inline: a.inline,
                content_id: a.content_id.clone(),
            })
            .collect();
        (draft, files)
    }

    /// Sends every message due at `now`, one after the other, and returns
    /// when the next one is due.
    pub async fn run_due(&self, now: i64) -> Option<i64> {
        let interrupted =
            Error::new(ErrorKind::Network, "Sending was interrupted. The message may have been sent; check Sent before sending it again.");
        if let Ok(n) = self.store.recover_scheduled(&self.owner, now, &interrupted)
            && n > 0
        {
            let _ = self.events.send(MailEvent::ScheduledChanged);
        }
        let due = self.store.due_scheduled(&self.owner, now).unwrap_or_default();
        for id in due {
            let Ok(Some(record)) = self.store.claim_scheduled(&self.owner, &id, now) else { continue };
            self.deliver(record, now).await;
        }
        self.store.next_scheduled(&self.owner).ok().flatten()
    }

    async fn deliver(&self, record: ScheduledRecord, now: i64) {
        let bytes = match self.store.scheduled_files(&self.owner, &record.id) {
            Ok(b) => b,
            Err(e) => {
                let _ = self.store.fail_scheduled(&self.owner, &record.id, &e, None);
                return;
            }
        };
        let subject = record.draft.subject.clone();
        let (draft, files) = Self::with_files(record.draft, bytes);
        let event = match (self.send)(draft, files, record.save_copy).await {
            Ok(result) => {
                if let Err(e) = self.store.delete_scheduled(&self.owner, &record.id) {
                    tracing::warn!("sent scheduled message not removed: {}", e.message);
                }
                MailEvent::ScheduledSent { id: record.id, subject, result }
            }
            Err(error) => {
                let passing = error.is_connection_error() && record.attempts + 1 < MAX_ATTEMPTS;
                tracing::warn!(passing, "scheduled message not sent: {}", error.detail.as_deref().unwrap_or(&error.message));
                let retry = passing.then(|| now + RETRY_AFTER.as_millis() as i64);
                let _ = self.store.fail_scheduled(&self.owner, &record.id, &error, retry);
                if passing { MailEvent::ScheduledChanged } else { MailEvent::ScheduledFailed { id: record.id, subject, error } }
            }
        };
        let _ = self.events.send(event);
        let _ = self.events.send(MailEvent::ScheduledChanged);
    }
}

impl Timers for Scheduled {
    fn run_due(&self, now: i64) -> BoxFuture<'_, Option<i64>> {
        Box::pin(Scheduled::run_due(self, now))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::model::Address;
    use parking_lot::Mutex;

    type Log = Arc<Mutex<Vec<(String, usize, bool)>>>;

    fn draft(subject: &str) -> Draft {
        Draft { subject: subject.into(), to: vec![Address::new(None, "bob@example.com")], ..Default::default() }
    }

    fn file(name: &str, bytes: &[u8]) -> ResolvedAttachment {
        ResolvedAttachment {
            filename: name.into(),
            content_type: "application/pdf".into(),
            bytes: bytes.to_vec(),
            inline: false,
            content_id: None,
        }
    }

    fn ok_sender(log: Log) -> SendFn {
        sender(move |d: Draft, files: Vec<ResolvedAttachment>, save_copy| {
            log.lock().push((d.subject.clone(), files.iter().map(|f| f.bytes.len()).sum(), save_copy));
            async move { Ok(SendResult { message_id: format!("{}@test", d.subject), saved: true, warnings: Vec::new() }) }
        })
    }

    struct Running {
        scheduled: Arc<Scheduled>,
        stop: watch::Sender<bool>,
        events: broadcast::Receiver<MailEvent>,
    }

    /// A scheduler with its timer loop, as a `MailClient` runs it.
    fn start(store: &Arc<Store>, send: SendFn, clock: &Clock) -> Running {
        let (events, rx) = broadcast::channel(64);
        let scheduled = Arc::new(Scheduled::new(store.clone(), "me".into(), send, events));
        let (stop, stop_rx) = watch::channel(false);
        spawn_loop(Arc::downgrade(&scheduled), scheduled.wake.clone(), stop_rx, clock.clone());
        Running { scheduled, stop, events: rx }
    }

    fn secs(clock: &Clock, s: i64) -> i64 {
        clock.now() + s * 1000
    }

    #[tokio::test(start_paused = true)]
    async fn sends_at_the_time_with_its_files() {
        let store = Arc::new(Store::memory().unwrap());
        let log: Log = Arc::default();
        let clock = Clock::default();
        let mut r = start(&store, ok_sender(log.clone()), &clock);
        let mut d = draft("Amanhã");
        d.draft_ref = Some(crate::model::MessageRef { folder: "Drafts".into(), uid: 3 });
        let item = r
            .scheduled
            .create(d, vec![file("a.pdf", b"%PDF-1"), file("b.pdf", b"%PDF-22")], false, secs(&clock, 3600), clock.now())
            .unwrap();
        assert_eq!((item.status, item.files, item.recipients.len()), (OutboxStatus::Waiting, 2, 1));

        tokio::time::sleep(Duration::from_secs(3599)).await;
        assert!(log.lock().is_empty(), "not before its time");
        tokio::time::sleep(Duration::from_secs(2)).await;
        assert_eq!(*log.lock(), vec![("Amanhã".to_string(), 13, false)]);
        assert!(r.scheduled.list().unwrap().is_empty());
        assert!(store.scheduled_files("me", &item.id).unwrap().is_empty(), "files forgotten after sending");
        let mut sent = false;
        while let Ok(e) = r.events.try_recv() {
            if let MailEvent::ScheduledSent { id, subject, .. } = e {
                assert_eq!((id.as_str(), subject.as_str()), (item.id.as_str(), "Amanhã"));
                sent = true;
            }
        }
        assert!(sent);
        r.stop.send_replace(true);
    }

    #[tokio::test(start_paused = true)]
    async fn survive_a_restart_and_overdue_ones_go_at_start() {
        let store = Arc::new(Store::memory().unwrap());
        let clock = Clock::default();
        let log: Log = Arc::default();
        // Scheduled, then the client closes (sign-out): nothing is sent early.
        let first = start(&store, ok_sender(log.clone()), &clock);
        first.scheduled.create(draft("Depois"), vec![file("x.bin", &[7; 100])], true, secs(&clock, 600), clock.now()).unwrap();
        first.scheduled.create(draft("Atrasada"), vec![], true, secs(&clock, 60), clock.now()).unwrap();
        first.stop.send_replace(true);
        drop(first);
        tokio::time::sleep(Duration::from_secs(120)).await;
        assert!(log.lock().is_empty(), "nobody signed in: nothing sent");
        assert_eq!(store.scheduled("me").unwrap().len(), 2);

        // Signing in again: the overdue one goes at once, the other at its time.
        let second = start(&store, ok_sender(log.clone()), &clock);
        tokio::time::sleep(Duration::from_millis(10)).await;
        assert_eq!(log.lock().iter().map(|l| l.0.as_str()).collect::<Vec<_>>(), vec!["Atrasada"]);
        tokio::time::sleep(Duration::from_secs(481)).await;
        assert_eq!(log.lock().last().map(|l| (l.0.as_str(), l.1)), Some(("Depois", 100)));
        assert!(second.scheduled.list().unwrap().is_empty());
    }

    #[tokio::test(start_paused = true)]
    async fn two_clients_of_one_owner_send_once() {
        let store = Arc::new(Store::memory().unwrap());
        let clock = Clock::default();
        let log: Log = Arc::default();
        let a = start(&store, ok_sender(log.clone()), &clock);
        let b = start(&store, ok_sender(log.clone()), &clock);
        a.scheduled.create(draft("Uma vez"), vec![], true, secs(&clock, 30), clock.now()).unwrap();
        // b learns of it within a minute, at the latest.
        tokio::time::sleep(Duration::from_secs(200)).await;
        assert_eq!(log.lock().len(), 1);
        drop((a, b));
    }

    #[tokio::test(start_paused = true)]
    async fn cancel_and_reschedule() {
        let store = Arc::new(Store::memory().unwrap());
        let clock = Clock::default();
        let log: Log = Arc::default();
        let r = start(&store, ok_sender(log.clone()), &clock);
        let mut d = draft("Cancelada");
        d.cc = vec![Address::new(Some("Carol".into()), "carol@example.com")];
        d.html = Some("<p>Oi</p>".into());
        let item = r.scheduled.create(d, vec![file("a.pdf", b"%PDF")], true, secs(&clock, 60), clock.now()).unwrap();
        let other = r.scheduled.create(draft("Remarcada"), vec![], true, secs(&clock, 60), clock.now()).unwrap();
        let (back, files) = r.scheduled.take(&item.id).unwrap();
        assert_eq!(
            (back.subject.as_str(), back.cc[0].email.as_str(), back.html.as_deref()),
            ("Cancelada", "carol@example.com", Some("<p>Oi</p>"))
        );
        assert_eq!((files.len(), files[0].filename.as_str(), files[0].bytes.as_slice()), (1, "a.pdf", &b"%PDF"[..]));
        assert_eq!(r.scheduled.take(&item.id).unwrap_err().kind, ErrorKind::NotFound);

        let moved = r.scheduled.reschedule(&other.id, secs(&clock, 3600), clock.now()).unwrap();
        assert!(moved.send_at > other.send_at);
        tokio::time::sleep(Duration::from_secs(120)).await;
        assert!(log.lock().is_empty(), "neither the cancelled nor the moved one went");
        tokio::time::sleep(Duration::from_secs(3600)).await;
        assert_eq!(log.lock().len(), 1);
        assert!(r.scheduled.create(draft("Longe"), vec![], true, secs(&clock, 6 * 366 * 24 * 3600), clock.now()).is_err());
    }

    #[tokio::test(start_paused = true)]
    async fn failures_retry_when_the_server_is_away_then_stay() {
        let store = Arc::new(Store::memory().unwrap());
        let clock = Clock::default();
        let tries = Arc::new(Mutex::new(0u32));
        let counted = tries.clone();
        let send = sender(move |_d: Draft, _f, _s| {
            *counted.lock() += 1;
            async move { Err::<SendResult, _>(Error::new(ErrorKind::Network, "The server cannot be reached.")) }
        });
        let mut r = start(&store, send, &clock);
        let item = r.scheduled.create(draft("Sem rede"), vec![], true, secs(&clock, 10), clock.now()).unwrap();
        tokio::time::sleep(Duration::from_secs(11)).await;
        assert_eq!(*tries.lock(), 1);
        let listed = r.scheduled.list().unwrap();
        assert_eq!(listed[0].status, OutboxStatus::Waiting, "tried again later");
        tokio::time::sleep(RETRY_AFTER * MAX_ATTEMPTS + Duration::from_secs(120)).await;
        assert_eq!(*tries.lock(), MAX_ATTEMPTS);
        let listed = r.scheduled.list().unwrap();
        assert_eq!((listed[0].status, listed[0].error.as_ref().map(|e| e.kind)), (OutboxStatus::Failed, Some(ErrorKind::Network)));
        let mut failed = false;
        while let Ok(e) = r.events.try_recv() {
            failed |= matches!(e, MailEvent::ScheduledFailed { ref id, .. } if *id == item.id);
        }
        assert!(failed);
        // A failed message can be reopened, or given a new time.
        r.scheduled.reschedule(&item.id, secs(&clock, 60), clock.now()).unwrap();
        assert_eq!(r.scheduled.list().unwrap()[0].status, OutboxStatus::Waiting);
        assert!(r.scheduled.take(&item.id).is_ok());
    }

    #[test]
    fn a_send_cut_short_becomes_a_failure() {
        let store = Store::memory().unwrap();
        let record = ScheduledRecord {
            id: "x".into(),
            send_at: 1000,
            retry_at: 0,
            attempts: 0,
            state: ScheduledState::Waiting,
            save_copy: true,
            draft: draft("Cortada"),
            error: None,
        };
        store.add_scheduled("me", &record, &[]).unwrap();
        assert!(store.claim_scheduled("me", "x", 500).unwrap().is_none(), "not due yet");
        assert!(store.claim_scheduled("me", "x", 2000).unwrap().is_some());
        assert!(store.claim_scheduled("me", "x", 2000).unwrap().is_none(), "claimed once");
        assert_eq!(store.take_scheduled("me", "x").unwrap_err().kind, ErrorKind::Invalid, "not while sending");
        let err = Error::new(ErrorKind::Network, "cut");
        assert_eq!(store.recover_scheduled("me", 3000, &err).unwrap(), 0, "a recent claim stays");
        assert_eq!(store.recover_scheduled("me", 2000 + crate::store::STALE_CLAIM_MS + 1, &err).unwrap(), 1);
        assert_eq!(store.scheduled("me").unwrap()[0].state, ScheduledState::Failed);
        assert_eq!(store.owners_with_timers().unwrap(), Vec::<String>::new());
    }
}

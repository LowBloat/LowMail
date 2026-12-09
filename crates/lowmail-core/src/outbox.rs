//! Messages held before they go out ("undo send").
//!
//! Every held message gets a tokio timer. When it fires, the message is
//! handed to the delivery function (`MailClient::send`: SMTP, copy in Sent,
//! draft removed, original flagged) and the outcome reaches the UI as a
//! `MailEvent`. Until then `cancel` hands the message back untouched, and
//! `flush` (run when the account closes) sends whatever is still waiting.
//!
//! The outbox lives in the engine, not in the page, so closing a browser tab
//! or the desktop window neither loses a held message nor sends it early.
//! It is kept in memory for now; see "Outbox" in docs/architecture.md for how
//! scheduled sending extends it.

use std::collections::HashMap;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use futures::future::BoxFuture;
use parking_lot::Mutex;
use tokio::sync::{Notify, broadcast, watch};

use crate::error::{Error, ErrorKind, Result};
use crate::model::{Draft, MailEvent, OutboxItem, OutboxStatus, SendResult};

/// Longest hold while the outbox lives only in memory.
pub const MAX_HOLD: Duration = Duration::from_secs(5 * 60);
/// Messages waiting or on their way at once per account.
pub const MAX_ITEMS: usize = 50;
/// Failed messages kept per account; past this the oldest is forgotten.
const MAX_FAILED: usize = 50;
/// Failed messages nobody reopened or dismissed are forgotten after this
/// (their copy in Drafts, when there is one, stays).
const FAILED_TTL: Duration = Duration::from_secs(24 * 3600);
/// Longest a flush waits for its sends, all of them together.
pub const FLUSH_TIMEOUT: Duration = Duration::from_secs(120);

/// Why a held message was not sent. `rescued` is the message as saved in
/// Drafts (with its `draft_ref`), when that worked.
pub struct Failure {
    pub error: Error,
    /// Boxed: a `Draft` is large and travels in an `Err`.
    pub rescued: Option<Box<Draft>>,
}

pub type Delivered = std::result::Result<SendResult, Failure>;

/// Sends a held message: `(draft, save_copy)`.
pub type Deliver = Arc<dyn Fn(Draft, bool) -> BoxFuture<'static, Delivered> + Send + Sync>;

/// A `Deliver` from an async function or closure.
pub fn deliver<F, Fut>(f: F) -> Deliver
where
    F: Fn(Draft, bool) -> Fut + Send + Sync + 'static,
    Fut: std::future::Future<Output = Delivered> + Send + 'static,
{
    Arc::new(move |draft, save_copy| Box::pin(f(draft, save_copy)))
}

enum State {
    /// The timer task waits on this; notified when the entry leaves early.
    Waiting(Arc<Notify>),
    Sending,
    Failed {
        error: Error,
        saved_in_drafts: bool,
        at: tokio::time::Instant,
    },
}

struct Entry {
    draft: Draft,
    save_copy: bool,
    send_at: i64,
    state: State,
}

impl Entry {
    fn item(&self, id: &str) -> OutboxItem {
        let mut recipients = self.draft.to.clone();
        recipients.extend(self.draft.cc.iter().cloned());
        recipients.extend(self.draft.bcc.iter().cloned());
        let (status, error, saved_in_drafts) = match &self.state {
            State::Waiting(_) => (OutboxStatus::Waiting, None, false),
            State::Sending => (OutboxStatus::Sending, None, false),
            State::Failed { error, saved_in_drafts, .. } => (OutboxStatus::Failed, Some(error.clone()), *saved_in_drafts),
        };
        OutboxItem {
            id: id.to_string(),
            send_at: self.send_at,
            wait_ms: match self.state {
                State::Waiting(_) => self.send_at.saturating_sub(now_ms()).max(0) as u64,
                _ => 0,
            },
            status,
            subject: self.draft.subject.clone(),
            recipients,
            error,
            saved_in_drafts,
        }
    }
}

struct Inner {
    entries: Mutex<HashMap<String, Entry>>,
    deliver: Deliver,
    events: broadcast::Sender<MailEvent>,
    /// Deliveries in flight, so `flush` can wait for them.
    sending: watch::Sender<usize>,
    closed: AtomicBool,
}

/// The held messages of one account.
#[derive(Clone)]
pub struct Outbox(Arc<Inner>);

/// Milliseconds since the epoch.
pub fn now_ms() -> i64 {
    chrono::Utc::now().timestamp_millis()
}

impl Outbox {
    pub fn new(deliver: Deliver, events: broadcast::Sender<MailEvent>) -> Self {
        let (sending, _) = watch::channel(0);
        Outbox(Arc::new(Inner { entries: Mutex::new(HashMap::new()), deliver, events, sending, closed: AtomicBool::new(false) }))
    }

    /// Holds `draft` until `send_at` (milliseconds since the epoch; a time
    /// in the past sends at once). The caller has checked the message.
    pub fn hold(&self, draft: Draft, save_copy: bool, send_at: i64) -> Result<OutboxItem> {
        if self.0.closed.load(Ordering::SeqCst) {
            return Err(Error::invalid("The account is closing. Send the message again."));
        }
        let now = now_ms();
        let wait = Duration::from_millis(send_at.saturating_sub(now).max(0) as u64);
        if wait > MAX_HOLD {
            return Err(Error::invalid(format!("A message can be held for at most {} minutes.", MAX_HOLD.as_secs() / 60)));
        }
        let id = uuid::Uuid::new_v4().to_string();
        let wake = Arc::new(Notify::new());
        let item = {
            let mut entries = self.0.entries.lock();
            entries.retain(|_, e| !matches!(e.state, State::Failed { at, .. } if at.elapsed() > FAILED_TTL));
            // Failed messages wait for the user, not for the server: they do
            // not take the place of new ones.
            if entries.values().filter(|e| !matches!(e.state, State::Failed { .. })).count() >= MAX_ITEMS {
                return Err(Error::new(ErrorKind::TooLarge, "Too many messages are waiting to be sent. Try again in a moment."));
            }
            let entry = Entry { draft, save_copy, send_at: send_at.max(now), state: State::Waiting(wake.clone()) };
            let item = entry.item(&id);
            entries.insert(id.clone(), entry);
            item
        };
        let outbox = self.clone();
        tokio::spawn(async move {
            tokio::select! {
                _ = tokio::time::sleep(wait) => {}
                _ = wake.notified() => {}
            }
            outbox.fire(&id).await;
        });
        Ok(item)
    }

    /// Takes a message back before it goes out, or after it failed.
    pub fn cancel(&self, id: &str) -> Result<Draft> {
        let mut entries = self.0.entries.lock();
        match entries.get(id).map(|e| &e.state) {
            None => Err(Error::not_found("The message was already sent.")),
            Some(State::Sending) => Err(Error::invalid("The message is already being sent.")),
            Some(_) => {
                let entry = entries.remove(id).expect("checked above");
                if let State::Waiting(wake) = &entry.state {
                    wake.notify_one();
                }
                Ok(entry.draft)
            }
        }
    }

    /// Forgets a failed message the user has seen (its copy in Drafts, when
    /// there is one, stays). A message still waiting is not touched.
    pub fn dismiss(&self, id: &str) -> Result<()> {
        let mut entries = self.0.entries.lock();
        match entries.get(id).map(|e| &e.state) {
            None => Ok(()),
            Some(State::Failed { .. }) => {
                entries.remove(id);
                Ok(())
            }
            Some(_) => Err(Error::invalid("The message has not been sent yet.")),
        }
    }

    /// The held messages, the next to go first.
    pub fn list(&self) -> Vec<OutboxItem> {
        let mut items: Vec<OutboxItem> = self.0.entries.lock().iter().map(|(id, e)| e.item(id)).collect();
        items.sort_by_key(|i| i.send_at);
        items
    }

    /// Messages still to be sent (waiting or on their way).
    pub fn pending(&self) -> usize {
        self.0.entries.lock().values().filter(|e| matches!(e.state, State::Waiting(_) | State::Sending)).count()
    }

    /// Sends the message `id` if it is still waiting.
    async fn fire(&self, id: &str) {
        if let Some((draft, save_copy)) = self.claim(id) {
            self.send_claimed(id, draft, save_copy).await;
        }
    }

    /// Marks the message `id` as on its way, if it is still waiting, and
    /// counts it as in flight before any await, so a flush that follows
    /// always waits for it.
    fn claim(&self, id: &str) -> Option<(Draft, bool)> {
        let mut entries = self.0.entries.lock();
        let entry = entries.get_mut(id)?;
        let State::Waiting(wake) = &entry.state else { return None };
        // The timer task may still be asleep when `flush` sends early.
        wake.notify_one();
        entry.state = State::Sending;
        self.0.sending.send_modify(|n| *n += 1);
        Some((entry.draft.clone(), entry.save_copy))
    }

    /// Sends a claimed message and reports the outcome.
    async fn send_claimed(&self, id: &str, draft: Draft, save_copy: bool) {
        let subject = draft.subject.clone();
        let event = match (self.0.deliver)(draft, save_copy).await {
            Ok(result) => {
                self.0.entries.lock().remove(id);
                MailEvent::OutboxSent { id: id.to_string(), subject, result }
            }
            Err(failure) => {
                let saved_in_drafts = failure.rescued.is_some();
                tracing::warn!(
                    saved_in_drafts,
                    "held message not sent: {}",
                    failure.error.detail.as_deref().unwrap_or(&failure.error.message)
                );
                let mut entries = self.0.entries.lock();
                if let Some(entry) = entries.get_mut(id) {
                    if let Some(rescued) = failure.rescued {
                        entry.draft = *rescued;
                    }
                    entry.state = State::Failed { error: failure.error.clone(), saved_in_drafts, at: tokio::time::Instant::now() };
                }
                let mut failed: Vec<(String, tokio::time::Instant)> = entries
                    .iter()
                    .filter_map(|(k, e)| match e.state {
                        State::Failed { at, .. } => Some((k.clone(), at)),
                        _ => None,
                    })
                    .collect();
                if failed.len() > MAX_FAILED {
                    failed.sort_by_key(|(_, at)| *at);
                    for (old, _) in &failed[..failed.len() - MAX_FAILED] {
                        entries.remove(old);
                    }
                }
                drop(entries);
                MailEvent::OutboxFailed { id: id.to_string(), subject, error: failure.error, saved_in_drafts }
            }
        };
        let _ = self.0.events.send(event);
        self.0.sending.send_modify(|n| *n = n.saturating_sub(1));
    }

    /// Sends every waiting message now and refuses new ones: the account is
    /// closing (sign-out, expired session, quitting).
    pub async fn close(&self) {
        self.set_open(false);
        self.flush().await;
    }

    /// Accepts new messages again (`false` refuses them, as `close` does,
    /// without sending anything): the desktop stops holding messages while
    /// an update installs and starts again if the install fails.
    pub fn set_open(&self, open: bool) {
        self.0.closed.store(!open, Ordering::SeqCst);
    }

    /// Sends every waiting message now, all at once, and waits for them and
    /// for sends already on their way, at most `FLUSH_TIMEOUT` in all. The
    /// sends run in their own tasks, so one that outlasts the wait still
    /// finishes and reports.
    pub async fn flush(&self) {
        let mut waiting: Vec<(String, i64)> = self
            .0
            .entries
            .lock()
            .iter()
            .filter(|(_, e)| matches!(e.state, State::Waiting(_)))
            .map(|(id, e)| (id.clone(), e.send_at))
            .collect();
        waiting.sort_by_key(|(_, at)| *at);
        for (id, _) in waiting {
            if let Some((draft, save_copy)) = self.claim(&id) {
                let outbox = self.clone();
                tokio::spawn(async move { outbox.send_claimed(&id, draft, save_copy).await });
            }
        }
        let mut idle = self.0.sending.subscribe();
        if tokio::time::timeout(FLUSH_TIMEOUT, idle.wait_for(|n| *n == 0)).await.is_err() {
            tracing::warn!("held messages still sending after {} s", FLUSH_TIMEOUT.as_secs());
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::model::{Address, MessageRef};
    use tokio::time::Instant;

    type Log = Arc<Mutex<Vec<String>>>;

    fn draft(subject: &str) -> Draft {
        Draft { subject: subject.into(), to: vec![Address::new(None, "bob@example.com")], ..Default::default() }
    }

    fn ok_outbox() -> (Outbox, Log, broadcast::Receiver<MailEvent>) {
        let log: Log = Arc::default();
        let sent = log.clone();
        let send = deliver(move |d: Draft, _| {
            sent.lock().push(d.subject.clone());
            async move { Ok(SendResult { message_id: format!("{}@test", d.subject), saved: true, warnings: Vec::new() }) }
        });
        let (events, rx) = broadcast::channel(16);
        (Outbox::new(send, events), log, rx)
    }

    fn in_secs(s: i64) -> i64 {
        now_ms() + s * 1000
    }

    #[tokio::test(start_paused = true)]
    async fn sent_after_the_delay() {
        let (outbox, log, mut events) = ok_outbox();
        let item = outbox.hold(draft("Oi"), true, in_secs(10)).unwrap();
        assert_eq!(item.status, OutboxStatus::Waiting);
        assert_eq!(outbox.pending(), 1);

        tokio::time::sleep(Duration::from_secs(9)).await;
        assert!(log.lock().is_empty(), "not before the delay");
        assert_eq!(outbox.list().len(), 1);

        tokio::time::sleep(Duration::from_secs(2)).await;
        assert_eq!(*log.lock(), vec!["Oi".to_string()]);
        assert!(outbox.list().is_empty());
        match events.try_recv().unwrap() {
            MailEvent::OutboxSent { id, subject, result } => {
                assert_eq!(id, item.id);
                assert_eq!(subject, "Oi");
                assert_eq!(result.message_id, "Oi@test");
            }
            other => panic!("unexpected event {other:?}"),
        }
        // Too late to take it back.
        assert_eq!(outbox.cancel(&item.id).unwrap_err().kind, ErrorKind::NotFound);
    }

    #[tokio::test(start_paused = true)]
    async fn cancel_returns_the_message_and_nothing_is_sent() {
        let (outbox, log, mut events) = ok_outbox();
        let mut d = draft("Desfeito");
        d.cc = vec![Address::new(Some("Carol".into()), "carol@example.com")];
        d.request_receipt = true;
        d.draft_ref = Some(MessageRef { folder: "Drafts".into(), uid: 7 });
        let item = outbox.hold(d, true, in_secs(10)).unwrap();
        assert_eq!(item.recipients.len(), 2);

        tokio::time::sleep(Duration::from_secs(3)).await;
        let back = outbox.cancel(&item.id).unwrap();
        assert_eq!(back.subject, "Desfeito");
        assert_eq!(back.cc[0].email, "carol@example.com");
        assert!(back.request_receipt);
        assert_eq!(back.draft_ref.map(|r| r.uid), Some(7));

        tokio::time::sleep(Duration::from_secs(60)).await;
        assert!(log.lock().is_empty(), "a cancelled message never goes out");
        assert!(outbox.list().is_empty());
        assert_eq!(outbox.pending(), 0);
        assert!(events.try_recv().is_err(), "no event for a cancelled message");
        assert_eq!(outbox.cancel(&item.id).unwrap_err().kind, ErrorKind::NotFound);
    }

    #[tokio::test(start_paused = true)]
    async fn flush_sends_everything_at_once() {
        let (outbox, log, _events) = ok_outbox();
        outbox.hold(draft("Segundo"), true, in_secs(30)).unwrap();
        outbox.hold(draft("Primeiro"), true, in_secs(20)).unwrap();
        let started = Instant::now();
        outbox.flush().await;
        assert!(started.elapsed() < Duration::from_secs(1), "flushed without waiting for the timers");
        assert_eq!(*log.lock(), vec!["Primeiro".to_string(), "Segundo".to_string()]);
        assert_eq!(outbox.pending(), 0);
        // The timers that were cut short send nothing twice.
        tokio::time::sleep(Duration::from_secs(60)).await;
        assert_eq!(log.lock().len(), 2);

        // Closing (shutdown, sign-out) sends too, and then holds nothing more.
        outbox.hold(draft("Último"), true, in_secs(30)).unwrap();
        outbox.close().await;
        assert_eq!(log.lock().last().map(String::as_str), Some("Último"));
        assert!(started.elapsed() < Duration::from_secs(61));
        assert!(outbox.hold(draft("Tarde"), true, in_secs(5)).is_err());
    }

    #[tokio::test(start_paused = true)]
    async fn failure_is_reported_and_the_message_kept() {
        let (events, mut rx) = broadcast::channel(16);
        let send = deliver(|d: Draft, _| async move {
            let mut rescued = d.clone();
            rescued.draft_ref = Some(MessageRef { folder: "Drafts".into(), uid: 42 });
            Err(Failure { error: Error::new(ErrorKind::Network, "The server cannot be reached."), rescued: Some(Box::new(rescued)) })
        });
        let outbox = Outbox::new(send, events);
        let item = outbox.hold(draft("Falhou"), true, in_secs(5)).unwrap();
        tokio::time::sleep(Duration::from_secs(6)).await;

        match rx.try_recv().unwrap() {
            MailEvent::OutboxFailed { id, subject, error, saved_in_drafts } => {
                assert_eq!(id, item.id);
                assert_eq!(subject, "Falhou");
                assert_eq!(error.kind, ErrorKind::Network);
                assert!(saved_in_drafts);
            }
            other => panic!("unexpected event {other:?}"),
        }
        let listed = outbox.list();
        assert_eq!(listed[0].status, OutboxStatus::Failed);
        assert_eq!(listed[0].error.as_ref().map(|e| e.kind), Some(ErrorKind::Network));
        assert_eq!(outbox.pending(), 0, "a failed message is not pending");
        // Reopening it continues the copy saved in Drafts.
        let back = outbox.cancel(&item.id).unwrap();
        assert_eq!(back.draft_ref.map(|r| r.uid), Some(42));
        assert!(outbox.list().is_empty());
    }

    #[tokio::test(start_paused = true)]
    async fn a_message_on_its_way_cannot_be_cancelled_and_flush_waits_for_it() {
        let gate = Arc::new(Notify::new());
        let open = gate.clone();
        let send = deliver(move |_d: Draft, _| {
            let open = open.clone();
            async move {
                open.notified().await;
                Ok(SendResult { message_id: "x".into(), saved: true, warnings: Vec::new() })
            }
        });
        let (events, _rx) = broadcast::channel(16);
        let outbox = Outbox::new(send, events);
        let item = outbox.hold(draft("Lento"), true, in_secs(1)).unwrap();
        tokio::time::sleep(Duration::from_secs(2)).await;
        assert_eq!(outbox.list()[0].status, OutboxStatus::Sending);
        assert_eq!(outbox.cancel(&item.id).unwrap_err().kind, ErrorKind::Invalid);
        assert_eq!(outbox.pending(), 1);

        let flushing = tokio::spawn({
            let outbox = outbox.clone();
            async move { outbox.flush().await }
        });
        tokio::task::yield_now().await;
        assert!(!flushing.is_finished(), "flush waits for the send in flight");
        gate.notify_one();
        flushing.await.unwrap();
        assert!(outbox.list().is_empty());
    }

    #[tokio::test(start_paused = true)]
    async fn holds_are_limited() {
        let (outbox, _log, _events) = ok_outbox();
        assert!(outbox.hold(draft("Longe"), true, in_secs(MAX_HOLD.as_secs() as i64 + 60)).is_err());
        // A time in the past sends at once.
        let item = outbox.hold(draft("Já"), true, now_ms() - 5000).unwrap();
        assert!(item.send_at >= now_ms() - 1000);
        tokio::time::sleep(Duration::from_millis(10)).await;
        assert!(outbox.list().is_empty());
    }

    fn failing_outbox() -> Outbox {
        let send = deliver(|_d: Draft, _| async move {
            Err(Failure { error: Error::new(ErrorKind::Network, "The server cannot be reached."), rescued: None })
        });
        let (events, _) = broadcast::channel(256);
        Outbox::new(send, events)
    }

    #[tokio::test(start_paused = true)]
    async fn failed_messages_can_be_dismissed_and_do_not_block_new_ones() {
        let outbox = failing_outbox();
        let mut ids = Vec::new();
        for i in 0..MAX_ITEMS {
            ids.push(outbox.hold(draft(&format!("F{i}")), true, in_secs(1)).unwrap().id);
        }
        // Full while they wait.
        assert_eq!(outbox.hold(draft("Cheio"), true, in_secs(1)).unwrap_err().kind, ErrorKind::TooLarge);
        tokio::time::sleep(Duration::from_secs(2)).await;
        assert_eq!(outbox.list().len(), MAX_ITEMS);
        assert!(outbox.list().iter().all(|i| i.status == OutboxStatus::Failed));
        // Failed ones do not count: new messages are still accepted.
        let next = outbox.hold(draft("Novo"), true, in_secs(30)).unwrap();
        // Dismissing forgets a failure, once seen; a waiting message stays.
        outbox.dismiss(&ids[0]).unwrap();
        outbox.dismiss(&ids[0]).unwrap();
        assert_eq!(outbox.dismiss(&next.id).unwrap_err().kind, ErrorKind::Invalid);
        assert_eq!(outbox.list().len(), MAX_ITEMS);
        assert!(outbox.list().iter().all(|i| i.id != ids[0]));
        // Past MAX_FAILED, the oldest failure goes.
        outbox.cancel(&next.id).unwrap();
        for i in 0..3 {
            outbox.hold(draft(&format!("G{i}")), true, in_secs(1)).unwrap();
        }
        tokio::time::sleep(Duration::from_secs(2)).await;
        assert_eq!(outbox.list().len(), MAX_FAILED);
    }

    #[tokio::test(start_paused = true)]
    async fn flush_sends_together_within_one_deadline() {
        // A server that never answers: every send hangs.
        let started: Log = Arc::default();
        let seen = started.clone();
        let send = deliver(move |d: Draft, _| {
            seen.lock().push(d.subject.clone());
            async move { std::future::pending::<Delivered>().await }
        });
        let (events, _rx) = broadcast::channel(16);
        let outbox = Outbox::new(send, events);
        for i in 0..3 {
            outbox.hold(draft(&format!("M{i}")), true, in_secs(30)).unwrap();
        }
        let begun = Instant::now();
        outbox.close().await;
        // All three started at once, and the wait ended after one deadline,
        // not three.
        assert_eq!(started.lock().len(), 3);
        assert!(begun.elapsed() <= FLUSH_TIMEOUT + Duration::from_secs(1), "{:?}", begun.elapsed());
    }

    #[tokio::test(start_paused = true)]
    async fn a_paused_outbox_refuses_new_messages_until_reopened() {
        let (outbox, log, _events) = ok_outbox();
        outbox.hold(draft("Antes"), true, in_secs(30)).unwrap();
        outbox.set_open(false);
        assert!(outbox.hold(draft("Durante"), true, in_secs(5)).is_err());
        outbox.flush().await;
        assert_eq!(*log.lock(), vec!["Antes".to_string()]);
        outbox.set_open(true);
        outbox.hold(draft("Depois"), true, in_secs(5)).unwrap();
    }
}

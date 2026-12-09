//! Web Push (RFC 8030, 8291, 8292): new-mail notifications for browsers
//! whose tab is closed.
//!
//! Browsers subscribe through `/api/push/*`; the subscriptions (one per
//! browser, several per user) and the server's VAPID key are kept in the
//! data folder's database. When the new-mail watcher of a signed-in session
//! sees new unread mail, every browser the user subscribed gets an encrypted
//! push. The server only watches while it holds the password, inside a
//! session, so pushes stop when the session ends (sign-out, or
//! `LOWMAIL_SESSION_MINUTES` after the last open tab went away).
//!
//! Endpoints and keys are capabilities: they are never logged (only the
//! push service's host is).

pub mod ece;
pub mod vapid;

use std::collections::HashMap;
use std::net::{IpAddr, SocketAddr};
use std::path::Path;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

use anyhow::Context;
use base64::Engine;
use base64::engine::general_purpose::{URL_SAFE, URL_SAFE_NO_PAD as B64};
use lowmail_core::model::{MailEvent, MessageSummary};
use lowmail_core::service::MailClient;
use lowmail_core::store::Store;
use lowmail_core::unsubscribe::is_public_ip;
use lowmail_core::{Error, ErrorKind};
use parking_lot::Mutex;
use reqwest::Url;
use reqwest::dns::{Addrs, Name, Resolve, Resolving};
use rusqlite::{Connection, OptionalExtension, params};
use serde::{Deserialize, Serialize};
use serde_json::json;
use tokio::sync::broadcast::error::RecvError;

use self::vapid::Vapid;

/// Browsers per user; subscribing one more drops the oldest.
pub const MAX_PER_USER: usize = 20;
const MAX_ENDPOINT: usize = 2048;
const MAX_STRING: usize = 120;
/// How long the push service keeps a push for a browser that is offline.
const TTL_SECONDS: u32 = 12 * 3600;
const TIMEOUT: Duration = Duration::from_secs(15);
const CONNECT_TIMEOUT: Duration = Duration::from_secs(8);
/// Several sessions of one user watch the same inbox: a message is pushed
/// once within this time.
const DEDUPE_FOR: Duration = Duration::from_secs(10 * 60);
/// Also the notification tag, so a push replaces the page's own
/// notification of the same mail instead of showing twice.
const TAG: &str = "lowmail-new";
/// The tag of follow-up reminders, followed by the reminder's id.
const FOLLOW_UP_TAG: &str = "lowmail-followup";

const SCHEMA: &str = r#"
CREATE TABLE IF NOT EXISTS push_subscriptions (
    endpoint TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    p256dh TEXT NOT NULL,
    auth TEXT NOT NULL,
    strings TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS push_subscriptions_owner ON push_subscriptions (owner);
CREATE TABLE IF NOT EXISTS push_vapid (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    pkcs8 BLOB NOT NULL,
    created_at INTEGER NOT NULL
);
"#;

/// The words of a notification, in the language of the page that
/// subscribed (the server has no translations of its own).
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct Strings {
    /// Title of one new message without its sender.
    pub one: String,
    /// Title of several new messages; `{n}` is the count.
    pub many: String,
    pub no_subject: String,
    /// Title of a follow-up reminder that came due (unified-followup);
    /// subscriptions from before it get the default.
    #[serde(default = "default_follow_up")]
    pub follow_up: String,
}

fn default_follow_up() -> String {
    "Follow up".into()
}

impl Default for Strings {
    fn default() -> Self {
        Strings {
            one: "New message".into(),
            many: "{n} new messages".into(),
            no_subject: "(no subject)".into(),
            follow_up: default_follow_up(),
        }
    }
}

#[derive(Debug, Deserialize)]
pub struct Keys {
    pub p256dh: String,
    pub auth: String,
}

/// A browser's `PushSubscription.toJSON()`, plus the words to use.
#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SubscribeRequest {
    pub endpoint: String,
    pub keys: Keys,
    #[serde(default)]
    pub strings: Option<Strings>,
    /// The subscription this one replaces (the browser renewed it).
    #[serde(default)]
    pub replaces: Option<String>,
}

struct Subscription {
    endpoint: String,
    p256dh: Vec<u8>,
    auth: Vec<u8>,
    strings: Strings,
}

/// A message pushed lately: folder, UID and when.
type Pushed = (String, u32, Instant);

enum Outcome {
    Delivered,
    /// The browser unsubscribed or the subscription expired.
    Gone,
    Failed,
}

pub struct Push {
    db: Mutex<Connection>,
    vapid: Vapid,
    /// The `sub` claim: who push services can contact about this server.
    contact: String,
    http: reqwest::Client,
    /// Messages pushed lately, per user.
    recent: Mutex<HashMap<String, Vec<Pushed>>>,
    /// Tests only: endpoints may be plain HTTP on this machine.
    allow_local: Arc<AtomicBool>,
}

fn decode_key(value: &str) -> Option<Vec<u8>> {
    let trimmed = value.trim().trim_end_matches('=');
    B64.decode(trimmed).ok().or_else(|| URL_SAFE.decode(value.trim()).ok())
}

fn clip(text: &str, max: usize) -> String {
    let text = text.trim();
    if text.chars().count() <= max {
        return text.to_string();
    }
    let mut out: String = text.chars().take(max - 1).collect();
    out.push('…');
    out
}

impl Push {
    /// Opens the push tables in the database at `path` (the store's own
    /// file) and loads the VAPID key, creating it on first use.
    pub fn open(path: &Path, contact: String) -> anyhow::Result<Push> {
        let db = Connection::open(path).context("opening the database for push")?;
        db.busy_timeout(Duration::from_secs(5))?;
        db.execute_batch(SCHEMA).context("creating the push tables")?;
        let stored: Option<Vec<u8>> = db.query_row("SELECT pkcs8 FROM push_vapid WHERE id = 1", [], |r| r.get(0)).optional()?;
        let vapid = match stored {
            Some(pkcs8) => Vapid::from_pkcs8(&pkcs8)?,
            None => {
                let fresh = Vapid::generate()?;
                // Another process may have made one meanwhile: the stored one wins.
                db.execute(
                    "INSERT OR IGNORE INTO push_vapid (id, pkcs8, created_at) VALUES (1, ?1, ?2)",
                    params![fresh.pkcs8(), chrono::Utc::now().timestamp()],
                )?;
                let pkcs8: Vec<u8> = db.query_row("SELECT pkcs8 FROM push_vapid WHERE id = 1", [], |r| r.get(0))?;
                Vapid::from_pkcs8(&pkcs8)?
            }
        };
        let allow_local = Arc::new(AtomicBool::new(false));
        let http = reqwest::Client::builder()
            .tls_backend_preconfigured((*lowmail_core::net::client_config(false)).clone())
            .no_proxy()
            .redirect(reqwest::redirect::Policy::none())
            .referer(false)
            .timeout(TIMEOUT)
            .connect_timeout(CONNECT_TIMEOUT)
            .dns_resolver(PublicResolver { allow_local: allow_local.clone() })
            .user_agent(concat!("LowMail/", env!("CARGO_PKG_VERSION")))
            .build()
            .context("preparing the push client")?;
        Ok(Push { db: Mutex::new(db), vapid, contact, http, recent: Mutex::new(HashMap::new()), allow_local })
    }

    /// Tests only: lets subscriptions point at plain HTTP servers on this
    /// machine, which real push services never are.
    #[doc(hidden)]
    pub fn allow_local_endpoints(&self) {
        self.allow_local.store(true, Ordering::SeqCst);
    }

    /// The `applicationServerKey` browsers subscribe with.
    pub fn public_key(&self) -> String {
        self.vapid.public_key()
    }

    fn check_endpoint(&self, endpoint: &str) -> Result<Url, Error> {
        let bad = || Error::invalid("This browser's push address is not valid.");
        if endpoint.len() > MAX_ENDPOINT {
            return Err(bad());
        }
        let url = Url::parse(endpoint).map_err(|_| bad())?;
        let local = self.allow_local.load(Ordering::SeqCst);
        if !(url.scheme() == "https" || (local && url.scheme() == "http")) {
            return Err(bad());
        }
        if !url.username().is_empty() || url.password().is_some() || url.fragment().is_some() {
            return Err(bad());
        }
        // Push services listen on the HTTPS port; other ports are refused
        // so a subscription cannot aim the server at other services.
        if url.port().is_some() && !local {
            return Err(bad());
        }
        let host = url.host_str().unwrap_or_default();
        if host.is_empty() {
            return Err(bad());
        }
        if let Ok(ip) = host.trim_start_matches('[').trim_end_matches(']').parse::<IpAddr>()
            && !local
            && !is_public_ip(ip)
        {
            return Err(bad());
        }
        Ok(url)
    }

    /// Adds or renews this browser's subscription for `owner`. A browser
    /// has one subscription per site, so one that belonged to someone else
    /// who signed in on it before now belongs to `owner`.
    pub fn subscribe(&self, owner: &str, request: SubscribeRequest) -> Result<(), Error> {
        self.check_endpoint(&request.endpoint)?;
        let p256dh = decode_key(&request.keys.p256dh).filter(|k| ece::valid_public_key(k));
        let auth = decode_key(&request.keys.auth).filter(|k| k.len() == ece::AUTH_SECRET_LEN);
        let (Some(p256dh), Some(auth)) = (p256dh, auth) else {
            return Err(Error::invalid("This browser's push keys are not valid."));
        };
        let db = self.db.lock();
        let replaced: Option<String> = match request.replaces.as_deref().filter(|r| *r != request.endpoint) {
            Some(old) => db
                .query_row("SELECT strings FROM push_subscriptions WHERE endpoint = ?1 AND owner = ?2", params![old, owner], |r| r.get(0))
                .optional()
                .map_err(store_error)?,
            None => None,
        };
        let strings = match request.strings {
            Some(s) => Strings {
                one: clip(&s.one, MAX_STRING),
                many: clip(&s.many, MAX_STRING),
                no_subject: clip(&s.no_subject, MAX_STRING),
                follow_up: clip(&s.follow_up, MAX_STRING),
            },
            None => replaced.as_deref().and_then(|s| serde_json::from_str(s).ok()).unwrap_or_default(),
        };
        if let Some(old) = &request.replaces
            && replaced.is_some()
        {
            db.execute("DELETE FROM push_subscriptions WHERE endpoint = ?1", params![old]).map_err(store_error)?;
        }
        db.execute(
            "INSERT INTO push_subscriptions (endpoint, owner, p256dh, auth, strings, created_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6)
             ON CONFLICT (endpoint) DO UPDATE SET owner = excluded.owner, p256dh = excluded.p256dh, auth = excluded.auth,
             strings = excluded.strings, created_at = excluded.created_at",
            params![
                request.endpoint,
                owner,
                B64.encode(&p256dh),
                B64.encode(&auth),
                serde_json::to_string(&strings).unwrap_or_default(),
                chrono::Utc::now().timestamp_millis()
            ],
        )
        .map_err(store_error)?;
        // Keep the newest MAX_PER_USER.
        db.execute(
            "DELETE FROM push_subscriptions WHERE owner = ?1 AND endpoint NOT IN
             (SELECT endpoint FROM push_subscriptions WHERE owner = ?1 ORDER BY created_at DESC LIMIT ?2)",
            params![owner, MAX_PER_USER as i64],
        )
        .map_err(store_error)?;
        Ok(())
    }

    /// Forgets a browser's subscription, whoever it belonged to: knowing
    /// the endpoint means holding that browser.
    pub fn unsubscribe(&self, endpoint: &str) -> Result<bool, Error> {
        let n = self.db.lock().execute("DELETE FROM push_subscriptions WHERE endpoint = ?1", params![endpoint]).map_err(store_error)?;
        Ok(n > 0)
    }

    /// Whether this browser's subscription is `owner`'s.
    pub fn is_subscribed(&self, owner: &str, endpoint: &str) -> Result<bool, Error> {
        let found: Option<i64> = self
            .db
            .lock()
            .query_row("SELECT 1 FROM push_subscriptions WHERE endpoint = ?1 AND owner = ?2", params![endpoint, owner], |r| r.get(0))
            .optional()
            .map_err(store_error)?;
        Ok(found.is_some())
    }

    pub fn count(&self, owner: &str) -> usize {
        self.db
            .lock()
            .query_row("SELECT COUNT(*) FROM push_subscriptions WHERE owner = ?1", params![owner], |r| r.get::<_, i64>(0))
            .map(|n| n as usize)
            .unwrap_or(0)
    }

    fn subscriptions(&self, owner: &str) -> Vec<Subscription> {
        let db = self.db.lock();
        let Ok(mut stmt) = db.prepare("SELECT endpoint, p256dh, auth, strings FROM push_subscriptions WHERE owner = ?1") else {
            return Vec::new();
        };
        let rows = stmt.query_map(params![owner], |r| {
            Ok((r.get::<_, String>(0)?, r.get::<_, String>(1)?, r.get::<_, String>(2)?, r.get::<_, String>(3)?))
        });
        let Ok(rows) = rows else { return Vec::new() };
        rows.filter_map(|r| r.ok())
            .filter_map(|(endpoint, p256dh, auth, strings)| {
                Some(Subscription {
                    endpoint,
                    p256dh: B64.decode(p256dh).ok()?,
                    auth: B64.decode(auth).ok()?,
                    strings: serde_json::from_str(&strings).unwrap_or_default(),
                })
            })
            .collect()
    }

    /// Follows a signed-in session's mail events and pushes its new mail.
    /// The task ends with the session's mail client. A user with
    /// subscriptions gets the inbox watched from sign-in, without a tab.
    pub fn follow(self: &Arc<Self>, client: &Arc<MailClient>) {
        let owner = client.owner().to_string();
        if self.count(&owner) > 0 {
            client.start_watching();
        }
        let mut events = client.subscribe();
        let store = client.store().clone();
        let push = self.clone();
        tokio::spawn(async move {
            loop {
                match events.recv().await {
                    Ok(MailEvent::NewMail { folder, latest, .. }) => push.new_mail(&store, &owner, &folder, &latest).await,
                    Ok(MailEvent::FollowUpDue { id, subject, folder, uid, .. }) => {
                        push.follow_up(&store, &owner, &Due { id: &id, subject: &subject, folder: &folder, uid }).await
                    }
                    Ok(_) | Err(RecvError::Lagged(_)) => {}
                    Err(RecvError::Closed) => break,
                }
            }
        });
    }

    /// The messages of `latest` not pushed yet (another session of the
    /// same user may have seen them first).
    fn unseen<'a>(&self, owner: &str, folder: &str, latest: &'a [MessageSummary]) -> Vec<&'a MessageSummary> {
        let mut recent = self.recent.lock();
        recent.retain(|_, list| {
            list.retain(|(_, _, at)| at.elapsed() < DEDUPE_FOR);
            !list.is_empty()
        });
        let list = recent.entry(owner.to_string()).or_default();
        let fresh: Vec<&MessageSummary> = latest.iter().filter(|m| !list.iter().any(|(f, uid, _)| f == folder && *uid == m.uid)).collect();
        list.extend(fresh.iter().map(|m| (folder.to_string(), m.uid, Instant::now())));
        fresh
    }

    async fn new_mail(&self, store: &Store, owner: &str, folder: &str, latest: &[MessageSummary]) {
        if latest.is_empty() {
            return;
        }
        let subscriptions = self.subscriptions(owner);
        if subscriptions.is_empty() {
            return;
        }
        let fresh = self.unseen(owner, folder, latest);
        if fresh.is_empty() {
            return;
        }
        // Sender and subject only when the user's setting allows it.
        let preview =
            store.get_value(owner, "settings").ok().flatten().and_then(|s| s.get("pushPreview").and_then(|v| v.as_bool())).unwrap_or(true);
        let fresh = &fresh[..];
        self.deliver_all(&subscriptions, |strings| payload(owner, folder, fresh, preview, strings)).await;
    }

    /// A follow-up reminder came due (unified-followup): the engine claims
    /// each one before surfacing it, so it is pushed once.
    async fn follow_up(&self, store: &Store, owner: &str, due: &Due<'_>) {
        let subscriptions = self.subscriptions(owner);
        if subscriptions.is_empty() {
            return;
        }
        let preview =
            store.get_value(owner, "settings").ok().flatten().and_then(|s| s.get("pushPreview").and_then(|v| v.as_bool())).unwrap_or(true);
        self.deliver_all(&subscriptions, |strings| follow_up_payload(owner, due, preview, strings)).await;
    }

    /// Sends a payload (in each subscription's words) to every browser,
    /// forgetting those the push service says are gone.
    async fn deliver_all(&self, subscriptions: &[Subscription], payload: impl Fn(&Strings) -> String) {
        let payload = &payload;
        let deliveries = subscriptions.iter().map(|sub| async move {
            let payload = payload(&sub.strings);
            (sub, self.deliver(sub, payload.as_bytes()).await)
        });
        for (sub, outcome) in futures::future::join_all(deliveries).await {
            if let Outcome::Gone = outcome {
                let _ = self.unsubscribe(&sub.endpoint);
            }
        }
    }

    async fn deliver(&self, sub: &Subscription, payload: &[u8]) -> Outcome {
        let Ok(url) = self.check_endpoint(&sub.endpoint) else { return Outcome::Gone };
        let host = url.host_str().unwrap_or_default().to_string();
        let body = match ece::encrypt(payload, &sub.p256dh, &sub.auth) {
            Ok(b) => b,
            Err(e) => {
                tracing::warn!(push_host = %host, "could not encrypt a push: {e:?}");
                return Outcome::Gone;
            }
        };
        let authorization =
            match self.vapid.authorization(&url.origin().ascii_serialization(), &self.contact, chrono::Utc::now().timestamp()) {
                Ok(a) => a,
                Err(e) => {
                    tracing::warn!("could not sign a push: {e}");
                    return Outcome::Failed;
                }
            };
        let sent = self
            .http
            .post(url)
            .header("TTL", TTL_SECONDS.to_string())
            .header("Urgency", "normal")
            // Pushes waiting for an offline browser collapse into the last one.
            .header("Topic", "newmail")
            .header(reqwest::header::CONTENT_ENCODING, "aes128gcm")
            .header(reqwest::header::CONTENT_TYPE, "application/octet-stream")
            .header(reqwest::header::AUTHORIZATION, authorization)
            .body(body)
            .send()
            .await;
        match sent {
            Ok(response) if response.status().is_success() => Outcome::Delivered,
            Ok(response) if matches!(response.status().as_u16(), 404 | 410) => {
                tracing::info!(push_host = %host, "a browser's push subscription ended; forgetting it");
                Outcome::Gone
            }
            Ok(response) => {
                tracing::warn!(push_host = %host, status = %response.status(), "the push service refused a push");
                Outcome::Failed
            }
            Err(e) => {
                // Without the URL: it carries the subscription's secret path.
                tracing::warn!(push_host = %host, timeout = e.is_timeout(), connect = e.is_connect(), "could not reach the push service");
                Outcome::Failed
            }
        }
    }
}

fn store_error(e: rusqlite::Error) -> Error {
    Error::new(ErrorKind::Internal, "Could not save the notification settings.").with_detail(e.to_string())
}

fn display_name(m: &MessageSummary) -> String {
    m.from.first().map(|a| a.name.as_deref().map(str::trim).filter(|n| !n.is_empty()).unwrap_or(&a.email).to_string()).unwrap_or_default()
}

/// The notification for new messages: what the service worker shows.
fn payload(owner: &str, folder: &str, fresh: &[&MessageSummary], preview: bool, strings: &Strings) -> String {
    let n = fresh.len();
    let newest = fresh.iter().max_by_key(|m| m.uid).copied();
    let many = strings.many.replace("{n}", &n.to_string());
    let (title, body) = match (preview, newest) {
        (true, Some(m)) if n == 1 => {
            let from = display_name(m);
            let subject = if m.subject.trim().is_empty() { strings.no_subject.clone() } else { clip(&m.subject, 200) };
            (if from.is_empty() { strings.one.clone() } else { clip(&from, 100) }, subject)
        }
        (true, _) => {
            let lines: Vec<String> = fresh.iter().take(3).map(|m| clip(&format!("{}: {}", display_name(m), m.subject), 120)).collect();
            (many, lines.join("\n"))
        }
        (false, _) if n == 1 => (strings.one.clone(), String::new()),
        (false, _) => (many, String::new()),
    };
    json!({
        "title": title,
        "body": body,
        "tag": TAG,
        "account": owner,
        "folder": folder,
        "uid": newest.map(|m| m.uid),
        "count": n,
    })
    .to_string()
}

/// A follow-up reminder that came due (`MailEvent::FollowUpDue`).
struct Due<'a> {
    id: &'a str,
    subject: &'a str,
    folder: &'a str,
    uid: u32,
}

/// The push of a follow-up reminder: opens the message it is about. Each
/// reminder has its own tag, the page's notification of it the same one.
fn follow_up_payload(owner: &str, due: &Due, preview: bool, strings: &Strings) -> String {
    let body = match preview {
        false => String::new(),
        true if due.subject.trim().is_empty() => strings.no_subject.clone(),
        true => clip(due.subject, 200),
    };
    json!({
        "title": strings.follow_up,
        "body": body,
        "tag": format!("{FOLLOW_UP_TAG}-{}", clip(due.id, 64)),
        "followUp": clip(due.id, 64),
        "account": owner,
        "folder": due.folder,
        "uid": (due.uid > 0).then_some(due.uid),
        "count": 1,
    })
    .to_string()
}

/// Resolves push service names to public addresses only, so a
/// subscription cannot make the server post inside its own network.
struct PublicResolver {
    allow_local: Arc<AtomicBool>,
}

impl Resolve for PublicResolver {
    fn resolve(&self, name: Name) -> Resolving {
        let allow_local = self.allow_local.load(Ordering::SeqCst);
        let host = name.as_str().to_string();
        Box::pin(async move {
            let found: Vec<SocketAddr> = tokio::time::timeout(CONNECT_TIMEOUT, tokio::net::lookup_host((host.as_str(), 0)))
                .await
                .map_err(|_| format!("looking up {host} took too long"))??
                .collect();
            let allowed: Vec<SocketAddr> = found.into_iter().filter(|a| allow_local || is_public_ip(a.ip())).collect();
            if allowed.is_empty() {
                return Err(format!("{host} has no public address").into());
            }
            Ok(Box::new(allowed.into_iter()) as Addrs)
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use lowmail_core::model::Address;

    fn summary(uid: u32, name: &str, subject: &str) -> MessageSummary {
        MessageSummary {
            uid,
            folder: "INBOX".into(),
            message_id: None,
            subject: subject.into(),
            from: vec![Address { name: Some(name.into()), email: "ana@example.com".into() }],
            to: Vec::new(),
            cc: Vec::new(),
            date: 0,
            size: 1,
            flags: Default::default(),
            has_attachments: false,
            priority: Default::default(),
            in_reply_to: None,
            references: Vec::new(),
            list_unsubscribe: false,
            snooze: None,
        }
    }

    #[test]
    fn payload_shows_sender_and_subject_only_with_preview() {
        let one = summary(7, "Ana", "Relatório");
        let strings = Strings {
            one: "Nova mensagem".into(),
            many: "{n} novas mensagens".into(),
            no_subject: "(sem assunto)".into(),
            ..Strings::default()
        };
        let p: serde_json::Value = serde_json::from_str(&payload("a@x", "INBOX", &[&one], true, &strings)).unwrap();
        assert_eq!(p["title"], "Ana");
        assert_eq!(p["body"], "Relatório");
        assert_eq!(p["uid"], 7);
        assert_eq!(p["tag"], TAG);
        let p: serde_json::Value = serde_json::from_str(&payload("a@x", "INBOX", &[&one], false, &strings)).unwrap();
        assert_eq!(p["title"], "Nova mensagem");
        assert_eq!(p["body"], "");
        assert!(!p.to_string().contains("Relatório") && !p.to_string().contains("Ana"));

        let two = summary(9, "", "");
        let p: serde_json::Value = serde_json::from_str(&payload("a@x", "INBOX", &[&one, &two], false, &strings)).unwrap();
        assert_eq!(p["title"], "2 novas mensagens");
        assert_eq!(p["uid"], 9, "opens the newest");
        let p: serde_json::Value = serde_json::from_str(&payload("a@x", "INBOX", &[&two], true, &strings)).unwrap();
        assert_eq!(p["title"], "ana@example.com");
        assert_eq!(p["body"], "(sem assunto)");
    }

    #[test]
    fn long_subjects_keep_the_payload_small() {
        let long = summary(1, &"N".repeat(5000), &"S".repeat(5000));
        let fresh: Vec<&MessageSummary> = vec![&long; 5];
        for preview in [true, false] {
            assert!(payload("a@x", "INBOX", &fresh, preview, &Strings::default()).len() < ece::MAX_PLAINTEXT);
            assert!(payload("a@x", "INBOX", &fresh[..1], preview, &Strings::default()).len() < ece::MAX_PLAINTEXT);
        }
    }

    #[test]
    fn follow_up_reminders_open_their_message() {
        // Subscriptions from before reminders existed get the default title.
        let old: Strings = serde_json::from_str(r#"{"one":"Nova","many":"{n} novas","noSubject":"-"}"#).unwrap();
        assert_eq!(old.follow_up, "Follow up");
        let strings = Strings { follow_up: "Acompanhar".into(), ..Strings::default() };
        let due = Due { id: "f1", subject: "Proposta", folder: "Sent", uid: 4 };
        let p: serde_json::Value = serde_json::from_str(&follow_up_payload("a@x", &due, true, &strings)).unwrap();
        assert_eq!((p["title"].as_str(), p["body"].as_str()), (Some("Acompanhar"), Some("Proposta")));
        assert_eq!((p["folder"].as_str(), p["uid"].as_u64()), (Some("Sent"), Some(4)));
        assert_eq!(p["tag"], "lowmail-followup-f1");
        let p = follow_up_payload("a@x", &due, false, &strings);
        assert!(!p.contains("Proposta"), "no subject without preview");
        let lost = Due { uid: 0, ..due };
        let p: serde_json::Value = serde_json::from_str(&follow_up_payload("a@x", &lost, true, &strings)).unwrap();
        assert!(p["uid"].is_null());
    }

    fn open() -> (Push, std::path::PathBuf) {
        let dir = std::env::temp_dir().join(format!("lowmail-push-{}", rand::random::<u64>()));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("lowmail.db");
        (Push::open(&path, "mailto:postmaster@example.com".into()).unwrap(), path)
    }

    fn keys() -> Keys {
        let ua = aws_lc_rs::agreement::PrivateKey::generate(&aws_lc_rs::agreement::ECDH_P256).unwrap();
        Keys { p256dh: B64.encode(ua.compute_public_key().unwrap().as_ref()), auth: B64.encode([1u8; 16]) }
    }

    fn request(endpoint: &str) -> SubscribeRequest {
        SubscribeRequest { endpoint: endpoint.into(), keys: keys(), strings: None, replaces: None }
    }

    #[test]
    fn vapid_key_is_kept() {
        let (push, path) = open();
        let again = Push::open(&path, String::new()).unwrap();
        assert_eq!(push.public_key(), again.public_key());
    }

    #[test]
    fn subscriptions_move_between_users_and_are_capped() {
        let (push, _) = open();
        push.subscribe("alice@x", request("https://push.example.net/a")).unwrap();
        assert!(push.is_subscribed("alice@x", "https://push.example.net/a").unwrap());
        // Bob signs in on the same browser and turns notifications on.
        push.subscribe("bob@x", request("https://push.example.net/a")).unwrap();
        assert!(!push.is_subscribed("alice@x", "https://push.example.net/a").unwrap());
        assert_eq!(push.count("alice@x"), 0);
        for i in 0..MAX_PER_USER + 3 {
            push.subscribe("carol@x", request(&format!("https://push.example.net/c{i}"))).unwrap();
        }
        assert_eq!(push.count("carol@x"), MAX_PER_USER);
        assert!(push.is_subscribed("carol@x", &format!("https://push.example.net/c{}", MAX_PER_USER + 2)).unwrap());
    }

    #[test]
    fn renewed_subscription_keeps_its_words() {
        let (push, _) = open();
        let mut first = request("https://push.example.net/old");
        first.strings = Some(Strings { one: "Nova".into(), many: "{n} novas".into(), no_subject: "-".into(), ..Strings::default() });
        push.subscribe("alice@x", first).unwrap();
        let mut renewed = request("https://push.example.net/new");
        renewed.replaces = Some("https://push.example.net/old".into());
        push.subscribe("alice@x", renewed).unwrap();
        assert!(!push.is_subscribed("alice@x", "https://push.example.net/old").unwrap());
        let subs = push.subscriptions("alice@x");
        assert_eq!(subs.len(), 1);
        assert_eq!(subs[0].strings.one, "Nova");
    }

    #[test]
    fn refuses_bad_subscriptions() {
        let (push, _) = open();
        for endpoint in [
            "http://push.example.net/a",
            "https://127.0.0.1/a",
            "https://[::1]/a",
            "https://u:p@push.example.net/",
            "https://push.example.net:22/a",
            "nonsense",
        ] {
            assert!(push.subscribe("alice@x", request(endpoint)).is_err(), "{endpoint}");
        }
        let mut bad = request("https://push.example.net/a");
        bad.keys.auth = B64.encode([1u8; 8]);
        assert!(push.subscribe("alice@x", bad).is_err());
        let mut bad = request("https://push.example.net/a");
        bad.keys.p256dh = B64.encode([4u8; 65]);
        assert!(push.subscribe("alice@x", bad).is_err());
        assert_eq!(push.count("alice@x"), 0);
    }

    #[test]
    fn a_message_is_pushed_once() {
        let (push, _) = open();
        let a = summary(1, "Ana", "Oi");
        let b = summary(2, "Bia", "Olá");
        assert_eq!(push.unseen("alice@x", "INBOX", std::slice::from_ref(&a)).len(), 1);
        // A second session of the same user reports the same message, and one more.
        let again = [a.clone(), b];
        let fresh = push.unseen("alice@x", "INBOX", &again);
        assert_eq!(fresh.iter().map(|m| m.uid).collect::<Vec<_>>(), vec![2]);
        assert_eq!(push.unseen("bob@x", "INBOX", std::slice::from_ref(&a)).len(), 1, "per user");
    }
}

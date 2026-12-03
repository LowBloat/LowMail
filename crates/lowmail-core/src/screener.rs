//! The screener (opt-in): new inbox mail from people the user has never
//! dealt with waits in a "Screener" folder until the user allows the
//! sender (their mail goes to the inbox, and later mail stays there) or
//! blocks them (their mail goes to Junk, and later mail too). Mail is only
//! ever moved, never deleted.
//!
//! It runs where new mail is noticed: the inbox watcher (`imap::watch`)
//! screens the messages it sees arrive, and when it starts (sign-in,
//! reconnection) the ones that arrived since the last screened UID, kept per
//! account with the inbox's UIDVALIDITY (a new UIDVALIDITY starts over from
//! the next message). So the web server screens while a session of the user
//! exists and catches up at the next sign-in, and the desktop app while it
//! runs.
//!
//! Known senders stay in the inbox: the account's own addresses and
//! identities, contacts and the people the user wrote to (collected
//! addresses), allowed senders, everyone who had mail in the inbox when the
//! screener was turned on, mailing lists (`List-Id`, `List-Post`,
//! `Precedence: list`) and replies to the user's own messages (a Message-ID
//! of `In-Reply-To`/`References` found in Sent). Messages without a sender
//! address stay too. Blocked senders go to Junk even with the screener off.
//!
//! Only delivered mail is screened: messages marked "Not junk", and ones
//! whose INTERNALDATE is well before the last screening pass (moved into
//! the inbox from another folder or client, which keeps the date), stay.

use std::collections::{HashMap, HashSet};

use futures::TryStreamExt;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

use crate::error::{Error, ErrorKind, Result};
use crate::imap::uid_set;
use crate::model::{Address, Filter, FolderRole, MessageSummary};
use crate::service::{MailClient, Moved, with_conn};

/// The kv keys: the settings and lists, and the senders known when the
/// screener was turned on.
const STATE: &str = "screener";
const KNOWN: &str = "screenerKnown";
/// The folder created for screened mail.
const FOLDER_NAME: &str = "Screener";
/// Most messages of the Screener folder listed at once.
const MAX_LISTED: usize = 2000;
/// Messages listed per sender.
const PER_SENDER: usize = 10;
const CHUNK: usize = 500;
const HEADERS: &str = "FROM LIST-ID LIST-POST PRECEDENCE IN-REPLY-TO REFERENCES";

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
struct State {
    #[serde(default)]
    enabled: bool,
    #[serde(default)]
    folder: Option<String>,
    #[serde(default)]
    allowed: Vec<Sender>,
    #[serde(default)]
    blocked: Vec<Sender>,
    /// The inbox's UIDVALIDITY and the first UID not screened yet; only
    /// kept while the screener does something.
    #[serde(default)]
    mark: Option<(u32, u32)>,
    /// When the mark last moved, in milliseconds.
    #[serde(default)]
    screened_at: Option<i64>,
}

impl State {
    /// Something to do with new mail: screening, or blocked senders.
    fn active(&self) -> bool {
        self.enabled || !self.blocked.is_empty()
    }

    fn forget(&mut self, email: &str) {
        self.allowed.retain(|s| !s.email.eq_ignore_ascii_case(email));
        self.blocked.retain(|s| !s.email.eq_ignore_ascii_case(email));
        if !self.active() {
            self.mark = None;
        }
    }
}

/// An allowed or blocked sender.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Sender {
    pub email: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    /// When, in milliseconds since the epoch.
    pub at: i64,
}

/// The screener's settings, for the interface.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Settings {
    pub enabled: bool,
    /// The Screener folder, once created.
    pub folder: Option<String>,
    pub allowed: Vec<Sender>,
    pub blocked: Vec<Sender>,
}

/// The messages of one sender waiting in the Screener folder.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SenderGroup {
    pub sender: Address,
    pub count: u32,
    pub unread: u32,
    /// Date of the newest message.
    pub latest: i64,
    /// The newest ones (at most 10).
    pub messages: Vec<MessageSummary>,
}

/// What an allow or block did: where the sender's messages went, for undo.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Decision {
    pub email: String,
    pub moved: Option<Moved>,
}

/// What happens to a new inbox message.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Verdict {
    Keep,
    Screen,
    Junk,
}

/// What is known about a new message and its sender.
#[derive(Debug, Clone, Default)]
pub struct Facts {
    /// The From address, lower-cased.
    pub sender: Option<String>,
    pub blocked: bool,
    /// Own address, identity, contact, collected, allowed, or in the inbox
    /// when the screener was turned on.
    pub known: bool,
    /// Sent through a mailing list.
    pub list: bool,
    /// Answers one of the user's messages.
    pub reply_to_mine: bool,
}

/// The screener's rule.
pub fn decide(enabled: bool, f: &Facts) -> Verdict {
    if f.sender.is_none() {
        return Verdict::Keep;
    }
    if f.blocked {
        return Verdict::Junk;
    }
    if !enabled || f.known || f.list || f.reply_to_mine {
        return Verdict::Keep;
    }
    Verdict::Screen
}

/// The headers of a new message the screener reads.
#[derive(Debug, Clone)]
struct Incoming {
    uid: u32,
    from: Option<Address>,
    list: bool,
    refs: Vec<String>,
    /// INTERNALDATE in milliseconds, when the server gave it.
    arrived: Option<i64>,
    /// Marked "Not junk" by the user.
    not_junk: bool,
}

/// Messages that reached the server this long before the last screening
/// pass were put in the inbox by someone (moved back from the Screener or
/// Junk, filed from another folder) rather than delivered: they stay.
/// The margin covers clocks that disagree.
const MOVED_MARGIN_MS: i64 = 60 * 60 * 1000;

/// Whether a message that showed up in the inbox was moved there rather
/// than delivered (see `MOVED_MARGIN_MS`), or was marked "Not junk".
fn placed_by_user(item: &Incoming, screened_at: Option<i64>) -> bool {
    item.not_junk || matches!((item.arrived, screened_at), (Some(a), Some(s)) if a < s - MOVED_MARGIN_MS)
}

fn incoming(uid: u32, header: &[u8]) -> Incoming {
    let Some(msg) = crate::mime::parser().parse_headers(header) else {
        return Incoming { uid, from: None, list: false, refs: Vec::new(), arrived: None, not_junk: false };
    };
    let headers = msg.headers();
    let precedence_list =
        headers.get("Precedence").map(|h| String::from_utf8_lossy(h.raw_value()).trim().eq_ignore_ascii_case("list")).unwrap_or(false);
    let list = headers.contains("List-Id") || headers.contains("List-Post") || precedence_list;
    let ids = |l: Option<mail_parser::TextList<'_>>| -> Vec<String> {
        l.map(|l| l.iter().map(|s| s.trim_matches(|c| c == '<' || c == '>').to_string()).filter(|s| !s.is_empty()).collect())
            .unwrap_or_default()
    };
    let mut refs = ids(msg.in_reply_to());
    refs.extend(ids(msg.references()));
    refs.dedup();
    Incoming { uid, from: crate::mime::addresses(msg.from()).into_iter().next(), list, refs, arrived: None, not_junk: false }
}

fn normalize(email: &str) -> Result<String> {
    let email = email.trim().to_lowercase();
    if email.is_empty() || !email.contains('@') {
        return Err(Error::invalid("Invalid e-mail address."));
    }
    Ok(email)
}

impl MailClient {
    fn screener_state(&self) -> State {
        self.store().get_value(self.owner(), STATE).ok().flatten().and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default()
    }

    fn update_screener<R>(&self, change: impl FnOnce(&mut State) -> R) -> Result<R> {
        self.store().update_value(self.owner(), STATE, |s: &mut State| Ok(change(s)))
    }

    pub fn screener_settings(&self) -> Settings {
        let s = self.screener_state();
        Settings { enabled: s.enabled, folder: s.folder, allowed: s.allowed, blocked: s.blocked }
    }

    /// Turns screening on or off. Turning it on remembers everyone who has
    /// mail in the inbox (so the inbox is never swept) and creates the
    /// Screener folder; new mail is screened from then on.
    pub async fn set_screener(&self, enabled: bool) -> Result<Settings> {
        if enabled {
            let (validity, next, senders) = self.inbox_senders().await?;
            self.store().update_value(self.owner(), KNOWN, |known: &mut Vec<String>| {
                let mut all: HashSet<String> = known.drain(..).collect();
                all.extend(senders);
                *known = all.into_iter().collect();
                known.sort();
                Ok(())
            })?;
            let folder = self.screener_folder().await?;
            self.update_screener(|s| {
                s.enabled = true;
                s.folder = Some(folder);
                s.mark = Some((validity, next));
                s.screened_at = Some(chrono::Utc::now().timestamp_millis());
            })?;
        } else {
            self.update_screener(|s| {
                s.enabled = false;
                if !s.active() {
                    s.mark = None;
                }
            })?;
        }
        Ok(self.screener_settings())
    }

    /// Removes a sender from the allowed and blocked lists.
    pub fn screener_forget(&self, email: &str) -> Result<Settings> {
        let email = normalize(email)?;
        self.update_screener(|s| s.forget(&email))?;
        Ok(self.screener_settings())
    }

    /// The senders of every inbox message (lower-cased), with the inbox's
    /// UIDVALIDITY and UIDNEXT.
    async fn inbox_senders(&self) -> Result<(u32, u32, HashSet<String>)> {
        with_conn!(self.pool(), true, |conn| {
            let sel = conn.select("INBOX").await?;
            let mut senders = HashSet::new();
            if sel.exists > 0 {
                let fetches: Vec<_> = conn.session.uid_fetch("1:*", "(UID BODY.PEEK[HEADER.FIELDS (FROM)])").await?.try_collect().await?;
                for f in &fetches {
                    if let Some(from) = incoming(f.uid.unwrap_or(0), f.header().unwrap_or_default()).from {
                        senders.insert(from.email.to_lowercase());
                    }
                }
                conn.drain_unsolicited();
            }
            Ok((sel.uid_validity, sel.uid_next, senders))
        })
    }

    /// The Screener folder, created when missing.
    async fn screener_folder(&self) -> Result<String> {
        let state = self.screener_state();
        let exists = |path: &str| self.cached_folders().is_some_and(|l| l.get(path).is_some());
        if let Some(path) = state.folder.as_deref().filter(|p| exists(p)) {
            return Ok(path.to_string());
        }
        self.folders(false).await?;
        if let Some(path) = state.folder.as_deref().filter(|p| exists(p)) {
            return Ok(path.to_string());
        }
        let list = self.cached_folders().ok_or_else(|| Error::internal("No folder list."))?;
        let path = crate::imap::child_path(&list, None, FOLDER_NAME)?;
        if list.get(&path).is_none() {
            self.create_folder(None, FOLDER_NAME).await?;
            self.folders(false).await?;
        }
        let saved = path.clone();
        self.update_screener(|s| s.folder = Some(saved))?;
        Ok(path)
    }

    /// The Screener folder if it exists, without creating it.
    async fn existing_screener_folder(&self) -> Result<Option<String>> {
        let Some(path) = self.screener_state().folder else { return Ok(None) };
        if self.cached_folders().is_none_or(|l| l.get(&path).is_none()) {
            self.folders(false).await?;
        }
        Ok(self.cached_folders().filter(|l| l.get(&path).is_some()).map(|_| path))
    }

    async fn fetch_incoming(&self, uids: &[u32]) -> Result<Vec<Incoming>> {
        let uids = uids.to_vec();
        with_conn!(self.pool(), true, |conn| {
            conn.select("INBOX").await?;
            let mut out = Vec::new();
            for chunk in uids.chunks(CHUNK) {
                let query = format!("(UID FLAGS INTERNALDATE BODY.PEEK[HEADER.FIELDS ({HEADERS})])");
                let fetches: Vec<_> = conn.session.uid_fetch(uid_set(chunk), &query).await?.try_collect().await?;
                for f in &fetches {
                    if let Some(uid) = f.uid {
                        let mut item = incoming(uid, f.header().unwrap_or_default());
                        item.arrived = f.internal_date().map(|d| d.timestamp_millis());
                        item.not_junk = f.flags().any(|fl| {
                            matches!(fl, async_imap::types::Flag::Custom(k) if k.eq_ignore_ascii_case("$notjunk") || k.eq_ignore_ascii_case("notjunk"))
                        });
                        out.push(item);
                    }
                }
            }
            conn.drain_unsolicited();
            Ok(out)
        })
    }

    /// Whether a message with one of `ids` as its Message-ID, or among its
    /// References, is in Sent.
    async fn in_sent(&self, ids: &[String]) -> bool {
        let Ok(Some(sent)) = self.role_path(FolderRole::Sent).await else { return false };
        let ids = ids.to_vec();
        let found: Result<bool> = async {
            with_conn!(self.pool(), true, |conn| {
                let sel = conn.select(&sent).await?;
                if sel.exists == 0 {
                    return Ok(false);
                }
                Ok(!conn.related_uids(&ids).await?.is_empty())
            })
        }
        .await;
        found.unwrap_or(false)
    }

    fn in_contacts(&self, email: &str) -> bool {
        self.store()
            .contacts(self.owner(), email, true, 50)
            .map(|list| list.iter().any(|c| c.emails.iter().any(|e| e.trim().eq_ignore_ascii_case(email))))
            .unwrap_or(false)
    }

    /// Decides and moves new inbox messages; returns the UIDs moved out.
    async fn screen(&self, state: &State, uids: &[u32]) -> Result<Vec<u32>> {
        let items = self.fetch_incoming(uids).await?;
        let mut known: HashSet<String> = self.my_addresses();
        known.extend(state.allowed.iter().map(|s| s.email.to_lowercase()));
        if state.enabled {
            let snapshot: Vec<String> =
                self.store().get_value(self.owner(), KNOWN)?.and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default();
            known.extend(snapshot);
        }
        let blocked: HashSet<String> = state.blocked.iter().map(|s| s.email.to_lowercase()).collect();
        let (mut screened, mut junk) = (Vec::new(), Vec::new());
        // One sender's verdict serves all their messages of the batch.
        let mut verdicts: HashMap<String, Verdict> = HashMap::new();
        for item in items {
            if placed_by_user(&item, state.screened_at) {
                continue;
            }
            let sender = item.from.as_ref().map(|a| a.email.trim().to_lowercase());
            let mut facts = Facts {
                blocked: sender.as_ref().is_some_and(|s| blocked.contains(s)),
                known: sender.as_ref().is_some_and(|s| known.contains(s) || verdicts.get(s) == Some(&Verdict::Keep) || self.in_contacts(s)),
                list: item.list,
                sender,
                reply_to_mine: false,
            };
            let mut verdict = decide(state.enabled, &facts);
            if verdict == Verdict::Screen && !item.refs.is_empty() && self.in_sent(&item.refs).await {
                facts.reply_to_mine = true;
                verdict = decide(state.enabled, &facts);
            }
            match verdict {
                Verdict::Keep => {
                    if let Some(s) = facts.sender.filter(|_| facts.known) {
                        verdicts.insert(s, Verdict::Keep);
                    }
                }
                Verdict::Screen => screened.push(item.uid),
                Verdict::Junk => junk.push(item.uid),
            }
        }
        let mut moved = Vec::new();
        if !screened.is_empty() {
            let folder = self.screener_folder().await?;
            self.move_messages("INBOX", &screened, &folder).await?;
            moved.extend(screened);
        }
        if !junk.is_empty() {
            self.junk("INBOX", &junk, true).await?;
            moved.extend(junk);
        }
        Ok(moved)
    }

    fn advance_mark(&self, validity: u32, next: u32) {
        let _ = self.update_screener(|s| {
            if !s.active() {
                s.mark = None;
                return;
            }
            s.mark = match s.mark {
                Some((v, n)) if v == validity => Some((v, n.max(next))),
                _ => Some((validity, next)),
            };
            s.screened_at = Some(chrono::Utc::now().timestamp_millis());
        });
    }

    /// Screens messages the inbox watcher saw arrive; returns the UIDs moved
    /// out of the inbox. Errors are logged: the messages stay where they are
    /// and the next start of the watcher screens them again.
    pub(crate) async fn screen_arrived(&self, validity: u32, uids: &[u32]) -> Vec<u32> {
        let state = self.screener_state();
        let Some(&last) = uids.iter().max() else { return Vec::new() };
        if !state.active() {
            return Vec::new();
        }
        match self.screen(&state, uids).await {
            Ok(moved) => {
                self.advance_mark(validity, last + 1);
                moved
            }
            Err(e) => {
                tracing::warn!("screener: new mail not screened: {}", e.detail.unwrap_or(e.message));
                Vec::new()
            }
        }
    }

    /// Screens what arrived since the last screened message (at sign-in and
    /// when the watcher reconnects). The first time, or after the inbox's
    /// UIDVALIDITY changed, it starts from the next message.
    pub(crate) async fn screen_since_mark(&self, validity: u32, uid_next: u32) {
        let state = self.screener_state();
        if !state.active() {
            return;
        }
        let from = match state.mark {
            Some((v, from)) if v == validity => from,
            _ => {
                self.advance_mark(validity, uid_next);
                return;
            }
        };
        if from >= uid_next {
            return;
        }
        let uids: Result<Vec<u32>> = async {
            with_conn!(self.pool(), true, |conn| {
                conn.select("INBOX").await?;
                let mut uids = Vec::new();
                conn.raw_each(&format!("UID SEARCH UID {from}:*"), |resp| {
                    if let async_imap::imap_proto::Response::MailboxData(async_imap::imap_proto::MailboxDatum::Search(list)) = resp {
                        uids.extend(list.iter().copied());
                    }
                })
                .await?;
                Ok(uids)
            })
        }
        .await;
        match uids {
            Ok(mut uids) => {
                uids.retain(|&u| u >= from);
                if uids.is_empty() {
                    self.advance_mark(validity, uid_next);
                    return;
                }
                match self.screen(&state, &uids).await {
                    Ok(_) => self.advance_mark(validity, uid_next.max(uids.iter().max().copied().unwrap_or(0) + 1)),
                    Err(e) => tracing::warn!("screener: mail that arrived meanwhile not screened: {}", e.detail.unwrap_or(e.message)),
                }
            }
            Err(e) => tracing::warn!("screener: inbox not searched: {}", e.detail.unwrap_or(e.message)),
        }
    }

    /// The messages waiting in the Screener folder, by sender, newest first.
    pub async fn screener_list(&self) -> Result<Vec<SenderGroup>> {
        let Some(folder) = self.existing_screener_folder().await? else { return Ok(Vec::new()) };
        let items = with_conn!(self.pool(), true, |conn| {
            let sel = conn.select(&folder).await?;
            if sel.exists == 0 {
                return Ok(Vec::new());
            }
            let uids = conn.newest_uids(&Filter::default(), MAX_LISTED).await?;
            conn.fetch_summaries(&folder, &uids).await
        })?;
        let mut groups: Vec<SenderGroup> = Vec::new();
        let mut index: HashMap<String, usize> = HashMap::new();
        for m in items {
            let Some(from) = m.from.first().cloned() else { continue };
            let key = from.email.trim().to_lowercase();
            let i = *index.entry(key).or_insert_with(|| {
                groups.push(SenderGroup { sender: from.clone(), count: 0, unread: 0, latest: 0, messages: Vec::new() });
                groups.len() - 1
            });
            let g = &mut groups[i];
            g.count += 1;
            if !m.flags.seen {
                g.unread += 1;
            }
            g.latest = g.latest.max(m.date);
            if g.sender.name.is_none() {
                g.sender.name = from.name;
            }
            g.messages.push(m);
        }
        for g in &mut groups {
            g.messages.sort_by_key(|m| std::cmp::Reverse(m.date));
            g.messages.truncate(PER_SENDER);
        }
        groups.sort_by_key(|g| std::cmp::Reverse(g.latest));
        Ok(groups)
    }

    /// Allows (`allow`) or blocks a sender: remembers it and moves their
    /// messages from the Screener folder to the inbox, or to Junk.
    pub async fn screener_decide(&self, email: &str, allow: bool) -> Result<Decision> {
        let email = normalize(email)?;
        let folder = self.existing_screener_folder().await?;
        let mine = match &folder {
            Some(folder) => with_conn!(self.pool(), true, |conn| {
                let sel = conn.select(folder).await?;
                if sel.exists == 0 {
                    return Ok(Vec::new());
                }
                let mut uids = Vec::new();
                conn.raw_each(&format!("UID SEARCH FROM {}", crate::imap::quote(&email)), |resp| {
                    if let async_imap::imap_proto::Response::MailboxData(async_imap::imap_proto::MailboxDatum::Search(list)) = resp {
                        uids.extend(list.iter().copied());
                    }
                })
                .await?;
                // FROM is a substring search: keep the sender's own.
                let found = conn.fetch_summaries(folder, &uids).await?;
                Ok(found
                    .into_iter()
                    .filter(|m| m.from.first().is_some_and(|a| a.email.trim().eq_ignore_ascii_case(&email)))
                    .collect::<Vec<_>>())
            })?,
            None => Vec::new(),
        };
        let name = mine.iter().find_map(|m| m.from.first().and_then(|a| a.name.clone()));
        let entry = Sender { email: email.clone(), name, at: chrono::Utc::now().timestamp_millis() };
        self.update_screener(|s| {
            s.forget(&email);
            if allow {
                s.allowed.push(entry);
            } else {
                // Blocking starts the screening of new mail if it was off.
                if !s.active() {
                    s.mark = None;
                }
                s.blocked.push(entry);
            }
        })?;
        let uids: Vec<u32> = mine.iter().map(|m| m.uid).collect();
        let moved = match folder {
            Some(folder) if !uids.is_empty() => {
                Some(if allow { self.move_messages(&folder, &uids, "INBOX").await? } else { self.junk(&folder, &uids, true).await? })
            }
            _ => None,
        };
        Ok(Decision { email, moved })
    }

    /// Takes an allow or block back: the sender is forgotten and the moved
    /// messages go back to the Screener folder.
    pub async fn screener_undo(&self, email: &str, moved: Option<(String, Vec<u32>)>) -> Result<()> {
        let email = normalize(email)?;
        self.update_screener(|s| s.forget(&email))?;
        let Some((from, uids)) = moved.filter(|(_, u)| !u.is_empty()) else { return Ok(()) };
        let folder = self.screener_folder().await?;
        if from == folder {
            return Ok(());
        }
        let junk = self.role_path(FolderRole::Junk).await?;
        if junk.as_deref() == Some(from.as_str()) {
            let f = from.clone();
            let u = uids.clone();
            // Servers without keywords refuse; the move still matters.
            let _: Result<()> = async {
                with_conn!(self.pool(), true, |conn| {
                    conn.select(&f).await?;
                    let _ = conn.store_flags(&u, &[], &["$Junk"]).await;
                    Ok(())
                })
            }
            .await;
        }
        self.move_messages(&from, &uids, &folder).await.map(|_| ())
    }
}

/// The `screener.*` methods of `rpc::dispatch`.
pub(crate) async fn dispatch(client: &MailClient, method: &str, p: Value) -> Result<Value> {
    let p = if p.is_null() { json!({}) } else { p };
    match method {
        "screener.get" => crate::rpc::ok(client.screener_settings()),
        "screener.setEnabled" => {
            #[derive(Deserialize)]
            struct A {
                enabled: bool,
            }
            let a: A = crate::rpc::params(p)?;
            crate::rpc::ok(client.set_screener(a.enabled).await?)
        }
        "screener.list" => crate::rpc::ok(client.screener_list().await?),
        "screener.decide" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            enum Choice {
                Allow,
                Block,
            }
            #[derive(Deserialize)]
            struct A {
                email: String,
                verdict: Choice,
            }
            let a: A = crate::rpc::params(p)?;
            crate::rpc::ok(client.screener_decide(&a.email, matches!(a.verdict, Choice::Allow)).await?)
        }
        "screener.undo" => {
            #[derive(Deserialize)]
            struct MovedArg {
                folder: String,
                uids: Vec<u32>,
            }
            #[derive(Deserialize)]
            struct A {
                email: String,
                #[serde(default)]
                moved: Option<MovedArg>,
            }
            let a: A = crate::rpc::params(p)?;
            client.screener_undo(&a.email, a.moved.map(|m| (m.folder, m.uids))).await?;
            crate::rpc::ok(())
        }
        "screener.forget" => {
            let a: EmailArg = crate::rpc::params(p)?;
            crate::rpc::ok(client.screener_forget(&a.email)?)
        }
        _ => Err(Error::new(ErrorKind::NotFound, format!("Unknown method: {method}"))),
    }
}

#[derive(Deserialize)]
struct EmailArg {
    email: String,
}

#[cfg(test)]
mod tests {
    use super::*;

    fn facts(sender: &str) -> Facts {
        Facts { sender: Some(sender.into()), ..Default::default() }
    }

    #[test]
    fn rules() {
        // Strangers wait; known senders, lists and replies stay.
        assert_eq!(decide(true, &facts("x@example.com")), Verdict::Screen);
        assert_eq!(decide(true, &Facts { known: true, ..facts("x@example.com") }), Verdict::Keep);
        assert_eq!(decide(true, &Facts { list: true, ..facts("x@example.com") }), Verdict::Keep);
        assert_eq!(decide(true, &Facts { reply_to_mine: true, ..facts("x@example.com") }), Verdict::Keep);
        // Blocked senders go to Junk, even when known or with the screener off.
        assert_eq!(decide(true, &Facts { blocked: true, known: true, ..facts("x@example.com") }), Verdict::Junk);
        assert_eq!(decide(false, &Facts { blocked: true, ..facts("x@example.com") }), Verdict::Junk);
        // Off: nothing else moves. No sender: nothing to decide on.
        assert_eq!(decide(false, &facts("x@example.com")), Verdict::Keep);
        assert_eq!(decide(true, &Facts::default()), Verdict::Keep);
    }

    #[test]
    fn headers_read() {
        let raw = b"From: \"Ana Souza\" <Ana@Example.com>\r\nList-Id: <news.example.com>\r\nIn-Reply-To: <a@x>\r\nReferences: <r1@x> <a@x>\r\n\r\n";
        let i = incoming(7, raw);
        assert_eq!(i.from.as_ref().map(|a| a.email.as_str()), Some("Ana@Example.com"));
        assert!(i.list);
        assert_eq!(i.refs, ["a@x", "r1@x", "a@x"]);
        let plain = incoming(8, b"From: x@y.com\r\nPrecedence: list\r\n\r\n");
        assert!(plain.list && plain.refs.is_empty());
        let bulk = incoming(9, b"From: x@y.com\r\nPrecedence: bulk\r\n\r\n");
        assert!(!bulk.list);
        assert!(incoming(10, b"Subject: no sender\r\n\r\n").from.is_none());
    }

    #[test]
    fn lists_and_marks() {
        let mut s = State { enabled: false, mark: Some((1, 10)), ..Default::default() };
        let at = 0;
        s.blocked.push(Sender { email: "x@y.com".into(), name: None, at });
        s.allowed.push(Sender { email: "a@b.com".into(), name: None, at });
        assert!(s.active());
        s.forget("A@B.com");
        assert!(s.allowed.is_empty() && s.mark.is_some());
        // Nothing left to do: the mark is dropped, so a later start begins
        // with the next message instead of sweeping what came meanwhile.
        s.forget("X@Y.COM");
        assert!(!s.active() && s.mark.is_none());
        assert!(normalize(" Ana@X.com ").is_ok_and(|e| e == "ana@x.com"));
        assert!(normalize("nope").is_err());
    }

    #[test]
    fn mail_put_back_stays() {
        let hour = MOVED_MARGIN_MS;
        let item = |arrived: Option<i64>, not_junk: bool| Incoming { uid: 1, from: None, list: false, refs: Vec::new(), arrived, not_junk };
        let last = Some(10 * hour);
        // Delivered since the last pass, or just before it (clocks).
        assert!(!placed_by_user(&item(Some(11 * hour), false), last));
        assert!(!placed_by_user(&item(Some(10 * hour - hour / 2), false), last));
        // Days old: moved in from another folder.
        assert!(placed_by_user(&item(Some(2 * hour), false), last));
        assert!(placed_by_user(&item(Some(11 * hour), true), last));
        // Nothing to compare with: screened.
        assert!(!placed_by_user(&item(None, false), last));
        assert!(!placed_by_user(&item(Some(0), false), None));
    }
}

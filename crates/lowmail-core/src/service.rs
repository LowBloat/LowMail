//! One signed-in mail account: everything the UI asks for, on top of the
//! IMAP pool, SMTP, ManageSieve and the local store.

use std::collections::{HashMap, VecDeque};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Weak};
use std::time::{Duration, Instant};

use parking_lot::Mutex;
use serde::{Deserialize, Serialize};
use tokio::sync::{broadcast, watch};

use crate::cache::{CachePolicy, MailCache};
use crate::compose::{self, DraftMeta, QuoteStyle, ResolvedAttachment};
use crate::error::{Error, ErrorKind, Result};
use crate::followup::FollowUps;
use crate::imap::{FolderList, Pool};
use crate::mime::{self, ReadOptions};
pub use crate::model::SendResult;
use crate::model::*;
pub use crate::oauth::Credentials;
use crate::outbox::{self, Failure, Outbox};
use crate::sanitize;
use crate::scheduled::{self, Scheduled};
use crate::sieve;
use crate::smtp;
use crate::store::Store;
use crate::threads::{self, ThreadCache};
use crate::trust::{self, TrustContext};
use crate::unsubscribe;

/// Runs `$body` (an async block body using `$conn: &mut Conn`) on a pooled
/// connection with a time limit. A connection that fails at the network
/// level is dropped, and the body runs once more on a fresh connection when
/// `$retry` allows it. A macro rather than a closure so the futures stay `Send`.
macro_rules! with_conn {
    ($pool:expr, $retry:expr, |$conn:ident| $body:expr) => {{
        let mut attempt = 0;
        loop {
            attempt += 1;
            let mut pooled = $pool.get_checked(!$retry).await?;
            let result = {
                let $conn = pooled.conn();
                match tokio::time::timeout(crate::imap::COMMAND_TIMEOUT, async { $body }).await {
                    Ok(r) => r,
                    Err(_) => Err(Error::new(ErrorKind::Network, "The server did not answer in time.")),
                }
            };
            match result {
                Err(e) if e.is_connection_error() => {
                    pooled.broken = true;
                    drop(pooled);
                    if $retry && attempt < 2 {
                        continue;
                    }
                    break Err(e);
                }
                other => break other,
            }
        }
    }};
}
pub(crate) use with_conn;

// Labels, snooze and scheduled sending (they use `with_conn!` above).
mod labeling;
// The local copy of the mail and offline answers.
mod sync;
mod timers;

/// Raw messages kept in memory so switching between them is instant.
const CACHE_BYTES: usize = 64 * 1024 * 1024;
pub const MAX_UPLOAD: usize = 50 * 1024 * 1024;
const MAX_UPLOADS_TOTAL: usize = 200 * 1024 * 1024;
const UPLOAD_TTL: Duration = Duration::from_secs(24 * 3600);
/// Results of a search in every folder.
const SEARCH_ALL_LIMIT: usize = 300;
/// Messages whose conversation links one command fetches.
const THREAD_BATCH: usize = 2000;

#[derive(Default)]
struct RawCache {
    map: HashMap<(String, u32, u32), Arc<Vec<u8>>>,
    order: VecDeque<(String, u32, u32)>,
    bytes: usize,
}

impl RawCache {
    fn get(&self, key: &(String, u32, u32)) -> Option<Arc<Vec<u8>>> {
        self.map.get(key).cloned()
    }

    fn put(&mut self, key: (String, u32, u32), raw: Arc<Vec<u8>>) {
        if raw.len() > CACHE_BYTES / 4 || self.map.contains_key(&key) {
            return;
        }
        self.bytes += raw.len();
        self.order.push_back(key.clone());
        self.map.insert(key, raw);
        while self.bytes > CACHE_BYTES {
            let Some(old) = self.order.pop_front() else { break };
            if let Some(v) = self.map.remove(&old) {
                self.bytes -= v.len();
            }
        }
    }

    fn forget_folder(&mut self, folder: &str) {
        self.map.retain(|k, _| k.0 != folder);
        self.order.retain(|k| k.0 != folder);
        self.bytes = self.map.values().map(|v| v.len()).sum();
    }
}

struct StoredUpload {
    info: Upload,
    bytes: Arc<Vec<u8>>,
    created: Instant,
}

#[derive(Debug, Clone, Default, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct FlagChange {
    pub seen: Option<bool>,
    pub flagged: Option<bool>,
    pub answered: Option<bool>,
    pub forwarded: Option<bool>,
}

/// Where moved messages went and their UIDs there (empty when the server
/// does not tell), so the UI can undo the move.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Moved {
    pub folder: String,
    pub uids: Vec<u32>,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct AccountInfo {
    pub id: String,
    pub email: String,
    pub name: String,
    pub capabilities: Vec<String>,
    pub filters: bool,
}

pub struct MailClient {
    owner: String,
    pool: Arc<Pool>,
    store: Arc<Store>,
    cache: Mutex<RawCache>,
    uploads: Mutex<HashMap<String, StoredUpload>>,
    folders: Mutex<Option<FolderList>>,
    events: broadcast::Sender<MailEvent>,
    stop_watch: Mutex<Option<watch::Sender<bool>>>,
    /// Engine tests only: one-click unsubscribe may reach local servers.
    unsubscribe_local: AtomicBool,
    /// Messages held before sending ("undo send").
    outbox: Outbox,
    /// Messages scheduled for a date and time, kept in the store.
    scheduled: Scheduled,
    /// Follow-up reminders, kept in the store (followup.rs).
    followups: FollowUps,
    /// Stops the timer loop (scheduled sending, snooze).
    stop_timers: Mutex<Option<watch::Sender<bool>>>,
    /// Conversations of the folders listed grouped.
    threads: Mutex<ThreadCache>,
    /// Use the server's `THREAD=REFERENCES` when offered (engine tests turn it off).
    server_threads: AtomicBool,
    /// The optional AI assistant's policy and running requests (`ai`).
    ai: crate::ai::Assistant,
    /// Calendars and contacts on a CalDAV/CardDAV server (`dav`).
    dav: crate::dav::Dav,
    /// The local copy of the mail (`cache.rs`, `service/sync.rs`), when
    /// the shell allows it and the user keeps it on.
    local: Mutex<Option<Arc<MailCache>>>,
    /// What the shell allows; `None`: no copy at all.
    cache_policy: Option<CachePolicy>,
    /// Rows of the copy are written from the server one request at a time.
    sync_lock: tokio::sync::Mutex<()>,
    /// The server could not be reached the last time it was asked.
    offline: AtomicBool,
    /// Until when requests answer from the copy without trying the server.
    offline_until: Mutex<Option<Instant>>,
    /// Unlocked OpenPGP keys, in memory only (`pgp/`).
    pgp_keys: Arc<crate::pgp::Keyring>,
}

impl MailClient {
    /// Signs in (the first connection checks the password) and returns the client.
    pub async fn connect(
        account: AccountConfig,
        password: String,
        store: Arc<Store>,
        owner: String,
        pool_size: usize,
    ) -> Result<Arc<MailClient>> {
        Self::connect_with(account, password, store, owner, pool_size, None).await
    }

    /// [`MailClient::connect`] with a local copy of the mail as `cache`
    /// allows. With `offline_start`, an account whose server cannot be
    /// reached opens from the copy (when it has one).
    pub async fn connect_with(
        account: AccountConfig,
        password: String,
        store: Arc<Store>,
        owner: String,
        pool_size: usize,
        cache: Option<CachePolicy>,
    ) -> Result<Arc<MailClient>> {
        Self::sign_in(account, Credentials::Password(password), store, owner, pool_size, cache).await
    }

    /// [`MailClient::connect_with`] for any credentials: a password or an
    /// OAuth token source (the first connection checks them).
    pub async fn sign_in(
        account: AccountConfig,
        credentials: Credentials,
        store: Arc<Store>,
        owner: String,
        pool_size: usize,
        cache: Option<CachePolicy>,
    ) -> Result<Arc<MailClient>> {
        let pool = Pool::new(account, credentials, pool_size);
        // Connections enable mod-sequences from the first one on; the copy
        // itself is only opened once the password was accepted (or, offline,
        // for an account allowed to open without it), so no file is made
        // for a name typed at a failed sign-in.
        let wanted = cache.as_ref().is_some_and(|policy| sync::wanted(&store, &owner, policy));
        pool.set_modseq(wanted);
        let mut offline = false;
        let mut local = None;
        match pool.get().await {
            Ok(_) => local = cache.as_ref().filter(|_| wanted).and_then(|policy| sync::open_local(&store, &owner, policy)),
            Err(e) => {
                if e.kind == ErrorKind::Network
                    && let Some(policy) = cache.as_ref().filter(|p| p.offline_start && wanted)
                    && policy.dir.as_ref().is_some_and(|dir| crate::cache::file_for(dir, &owner).exists())
                {
                    local = sync::open_local(&store, &owner, policy).filter(|l| sync::has_folders(l));
                }
                if local.is_none() {
                    return Err(e);
                }
                offline = true;
            }
        }
        pool.set_modseq(local.is_some());
        let (events, _) = broadcast::channel(64);
        let client = Arc::new_cyclic(|me: &Weak<MailClient>| {
            let held = me.clone();
            let deliver = outbox::deliver(move |draft, save_copy| {
                let me = held.clone();
                async move {
                    match me.upgrade() {
                        Some(client) => client.deliver_held(draft, save_copy).await,
                        None => Err(Failure { error: Error::new(ErrorKind::SessionExpired, "The account was closed."), rescued: None }),
                    }
                }
            });
            let timed = me.clone();
            let send_scheduled = scheduled::sender(move |draft, files, save_copy| {
                let me = timed.clone();
                async move {
                    match me.upgrade() {
                        Some(client) => client.send_resolved(draft, files, save_copy).await,
                        None => Err(Error::new(ErrorKind::SessionExpired, "The account was closed.")),
                    }
                }
            });
            let checking = me.clone();
            let check_reply = crate::followup::checker(move |record| {
                let me = checking.clone();
                async move {
                    match me.upgrade() {
                        Some(client) => client.has_reply(&record).await,
                        None => Err(Error::new(ErrorKind::SessionExpired, "The account was closed.")),
                    }
                }
            });
            let scheduled = Scheduled::new(store.clone(), owner.clone(), send_scheduled, events.clone());
            MailClient {
                followups: FollowUps::new(store.clone(), owner.clone(), check_reply, events.clone(), scheduled.wake.clone()),
                scheduled,
                owner,
                pool,
                store,
                cache: Mutex::new(RawCache::default()),
                uploads: Mutex::new(HashMap::new()),
                folders: Mutex::new(None),
                outbox: Outbox::new(deliver, events.clone()),
                events,
                stop_watch: Mutex::new(None),
                unsubscribe_local: AtomicBool::new(false),
                stop_timers: Mutex::new(None),
                threads: Mutex::new(ThreadCache::default()),
                server_threads: AtomicBool::new(true),
                ai: crate::ai::Assistant::default(),
                dav: crate::dav::Dav::default(),
                local: Mutex::new(local),
                cache_policy: cache,
                sync_lock: tokio::sync::Mutex::new(()),
                offline: AtomicBool::new(offline),
                offline_until: Mutex::new(offline.then(|| Instant::now() + sync::OFFLINE_FOR)),
                pgp_keys: Arc::new(crate::pgp::Keyring::default()),
            }
        });
        client.start_timers();
        Ok(client)
    }

    pub fn account(&self) -> &AccountConfig {
        self.pool.account()
    }

    pub fn owner(&self) -> &str {
        &self.owner
    }

    pub fn store(&self) -> &Arc<Store> {
        &self.store
    }

    pub(crate) fn pool(&self) -> &Arc<Pool> {
        &self.pool
    }

    pub(crate) fn followups(&self) -> &FollowUps {
        &self.followups
    }

    /// The account's password; empty when it signs in with OAuth (see
    /// [`MailClient::credentials`]).
    pub fn password(&self) -> &str {
        self.pool.password()
    }

    /// How the account signs in (password or OAuth tokens).
    pub fn credentials(&self) -> &Credentials {
        self.pool.credentials()
    }

    pub fn info(&self) -> AccountInfo {
        let a = self.account();
        AccountInfo {
            id: a.id.clone(),
            email: a.email.clone(),
            name: a.name.clone(),
            capabilities: self.pool.caps().map(|c| c.list()).unwrap_or_default(),
            filters: a.sieve.is_some(),
        }
    }

    /// The AI assistant: the shell sets what it allows with `set_policy`.
    pub fn ai(&self) -> &crate::ai::Assistant {
        &self.ai
    }

    /// Calendars and contacts: the shell sets what it allows with
    /// `set_dav_policy`.
    pub fn dav(&self) -> &crate::dav::Dav {
        &self.dav
    }

    /// The account's unlocked OpenPGP keys.
    pub fn keyring(&self) -> &Arc<crate::pgp::Keyring> {
        &self.pgp_keys
    }

    pub fn subscribe(&self) -> broadcast::Receiver<MailEvent> {
        self.events.subscribe()
    }

    pub(crate) fn emit(&self, event: MailEvent) {
        let _ = self.events.send(event);
    }

    /// Starts watching the inbox for new mail (IDLE, or polling).
    pub fn start_watching(self: &Arc<Self>) {
        let mut guard = self.stop_watch.lock();
        if guard.is_some() {
            return;
        }
        let (tx, rx) = watch::channel(false);
        *guard = Some(tx);
        tokio::spawn(crate::imap::watch::run(Arc::downgrade(self), rx));
    }

    /// Signs out: held messages go out first, then the connections close.
    /// Scheduled messages and snoozed ones stay in the store for the next
    /// sign-in.
    pub async fn close(&self) {
        if let Some(tx) = self.stop_timers.lock().take() {
            let _ = tx.send(true);
        }
        self.ai.close();
        self.dav.close();
        self.outbox.close().await;
        // Held messages went out above, signed with the keys still unlocked.
        self.pgp_keys.lock(None);
        if let Some(tx) = self.stop_watch.lock().take() {
            let _ = tx.send(true);
        }
        self.pool.close().await;
        // A web session's copy must not outlive it.
        if self.cache_policy.as_ref().is_some_and(|p| p.wipe_on_close) {
            self.drop_copy();
        }
    }

    // ---- folders -------------------------------------------------------

    pub async fn folders(&self, counts: bool) -> Result<Vec<Folder>> {
        let server = async {
            let list = with_conn!(self.pool, true, |conn| conn.list_folders(counts).await)?;
            self.save_folders(&list);
            Ok(list)
        };
        let list = self.or_copy(server, || self.saved_folders()).await?;
        let folders = list.folders.clone();
        *self.folders.lock() = Some(list);
        Ok(folders)
    }

    /// The last folder list, without asking the server.
    pub fn cached_folders(&self) -> Option<FolderList> {
        self.folders.lock().clone()
    }

    async fn folder_list(&self) -> Result<FolderList> {
        if let Some(list) = self.folders.lock().clone() {
            return Ok(list);
        }
        let list = with_conn!(self.pool, true, |conn| conn.list_folders(false).await)?;
        *self.folders.lock() = Some(list.clone());
        Ok(list)
    }

    pub async fn role_path(&self, role: FolderRole) -> Result<Option<String>> {
        Ok(self.folder_list().await?.by_role(role).map(|f| f.path.clone()))
    }

    /// The folder with `role`, created with a default name when missing.
    pub(crate) async fn ensure_role(&self, role: FolderRole) -> Result<String> {
        if let Some(path) = self.role_path(role).await? {
            return Ok(path);
        }
        let name = match role {
            FolderRole::Inbox => return Ok("INBOX".into()),
            FolderRole::Sent => "Sent",
            FolderRole::Drafts => "Drafts",
            FolderRole::Trash => "Trash",
            FolderRole::Junk => "Junk",
            FolderRole::Archive => "Archive",
            FolderRole::Snoozed => "Snoozed",
        };
        let list = self.folder_list().await?;
        let path = crate::imap::child_path(&list, None, name)?;
        if list.get(&path).is_none() {
            let p = path.clone();
            with_conn!(self.pool, false, |conn| conn.create_folder(&p).await)?;
        }
        *self.folders.lock() = None;
        Ok(path)
    }

    pub async fn create_folder(&self, parent: Option<String>, name: &str) -> Result<String> {
        let list = self.folder_list().await?;
        let path = crate::imap::child_path(&list, parent.as_deref(), name)?;
        if list.get(&path).is_some() {
            return Err(Error::invalid("A folder with this name already exists."));
        }
        let p = path.clone();
        with_conn!(self.pool, false, |conn| conn.create_folder(&p).await)?;
        *self.folders.lock() = None;
        Ok(path)
    }

    pub async fn rename_folder(&self, path: &str, new_name: &str, new_parent: Option<Option<String>>) -> Result<String> {
        let list = self.folder_list().await?;
        let folder = list.get(path).ok_or_else(|| Error::not_found("The folder does not exist."))?;
        if folder.role == Some(FolderRole::Inbox) {
            return Err(Error::invalid("The inbox cannot be renamed."));
        }
        let parent = match new_parent {
            Some(p) => p,
            None => folder.parent.clone(),
        };
        if parent.as_deref().is_some_and(|p| p == path || p.starts_with(&format!("{path}{}", list.delimiter.as_deref().unwrap_or("/")))) {
            return Err(Error::invalid("A folder cannot be moved into itself."));
        }
        let target = crate::imap::child_path(&list, parent.as_deref(), new_name)?;
        if target == path {
            return Ok(target);
        }
        if list.get(&target).is_some() {
            return Err(Error::invalid("A folder with this name already exists."));
        }
        let (from, to) = (path.to_string(), target.clone());
        with_conn!(self.pool, false, |conn| conn.rename_folder(&from, &to).await)?;
        *self.folders.lock() = None;
        self.cache.lock().forget_folder(path);
        self.copy_forget(path, Some(&list));
        Ok(target)
    }

    pub async fn delete_folder(&self, path: &str) -> Result<()> {
        let list = self.folder_list().await?;
        let folder = list.get(path).ok_or_else(|| Error::not_found("The folder does not exist."))?;
        if folder.role == Some(FolderRole::Inbox) {
            return Err(Error::invalid("The inbox cannot be deleted."));
        }
        // Children first, deepest first.
        let delim = list.delimiter.clone().unwrap_or_else(|| "/".into());
        let mut doomed: Vec<String> =
            list.folders.iter().filter(|f| f.path.starts_with(&format!("{path}{delim}"))).map(|f| f.path.clone()).collect();
        doomed.sort_by_key(|p| std::cmp::Reverse(p.matches(delim.as_str()).count()));
        doomed.push(path.to_string());
        with_conn!(self.pool, false, |conn| {
            for p in &doomed {
                conn.delete_folder(p).await?;
            }
            Ok(())
        })?;
        *self.folders.lock() = None;
        self.cache.lock().forget_folder(path);
        self.copy_forget(path, Some(&list));
        Ok(())
    }

    pub async fn set_subscribed(&self, path: &str, subscribed: bool) -> Result<()> {
        with_conn!(self.pool, true, |conn| conn.set_subscribed(path, subscribed).await)?;
        *self.folders.lock() = None;
        Ok(())
    }

    pub async fn empty_folder(&self, path: &str) -> Result<()> {
        with_conn!(self.pool, false, |conn| {
            conn.select(path).await?;
            conn.delete_all().await
        })?;
        self.cache.lock().forget_folder(path);
        self.copy_forget(path, None);
        self.emit(MailEvent::FolderChanged { folder: path.to_string() });
        Ok(())
    }

    pub async fn mark_folder_read(&self, path: &str) -> Result<()> {
        with_conn!(self.pool, true, |conn| {
            conn.select(path).await?;
            conn.store_flags_all(&["\\Seen"]).await
        })
    }

    pub async fn counts(&self, paths: &[String]) -> Result<Vec<FolderCount>> {
        let paths = paths.to_vec();
        with_conn!(self.pool, true, |conn| Ok(conn.counts(&paths).await))
    }

    // ---- messages ------------------------------------------------------

    pub async fn list(&self, folder: &str, offset: u32, limit: u32, sort: &Sort, filter: &Filter) -> Result<MessagePage> {
        let limit = limit.clamp(1, 500);
        // Messages back from snooze go on top of a newest-first list until read.
        let back = self.back_from_snooze(folder, sort);
        let local = self.local();
        let server = async {
            let _sync = self.sync_guard(&local).await;
            with_conn!(self.pool, true, |conn| {
                let (sel, current) = self.open_folder(conn, local.as_deref(), folder).await?;
                let mut uids = conn.sorted_uids(sort, filter).await?;
                if let Some(l) = local.as_deref().filter(|_| filter.is_empty()) {
                    // Every message of the folder: the copy forgets the others.
                    sync::keep(l.retain(folder, sel.uid_validity, &uids));
                }
                if !back.is_empty() {
                    let present: Vec<u32> = uids.iter().filter(|u| back.contains(u)).copied().collect();
                    if !present.is_empty() {
                        let unread: std::collections::HashSet<u32> =
                            conn.fetch_summaries(folder, &present).await?.into_iter().filter(|s| !s.flags.seen).map(|s| s.uid).collect();
                        let (mut top, rest): (Vec<u32>, Vec<u32>) = uids.into_iter().partition(|u| unread.contains(u));
                        top.extend(rest);
                        uids = top;
                    }
                }
                let page: Vec<u32> = uids.iter().skip(offset as usize).take(limit as usize).copied().collect();
                let items = self.rows(conn, local.as_deref(), folder, &sel, current, &page).await?;
                Ok(MessagePage {
                    folder: folder.to_string(),
                    uid_validity: sel.uid_validity,
                    total: uids.len() as u32,
                    offset,
                    items,
                    uids,
                    threads: None,
                    cached: false,
                    offline: false,
                })
            })
        };
        let mut page = self.or_copy(server, || self.page_from_copy(folder, (offset, limit), sort, filter, false, true)).await?;
        if !page.offline {
            self.mark_snoozed(&mut page.items);
        }
        Ok(page)
    }

    /// The list from the local copy alone, at once (`None` without one):
    /// shown while the server's answer comes.
    pub fn list_cached(&self, folder: &str, offset: u32, limit: u32, sort: &Sort, filter: &Filter, grouped: bool) -> Option<MessagePage> {
        if filter.query.as_ref().is_some_and(|q| crate::imap::validate_query(q).is_err()) {
            return None;
        }
        self.page_from_copy(folder, (offset, limit.clamp(1, 500)), sort, filter, grouped, self.offline_now())
    }

    /// The list grouped by conversation: each conversation where its first
    /// message in `sort` order is, its messages after it (see `threads.rs`).
    pub async fn list_conversations(&self, folder: &str, offset: u32, limit: u32, sort: &Sort, filter: &Filter) -> Result<MessagePage> {
        let limit = limit.clamp(1, 500);
        // Conversations with a message back from snooze go on top until read,
        // as in the flat list.
        let back = self.back_from_snooze(folder, sort);
        let local = self.local();
        let server = async {
            let _sync = self.sync_guard(&local).await;
            with_conn!(self.pool, true, |conn| {
                let (sel, current) = self.open_folder(conn, local.as_deref(), folder).await?;
                let sorted = conn.sorted_uids(sort, filter).await?;
                if let Some(l) = local.as_deref().filter(|_| filter.is_empty()) {
                    sync::keep(l.retain(folder, sel.uid_validity, &sorted));
                }
                let mut threads = self.conversations_of(conn, folder, sel.uid_validity, &sorted).await?;
                if !back.is_empty() {
                    let present: Vec<u32> = sorted.iter().filter(|u| back.contains(u)).copied().collect();
                    if !present.is_empty() {
                        let unread: std::collections::HashSet<u32> =
                            conn.fetch_summaries(folder, &present).await?.into_iter().filter(|s| !s.flags.seen).map(|s| s.uid).collect();
                        let (mut top, rest): (Vec<Vec<u32>>, Vec<Vec<u32>>) =
                            threads.into_iter().partition(|t| t.iter().any(|u| unread.contains(u)));
                        top.extend(rest);
                        threads = top;
                    }
                }
                let uids: Vec<u32> = threads.iter().flatten().copied().collect();
                let page: Vec<u32> = uids.iter().skip(offset as usize).take(limit as usize).copied().collect();
                let items = self.rows(conn, local.as_deref(), folder, &sel, current, &page).await?;
                Ok(MessagePage {
                    folder: folder.to_string(),
                    uid_validity: sel.uid_validity,
                    total: uids.len() as u32,
                    offset,
                    items,
                    uids,
                    threads: Some(threads),
                    cached: false,
                    offline: false,
                })
            })
        };
        let mut page = self.or_copy(server, || self.page_from_copy(folder, (offset, limit), sort, filter, true, true)).await?;
        if !page.offline {
            self.mark_snoozed(&mut page.items);
        }
        Ok(page)
    }

    /// Conversations of `order` (UIDs of the selected folder): from the
    /// cache, else from the server's `THREAD=REFERENCES`, else grouped here
    /// from the links of every message of the folder (fetched once per
    /// UIDVALIDITY, then only for new messages).
    async fn conversations_of(&self, conn: &mut crate::imap::Conn, folder: &str, validity: u32, order: &[u32]) -> Result<Vec<Vec<u32>>> {
        if let Some(found) = self.threads.lock().ready(folder, validity, order) {
            return Ok(found);
        }
        let server = conn.caps.has("THREAD=REFERENCES")
            && self.server_threads.load(Ordering::Relaxed)
            && self.threads.lock().try_server(folder, validity);
        if server {
            match conn.thread_references().await {
                Ok(threads) => {
                    let mut cache = self.threads.lock();
                    cache.set_server(folder, validity, &threads);
                    // Messages the answer missed (arrived meanwhile) stand alone.
                    return Ok(cache.known(folder, validity, order));
                }
                Err(e) if e.kind == ErrorKind::Server => self.threads.lock().server_refused(folder, validity),
                Err(e) => return Err(e),
            }
        }
        let all = conn.all_uids().await?;
        let missing = self.threads.lock().missing(folder, validity, &all);
        // Messages kept in the local copy need no trip to the server.
        let missing = self.links_from_copy(folder, validity, missing);
        // In batches, kept as they come: a retry after a timeout goes on
        // where this one stopped.
        for batch in missing.chunks(THREAD_BATCH) {
            let links = conn.thread_links(batch).await?;
            self.threads.lock().add_links(folder, validity, links);
        }
        let mut cache = self.threads.lock();
        cache.regroup(folder, validity, &all);
        Ok(cache.known(folder, validity, order))
    }

    /// Engine tests only: group in the engine even when the server offers
    /// `THREAD=REFERENCES`.
    #[doc(hidden)]
    pub fn disable_server_threads_for_tests(&self) {
        self.server_threads.store(false, Ordering::Relaxed);
    }

    /// Summaries for UIDs the UI already knows (rows scrolled into view).
    pub async fn summaries(&self, folder: &str, uids: &[u32]) -> Result<Vec<MessageSummary>> {
        let local = self.local();
        let server = async {
            let _sync = self.sync_guard(&local).await;
            let mut items = with_conn!(self.pool, true, |conn| {
                let (sel, current) = self.open_folder(conn, local.as_deref(), folder).await?;
                self.rows(conn, local.as_deref(), folder, &sel, current, uids).await
            })?;
            self.mark_snoozed(&mut items);
            Ok(items)
        };
        self.or_copy(server, || self.summaries_from_copy(folder, uids)).await
    }

    /// [`MailClient::search_all`] grouped by conversation.
    pub async fn search_all_conversations(&self, filter: &Filter) -> Result<GroupedResults> {
        let items = self.search_all(filter).await?;
        let threads = threads::group_summaries(&items);
        Ok(GroupedResults { items, threads })
    }

    /// Searches every folder; newest first.
    pub async fn search_all(&self, filter: &Filter) -> Result<Vec<MessageSummary>> {
        // A bad query fails once here, not silently in every folder below.
        if let Some(q) = &filter.query {
            crate::imap::validate_query(q)?;
        }
        let server = async {
            let folders: Vec<Folder> = self.folders(false).await?.into_iter().filter(|f| f.selectable).collect();
            if self.is_offline() && self.local().is_some() {
                // The folder list came from the copy.
                return Err(Error::new(ErrorKind::Network, "The server cannot be reached."));
            }
            let local = self.local();
            let mut all: Vec<MessageSummary> = Vec::new();
            for f in folders {
                let path = f.path.clone();
                let _sync = self.sync_guard(&local).await;
                let found = async {
                    with_conn!(self.pool, true, |conn| {
                        let (sel, current) = self.open_folder(conn, local.as_deref(), &path).await?;
                        if sel.exists == 0 {
                            return Ok(Vec::new());
                        }
                        let uids = conn.newest_uids(filter, SEARCH_ALL_LIMIT).await?;
                        self.rows(conn, local.as_deref(), &path, &sel, current, &uids).await
                    })
                }
                .await;
                match found {
                    Ok(items) => all.extend(items),
                    Err(e) if e.is_connection_error() => return Err(e),
                    Err(_) => {}
                }
            }
            all.sort_by_key(|m| std::cmp::Reverse(m.date));
            all.truncate(SEARCH_ALL_LIMIT);
            self.mark_snoozed(&mut all);
            Ok(all)
        };
        self.or_copy(server, || self.search_copy(filter, SEARCH_ALL_LIMIT)).await
    }

    async fn raw_and_flags(&self, folder: &str, uid: u32) -> Result<(Arc<Vec<u8>>, Flags)> {
        let local = self.local();
        let server = async {
            with_conn!(self.pool, true, |conn| {
                let sel = conn.select(folder).await?;
                let key = (folder.to_string(), sel.uid_validity, uid);
                let mut cached = self.cache.lock().get(&key);
                if cached.is_none()
                    && let Some(l) = &local
                    && let Ok(Some(raw)) = l.body(folder, sel.uid_validity, uid)
                {
                    let raw = Arc::new(raw);
                    self.cache.lock().put(key.clone(), raw.clone());
                    cached = Some(raw);
                }
                if let Some(raw) = cached {
                    let flags = conn.fetch_flags(&[uid]).await?.into_iter().next().map(|(_, f)| f);
                    return match flags {
                        Some(flags) => Ok((raw, flags)),
                        None => {
                            self.copy_removed(folder, &[uid]);
                            Err(Error::not_found("The message no longer exists. It may have been moved or deleted."))
                        }
                    };
                }
                let (raw, flags) = conn.fetch_raw(uid).await?;
                self.keep_body(folder, sel.uid_validity, uid, &raw);
                let raw = Arc::new(raw);
                self.cache.lock().put(key, raw.clone());
                Ok((raw, flags))
            })
        };
        self.or_copy(server, || self.raw_from_copy(folder, uid)).await
    }

    pub async fn raw(&self, folder: &str, uid: u32) -> Result<Arc<Vec<u8>>> {
        Ok(self.raw_and_flags(folder, uid).await?.0)
    }

    /// The account's domains and the domains the reader knows (own
    /// addresses, identities, contacts and people written to), for the
    /// trust signals of the messages they read.
    fn trust_context(&self) -> TrustContext {
        let a = self.account();
        let mut account_domains: Vec<String> = trust::domain_of(&a.email).into_iter().collect();
        account_domains.push(a.imap.host.trim().to_lowercase());
        let mut known_domains = self.store.contact_domains(&self.owner).unwrap_or_default();
        known_domains.extend(trust::domain_of(&a.email));
        if let Ok(identities) = self.identities() {
            known_domains.extend(identities.iter().filter_map(|i| trust::domain_of(&i.email)));
        }
        known_domains.sort();
        known_domains.dedup();
        TrustContext { account_domains, known_domains }
    }

    /// A message as the engine reads it for itself (receipts, the AI
    /// assistant): never decrypted; an encrypted message has no body.
    pub async fn message(&self, folder: &str, uid: u32, allow_remote: bool, mark_seen: bool) -> Result<Message> {
        self.message_with(folder, uid, allow_remote, mark_seen, false).await
    }

    /// A message for the reading pane, with OpenPGP applied: decrypted with
    /// the unlocked keys, signatures checked (`pgp/`).
    pub async fn open_message(&self, folder: &str, uid: u32, allow_remote: bool, mark_seen: bool) -> Result<Message> {
        self.message_with(folder, uid, allow_remote, mark_seen, true).await
    }

    async fn message_with(&self, folder: &str, uid: u32, allow_remote: bool, mark_seen: bool, decrypt: bool) -> Result<Message> {
        let (raw, flags) = self.raw_and_flags(folder, uid).await?;
        let opts = ReadOptions { allow_remote, trust: self.trust_context() };
        let mut message = mime::parse_message(&raw, folder, uid, flags, &opts)?;
        if decrypt {
            message = self.read_protected(&raw, message, &opts)?;
        } else {
            crate::pgp::hide_encrypted(&raw, &mut message);
        }
        if let Some(info) = message.unsubscribe_info.as_mut() {
            info.unsubscribed_at = self.store.unsubscribed_at(&self.owner, &info.list)?;
        }
        self.annotate_invites(&mut message);
        self.keep_text(&message);
        // Offline, the message stays unread (changes need the server).
        if mark_seen && !message.summary.flags.seen && !self.offline_now() {
            match self.set_flags(folder, &[uid], &FlagChange { seen: Some(true), ..Default::default() }).await {
                Ok(()) => message.summary.flags.seen = true,
                Err(e) if e.kind == ErrorKind::Network && self.local().is_some() => {}
                Err(e) => return Err(e),
            }
        }
        Ok(message)
    }

    /// The conversation of a message: messages of the same folder and of Sent
    /// linked by Message-ID and References, oldest first. Empty when the
    /// message stands alone.
    pub async fn thread(&self, folder: &str, uid: u32) -> Result<Vec<MessageSummary>> {
        let raw = self.raw(folder, uid).await?;
        let head = mime::summary_from_headers(&raw, folder, uid, 0, None, Flags::default(), false);
        let mut ids: Vec<String> = head.references.clone();
        ids.extend(head.in_reply_to.clone());
        ids.extend(head.message_id.clone());
        ids.dedup();
        // Offline the message is shown alone.
        if ids.is_empty() || self.offline_now() {
            return Ok(Vec::new());
        }
        let mut folders = vec![folder.to_string()];
        if let Some(sent) = self.role_path(FolderRole::Sent).await?
            && sent != folder
        {
            folders.push(sent);
        }
        if let Some(inbox) = Some("INBOX".to_string()).filter(|i| !folders.contains(i)) {
            folders.push(inbox);
        }
        let mut found: Vec<MessageSummary> = Vec::new();
        for f in folders {
            let ids = ids.clone();
            let items = with_conn!(self.pool, true, |conn| {
                let sel = conn.select(&f).await?;
                if sel.exists == 0 {
                    return Ok(Vec::new());
                }
                let uids = conn.related_uids(&ids).await?;
                conn.fetch_summaries(&f, &uids).await
            });
            if let Ok(items) = items {
                found.extend(items);
            }
        }
        // The same message can be in two folders (a copy in Sent and INBOX).
        let mut seen = std::collections::HashSet::new();
        found.retain(|m| m.message_id.as_ref().map(|id| seen.insert(id.clone())).unwrap_or(true));
        found.sort_by_key(|m| m.date);
        Ok(if found.len() > 1 { found } else { Vec::new() })
    }

    /// An image attachment as a `data:` URL for previews (at most 8 MB).
    pub async fn attachment_data(&self, folder: &str, uid: u32, part: &str) -> Result<String> {
        let (_, ct, bytes) = self.attachment(folder, uid, part).await?;
        if !ct.starts_with("image/") || ct == "image/svg+xml" {
            return Err(Error::invalid("Only images have a preview."));
        }
        if bytes.len() > 8 * 1024 * 1024 {
            return Err(Error::new(ErrorKind::TooLarge, "The image is too large for a preview."));
        }
        Ok(format!("data:{ct};base64,{}", base64::Engine::encode(&base64::engine::general_purpose::STANDARD, bytes)))
    }

    /// One part of a message; the parts of an encrypted message are those
    /// of its decrypted content (the key must be unlocked).
    pub async fn attachment(&self, folder: &str, uid: u32, part: &str) -> Result<(String, String, Vec<u8>)> {
        let raw = self.readable_raw(folder, uid).await?;
        mime::extract_part(&raw, part)
    }

    /// File name for downloading a whole message.
    pub fn eml_name(raw: &[u8]) -> String {
        let subject = mime::subject_of(raw);
        let clean: String = subject.chars().map(|c| if "/\\:*?\"<>|".contains(c) || c.is_control() { '_' } else { c }).collect();
        let clean = clean.trim();
        format!("{}.eml", if clean.is_empty() { "message" } else { clean })
    }

    pub async fn set_flags(&self, folder: &str, uids: &[u32], change: &FlagChange) -> Result<()> {
        let mut add: Vec<&str> = Vec::new();
        let mut remove: Vec<&str> = Vec::new();
        for (value, flag) in
            [(change.seen, "\\Seen"), (change.flagged, "\\Flagged"), (change.answered, "\\Answered"), (change.forwarded, "$Forwarded")]
        {
            match value {
                Some(true) => add.push(flag),
                Some(false) => remove.push(flag),
                None => {}
            }
        }
        if uids.is_empty() || (add.is_empty() && remove.is_empty()) {
            return Ok(());
        }
        with_conn!(self.pool, true, |conn| {
            conn.select(folder).await?;
            conn.store_flags(uids, &add, &remove).await
        })?;
        self.copy_flags_changed(folder, uids, change);
        Ok(())
    }

    pub async fn move_messages(&self, folder: &str, uids: &[u32], dest: &str) -> Result<Moved> {
        if folder == dest || uids.is_empty() {
            return Ok(Moved { folder: dest.to_string(), uids: Vec::new() });
        }
        let created = with_conn!(self.pool, false, |conn| {
            conn.select(folder).await?;
            conn.move_uids(uids, dest).await
        })?;
        self.copy_removed(folder, uids);
        self.emit(MailEvent::FolderChanged { folder: dest.to_string() });
        Ok(Moved { folder: dest.to_string(), uids: created })
    }

    pub async fn copy_messages(&self, folder: &str, uids: &[u32], dest: &str) -> Result<Moved> {
        let created = with_conn!(self.pool, false, |conn| {
            conn.select(folder).await?;
            conn.copy_uids(uids, dest).await
        })?;
        self.emit(MailEvent::FolderChanged { folder: dest.to_string() });
        Ok(Moved { folder: dest.to_string(), uids: created })
    }

    /// Moves to Trash, or deletes for good inside Trash, when `permanent`, or
    /// when there is no Trash. Returns where the messages went, if anywhere.
    pub async fn delete_messages(&self, folder: &str, uids: &[u32], permanent: bool) -> Result<Option<Moved>> {
        let trash = if permanent { None } else { self.role_path(FolderRole::Trash).await? };
        match trash {
            Some(trash) if trash != folder => self.move_messages(folder, uids, &trash).await.map(Some),
            _ => {
                with_conn!(self.pool, false, |conn| {
                    conn.select(folder).await?;
                    conn.delete_uids(uids).await
                })?;
                self.copy_removed(folder, uids);
                Ok(None)
            }
        }
    }

    pub async fn archive(&self, folder: &str, uids: &[u32]) -> Result<Moved> {
        let archive = self.ensure_role(FolderRole::Archive).await?;
        self.move_messages(folder, uids, &archive).await
    }

    /// Marks as spam (moves to Junk) or as not spam (back to the inbox).
    pub async fn junk(&self, folder: &str, uids: &[u32], junk: bool) -> Result<Moved> {
        let dest = if junk { self.ensure_role(FolderRole::Junk).await? } else { "INBOX".to_string() };
        let (add, remove) = if junk { ("$Junk", "$NotJunk") } else { ("$NotJunk", "$Junk") };
        with_conn!(self.pool, true, |conn| {
            conn.select(folder).await?;
            // Servers without keywords refuse; the move still matters.
            let _ = conn.store_flags(uids, &[add], &[remove]).await;
            Ok(())
        })?;
        self.move_messages(folder, uids, &dest).await
    }

    pub async fn quota(&self) -> Result<Option<Quota>> {
        let q = with_conn!(self.pool, true, |conn| conn.quota().await)?;
        Ok(q.map(|(used, limit)| Quota { used, limit }))
    }

    // ---- uploads -------------------------------------------------------

    pub fn add_upload(&self, filename: &str, content_type: &str, bytes: Vec<u8>) -> Result<Upload> {
        if bytes.len() > MAX_UPLOAD {
            return Err(Error::new(ErrorKind::TooLarge, format!("Files can have at most {} MB.", MAX_UPLOAD / 1024 / 1024)));
        }
        let mut uploads = self.uploads.lock();
        uploads.retain(|_, u| u.created.elapsed() < UPLOAD_TTL);
        let total: usize = uploads.values().map(|u| u.bytes.len()).sum();
        if total + bytes.len() > MAX_UPLOADS_TOTAL {
            return Err(Error::new(ErrorKind::TooLarge, "Too many attached files. Send or discard some messages first."));
        }
        let filename = filename.replace(['/', '\\', '\0'], "_");
        let content_type = if content_type.trim().is_empty() || !content_type.contains('/') {
            guess_type(&filename).to_string()
        } else {
            content_type.to_ascii_lowercase()
        };
        let info = Upload { id: uuid::Uuid::new_v4().to_string(), filename, content_type, size: bytes.len() as u64 };
        uploads.insert(info.id.clone(), StoredUpload { info: info.clone(), bytes: Arc::new(bytes), created: Instant::now() });
        Ok(info)
    }

    pub fn upload_bytes(&self, id: &str) -> Option<(Upload, Arc<Vec<u8>>)> {
        self.uploads.lock().get(id).map(|u| (u.info.clone(), u.bytes.clone()))
    }

    pub fn delete_upload(&self, id: &str) {
        self.uploads.lock().remove(id);
    }

    async fn resolve_attachments(&self, list: &[DraftAttachment]) -> Result<Vec<ResolvedAttachment>> {
        let mut out = Vec::new();
        for a in list {
            let bytes = match &a.source {
                AttachmentSource::Upload { id } => {
                    let (_, bytes) = self
                        .upload_bytes(id)
                        .ok_or_else(|| Error::not_found(format!("The attached file \"{}\" expired. Attach it again.", a.filename)))?;
                    bytes.as_ref().clone()
                }
                AttachmentSource::Part { folder, uid, part } => self.attachment(folder, *uid, part).await?.2,
                AttachmentSource::Message { folder, uid } => self.raw(folder, *uid).await?.as_ref().clone(),
            };
            out.push(ResolvedAttachment {
                filename: a.filename.clone(),
                content_type: a.content_type.clone(),
                bytes,
                inline: a.inline,
                content_id: a.content_id.clone(),
            });
        }
        Ok(out)
    }

    // ---- composing -----------------------------------------------------

    pub fn identities(&self) -> Result<Vec<Identity>> {
        let a = self.account();
        self.store.identities_or_default(&self.owner, &a.email, &a.name)
    }

    pub async fn prepare(&self, mode: ComposeMode, source: Option<MessageRef>, html: bool, style: &QuoteStyle) -> Result<Draft> {
        let identities = self.identities()?;
        let Some(source) = source.filter(|_| mode != ComposeMode::New) else {
            let identity = identities.iter().find(|i| i.is_default).or(identities.first());
            let mut draft = Draft {
                mode: ComposeMode::New,
                identity_id: identity.map(|i| i.id.clone()),
                from: identity.map(|i| Address::new(Some(i.name.clone()), i.email.clone())),
                html: html.then(String::new),
                ..Default::default()
            };
            draft.pgp = self.pgp_defaults(&draft, false);
            return Ok(draft);
        };
        // The original as stored (forwarded as a file as it is) and as read:
        // an encrypted message is quoted from its decrypted content.
        let stored = self.raw(&source.folder, source.uid).await?;
        let encrypted = crate::pgp::mime::is_encrypted(&stored);
        let raw = self.readable_raw(&source.folder, source.uid).await?;
        let mut original = mime::parse_message(
            &raw,
            &source.folder,
            source.uid,
            Flags::default(),
            &ReadOptions { allow_remote: style.remote_images, ..Default::default() },
        )?;
        self.open_inline(&raw, &mut original);
        if original.pgp.as_ref().is_some_and(|p| p.encrypted && p.decryption != Some(crate::pgp::Decryption::Decrypted)) {
            return Err(Error::invalid("Unlock your OpenPGP key to open this message.").with_detail("pgp-locked"));
        }
        // The engine's link marks are for the reading pane only.
        original.html = original.html.map(|h| sanitize::strip_link_marks(&sanitize::strip_style_blocks(&h)));
        let mut draft = compose::prepare(mode, &original, source.clone(), &identities, style, html);
        if mode != ComposeMode::Draft {
            // A reply to an encrypted message starts encrypted.
            draft.pgp = self.pgp_defaults(&draft, encrypted && matches!(mode, ComposeMode::Reply | ComposeMode::ReplyAll));
        }

        let keep_files = matches!(mode, ComposeMode::Forward | ComposeMode::EditAsNew | ComposeMode::Draft);
        if keep_files {
            for a in original.attachments.iter().filter(|a| !a.inline) {
                let (filename, content_type, bytes) = mime::extract_part(&raw, &a.part)?;
                let up = self.add_upload(&filename, &content_type, bytes)?;
                draft.attachments.push(DraftAttachment {
                    source: AttachmentSource::Upload { id: up.id },
                    filename: up.filename,
                    content_type: up.content_type,
                    size: up.size,
                    inline: false,
                    content_id: None,
                });
            }
        }
        if mode == ComposeMode::ForwardAttachment {
            // As stored: an encrypted original stays encrypted.
            let name = Self::eml_name(&stored);
            let up = self.add_upload(&name, "message/rfc822", stored.as_ref().clone())?;
            draft.attachments.push(DraftAttachment {
                source: AttachmentSource::Upload { id: up.id },
                filename: up.filename,
                content_type: up.content_type,
                size: up.size,
                inline: false,
                content_id: None,
            });
        }
        if mode == ComposeMode::Draft {
            draft.draft_ref = Some(source);
        }
        Ok(draft)
    }

    fn sender(&self, draft: &Draft) -> Result<(Address, Option<Identity>)> {
        let identities = self.identities()?;
        let identity = draft
            .identity_id
            .as_ref()
            .and_then(|id| identities.iter().find(|i| &i.id == id))
            .or_else(|| draft.from.as_ref().and_then(|f| identities.iter().find(|i| i.email.eq_ignore_ascii_case(&f.email))))
            .or_else(|| identities.iter().find(|i| i.is_default))
            .cloned();
        let from = match (&identity, &draft.from) {
            (Some(i), _) => Address::new(Some(i.name.clone()), i.email.clone()),
            (None, Some(f)) => f.clone(),
            (None, None) => Address::new(Some(self.account().name.clone()), self.account().email.clone()),
        };
        Ok((from, identity))
    }

    fn meta(draft: &Draft, identity: &Option<Identity>) -> DraftMeta {
        DraftMeta {
            identity_id: identity.as_ref().map(|i| i.id.clone()),
            source: draft.source.clone(),
            mode: draft.mode,
            html: draft.html.is_some(),
            request_receipt: draft.request_receipt,
            follow_up: draft.follow_up,
            pgp: draft.pgp,
        }
    }

    /// Appends a message to `folder` and returns its UID when known. A
    /// connection the server dropped is retried once on a new one, after
    /// checking by Message-ID that the first try did not land, so the
    /// message is never stored twice.
    pub(crate) async fn append_unique(&self, folder: &str, flags: &[&str], raw: &[u8], message_id: &str) -> Result<Option<u32>> {
        let mut retry = false;
        loop {
            let result = with_conn!(self.pool, false, |conn| {
                if retry {
                    conn.select(folder).await?;
                    if let Some(uid) = conn.find_by_message_id(message_id).await? {
                        return Ok(Some(uid));
                    }
                }
                match conn.append(folder, flags, raw).await? {
                    Some((_, uid)) => Ok(Some(uid)),
                    None => {
                        conn.select(folder).await?;
                        conn.find_by_message_id(message_id).await
                    }
                }
            });
            match result {
                Err(e) if e.is_connection_error() && !retry => retry = true,
                other => return other,
            }
        }
    }

    /// Saves the draft in Drafts (replacing the previous save).
    pub async fn save_draft(&self, mut draft: Draft) -> Result<Draft> {
        let (from, identity) = self.sender(&draft)?;
        let files = self.resolve_attachments(&draft.attachments).await?;
        let meta = Self::meta(&draft, &identity);
        let built = compose::build(&draft, &from, &files, true, Some(&meta))?;
        let drafts = self.ensure_role(FolderRole::Drafts).await?;
        // A message to be encrypted is kept encrypted to the sender.
        let raw = self.pgp_outgoing(&draft, &from, built.raw, crate::pgp::Purpose::Draft)?;
        let message_id = built.message_id.clone();
        let uid = self.append_unique(&drafts, &["\\Draft", "\\Seen"], &raw, &message_id).await?;
        if let Some(old) = draft.draft_ref.take()
            && !(old.folder == drafts && Some(old.uid) == uid)
        {
            let _ = self.delete_messages(&old.folder, &[old.uid], true).await;
        }
        draft.message_id = Some(built.message_id);
        draft.draft_ref = uid.map(|uid| MessageRef { folder: drafts.clone(), uid });
        draft.from = Some(from);
        self.emit(MailEvent::FolderChanged { folder: drafts });
        Ok(draft)
    }

    pub async fn discard_draft(&self, draft_ref: &MessageRef) -> Result<()> {
        self.delete_messages(&draft_ref.folder, &[draft_ref.uid], true).await.map(|_| ())
    }

    /// The sender and envelope recipients of `draft`, after adding the
    /// identity's automatic Bcc and Reply-To; checks every address.
    fn envelope(&self, draft: &mut Draft) -> Result<(Address, Vec<String>)> {
        let (from, identity) = self.sender(draft)?;
        if let Some(i) = &identity {
            if let Some(bcc) = i.bcc.as_ref().map(|b| b.trim()).filter(|b| !b.is_empty())
                && !draft.bcc.iter().any(|a| a.email.eq_ignore_ascii_case(bcc))
            {
                draft.bcc.push(Address::new(None, bcc));
            }
            if draft.reply_to.is_empty()
                && let Some(rt) = i.reply_to.as_ref().map(|r| r.trim()).filter(|r| !r.is_empty())
            {
                draft.reply_to.push(Address::new(None, rt));
            }
        }
        let recipients = compose::envelope_recipients(draft);
        if recipients.is_empty() {
            return Err(Error::invalid("Add at least one recipient."));
        }
        for r in &recipients {
            compose::validate_address(r)?;
        }
        compose::validate_address(&from.email)?;
        Ok((from, recipients))
    }

    /// Holds a message in the outbox until `send_at` (milliseconds since the
    /// epoch), then sends it like `send`. Checked now, so a message that
    /// cannot go out is refused at once rather than when the timer fires.
    pub fn send_later(&self, draft: Draft, save_copy: bool, send_at: i64) -> Result<OutboxItem> {
        let (from, _) = self.envelope(&mut draft.clone())?;
        self.pgp_check(&draft, &from)?;
        for a in &draft.attachments {
            if let AttachmentSource::Upload { id } = &a.source
                && self.upload_bytes(id).is_none()
            {
                return Err(Error::not_found(format!("The attached file \"{}\" expired. Attach it again.", a.filename)));
            }
        }
        self.outbox.hold(draft, save_copy, send_at)
    }

    /// Takes a held message back, exactly as it was handed in (or as saved
    /// in Drafts after a failure), so the editor can reopen it.
    pub fn cancel_send(&self, id: &str) -> Result<Draft> {
        self.outbox.cancel(id)
    }

    pub fn outbox(&self) -> Vec<OutboxItem> {
        self.outbox.list()
    }

    /// Held messages that have not gone out yet.
    pub fn pending_sends(&self) -> usize {
        self.outbox.pending()
    }

    /// Forgets a failed message the user has seen.
    pub fn dismiss_send(&self, id: &str) -> Result<()> {
        self.outbox.dismiss(id)
    }

    /// Sends every held message now (quitting the app, installing an update).
    pub async fn flush_outbox(&self) {
        self.outbox.flush().await;
    }

    /// Stops (`false`) or starts again accepting messages to hold; while
    /// stopped, `send_later` is refused and nothing new waits.
    pub fn set_outbox_open(&self, open: bool) {
        self.outbox.set_open(open);
    }

    /// The outbox's delivery: `send`, and when that fails, a copy in Drafts
    /// so the message is not lost even if nobody reopens it.
    async fn deliver_held(&self, draft: Draft, save_copy: bool) -> outbox::Delivered {
        match self.send(draft.clone(), save_copy).await {
            Ok(result) => Ok(result),
            Err(error) => {
                let rescued = match self.save_draft(draft).await {
                    Ok(saved) => Some(Box::new(saved)),
                    Err(e) => {
                        tracing::warn!("unsent message not saved in Drafts: {}", e.detail.unwrap_or(e.message));
                        None
                    }
                };
                Err(Failure { error, rescued })
            }
        }
    }

    pub async fn send(&self, draft: Draft, save_copy: bool) -> Result<SendResult> {
        // Checked before the files are fetched, so a bad address fails fast.
        self.envelope(&mut draft.clone())?;
        let files = self.resolve_attachments(&draft.attachments).await?;
        self.send_resolved(draft, files, save_copy).await
    }

    /// `send` with the files already resolved, in the order of the draft's
    /// attachments (scheduled messages keep their bytes in the store).
    pub(crate) async fn send_resolved(&self, mut draft: Draft, files: Vec<ResolvedAttachment>, save_copy: bool) -> Result<SendResult> {
        let (from, recipients) = self.envelope(&mut draft)?;
        let mut outgoing = compose::build(&draft, &from, &files, false, None)?;
        outgoing.raw = self.pgp_outgoing(&draft, &from, outgoing.raw, crate::pgp::Purpose::Send)?;
        draft.message_id = Some(outgoing.message_id.clone());
        smtp::send(self.account(), self.credentials(), &from.email, &recipients, &outgoing.raw).await?;

        let mut warnings = Vec::new();
        let mut saved = false;
        let mut sent_copy = None;
        if save_copy {
            let mut copy = compose::build(&draft, &from, &files, true, None)?;
            copy.raw = self.pgp_outgoing(&draft, &from, copy.raw, crate::pgp::Purpose::SentCopy)?;
            match self.ensure_role(FolderRole::Sent).await {
                Ok(sent) => match self.append_unique(&sent, &["\\Seen"], &copy.raw, &copy.message_id).await {
                    Ok(uid) => {
                        saved = true;
                        sent_copy = uid.map(|uid| MessageRef { folder: sent.clone(), uid });
                        self.emit(MailEvent::FolderChanged { folder: sent });
                    }
                    Err(e) => {
                        tracing::warn!("copy in Sent not saved: {}", e.detail.unwrap_or(e.message));
                        warnings.push("sentCopyFailed".into());
                    }
                },
                Err(e) => {
                    tracing::warn!("no Sent folder: {}", e.detail.unwrap_or(e.message));
                    warnings.push("noSentFolder".into());
                }
            }
        }
        if let Some(source) = &draft.source {
            let change = match draft.mode {
                ComposeMode::Reply | ComposeMode::ReplyAll => Some(FlagChange { answered: Some(true), ..Default::default() }),
                ComposeMode::Forward | ComposeMode::ForwardAttachment => Some(FlagChange { forwarded: Some(true), ..Default::default() }),
                _ => None,
            };
            if let Some(change) = change {
                let _ = self.set_flags(&source.folder, &[source.uid], &change).await;
            }
        }
        if let Some(old) = &draft.draft_ref {
            let _ = self.delete_messages(&old.folder, &[old.uid], true).await;
        }
        self.record_sent_followup(&draft, &outgoing.message_id, sent_copy);
        let mut people = draft.to.clone();
        people.extend(draft.cc.iter().cloned());
        people.extend(draft.bcc.iter().cloned());
        let _ = self.store.collect(&self.owner, &people);
        for a in &draft.attachments {
            if let AttachmentSource::Upload { id } = &a.source {
                self.delete_upload(id);
            }
        }
        Ok(SendResult { message_id: outgoing.message_id, saved, warnings })
    }

    /// Sends the read receipt a message asked for (RFC 8098) and flags it.
    pub async fn send_receipt(&self, folder: &str, uid: u32) -> Result<()> {
        let message = self.message(folder, uid, false, false).await?;
        let to = message.receipt_to.clone().ok_or_else(|| Error::invalid("The message did not ask for a read receipt."))?;
        let identities = self.identities()?;
        let identity = compose::pick_identity(&message, &identities).cloned();
        let from = identity
            .map(|i| Address::new(Some(i.name), i.email))
            .unwrap_or_else(|| Address::new(Some(self.account().name.clone()), self.account().email.clone()));
        let raw = build_receipt(&message, &from, &to)?;
        smtp::send(self.account(), self.credentials(), &from.email, std::slice::from_ref(&to.email), &raw).await?;
        with_conn!(self.pool, true, |conn| {
            conn.select(folder).await?;
            conn.store_flags(&[uid], &["$MDNSent"], &[]).await
        })
    }

    /// Unsubscribes from the mailing list of a message, with the method
    /// the message offers (see `unsubscribe::plans`): the engine's choice,
    /// or `method` when the interface falls back on another way the message
    /// offers. The one-click POST or the e-mail are sent here and
    /// remembered for the list; a page to open is handed back to the
    /// interface. `save_copy` is the "Keep a copy in Sent" setting.
    pub async fn unsubscribe(
        &self,
        folder: &str,
        uid: u32,
        method: Option<UnsubscribeMethod>,
        save_copy: bool,
    ) -> Result<UnsubscribeResult> {
        let message = self.message(folder, uid, false, false).await?;
        let none = || Error::invalid("This message does not say how to unsubscribe.");
        let info = message.unsubscribe_info.clone().ok_or_else(none)?;
        let plans = unsubscribe::plans(message.unsubscribe.as_deref().unwrap_or_default(), message.unsubscribe_post);
        let plan = match method {
            None => plans.into_iter().next().ok_or_else(none)?,
            Some(m) => plans
                .into_iter()
                .find(|p| p.method() == m)
                .ok_or_else(|| Error::invalid("This message does not offer that way to unsubscribe."))?,
        };
        let (method, target) = (plan.method(), plan.target());
        match plan {
            unsubscribe::Plan::Browser { url } => {
                return Ok(UnsubscribeResult { method, target, url: Some(url), unsubscribed_at: info.unsubscribed_at });
            }
            unsubscribe::Plan::OneClick { url } => unsubscribe::post_one_click(&url, self.unsubscribe_guard()).await?,
            unsubscribe::Plan::Mail { to, subject, body } => self.send_unsubscribe_mail(&message, &to, &subject, &body, save_copy).await?,
        }
        let at = self.store.mark_unsubscribed(&self.owner, &info.list, method.as_str())?;
        Ok(UnsubscribeResult { method, target, url: None, unsubscribed_at: Some(at) })
    }

    fn unsubscribe_guard(&self) -> unsubscribe::Guard {
        if self.unsubscribe_local.load(Ordering::Relaxed) { unsubscribe::Guard::LOCAL_TEST } else { unsubscribe::Guard::STRICT }
    }

    /// Lets one-click unsubscribe POST to plain-HTTP and local addresses,
    /// so the engine tests can run it against a local server. Never called
    /// by the shells, and not reachable through `rpc::dispatch`.
    #[doc(hidden)]
    pub fn allow_local_unsubscribe_for_tests(&self) {
        self.unsubscribe_local.store(true, Ordering::Relaxed);
    }

    /// The unsubscribe e-mail: plain text, from the identity the list
    /// writes to, with a copy in Sent when `save_copy` (the user's setting)
    /// asks for one. The address is not collected for suggestions.
    async fn send_unsubscribe_mail(&self, message: &Message, to: &str, subject: &str, body: &str, save_copy: bool) -> Result<()> {
        compose::validate_address(to)?;
        let identities = self.identities()?;
        let from = compose::pick_identity(message, &identities)
            .map(|i| Address::new(Some(i.name.clone()), i.email.clone()))
            .unwrap_or_else(|| Address::new(Some(self.account().name.clone()), self.account().email.clone()));
        compose::validate_address(&from.email)?;
        let draft = Draft {
            from: Some(from.clone()),
            to: vec![Address::new(None, to)],
            subject: subject.to_string(),
            text: body.to_string(),
            ..Default::default()
        };
        let built = compose::build(&draft, &from, &[], false, None)?;
        smtp::send(self.account(), self.credentials(), &from.email, &[to.to_string()], &built.raw).await?;
        if !save_copy {
            return Ok(());
        }
        match self.ensure_role(FolderRole::Sent).await {
            Ok(sent) => match self.append_unique(&sent, &["\\Seen"], &built.raw, &built.message_id).await {
                Ok(_) => self.emit(MailEvent::FolderChanged { folder: sent }),
                Err(e) => tracing::warn!("unsubscribe copy in Sent not saved: {}", e.detail.unwrap_or(e.message)),
            },
            Err(e) => tracing::warn!("no Sent folder: {}", e.detail.unwrap_or(e.message)),
        }
        Ok(())
    }

    // ---- filters -------------------------------------------------------

    // Each call opens its own ManageSieve connection, and reading or writing
    // the same script twice is harmless, so a dropped connection is retried.

    pub async fn filters(&self) -> Result<sieve::FilterState> {
        match sieve::load(self.account(), self.credentials()).await {
            Err(e) if e.is_connection_error() => sieve::load(self.account(), self.credentials()).await,
            other => other,
        }
    }

    pub async fn save_filters(&self, filters: &sieve::Filters) -> Result<()> {
        match sieve::save(self.account(), self.credentials(), filters).await {
            Err(e) if e.is_connection_error() => sieve::save(self.account(), self.credentials(), filters).await,
            other => other,
        }
    }
}

fn build_receipt(message: &Message, from: &Address, to: &Address) -> Result<Vec<u8>> {
    let subject = format!("Read: {}", message.summary.subject);
    let original_id = message.summary.message_id.clone().unwrap_or_default();
    let domain = from.email.rsplit('@').next().unwrap_or("lowmail.local");
    let boundary = format!("lm-{}", uuid::Uuid::new_v4().simple());
    let date = chrono::Utc::now().to_rfc2822();
    let text = format!("This is a receipt for the message you sent to {}.\r\nIt was displayed on {}.\r\n", from.email, date);
    let report = format!(
        "Reporting-UA: {domain}; LowMail\r\nFinal-Recipient: rfc822;{}\r\nOriginal-Message-ID: <{original_id}>\r\nDisposition: manual-action/MDN-sent-manually; displayed\r\n",
        from.email
    );
    let encode = |s: &str| {
        if s.is_ascii() {
            s.to_string()
        } else {
            format!("=?UTF-8?B?{}?=", base64::Engine::encode(&base64::engine::general_purpose::STANDARD, s))
        }
    };
    let raw = format!(
        "From: {}\r\nTo: {}\r\nSubject: {}\r\nDate: {date}\r\nMessage-ID: <{}@{domain}>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/report; report-type=disposition-notification; boundary=\"{boundary}\"\r\n\r\n--{boundary}\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n{text}\r\n--{boundary}\r\nContent-Type: message/disposition-notification\r\n\r\n{report}\r\n--{boundary}--\r\n",
        mime::format_address(&Address::new(from.name.as_ref().map(|n| encode(n)), from.email.clone())),
        to.email,
        encode(&subject),
        uuid::Uuid::new_v4(),
    );
    Ok(raw.into_bytes())
}

/// Content type from a file name, for uploads that arrive without one.
pub fn guess_type(filename: &str) -> &'static str {
    let ext = filename.rsplit('.').next().unwrap_or("").to_ascii_lowercase();
    match ext.as_str() {
        "pdf" => "application/pdf",
        "png" => "image/png",
        "jpg" | "jpeg" => "image/jpeg",
        "gif" => "image/gif",
        "webp" => "image/webp",
        "svg" => "image/svg+xml",
        "txt" | "log" => "text/plain",
        "csv" => "text/csv",
        "html" | "htm" => "text/html",
        "ics" => "text/calendar",
        "vcf" => "text/vcard",
        "eml" => "message/rfc822",
        "zip" => "application/zip",
        "doc" => "application/msword",
        "docx" => "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
        "xls" => "application/vnd.ms-excel",
        "xlsx" => "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
        "ppt" => "application/vnd.ms-powerpoint",
        "pptx" => "application/vnd.openxmlformats-officedocument.presentationml.presentation",
        "odt" => "application/vnd.oasis.opendocument.text",
        "ods" => "application/vnd.oasis.opendocument.spreadsheet",
        "mp3" => "audio/mpeg",
        "mp4" => "video/mp4",
        "json" => "application/json",
        "xml" => "application/xml",
        _ => "application/octet-stream",
    }
}

/// Checks that the IMAP and SMTP servers accept the account's sign-in.
pub async fn test_account(account: &AccountConfig, credentials: &Credentials) -> Result<()> {
    let conn = crate::imap::Conn::open(account, credentials).await?;
    conn.logout().await;
    smtp::test(account, credentials).await.map_err(|e| {
        let mut e = e;
        e.message = format!("Incoming mail works, but the outgoing server failed: {}", e.message);
        e
    })
}

#[cfg(test)]
mod send_check {
    use super::*;
    fn assert_send<T: Send>(_: T) {}
    #[allow(dead_code)]
    fn futures_are_send(c: Arc<MailClient>) {
        let f = Filter::default();
        let s = Sort::default();
        assert_send(async move {
            let _ = c.message("INBOX", 1, false, false).await;
            let _ = c.list("INBOX", 0, 10, &s, &f).await;
            let _ = c.folders(true).await;
            let _ = c.search_all(&f).await;
            let _ = c.prepare(ComposeMode::Reply, None, true, &QuoteStyle::default()).await;
            let _ = c.save_draft(Draft::default()).await;
            let _ = c.send(Draft::default(), true).await;
            let _ = c.deliver_held(Draft::default(), true).await;
            c.flush_outbox().await;
            c.close().await;
            let _ = c.send_receipt("INBOX", 1).await;
            let _ = c.unsubscribe("INBOX", 1, None, true).await;
            let _ = c.delete_folder("x").await;
            let _ = c.rename_folder("x", "y", None).await;
            let _ = c.create_folder(None, "x").await;
            let _ = c.junk("INBOX", &[1], true).await;
            let _ = c.archive("INBOX", &[1]).await;
            let _ = c.filters().await;
            let _ = c.quota().await;
            let _ = c.counts(&[]).await;
            let _ = c.schedule_send(Draft::default(), true, 0).await;
            let _ = c.snooze("INBOX", &[1], 0).await;
            let _ = c.unsnooze("INBOX", &[1]).await;
            let _ = c.labels().await;
            let _ = c.save_label(Label::default()).await;
            let _ = c.delete_label("x").await;
            let _ = c.set_labels("INBOX", &[1], &[], &[]).await;
            let _ = crate::rpc::dispatch(&c, "x", serde_json::Value::Null).await;
        });
    }
}

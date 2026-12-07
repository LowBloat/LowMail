//! The local copy of the mail (`cache.rs`) in the client: folders brought up
//! to date by mod-sequence (CONDSTORE/QRESYNC, RFC 7162) when the server
//! offers it, summaries and bodies answered from the copy, lists and searches
//! from the copy first (`cached`) or when the server cannot be reached
//! (`offline`).
//!
//! The copy follows one rule: a folder's mark M (`FolderState::modseq`)
//! means every change with a mod-sequence up to M is in its rows. Rows are
//! written from the server only under `sync_lock`, so a slower answer never
//! overwrites a newer one after the mark moved past it. Without CONDSTORE
//! there is no mark: the flags of the rows a page shows are fetched again,
//! and the full UID list of an unfiltered list removes the messages gone.

use std::collections::HashSet;
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::{Duration, Instant};

use serde::{Deserialize, Serialize};

use super::{FlagChange, MailClient};
use crate::cache::{self, CachePolicy, CacheSettings, CacheStatus, FolderState, MailCache};
use crate::error::{Error, ErrorKind, Result};
use crate::imap::{Conn, FolderList, Selected};
use crate::model::*;
use crate::store::Store;
use crate::threads::{self, Links};

/// How long requests answer from the copy without trying the server after
/// it could not be reached (the inbox watch tries meanwhile).
pub(super) const OFFLINE_FOR: Duration = Duration::from_secs(20);
/// The user's cache choices in the engine store.
const SETTINGS_KEY: &str = "cache";
/// The folder list in the copy.
const FOLDERS_KEY: &str = "folders";
/// Above this many kept messages, the first full flag check of a folder
/// asks for every message's flags at once (`1:*`) instead of a UID list.
const WHOLE_FOLDER: usize = 5000;

#[derive(Serialize, Deserialize)]
struct SavedFolders {
    folders: Vec<Folder>,
    delimiter: Option<String>,
    prefix: String,
}

pub(super) fn settings_of(store: &Store, owner: &str) -> CacheSettings {
    store.get_value(owner, SETTINGS_KEY).ok().flatten().and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default()
}

/// Whether the account keeps a copy: the shell allows it and the user did
/// not turn it off.
pub(super) fn wanted(store: &Store, owner: &str, policy: &CachePolicy) -> bool {
    settings_of(store, owner).enabled.unwrap_or(policy.default_on)
}

/// Opens the account's copy when it is [`wanted`].
pub(super) fn open_local(store: &Store, owner: &str, policy: &CachePolicy) -> Option<Arc<MailCache>> {
    if !wanted(store, owner, policy) {
        return None;
    }
    let settings = settings_of(store, owner);
    let path = policy.dir.as_ref().map(|d| cache::file_for(d, owner));
    match MailCache::open(path.as_deref(), settings.max_mb()) {
        Ok(c) => Some(Arc::new(c)),
        Err(e) => {
            tracing::warn!("the mail cache could not be opened: {e}");
            None
        }
    }
}

/// The copy failing never fails what the user asked: it is only logged.
pub(super) fn keep(result: Result<()>) {
    if let Err(e) = result {
        tracing::warn!("mail cache: {}", e.detail.as_deref().unwrap_or(&e.message));
    }
}

/// Whether the copy has a saved folder list (it can open offline).
pub(super) fn has_folders(local: &MailCache) -> bool {
    local.value::<SavedFolders>(FOLDERS_KEY).is_some()
}

impl MailClient {
    /// The account's copy, when it is on.
    pub fn local(&self) -> Option<Arc<MailCache>> {
        self.local.lock().clone()
    }

    /// The server could not be reached a moment ago: answer from the copy
    /// without waiting for it again.
    pub(super) fn offline_now(&self) -> bool {
        self.local.lock().is_some() && self.offline_until.lock().is_some_and(|t| Instant::now() < t)
    }

    /// The server could not be reached the last time it was asked.
    pub fn is_offline(&self) -> bool {
        self.offline.load(Ordering::Relaxed)
    }

    /// Records whether the server answers; the UI hears of every change.
    pub(crate) fn set_reachable(&self, reachable: bool) {
        if reachable {
            *self.offline_until.lock() = None;
        }
        if self.offline.swap(!reachable, Ordering::Relaxed) == reachable {
            self.emit(MailEvent::Connection { online: reachable });
        }
    }

    fn mark_unreachable(&self) {
        *self.offline_until.lock() = Some(Instant::now() + OFFLINE_FOR);
        self.set_reachable(false);
    }

    /// Whether `e` means the server cannot be reached and the copy answers
    /// instead (a certificate or password problem is never hidden this way).
    pub(super) fn falls_back(&self, e: &Error) -> bool {
        if e.kind == ErrorKind::Network && self.local.lock().is_some() {
            self.mark_unreachable();
            true
        } else {
            false
        }
    }

    /// A server answer came: the account is reachable again.
    pub(super) fn answered(&self) {
        if self.local.lock().is_some() {
            self.set_reachable(true);
        }
    }

    /// Asks the server (`server`), unless it was found unreachable a moment
    /// ago and the copy has the answer (`copy`); when the server cannot be
    /// reached, the copy answers if it can.
    pub(super) async fn or_copy<T>(&self, server: impl Future<Output = Result<T>>, copy: impl Fn() -> Option<T>) -> Result<T> {
        if self.offline_now()
            && let Some(found) = copy()
        {
            return Ok(found);
        }
        match server.await {
            Ok(found) => {
                self.answered();
                Ok(found)
            }
            Err(e) if self.falls_back(&e) => copy().ok_or(e),
            Err(e) => Err(e),
        }
    }

    // ---- bringing folders up to date ---------------------------------------

    /// Held while rows of the copy are written from the server (see the
    /// module notes); taken before a pooled connection, never after.
    pub(super) async fn sync_guard(&self, local: &Option<Arc<MailCache>>) -> Option<tokio::sync::MutexGuard<'_, ()>> {
        match local {
            Some(_) => Some(self.sync_lock.lock().await),
            None => None,
        }
    }

    /// Selects `folder`, bringing its copy up to date when there is one.
    pub(super) async fn open_folder(&self, conn: &mut Conn, local: Option<&MailCache>, folder: &str) -> Result<(Selected, bool)> {
        match local {
            Some(l) => self.select_synced(conn, l, folder).await,
            None => Ok((conn.select(folder).await?, false)),
        }
    }

    /// Summaries of `uids` of the folder `open_folder` selected.
    pub(super) async fn rows(
        &self,
        conn: &mut Conn,
        local: Option<&MailCache>,
        folder: &str,
        sel: &Selected,
        current: bool,
        uids: &[u32],
    ) -> Result<Vec<MessageSummary>> {
        match local {
            Some(l) => self.summaries_with(conn, l, folder, sel.uid_validity, current, uids).await,
            None => conn.fetch_summaries(folder, uids).await,
        }
    }

    /// Selects `folder` and brings its copy up to date when the connection
    /// has CONDSTORE: with QRESYNC in the SELECT itself, else with `FETCH
    /// (CHANGEDSINCE)` and the list of UIDs. Returns the selection and
    /// whether the kept flags of the folder are now the server's (when not,
    /// callers check the flags of the rows they show).
    pub(super) async fn select_synced(&self, conn: &mut Conn, local: &MailCache, folder: &str) -> Result<(Selected, bool)> {
        let state = local.folder_state(folder).unwrap_or(None);
        let mut early = None;
        let sel = match state {
            Some(st) if conn.qresync && st.modseq > 0 && !conn.is_selected(folder) => {
                let (sel, changes) = conn.select_qresync(folder, st.uid_validity, st.modseq).await?;
                if sel.uid_validity == st.uid_validity {
                    early = Some(changes);
                }
                sel
            }
            _ => conn.select(folder).await?,
        };
        let validity = sel.uid_validity;
        if validity == 0 {
            return Ok((sel, false));
        }
        let mark = match state {
            Some(st) if st.uid_validity == validity => st.modseq,
            _ => {
                // New to the copy, or UIDVALIDITY changed: every UID means
                // another message now.
                keep(local.reset_folder(folder, validity));
                0
            }
        };
        let Some(highest) = sel.highest_modseq.filter(|_| conn.condstore) else {
            return Ok((sel, false));
        };
        if mark == 0 {
            // The first mark: the kept rows' flags, all of them.
            let kept = local.uids(folder, validity).unwrap_or_default();
            if !kept.is_empty() {
                let flags = if kept.len() > WHOLE_FOLDER {
                    let wanted: HashSet<u32> = kept.iter().copied().collect();
                    let mut all = conn.all_flags().await?;
                    all.retain(|(uid, _)| wanted.contains(uid));
                    all
                } else {
                    conn.fetch_flags(&kept).await?
                };
                let present: HashSet<u32> = flags.iter().map(|(u, _)| *u).collect();
                let gone: Vec<u32> = kept.into_iter().filter(|u| !present.contains(u)).collect();
                keep(local.remove(folder, &gone));
                keep(local.set_flags(folder, validity, &flags));
            }
            keep(local.set_modseq(folder, validity, highest));
            return Ok((sel, true));
        }
        let changes = match early {
            Some(c) => c,
            None => conn.changed_since(mark).await?,
        };
        let newest = changes.changed.iter().map(|c| c.modseq).max().unwrap_or(0);
        let flags: Vec<(u32, Flags)> = changes.changed.into_iter().map(|c| (c.uid, c.flags)).collect();
        keep(local.set_flags(folder, validity, &flags));
        match changes.vanished {
            Some(gone) => keep(local.remove(folder, &gone)),
            // CONDSTORE alone does not tell what was removed: the UIDs do.
            None => {
                let all = conn.all_uids().await?;
                keep(local.retain(folder, validity, &all));
            }
        }
        // HIGHESTMODSEQ from an earlier SELECT on this connection is older
        // than the answer above, so it is a safe mark too.
        keep(local.set_modseq(folder, validity, mark.max(newest).max(highest)));
        Ok((sel, true))
    }

    /// Summaries of `uids` of the selected folder: kept ones from the copy
    /// (their flags checked when `current` is false), the others fetched
    /// and kept.
    pub(super) async fn summaries_with(
        &self,
        conn: &mut Conn,
        local: &MailCache,
        folder: &str,
        validity: u32,
        current: bool,
        uids: &[u32],
    ) -> Result<Vec<MessageSummary>> {
        if validity == 0 {
            return conn.fetch_summaries(folder, uids).await;
        }
        let mut known = local.summaries(folder, validity, uids).unwrap_or_default();
        if !current && !known.is_empty() {
            let hits: Vec<u32> = known.keys().copied().collect();
            let flags = conn.fetch_flags(&hits).await?;
            let present: HashSet<u32> = flags.iter().map(|(u, _)| *u).collect();
            let gone: Vec<u32> = hits.into_iter().filter(|u| !present.contains(u)).collect();
            for u in &gone {
                known.remove(u);
            }
            keep(local.remove(folder, &gone));
            for (uid, f) in &flags {
                if let Some(s) = known.get_mut(uid) {
                    s.flags = f.clone();
                }
            }
            keep(local.set_flags(folder, validity, &flags));
        }
        let missing: Vec<u32> = uids.iter().copied().filter(|u| !known.contains_key(u)).collect();
        if !missing.is_empty() {
            let fetched = conn.fetch_summaries(folder, &missing).await?;
            keep(local.put_summaries(folder, validity, &fetched));
            known.extend(fetched.into_iter().map(|s| (s.uid, s)));
        }
        Ok(uids.iter().filter_map(|u| known.remove(u)).collect())
    }

    /// Conversation links of `missing` messages from the copy; returns the
    /// messages it does not have.
    pub(super) fn links_from_copy(&self, folder: &str, validity: u32, missing: Vec<u32>) -> Vec<u32> {
        let Some(local) = self.local() else { return missing };
        let found = local.summaries(folder, validity, &missing).unwrap_or_default();
        if found.is_empty() {
            return missing;
        }
        let links: Vec<(u32, Links)> = found.values().map(|s| (s.uid, Links::of(s))).collect();
        self.threads.lock().add_links(folder, validity, links);
        missing.into_iter().filter(|u| !found.contains_key(u)).collect()
    }

    // ---- answers from the copy ---------------------------------------------

    /// A page of `folder` from the copy alone (`cached`, or `offline` when
    /// the server cannot be reached); `None` when the folder is not kept.
    pub(super) fn page_from_copy(
        &self,
        folder: &str,
        (offset, limit): (u32, u32),
        sort: &Sort,
        filter: &Filter,
        grouped: bool,
        offline: bool,
    ) -> Option<MessagePage> {
        let local = self.local()?;
        let (validity, uids) = match local.list(folder, sort, filter) {
            Ok(found) => found?,
            Err(e) => {
                tracing::warn!("mail cache list: {e}");
                return None;
            }
        };
        let threads = grouped.then(|| self.conversations_from_copy(&local, folder, validity, &uids));
        let order: Vec<u32> = match &threads {
            Some(t) => t.iter().flatten().copied().collect(),
            None => uids,
        };
        let shown: Vec<u32> = order.iter().skip(offset as usize).take(limit as usize).copied().collect();
        let mut found = local.summaries(folder, validity, &shown).unwrap_or_default();
        let mut page = MessagePage {
            folder: folder.to_string(),
            uid_validity: validity,
            total: order.len() as u32,
            offset,
            items: shown.iter().filter_map(|u| found.remove(u)).collect(),
            uids: order,
            threads,
            cached: !offline,
            offline,
        };
        self.mark_snoozed(&mut page.items);
        Some(page)
    }

    /// Conversations of `order` from the conversation cache when it knows
    /// them all, else grouped from the kept summaries.
    fn conversations_from_copy(&self, local: &MailCache, folder: &str, validity: u32, order: &[u32]) -> Vec<Vec<u32>> {
        if let Some(found) = self.threads.lock().ready(folder, validity, order) {
            return found;
        }
        let mut found = local.summaries(folder, validity, order).unwrap_or_default();
        let items: Vec<MessageSummary> = order.iter().filter_map(|u| found.remove(u)).collect();
        threads::group_summaries(&items).into_iter().map(|t| t.into_iter().map(|i| items[i as usize].uid).collect()).collect()
    }

    /// Kept summaries of `uids` (offline).
    pub(super) fn summaries_from_copy(&self, folder: &str, uids: &[u32]) -> Option<Vec<MessageSummary>> {
        let local = self.local()?;
        let state = local.folder_state(folder).ok()??;
        let mut found = local.summaries(folder, state.uid_validity, uids).ok()?;
        let mut items: Vec<MessageSummary> = uids.iter().filter_map(|u| found.remove(u)).collect();
        self.mark_snoozed(&mut items);
        Some(items)
    }

    /// Search of every kept folder (of the folder list) in the copy.
    pub fn search_copy(&self, filter: &Filter, limit: usize) -> Option<Vec<MessageSummary>> {
        let local = self.local()?;
        let folders: Option<Vec<String>> =
            self.saved_folders().map(|list| list.folders.iter().filter(|f| f.selectable).map(|f| f.path.clone()).collect());
        let mut items = match local.search(folders.as_deref(), filter, limit) {
            Ok(items) => items,
            Err(e) => {
                tracing::warn!("mail cache search: {e}");
                return None;
            }
        };
        self.mark_snoozed(&mut items);
        Some(items)
    }

    /// A saved message and its last known flags (offline).
    pub(super) fn raw_from_copy(&self, folder: &str, uid: u32) -> Option<(Arc<Vec<u8>>, Flags)> {
        let local = self.local()?;
        let FolderState { uid_validity, .. } = local.folder_state(folder).ok()??;
        let raw = local.body(folder, uid_validity, uid).ok()??;
        let flags = local.summaries(folder, uid_validity, &[uid]).ok()?.remove(&uid).map(|s| s.flags).unwrap_or_default();
        Some((Arc::new(raw), flags))
    }

    /// Keeps a message as fetched (it was just read).
    pub(super) fn keep_body(&self, folder: &str, validity: u32, uid: u32, raw: &[u8]) {
        if let Some(local) = self.local() {
            keep(local.put_body(folder, validity, uid, raw));
        }
    }

    /// Indexes the text of a message just read, for search.
    pub(super) fn keep_text(&self, message: &Message) {
        let Some(local) = self.local() else { return };
        let folder = &message.summary.folder;
        // Encrypted mail is never indexed: its text would be the plaintext
        // the encryption protects (and whatever was kept before goes).
        if message.pgp.as_ref().is_some_and(|p| p.encrypted) {
            if local.has_text(folder, message.summary.uid)
                && let Some(state) = local.folder_state(folder).ok().flatten()
            {
                keep(local.set_text(folder, state.uid_validity, message.summary.uid, ""));
            }
            return;
        }
        if local.has_text(folder, message.summary.uid) {
            return;
        }
        let Some(state) = local.folder_state(folder).ok().flatten() else { return };
        let text = match (&message.text, &message.html) {
            (Some(t), _) => t.clone(),
            (None, Some(h)) => crate::sanitize::html_to_text(h),
            (None, None) => return,
        };
        keep(local.set_text(folder, state.uid_validity, message.summary.uid, &text));
    }

    // ---- the copy after the user's changes ---------------------------------

    pub(super) fn copy_flags_changed(&self, folder: &str, uids: &[u32], change: &FlagChange) {
        if let Some(local) = self.local() {
            let change = change.clone();
            keep(local.change_flags(folder, uids, move |f| {
                if let Some(v) = change.seen {
                    f.seen = v;
                }
                if let Some(v) = change.flagged {
                    f.flagged = v;
                }
                if let Some(v) = change.answered {
                    f.answered = v;
                }
                if let Some(v) = change.forwarded {
                    f.forwarded = v;
                }
            }));
        }
    }

    pub(super) fn copy_removed(&self, folder: &str, uids: &[u32]) {
        if let Some(local) = self.local() {
            keep(local.remove(folder, uids));
        }
    }

    /// Forgets `folder` and the folders of `list` under it (renamed,
    /// deleted, emptied).
    pub(super) fn copy_forget(&self, folder: &str, list: Option<&FolderList>) {
        if let Some(local) = self.local() {
            let mut doomed = vec![folder.to_string()];
            if let Some(list) = list {
                let prefix = format!("{folder}{}", list.delimiter.as_deref().unwrap_or("/"));
                doomed.extend(list.folders.iter().filter(|f| f.path.starts_with(&prefix)).map(|f| f.path.clone()));
            }
            keep(local.forget_folders(&doomed));
        }
    }

    // ---- folder list -------------------------------------------------------

    pub(super) fn save_folders(&self, list: &FolderList) {
        if let Some(local) = self.local() {
            let saved = SavedFolders { folders: list.folders.clone(), delimiter: list.delimiter.clone(), prefix: list.prefix.clone() };
            keep(local.set_value(FOLDERS_KEY, &saved));
        }
    }

    /// The folder list kept in the copy.
    pub(super) fn saved_folders(&self) -> Option<FolderList> {
        let saved: SavedFolders = self.local()?.value(FOLDERS_KEY)?;
        Some(FolderList { folders: saved.folders, delimiter: saved.delimiter, prefix: saved.prefix })
    }

    // ---- settings ----------------------------------------------------------

    pub fn cache_status(&self) -> CacheStatus {
        let settings = settings_of(&self.store, &self.owner);
        let local = self.local();
        let (used_bytes, messages, bodies, body_bytes) = local.as_ref().and_then(|l| l.usage().ok()).unwrap_or_default();
        CacheStatus {
            available: self.cache_policy.is_some(),
            enabled: local.is_some(),
            max_mb: settings.max_mb(),
            used_bytes,
            messages,
            bodies,
            body_bytes,
            wiped_on_close: self.cache_policy.as_ref().is_some_and(|p| p.wipe_on_close),
            offline: self.is_offline(),
        }
    }

    /// Turns the copy on or off and sets its size limit. Turning it off
    /// deletes it.
    pub fn configure_cache(&self, enabled: Option<bool>, max_mb: Option<u32>) -> Result<CacheStatus> {
        let Some(policy) = self.cache_policy.clone() else {
            return Err(Error::new(ErrorKind::Unsupported, "Keeping a copy of the mail is turned off on this server."));
        };
        let mut settings = settings_of(&self.store, &self.owner);
        if let Some(on) = enabled {
            settings.enabled = Some(on);
        }
        if let Some(mb) = max_mb {
            settings.max_mb = Some(mb.clamp(cache::MIN_MAX_MB, cache::MAX_MAX_MB));
        }
        self.store.set_value(&self.owner, SETTINGS_KEY, &serde_json::to_value(&settings)?)?;
        let on = settings.enabled.unwrap_or(policy.default_on);
        if on {
            if self.local.lock().is_none() {
                *self.local.lock() = open_local(&self.store, &self.owner, &policy);
            }
            if let Some(local) = self.local() {
                local.set_max_mb(settings.max_mb());
            }
        } else {
            self.drop_copy();
        }
        self.pool.set_modseq(self.local.lock().is_some());
        Ok(self.cache_status())
    }

    /// Empties the copy (it fills again as mail is read).
    pub fn clear_cache(&self) -> Result<CacheStatus> {
        if let Some(local) = self.local() {
            local.clear()?;
        }
        Ok(self.cache_status())
    }

    /// Empties and closes the copy and deletes its files.
    pub(super) fn drop_copy(&self) {
        let Some(local) = self.local.lock().take() else { return };
        keep(local.clear());
        *self.offline_until.lock() = None;
        self.offline.store(false, Ordering::Relaxed);
        // The file can only go once no request holds the copy any more.
        if Arc::strong_count(&local) == 1 {
            drop(local);
            if let Some(dir) = self.cache_policy.as_ref().and_then(|p| p.dir.as_ref()) {
                cache::remove_files(dir, &self.owner);
            }
        }
    }
}

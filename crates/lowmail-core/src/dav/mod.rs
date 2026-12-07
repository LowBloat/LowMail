//! Calendars and contacts on a CalDAV/CardDAV server (RFC 4791, 6352):
//! the contacts sync both ways with one address book, the events of the
//! calendars are kept in the store for the Agenda (from 30 days ago to a
//! year ahead), simple events are created, changed and deleted there, and
//! answering an invitation files it in a calendar.
//!
//! The server is found from the address in Settings, the address the web
//! server's admin offers (`LOWMAIL_DAV_URL`), or the e-mail domain (DNS SRV
//! `_caldavs`/`_carddavs`, then `/.well-known/caldav` on the domain and on
//! the mail server), with the mail account's user name and password (Basic
//! over TLS). Requests stay on that server's site; plain `http:` and
//! private addresses only where the shell allows them (the desktop, or a
//! web server with `LOWMAIL_DAV_PRIVATE_URLS`), like the AI assistant.
//!
//! A sync runs a second after sign-in, every five minutes, shortly after
//! the contacts change, and when asked (`dav.sync`); one at a time per
//! account. Writes from the Agenda go to the server at once (they need it).

pub(crate) mod discovery;
pub mod events;
pub mod http;
mod sync;
pub mod xml;

use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, LazyLock, Weak};
use std::time::Duration;

use parking_lot::{Mutex, RwLock};
use reqwest::Url;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use tokio::sync::{Notify, watch};

use crate::calendar::{self, Component, Method, PartStat};
use crate::error::{Error, ErrorKind, Result};
use crate::model::MailEvent;
use crate::rpc::{ok, params};
use crate::service::MailClient;
use crate::store::{CollectionRow, EventRow};

pub use events::{EventInput, Occurrence};

use discovery::{Homes, Listed};
use http::{Http, Reply, status_error};

const SETTINGS_KV: &str = "dav";
const STATE_KV: &str = "davState";
/// The first sync after sign-in.
const FIRST_SYNC: Duration = Duration::from_secs(1);
const SYNC_EVERY: Duration = Duration::from_secs(300);
/// Changes to the contacts are sent this long after the last one.
const DEBOUNCE: Duration = Duration::from_secs(2);
const DAY_MS: i64 = 24 * 3600 * 1000;
/// The longest range `agenda.events` lists.
const MAX_RANGE_MS: i64 = 400 * DAY_MS;
const MAX_HIDDEN: usize = 200;

/// What the shell allows. The default is the web server's: public HTTPS
/// servers only, none offered.
#[derive(Debug, Clone)]
pub struct Policy {
    /// Calendars and contacts exist here (`LOWMAIL_DAV=off` hides them).
    pub available: bool,
    /// Users may name private and loopback addresses and plain `http:`.
    pub allow_private: bool,
    /// The server the web server's admin offers (`LOWMAIL_DAV_URL`); it
    /// may be private. With one, sync is on unless the user turns it off.
    pub server_url: Option<String>,
}

impl Default for Policy {
    fn default() -> Self {
        Policy { available: true, allow_private: false, server_url: None }
    }
}

/// The user's choices (`kv` key `dav`).
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct Settings {
    /// `None`: on when the admin offers a server.
    pub enabled: Option<bool>,
    /// Empty: the admin's server, else found from the e-mail domain.
    pub url: String,
    /// Empty: the mail account's user name.
    pub username: String,
    /// The address book the contacts sync with; `None`: the first.
    pub address_book: Option<String>,
    /// Calendars left out of the Agenda (and not kept).
    pub hidden_calendars: Vec<String>,
    /// Where new events and accepted invitations go; `None`: the first
    /// writable calendar shown.
    pub default_calendar: Option<String>,
}

/// What the engine remembers between syncs (`kv` key `davState`).
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
struct State {
    /// The settings the homes below were found with.
    key: String,
    base: Option<String>,
    calendar_home: Option<String>,
    addressbook_home: Option<String>,
    /// The address book the cards in the store belong to.
    book: Option<String>,
    last_sync: Option<i64>,
    error: Option<Error>,
    /// Contacts changed on both sides in the last sync (kept as copies).
    conflicts: u32,
}

/// A calendar or address book, as Settings and the Agenda show it.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct CollectionView {
    pub href: String,
    pub name: String,
    pub color: Option<String>,
    pub readonly: bool,
    /// Calendars: shown in the Agenda.
    pub shown: bool,
}

/// What `dav.status` returns.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Status {
    pub available: bool,
    pub enabled: bool,
    pub settings: Settings,
    /// The account's user name, used when `username` is empty.
    pub default_username: String,
    pub server_url: Option<String>,
    pub allow_private: bool,
    /// A server was found with the current settings.
    pub connected: bool,
    pub address_books: Vec<CollectionView>,
    pub calendars: Vec<CollectionView>,
    /// The address book the contacts sync with.
    pub linked_book: Option<String>,
    pub last_sync: Option<i64>,
    pub syncing: bool,
    pub error: Option<Error>,
    pub conflicts: u32,
    /// Contacts linked to cards.
    pub cards: usize,
}

/// What became of an invitation in the calendar.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(tag = "type", rename_all = "camelCase")]
pub enum CalendarOutcome {
    Saved {
        calendar: String,
    },
    Removed,
    /// Nothing to change (declining an event that is not in a calendar).
    Unchanged,
    Failed {
        message: String,
    },
}

/// The calendars and contacts of one signed-in account.
#[derive(Default)]
pub struct Dav {
    policy: RwLock<Arc<Policy>>,
    wake: Arc<Notify>,
    stop: Mutex<Option<watch::Sender<bool>>>,
    syncing: AtomicBool,
}

impl Dav {
    /// What the shell allows; without [`MailClient::start_dav`] nothing syncs
    /// by itself (engine tests).
    pub fn set_policy(&self, policy: Policy) {
        *self.policy.write() = Arc::new(policy);
    }

    pub fn policy(&self) -> Arc<Policy> {
        self.policy.read().clone()
    }

    pub(crate) fn close(&self) {
        if let Some(tx) = self.stop.lock().take() {
            let _ = tx.send(true);
        }
    }
}

/// One sync or write at a time per account, across sessions.
fn owner_lock(owner: &str) -> Arc<tokio::sync::Mutex<()>> {
    static LOCKS: LazyLock<Mutex<HashMap<String, Arc<tokio::sync::Mutex<()>>>>> = LazyLock::new(Default::default);
    LOCKS.lock().entry(owner.to_string()).or_default().clone()
}

fn now_ms() -> i64 {
    chrono::Utc::now().timestamp_millis()
}

/// The server found, with the settings it was found with.
struct Conn {
    http: Http,
    homes: Homes,
    settings: Settings,
}

async fn run_loop(me: Weak<MailClient>, wake: Arc<Notify>, mut stop: watch::Receiver<bool>) {
    let mut delay = FIRST_SYNC;
    loop {
        tokio::select! {
            _ = tokio::time::sleep(delay) => {}
            _ = wake.notified() => {
                tokio::select! {
                    _ = tokio::time::sleep(DEBOUNCE) => {}
                    _ = stop.changed() => return,
                }
            }
            _ = stop.changed() => return,
        }
        if *stop.borrow() {
            return;
        }
        let Some(client) = me.upgrade() else { return };
        if client.dav_enabled() {
            client.dav_sync().await;
        }
        drop(client);
        delay = SYNC_EVERY;
    }
}

impl MailClient {
    /// Sets what the shell allows and starts syncing (when available).
    pub fn set_dav_policy(self: &Arc<Self>, policy: Policy) {
        let available = policy.available;
        self.dav().set_policy(policy);
        if available {
            self.start_dav();
        }
    }

    /// Starts the background sync (once).
    pub fn start_dav(self: &Arc<Self>) {
        let mut guard = self.dav().stop.lock();
        if guard.is_some() {
            return;
        }
        let (tx, rx) = watch::channel(false);
        *guard = Some(tx);
        tokio::spawn(run_loop(Arc::downgrade(self), self.dav().wake.clone(), rx));
    }

    fn dav_settings(&self) -> Settings {
        self.store().get_value(self.owner(), SETTINGS_KV).ok().flatten().and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default()
    }

    fn dav_state(&self) -> State {
        self.store().get_value(self.owner(), STATE_KV).ok().flatten().and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default()
    }

    fn save_dav_state(&self, state: &State) -> Result<()> {
        self.store().set_value(self.owner(), STATE_KV, &serde_json::to_value(state)?)
    }

    fn enabled_with(&self, settings: &Settings) -> bool {
        let policy = self.dav().policy();
        policy.available && settings.enabled.unwrap_or(policy.server_url.is_some())
    }

    /// Calendars and contacts are on for this account.
    pub fn dav_enabled(&self) -> bool {
        self.enabled_with(&self.dav_settings())
    }

    /// The contacts changed here: they go to the server shortly.
    pub(crate) fn dav_touch(&self) {
        if self.dav().stop.lock().is_some() && self.dav_enabled() {
            self.dav().wake.notify_one();
        }
    }

    pub fn dav_status(&self) -> Result<Status> {
        let policy = self.dav().policy();
        let settings = self.dav_settings();
        let state = self.dav_state();
        let store = self.store();
        let owner = self.owner();
        let hidden = &settings.hidden_calendars;
        let mut books = Vec::new();
        let mut calendars = Vec::new();
        for c in store.dav_collections(owner)? {
            let shown = !hidden.contains(&c.href);
            let view = CollectionView { href: c.href, name: c.name, color: c.color, readonly: c.readonly, shown };
            if c.kind == "calendar" { calendars.push(view) } else { books.push(view) }
        }
        Ok(Status {
            available: policy.available,
            enabled: self.enabled_with(&settings),
            settings,
            default_username: self.account().username.clone(),
            server_url: policy.server_url.clone(),
            allow_private: policy.allow_private,
            connected: state.base.is_some(),
            address_books: books,
            calendars,
            linked_book: state.book,
            last_sync: state.last_sync,
            syncing: self.dav().syncing.load(Ordering::Relaxed),
            error: state.error,
            conflicts: state.conflicts,
            cards: store.dav_cards(owner)?.len(),
        })
    }

    /// The settings key the server was found with: a change finds it again.
    fn dav_key(&self, settings: &Settings, policy: &Policy) -> String {
        format!("{}|{}|{}", settings.url.trim(), settings.username.trim(), policy.server_url.as_deref().unwrap_or(""))
    }

    /// Finds the server (or uses what was found with the same settings).
    async fn dav_connect(&self) -> Result<Conn> {
        let policy = self.dav().policy();
        let settings = self.dav_settings();
        if !self.enabled_with(&settings) {
            return Err(Error::new(ErrorKind::Unsupported, "Calendars and contacts are turned off. Turn them on in Settings."));
        }
        let account = self.account();
        let user = if settings.username.trim().is_empty() { account.username.clone() } else { settings.username.trim().to_string() };
        let password = self.password().to_string();
        let invalid_ok =
            |u: &Url| account.imap.accept_invalid_certs && u.host_str().is_some_and(|h| h.eq_ignore_ascii_case(&account.imap.host));
        let user_url = !settings.url.trim().is_empty();
        let allow_private = if user_url { policy.allow_private } else { policy.allow_private || policy.server_url.is_some() };
        let key = self.dav_key(&settings, &policy);
        let mut state = self.dav_state();
        if state.key == key
            && let Some(base) = state.base.as_deref().and_then(|b| Url::parse(b).ok())
        {
            let http = Http::new(base.clone(), &user, &password, allow_private, invalid_ok(&base))?;
            let home = |h: &Option<String>| h.as_deref().and_then(|u| Url::parse(u).ok());
            let homes = Homes { calendar: home(&state.calendar_home), addressbook: home(&state.addressbook_home) };
            return Ok(Conn { http, homes, settings });
        }
        // Other settings: what was kept belongs to another server.
        if !state.key.is_empty() || state.base.is_some() {
            self.store().clear_dav(self.owner())?;
            state = State::default();
        }
        let starts = if user_url {
            vec![http::parse_url(settings.url.trim(), policy.allow_private)?]
        } else if let Some(url) = &policy.server_url {
            vec![http::parse_url(url, true)?]
        } else {
            let domain = account.email.rsplit('@').next().unwrap_or("").trim().to_lowercase();
            discovery::candidates(&domain, account.imap.host.trim()).await
        };
        let mut last = None;
        for start in starts {
            let http = match Http::new(start.clone(), &user, &password, allow_private, invalid_ok(&start)) {
                Ok(h) => h,
                Err(e) => {
                    last = Some(e);
                    continue;
                }
            };
            match discovery::find(&http, &start).await {
                Ok(homes) => {
                    state.key = key;
                    state.base = Some(start.to_string());
                    state.calendar_home = homes.calendar.as_ref().map(Url::to_string);
                    state.addressbook_home = homes.addressbook.as_ref().map(Url::to_string);
                    state.book = None;
                    self.save_dav_state(&state)?;
                    return Ok(Conn { http, homes, settings });
                }
                // The password was refused: no point asking elsewhere.
                Err(e) if e.kind == ErrorKind::Invalid => return Err(e),
                Err(e) => last = Some(e),
            }
        }
        Err(last.unwrap_or_else(|| Error::not_found("No calendar and contacts server was found. Enter its address in Settings.")))
    }

    /// Lists the calendars and address books and keeps the list.
    async fn dav_list(&self, conn: &Conn) -> Result<Vec<Listed>> {
        let mut listed = Vec::new();
        let mut homes: Vec<&Url> = Vec::new();
        for home in [&conn.homes.calendar, &conn.homes.addressbook].into_iter().flatten() {
            if !homes.contains(&home) {
                homes.push(home);
            }
        }
        for home in homes {
            listed.extend(discovery::list(&conn.http, home).await?);
        }
        let store = self.store();
        let owner = self.owner();
        for (kind, calendar) in [("calendar", true), ("addressbook", false)] {
            let rows: Vec<CollectionRow> = listed
                .iter()
                .filter(|l| l.calendar == calendar)
                .map(|l| CollectionRow {
                    href: l.url.to_string(),
                    kind: kind.into(),
                    name: l.name.clone(),
                    color: l.color.clone(),
                    readonly: l.readonly,
                    sync_token: None,
                    ctag: None,
                    full_at: 0,
                })
                .collect();
            for gone in store.set_dav_collections(owner, kind, &rows)? {
                if calendar {
                    store.delete_dav_events_of(owner, Some(&gone))?;
                }
            }
        }
        Ok(listed)
    }

    /// Syncs now (after the one running, if any); the outcome is in the
    /// status.
    pub async fn dav_sync(&self) -> Status {
        let lock = owner_lock(self.owner());
        let _guard = lock.lock().await;
        self.dav().syncing.store(true, Ordering::Relaxed);
        let result = self.dav_sync_locked().await;
        self.dav().syncing.store(false, Ordering::Relaxed);
        let mut state = self.dav_state();
        let (contacts, calendar) = match result {
            Ok(changed) => {
                state.error = None;
                state.last_sync = Some(now_ms());
                changed
            }
            Err(e) => {
                tracing::info!("calendar and contacts sync: {}", e.detail.as_deref().unwrap_or(&e.message));
                state.error = Some(e);
                (false, false)
            }
        };
        if let Err(e) = self.save_dav_state(&state) {
            tracing::warn!("dav state not saved: {}", e.message);
        }
        self.emit(MailEvent::DavChanged { contacts, calendar });
        self.dav_status().unwrap_or_else(|e| {
            let mut status = self.dav_status_fallback();
            status.error = Some(e);
            status
        })
    }

    fn dav_status_fallback(&self) -> Status {
        let policy = self.dav().policy();
        Status {
            available: policy.available,
            enabled: false,
            settings: Settings::default(),
            default_username: self.account().username.clone(),
            server_url: policy.server_url.clone(),
            allow_private: policy.allow_private,
            connected: false,
            address_books: Vec::new(),
            calendars: Vec::new(),
            linked_book: None,
            last_sync: None,
            syncing: false,
            error: None,
            conflicts: 0,
            cards: 0,
        }
    }

    /// (contacts changed, events changed).
    async fn dav_sync_locked(&self) -> Result<(bool, bool)> {
        let conn = self.dav_connect().await?;
        let listed = self.dav_list(&conn).await?;
        let store = self.store();
        let owner = self.owner();
        let ctx = sync::Ctx { http: &conn.http, store, owner };
        let mut state = self.dav_state();
        let mut first_error: Option<Error> = None;
        let (mut contacts, mut calendar) = (false, false);

        let books: Vec<&Listed> = listed.iter().filter(|l| !l.calendar).collect();
        let chosen =
            conn.settings.address_book.as_ref().and_then(|h| books.iter().find(|b| b.url.as_str() == h)).or(books.first()).copied();
        let chosen_key = chosen.map(|b| b.url.to_string());
        if state.book != chosen_key {
            // Another address book: the contacts stay, their links go.
            store.clear_dav_cards(owner)?;
            if let Some(k) = &chosen_key {
                store.reset_dav_marks(owner, k)?;
            }
            state.book = chosen_key;
            self.save_dav_state(&state)?;
        }
        let mut conflicts = 0;
        if let Some(book) = chosen {
            match sync::sync_cards(&ctx, book).await {
                Ok(r) => {
                    contacts |= r.changed;
                    conflicts = r.conflicts;
                }
                Err(e) => {
                    first_error.get_or_insert(e);
                }
            }
        }

        let now = now_ms();
        for cal in listed.iter().filter(|l| l.calendar) {
            let k = cal.url.to_string();
            if conn.settings.hidden_calendars.contains(&k) {
                if !store.dav_event_tags(owner, &k)?.is_empty() {
                    store.delete_dav_events_of(owner, Some(&k))?;
                    calendar = true;
                }
                store.reset_dav_marks(owner, &k)?;
                continue;
            }
            match sync::sync_calendar(&ctx, cal, now).await {
                Ok(changed) => calendar |= changed,
                Err(e) => {
                    first_error.get_or_insert(e);
                }
            }
        }
        let mut state = self.dav_state();
        state.conflicts = conflicts;
        self.save_dav_state(&state)?;
        match first_error {
            Some(e) => Err(e),
            None => Ok((contacts, calendar)),
        }
    }

    /// Saves the settings; turning sync off forgets what was kept of the
    /// server (the contacts stay).
    pub fn dav_configure(&self, mut settings: Settings) -> Result<Status> {
        let policy = self.dav().policy();
        if !policy.available {
            return Err(Error::new(ErrorKind::Unsupported, "Calendars and contacts are not available on this server."));
        }
        settings.url = settings.url.trim().to_string();
        settings.username = settings.username.trim().chars().take(320).collect();
        if !settings.url.is_empty() {
            settings.url = http::parse_url(&settings.url, policy.allow_private)?.to_string();
        }
        settings.hidden_calendars.truncate(MAX_HIDDEN);
        self.store().set_value(self.owner(), SETTINGS_KV, &serde_json::to_value(&settings)?)?;
        if !self.enabled_with(&settings) {
            self.store().clear_dav(self.owner())?;
            self.save_dav_state(&State::default())?;
            self.emit(MailEvent::DavChanged { contacts: false, calendar: true });
        }
        self.dav_status()
    }

    // ---- the agenda ---------------------------------------------------------

    /// The occurrences between `from` and `to` (milliseconds) in the
    /// calendars shown.
    pub fn agenda_events(&self, from: i64, to: i64) -> Result<Vec<Occurrence>> {
        if to <= from || to - from > MAX_RANGE_MS {
            return Err(Error::invalid("Ask for at most 400 days of events."));
        }
        let settings = self.dav_settings();
        if !self.enabled_with(&settings) {
            return Ok(Vec::new());
        }
        let margin = events::ZONE_MARGIN_MS;
        let mut out = Vec::new();
        for row in self.store().dav_events_between(self.owner(), from - margin, to + margin)? {
            if settings.hidden_calendars.contains(&row.calendar) {
                continue;
            }
            for mut o in events::occurrences(&row.data, from, to) {
                o.calendar.clone_from(&row.calendar);
                o.href.clone_from(&row.href);
                out.push(o);
            }
        }
        out.sort_by(|a, b| a.start.local.cmp(&b.start.local).then_with(|| a.summary.cmp(&b.summary)));
        Ok(out)
    }

    fn writable_calendar(&self, settings: &Settings, wanted: Option<&str>) -> Result<CollectionRow> {
        let calendars: Vec<CollectionRow> =
            self.store().dav_collections(self.owner())?.into_iter().filter(|c| c.kind == "calendar").collect();
        let shown = |c: &&CollectionRow| !c.readonly && !settings.hidden_calendars.contains(&c.href);
        if let Some(w) = wanted {
            return calendars
                .iter()
                .find(|c| c.href == w && !c.readonly)
                .cloned()
                .ok_or_else(|| Error::invalid("This calendar cannot be written to. Choose another one."));
        }
        settings
            .default_calendar
            .as_deref()
            .and_then(|d| calendars.iter().filter(shown).find(|c| c.href == d))
            .or_else(|| calendars.iter().find(shown))
            .cloned()
            .ok_or_else(|| Error::not_found("There is no calendar to add events to."))
    }

    fn calendar_row(&self, href: &str) -> Result<Option<CollectionRow>> {
        Ok(self.store().dav_collections(self.owner())?.into_iter().find(|c| c.href == href))
    }

    /// Keeps what a write left on the server; its address.
    async fn keep_written(&self, http: &Http, url: &Url, reply: &Reply, calendar: &str, data: String) -> Result<String> {
        let etag = sync::written_etag(http, url, reply).await;
        let href = url.to_string();
        if let Some((uid, start_ms, end_ms)) = events::bounds(&data) {
            self.store().put_dav_event(
                self.owner(),
                &EventRow { href: href.clone(), calendar: calendar.to_string(), etag, uid, data, start_ms, end_ms },
            )?;
        }
        Ok(href)
    }

    /// A refused write: when it changed meanwhile, a sync brings it.
    fn write_error(&self, reply: &Reply, what: &str) -> Error {
        if reply.status == 412 {
            self.dav().wake.notify_one();
        }
        status_error(reply, what)
    }

    /// Writes a new object into `cal`; a name already taken gets another.
    async fn create_event(&self, http: &Http, cal: &CollectionRow, uid: &str, data: String) -> Result<String> {
        let base = Url::parse(&cal.href).map_err(|_| Error::internal("Invalid calendar address."))?;
        let mut name = events::file_name(uid);
        for attempt in 0..2 {
            let url = base.join(&format!("{name}.ics")).map_err(|_| Error::internal("Invalid event address."))?;
            let reply = sync::put(http, &url, data.clone(), None, true).await?;
            if reply.ok() {
                return self.keep_written(http, &url, &reply, &cal.href, data).await;
            }
            if reply.status != 412 || attempt == 1 {
                return Err(self.write_error(&reply, "the event"));
            }
            name = uuid::Uuid::new_v4().to_string();
        }
        Err(Error::internal("The event was not saved."))
    }

    async fn replace_event(&self, http: &Http, row: &EventRow, data: String) -> Result<String> {
        let url = http.resolve(&http.base, &row.href)?;
        let reply = sync::put(http, &url, data.clone(), row.etag.as_deref(), false).await?;
        if !reply.ok() {
            return Err(self.write_error(&reply, "the event"));
        }
        self.keep_written(http, &url, &reply, &row.calendar, data).await
    }

    async fn remove_event(&self, http: &Http, row: &EventRow) -> Result<()> {
        let url = http.resolve(&http.base, &row.href)?;
        let reply = sync::delete(http, &url, row.etag.as_deref()).await?;
        if !reply.ok() && !matches!(reply.status, 404 | 410) {
            return Err(self.write_error(&reply, "the event"));
        }
        self.store().delete_dav_event(self.owner(), &row.href)
    }

    fn check_writable(&self, calendar: &str) -> Result<()> {
        if self.calendar_row(calendar)?.is_some_and(|c| c.readonly) {
            return Err(Error::invalid("This calendar is read-only."));
        }
        Ok(())
    }

    /// Creates an event (in `calendar`, else the default one) or changes
    /// the one at `href`; returns its address.
    pub async fn agenda_save(&self, calendar: Option<String>, href: Option<String>, input: EventInput) -> Result<String> {
        let lock = owner_lock(self.owner());
        let _guard = lock.lock().await;
        let conn = self.dav_connect().await?;
        let now = chrono::Utc::now().naive_utc();
        let href = match href {
            Some(h) => {
                let row = self
                    .store()
                    .dav_event(self.owner(), &h)?
                    .ok_or_else(|| Error::not_found("This event is no longer in the calendar."))?;
                self.check_writable(&row.calendar)?;
                let data = events::edit_event(&row.data, &input, now)?;
                self.replace_event(&conn.http, &row, data).await?
            }
            None => {
                let cal = self.writable_calendar(&conn.settings, calendar.as_deref())?;
                let uid = format!("{}@lowmail", uuid::Uuid::new_v4());
                let data = events::new_event(&uid, &input, now)?;
                self.create_event(&conn.http, &cal, &uid, data).await?
            }
        };
        self.emit(MailEvent::DavChanged { contacts: false, calendar: true });
        Ok(href)
    }

    pub async fn agenda_delete(&self, href: &str) -> Result<()> {
        let lock = owner_lock(self.owner());
        let _guard = lock.lock().await;
        let conn = self.dav_connect().await?;
        let Some(row) = self.store().dav_event(self.owner(), href)? else { return Ok(()) };
        self.check_writable(&row.calendar)?;
        self.remove_event(&conn.http, &row).await?;
        self.emit(MailEvent::DavChanged { contacts: false, calendar: true });
        Ok(())
    }

    // ---- invitations --------------------------------------------------------

    /// After answering an invitation: accepted and tentative ones go into
    /// the calendar (the one that has the event, else the default),
    /// declined ones come out. `None` when calendars are off.
    pub(crate) async fn dav_file_invite(&self, cal: &Component, status: PartStat) -> Option<CalendarOutcome> {
        if !self.dav_enabled() {
            return None;
        }
        Some(self.file_invite(cal, Some(status), None).await.unwrap_or_else(|e| CalendarOutcome::Failed { message: e.message }))
    }

    async fn file_invite(&self, cal: &Component, status: Option<PartStat>, calendar: Option<String>) -> Result<CalendarOutcome> {
        let uid = calendar::main_event(cal)
            .and_then(|e| e.text("UID"))
            .map(|u| u.trim().to_string())
            .filter(|u| !u.is_empty())
            .ok_or_else(|| Error::invalid("This event has no identifier."))?;
        let lock = owner_lock(self.owner());
        let _guard = lock.lock().await;
        let conn = self.dav_connect().await?;
        if self.store().dav_collections(self.owner())?.is_empty() {
            self.dav_list(&conn).await?;
        }
        let existing = self.store().dav_events_by_uid(self.owner(), &uid)?;
        let only_occurrences = cal.children_named("VEVENT").all(|e| e.prop("RECURRENCE-ID").is_some());
        let outcome = if status == Some(PartStat::Declined) {
            if existing.is_empty() {
                return Ok(CalendarOutcome::Unchanged);
            }
            for row in &existing {
                self.check_writable(&row.calendar)?;
                match events::apply_cancel(&row.data, cal).filter(|_| only_occurrences) {
                    Some(data) => {
                        self.replace_event(&conn.http, row, data).await?;
                    }
                    None => self.remove_event(&conn.http, row).await?,
                }
            }
            CalendarOutcome::Removed
        } else {
            let incoming = events::from_invitation(cal, &self.my_addresses(), status);
            match existing.first() {
                Some(row) => {
                    self.check_writable(&row.calendar)?;
                    let data = if only_occurrences {
                        events::merge_occurrences(&row.data, &incoming).ok_or_else(|| Error::invalid("This event cannot be read."))?
                    } else {
                        incoming
                    };
                    self.replace_event(&conn.http, row, data).await?;
                    CalendarOutcome::Saved { calendar: self.calendar_row(&row.calendar)?.map(|c| c.name).unwrap_or_default() }
                }
                None => {
                    let target = self.writable_calendar(&conn.settings, calendar.as_deref())?;
                    self.create_event(&conn.http, &target, &uid, incoming).await?;
                    CalendarOutcome::Saved { calendar: target.name }
                }
            }
        };
        self.emit(MailEvent::DavChanged { contacts: false, calendar: true });
        Ok(outcome)
    }

    /// The calendar object of an invitation card, and its method.
    async fn card_calendar(&self, folder: &str, uid: u32, part: &str, event_uid: &str) -> Result<(Component, calendar::Invite)> {
        let raw = self.raw(folder, uid).await?;
        let gone = || Error::not_found("The invitation is no longer in this message.");
        let cal = calendar::calendar_in(&raw, part, event_uid).ok_or_else(gone)?;
        let invite = calendar::invite_from(&cal, part).ok_or_else(gone)?;
        Ok((cal, invite))
    }

    /// Adds an event sent to add (no answer expected) to a calendar.
    pub async fn calendar_add_event(
        &self,
        folder: &str,
        uid: u32,
        part: &str,
        event_uid: &str,
        calendar: Option<String>,
    ) -> Result<CalendarOutcome> {
        let (cal, invite) = self.card_calendar(folder, uid, part, event_uid).await?;
        if invite.method != Method::Publish {
            return Err(Error::invalid("Answer this invitation to add it to your calendar."));
        }
        self.file_invite(&cal, None, calendar).await
    }

    /// Takes a cancelled event (or its cancelled occurrences) out of the
    /// calendar, when the organizer who cancelled is the one the calendar
    /// has: a message cannot remove events of others.
    pub async fn calendar_remove_event(&self, folder: &str, uid: u32, part: &str, event_uid: &str) -> Result<CalendarOutcome> {
        let (cal, invite) = self.card_calendar(folder, uid, part, event_uid).await?;
        if invite.method != Method::Cancel {
            return Err(Error::invalid("Only cancelled events are removed from here."));
        }
        let organizer = invite.organizer.as_ref().map(|o| o.email.to_lowercase());
        let lock = owner_lock(self.owner());
        let _guard = lock.lock().await;
        let conn = self.dav_connect().await?;
        let existing = self.store().dav_events_by_uid(self.owner(), invite.uid.trim())?;
        if existing.is_empty() {
            return Ok(CalendarOutcome::Unchanged);
        }
        for row in &existing {
            if organizer.is_none() || events::organizer_email(&row.data) != organizer {
                return Err(Error::invalid("This cancellation is not from the event's organizer."));
            }
        }
        for row in &existing {
            self.check_writable(&row.calendar)?;
            match events::apply_cancel(&row.data, &cal) {
                Some(data) => {
                    self.replace_event(&conn.http, row, data).await?;
                }
                None => self.remove_event(&conn.http, row).await?,
            }
        }
        self.emit(MailEvent::DavChanged { contacts: false, calendar: true });
        Ok(CalendarOutcome::Removed)
    }

    /// The invitation's event is in one of the calendars.
    pub(crate) fn in_calendar(&self, event_uid: &str) -> bool {
        !event_uid.is_empty() && self.store().dav_events_by_uid(self.owner(), event_uid).is_ok_and(|rows| !rows.is_empty())
    }
}

pub(crate) async fn dispatch(client: &Arc<MailClient>, method: &str, p: Value) -> Result<Value> {
    if method != "dav.status" && !client.dav().policy().available {
        return Err(Error::new(ErrorKind::Unsupported, "Calendars and contacts are not available on this server."));
    }
    match method {
        "dav.status" => ok(client.dav_status()?),
        "dav.configure" => {
            #[derive(Deserialize)]
            struct A {
                settings: Settings,
            }
            let a: A = params(p)?;
            let status = client.dav_configure(a.settings)?;
            if status.enabled {
                client.dav().wake.notify_one();
            }
            ok(status)
        }
        "dav.sync" => {
            if !client.dav_enabled() {
                return Err(Error::new(ErrorKind::Unsupported, "Calendars and contacts are turned off. Turn them on in Settings."));
            }
            ok(client.dav_sync().await)
        }
        "agenda.events" => {
            #[derive(Deserialize)]
            struct A {
                from: i64,
                to: i64,
            }
            let a: A = params(p)?;
            ok(json!({ "events": client.agenda_events(a.from, a.to)?, "status": client.dav_status()? }))
        }
        "agenda.save" => {
            #[derive(Deserialize)]
            struct A {
                #[serde(default)]
                calendar: Option<String>,
                #[serde(default)]
                href: Option<String>,
                event: EventInput,
            }
            let a: A = params(p)?;
            ok(json!({ "href": client.agenda_save(a.calendar, a.href, a.event).await? }))
        }
        "agenda.delete" => {
            #[derive(Deserialize)]
            struct A {
                href: String,
            }
            let a: A = params(p)?;
            client.agenda_delete(&a.href).await?;
            ok(())
        }
        _ => Err(Error::not_found(format!("Unknown method: {method}"))),
    }
}

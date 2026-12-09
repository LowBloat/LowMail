//! In-memory IMAP4rev1 / SMTP / ManageSieve / CalDAV+CardDAV server for
//! LowMail development and end-to-end tests.
//!
//! The server speaks the real protocols over plain TCP (no TLS), keeps all
//! state in memory and can seed a realistic demo mailbox. It is meant for
//! tests and UI demos only: there is no persistence and no security.
//!
//! ```no_run
//! # async fn demo() -> anyhow::Result<()> {
//! let server = lowmail_testserver::start(lowmail_testserver::Config {
//!     imap_port: 0,
//!     smtp_port: 0,
//!     sieve_port: 0,
//!     dav_port: 0,
//!     ..Default::default()
//! })
//! .await?;
//! println!("IMAP on {}", server.imap_addr());
//! server.shutdown().await;
//! # Ok(())
//! # }
//! ```

mod dav;
mod imap;
mod io;
mod message;
mod oauth;
pub mod pgp_demo;
mod sasl;
mod seed;
mod sieve;
mod smtp;
mod store;

use std::future::Future;
use std::net::{IpAddr, Ipv4Addr, SocketAddr};
use std::sync::Arc;

use anyhow::Context as _;
use tokio::net::{TcpListener, TcpStream};
use tokio::task::{JoinHandle, JoinSet};

use crate::message::MessageData;
pub use crate::oauth::{MAIL_SCOPE, OAuthConfig};
use crate::store::Store;

/// Server configuration. Ports set to `0` select an ephemeral port.
#[derive(Debug, Clone)]
pub struct Config {
    /// Address all listeners bind to.
    pub bind: IpAddr,
    /// IMAP4rev1 port.
    pub imap_port: u16,
    /// SMTP submission port.
    pub smtp_port: u16,
    /// ManageSieve port.
    pub sieve_port: u16,
    /// CalDAV/CardDAV (plain HTTP) port; `0` by default (a free one), so
    /// tests that set only the mail ports never collide. The binary uses
    /// 5232.
    pub dav_port: u16,
    /// Populate the first user's mailbox with demo data.
    pub seed_demo_data: bool,
    /// Accounts as `(email, password)`; the email is also the login name.
    pub users: Vec<(String, String)>,
    /// Also run a stub OAuth 2.0 / OpenID authorization server whose
    /// access tokens the mail protocols accept (XOAUTH2, OAUTHBEARER).
    pub oauth: Option<OAuthConfig>,
}

impl Default for Config {
    fn default() -> Self {
        Self {
            bind: IpAddr::V4(Ipv4Addr::LOCALHOST),
            imap_port: 1143,
            smtp_port: 1025,
            sieve_port: 4190,
            dav_port: 0,
            seed_demo_data: true,
            users: vec![("alice@lowmail.test".to_owned(), "alice".to_owned()), ("bob@lowmail.test".to_owned(), "bob".to_owned())],
            oauth: None,
        }
    }
}

/// A message accepted over SMTP for a recipient that is not a local user.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OutboundMail {
    /// Envelope sender (`MAIL FROM`), possibly empty.
    pub from: String,
    /// Non-local envelope recipients (`RCPT TO`).
    pub rcpt: Vec<String>,
    /// The message as received in `DATA`, dot-unstuffed.
    pub raw: Vec<u8>,
}

/// A running server; dropping it (or calling [`Server::shutdown`]) stops all
/// listeners and connections.
pub struct Server {
    store: Arc<Store>,
    imap_addr: SocketAddr,
    smtp_addr: SocketAddr,
    sieve_addr: SocketAddr,
    dav: Arc<dav::DavStore>,
    dav_addr: SocketAddr,
    tasks: Vec<JoinHandle<()>>,
    hang_up: tokio::sync::watch::Sender<u64>,
    oauth: Option<Arc<oauth::Stub>>,
}

/// Starts the IMAP, SMTP and ManageSieve listeners (and the OAuth stub when
/// configured).
pub async fn start(config: Config) -> anyhow::Result<Server> {
    let store = Arc::new(Store::new(&config.users));
    if config.seed_demo_data {
        seed::seed(&store, &config.users, chrono::Utc::now());
    }
    let dav_store = Arc::new(dav::DavStore::default());
    dav::seed(&dav_store, &config.users, chrono::Utc::now(), config.seed_demo_data);

    let imap = bind(config.bind, config.imap_port, "IMAP").await?;
    let smtp = bind(config.bind, config.smtp_port, "SMTP").await?;
    let sieve = bind(config.bind, config.sieve_port, "ManageSieve").await?;
    let imap_addr = imap.local_addr()?;
    let smtp_addr = smtp.local_addr()?;
    let sieve_addr = sieve.local_addr()?;
    let dav_listener = bind(config.bind, config.dav_port, "CalDAV/CardDAV").await?;
    let dav_addr = dav_listener.local_addr()?;

    let (hang_up, _) = tokio::sync::watch::channel(0);
    let mut tasks = vec![
        tokio::spawn(accept_loop(imap, store.clone(), hang_up.subscribe(), imap::handle)),
        tokio::spawn(accept_loop(smtp, store.clone(), hang_up.subscribe(), smtp::handle)),
        tokio::spawn(accept_loop(sieve, store.clone(), hang_up.subscribe(), sieve::handle)),
        tokio::spawn({
            let dav_store = dav_store.clone();
            accept_loop(dav_listener, store.clone(), hang_up.subscribe(), move |stream, store| {
                dav::handle(stream, store, dav_store.clone())
            })
        }),
    ];
    let oauth = match config.oauth {
        Some(oauth_config) => {
            let listener = bind(config.bind, oauth_config.port, "OAuth").await?;
            let addr = listener.local_addr()?;
            let host = if addr.ip().is_unspecified() { IpAddr::V4(Ipv4Addr::LOCALHOST) } else { addr.ip() };
            let issuer = format!("http://{}", SocketAddr::new(host, addr.port()));
            tracing::info!(%issuer, "stub OAuth server listening");
            let stub = Arc::new(oauth::Stub::new(oauth_config, issuer, store.clone()));
            tasks.push(tokio::spawn(oauth::serve(listener, stub.clone())));
            Some(stub)
        }
        None => None,
    };
    tracing::info!(%imap_addr, %smtp_addr, %sieve_addr, %dav_addr, "lowmail test server listening");

    Ok(Server { store, imap_addr, smtp_addr, sieve_addr, dav: dav_store, dav_addr, tasks, hang_up, oauth })
}

async fn bind(ip: IpAddr, port: u16, what: &str) -> anyhow::Result<TcpListener> {
    TcpListener::bind((ip, port)).await.with_context(|| format!("cannot bind {what} listener on {ip}:{port}"))
}

/// Accepts connections until the task is aborted; aborting drops the
/// [`JoinSet`], which aborts every connection task as well. A change on
/// `hang_up` closes the open connections and keeps listening.
async fn accept_loop<F, Fut>(listener: TcpListener, store: Arc<Store>, mut hang_up: tokio::sync::watch::Receiver<u64>, handler: F)
where
    F: Fn(TcpStream, Arc<Store>) -> Fut,
    Fut: Future<Output = ()> + Send + 'static,
{
    let mut connections = JoinSet::new();
    loop {
        tokio::select! {
            accepted = listener.accept() => match accepted {
                Ok((stream, peer)) => {
                    tracing::debug!(%peer, "connection accepted");
                    let _ = stream.set_nodelay(true);
                    connections.spawn(handler(stream, store.clone()));
                }
                Err(err) => {
                    tracing::warn!(%err, "accept failed");
                    tokio::time::sleep(std::time::Duration::from_millis(50)).await;
                }
            },
            Some(_) = connections.join_next(), if !connections.is_empty() => {}
            Ok(()) = hang_up.changed() => connections.abort_all(),
        }
    }
}

impl Server {
    /// Address of the IMAP listener.
    pub fn imap_addr(&self) -> SocketAddr {
        self.imap_addr
    }

    /// Address of the SMTP listener.
    pub fn smtp_addr(&self) -> SocketAddr {
        self.smtp_addr
    }

    /// Address of the ManageSieve listener.
    pub fn sieve_addr(&self) -> SocketAddr {
        self.sieve_addr
    }

    /// Address of the CalDAV/CardDAV listener (`http://{addr}/`).
    pub fn dav_addr(&self) -> SocketAddr {
        self.dav_addr
    }

    /// Path of a user's calendar (`calendar`) or address book named `slug`
    /// (`/dav/calendars/user/slug/`).
    pub fn dav_collection(&self, user: &str, calendar: bool, slug: &str) -> String {
        dav::collection_path(user, calendar, slug)
    }

    /// Creates a calendar or address book (if missing); its path.
    pub fn dav_add_collection(&self, user: &str, calendar: bool, slug: &str, name: &str) -> String {
        self.dav.add_collection(user, calendar, slug, name, None)
    }

    /// Writes a calendar object or card at `path` (in an existing
    /// collection), as another client would; its ETag.
    pub fn dav_put(&self, path: &str, body: &str) -> Option<String> {
        self.dav.put(path, body)
    }

    /// Deletes the object at `path`; false when there was none.
    pub fn dav_delete(&self, path: &str) -> bool {
        self.dav.delete(path)
    }

    /// The object at `path` and its ETag.
    pub fn dav_get(&self, path: &str) -> Option<(String, String)> {
        self.dav.get(path)
    }

    /// The object paths in a collection.
    pub fn dav_list(&self, collection: &str) -> Vec<String> {
        self.dav.list(collection)
    }

    /// Offers RFC 6578 sync-collection (the default) or behaves as a server
    /// with only ctags and etags.
    pub fn dav_set_sync_collection(&self, on: bool) {
        self.dav.set_sync_collection(on);
    }

    /// Makes a collection read-only (or writable again).
    pub fn dav_set_readonly(&self, collection: &str, readonly: bool) {
        self.dav.set_readonly(collection, readonly);
    }

    /// Refuses every sync token handed out so far (`valid-sync-token`).
    pub fn dav_forget_sync_tokens(&self) {
        self.dav.forget_tokens();
    }

    /// DAV requests answered with `method` so far.
    pub fn dav_requests(&self, method: &str) -> u32 {
        self.dav.requests(method)
    }

    /// Appends `raw` to `mailbox` of `user` (creating the mailbox if needed)
    /// and notifies connected IMAP sessions. Returns the new UID.
    ///
    /// # Panics
    ///
    /// Panics if `user` is not a configured account.
    pub fn deliver(&self, user: &str, mailbox: &str, raw: &[u8], flags: &[&str]) -> u32 {
        let flags: Vec<String> = flags.iter().map(|f| store::canonical_flag(f)).collect();
        let uid = {
            let mut inner = self.store.lock();
            assert!(inner.account(user).is_some(), "unknown user {user}");
            let name = store::normalize_mailbox(mailbox);
            if inner.mailbox(user, &name).is_none() {
                inner.create_mailbox(user, &name, None).expect("mailbox can be created");
            }
            let mbox = inner.mailbox_mut(user, &name).expect("mailbox exists");
            mbox.append(Arc::new(MessageData::new(raw.to_vec())), flags, chrono::Local::now().fixed_offset())
        };
        self.store.notify();
        uid
    }

    /// When `locked`, mailboxes announce PERMANENTFLAGS without `\*` and
    /// STORE refuses keywords the mailbox does not have yet.
    pub fn lock_keywords(&self, locked: bool) {
        self.store.lock().keywords_locked = locked;
    }

    /// Offers CONDSTORE and QRESYNC (RFC 7162), the default, or behaves as a
    /// server without them, for connections opened afterwards.
    pub fn set_condstore(&self, offered: bool) {
        self.store.lock().condstore = offered;
    }

    /// Gives `mailbox` of `user` a new UIDVALIDITY and numbers its messages
    /// again from 1, as a server that rebuilt its index does. Returns the
    /// new UIDVALIDITY.
    ///
    /// # Panics
    ///
    /// Panics if the mailbox does not exist.
    pub fn reset_uid_validity(&self, user: &str, mailbox: &str) -> u32 {
        let validity = {
            let mut inner = self.store.lock();
            let validity = inner.new_uid_validity();
            let name = store::normalize_mailbox(mailbox);
            inner.mailbox_mut(user, &name).expect("mailbox exists").renumber(validity);
            validity
        };
        self.store.notify();
        validity
    }

    /// The highest mod-sequence of `mailbox` of `user` (RFC 7162).
    pub fn highest_modseq(&self, user: &str, mailbox: &str) -> Option<u64> {
        self.store.lock().mailbox(user, &store::normalize_mailbox(mailbox)).map(|m| m.highest_modseq)
    }

    /// Messages accepted over SMTP for non-local recipients, oldest first.
    pub fn outbound(&self) -> Vec<OutboundMail> {
        self.store.lock().outbound.clone()
    }

    /// Sieve scripts of `user` as `(name, content, active)`.
    pub fn sieve_scripts(&self, user: &str) -> Vec<(String, String, bool)> {
        let inner = self.store.lock();
        inner
            .account(user)
            .map(|account| account.scripts.iter().map(|s| (s.name.clone(), s.content.clone(), s.active)).collect())
            .unwrap_or_default()
    }

    /// The stub OAuth server's issuer URL (`http://127.0.0.1:<port>`), when
    /// it runs; its OpenID configuration is at
    /// `<issuer>/.well-known/openid-configuration`.
    pub fn oauth_issuer(&self) -> Option<String> {
        self.oauth.as_ref().map(|s| s.issuer().to_string())
    }

    fn stub(&self) -> &oauth::Stub {
        self.oauth.as_deref().expect("the OAuth stub runs (Config::oauth)")
    }

    /// An access token for `user` that the mail protocols accept for
    /// `lifetime`, as if the stub had issued it (with the mail scope).
    ///
    /// # Panics
    ///
    /// Panics if the OAuth stub is not running.
    pub fn issue_token(&self, user: &str, lifetime: std::time::Duration) -> String {
        self.stub().issue_access(user, lifetime, true)
    }

    /// Lifetime of the access tokens the stub issues from now on.
    pub fn set_token_lifetime(&self, lifetime: std::time::Duration) {
        self.stub().set_lifetime(lifetime);
    }

    /// Revokes every token of `user`, as a user who withdrew consent.
    pub fn revoke_tokens(&self, user: &str) {
        self.stub().revoke(user);
    }

    /// Requests the stub's token endpoint has answered.
    pub fn token_requests(&self) -> usize {
        self.stub().token_requests()
    }

    /// Approves the authorization request `authorize_url` as `user` the
    /// way its sign-in page would (`mail`: grant the mail scope), and
    /// returns the redirect URI with the code (or `Err` with the page's
    /// error for an invalid request).
    pub fn approve_authorization(&self, authorize_url: &str, user: &str, mail: bool) -> Result<String, String> {
        self.stub().approve(authorize_url, user, mail)
    }

    /// Closes every open connection without a goodbye, as a server that
    /// restarts or drops idle clients does. The listeners keep running.
    pub fn drop_connections(&self) {
        self.hang_up.send_modify(|n| *n += 1);
    }

    /// Stops all listeners and open connections.
    pub async fn shutdown(mut self) {
        for task in std::mem::take(&mut self.tasks) {
            task.abort();
            let _ = task.await;
        }
    }
}

impl Drop for Server {
    fn drop(&mut self) {
        for task in &self.tasks {
            task.abort();
        }
    }
}

//! IMAP connections: sign-in, capabilities, the selected folder and a small
//! pool so the list, the reading pane and background work do not wait on
//! each other.

mod folders;
mod messages;
mod search;
pub mod watch;

use std::collections::{HashMap, HashSet};
use std::sync::Arc;
use std::time::{Duration, Instant};

use async_imap::imap_proto::{Response, Status};
use parking_lot::Mutex;
use tokio::io::AsyncWriteExt;
use tokio::sync::{OwnedSemaphorePermit, Semaphore};

use crate::error::{Error, ErrorKind, Result};
use crate::model::{AccountConfig, Security};
use crate::net::{self, MailStream};
use crate::oauth::sasl::{Mechanism, SaslError};
use crate::oauth::{self, Credentials, Secret};

pub use folders::{FolderList, child_path};
pub use search::{build_criteria, validate as validate_query};

pub type Session = async_imap::Session<MailStream>;

/// How long an operation may take before the connection is considered dead.
pub const COMMAND_TIMEOUT: Duration = Duration::from_secs(120);
/// Idle pooled connections older than this are checked with NOOP before use.
const STALE_AFTER: Duration = Duration::from_secs(60);
/// The same for operations that must not run twice, so a connection the
/// server dropped is found before the command instead of in the middle.
const STALE_AFTER_CAREFUL: Duration = Duration::from_secs(5);
/// Pooled connections idle for longer than this are closed.
const MAX_IDLE: Duration = Duration::from_secs(15 * 60);

#[derive(Debug, Clone, Default)]
pub struct Caps(HashSet<String>);

impl Caps {
    pub fn has(&self, name: &str) -> bool {
        self.0.contains(&name.to_ascii_uppercase())
    }

    pub fn list(&self) -> Vec<String> {
        let mut v: Vec<String> = self.0.iter().cloned().collect();
        v.sort();
        v
    }
}

#[derive(Debug, Clone)]
pub struct Selected {
    pub path: String,
    pub uid_validity: u32,
    pub exists: u32,
    pub uid_next: u32,
    pub read_only: bool,
    /// New keywords (labels) can be stored: `\*` in PERMANENTFLAGS, or no
    /// PERMANENTFLAGS at all (then every flag is permanent).
    pub new_keywords: bool,
    /// HIGHESTMODSEQ when the folder was selected with CONDSTORE enabled
    /// (RFC 7162). Not updated while the folder stays selected.
    pub highest_modseq: Option<u64>,
}

/// A message whose flags changed since a mod-sequence (RFC 7162).
#[derive(Debug, Clone)]
pub struct Changed {
    pub uid: u32,
    pub flags: crate::model::Flags,
    pub modseq: u64,
}

/// What a folder's changes since a known state are: flag changes, and the
/// UIDs removed (QRESYNC's VANISHED); `vanished` is `None` when the server
/// cannot tell (CONDSTORE without QRESYNC).
#[derive(Debug, Clone, Default)]
pub struct Changes {
    pub changed: Vec<Changed>,
    pub vanished: Option<Vec<u32>>,
}

/// The number of UIDs in a VANISHED response's ranges.
fn vanished_count(uids: &[std::ops::RangeInclusive<u32>]) -> u32 {
    uids.iter().map(|r| r.end().saturating_sub(*r.start()) + 1).sum()
}

/// Whether messages have files attached, by folder, UIDVALIDITY and UID (a
/// message under one UID never changes), shared by an account's connections
/// so `has:attachment` checks each message's BODYSTRUCTURE once.
#[derive(Default)]
pub struct Verdicts {
    folders: HashMap<String, (u32, HashMap<u32, bool>)>,
    len: usize,
}

/// Most verdicts kept; beyond that the cache starts over.
const MAX_VERDICTS: usize = 200_000;

impl Verdicts {
    pub fn get(&self, folder: &str, uid_validity: u32, uid: u32) -> Option<bool> {
        self.folders.get(folder).filter(|(v, _)| *v == uid_validity && uid_validity != 0).and_then(|(_, m)| m.get(&uid).copied())
    }

    pub fn put(&mut self, folder: &str, uid_validity: u32, uid: u32, files: bool) {
        if uid_validity == 0 {
            return;
        }
        if self.len >= MAX_VERDICTS {
            self.folders.clear();
            self.len = 0;
        }
        let entry = self.folders.entry(folder.to_string()).or_insert_with(|| (uid_validity, HashMap::new()));
        if entry.0 != uid_validity {
            self.len -= entry.1.len();
            *entry = (uid_validity, HashMap::new());
        }
        if entry.1.insert(uid, files).is_none() {
            self.len += 1;
        }
    }
}

/// One signed-in IMAP connection.
pub struct Conn {
    pub session: Session,
    pub caps: Caps,
    pub selected: Option<Selected>,
    last_used: Instant,
    /// The account's attachment verdicts (see [`Verdicts`]).
    verdicts: Arc<Mutex<Verdicts>>,
    /// CONDSTORE is enabled: SELECT reports HIGHESTMODSEQ and FETCH takes
    /// CHANGEDSINCE (RFC 7162).
    pub condstore: bool,
    /// QRESYNC is enabled: SELECT takes the QRESYNC parameter and removals
    /// come as VANISHED instead of EXPUNGE.
    pub qresync: bool,
}

impl Conn {
    /// Connects and signs in: LOGIN with a password, AUTHENTICATE with an
    /// OAuth access token (once more with a new token when the first is
    /// refused).
    pub async fn open(account: &AccountConfig, credentials: &Credentials) -> Result<Conn> {
        credentials.sign_in(|secret| Self::open_once(account, secret)).await
    }

    async fn open_once(account: &AccountConfig, secret: Secret) -> Result<Conn> {
        let ep = &account.imap;
        let tcp = net::connect_tcp(&ep.host, ep.port).await?;
        let stream = match ep.security {
            Security::Tls => net::upgrade(tcp, &ep.host, ep.accept_invalid_certs).await?,
            Security::None | Security::StartTls => MailStream::Plain(tcp),
        };
        let mut client = async_imap::Client::new(stream);
        let greeting = tokio::time::timeout(net::CONNECT_TIMEOUT, client.read_response())
            .await
            .map_err(|_| Error::new(ErrorKind::Network, "The IMAP server did not greet in time."))??;
        if greeting.is_none() {
            return Err(Error::new(ErrorKind::Network, "The IMAP server closed the connection."));
        }

        if ep.security == Security::StartTls {
            client
                .run_command_and_check_ok("STARTTLS", None)
                .await
                .map_err(|e| Error::new(ErrorKind::Tls, "The IMAP server does not support STARTTLS.").with_detail(e.to_string()))?;
            let MailStream::Plain(tcp) = client.into_inner() else {
                return Err(Error::internal("Unexpected stream state."));
            };
            let stream = net::upgrade(tcp, &ep.host, ep.accept_invalid_certs).await?;
            client = async_imap::Client::new(stream);
        }

        let session = match secret {
            Secret::Password(password) => match client.login(&account.username, &password).await {
                Ok(session) => session,
                Err((e, _)) => {
                    let detail = Error::from(e).detail.unwrap_or_default();
                    return Err(Error::new(ErrorKind::Auth, "Wrong user name or password.").with_detail(detail));
                }
            },
            Secret::Bearer(token) => authenticate_oauth(client, account, &token).await?,
        };
        let mut conn = Conn {
            session,
            caps: Caps::default(),
            selected: None,
            last_used: Instant::now(),
            verdicts: Arc::default(),
            condstore: false,
            qresync: false,
        };
        conn.refresh_caps().await?;
        if conn.caps.has("ID") {
            // Some servers (and their logs) like to know the client.
            let _ = conn.raw(&format!("ID (\"name\" \"LowMail\" \"version\" \"{}\")", env!("CARGO_PKG_VERSION"))).await;
        }
        Ok(conn)
    }

    /// Enables QRESYNC (or CONDSTORE alone) when the server offers it with
    /// ENABLE, so folders can be synchronized by mod-sequence. Failures are
    /// ignored: the connection then works as before.
    pub async fn enable_modseq(&mut self) {
        if !self.caps.has("ENABLE") {
            return;
        }
        let want = if self.caps.has("QRESYNC") {
            "QRESYNC"
        } else if self.caps.has("CONDSTORE") {
            "CONDSTORE"
        } else {
            return;
        };
        let mut enabled: Vec<String> = Vec::new();
        let result = self
            .raw_each(&format!("ENABLE {want}"), |resp| {
                if let Response::Capabilities(list) = resp {
                    for cap in list {
                        if let async_imap::imap_proto::Capability::Atom(a) = cap {
                            enabled.push(a.to_ascii_uppercase());
                        }
                    }
                }
            })
            .await;
        if result.is_ok() {
            self.qresync = enabled.iter().any(|c| c == "QRESYNC");
            self.condstore = self.qresync || enabled.iter().any(|c| c == "CONDSTORE");
        }
    }

    /// Whether `path` is the folder selected on this connection.
    pub fn is_selected(&self, path: &str) -> bool {
        self.selected.as_ref().is_some_and(|s| s.path == path)
    }

    async fn refresh_caps(&mut self) -> Result<()> {
        let caps = self.session.capabilities().await?;
        let mut set = HashSet::new();
        for cap in caps.iter() {
            use async_imap::types::Capability;
            match cap {
                Capability::Imap4rev1 => {
                    set.insert("IMAP4REV1".to_string());
                }
                Capability::Auth(a) => {
                    set.insert(format!("AUTH={}", a.to_ascii_uppercase()));
                }
                Capability::Atom(a) => {
                    set.insert(a.to_ascii_uppercase());
                }
            }
        }
        self.caps = Caps(set);
        Ok(())
    }

    /// Selects `path` unless it is already selected. A selected folder gets a
    /// NOOP instead; the EXISTS and EXPUNGE it brings keep the message count
    /// current.
    pub async fn select(&mut self, path: &str) -> Result<Selected> {
        if self.selected.as_ref().is_some_and(|s| s.path == path) {
            self.session.noop().await?;
            self.apply_unsolicited();
            return Ok(self.selected.clone().expect("selected"));
        }
        self.selected = None;
        let mailbox = self.session.select(path).await.map_err(|e| {
            let err = Error::from(e);
            if err.kind == ErrorKind::Server {
                Error::not_found("The folder does not exist.").with_detail(err.detail.unwrap_or_default())
            } else {
                err
            }
        })?;
        let sel = Selected {
            path: path.to_string(),
            uid_validity: mailbox.uid_validity.unwrap_or(0),
            exists: mailbox.exists,
            uid_next: mailbox.uid_next.unwrap_or(0),
            read_only: false,
            new_keywords: mailbox.permanent_flags.is_empty()
                || mailbox.permanent_flags.iter().any(|f| matches!(f, async_imap::types::Flag::MayCreate)),
            highest_modseq: if self.condstore { mailbox.highest_modseq } else { None },
        };
        self.drain_unsolicited();
        self.selected = Some(sel.clone());
        Ok(sel)
    }

    /// Selects `path` with QRESYNC (RFC 7162 §3.2.5), handing the server the
    /// state the client knows (`uid_validity`, `modseq`): the answer carries
    /// the messages removed since (VANISHED (EARLIER)) and the flags changed
    /// since, in the same round trip. When the UIDVALIDITY differs the server
    /// sends no changes and the caller starts over.
    pub async fn select_qresync(&mut self, path: &str, uid_validity: u32, modseq: u64) -> Result<(Selected, Changes)> {
        use async_imap::imap_proto::ResponseCode;
        self.selected = None;
        let mut sel = Selected {
            path: path.to_string(),
            uid_validity: 0,
            exists: 0,
            uid_next: 0,
            read_only: false,
            new_keywords: true,
            highest_modseq: None,
        };
        let mut permanent: Option<bool> = None;
        let mut changes = Changes { changed: Vec::new(), vanished: Some(Vec::new()) };
        let command = format!("SELECT {} (QRESYNC ({uid_validity} {modseq}))", quote(path));
        let result = self
            .raw_each(&command, |resp| match resp {
                Response::MailboxData(async_imap::imap_proto::MailboxDatum::Exists(n)) => sel.exists = *n,
                Response::Data { outcome, .. } | Response::Done { outcome, .. } => match &outcome.code {
                    Some(ResponseCode::UidValidity(v)) => sel.uid_validity = *v,
                    Some(ResponseCode::UidNext(n)) => sel.uid_next = *n,
                    Some(ResponseCode::HighestModSeq(m)) => sel.highest_modseq = Some(*m),
                    Some(ResponseCode::ReadOnly) => sel.read_only = true,
                    Some(ResponseCode::PermanentFlags(list)) => permanent = Some(list.iter().any(|f| f == "\\*")),
                    _ => {}
                },
                Response::Vanished { uids, .. } => {
                    if let Some(v) = changes.vanished.as_mut() {
                        for range in uids {
                            v.extend(range.clone());
                        }
                    }
                }
                Response::Fetch(_, attrs) => {
                    if let Some(c) = changed_of(attrs) {
                        changes.changed.push(c);
                    }
                }
                _ => {}
            })
            .await;
        if let Err(err) = result {
            return Err(if err.kind == ErrorKind::Server {
                Error::not_found("The folder does not exist.").with_detail(err.detail.unwrap_or_default())
            } else {
                err
            });
        }
        // No PERMANENTFLAGS: every flag is permanent.
        sel.new_keywords = permanent.unwrap_or(true);
        self.drain_unsolicited();
        self.selected = Some(sel.clone());
        Ok((sel, changes))
    }

    /// Flags changed in the selected folder since `modseq` (`UID FETCH 1:*
    /// (UID FLAGS) (CHANGEDSINCE n)`), with the UIDs removed since when
    /// QRESYNC is enabled (`VANISHED`).
    pub async fn changed_since(&mut self, modseq: u64) -> Result<Changes> {
        let mut changes = Changes { changed: Vec::new(), vanished: self.qresync.then(Vec::new) };
        if self.selected.as_ref().is_some_and(|s| s.exists == 0) && !self.qresync {
            return Ok(changes);
        }
        let vanished = if self.qresync { " VANISHED" } else { "" };
        self.raw_each(&format!("UID FETCH 1:* (UID FLAGS) (CHANGEDSINCE {modseq}{vanished})"), |resp| match resp {
            Response::Vanished { earlier: true, uids } => {
                if let Some(v) = changes.vanished.as_mut() {
                    for range in uids {
                        v.extend(range.clone());
                    }
                }
            }
            Response::Fetch(_, attrs) => {
                if let Some(c) = changed_of(attrs) {
                    changes.changed.push(c);
                }
            }
            _ => {}
        })
        .await?;
        self.drain_unsolicited();
        Ok(changes)
    }

    /// The flags of every message of the selected folder.
    pub async fn all_flags(&mut self) -> Result<Vec<(u32, crate::model::Flags)>> {
        let mut out = Vec::new();
        if self.selected.as_ref().is_some_and(|s| s.exists == 0) {
            return Ok(out);
        }
        self.raw_each("UID FETCH 1:* (UID FLAGS)", |resp| {
            if let Response::Fetch(_, attrs) = resp
                && let Some(c) = changed_of(attrs)
            {
                out.push((c.uid, c.flags));
            }
        })
        .await?;
        self.drain_unsolicited();
        Ok(out)
    }

    /// The flags of `uids` in the selected folder; UIDs missing from the
    /// answer no longer exist.
    pub async fn fetch_flags(&mut self, uids: &[u32]) -> Result<Vec<(u32, crate::model::Flags)>> {
        let mut out = Vec::new();
        for chunk in uids.chunks(500) {
            self.raw_each(&format!("UID FETCH {} (UID FLAGS)", uid_set(chunk)), |resp| {
                if let Response::Fetch(_, attrs) = resp
                    && let Some(c) = changed_of(attrs)
                {
                    out.push((c.uid, c.flags));
                }
            })
            .await?;
        }
        self.drain_unsolicited();
        Ok(out)
    }

    /// Applies the EXISTS/EXPUNGE (or VANISHED) the server sent on its own
    /// to the selected folder's message count.
    fn apply_unsolicited(&mut self) {
        use async_imap::types::UnsolicitedResponse;
        while let Ok(update) = self.session.unsolicited_responses.try_recv() {
            if let Some(sel) = self.selected.as_mut() {
                match update {
                    UnsolicitedResponse::Exists(n) => sel.exists = n,
                    UnsolicitedResponse::Expunge(_) => sel.exists = sel.exists.saturating_sub(1),
                    UnsolicitedResponse::Other(data) => {
                        if let Response::Vanished { earlier: false, uids } = data.parsed() {
                            sel.exists = sel.exists.saturating_sub(vanished_count(uids));
                        }
                    }
                    _ => {}
                }
            }
        }
    }

    /// Forgets changes the server reported on its own; callers refetch what
    /// they show.
    pub fn drain_unsolicited(&mut self) {
        self.apply_unsolicited();
    }

    /// Runs a command and hands each untagged response, then the tagged OK,
    /// to `each`; fails on NO/BAD.
    pub async fn raw_each(&mut self, command: &str, mut each: impl FnMut(&Response<'_>)) -> Result<()> {
        let tag = self.session.run_command(command).await?;
        loop {
            let Some(resp) = self.session.read_response().await? else {
                return Err(Error::new(ErrorKind::Network, "The server closed the connection."));
            };
            if let Response::Done { tag: done, status, outcome } = resp.parsed() {
                if *done == tag {
                    return match status {
                        Status::Ok => {
                            each(resp.parsed());
                            Ok(())
                        }
                        _ => Err(Error::server("The server refused the operation.")
                            .with_detail(outcome.information.as_deref().unwrap_or("").to_string())),
                    };
                }
                continue;
            }
            if let Some(sel) = self.selected.as_mut() {
                match resp.parsed() {
                    Response::MailboxData(async_imap::imap_proto::MailboxDatum::Exists(n)) => sel.exists = *n,
                    Response::Expunge(_) => sel.exists = sel.exists.saturating_sub(1),
                    Response::Vanished { earlier: false, uids } => sel.exists = sel.exists.saturating_sub(vanished_count(uids)),
                    _ => {}
                }
            }
            each(resp.parsed());
        }
    }

    /// Runs a command, ignoring its untagged responses.
    pub async fn raw(&mut self, command: &str) -> Result<()> {
        self.raw_each(command, |_| {}).await
    }

    /// APPEND with the `APPENDUID` answer (UIDPLUS), which async-imap drops.
    pub async fn append(&mut self, path: &str, flags: &[&str], message: &[u8]) -> Result<Option<(u32, u32)>> {
        let flags = if flags.is_empty() { String::new() } else { format!(" ({})", flags.join(" ")) };
        let literal_plus = self.caps.has("LITERAL+");
        let command = if literal_plus {
            format!("APPEND {}{} {{{}+}}", quote(path), flags, message.len())
        } else {
            format!("APPEND {}{} {{{}}}", quote(path), flags, message.len())
        };
        let tag = self.session.run_command(&command).await?;
        if !literal_plus {
            loop {
                let Some(resp) = self.session.read_response().await? else {
                    return Err(Error::new(ErrorKind::Network, "The server closed the connection."));
                };
                match resp.parsed() {
                    Response::Continue { .. } => break,
                    Response::Done { tag: done, outcome, .. } if *done == tag => {
                        return Err(Error::server("The server did not accept the message.")
                            .with_detail(outcome.information.as_deref().unwrap_or("").to_string()));
                    }
                    _ => {}
                }
            }
        }
        let stream = self.session.get_mut();
        stream.write_all(message).await?;
        stream.write_all(b"\r\n").await?;
        stream.flush().await?;
        loop {
            let Some(resp) = self.session.read_response().await? else {
                return Err(Error::new(ErrorKind::Network, "The server closed the connection."));
            };
            if let Response::Done { tag: done, status, outcome } = resp.parsed() {
                if *done != tag {
                    continue;
                }
                if *status != Status::Ok {
                    let info = outcome.information.as_deref().unwrap_or("").to_string();
                    let lower = info.to_ascii_lowercase();
                    let err = if lower.contains("quota") || lower.contains("overquota") {
                        Error::new(ErrorKind::TooLarge, "The mailbox is full.")
                    } else {
                        Error::server("The server did not accept the message.")
                    };
                    return Err(err.with_detail(info));
                }
                use async_imap::imap_proto::ResponseCode;
                use async_imap::imap_proto::rfc4315::UidSetMember;
                if let Some(ResponseCode::AppendUid(validity, uids)) = &outcome.code
                    && let Some(member) = uids.first()
                {
                    let uid = match member {
                        UidSetMember::Uid(u) => *u,
                        UidSetMember::UidRange(r) => *r.start(),
                    };
                    return Ok(Some((*validity, uid)));
                }
                return Ok(None);
            }
        }
    }

    pub async fn logout(mut self) {
        let _ = tokio::time::timeout(Duration::from_secs(3), self.session.logout()).await;
    }
}

/// Answers AUTHENTICATE with a token message; a challenge after it is the
/// server's JSON error, kept for the error shown.
struct TokenAuth {
    first: Option<Vec<u8>>,
    mechanism: Mechanism,
    refusal: Arc<Mutex<Option<Vec<u8>>>>,
}

impl async_imap::Authenticator for TokenAuth {
    type Response = Vec<u8>;

    fn process(&mut self, challenge: &[u8]) -> Vec<u8> {
        match self.first.take() {
            Some(first) => first,
            None => {
                *self.refusal.lock() = Some(challenge.to_vec());
                self.mechanism.after_error().to_vec()
            }
        }
    }
}

/// Signs in with an OAuth access token: OAUTHBEARER when the server offers
/// it, else XOAUTH2.
async fn authenticate_oauth(mut client: async_imap::Client<MailStream>, account: &AccountConfig, token: &str) -> Result<Session> {
    let offered = mechanisms(&mut client).await?;
    let mechanism = Mechanism::pick(offered.iter().map(String::as_str)).ok_or_else(|| {
        Error::new(ErrorKind::Auth, "The mail server does not offer OAuth sign-in (XOAUTH2 or OAUTHBEARER).")
            .with_code(oauth::codes::UNSUPPORTED)
    })?;
    let refusal = Arc::new(Mutex::new(None));
    let auth = TokenAuth {
        first: Some(mechanism.initial_response(&account.username, token, &account.imap.host, account.imap.port)),
        mechanism,
        refusal: refusal.clone(),
    };
    match client.authenticate(mechanism.name(), auth).await {
        Ok(session) => Ok(session),
        Err((e, _)) => {
            let err = Error::from(e);
            if err.is_connection_error() {
                return Err(err);
            }
            let sasl = refusal.lock().take().and_then(|c| SaslError::parse(&c));
            Err(oauth::refused("mail server", sasl.as_ref(), err.detail.as_deref().unwrap_or(&err.message)))
        }
    }
}

/// The SASL mechanisms the server offers before sign-in.
async fn mechanisms(client: &mut async_imap::Client<MailStream>) -> Result<Vec<String>> {
    use async_imap::imap_proto::Capability;
    // async-imap runs no command before sign-in but LOGIN and AUTHENTICATE,
    // so this one is written by hand with a tag of its own.
    const TAG: &str = "lmcap";
    let stream = client.get_mut();
    stream.write_all(format!("{TAG} CAPABILITY\r\n").as_bytes()).await?;
    stream.flush().await?;
    let mut out = Vec::new();
    loop {
        let Some(resp) = client.read_response().await? else {
            return Err(Error::new(ErrorKind::Network, "The server closed the connection."));
        };
        match resp.parsed() {
            Response::Capabilities(list) => {
                out.extend(list.iter().filter_map(|c| if let Capability::Auth(a) = c { Some(a.to_string()) } else { None }));
            }
            Response::Done { tag: done, status, .. } if done.0 == TAG => {
                return if *status == Status::Ok { Ok(out) } else { Err(Error::server("The server refused CAPABILITY.")) };
            }
            _ => {}
        }
    }
}

/// The UID, flags and mod-sequence of a FETCH response (MODSEQ 0 when it
/// has none); `None` without a UID or flags.
fn changed_of(attrs: &[async_imap::imap_proto::AttributeValue<'_>]) -> Option<Changed> {
    use async_imap::imap_proto::AttributeValue;
    let (mut uid, mut flags, mut modseq) = (None, None, 0);
    for attr in attrs {
        match attr {
            AttributeValue::Uid(u) => uid = Some(*u),
            AttributeValue::Flags(list) => {
                flags = Some(messages::flags_of(list.iter().map(|f| async_imap::types::Flag::from(f.as_ref()))));
            }
            AttributeValue::ModSeq(m) => modseq = *m,
            _ => {}
        }
    }
    Some(Changed { uid: uid?, flags: flags?, modseq })
}

/// Quotes a string for IMAP. Folder names are 7-bit (modified UTF-7), so a
/// quoted string always works for them; search terms go through
/// `search::astring`, which can send literals.
pub fn quote(s: &str) -> String {
    format!("\"{}\"", s.replace('\\', "\\\\").replace('"', "\\\""))
}

/// UIDs as a compact sequence set: `1:4,7,9:12`.
pub fn uid_set(uids: &[u32]) -> String {
    let mut sorted: Vec<u32> = uids.to_vec();
    sorted.sort_unstable();
    sorted.dedup();
    let mut out = String::new();
    let mut i = 0;
    while i < sorted.len() {
        let start = sorted[i];
        let mut end = start;
        while i + 1 < sorted.len() && sorted[i + 1] == end + 1 {
            i += 1;
            end = sorted[i];
        }
        if !out.is_empty() {
            out.push(',');
        }
        if start == end {
            out.push_str(&start.to_string());
        } else {
            out.push_str(&format!("{start}:{end}"));
        }
        i += 1;
    }
    out
}

/// A few signed-in connections for one account.
pub struct Pool {
    account: AccountConfig,
    credentials: Credentials,
    idle: Mutex<Vec<Conn>>,
    permits: Arc<Semaphore>,
    caps: Mutex<Option<Caps>>,
    verdicts: Arc<Mutex<Verdicts>>,
    /// New connections enable QRESYNC/CONDSTORE (only while the local cache
    /// is on: without it they bring nothing).
    modseq: std::sync::atomic::AtomicBool,
}

impl Pool {
    pub fn new(account: AccountConfig, credentials: impl Into<Credentials>, size: usize) -> Arc<Pool> {
        Arc::new(Pool {
            account,
            credentials: credentials.into(),
            idle: Mutex::new(Vec::new()),
            permits: Arc::new(Semaphore::new(size.max(1))),
            caps: Mutex::new(None),
            verdicts: Arc::default(),
            modseq: std::sync::atomic::AtomicBool::new(false),
        })
    }

    /// Whether connections opened from now on enable QRESYNC/CONDSTORE.
    pub fn set_modseq(&self, on: bool) {
        self.modseq.store(on, std::sync::atomic::Ordering::Relaxed);
    }

    pub fn account(&self) -> &AccountConfig {
        &self.account
    }

    /// The password; empty for OAuth accounts.
    pub fn password(&self) -> &str {
        self.credentials.password()
    }

    pub fn credentials(&self) -> &Credentials {
        &self.credentials
    }

    /// Capabilities of the server, known after the first connection.
    pub fn caps(&self) -> Option<Caps> {
        self.caps.lock().clone()
    }

    pub async fn get(self: &Arc<Self>) -> Result<Pooled> {
        self.get_checked(false).await
    }

    /// A connection; `careful` checks it sooner, for operations that cannot
    /// simply be retried on another connection.
    pub async fn get_checked(self: &Arc<Self>, careful: bool) -> Result<Pooled> {
        let stale_after = if careful { STALE_AFTER_CAREFUL } else { STALE_AFTER };
        let permit = self.permits.clone().acquire_owned().await.map_err(|_| Error::internal("Pool closed."))?;
        loop {
            let candidate = self.idle.lock().pop();
            let Some(mut conn) = candidate else { break };
            let age = conn.last_used.elapsed();
            if age > MAX_IDLE {
                tokio::spawn(conn.logout());
                continue;
            }
            if age > stale_after {
                match tokio::time::timeout(Duration::from_secs(10), conn.session.noop()).await {
                    Ok(Ok(())) => conn.drain_unsolicited(),
                    _ => continue,
                }
            }
            return Ok(Pooled { conn: Some(conn), pool: self.clone(), _permit: permit, broken: false });
        }
        let mut conn = Conn::open(&self.account, &self.credentials).await?;
        conn.verdicts = self.verdicts.clone();
        if self.modseq.load(std::sync::atomic::Ordering::Relaxed) {
            conn.enable_modseq().await;
        }
        *self.caps.lock() = Some(conn.caps.clone());
        Ok(Pooled { conn: Some(conn), pool: self.clone(), _permit: permit, broken: false })
    }

    /// Closes every idle connection.
    pub async fn close(&self) {
        let conns: Vec<Conn> = std::mem::take(&mut *self.idle.lock());
        for conn in conns {
            conn.logout().await;
        }
    }
}

pub struct Pooled {
    conn: Option<Conn>,
    pool: Arc<Pool>,
    _permit: OwnedSemaphorePermit,
    pub broken: bool,
}

impl Pooled {
    pub fn conn(&mut self) -> &mut Conn {
        self.conn.as_mut().expect("connection present until drop")
    }
}

impl Drop for Pooled {
    fn drop(&mut self) {
        if let Some(mut conn) = self.conn.take()
            && !self.broken
        {
            conn.last_used = Instant::now();
            self.pool.idle.lock().push(conn);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn verdicts_follow_uidvalidity() {
        let mut v = Verdicts::default();
        v.put("INBOX", 7, 1, true);
        v.put("INBOX", 7, 2, false);
        v.put("INBOX", 7, 2, false);
        assert_eq!((v.get("INBOX", 7, 1), v.get("INBOX", 7, 2), v.get("INBOX", 7, 3)), (Some(true), Some(false), None));
        assert_eq!(v.len, 2);
        // Another UIDVALIDITY: the old verdicts no longer apply.
        assert_eq!(v.get("INBOX", 8, 1), None);
        v.put("INBOX", 8, 5, true);
        assert_eq!((v.get("INBOX", 7, 1), v.get("INBOX", 8, 5), v.len), (None, Some(true), 1));
        // Servers without UIDVALIDITY are not cached.
        v.put("Sent", 0, 1, true);
        assert_eq!(v.get("Sent", 0, 1), None);
        // Bounded.
        for uid in 0..(MAX_VERDICTS as u32 + 10) {
            v.put("Big", 1, uid, false);
        }
        assert!(v.len <= MAX_VERDICTS);
    }
}

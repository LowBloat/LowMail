//! Leaving mailing lists: the `List-Unsubscribe` header (RFC 2369) and its
//! one-click form (RFC 8058).
//!
//! The engine picks the method: an HTTPS POST when the sender offers
//! one-click, else an e-mail to the list's `mailto:` address, else the
//! sender's page, opened in the browser by the UI. The POST carries no
//! cookies or credentials, goes through no proxy, follows at most a few
//! HTTPS redirects and never reaches private, loopback or link-local
//! addresses (checked after DNS resolution, on the addresses actually
//! connected to), so a message cannot turn the web server into a door to
//! its own network.

use std::fmt;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::time::Duration;

use reqwest::Url;
use reqwest::dns::{Addrs, Name, Resolve, Resolving};
use reqwest::redirect;

use crate::error::{Error, ErrorKind, Result};
use crate::model::{Address, UnsubscribeInfo, UnsubscribeMethod, UnsubscribeOption};

const TIMEOUT: Duration = Duration::from_secs(15);
const CONNECT_TIMEOUT: Duration = Duration::from_secs(8);
const MAX_REDIRECTS: usize = 3;
/// The value of `List-Unsubscribe-Post` and the body of the POST.
const ONE_CLICK: &str = "List-Unsubscribe=One-Click";
const DEFAULT_SUBJECT: &str = "unsubscribe";
/// Longest body taken from a `mailto:` URI, in characters.
const MAX_MAIL_BODY: usize = 4000;

/// What unsubscribing from one message does.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Plan {
    /// HTTPS POST of `List-Unsubscribe=One-Click` (RFC 8058).
    OneClick { url: Url },
    /// An e-mail from the account to the list's address.
    Mail { to: String, subject: String, body: String },
    /// The sender's page, opened in the browser.
    Browser { url: String },
}

impl Plan {
    pub fn method(&self) -> UnsubscribeMethod {
        match self {
            Plan::OneClick { .. } => UnsubscribeMethod::OneClick,
            Plan::Mail { .. } => UnsubscribeMethod::Mail,
            Plan::Browser { .. } => UnsubscribeMethod::Browser,
        }
    }

    /// Where the request goes, for people to read: a host or an address.
    pub fn target(&self) -> String {
        match self {
            Plan::OneClick { url } => url.host_str().unwrap_or_default().to_string(),
            Plan::Mail { to, .. } => to.clone(),
            Plan::Browser { url } => Url::parse(url).ok().and_then(|u| u.host_str().map(str::to_string)).unwrap_or_else(|| url.clone()),
        }
    }
}

/// The URIs of a `List-Unsubscribe` header, in order: each one inside
/// `<>`, without the whitespace of folded lines.
pub fn uris(header: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut rest = header;
    while let Some(start) = rest.find('<') {
        let after = &rest[start + 1..];
        let Some(end) = after.find('>') else { break };
        let uri: String = after[..end].chars().filter(|c| !c.is_whitespace()).collect();
        if !uri.is_empty() {
            out.push(uri);
        }
        rest = &after[end + 1..];
    }
    out
}

/// `List-Unsubscribe-Post` asks for one-click.
pub fn is_one_click(post: &str) -> bool {
    post.trim().eq_ignore_ascii_case(ONE_CLICK)
}

fn has_scheme(uri: &str, scheme: &str) -> bool {
    uri.get(..scheme.len()).is_some_and(|s| s.eq_ignore_ascii_case(scheme))
}

fn web_url(uri: &str) -> Option<Url> {
    Url::parse(uri).ok().filter(|u| matches!(u.scheme(), "https" | "http") && u.host_str().is_some_and(|h| !h.is_empty()))
}

/// Every way the message offers, best first: one-click when offered with an
/// https URI, then the e-mail address, then the page. At most one of each.
pub fn plans(header: &str, one_click: bool) -> Vec<Plan> {
    let uris = uris(header);
    let https = || uris.iter().filter(|u| has_scheme(u, "https:")).filter_map(|u| web_url(u));
    let mut out = Vec::new();
    if one_click && let Some(url) = https().next() {
        out.push(Plan::OneClick { url });
    }
    if let Some(mail) = uris.iter().filter(|u| has_scheme(u, "mailto:")).find_map(|u| parse_mailto(u)) {
        out.push(mail);
    }
    let http = uris.iter().filter(|u| has_scheme(u, "http:")).filter_map(|u| web_url(u));
    if let Some(url) = https().chain(http).next() {
        out.push(Plan::Browser { url: url.to_string() });
    }
    out
}

/// Picks the method: one-click when offered with an https URI, else the
/// e-mail address, else the page.
pub fn plan(header: &str, one_click: bool) -> Option<Plan> {
    plans(header, one_click).into_iter().next()
}

/// `%XX` escapes decoded; `+` stays a plus sign, as RFC 6068 wants.
fn percent_decode(s: &str) -> String {
    let bytes = s.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%'
            && let Some(hex) = s.get(i + 1..i + 3)
            && let Ok(b) = u8::from_str_radix(hex, 16)
        {
            out.push(b);
            i += 3;
            continue;
        }
        out.push(bytes[i]);
        i += 1;
    }
    String::from_utf8_lossy(&out).into_owned()
}

/// A `mailto:` URI (RFC 6068) as an unsubscribe e-mail: the first valid
/// address, the subject (`unsubscribe` when missing) and the body.
pub fn parse_mailto(uri: &str) -> Option<Plan> {
    if !has_scheme(uri, "mailto:") {
        return None;
    }
    let rest = &uri[7..];
    let (path, query) = rest.split_once('?').unwrap_or((rest, ""));
    let split = |v: &str| v.split(',').map(|a| a.trim().to_string()).filter(|a| !a.is_empty()).collect::<Vec<_>>();
    let mut to = split(&percent_decode(path));
    let (mut subject, mut body) = (None, None);
    for pair in query.split('&').filter(|p| !p.is_empty()) {
        let (key, value) = pair.split_once('=').unwrap_or((pair, ""));
        let value = percent_decode(value);
        match percent_decode(key).to_ascii_lowercase().as_str() {
            "to" => to.extend(split(&value)),
            "subject" => subject = Some(value),
            "body" => body = Some(value),
            _ => {}
        }
    }
    let to = to.into_iter().find(|a| crate::compose::validate_address(a).is_ok())?;
    let subject = subject
        .map(|s| s.split(['\r', '\n']).map(str::trim).filter(|l| !l.is_empty()).collect::<Vec<_>>().join(" "))
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| DEFAULT_SUBJECT.to_string());
    let body: String = body.unwrap_or_default().chars().take(MAX_MAIL_BODY).collect();
    Some(Plan::Mail { to, subject, body })
}

/// The list a message belongs to, to remember that the user left it: its
/// `List-Id`, else the sender's address. Not the sender's domain: on a
/// shared domain (a webmail provider, a newsletter platform) that would
/// mark every other list from it as left too.
pub fn list_key(list_id: Option<&str>, from: &[Address]) -> Option<String> {
    if let Some(id) = list_id {
        let id = match (id.rfind('<'), id.rfind('>')) {
            (Some(a), Some(b)) if a < b => &id[a + 1..b],
            _ => id,
        };
        let id = id.trim().to_ascii_lowercase();
        if !id.is_empty() {
            return Some(format!("list:{id}"));
        }
    }
    let email = from.first()?.email.trim().to_ascii_lowercase();
    let (local, domain) = email.rsplit_once('@')?;
    (!local.is_empty() && !domain.is_empty()).then(|| format!("from:{email}"))
}

fn option(plan: &Plan) -> UnsubscribeOption {
    let (subject, body) = match plan {
        Plan::Mail { subject, body, .. } => (Some(subject.clone()), Some(body.clone())),
        _ => (None, None),
    };
    UnsubscribeOption {
        method: plan.method(),
        target: plan.target(),
        url: match plan {
            Plan::Browser { url } => Some(url.clone()),
            _ => None,
        },
        subject,
        body,
    }
}

/// What the reading pane shows about unsubscribing, if the message offers
/// it: the engine's choice, and the other ways to fall back on.
pub fn info(header: Option<&str>, one_click: bool, list_id: Option<&str>, from: &[Address]) -> Option<UnsubscribeInfo> {
    let plans = plans(header?, one_click);
    let first = option(plans.first()?);
    let list = list_key(list_id, from).unwrap_or_else(|| format!("target:{}", first.target.to_ascii_lowercase()));
    Some(UnsubscribeInfo {
        method: first.method,
        url: first.url,
        subject: first.subject,
        body: first.body,
        target: first.target,
        alternatives: plans[1..].iter().map(option).collect(),
        list,
        unsubscribed_at: None,
    })
}

// ---- the one-click POST ---------------------------------------------------

/// Which addresses the POST may reach. Only tests loosen it, to talk to a
/// local server over plain HTTP or with a self-signed certificate (see
/// `MailClient::allow_local_unsubscribe_for_tests`).
#[derive(Debug, Clone, Copy)]
pub(crate) struct Guard {
    allow_http: bool,
    allow_private: bool,
    accept_invalid_certs: bool,
}

impl Guard {
    pub(crate) const STRICT: Guard = Guard { allow_http: false, allow_private: false, accept_invalid_certs: false };
    pub(crate) const LOCAL_TEST: Guard = Guard { allow_http: true, allow_private: true, accept_invalid_certs: true };
}

/// Why a request was not sent.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Refusal {
    NotHttps,
    Credentials,
    PrivateAddress,
    TooManyRedirects,
}

impl fmt::Display for Refusal {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(match self {
            Refusal::NotHttps => "only https addresses are allowed",
            Refusal::Credentials => "addresses with credentials are not allowed",
            Refusal::PrivateAddress => "private, loopback and link-local addresses are not allowed",
            Refusal::TooManyRedirects => "too many redirects",
        })
    }
}

impl std::error::Error for Refusal {}

impl From<Refusal> for Error {
    fn from(r: Refusal) -> Self {
        match r {
            Refusal::TooManyRedirects => Error::server("The sender's page redirected too many times.").with_detail(r.to_string()),
            _ => Error::invalid("LowMail only sends unsubscribe requests to public HTTPS addresses.").with_detail(r.to_string()),
        }
    }
}

/// Addresses on the public internet: not private, loopback, link-local,
/// shared (CGNAT), multicast, documentation or reserved, also when an IPv6
/// address carries an IPv4 one.
pub fn is_public_ip(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v4) => is_public_v4(v4),
        IpAddr::V6(v6) => is_public_v6(v6),
    }
}

fn is_public_v4(ip: Ipv4Addr) -> bool {
    let o = ip.octets();
    !(ip.is_private()
        || ip.is_loopback()
        || ip.is_link_local()
        || ip.is_broadcast()
        || ip.is_documentation()
        || ip.is_unspecified()
        || ip.is_multicast()
        || o[0] == 0
        || (o[0] == 100 && (o[1] & 0xc0) == 64)
        || (o[0] == 192 && o[1] == 0 && o[2] == 0)
        || (o[0] == 198 && (o[1] & 0xfe) == 18)
        || o[0] >= 240)
}

fn is_public_v6(ip: Ipv6Addr) -> bool {
    if let Some(v4) = ip.to_ipv4_mapped() {
        return is_public_v4(v4);
    }
    let s = ip.segments();
    let embedded = |hi: u16, lo: u16| Ipv4Addr::new((hi >> 8) as u8, hi as u8, (lo >> 8) as u8, lo as u8);
    // NAT64 (64:ff9b::/96) and 6to4 (2002::/16) reach an IPv4 address.
    if s[0] == 0x64 && s[1] == 0xff9b && s[2..6] == [0, 0, 0, 0] {
        return is_public_v4(embedded(s[6], s[7]));
    }
    if s[0] == 0x2002 {
        return is_public_v4(embedded(s[1], s[2]));
    }
    !(ip.is_loopback()
        || ip.is_unspecified()
        || ip.is_multicast()
        || s[0..6] == [0, 0, 0, 0, 0, 0]
        || (s[0] & 0xfe00) == 0xfc00
        || (s[0] & 0xffc0) == 0xfe80
        || (s[0] & 0xffc0) == 0xfec0
        || (s[0] == 0x2001 && s[1] == 0x0db8)
        || (s[0] == 0x2001 && s[1] == 0)
        || (s[0] == 0x0100 && s[1..4] == [0, 0, 0]))
}

fn check_url(url: &Url, guard: Guard) -> std::result::Result<(), Refusal> {
    match url.scheme() {
        "https" => {}
        "http" if guard.allow_http => {}
        _ => return Err(Refusal::NotHttps),
    }
    if !url.username().is_empty() || url.password().is_some() {
        return Err(Refusal::Credentials);
    }
    let host = url.host_str().unwrap_or_default();
    if host.is_empty() {
        return Err(Refusal::NotHttps);
    }
    let bare = host.trim_start_matches('[').trim_end_matches(']');
    if let Ok(ip) = bare.parse::<IpAddr>()
        && !guard.allow_private
        && !is_public_ip(ip)
    {
        return Err(Refusal::PrivateAddress);
    }
    Ok(())
}

/// The host's addresses the request may connect to.
async fn allowed_addresses(
    host: &str,
    allow_private: bool,
) -> std::result::Result<Vec<SocketAddr>, Box<dyn std::error::Error + Send + Sync>> {
    // The system resolver can block far longer than the request may take.
    let found: Vec<SocketAddr> = tokio::time::timeout(CONNECT_TIMEOUT, tokio::net::lookup_host((host, 0)))
        .await
        .map_err(|_| format!("looking up {host} took too long"))??
        .collect();
    let allowed: Vec<SocketAddr> = found.iter().copied().filter(|a| allow_private || is_public_ip(a.ip())).collect();
    if allowed.is_empty() {
        if found.is_empty() {
            return Err(format!("{host} has no address").into());
        }
        return Err(Refusal::PrivateAddress.into());
    }
    Ok(allowed)
}

/// Resolves names for the HTTP client, keeping only the addresses the
/// guard allows, so redirects and DNS answers that change between checks
/// cannot lead to a private address. Also used by the AI assistant (`ai`).
pub(crate) struct GuardedResolver {
    pub(crate) allow_private: bool,
}

impl Resolve for GuardedResolver {
    fn resolve(&self, name: Name) -> Resolving {
        let allow_private = self.allow_private;
        let host = name.as_str().to_string();
        Box::pin(async move {
            let addrs = allowed_addresses(&host, allow_private).await?;
            Ok(Box::new(addrs.into_iter()) as Addrs)
        })
    }
}

fn find_refusal(e: &(dyn std::error::Error + 'static)) -> Option<Refusal> {
    let mut current = Some(e);
    while let Some(err) = current {
        if let Some(r) = err.downcast_ref::<Refusal>() {
            return Some(*r);
        }
        current = err.source();
    }
    None
}

fn chain(e: &(dyn std::error::Error + 'static)) -> String {
    let mut parts = vec![e.to_string()];
    let mut current = e.source();
    while let Some(err) = current {
        let text = err.to_string();
        if !parts.iter().any(|p| p.contains(&text)) {
            parts.push(text);
        }
        current = err.source();
    }
    parts.join(": ")
}

fn http_error(e: reqwest::Error) -> Error {
    if let Some(r) = find_refusal(&e) {
        return r.into();
    }
    let detail = chain(&e);
    let message = if e.is_timeout() {
        "The sender's server did not answer in time."
    } else if e.is_connect() {
        "Could not reach the sender's server."
    } else {
        "The unsubscribe request failed."
    };
    Error::new(ErrorKind::Network, message).with_detail(detail)
}

/// Sends the one-click unsubscribe POST (RFC 8058) and checks the answer,
/// all of it (the name lookups included) within `TIMEOUT`.
pub(crate) async fn post_one_click(url: &Url, guard: Guard) -> Result<()> {
    match tokio::time::timeout(TIMEOUT, post_one_click_untimed(url, guard)).await {
        Ok(result) => result,
        Err(_) => Err(Error::new(ErrorKind::Network, "The sender's server did not answer in time.")
            .with_detail(format!("no answer within {} s", TIMEOUT.as_secs()))),
    }
}

async fn post_one_click_untimed(url: &Url, guard: Guard) -> Result<()> {
    check_url(url, guard)?;
    // Checked here too for a clear error; the resolver enforces it (and
    // looks the name up again, so an answer that changed is checked too).
    if let Some(host) = url.host_str().filter(|h| !h.starts_with('[') && h.parse::<IpAddr>().is_err())
        && let Err(e) = allowed_addresses(host, guard.allow_private).await
    {
        return Err(match find_refusal(e.as_ref()) {
            Some(r) => r.into(),
            None => Error::new(ErrorKind::Network, format!("The server name {host} could not be looked up.")).with_detail(e.to_string()),
        });
    }
    let response = client(guard)?
        .post(url.clone())
        .header(reqwest::header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(ONE_CLICK)
        .send()
        .await
        .map_err(http_error)?;
    let status = response.status();
    if status.is_success() {
        Ok(())
    } else {
        Err(Error::server("The sender did not accept the unsubscribe request.").with_detail(format!("HTTP {status}")))
    }
}

/// A GET under the same guard (OpenPGP Web Key Directory lookups): `None`
/// for 404 and 410, at most `limit` bytes, everything within `TIMEOUT`.
pub(crate) async fn get_public(url: &Url, guard: Guard, limit: usize) -> Result<Option<Vec<u8>>> {
    let refused = |r: Refusal| Error::invalid("Keys are only looked up at public HTTPS addresses.").with_detail(r.to_string());
    let network = |detail: String| Error::new(ErrorKind::Network, "The key directory could not be reached.").with_detail(detail);
    let run = async {
        check_url(url, guard).map_err(refused)?;
        if let Some(host) = url.host_str().filter(|h| !h.starts_with('[') && h.parse::<IpAddr>().is_err())
            && let Err(e) = allowed_addresses(host, guard.allow_private).await
        {
            return Err(match find_refusal(e.as_ref()) {
                Some(r) => refused(r),
                None => network(e.to_string()),
            });
        }
        let mut response = client(guard)?.get(url.clone()).send().await.map_err(|e| match find_refusal(&e) {
            Some(r) => refused(r),
            None => network(chain(&e)),
        })?;
        let status = response.status();
        if status == reqwest::StatusCode::NOT_FOUND || status == reqwest::StatusCode::GONE {
            return Ok(None);
        }
        if !status.is_success() {
            return Err(Error::server("The key directory refused the request.").with_detail(format!("HTTP {status}")));
        }
        let mut body = Vec::new();
        while let Some(chunk) = response.chunk().await.map_err(|e| network(chain(&e)))? {
            if body.len() + chunk.len() > limit {
                return Err(Error::new(ErrorKind::TooLarge, "The key directory sent too much data."));
            }
            body.extend_from_slice(&chunk);
        }
        Ok(Some(body))
    };
    match tokio::time::timeout(TIMEOUT, run).await {
        Ok(result) => result,
        Err(_) => Err(network(format!("no answer within {} s", TIMEOUT.as_secs()))),
    }
}

/// The HTTP client for one request: rustls with LowMail's roots, no proxy,
/// no cookies, no referrer, redirects re-checked and names resolved
/// through the guard.
fn client(guard: Guard) -> Result<reqwest::Client> {
    let policy = redirect::Policy::custom(move |attempt| {
        if attempt.previous().len() > MAX_REDIRECTS {
            attempt.error(Refusal::TooManyRedirects)
        } else if let Err(r) = check_url(attempt.url(), guard) {
            attempt.error(r)
        } else {
            attempt.follow()
        }
    });
    reqwest::Client::builder()
        .tls_backend_preconfigured((*crate::net::client_config(guard.accept_invalid_certs)).clone())
        .no_proxy()
        .redirect(policy)
        .referer(false)
        .timeout(TIMEOUT)
        .connect_timeout(CONNECT_TIMEOUT)
        .dns_resolver(GuardedResolver { allow_private: guard.allow_private })
        .user_agent(concat!("LowMail/", env!("CARGO_PKG_VERSION")))
        .build()
        .map_err(|e| Error::internal("Could not prepare the unsubscribe request.").with_detail(chain(&e)))
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::TcpListener;

    fn https(u: &str) -> Url {
        Url::parse(u).unwrap()
    }

    #[test]
    fn parses_uris() {
        assert_eq!(
            uris("<mailto:leave@x.example?subject=bye>,\r\n <https://x.example/u?a=1&b=2>"),
            vec!["mailto:leave@x.example?subject=bye", "https://x.example/u?a=1&b=2"]
        );
        assert_eq!(uris("<https://x.example/very/\r\n long>"), vec!["https://x.example/very/long"]);
        assert!(uris("https://no-brackets.example").is_empty());
        assert!(uris("<>, <unterminated").is_empty());
    }

    #[test]
    fn picks_the_method() {
        let both = "<mailto:leave@news.example>, <https://news.example/u/1>";
        assert_eq!(plan(both, true), Some(Plan::OneClick { url: https("https://news.example/u/1") }));
        assert_eq!(
            plan(both, false),
            Some(Plan::Mail { to: "leave@news.example".into(), subject: "unsubscribe".into(), body: String::new() })
        );
        assert_eq!(plan("<https://news.example/u/1>", false), Some(Plan::Browser { url: "https://news.example/u/1".into() }));
        // One-click needs https; a plain http page is only opened.
        assert_eq!(plan("<http://news.example/u/1>", true), Some(Plan::Browser { url: "http://news.example/u/1".into() }));
        assert_eq!(plan("<http://a.example/u>, <https://b.example/u>", false), Some(Plan::Browser { url: "https://b.example/u".into() }));
        assert_eq!(plan("<ftp://x.example/u>, <javascript:alert(1)>", true), None);
        assert_eq!(plan("", true), None);
        // Every way, best first, to fall back on when one fails.
        assert_eq!(
            plans(both, true),
            vec![
                Plan::OneClick { url: https("https://news.example/u/1") },
                Plan::Mail { to: "leave@news.example".into(), subject: "unsubscribe".into(), body: String::new() },
                Plan::Browser { url: "https://news.example/u/1".into() },
            ]
        );
        assert_eq!(plans("<https://news.example/u/1>", true).len(), 2, "one-click, else the same page in the browser");
        assert!(plans("<ftp://x.example/u>", true).is_empty());
        assert!(is_one_click(" list-unsubscribe=one-click "));
        assert!(!is_one_click("List-Unsubscribe=Maybe"));
    }

    #[test]
    fn parses_mailto() {
        assert_eq!(
            parse_mailto("mailto:list%2Bleave@x.example?subject=Remove%20me&body=Please%0D%0Aremove+me&cc=other@x.example"),
            Some(Plan::Mail { to: "list+leave@x.example".into(), subject: "Remove me".into(), body: "Please\r\nremove+me".into() })
        );
        assert_eq!(
            parse_mailto("MAILTO:?to=a@x.example,b@x.example&subject=%0D%0ABcc:%20evil@x.example"),
            Some(Plan::Mail { to: "a@x.example".into(), subject: "Bcc: evil@x.example".into(), body: String::new() })
        );
        assert_eq!(parse_mailto("mailto:not-an-address"), None);
        assert_eq!(parse_mailto("https://x.example"), None);
        let long = format!("mailto:a@x.example?body={}", "a".repeat(10_000));
        let Some(Plan::Mail { body, .. }) = parse_mailto(&long) else { panic!("mail plan") };
        assert_eq!(body.len(), MAX_MAIL_BODY);
    }

    #[test]
    fn list_keys() {
        let from = [Address::new(None, "News@Shop.Example")];
        assert_eq!(list_key(Some("Rust Brasil <Rust-BR.lists.example>"), &from).as_deref(), Some("list:rust-br.lists.example"));
        assert_eq!(list_key(Some("plain.id.example"), &from).as_deref(), Some("list:plain.id.example"));
        // Without a List-Id, the sender's address: two lists on one shared
        // domain stay apart.
        assert_eq!(list_key(None, &from).as_deref(), Some("from:news@shop.example"));
        assert_ne!(list_key(None, &[Address::new(None, "a@gmail.example")]), list_key(None, &[Address::new(None, "b@gmail.example")]));
        assert_eq!(list_key(Some("  "), &[]), None);
        assert_eq!(list_key(None, &[Address::new(None, "@shop.example")]), None);
        let i = info(Some("<https://shop.example/u>"), false, None, &from).unwrap();
        assert_eq!(i.method, UnsubscribeMethod::Browser);
        assert_eq!(i.target, "shop.example");
        assert_eq!(i.url.as_deref(), Some("https://shop.example/u"));
        assert_eq!((i.subject, i.body), (None, None));
        assert_eq!(i.list, "from:news@shop.example");
        // The e-mail's subject and body go to the interface, to be shown.
        let i = info(Some("<mailto:leave@shop.example?subject=Stop&body=Remove%20me>"), false, None, &from).unwrap();
        assert_eq!(i.method, UnsubscribeMethod::Mail);
        assert_eq!(i.target, "leave@shop.example");
        assert_eq!(i.subject.as_deref(), Some("Stop"));
        assert_eq!(i.body.as_deref(), Some("Remove me"));
        assert!(i.alternatives.is_empty());
        // One-click keeps the e-mail and the page as fallbacks.
        let i = info(Some("<mailto:leave@shop.example?subject=Stop>, <https://shop.example/u>"), true, None, &from).unwrap();
        assert_eq!(i.method, UnsubscribeMethod::OneClick);
        assert_eq!(i.alternatives.iter().map(|a| a.method).collect::<Vec<_>>(), [UnsubscribeMethod::Mail, UnsubscribeMethod::Browser]);
        assert_eq!(i.alternatives[0].target, "leave@shop.example");
        assert_eq!(i.alternatives[0].subject.as_deref(), Some("Stop"));
        assert_eq!(i.alternatives[1].url.as_deref(), Some("https://shop.example/u"));
    }

    #[tokio::test]
    async fn resolver_refuses_private_names() {
        let resolve = |allow_private: bool, host: &str| GuardedResolver { allow_private }.resolve(host.parse().unwrap());
        let err = match resolve(false, "localhost").await {
            Ok(addrs) => panic!("localhost resolved to {:?}", addrs.collect::<Vec<_>>()),
            Err(e) => e,
        };
        assert_eq!(find_refusal(err.as_ref()), Some(Refusal::PrivateAddress), "{err}");
        // The loose guard lets tests reach local servers.
        let addrs: Vec<SocketAddr> = resolve(true, "localhost").await.unwrap().collect();
        assert!(addrs.iter().all(|a| a.ip().is_loopback()) && !addrs.is_empty(), "{addrs:?}");
    }

    #[tokio::test]
    async fn client_resolves_through_the_guard() {
        // Plain http allowed, private addresses not: the request skips the
        // pre-check in post_one_click, so only the client's resolver can
        // stop it (as for a redirect, or a DNS answer that changed).
        let guard = Guard { allow_http: true, allow_private: false, accept_invalid_certs: false };
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let err = client(guard).unwrap().post(format!("http://localhost:{port}/u")).body(ONE_CLICK).send().await.unwrap_err();
        assert_eq!(find_refusal(&err), Some(Refusal::PrivateAddress), "{err:?}");
        assert_eq!(http_error(err).kind, ErrorKind::Invalid);
        let accepted = tokio::time::timeout(Duration::from_millis(200), listener.accept()).await;
        assert!(accepted.is_err(), "no connection was made");
    }

    #[test]
    fn public_addresses() {
        for private in [
            "127.0.0.1",
            "10.1.2.3",
            "172.16.0.1",
            "192.168.1.1",
            "169.254.169.254",
            "100.64.0.1",
            "0.0.0.0",
            "255.255.255.255",
            "224.0.0.1",
            "198.18.0.1",
            "::1",
            "::",
            "fe80::1",
            "fd00::1",
            "::ffff:127.0.0.1",
            "::ffff:10.0.0.1",
            "64:ff9b::a00:1",
            "2002:c0a8:101::1",
            "2001:db8::1",
        ] {
            assert!(!is_public_ip(private.parse().unwrap()), "{private} must not be public");
        }
        for public in ["93.184.216.34", "1.1.1.1", "2606:4700::1111", "::ffff:93.184.216.34", "64:ff9b::5db8:d822"] {
            assert!(is_public_ip(public.parse().unwrap()), "{public} is public");
        }
    }

    #[test]
    fn strict_guard_refuses() {
        let g = Guard::STRICT;
        assert_eq!(check_url(&https("http://example.com/u"), g), Err(Refusal::NotHttps));
        assert_eq!(check_url(&https("https://user:pw@example.com/u"), g), Err(Refusal::Credentials));
        assert_eq!(check_url(&https("https://127.0.0.1/u"), g), Err(Refusal::PrivateAddress));
        assert_eq!(check_url(&https("https://[::1]:8443/u"), g), Err(Refusal::PrivateAddress));
        assert_eq!(check_url(&https("https://169.254.169.254/latest"), g), Err(Refusal::PrivateAddress));
        assert_eq!(check_url(&https("https://example.com/u"), g), Ok(()));
    }

    #[tokio::test]
    async fn strict_post_never_reaches_local_servers() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        for url in [format!("http://127.0.0.1:{port}/u"), format!("https://127.0.0.1:{port}/u"), format!("https://localhost:{port}/u")] {
            let err = post_one_click(&https(&url), Guard::STRICT).await.unwrap_err();
            assert_eq!(err.kind, ErrorKind::Invalid, "{url}: {err:?}");
        }
        // Nothing connected.
        let accepted = tokio::time::timeout(Duration::from_millis(200), listener.accept()).await;
        assert!(accepted.is_err(), "no connection was made");
    }

    /// The answer with `Connection: close`, so every request comes on a new
    /// connection the test server accepts.
    fn closing(answer: &str) -> String {
        answer.replacen("\r\n", "\r\nConnection: close\r\n", 1)
    }

    /// One HTTP/1.1 request: the head (lower-cased header names) and the body.
    async fn read_request(stream: &mut tokio::net::TcpStream) -> (String, Vec<(String, String)>, String) {
        let mut buf = Vec::new();
        let mut chunk = [0u8; 4096];
        let head_end = loop {
            let n = stream.read(&mut chunk).await.unwrap();
            assert!(n > 0, "request ended early");
            buf.extend_from_slice(&chunk[..n]);
            if let Some(p) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                break p;
            }
        };
        let head = String::from_utf8_lossy(&buf[..head_end]).to_string();
        let mut lines = head.split("\r\n");
        let request_line = lines.next().unwrap().to_string();
        let headers: Vec<(String, String)> =
            lines.filter_map(|l| l.split_once(':')).map(|(k, v)| (k.trim().to_ascii_lowercase(), v.trim().to_string())).collect();
        let length: usize = headers.iter().find(|(k, _)| k == "content-length").map(|(_, v)| v.parse().unwrap()).unwrap_or(0);
        let mut body = buf[head_end + 4..].to_vec();
        while body.len() < length {
            let n = stream.read(&mut chunk).await.unwrap();
            assert!(n > 0, "body ended early");
            body.extend_from_slice(&chunk[..n]);
        }
        (request_line, headers, String::from_utf8_lossy(&body).to_string())
    }

    #[tokio::test]
    async fn posts_one_click_and_follows_redirects() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let base = format!("http://{}", listener.local_addr().unwrap());
        let server = tokio::spawn(async move {
            let mut seen = Vec::new();
            for answer in [
                "HTTP/1.1 307 Temporary Redirect\r\nLocation: /done\r\nContent-Length: 0\r\n\r\n",
                "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok",
            ] {
                let (mut stream, _) = listener.accept().await.unwrap();
                seen.push(read_request(&mut stream).await);
                stream.write_all(closing(answer).as_bytes()).await.unwrap();
                let _ = stream.shutdown().await;
            }
            seen
        });
        let url = https(&format!("{base}/unsubscribe?u=alice&t=XyZ"));
        post_one_click(&url, Guard::LOCAL_TEST).await.unwrap();
        let seen = server.await.unwrap();
        assert_eq!(seen[0].0, "POST /unsubscribe?u=alice&t=XyZ HTTP/1.1");
        assert_eq!(seen[1].0, "POST /done HTTP/1.1", "307 keeps the POST");
        for (_, headers, body) in &seen {
            let get = |name: &str| headers.iter().find(|(k, _)| k == name).map(|(_, v)| v.as_str());
            assert_eq!(body, "List-Unsubscribe=One-Click");
            assert_eq!(get("content-type"), Some("application/x-www-form-urlencoded"));
            assert!(get("user-agent").is_some_and(|ua| ua.starts_with("LowMail/")));
            for private in ["cookie", "authorization", "referer", "proxy-authorization"] {
                assert_eq!(get(private), None, "{private} must not be sent");
            }
        }
    }

    #[tokio::test]
    async fn refuses_bad_redirects_and_reports_errors() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let base = format!("http://{}", listener.local_addr().unwrap());
        let server = tokio::spawn(async move {
            let answers = [
                "HTTP/1.1 302 Found\r\nLocation: ftp://files.example/x\r\nContent-Length: 0\r\n\r\n".to_string(),
                "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\n\r\n".to_string(),
                "HTTP/1.1 307 Temporary Redirect\r\nLocation: /loop\r\nContent-Length: 0\r\n\r\n".to_string(),
                "HTTP/1.1 307 Temporary Redirect\r\nLocation: /loop\r\nContent-Length: 0\r\n\r\n".to_string(),
                "HTTP/1.1 307 Temporary Redirect\r\nLocation: /loop\r\nContent-Length: 0\r\n\r\n".to_string(),
                "HTTP/1.1 307 Temporary Redirect\r\nLocation: /loop\r\nContent-Length: 0\r\n\r\n".to_string(),
            ];
            for answer in answers {
                let (mut stream, _) = listener.accept().await.unwrap();
                read_request(&mut stream).await;
                stream.write_all(closing(&answer).as_bytes()).await.unwrap();
                let _ = stream.shutdown().await;
            }
        });
        let url = https(&format!("{base}/u"));
        let err = post_one_click(&url, Guard::LOCAL_TEST).await.unwrap_err();
        assert_eq!(err.kind, ErrorKind::Invalid, "redirect to ftp refused: {err:?}");
        let err = post_one_click(&url, Guard::LOCAL_TEST).await.unwrap_err();
        assert_eq!(err.kind, ErrorKind::Server);
        assert_eq!(err.detail.as_deref(), Some("HTTP 500 Internal Server Error"));
        let err = post_one_click(&url, Guard::LOCAL_TEST).await.unwrap_err();
        assert_eq!(err.kind, ErrorKind::Server, "redirect loop stops: {err:?}");
        assert_eq!(err.detail.as_deref(), Some("too many redirects"));
        server.await.unwrap();
    }
}

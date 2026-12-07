//! HTTP for CalDAV and CardDAV: reqwest on rustls with LowMail's roots, no
//! proxy, cookies or referrer, names resolved through the address guard of
//! `unsubscribe.rs`. Only `https:` (plain `http:` and private addresses only
//! where the shell allows them), and requests carrying the password only go
//! to the configured server's own site, also after redirects and for the
//! addresses the server's answers name.

use std::net::IpAddr;
use std::time::Duration;

use reqwest::Url;

use crate::error::{Error, ErrorKind, Result};
use crate::net::CONNECT_TIMEOUT;
use crate::unsubscribe::{GuardedResolver, is_public_ip};

/// One request, the answer read whole.
const REQUEST_TIMEOUT: Duration = Duration::from_secs(60);
/// Largest answer read (a big address book's multiget comes in batches).
const MAX_BODY: usize = 32 * 1024 * 1024;
/// Redirects followed while looking for the server (`.well-known`).
const MAX_REDIRECTS: usize = 5;

/// An answer.
#[derive(Debug, Clone)]
pub struct Reply {
    pub status: u16,
    pub etag: Option<String>,
    pub location: Option<String>,
    pub body: String,
    /// Where the request finally went (after redirects).
    pub url: Url,
}

impl Reply {
    pub fn ok(&self) -> bool {
        (200..300).contains(&self.status)
    }
}

/// Checks a server address: `https:` (or `http:` where private addresses
/// are allowed), no credentials in it, and no private IP literal unless
/// allowed. Names are checked when connecting.
pub fn check_url(url: &Url, allow_private: bool) -> Result<()> {
    match url.scheme() {
        "https" => {}
        "http" if allow_private => {}
        "http" => return Err(Error::invalid("The calendar and contacts server's address must start with https://.")),
        _ => return Err(Error::invalid("Enter the calendar and contacts server's address, like https://mail.example.com/dav/.")),
    }
    if !url.username().is_empty() || url.password().is_some() {
        return Err(Error::invalid("Put no user name or password in the server's address."));
    }
    let host = url.host_str().unwrap_or_default().trim_start_matches('[').trim_end_matches(']');
    if host.is_empty() {
        return Err(Error::invalid("Enter the calendar and contacts server's address, like https://mail.example.com/dav/."));
    }
    if !allow_private
        && let Ok(ip) = host.parse::<IpAddr>()
        && !is_public_ip(ip)
    {
        return Err(Error::invalid("This server only reaches calendar and contacts servers at public addresses."));
    }
    Ok(())
}

/// Parses an address typed in the settings (a missing scheme means `https`).
pub fn parse_url(text: &str, allow_private: bool) -> Result<Url> {
    let text = text.trim();
    let with_scheme = if text.contains("://") { text.to_string() } else { format!("https://{text}") };
    let mut url = Url::parse(&with_scheme)
        .map_err(|_| Error::invalid("Enter the calendar and contacts server's address, like https://mail.example.com/dav/."))?;
    check_url(&url, allow_private)?;
    url.set_fragment(None);
    url.set_query(None);
    Ok(url)
}

fn bare_host(url: &Url) -> String {
    url.host_str().unwrap_or_default().trim_start_matches('[').trim_end_matches(']').to_ascii_lowercase()
}

/// The same site as `base`: the same host, or (for names) the same
/// registrable domain, and never from `https` down to `http`.
pub fn same_site(url: &Url, base: &Url) -> bool {
    if base.scheme() == "https" && url.scheme() != "https" {
        return false;
    }
    let (a, b) = (bare_host(url), bare_host(base));
    if a == b {
        return true;
    }
    if a.parse::<IpAddr>().is_ok() || b.parse::<IpAddr>().is_ok() {
        return false;
    }
    crate::trust::registrable_domain(&a) == crate::trust::registrable_domain(&b)
}

/// `%XX` decoded where it does not change the meaning (letters, digits and
/// the path's safe signs), so two spellings of one address compare equal.
pub fn normalize_path(path: &str) -> String {
    let bytes = path.as_bytes();
    let mut out = String::with_capacity(path.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%'
            && i + 2 < bytes.len()
            && let Some(v) = std::str::from_utf8(&bytes[i + 1..i + 3]).ok().and_then(|h| u8::from_str_radix(h, 16).ok())
            && (v.is_ascii_alphanumeric() || b"-._~!$&'()*+,;=:@".contains(&v))
        {
            out.push(v as char);
            i += 3;
            continue;
        }
        if bytes[i] == b'%' && i + 2 < bytes.len() {
            out.push_str(&path[i..i + 3].to_ascii_uppercase());
            i += 3;
            continue;
        }
        out.push(bytes[i] as char);
        i += 1;
    }
    out
}

/// The connection to one server with the account's credentials.
pub struct Http {
    client: reqwest::Client,
    user: String,
    password: String,
    /// The configured address: requests stay on its site.
    pub base: Url,
    allow_private: bool,
}

impl std::fmt::Debug for Http {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Http").field("base", &self.base.as_str()).field("user", &self.user).finish_non_exhaustive()
    }
}

impl Http {
    pub fn new(base: Url, user: &str, password: &str, allow_private: bool, accept_invalid_certs: bool) -> Result<Http> {
        check_url(&base, allow_private)?;
        let client = reqwest::Client::builder()
            .tls_backend_preconfigured((*crate::net::client_config(accept_invalid_certs)).clone())
            .no_proxy()
            .redirect(reqwest::redirect::Policy::none())
            .referer(false)
            .timeout(REQUEST_TIMEOUT)
            .connect_timeout(CONNECT_TIMEOUT)
            .dns_resolver(GuardedResolver { allow_private })
            .user_agent(concat!("LowMail/", env!("CARGO_PKG_VERSION")))
            .build()
            .map_err(|e| Error::internal("Could not prepare the calendar and contacts connection.").with_detail(e.to_string()))?;
        Ok(Http { client, user: user.to_string(), password: password.to_string(), base, allow_private })
    }

    /// An address named by the server (an `href`), resolved against `from`
    /// and checked: it must stay on the configured site.
    pub fn resolve(&self, from: &Url, href: &str) -> Result<Url> {
        let mut url = from.join(href.trim()).map_err(|_| Error::server("The calendar and contacts server named an invalid address."))?;
        url.set_fragment(None);
        let path = normalize_path(url.path());
        url.set_path(&path);
        self.allowed(&url)?;
        Ok(url)
    }

    fn allowed(&self, url: &Url) -> Result<()> {
        check_url(url, self.allow_private)?;
        if !same_site(url, &self.base) {
            return Err(Error::server(
                "The calendar and contacts server pointed to another site; LowMail does not send your password there.",
            )
            .with_detail(format!("{} is not on the site of {}", bare_host(url), bare_host(&self.base))));
        }
        Ok(())
    }

    /// One request, no redirects followed.
    pub async fn send(&self, method: &str, url: &Url, headers: &[(&str, String)], body: Option<String>) -> Result<Reply> {
        self.allowed(url)?;
        let method = reqwest::Method::from_bytes(method.as_bytes()).map_err(|_| Error::internal("Invalid HTTP method."))?;
        let mut request = self.client.request(method, url.clone()).basic_auth(&self.user, Some(&self.password));
        for (name, value) in headers {
            request = request.header(*name, value);
        }
        if let Some(body) = body {
            request = request.header(
                reqwest::header::CONTENT_TYPE,
                if body.starts_with("BEGIN:VCARD") {
                    "text/vcard; charset=utf-8"
                } else if body.starts_with("BEGIN:VCALENDAR") {
                    "text/calendar; charset=utf-8"
                } else {
                    "application/xml; charset=utf-8"
                },
            );
            request = request.body(body);
        }
        let mut response = request.send().await.map_err(http_error)?;
        let status = response.status().as_u16();
        let header = |name: reqwest::header::HeaderName| response.headers().get(name).and_then(|v| v.to_str().ok()).map(str::to_string);
        let etag = header(reqwest::header::ETAG);
        let location = header(reqwest::header::LOCATION);
        let mut bytes: Vec<u8> = Vec::new();
        while let Some(chunk) = response.chunk().await.map_err(http_error)? {
            if bytes.len() + chunk.len() > MAX_BODY {
                return Err(Error::new(ErrorKind::TooLarge, "The calendar and contacts server sent too much at once."));
            }
            bytes.extend_from_slice(&chunk);
        }
        if status == 401 {
            return Err(Error::invalid("The calendar and contacts server did not accept your user name and password."));
        }
        Ok(Reply { status, etag, location, body: String::from_utf8_lossy(&bytes).into_owned(), url: url.clone() })
    }

    /// A request that follows redirects on the same site (looking for the
    /// server), sending the same method and body again.
    pub async fn send_following(&self, method: &str, url: &Url, headers: &[(&str, String)], body: Option<String>) -> Result<Reply> {
        let mut at = url.clone();
        for _ in 0..=MAX_REDIRECTS {
            let reply = self.send(method, &at, headers, body.clone()).await?;
            if !matches!(reply.status, 301 | 302 | 303 | 307 | 308) {
                return Ok(Reply { url: at, ..reply });
            }
            let Some(location) = reply.location.as_deref() else { return Ok(reply) };
            at = self.resolve(&at, location)?;
        }
        Err(Error::server("The calendar and contacts server redirected too many times."))
    }
}

fn http_error(e: reqwest::Error) -> Error {
    let mut detail = e.to_string();
    let mut source = std::error::Error::source(&e);
    while let Some(s) = source {
        let text = s.to_string();
        if !detail.contains(&text) {
            detail.push_str(": ");
            detail.push_str(&text);
        }
        source = s.source();
    }
    if detail.contains("private, loopback") {
        return Error::invalid("This server only reaches calendar and contacts servers at public addresses.").with_detail(detail);
    }
    if detail.contains("certificate") || detail.contains("UnknownIssuer") || detail.contains("NotValidForName") {
        return Error::new(ErrorKind::Tls, "The calendar and contacts server's certificate is not trusted.").with_detail(detail);
    }
    let message = if e.is_timeout() {
        "The calendar and contacts server did not answer in time."
    } else {
        "Could not reach the calendar and contacts server."
    };
    Error::new(ErrorKind::Network, message).with_detail(detail)
}

/// An error for an answer with an unexpected status.
pub fn status_error(reply: &Reply, what: &str) -> Error {
    let detail = format!("HTTP {} for {what} at {}", reply.status, reply.url.path());
    match reply.status {
        403 => Error::invalid("The calendar and contacts server does not allow this.").with_detail(detail),
        404 | 410 => Error::not_found("The calendar or address book was not found on the server.").with_detail(detail),
        412 => Error::invalid("It changed on the server in the meantime. Sync and try again.").with_detail(detail),
        413 => Error::new(ErrorKind::TooLarge, "The calendar and contacts server refused it as too large.").with_detail(detail),
        400..=499 => Error::server("The calendar and contacts server refused the request.").with_detail(detail),
        _ => Error::new(ErrorKind::Network, "The calendar and contacts server is unavailable. Try again later.").with_detail(detail),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn u(s: &str) -> Url {
        Url::parse(s).unwrap()
    }

    #[test]
    fn urls_follow_the_network_rules() {
        assert!(check_url(&u("https://dav.example.com/"), false).is_ok());
        assert!(check_url(&u("http://dav.example.com/"), false).is_err());
        assert!(check_url(&u("http://127.0.0.1:5232/"), true).is_ok());
        assert!(check_url(&u("https://10.0.0.5/"), false).is_err());
        assert!(check_url(&u("https://user:pw@dav.example.com/"), false).is_err());
        assert!(check_url(&u("ftp://dav.example.com/"), true).is_err());
        assert_eq!(parse_url("mail.example.com/dav", false).unwrap().as_str(), "https://mail.example.com/dav");
    }

    #[test]
    fn requests_stay_on_the_site() {
        let base = u("https://mail.example.com/dav/");
        assert!(same_site(&u("https://mail.example.com/other"), &base));
        assert!(same_site(&u("https://dav.example.com/x"), &base));
        assert!(!same_site(&u("https://evil.example.org/x"), &base));
        assert!(!same_site(&u("http://mail.example.com/x"), &base), "no downgrade");
        assert!(!same_site(&u("http://127.0.0.2/"), &u("http://127.0.0.1/")));
        let http = Http::new(base.clone(), "a", "b", false, false).unwrap();
        assert!(http.resolve(&base, "/dav/principals/a%40b/").is_ok());
        assert!(http.resolve(&base, "https://evil.example.org/dav/").is_err());
    }

    #[test]
    fn paths_compare_after_decoding_safe_signs() {
        assert_eq!(normalize_path("/dav/a%40b.com/c%2fd%7e"), "/dav/a@b.com/c%2Fd~");
        assert_eq!(normalize_path("/plain/%"), "/plain/%");
    }
}

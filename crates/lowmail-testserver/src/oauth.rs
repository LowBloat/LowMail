//! A stub OAuth 2.0 / OpenID Connect authorization server for tests and the
//! demo: OpenID discovery, an authorization endpoint with a sign-in page
//! (pick the account, allow or deny, optionally without the mail scope) and
//! a token endpoint for the authorization-code grant with PKCE S256 and for
//! refresh tokens (rotated on every use). The access tokens it issues are
//! the ones the IMAP, SMTP and ManageSieve servers accept with XOAUTH2 and
//! OAUTHBEARER. Plain HTTP on the loopback address; nothing is secret here.

use std::collections::HashMap;
use std::hash::{BuildHasher, Hasher};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, Instant};

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use parking_lot::Mutex;
use sha2::{Digest as _, Sha256};
use tokio::io::{AsyncBufReadExt, AsyncReadExt, AsyncWriteExt, BufReader};
use tokio::net::{TcpListener, TcpStream};

use crate::store::{Bearer, Store};

/// The scope that lets a token sign in to the mail protocols.
pub const MAIL_SCOPE: &str = "mail";
/// How long an authorization code or a started sign-in stays usable.
const CODE_LIFETIME: Duration = Duration::from_secs(600);
const MAX_REQUEST: usize = 64 * 1024;

/// The stub's client registration.
#[derive(Debug, Clone)]
pub struct OAuthConfig {
    /// Port of the HTTP listener (`0`: any free port).
    pub port: u16,
    pub client_id: String,
    /// Required at the token endpoint when set (a confidential client).
    pub client_secret: Option<String>,
    /// Lifetime of access tokens.
    pub token_lifetime: Duration,
}

impl Default for OAuthConfig {
    fn default() -> Self {
        OAuthConfig { port: 0, client_id: "lowmail-test".into(), client_secret: None, token_lifetime: Duration::from_secs(3600) }
    }
}

#[derive(Clone)]
struct Request {
    redirect_uri: String,
    state: Option<String>,
    challenge: String,
    nonce: Option<String>,
    scope: String,
    created: Instant,
}

struct Code {
    request: Request,
    user: String,
    mail: bool,
}

struct Refresh {
    user: String,
    mail: bool,
    scope: String,
}

#[derive(Default)]
struct State {
    /// Sign-ins shown on the page, by id.
    pending: HashMap<String, Request>,
    codes: HashMap<String, Code>,
    refresh: HashMap<String, Refresh>,
    token_requests: usize,
}

pub(crate) struct Stub {
    config: OAuthConfig,
    issuer: String,
    lifetime: Mutex<Duration>,
    state: Mutex<State>,
    store: Arc<Store>,
}

/// A random hex value (128 bits) from the standard library's per-process
/// random hash keys and a counter: unguessable enough for a test server.
pub(crate) fn random() -> String {
    static COUNTER: AtomicU64 = AtomicU64::new(0);
    let mut out = String::new();
    for _ in 0..2 {
        let mut h = std::collections::hash_map::RandomState::new().build_hasher();
        h.write_u64(COUNTER.fetch_add(1, Ordering::Relaxed));
        h.write_u128(std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_nanos()).unwrap_or(0));
        out.push_str(&format!("{:016x}", h.finish()));
    }
    out
}

/// Decodes `application/x-www-form-urlencoded` text (also a URL query).
pub(crate) fn parse_form(text: &str) -> HashMap<String, String> {
    fn decode(s: &str) -> String {
        let bytes = s.as_bytes();
        let mut out = Vec::with_capacity(bytes.len());
        let mut i = 0;
        while i < bytes.len() {
            match bytes[i] {
                b'+' => out.push(b' '),
                b'%' if i + 2 < bytes.len() => match u8::from_str_radix(std::str::from_utf8(&bytes[i + 1..i + 3]).unwrap_or("zz"), 16) {
                    Ok(b) => {
                        out.push(b);
                        i += 2;
                    }
                    Err(_) => out.push(b'%'),
                },
                b => out.push(b),
            }
            i += 1;
        }
        String::from_utf8_lossy(&out).into_owned()
    }
    text.split('&')
        .filter(|p| !p.is_empty())
        .map(|p| {
            let (k, v) = p.split_once('=').unwrap_or((p, ""));
            (decode(k), decode(v))
        })
        .collect()
}

fn encode(s: &str) -> String {
    let mut out = String::new();
    for b in s.bytes() {
        if b.is_ascii_alphanumeric() || b"-._~".contains(&b) {
            out.push(b as char);
        } else {
            out.push_str(&format!("%{b:02X}"));
        }
    }
    out
}

fn escape_html(s: &str) -> String {
    s.replace('&', "&amp;").replace('<', "&lt;").replace('>', "&gt;").replace('"', "&quot;").replace('\'', "&#39;")
}

/// `uri` with `params` added to its query.
fn with_query(uri: &str, params: &[(&str, &str)]) -> String {
    let query: Vec<String> = params.iter().map(|(k, v)| format!("{k}={}", encode(v))).collect();
    let sep = if uri.contains('?') { '&' } else { '?' };
    format!("{uri}{sep}{}", query.join("&"))
}

struct Response {
    status: u16,
    content_type: &'static str,
    location: Option<String>,
    body: String,
}

impl Response {
    fn json(status: u16, body: String) -> Response {
        Response { status, content_type: "application/json", location: None, body }
    }

    fn html(status: u16, body: String) -> Response {
        Response { status, content_type: "text/html; charset=utf-8", location: None, body }
    }

    fn redirect(location: String) -> Response {
        Response { status: 302, content_type: "text/plain", location: Some(location), body: String::new() }
    }

    fn error(error: &str) -> Response {
        Response::json(400, format!(r#"{{"error":"{error}","error_description":"stub: {error}"}}"#))
    }
}

impl Stub {
    pub(crate) fn new(config: OAuthConfig, issuer: String, store: Arc<Store>) -> Stub {
        let lifetime = config.token_lifetime;
        Stub { config, issuer, lifetime: Mutex::new(lifetime), state: Mutex::new(State::default()), store }
    }

    pub(crate) fn issuer(&self) -> &str {
        &self.issuer
    }

    pub(crate) fn set_lifetime(&self, lifetime: Duration) {
        *self.lifetime.lock() = lifetime;
    }

    pub(crate) fn token_requests(&self) -> usize {
        self.state.lock().token_requests
    }

    /// Forgets every refresh and access token of `user` (consent revoked).
    pub(crate) fn revoke(&self, user: &str) {
        self.state.lock().refresh.retain(|_, r| !r.user.eq_ignore_ascii_case(user));
        self.store.lock().bearer.retain(|_, b| !b.user.eq_ignore_ascii_case(user));
    }

    /// An access token for `user`, as if issued by the token endpoint.
    pub(crate) fn issue_access(&self, user: &str, lifetime: Duration, mail: bool) -> String {
        let token = format!("at-{}", random());
        self.store
            .lock()
            .bearer
            .insert(token.clone(), Bearer { user: user.to_ascii_lowercase(), expires: Instant::now() + lifetime, mail });
        token
    }

    fn discovery(&self) -> Response {
        let i = &self.issuer;
        Response::json(
            200,
            format!(
                r#"{{"issuer":"{i}","authorization_endpoint":"{i}/authorize","token_endpoint":"{i}/token","response_types_supported":["code"],"grant_types_supported":["authorization_code","refresh_token"],"code_challenge_methods_supported":["S256"],"scopes_supported":["openid","email","offline_access","{MAIL_SCOPE}"]}}"#
            ),
        )
    }

    /// Checks an authorization request and keeps it for the page; `Err` is
    /// the page shown instead (no redirect to an unchecked address).
    fn start(&self, q: &HashMap<String, String>) -> Result<(String, Request), Response> {
        let bad = |why: &str| Response::html(400, format!("<!doctype html><p>Invalid request: {}</p>", escape_html(why)));
        if q.get("client_id") != Some(&self.config.client_id) {
            return Err(bad("unknown client"));
        }
        let redirect_uri =
            q.get("redirect_uri").filter(|r| r.starts_with("http://") || r.starts_with("https://")).ok_or_else(|| bad("redirect_uri"))?;
        if q.get("response_type").map(String::as_str) != Some("code") {
            return Err(bad("response_type"));
        }
        if q.get("code_challenge_method").map(String::as_str) != Some("S256") || q.get("code_challenge").is_none_or(|c| c.len() < 43) {
            return Err(bad("PKCE S256 is required"));
        }
        let request = Request {
            redirect_uri: redirect_uri.clone(),
            state: q.get("state").cloned(),
            challenge: q["code_challenge"].clone(),
            nonce: q.get("nonce").cloned(),
            scope: q.get("scope").cloned().unwrap_or_default(),
            created: Instant::now(),
        };
        let id = random();
        let mut state = self.state.lock();
        state.pending.retain(|_, r| r.created.elapsed() < CODE_LIFETIME);
        state.pending.insert(id.clone(), request.clone());
        Ok((id, request))
    }

    fn page(&self, id: &str, hint: &str, error: Option<&str>) -> Response {
        let error = error.map(|e| format!(r#"<p role="alert">{}</p>"#, escape_html(e))).unwrap_or_default();
        Response::html(
            200,
            format!(
                r#"<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Test sign-in</title></head><body>
<h1>LowMail test sign-in</h1>{error}
<form method="post" action="/authorize">
<input type="hidden" name="request" value="{id}">
<label>E-mail <input name="email" value="{hint}"></label>
<label><input type="checkbox" name="mail" value="on" checked> Read and send mail</label>
<button name="decision" value="allow">Allow</button>
<button name="decision" value="deny">Deny</button>
</form></body></html>"#,
                id = escape_html(id),
                hint = escape_html(hint)
            ),
        )
    }

    /// The user's answer on the page: a redirect back with a code or an error.
    fn decide(&self, id: &str, email: &str, allow: bool, mail: bool) -> Response {
        let Some(request) = self.state.lock().pending.remove(id).filter(|r| r.created.elapsed() < CODE_LIFETIME) else {
            return Response::html(400, "<!doctype html><p>This sign-in expired. Start again.</p>".into());
        };
        let state = request.state.clone().unwrap_or_default();
        let with_state = |mut params: Vec<(&str, String)>| {
            if request.state.is_some() {
                params.push(("state", state.clone()));
            }
            let params: Vec<(&str, &str)> = params.iter().map(|(k, v)| (*k, v.as_str())).collect();
            with_query(&request.redirect_uri, &params)
        };
        if !allow {
            return Response::redirect(with_state(vec![("error", "access_denied".into())]));
        }
        let email = email.trim().to_ascii_lowercase();
        if self.store.lock().account(&email).is_none() {
            let new_id = random();
            self.state.lock().pending.insert(new_id.clone(), request.clone());
            return self.page(&new_id, &email, Some("Unknown account."));
        }
        let code = format!("code-{}", random());
        let location = with_state(vec![("code", code.clone())]);
        self.state.lock().codes.insert(code, Code { request, user: email, mail });
        Response::redirect(location)
    }

    /// Approves an authorization request in-process (tests): returns the
    /// redirect the browser would follow.
    pub(crate) fn approve(&self, authorize_url: &str, email: &str, mail: bool) -> Result<String, String> {
        let query = authorize_url.split_once('?').map(|(_, q)| q).unwrap_or("");
        let (id, _) = self.start(&parse_form(query)).map_err(|r| r.body)?;
        let response = self.decide(&id, email, true, mail);
        response.location.ok_or(response.body)
    }

    fn token(&self, form: &HashMap<String, String>) -> Response {
        self.state.lock().token_requests += 1;
        if form.get("client_id") != Some(&self.config.client_id) {
            return Response::json(401, r#"{"error":"invalid_client"}"#.into());
        }
        if let Some(secret) = &self.config.client_secret
            && form.get("client_secret") != Some(secret)
        {
            return Response::json(401, r#"{"error":"invalid_client"}"#.into());
        }
        match form.get("grant_type").map(String::as_str) {
            Some("authorization_code") => {
                let Some(code) = form.get("code").and_then(|c| self.state.lock().codes.remove(c)) else {
                    return Response::error("invalid_grant");
                };
                if code.request.created.elapsed() > CODE_LIFETIME || form.get("redirect_uri") != Some(&code.request.redirect_uri) {
                    return Response::error("invalid_grant");
                }
                let verifier = form.get("code_verifier").cloned().unwrap_or_default();
                if URL_SAFE_NO_PAD.encode(Sha256::digest(verifier.as_bytes())) != code.request.challenge {
                    return Response::error("invalid_grant");
                }
                let id_token =
                    code.request.scope.split(' ').any(|s| s == "openid").then(|| self.id_token(&code.user, code.request.nonce.as_deref()));
                let scope = granted(&code.request.scope, code.mail);
                self.tokens(&code.user, code.mail, &scope, id_token)
            }
            Some("refresh_token") => {
                let Some(old) = form.get("refresh_token").and_then(|t| self.state.lock().refresh.remove(t)) else {
                    return Response::error("invalid_grant");
                };
                self.tokens(&old.user, old.mail, &old.scope.clone(), None)
            }
            _ => Response::error("unsupported_grant_type"),
        }
    }

    fn tokens(&self, user: &str, mail: bool, scope: &str, id_token: Option<String>) -> Response {
        let lifetime = *self.lifetime.lock();
        let access = self.issue_access(user, lifetime, mail);
        let refresh = format!("rt-{}", random());
        self.state.lock().refresh.insert(refresh.clone(), Refresh { user: user.to_string(), mail, scope: scope.to_string() });
        let id_token = id_token.map(|t| format!(r#","id_token":"{t}""#)).unwrap_or_default();
        Response::json(
            200,
            format!(
                r#"{{"access_token":"{access}","token_type":"Bearer","expires_in":{},"refresh_token":"{refresh}","scope":"{scope}"{id_token}}}"#,
                lifetime.as_secs()
            ),
        )
    }

    /// An unsigned ID token (`alg: none`): the client takes it straight
    /// from the token endpoint.
    fn id_token(&self, user: &str, nonce: Option<&str>) -> String {
        let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_secs()).unwrap_or(0);
        let nonce = nonce.map(|n| format!(r#","nonce":"{}""#, n.replace(['"', '\\'], ""))).unwrap_or_default();
        let header = URL_SAFE_NO_PAD.encode(br#"{"alg":"none","typ":"JWT"}"#);
        let claims = format!(
            r#"{{"iss":"{}","aud":"{}","sub":"{user}","email":"{user}","email_verified":true,"iat":{now},"exp":{}{nonce}}}"#,
            self.issuer,
            self.config.client_id,
            now + 3600
        );
        format!("{header}.{}.", URL_SAFE_NO_PAD.encode(claims))
    }

    fn handle(&self, method: &str, target: &str, body: &str) -> Response {
        let (path, query) = target.split_once('?').unwrap_or((target, ""));
        match (method, path) {
            ("GET", "/.well-known/openid-configuration") => self.discovery(),
            ("GET", "/authorize") => {
                let q = parse_form(query);
                match self.start(&q) {
                    Ok((id, _)) => self.page(&id, q.get("login_hint").map(String::as_str).unwrap_or(""), None),
                    Err(page) => page,
                }
            }
            ("POST", "/authorize") => {
                let f = parse_form(body);
                let get = |k: &str| f.get(k).map(String::as_str).unwrap_or("");
                self.decide(get("request"), get("email"), get("decision") == "allow", get("mail") == "on")
            }
            ("POST", "/token") => self.token(&parse_form(body)),
            _ => Response::json(404, r#"{"error":"not_found"}"#.into()),
        }
    }
}

/// The scopes granted: those asked for, without the mail scope when the
/// user unchecked it.
fn granted(asked: &str, mail: bool) -> String {
    asked.split(' ').filter(|s| !s.is_empty() && (mail || *s != MAIL_SCOPE)).collect::<Vec<_>>().join(" ")
}

pub(crate) async fn serve(listener: TcpListener, stub: Arc<Stub>) {
    loop {
        let Ok((stream, _)) = listener.accept().await else { continue };
        let stub = stub.clone();
        tokio::spawn(async move {
            let _ = connection(stream, &stub).await;
        });
    }
}

/// One request per connection (`Connection: close`).
async fn connection(stream: TcpStream, stub: &Stub) -> std::io::Result<()> {
    let mut reader = BufReader::new(stream);
    let mut head = String::new();
    loop {
        let mut line = String::new();
        if reader.read_line(&mut line).await? == 0 {
            return Ok(());
        }
        head.push_str(&line);
        if head.len() > MAX_REQUEST {
            return Ok(());
        }
        if line == "\r\n" || line == "\n" {
            break;
        }
    }
    let mut lines = head.lines();
    let mut first = lines.next().unwrap_or("").split(' ');
    let (method, target) = (first.next().unwrap_or("").to_string(), first.next().unwrap_or("/").to_string());
    let length = lines
        .filter_map(|l| l.split_once(':'))
        .find(|(k, _)| k.trim().eq_ignore_ascii_case("content-length"))
        .and_then(|(_, v)| v.trim().parse::<usize>().ok())
        .unwrap_or(0)
        .min(MAX_REQUEST);
    let mut body = vec![0u8; length];
    reader.read_exact(&mut body).await?;
    let response = stub.handle(&method, &target, &String::from_utf8_lossy(&body));
    let reason = match response.status {
        200 => "OK",
        302 => "Found",
        400 => "Bad Request",
        401 => "Unauthorized",
        _ => "Not Found",
    };
    let location = response.location.map(|l| format!("Location: {l}\r\n")).unwrap_or_default();
    let out = format!(
        "HTTP/1.1 {} {reason}\r\nContent-Type: {}\r\nContent-Length: {}\r\nCache-Control: no-store\r\n{location}Connection: close\r\n\r\n{}",
        response.status,
        response.content_type,
        response.body.len(),
        response.body
    );
    let mut stream = reader.into_inner();
    stream.write_all(out.as_bytes()).await?;
    stream.shutdown().await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn forms() {
        let f = parse_form("a=1&b=x+y&c=%2Fz%3D&d=&e");
        assert_eq!((f["a"].as_str(), f["b"].as_str(), f["c"].as_str(), f["d"].as_str(), f["e"].as_str()), ("1", "x y", "/z=", "", ""));
        assert_eq!(parse_form("bad=%zz%")["bad"], "%zz%");
        assert_eq!(with_query("http://h/cb", &[("code", "a b"), ("state", "s/t")]), "http://h/cb?code=a%20b&state=s%2Ft");
        assert_eq!(with_query("http://h/cb?x=1", &[("code", "c")]), "http://h/cb?x=1&code=c");
        assert_ne!(random(), random());
        assert_eq!(granted("openid mail email", false), "openid email");
    }
}

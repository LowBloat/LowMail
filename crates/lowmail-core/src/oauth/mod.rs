//! OAuth 2.0 sign-in for mail servers that take an access token instead of
//! a password: Gmail, Outlook / Microsoft 365, or a server of your own behind
//! an OpenID provider. The protocols then authenticate with SASL XOAUTH2 or
//! OAUTHBEARER (`sasl`).
//!
//! This module has what both shells share: the providers and their presets,
//! authorization requests (authorization code with PKCE S256, `state` and an
//! OpenID `nonce`), the token endpoint (code exchange and refresh), the
//! address in the ID token, and [`TokenSource`], which keeps an account's
//! access token fresh. The shells run the browser part: the desktop with the
//! system browser and a loopback redirect (RFC 8252), the web server with a
//! redirect to its own public address. Tokens never appear in URLs, cookies,
//! logs or `Debug` output.

pub mod loopback;
pub mod pkce;
pub mod sasl;

use std::fmt;
use std::net::IpAddr;
use std::sync::Arc;
use std::time::{Duration, Instant};

use serde::{Deserialize, Serialize};
use serde_json::Value;
use url::Url;

use crate::error::{Error, ErrorKind, Result};
use crate::model::{AccountConfig, Endpoint, Security};

/// Gmail's IMAP and SMTP scope.
pub const GOOGLE_MAIL_SCOPE: &str = "https://mail.google.com/";
/// Exchange Online's IMAP and SMTP scopes.
pub const MICROSOFT_IMAP_SCOPE: &str = "https://outlook.office.com/IMAP.AccessAsUser.All";
pub const MICROSOFT_SMTP_SCOPE: &str = "https://outlook.office.com/SMTP.Send";

/// How long any request to the provider may take.
const HTTP_TIMEOUT: Duration = Duration::from_secs(20);
/// Largest answer read from the provider.
const MAX_BODY: usize = 256 * 1024;
/// An access token this close to its expiry is refreshed before use.
const REFRESH_MARGIN: Duration = Duration::from_secs(120);
/// Lifetime assumed when the token answer gives none.
const DEFAULT_LIFETIME: u64 = 3600;
/// Clock difference tolerated when checking an ID token's expiry.
const CLOCK_SKEW: i64 = 300;

/// `Error::code` values for OAuth problems, each with its own text in the
/// interface (`error.code.<code>`).
pub mod codes {
    /// The provider refused the refresh token: access was revoked, the
    /// password changed or the grant expired. Sign in again.
    pub const REVOKED: &str = "oauthRevoked";
    /// No token is saved for the account (desktop): sign in again.
    pub const REQUIRED: &str = "oauthRequired";
    /// The token lacks the mail permissions (unchecked at consent).
    pub const SCOPE: &str = "oauthScope";
    /// The mail server refused a fresh token.
    pub const REJECTED: &str = "oauthRejected";
    /// The mail server says IMAP is off for the account.
    pub const IMAP_DISABLED: &str = "oauthImapDisabled";
    /// The user declined at the provider.
    pub const DENIED: &str = "oauthDenied";
    /// The answer did not belong to a sign-in started here (state), or it
    /// took too long.
    pub const STATE: &str = "oauthState";
    /// The provider's token endpoint failed or refused the client.
    pub const FAILED: &str = "oauthFailed";
    /// The ID token carries no usable e-mail address.
    pub const NO_EMAIL: &str = "oauthNoEmail";
    /// The mail server offers neither XOAUTH2 nor OAUTHBEARER.
    pub const UNSUPPORTED: &str = "oauthUnsupported";
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum ProviderKind {
    Google,
    Microsoft,
    /// Any OpenID Connect / OAuth 2.0 provider (Keycloak, Authentik,
    /// Dovecot's own setup…), from its issuer or explicit endpoints.
    Generic,
}

impl ProviderKind {
    pub fn id(self) -> &'static str {
        match self {
            ProviderKind::Google => "google",
            ProviderKind::Microsoft => "microsoft",
            ProviderKind::Generic => "generic",
        }
    }

    pub fn parse(text: &str) -> Option<ProviderKind> {
        match text.trim().to_ascii_lowercase().as_str() {
            "google" | "gmail" => Some(ProviderKind::Google),
            "microsoft" | "outlook" | "office365" | "m365" => Some(ProviderKind::Microsoft),
            "generic" | "oidc" => Some(ProviderKind::Generic),
            _ => None,
        }
    }
}

/// An authorization server and the client registered with it. The client
/// secret (web server clients; Google's installed-app "secret", which is
/// not one) is never serialized and `Debug` hides it.
#[derive(Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Provider {
    pub kind: ProviderKind,
    /// Shown on the button ("Google", "Microsoft", "Company account").
    #[serde(default)]
    pub name: String,
    pub client_id: String,
    #[serde(skip)]
    pub client_secret: Option<String>,
    pub auth_url: String,
    pub token_url: String,
    pub scopes: Vec<String>,
    /// Scopes the token answer must list for mail to work; a consent screen
    /// that let the user uncheck them is caught at sign-in.
    #[serde(default)]
    pub mail_scopes: Vec<String>,
    /// The expected `iss` of ID tokens (generic providers).
    #[serde(default)]
    pub issuer: Option<String>,
    /// Extra parameters of the authorization request.
    #[serde(default)]
    pub auth_params: Vec<(String, String)>,
}

impl fmt::Debug for Provider {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Provider")
            .field("kind", &self.kind)
            .field("name", &self.name)
            .field("client_id", &self.client_id)
            .field("client_secret", &self.client_secret.as_ref().map(|_| "[hidden]"))
            .field("auth_url", &self.auth_url)
            .field("token_url", &self.token_url)
            .field("scopes", &self.scopes)
            .finish()
    }
}

impl Provider {
    /// Google (Gmail and Workspace). Refresh tokens come only with
    /// `access_type=offline`, and again after the first time only with
    /// `prompt=consent`.
    pub fn google(client_id: &str, client_secret: Option<String>) -> Provider {
        Provider {
            kind: ProviderKind::Google,
            name: "Google".into(),
            client_id: client_id.trim().into(),
            client_secret,
            auth_url: "https://accounts.google.com/o/oauth2/v2/auth".into(),
            token_url: "https://oauth2.googleapis.com/token".into(),
            scopes: vec!["openid".into(), "email".into(), GOOGLE_MAIL_SCOPE.into()],
            mail_scopes: vec![GOOGLE_MAIL_SCOPE.into()],
            issuer: None,
            auth_params: vec![("access_type".into(), "offline".into()), ("prompt".into(), "consent".into())],
        }
    }

    /// Microsoft (Outlook.com and Microsoft 365); `tenant` is `common`,
    /// `organizations`, `consumers` or a tenant id or domain.
    pub fn microsoft(client_id: &str, client_secret: Option<String>, tenant: &str) -> Provider {
        let tenant = if tenant.trim().is_empty() { "common" } else { tenant.trim() };
        let base = format!("https://login.microsoftonline.com/{tenant}/oauth2/v2.0");
        Provider {
            kind: ProviderKind::Microsoft,
            name: "Microsoft".into(),
            client_id: client_id.trim().into(),
            client_secret,
            auth_url: format!("{base}/authorize"),
            token_url: format!("{base}/token"),
            scopes: vec![
                "openid".into(),
                "email".into(),
                "offline_access".into(),
                MICROSOFT_IMAP_SCOPE.into(),
                MICROSOFT_SMTP_SCOPE.into(),
            ],
            mail_scopes: vec![MICROSOFT_IMAP_SCOPE.into(), MICROSOFT_SMTP_SCOPE.into()],
            issuer: None,
            auth_params: vec![("prompt".into(), "select_account".into())],
        }
    }

    /// Any provider, from its endpoints. `scopes` empty: `openid email
    /// offline_access`.
    pub fn generic(name: &str, client_id: &str, client_secret: Option<String>, endpoints: Discovered, scopes: Vec<String>) -> Provider {
        let scopes = if scopes.is_empty() { vec!["openid".into(), "email".into(), "offline_access".into()] } else { scopes };
        Provider {
            kind: ProviderKind::Generic,
            name: if name.trim().is_empty() { "OpenID".into() } else { name.trim().into() },
            client_id: client_id.trim().into(),
            client_secret,
            auth_url: endpoints.auth_url,
            token_url: endpoints.token_url,
            scopes,
            mail_scopes: Vec::new(),
            issuer: endpoints.issuer,
            auth_params: Vec::new(),
        }
    }

    /// Checks the endpoints (https, or http on this machine only).
    pub fn validate(&self) -> Result<()> {
        if self.client_id.trim().is_empty() {
            return Err(Error::invalid("The OAuth client id is missing."));
        }
        check_endpoint(&self.auth_url)?;
        check_endpoint(&self.token_url)?;
        Ok(())
    }

    fn wants_openid(&self) -> bool {
        self.scopes.iter().any(|s| s == "openid")
    }
}

/// The mail servers of a provider's accounts, for `email`.
pub fn mail_servers(kind: ProviderKind, email: &str) -> Option<AccountConfig> {
    let tls = |host: &str, port: u16, security: Security| Endpoint { host: host.into(), port, security, accept_invalid_certs: false };
    let (imap, smtp) = match kind {
        ProviderKind::Google => (tls("imap.gmail.com", 993, Security::Tls), tls("smtp.gmail.com", 465, Security::Tls)),
        ProviderKind::Microsoft => (tls("outlook.office365.com", 993, Security::Tls), tls("smtp.office365.com", 587, Security::StartTls)),
        ProviderKind::Generic => return None,
    };
    let email = email.trim().to_ascii_lowercase();
    Some(AccountConfig {
        id: String::new(),
        label: String::new(),
        name: String::new(),
        email: email.clone(),
        username: email,
        imap,
        smtp,
        // Neither offers ManageSieve.
        sieve: None,
        smtp_auth: true,
    })
}

/// A provider's endpoints, from OpenID discovery or typed in.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Discovered {
    pub auth_url: String,
    pub token_url: String,
    #[serde(default)]
    pub issuer: Option<String>,
}

/// Reads `<issuer>/.well-known/openid-configuration` (OpenID Connect
/// Discovery 1.0). The answer must name the same issuer.
pub async fn discover(issuer: &str) -> Result<Discovered> {
    let issuer = issuer.trim().trim_end_matches('/');
    let url = check_endpoint(&format!("{issuer}/.well-known/openid-configuration"))?;
    let response = http()?.get(url).header(reqwest::header::ACCEPT, "application/json").send().await.map_err(http_error)?;
    let status = response.status();
    let body = read_body(response).await?;
    if !status.is_success() {
        return Err(
            Error::new(ErrorKind::NotFound, "The OpenID provider's configuration was not found.").with_detail(format!("HTTP {status}"))
        );
    }
    let doc: Value = serde_json::from_slice(&body)
        .map_err(|e| Error::server("The OpenID configuration is not valid JSON.").with_detail(e.to_string()))?;
    let field = |name: &str| doc.get(name).and_then(Value::as_str).map(str::to_string);
    let named = field("issuer").unwrap_or_default();
    if named.trim_end_matches('/') != issuer {
        return Err(Error::server("The OpenID configuration belongs to another issuer.").with_detail(named));
    }
    let auth_url = field("authorization_endpoint").ok_or_else(|| Error::server("The provider has no authorization endpoint."))?;
    let token_url = field("token_endpoint").ok_or_else(|| Error::server("The provider has no token endpoint."))?;
    check_endpoint(&auth_url)?;
    check_endpoint(&token_url)?;
    Ok(Discovered { auth_url, token_url, issuer: Some(named) })
}

/// A provider address: `https:`, or `http:` to this machine (a provider run
/// for development or tests), never with credentials in it.
pub fn check_endpoint(text: &str) -> Result<Url> {
    let url = Url::parse(text.trim()).map_err(|_| Error::invalid("Invalid OAuth provider address.").with_detail(text.to_string()))?;
    let host = url.host_str().unwrap_or_default().trim_start_matches('[').trim_end_matches(']').to_ascii_lowercase();
    let loopback = host == "localhost" || host.parse::<IpAddr>().is_ok_and(|ip| ip.is_loopback());
    match url.scheme() {
        "https" => {}
        "http" if loopback => {}
        _ => return Err(Error::invalid("OAuth provider addresses must start with https://.").with_detail(text.to_string())),
    }
    if host.is_empty() || !url.username().is_empty() || url.password().is_some() {
        return Err(Error::invalid("Invalid OAuth provider address.").with_detail(text.to_string()));
    }
    Ok(url)
}

/// One authorization request: the URL to open in the browser and what the
/// answer is checked against. The secrets stay with whoever started it
/// (the desktop's sign-in task, the web server's pre-session).
#[derive(Clone)]
pub struct AuthRequest {
    pub url: String,
    pub state: String,
    pub nonce: String,
    pub verifier: String,
    pub redirect_uri: String,
}

impl fmt::Debug for AuthRequest {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("AuthRequest").field("redirect_uri", &self.redirect_uri).finish_non_exhaustive()
    }
}

impl AuthRequest {
    pub fn new(provider: &Provider, redirect_uri: &str, login_hint: Option<&str>) -> Result<AuthRequest> {
        provider.validate()?;
        let mut url = check_endpoint(&provider.auth_url)?;
        let state = pkce::random_token(32);
        let nonce = pkce::random_token(24);
        let verifier = pkce::verifier();
        {
            let mut q = url.query_pairs_mut();
            q.append_pair("response_type", "code")
                .append_pair("client_id", &provider.client_id)
                .append_pair("redirect_uri", redirect_uri)
                .append_pair("scope", &provider.scopes.join(" "))
                .append_pair("state", &state)
                .append_pair("code_challenge", &pkce::challenge(&verifier))
                .append_pair("code_challenge_method", "S256");
            if provider.wants_openid() {
                q.append_pair("nonce", &nonce);
            }
            if let Some(hint) = login_hint.map(str::trim).filter(|h| !h.is_empty()) {
                q.append_pair("login_hint", hint);
            }
            for (k, v) in &provider.auth_params {
                q.append_pair(k, v);
            }
        }
        Ok(AuthRequest { url: url.into(), state, nonce, verifier, redirect_uri: redirect_uri.to_string() })
    }

    /// Checks the `state` the browser brought back.
    pub fn check_state(&self, state: Option<&str>) -> Result<()> {
        match state {
            Some(s) if pkce::same(s, &self.state) => Ok(()),
            _ => {
                Err(Error::new(ErrorKind::Auth, "The sign-in answer does not match the sign-in that was started.").with_code(codes::STATE))
            }
        }
    }
}

/// The error a provider sent back to the redirect URI instead of a code.
pub fn authorization_error(error: &str, description: Option<&str>) -> Error {
    let detail = description.map(|d| format!("{error}: {d}")).unwrap_or_else(|| error.to_string());
    let detail: String = detail.chars().filter(|c| !c.is_control()).take(300).collect();
    if error == "access_denied" || error == "consent_required" || error == "interaction_required" {
        Error::new(ErrorKind::Auth, "Access was not allowed at the provider.").with_code(codes::DENIED).with_detail(detail)
    } else {
        Error::new(ErrorKind::Auth, "The provider refused the sign-in.").with_code(codes::FAILED).with_detail(detail)
    }
}

/// A token endpoint answer. `Debug` shows no token.
#[derive(Clone, Default)]
pub struct Grant {
    pub access_token: String,
    pub refresh_token: Option<String>,
    /// Seconds.
    pub expires_in: u64,
    pub id_token: Option<String>,
    /// Granted scopes, when the provider says.
    pub scope: Option<String>,
}

impl fmt::Debug for Grant {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Grant")
            .field("refresh_token", &self.refresh_token.as_ref().map(|_| "[hidden]"))
            .field("expires_in", &self.expires_in)
            .field("scope", &self.scope)
            .finish_non_exhaustive()
    }
}

impl Grant {
    /// Fails when the provider says it granted fewer scopes than mail needs.
    pub fn check_scopes(&self, provider: &Provider) -> Result<()> {
        let Some(granted) = &self.scope else { return Ok(()) };
        let granted: Vec<String> = granted.split_whitespace().map(str::to_ascii_lowercase).collect();
        let missing: Vec<&String> = provider.mail_scopes.iter().filter(|s| !granted.contains(&s.to_ascii_lowercase())).collect();
        if missing.is_empty() {
            Ok(())
        } else {
            Err(Error::new(ErrorKind::Auth, "Permission to read and send mail was not granted.")
                .with_code(codes::SCOPE)
                .with_detail(missing.iter().map(|s| s.as_str()).collect::<Vec<_>>().join(" ")))
        }
    }

    fn parse(body: &[u8]) -> Result<Grant> {
        let v: Value = serde_json::from_slice(body).map_err(|e| {
            Error::server("The provider's token answer is not valid JSON.").with_code(codes::FAILED).with_detail(e.to_string())
        })?;
        let text = |name: &str| v.get(name).and_then(Value::as_str).map(str::to_string).filter(|s| !s.is_empty());
        let access_token =
            text("access_token").ok_or_else(|| Error::server("The provider sent no access token.").with_code(codes::FAILED))?;
        if let Some(kind) = text("token_type")
            && !kind.eq_ignore_ascii_case("bearer")
        {
            return Err(Error::server("The provider sent a token of an unknown type.").with_code(codes::FAILED).with_detail(kind));
        }
        let expires_in = match v.get("expires_in") {
            Some(Value::Number(n)) => n.as_u64(),
            Some(Value::String(s)) => s.parse().ok(),
            _ => None,
        }
        .unwrap_or(DEFAULT_LIFETIME);
        Ok(Grant { access_token, refresh_token: text("refresh_token"), expires_in, id_token: text("id_token"), scope: text("scope") })
    }
}

/// Exchanges an authorization code (with its PKCE verifier) for tokens.
pub async fn exchange_code(provider: &Provider, request: &AuthRequest, code: &str) -> Result<Grant> {
    token_request(
        provider,
        &[
            ("grant_type", "authorization_code"),
            ("code", code),
            ("redirect_uri", &request.redirect_uri),
            ("code_verifier", &request.verifier),
        ],
        false,
    )
    .await
}

/// A new access token for a refresh token.
pub async fn refresh(provider: &Provider, refresh_token: &str) -> Result<Grant> {
    token_request(provider, &[("grant_type", "refresh_token"), ("refresh_token", refresh_token)], true).await
}

async fn token_request(provider: &Provider, params: &[(&str, &str)], refreshing: bool) -> Result<Grant> {
    let url = check_endpoint(&provider.token_url)?;
    // Built before any await: the serializer is not `Send`.
    let body = {
        let mut form = url::form_urlencoded::Serializer::new(String::new());
        for (k, v) in params {
            form.append_pair(k, v);
        }
        form.append_pair("client_id", &provider.client_id);
        if let Some(secret) = provider.client_secret.as_deref().filter(|s| !s.is_empty()) {
            form.append_pair("client_secret", secret);
        }
        form.finish()
    };
    let response = http()?
        .post(url)
        .header(reqwest::header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .header(reqwest::header::ACCEPT, "application/json")
        .body(body)
        .send()
        .await
        .map_err(http_error)?;
    let status = response.status();
    let body = read_body(response).await?;
    if status.is_success() {
        return Grant::parse(&body);
    }
    let v: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
    let error = v.get("error").and_then(Value::as_str).unwrap_or("").to_string();
    let description: String =
        v.get("error_description").and_then(Value::as_str).unwrap_or("").chars().filter(|c| !c.is_control()).take(300).collect();
    let detail = if error.is_empty() { format!("HTTP {status}") } else { format!("{error}: {description}") };
    Err(match error.as_str() {
        "invalid_grant" if refreshing => {
            Error::new(ErrorKind::Auth, "The sign-in expired or access was revoked. Sign in again.").with_code(codes::REVOKED)
        }
        "invalid_grant" => Error::new(ErrorKind::Auth, "The sign-in code was refused. Try again.").with_code(codes::STATE),
        "invalid_scope" => Error::new(ErrorKind::Auth, "The provider refused the mail permissions.").with_code(codes::SCOPE),
        _ if status.is_server_error() => Error::new(ErrorKind::Network, "The sign-in provider is not answering properly."),
        _ => Error::new(ErrorKind::Auth, "The sign-in provider refused LowMail.").with_code(codes::FAILED),
    }
    .with_detail(detail))
}

/// The HTTP client for the provider: LowMail's TLS roots, no proxy, no
/// redirects, no cookies, a time limit.
fn http() -> Result<reqwest::Client> {
    reqwest::Client::builder()
        .tls_backend_preconfigured((*crate::net::client_config(false)).clone())
        .no_proxy()
        .redirect(reqwest::redirect::Policy::none())
        .timeout(HTTP_TIMEOUT)
        .connect_timeout(Duration::from_secs(10))
        .build()
        .map_err(|e| Error::internal("The HTTP client could not start.").with_detail(e.to_string()))
}

fn http_error(e: reqwest::Error) -> Error {
    let message = if e.is_timeout() { "The sign-in provider did not answer in time." } else { "Could not reach the sign-in provider." };
    // reqwest's text has the URL, which never carries a token here.
    Error::new(ErrorKind::Network, message).with_detail(e.to_string())
}

async fn read_body(mut response: reqwest::Response) -> Result<Vec<u8>> {
    let mut out = Vec::new();
    while let Some(chunk) = response.chunk().await.map_err(http_error)? {
        if out.len() + chunk.len() > MAX_BODY {
            return Err(Error::server("The sign-in provider's answer is too large.").with_code(codes::FAILED));
        }
        out.extend_from_slice(&chunk);
    }
    Ok(out)
}

/// Who signed in, from the ID token.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SignedIn {
    pub email: String,
    pub name: Option<String>,
}

/// Reads the address from an ID token that came straight from the token
/// endpoint over TLS, which vouches for its origin (OpenID Connect Core
/// 3.1.3.7), so the signature is not checked; the audience, expiry, nonce
/// and issuer are. Signing in to the mail server with the access token is
/// the real check: the server refuses a token for another mailbox.
pub fn signed_in(provider: &Provider, id_token: &str, nonce: Option<&str>) -> Result<SignedIn> {
    use base64::Engine as _;
    let bad = |why: &str| {
        Error::new(ErrorKind::Auth, "The provider's ID token is not valid.").with_code(codes::FAILED).with_detail(why.to_string())
    };
    let payload = id_token.split('.').nth(1).ok_or_else(|| bad("not a JWT"))?;
    let bytes = base64::engine::general_purpose::URL_SAFE_NO_PAD.decode(payload.trim_end_matches('=')).map_err(|_| bad("payload"))?;
    let claims: Value = serde_json::from_slice(&bytes).map_err(|_| bad("payload JSON"))?;
    let text = |name: &str| claims.get(name).and_then(Value::as_str).map(str::to_string);
    let audience_ok = match claims.get("aud") {
        Some(Value::String(a)) => *a == provider.client_id,
        Some(Value::Array(list)) => list.iter().any(|a| a.as_str() == Some(provider.client_id.as_str())),
        _ => false,
    };
    if !audience_ok {
        return Err(bad("audience"));
    }
    let now = chrono::Utc::now().timestamp();
    if claims.get("exp").and_then(Value::as_i64).is_none_or(|exp| exp + CLOCK_SKEW < now) {
        return Err(bad("expired"));
    }
    if let Some(expected) = nonce
        && provider.wants_openid()
        && !text("nonce").is_some_and(|n| pkce::same(&n, expected))
    {
        return Err(bad("nonce"));
    }
    let issuer = text("iss").unwrap_or_default();
    let issuer_ok = match provider.kind {
        ProviderKind::Google => issuer == "https://accounts.google.com" || issuer == "accounts.google.com",
        ProviderKind::Microsoft => issuer.starts_with("https://login.microsoftonline.com/") && issuer.ends_with("/v2.0"),
        ProviderKind::Generic => provider.issuer.as_deref().is_none_or(|want| want.trim_end_matches('/') == issuer.trim_end_matches('/')),
    };
    if !issuer_ok {
        return Err(bad("issuer"));
    }
    if claims.get("email_verified").is_some_and(|v| v == &Value::Bool(false) || v == "false") {
        return Err(Error::new(ErrorKind::Auth, "The provider has not verified this e-mail address.").with_code(codes::NO_EMAIL));
    }
    let mut email = text("email");
    if email.is_none() && provider.kind == ProviderKind::Microsoft {
        // Work accounts without a mailbox address in `email`.
        email = text("preferred_username").or_else(|| text("upn"));
    }
    let email = email.map(|e| e.trim().to_ascii_lowercase()).filter(|e| crate::compose::validate_address(e).is_ok()).ok_or_else(|| {
        Error::new(ErrorKind::Auth, "The provider did not say which e-mail address signed in.").with_code(codes::NO_EMAIL)
    })?;
    Ok(SignedIn { email, name: text("name").filter(|n| !n.trim().is_empty()) })
}

/// Called with a new refresh token when the provider replaces the old one
/// (the desktop saves it in the credential store).
pub type OnRotate = Arc<dyn Fn(&str) + Send + Sync>;

struct Access {
    token: String,
    expires: Instant,
}

/// An account's tokens: the refresh token, and the current access token,
/// refreshed before it expires and when a server refuses it. One refresh
/// runs at a time; callers meanwhile wait for its result.
pub struct TokenSource {
    provider: Provider,
    refresh_token: parking_lot::Mutex<String>,
    access: tokio::sync::Mutex<Option<Access>>,
    on_rotate: Option<OnRotate>,
}

impl fmt::Debug for TokenSource {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("TokenSource").field("provider", &self.provider).finish_non_exhaustive()
    }
}

impl TokenSource {
    /// `refresh_token` may be empty (a provider that gives none): the
    /// access token then lasts as long as it lasts.
    pub fn new(provider: Provider, refresh_token: String, initial: Option<&Grant>) -> TokenSource {
        let access = initial.map(|g| Access { token: g.access_token.clone(), expires: Instant::now() + Duration::from_secs(g.expires_in) });
        TokenSource {
            provider,
            refresh_token: parking_lot::Mutex::new(refresh_token),
            access: tokio::sync::Mutex::new(access),
            on_rotate: None,
        }
    }

    pub fn on_rotate(mut self, f: OnRotate) -> TokenSource {
        self.on_rotate = Some(f);
        self
    }

    pub fn provider(&self) -> &Provider {
        &self.provider
    }

    /// A valid access token, refreshed first when it expires soon.
    pub async fn access_token(&self) -> Result<String> {
        let mut access = self.access.lock().await;
        if let Some(a) = access.as_ref()
            && a.expires > Instant::now() + REFRESH_MARGIN
        {
            return Ok(a.token.clone());
        }
        let refresh_token = self.refresh_token.lock().clone();
        if refresh_token.is_empty() {
            return Err(Error::new(ErrorKind::Auth, "The sign-in expired. Sign in again.").with_code(codes::REVOKED));
        }
        let grant = refresh(&self.provider, &refresh_token).await?;
        if let Some(new) = grant.refresh_token.as_ref().filter(|t| **t != refresh_token) {
            *self.refresh_token.lock() = new.clone();
            if let Some(f) = &self.on_rotate {
                f(new);
            }
        }
        let token = grant.access_token.clone();
        *access = Some(Access { token: grant.access_token, expires: Instant::now() + Duration::from_secs(grant.expires_in) });
        Ok(token)
    }

    /// Forgets `token` (a server refused it), so the next call refreshes.
    /// A token already replaced by another caller is left alone.
    pub async fn invalidate(&self, token: &str) {
        let mut access = self.access.lock().await;
        if access.as_ref().is_some_and(|a| a.token == token) {
            *access = None;
        }
    }
}

/// How an account signs in to its servers.
#[derive(Clone)]
pub enum Credentials {
    Password(String),
    OAuth(Arc<TokenSource>),
}

impl fmt::Debug for Credentials {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Credentials::Password(_) => f.write_str("Password([hidden])"),
            Credentials::OAuth(s) => f.debug_tuple("OAuth").field(&s.provider().kind).finish(),
        }
    }
}

impl From<String> for Credentials {
    fn from(password: String) -> Self {
        Credentials::Password(password)
    }
}

impl From<&str> for Credentials {
    fn from(password: &str) -> Self {
        Credentials::Password(password.to_string())
    }
}

impl From<Arc<TokenSource>> for Credentials {
    fn from(source: Arc<TokenSource>) -> Self {
        Credentials::OAuth(source)
    }
}

/// What one sign-in attempt sends.
pub(crate) enum Secret {
    Password(String),
    Bearer(String),
}

impl Credentials {
    /// The password; empty for OAuth accounts.
    pub fn password(&self) -> &str {
        match self {
            Credentials::Password(p) => p,
            Credentials::OAuth(_) => "",
        }
    }

    pub fn oauth(&self) -> Option<&Arc<TokenSource>> {
        match self {
            Credentials::OAuth(s) => Some(s),
            Credentials::Password(_) => None,
        }
    }

    pub(crate) async fn secret(&self) -> Result<Secret> {
        Ok(match self {
            Credentials::Password(p) => Secret::Password(p.clone()),
            Credentials::OAuth(s) => Secret::Bearer(s.access_token().await?),
        })
    }

    /// After `err` from signing in with the access token `used`: whether one
    /// more attempt with a new token is worth it (the server refused the
    /// token, which may have been revoked or may have expired early).
    async fn retry(&self, err: &Error, used: Option<&str>) -> bool {
        match (self, used) {
            (Credentials::OAuth(source), Some(token)) if err.code.as_deref() == Some(codes::REJECTED) => {
                source.invalidate(token).await;
                true
            }
            _ => false,
        }
    }

    /// Signs in with these credentials through `attempt`, once more with a
    /// new access token when the server refused the first.
    pub(crate) async fn sign_in<T, F, Fut>(&self, mut attempt: F) -> Result<T>
    where
        F: FnMut(Secret) -> Fut,
        Fut: std::future::Future<Output = Result<T>>,
    {
        let first = self.secret().await?;
        let token = match &first {
            Secret::Bearer(t) => Some(t.clone()),
            Secret::Password(_) => None,
        };
        match attempt(first).await {
            Err(e) if self.retry(&e, token.as_deref()).await => attempt(self.secret().await?).await,
            other => other,
        }
    }
}

/// The error for a mail server (`what`: "mail server", "outgoing server")
/// that refused a token: `challenge` is the JSON error it sent, `text` its
/// final answer.
pub(crate) fn refused(what: &str, challenge: Option<&sasl::SaslError>, text: &str) -> Error {
    let lower = text.to_ascii_lowercase();
    let detail: String = text.chars().filter(|c| !c.is_control()).take(300).collect();
    if lower.contains("not enabled for imap") || lower.contains("imap is disabled") || lower.contains("imap access is disabled") {
        return Error::new(ErrorKind::Auth, "IMAP is turned off for this account.").with_code(codes::IMAP_DISABLED).with_detail(detail);
    }
    if challenge.is_some_and(sasl::SaslError::is_scope) {
        return Error::new(ErrorKind::Auth, format!("The {what} says the sign-in lacks the mail permissions."))
            .with_code(codes::SCOPE)
            .with_detail(detail);
    }
    Error::new(ErrorKind::Auth, format!("The {what} refused the sign-in token.")).with_code(codes::REJECTED).with_detail(detail)
}

#[cfg(test)]
mod tests;

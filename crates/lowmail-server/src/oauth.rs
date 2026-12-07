//! "Sign in with Google / Microsoft / your provider" for the webmail.
//!
//! The administrator turns providers on with `LOWMAIL_OAUTH` and their
//! client registrations (`LOWMAIL_OAUTH_<PROVIDER>_CLIENT_ID`, `…_SECRET`,
//! see `from_env`); the redirect URI is `<LOWMAIL_PUBLIC_URL>/api/oauth/callback`.
//!
//! `GET /api/oauth/start?provider=<id>` opens a pre-session: a random id in
//! a short-lived `lowmail_oauth` cookie (HttpOnly, SameSite=Lax so it comes
//! back with the provider's redirect, ten minutes) that names the request's
//! `state`, PKCE verifier and nonce kept here in memory, and sends the
//! browser to the provider. `GET /api/oauth/callback` takes the pre-session
//! (once), checks the state, exchanges the code with the verifier, reads the
//! address from the ID token and signs in to the mail server with the access
//! token, exactly like a password sign-in: the session cookie, CSRF rule and
//! idle timeout are the same. The refresh token lives only in that
//! session's memory, like the password; nothing of it reaches a cookie, a
//! URL or the logs. Errors come back to the page as `#oauth-error=<code>`.

use std::collections::HashMap;
use std::time::{Duration, Instant};

use anyhow::{Context, bail};
use lowmail_core::oauth::{self, AuthRequest, Discovered, Provider, ProviderKind, codes};
use parking_lot::Mutex;
use serde::Serialize;

pub const COOKIE: &str = "lowmail_oauth";
/// How long a started sign-in may take at the provider.
pub const FLOW_TTL: Duration = Duration::from_secs(600);
/// Started sign-ins kept at once (the oldest go first).
const MAX_FLOWS: usize = 10_000;
/// The address is not allowed on this server (`LOWMAIL_ALLOWED_DOMAINS`).
pub const DOMAIN: &str = "oauthDomain";

/// One provider offered on the sign-in page.
pub struct WebProvider {
    pub id: &'static str,
    pub name: String,
    kind: ProviderKind,
    /// Endpoints still to be read from the issuer (generic providers),
    /// once, on first use.
    issuer: Option<String>,
    base: Provider,
    resolved: tokio::sync::OnceCell<Provider>,
}

impl WebProvider {
    pub fn kind(&self) -> ProviderKind {
        self.kind
    }

    /// The provider with its endpoints (OpenID discovery the first time).
    pub async fn provider(&self) -> lowmail_core::Result<Provider> {
        self.resolved
            .get_or_try_init(|| async {
                let mut p = self.base.clone();
                if let Some(issuer) = &self.issuer {
                    let found = oauth::discover(issuer).await?;
                    p.auth_url = found.auth_url;
                    p.token_url = found.token_url;
                    p.issuer = found.issuer;
                }
                p.validate()?;
                Ok(p)
            })
            .await
            .cloned()
    }
}

#[derive(Serialize)]
pub struct ProviderInfo {
    pub id: &'static str,
    pub name: String,
}

struct Flow {
    provider: &'static str,
    request: AuthRequest,
    started: Instant,
}

/// The providers and the sign-ins in progress.
pub struct WebOAuth {
    /// Without a trailing slash.
    pub public_url: String,
    pub providers: Vec<WebProvider>,
    flows: Mutex<HashMap<String, Flow>>,
}

fn env(name: &str) -> Option<String> {
    std::env::var(format!("LOWMAIL_{name}")).ok().map(|v| v.trim().to_string()).filter(|v| !v.is_empty())
}

impl WebOAuth {
    /// Reads `LOWMAIL_OAUTH` (`google`, `microsoft`, `generic`, comma
    /// separated) and each listed provider's settings; `None` when unset.
    pub fn from_env() -> anyhow::Result<Option<WebOAuth>> {
        let Some(list) = env("OAUTH") else { return Ok(None) };
        let public_url = env("PUBLIC_URL").context("LOWMAIL_PUBLIC_URL is needed with LOWMAIL_OAUTH (the address users open)")?;
        let mut providers = Vec::new();
        for name in list.split(',').map(str::trim).filter(|n| !n.is_empty()) {
            let kind = ProviderKind::parse(name)
                .with_context(|| format!("LOWMAIL_OAUTH: unknown provider {name} (google, microsoft, generic)"))?;
            let key = kind.id().to_ascii_uppercase();
            let client_id = env(&format!("OAUTH_{key}_CLIENT_ID")).with_context(|| format!("LOWMAIL_OAUTH_{key}_CLIENT_ID is missing"))?;
            let secret = env(&format!("OAUTH_{key}_CLIENT_SECRET"));
            let name = env(&format!("OAUTH_{key}_NAME"));
            let scopes = |default: Vec<String>| {
                env(&format!("OAUTH_{key}_SCOPES")).map(|s| s.split_whitespace().map(str::to_string).collect()).unwrap_or(default)
            };
            let provider = match kind {
                ProviderKind::Google => {
                    let p = Provider::google(&client_id, secret);
                    WebProvider::new(kind, name, Provider { scopes: scopes(p.scopes.clone()), ..p }, None)
                }
                ProviderKind::Microsoft => {
                    let p = Provider::microsoft(&client_id, secret, &env("OAUTH_MICROSOFT_TENANT").unwrap_or_default());
                    WebProvider::new(kind, name, Provider { scopes: scopes(p.scopes.clone()), ..p }, None)
                }
                ProviderKind::Generic => {
                    let issuer = env("OAUTH_GENERIC_ISSUER");
                    let explicit = Discovered {
                        auth_url: env("OAUTH_GENERIC_AUTH_URL").unwrap_or_default(),
                        token_url: env("OAUTH_GENERIC_TOKEN_URL").unwrap_or_default(),
                        issuer: issuer.clone(),
                    };
                    let discover = explicit.auth_url.is_empty() || explicit.token_url.is_empty();
                    if discover && issuer.is_none() {
                        bail!(
                            "LOWMAIL_OAUTH_GENERIC_ISSUER, or LOWMAIL_OAUTH_GENERIC_AUTH_URL and _TOKEN_URL, are needed for the generic provider"
                        );
                    }
                    let mut p = Provider::generic(name.as_deref().unwrap_or(""), &client_id, secret, explicit, scopes(Vec::new()));
                    p.mail_scopes =
                        env("OAUTH_GENERIC_MAIL_SCOPES").map(|s| s.split_whitespace().map(str::to_string).collect()).unwrap_or_default();
                    let name = Some(p.name.clone());
                    WebProvider::new(kind, name, p, if discover { issuer } else { None })
                }
            };
            if providers.iter().any(|p: &WebProvider| p.id == provider.id) {
                bail!("LOWMAIL_OAUTH lists {} twice", provider.id);
            }
            providers.push(provider);
        }
        Ok(Some(WebOAuth::new(&public_url, providers)?))
    }

    pub fn new(public_url: &str, providers: Vec<WebProvider>) -> anyhow::Result<WebOAuth> {
        let url = oauth::check_endpoint(public_url).map_err(|e| anyhow::anyhow!("LOWMAIL_PUBLIC_URL: {}", e.message))?;
        for p in &providers {
            if p.issuer.is_none() {
                p.base.validate().map_err(|e| anyhow::anyhow!("OAuth provider {}: {}", p.id, e.message))?;
            }
        }
        Ok(WebOAuth { public_url: url.as_str().trim_end_matches('/').to_string(), providers, flows: Mutex::new(HashMap::new()) })
    }

    pub fn redirect_uri(&self) -> String {
        format!("{}/api/oauth/callback", self.public_url)
    }

    /// The page to go back to, with an error code for the sign-in page.
    pub fn back(&self, error: Option<&str>) -> String {
        match error {
            Some(code) => format!("{}/#oauth-error={code}", self.public_url),
            None => format!("{}/", self.public_url),
        }
    }

    pub fn info(&self) -> Vec<ProviderInfo> {
        self.providers.iter().map(|p| ProviderInfo { id: p.id, name: p.name.clone() }).collect()
    }

    pub fn find(&self, id: &str) -> Option<&WebProvider> {
        self.providers.iter().find(|p| p.id == id)
    }

    /// Keeps a started sign-in; returns the pre-session id for the cookie.
    pub fn begin(&self, provider: &'static str, request: AuthRequest) -> String {
        let id = oauth::pkce::random_token(32);
        let mut flows = self.flows.lock();
        flows.retain(|_, f| f.started.elapsed() < FLOW_TTL);
        if flows.len() >= MAX_FLOWS
            && let Some(oldest) = flows.iter().min_by_key(|(_, f)| f.started).map(|(k, _)| k.clone())
        {
            flows.remove(&oldest);
        }
        flows.insert(id.clone(), Flow { provider, request, started: Instant::now() });
        id
    }

    /// Takes the sign-in a pre-session started (each works once), unless
    /// it is too old.
    pub fn take(&self, id: &str) -> Option<(&'static str, AuthRequest)> {
        let flow = self.flows.lock().remove(id)?;
        (flow.started.elapsed() < FLOW_TTL).then_some((flow.provider, flow.request))
    }

    /// Sign-ins in progress (tests).
    pub fn pending(&self) -> usize {
        self.flows.lock().len()
    }
}

impl WebProvider {
    pub fn new(kind: ProviderKind, name: Option<String>, base: Provider, issuer: Option<String>) -> WebProvider {
        let name = name.unwrap_or_else(|| base.name.clone());
        WebProvider { id: kind.id(), name, kind, issuer, base, resolved: tokio::sync::OnceCell::new() }
    }
}

/// The code shown for a failed sign-in.
pub fn error_code(e: &lowmail_core::Error) -> String {
    use lowmail_core::ErrorKind;
    e.code.clone().unwrap_or_else(|| {
        match e.kind {
            ErrorKind::Auth => codes::REJECTED,
            ErrorKind::Network | ErrorKind::Tls => "network",
            _ => codes::FAILED,
        }
        .to_string()
    })
}

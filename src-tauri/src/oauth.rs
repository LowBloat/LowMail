//! "Sign in with Google / Microsoft / your provider" for accounts in the app.
//!
//! The authorization-code flow with PKCE runs in the system browser and
//! comes back to a listener on 127.0.0.1 at a random port
//! (`lowmail_core::oauth::loopback`), which checks the `state`. The client
//! IDs of the Google and Microsoft app registrations come from the
//! environment or from the build (`LOWMAIL_GOOGLE_CLIENT_ID`,
//! `LOWMAIL_GOOGLE_CLIENT_SECRET`, `LOWMAIL_MICROSOFT_CLIENT_ID`); none is
//! in the source. A generic provider is entered per account (issuer and
//! client ID of a public client).
//!
//! The refresh token goes to the system's credential store as
//! `oauth-<account id>`, beside where a password would be; the provider's
//! settings (no secret) go to the database under the account (`oauth`).
//! Access tokens stay in memory (`TokenSource`) and are refreshed before
//! they expire and once when the mail server refuses one.

use std::collections::HashMap;
use std::sync::Arc;
use std::time::{Duration, Instant};

use lowmail_core::model::AccountConfig;
use lowmail_core::oauth::loopback::{Loopback, Pages};
use lowmail_core::oauth::{self, AuthRequest, Credentials, Discovered, Grant, Provider, ProviderKind, TokenSource, codes};
use lowmail_core::store::Store;
use lowmail_core::{Error, ErrorKind, Result};
use parking_lot::Mutex;
use serde::{Deserialize, Serialize};

use crate::secrets;

/// How long the browser may take.
const SIGN_IN_LIMIT: Duration = Duration::from_secs(300);
/// How long a finished sign-in waits for the account to be saved.
const GRANT_TTL: Duration = Duration::from_secs(600);
/// Database key of an account's provider settings.
const KEY: &str = "oauth";

fn token_key(account: &str) -> String {
    format!("oauth-{account}")
}

/// A value from the environment, else from the build.
fn configured(name: &str, built: Option<&'static str>) -> Option<String> {
    std::env::var(name).ok().or(built.map(str::to_string)).map(|v| v.trim().to_string()).filter(|v| !v.is_empty())
}

fn google_client() -> Option<(String, Option<String>)> {
    let id = configured("LOWMAIL_GOOGLE_CLIENT_ID", option_env!("LOWMAIL_GOOGLE_CLIENT_ID"))?;
    // Google's "desktop app" clients still send their (not secret) secret.
    Some((id, configured("LOWMAIL_GOOGLE_CLIENT_SECRET", option_env!("LOWMAIL_GOOGLE_CLIENT_SECRET"))))
}

fn microsoft_client() -> Option<String> {
    configured("LOWMAIL_MICROSOFT_CLIENT_ID", option_env!("LOWMAIL_MICROSOFT_CLIENT_ID"))
}

fn microsoft_tenant() -> String {
    configured("LOWMAIL_MICROSOFT_TENANT", option_env!("LOWMAIL_MICROSOFT_TENANT")).unwrap_or_default()
}

/// How an account signs in, kept in the database (no secret in it).
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Settings {
    pub provider: ProviderKind,
    /// Shown in the app ("Sign in with …").
    pub name: String,
    pub client_id: String,
    #[serde(default)]
    pub issuer: Option<String>,
    #[serde(default)]
    pub auth_url: String,
    #[serde(default)]
    pub token_url: String,
    #[serde(default)]
    pub scopes: Vec<String>,
}

impl Settings {
    /// The provider to talk to. Google's secret comes from the build, never
    /// from the database.
    fn provider(&self) -> Result<Provider> {
        let p = match self.provider {
            ProviderKind::Google => Provider::google(&self.client_id, google_client().and_then(|(_, s)| s)),
            ProviderKind::Microsoft => Provider::microsoft(&self.client_id, None, &microsoft_tenant()),
            ProviderKind::Generic => {
                let endpoints =
                    Discovered { auth_url: self.auth_url.clone(), token_url: self.token_url.clone(), issuer: self.issuer.clone() };
                Provider::generic(&self.name, &self.client_id, None, endpoints, self.scopes.clone())
            }
        };
        p.validate()?;
        Ok(p)
    }
}

/// The provider settings of an account, if it signs in with one.
pub fn settings(store: &Store, account: &str) -> Option<Settings> {
    store.get_value(account, KEY).ok().flatten().and_then(|v| serde_json::from_value(v).ok())
}

/// The account has a saved refresh token.
pub fn has_token(account: &str) -> bool {
    secrets::stored(&token_key(account)).is_some()
}

/// Credentials from the saved refresh token; `None` when the account signs
/// in with a password.
pub fn stored_credentials(store: &Store, account: &str) -> Result<Option<Credentials>> {
    let Some(settings) = settings(store, account) else { return Ok(None) };
    let refresh =
        secrets::stored(&token_key(account)).ok_or_else(|| Error::new(ErrorKind::Auth, "oauth-required").with_code(codes::REQUIRED))?;
    Ok(Some(credentials(account, settings.provider()?, refresh, None)))
}

fn credentials(account: &str, provider: Provider, refresh: String, initial: Option<&Grant>) -> Credentials {
    let key = token_key(account);
    let source = TokenSource::new(provider, refresh, initial).on_rotate(Arc::new(move |token: &str| {
        if let Err(e) = secrets::remember(&key, token) {
            tracing::warn!("could not save the new refresh token: {}", e.message);
        }
    }));
    Credentials::OAuth(Arc::new(source))
}

/// Forgets how an account signed in with a provider.
pub fn forget(store: &Store, account: &str) -> Result<()> {
    secrets::forget(&token_key(account));
    if settings(store, account).is_some() {
        store.set_value(account, KEY, &serde_json::Value::Null)?;
    }
    Ok(())
}

struct Pending {
    settings: Settings,
    email: String,
    grant: Grant,
    received: Instant,
}

impl Pending {
    /// The grant with what is left of its access token's lifetime.
    fn grant(&self) -> Grant {
        let mut g = self.grant.clone();
        g.expires_in = g.expires_in.saturating_sub(self.received.elapsed().as_secs());
        g
    }
}

/// Sign-ins in progress and finished ones not yet saved.
#[derive(Default)]
pub struct OAuthState {
    cancel: Mutex<Option<tokio::sync::oneshot::Sender<()>>>,
    pending: Arc<Mutex<HashMap<String, Pending>>>,
}

impl OAuthState {
    fn keep(&self, p: Pending) -> String {
        let id = oauth::pkce::random_token(24);
        let mut pending = self.pending.lock();
        pending.retain(|_, p| p.received.elapsed() < GRANT_TTL);
        pending.insert(id.clone(), p);
        id
    }

    fn take(&self, id: &str) -> Result<Pending> {
        self.pending
            .lock()
            .remove(id)
            .filter(|p| p.received.elapsed() < GRANT_TTL)
            .ok_or_else(|| Error::new(ErrorKind::Auth, "The sign-in expired. Sign in again.").with_code(codes::STATE))
    }

    /// Credentials for testing a finished sign-in before it is saved; a
    /// refresh token the provider rotates meanwhile replaces the kept one.
    pub fn peek(&self, id: &str) -> Result<Credentials> {
        let pending = self.pending.lock();
        let p = pending
            .get(id)
            .filter(|p| p.received.elapsed() < GRANT_TTL)
            .ok_or_else(|| Error::new(ErrorKind::Auth, "The sign-in expired. Sign in again.").with_code(codes::STATE))?;
        let grant = p.grant();
        let kept = Arc::downgrade(&self.pending);
        let key = id.to_string();
        let source = TokenSource::new(p.settings.provider()?, grant.refresh_token.clone().unwrap_or_default(), Some(&grant)).on_rotate(
            Arc::new(move |token: &str| {
                if let Some(kept) = kept.upgrade()
                    && let Some(p) = kept.lock().get_mut(&key)
                {
                    p.grant.refresh_token = Some(token.to_string());
                }
            }),
        );
        Ok(Credentials::OAuth(Arc::new(source)))
    }

    /// Saves a finished sign-in for an account: the refresh token in the
    /// credential store, the settings in the database. The address signed
    /// in must be the account's.
    pub fn save(&self, store: &Store, grant_id: &str, account: &AccountConfig) -> Result<()> {
        let p = self.take(grant_id)?;
        if !p.email.eq_ignore_ascii_case(account.email.trim()) {
            return Err(Error::invalid(format!("You signed in as {}, not {}.", p.email, account.email.trim())));
        }
        let refresh =
            p.grant.refresh_token.clone().filter(|t| !t.is_empty()).ok_or_else(|| {
                Error::new(ErrorKind::Auth, "The provider did not allow LowMail to stay signed in.").with_code(codes::FAILED)
            })?;
        secrets::remember(&token_key(&account.id), &refresh)?;
        store.set_value(&account.id, KEY, &serde_json::to_value(&p.settings).map_err(|e| Error::internal(e.to_string()))?)?;
        // Signing in with the provider replaces the password.
        secrets::forget(&account.id);
        Ok(())
    }
}

#[derive(Serialize)]
pub struct ProviderOption {
    id: &'static str,
    name: String,
}

#[derive(Serialize)]
pub struct Providers {
    available: Vec<ProviderOption>,
    /// The provider the address belongs to, when known (domain or MX).
    suggested: Option<&'static str>,
}

/// The providers this build can sign in with, and the one for an address.
#[tauri::command]
pub async fn oauth_providers(email: Option<String>) -> Providers {
    let mut available = Vec::new();
    if google_client().is_some() {
        available.push(ProviderOption { id: "google", name: "Google".into() });
    }
    if microsoft_client().is_some() {
        available.push(ProviderOption { id: "microsoft", name: "Microsoft".into() });
    }
    available.push(ProviderOption { id: "generic", name: "OpenID".into() });
    let suggested = match email.as_deref().map(str::trim).filter(|e| e.contains('@')) {
        Some(e) => lowmail_core::discover::oauth_provider(e).await.map(ProviderKind::id),
        None => None,
    };
    let suggested = suggested.filter(|s| available.iter().any(|a| a.id == *s));
    Providers { available, suggested }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SignInRequest {
    provider: String,
    /// Signing in again for this account: its saved settings are used.
    #[serde(default)]
    account: Option<String>,
    #[serde(default)]
    email: Option<String>,
    /// Generic provider: its issuer (OpenID discovery)…
    #[serde(default)]
    issuer: Option<String>,
    /// …and the client ID registered there.
    #[serde(default)]
    client_id: Option<String>,
    #[serde(default)]
    scopes: Option<String>,
    /// Texts of the page the browser shows at the end.
    #[serde(default)]
    done_text: Option<String>,
    #[serde(default)]
    failed_text: Option<String>,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SignInResult {
    /// Hands the sign-in to `account_save` / `account_connect`.
    grant: String,
    email: String,
    name: Option<String>,
    provider: ProviderKind,
    provider_name: String,
    /// Mail servers for the address, when known.
    account: Option<AccountConfig>,
}

async fn settings_for(store: &Store, request: &SignInRequest) -> Result<Settings> {
    if let Some(saved) = request.account.as_deref().and_then(|id| settings(store, id)) {
        return Ok(saved);
    }
    let kind = ProviderKind::parse(&request.provider).ok_or_else(|| Error::invalid("Unknown sign-in provider."))?;
    Ok(match kind {
        ProviderKind::Google => {
            let (client_id, _) = google_client().ok_or_else(|| Error::invalid("This build has no Google client ID."))?;
            Settings {
                provider: kind,
                name: "Google".into(),
                client_id,
                issuer: None,
                auth_url: String::new(),
                token_url: String::new(),
                scopes: Vec::new(),
            }
        }
        ProviderKind::Microsoft => {
            let client_id = microsoft_client().ok_or_else(|| Error::invalid("This build has no Microsoft client ID."))?;
            Settings {
                provider: kind,
                name: "Microsoft".into(),
                client_id,
                issuer: None,
                auth_url: String::new(),
                token_url: String::new(),
                scopes: Vec::new(),
            }
        }
        ProviderKind::Generic => {
            let issuer = request
                .issuer
                .as_deref()
                .map(str::trim)
                .filter(|i| !i.is_empty())
                .ok_or_else(|| Error::invalid("Enter the provider's address (issuer)."))?;
            let client_id = request
                .client_id
                .as_deref()
                .map(str::trim)
                .filter(|c| !c.is_empty())
                .ok_or_else(|| Error::invalid("Enter the client ID."))?;
            let found = oauth::discover(issuer).await?;
            let host = issuer_host(issuer);
            Settings {
                provider: kind,
                name: host,
                client_id: client_id.to_string(),
                issuer: found.issuer,
                auth_url: found.auth_url,
                token_url: found.token_url,
                scopes: request.scopes.as_deref().unwrap_or("").split_whitespace().map(str::to_string).collect(),
            }
        }
    })
}

/// The host of the issuer, to name a generic provider.
fn issuer_host(issuer: &str) -> String {
    issuer.trim().trim_start_matches("https://").trim_start_matches("http://").split(['/', ':']).next().unwrap_or("OpenID").to_string()
}

/// Signs in with a provider in the system browser. The result names a
/// finished sign-in kept here for a few minutes; no token reaches the page.
#[tauri::command]
pub async fn oauth_sign_in(
    app: tauri::AppHandle,
    state: tauri::State<'_, OAuthState>,
    accounts: tauri::State<'_, crate::AppState>,
    request: SignInRequest,
) -> Result<SignInResult> {
    use tauri_plugin_opener::OpenerExt;
    let settings = settings_for(&accounts.store, &request).await?;
    let provider = settings.provider()?;
    let loopback = Loopback::bind().await?;
    let hint = request.email.as_deref().map(str::trim).filter(|e| e.contains('@'));
    let auth = AuthRequest::new(&provider, loopback.redirect_uri(), hint)?;
    // One sign-in at a time: a new one ends the one before.
    let (cancel, cancelled) = tokio::sync::oneshot::channel::<()>();
    if let Some(previous) = state.cancel.lock().replace(cancel) {
        let _ = previous.send(());
    }
    app.opener()
        .open_url(auth.url.as_str(), None::<&str>)
        .map_err(|e| Error::internal("Could not open the browser.").with_detail(e.to_string()))?;
    let defaults = Pages::default();
    let pages =
        Pages { done: request.done_text.clone().unwrap_or(defaults.done), failed: request.failed_text.clone().unwrap_or(defaults.failed) };
    let code = tokio::select! {
        code = loopback.wait(&auth, SIGN_IN_LIMIT, &pages) => code?,
        _ = cancelled => return Err(Error::new(ErrorKind::Auth, "cancelled").with_code(codes::DENIED)),
    };
    let grant = oauth::exchange_code(&provider, &auth, &code).await?;
    grant.check_scopes(&provider)?;
    let id_token = grant
        .id_token
        .as_deref()
        .ok_or_else(|| Error::new(ErrorKind::Auth, "The provider did not say which address signed in.").with_code(codes::NO_EMAIL))?;
    let who = oauth::signed_in(&provider, id_token, Some(&auth.nonce))?;
    let account = match settings.provider {
        ProviderKind::Google | ProviderKind::Microsoft => oauth::mail_servers(settings.provider, &who.email),
        ProviderKind::Generic => lowmail_core::discover::discover(&who.email).await.ok(),
    };
    let result_kind = settings.provider;
    let provider_name = settings.name.clone();
    let id = state.keep(Pending { settings, email: who.email.clone(), grant, received: Instant::now() });
    Ok(SignInResult { grant: id, email: who.email, name: who.name, provider: result_kind, provider_name, account })
}

/// Stops waiting for the browser.
#[tauri::command]
pub fn oauth_cancel(state: tauri::State<'_, OAuthState>) {
    if let Some(c) = state.cancel.lock().take() {
        let _ = c.send(());
    }
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct AccountAuth {
    provider: ProviderKind,
    name: String,
    /// A refresh token is saved.
    signed_in: bool,
}

/// How an account signs in: `None` for a password.
#[tauri::command]
pub fn account_oauth(state: tauri::State<'_, crate::AppState>, id: String) -> Option<AccountAuth> {
    let s = settings(&state.store, &id)?;
    Some(AccountAuth { provider: s.provider, name: s.name, signed_in: has_token(&id) })
}

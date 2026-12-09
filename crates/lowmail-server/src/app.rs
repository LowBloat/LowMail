//! HTTP API and pages.

use std::convert::Infallible;
use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use axum::body::Body;
use axum::extract::{ConnectInfo, DefaultBodyLimit, Multipart, Path, Query, Request, State};
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use axum::middleware::{self, Next};
use axum::response::sse::{Event, KeepAlive, Sse};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use axum::{Json, Router};
use axum_extra::extract::cookie::{Cookie, CookieJar, SameSite};
use futures::Stream;
use lowmail_core::oauth::{self, AuthRequest, Credentials, ProviderKind, TokenSource, codes};
use lowmail_core::service::MailClient;
use lowmail_core::store::Store;
use lowmail_core::{Error, ErrorKind};
use serde::Deserialize;
use serde_json::{Value, json};
use tokio_stream::StreamExt;
use tokio_stream::wrappers::{BroadcastStream, IntervalStream};
use tower_http::compression::CompressionLayer;
use tower_http::set_header::SetResponseHeaderLayer;

use crate::assets;
use crate::config::Config;
use crate::oauth::WebOAuth;
use crate::push::{Push, SubscribeRequest};
use crate::sessions::{LoginLimiter, Session, Sessions};

pub const COOKIE: &str = "lowmail_session";
/// Header every state-changing API request must carry. Browsers do not let
/// other sites set it without a CORS preflight, which this server never
/// answers, so it blocks cross-site request forgery.
pub const CSRF_HEADER: &str = "x-lowmail";

pub struct AppState {
    pub config: Config,
    pub store: Arc<Store>,
    pub sessions: Sessions,
    pub limiter: LoginLimiter,
    /// Web Push, unless turned off (`LOWMAIL_PUSH=off`).
    pub push: Option<Arc<Push>>,
    /// What the AI assistant may do here (`LOWMAIL_AI*`, see `config::ai_policy`).
    pub ai: Arc<lowmail_core::ai::Policy>,
    /// Sign-in with OAuth providers (`LOWMAIL_OAUTH*`, see `oauth`).
    pub oauth: Option<Arc<WebOAuth>>,
    /// Calendars and contacts (`LOWMAIL_DAV*`, see `config::dav_policy`).
    pub dav: lowmail_core::dav::Policy,
    /// The server is stopping: sign-ins are refused.
    pub stopping: AtomicBool,
    /// Becomes true once the sessions are closed: event streams end.
    pub stopped: tokio::sync::watch::Sender<bool>,
}

impl AppState {
    pub fn new(config: Config, store: Arc<Store>) -> Self {
        AppState {
            config,
            store,
            sessions: Sessions::default(),
            limiter: LoginLimiter::default(),
            push: None,
            ai: Arc::default(),
            oauth: None,
            dav: lowmail_core::dav::Policy::default(),
            stopping: AtomicBool::new(false),
            stopped: tokio::sync::watch::channel(false).0,
        }
    }

    /// Ends every session, which sends the messages held for "undo send",
    /// then ends the event streams so the server can finish its graceful
    /// shutdown (an open stream would otherwise keep it waiting for ever).
    pub async fn shutdown(&self) {
        self.stopping.store(true, Ordering::SeqCst);
        self.sessions.close_all().await;
        self.stopped.send_replace(true);
    }
}

pub type Shared = Arc<AppState>;

pub struct ApiError {
    status: Option<StatusCode>,
    error: Error,
}

impl From<Error> for ApiError {
    fn from(error: Error) -> Self {
        ApiError { status: None, error }
    }
}

impl IntoResponse for ApiError {
    fn into_response(self) -> Response {
        let status = self.status.unwrap_or(match self.error.kind {
            ErrorKind::Auth | ErrorKind::SessionExpired => StatusCode::UNAUTHORIZED,
            ErrorKind::Invalid => StatusCode::BAD_REQUEST,
            ErrorKind::NotFound => StatusCode::NOT_FOUND,
            ErrorKind::TooLarge => StatusCode::PAYLOAD_TOO_LARGE,
            ErrorKind::Unsupported => StatusCode::NOT_IMPLEMENTED,
            ErrorKind::Server => StatusCode::UNPROCESSABLE_ENTITY,
            ErrorKind::Network | ErrorKind::Tls => StatusCode::BAD_GATEWAY,
            ErrorKind::Internal => StatusCode::INTERNAL_SERVER_ERROR,
        });
        if status.is_server_error() {
            tracing::warn!(kind = ?self.error.kind, detail = ?self.error.detail, "{}", self.error.message);
        }
        (status, Json(&self.error)).into_response()
    }
}

type ApiResult<T> = Result<T, ApiError>;

pub fn router(state: Shared) -> Router {
    let api = Router::new()
        .route("/config", get(config))
        .route("/login", post(login))
        .route("/logout", post(logout))
        .route("/oauth/start", get(oauth_start))
        .route("/oauth/callback", get(oauth_callback))
        .route("/session", get(session_info))
        // Drafts carry pasted images inline, so messages can be large.
        .route("/rpc/{method}", post(rpc).layer(DefaultBodyLimit::max(48 * 1024 * 1024)))
        .route("/events", get(events))
        .route("/upload", post(upload).layer(DefaultBodyLimit::max(lowmail_core::service::MAX_UPLOAD + 1024 * 1024)))
        .route("/download/attachment", get(download_attachment))
        .route("/download/message", get(download_message))
        .route("/download/contacts", get(download_contacts))
        .route("/push/key", get(push_key))
        .route("/push/status", post(push_status))
        .route("/push/subscribe", post(push_subscribe))
        .route("/push/unsubscribe", post(push_unsubscribe))
        .layer(middleware::from_fn(csrf))
        .layer(SetResponseHeaderLayer::overriding(header::CACHE_CONTROL, HeaderValue::from_static("no-store")));

    Router::new()
        .nest("/api", api)
        .route("/healthz", get(|| async { "ok" }))
        .fallback(get(static_file))
        .layer(DefaultBodyLimit::max(8 * 1024 * 1024))
        .layer(CompressionLayer::new())
        .layer(SetResponseHeaderLayer::overriding(header::X_CONTENT_TYPE_OPTIONS, HeaderValue::from_static("nosniff")))
        .layer(SetResponseHeaderLayer::overriding(header::REFERRER_POLICY, HeaderValue::from_static("no-referrer")))
        .layer(SetResponseHeaderLayer::overriding(header::X_FRAME_OPTIONS, HeaderValue::from_static("DENY")))
        .layer(SetResponseHeaderLayer::if_not_present(
            header::HeaderName::from_static("permissions-policy"),
            HeaderValue::from_static("camera=(), microphone=(), geolocation=(), interest-cohort=()"),
        ))
        .with_state(state)
}

async fn static_file(uri: axum::http::Uri) -> Response {
    assets::serve(uri.path())
}

async fn csrf(request: Request, next: Next) -> Response {
    let safe = matches!(*request.method(), Method::GET | Method::HEAD | Method::OPTIONS);
    if !safe && request.headers().get(CSRF_HEADER).is_none() {
        return (StatusCode::FORBIDDEN, Json(Error::invalid("Missing request header."))).into_response();
    }
    next.run(request).await
}

fn client_ip(state: &AppState, addr: SocketAddr, headers: &HeaderMap) -> IpAddr {
    if state.config.trust_proxy
        && let Some(forwarded) = headers.get("x-forwarded-for").and_then(|v| v.to_str().ok())
        // The last entry is the one our proxy added; earlier ones come from the client.
        && let Some(last) = forwarded.rsplit(',').next()
        && let Ok(ip) = last.trim().parse()
    {
        return ip;
    }
    addr.ip()
}

fn secure_request(state: &AppState, headers: &HeaderMap) -> bool {
    state
        .config
        .secure_cookies
        .unwrap_or_else(|| headers.get("x-forwarded-proto").and_then(|v| v.to_str().ok()).is_some_and(|v| v.eq_ignore_ascii_case("https")))
}

fn session(state: &AppState, jar: &CookieJar) -> ApiResult<(String, Arc<Session>)> {
    let id = jar.get(COOKIE).map(|c| c.value().to_string()).unwrap_or_default();
    match state.sessions.get(&id, state.config.session_idle) {
        Some(s) => Ok((id, s)),
        None => Err(Error::new(ErrorKind::SessionExpired, "Your session ended. Sign in again.").into()),
    }
}

async fn config(State(state): State<Shared>) -> Json<Value> {
    Json(json!({
        "productName": state.config.product_name,
        "domain": state.config.default_domain,
        "version": env!("CARGO_PKG_VERSION"),
        "filters": state.config.sieve.is_some(),
        "push": state.push.is_some(),
        "oauth": state.oauth.as_ref().map(|o| o.info()).unwrap_or_default(),
    }))
}

#[derive(Deserialize)]
struct LoginBody {
    email: String,
    password: String,
}

async fn login(
    State(state): State<Shared>,
    ConnectInfo(addr): ConnectInfo<SocketAddr>,
    headers: HeaderMap,
    jar: CookieJar,
    Json(body): Json<LoginBody>,
) -> ApiResult<(CookieJar, Json<Value>)> {
    if state.stopping.load(Ordering::SeqCst) {
        return Err(Error::new(ErrorKind::Network, "The server is restarting. Try again in a moment.").into());
    }
    let email = state.config.normalize_login(&body.email).map_err(Error::invalid)?;
    let ip = client_ip(&state, addr, &headers);
    if state.limiter.blocked(ip, &email) {
        return Err(ApiError {
            status: Some(StatusCode::TOO_MANY_REQUESTS),
            error: Error::new(ErrorKind::Auth, "Too many failed attempts. Wait a few minutes and try again."),
        });
    }
    if body.password.is_empty() {
        return Err(Error::invalid("Enter your password.").into());
    }
    let account = state.config.account_for(&email);
    let client = match MailClient::connect_with(
        account,
        body.password,
        state.store.clone(),
        email.clone(),
        state.config.pool_size,
        state.config.cache_policy(),
    )
    .await
    {
        Ok(c) => c,
        Err(e) => {
            if e.kind == ErrorKind::Auth {
                state.limiter.failed(ip, &email);
                tracing::info!(user = %email, %ip, "sign-in failed");
            } else {
                tracing::warn!(user = %email, detail = ?e.detail, "could not reach the mail server: {}", e.message);
            }
            return Err(e.into());
        }
    };
    state.limiter.succeeded(&email);
    tracing::info!(user = %email, %ip, "signed in");
    let info = client.info();
    let jar = start_session(&state, client, email, &headers, jar);
    Ok((jar, Json(json!({ "account": info }))))
}

/// Makes the session of a signed-in client and sets its cookie.
fn start_session(state: &AppState, client: Arc<MailClient>, email: String, headers: &HeaderMap, jar: CookieJar) -> CookieJar {
    client.ai().set_policy(state.ai.clone());
    client.set_dav_policy(state.dav.clone());
    if let Some(push) = &state.push {
        push.follow(&client);
    }
    let id = state.sessions.create(client, email);
    let cookie =
        Cookie::build((COOKIE, id)).http_only(true).same_site(SameSite::Strict).secure(secure_request(state, headers)).path("/").build();
    jar.add(cookie)
}

// ---- OAuth sign-in (see `oauth`) ----

fn redirect(to: &str) -> Response {
    (StatusCode::FOUND, [(header::LOCATION, HeaderValue::from_str(to).unwrap_or(HeaderValue::from_static("/")))]).into_response()
}

#[derive(Deserialize)]
struct StartQuery {
    provider: String,
    #[serde(default)]
    hint: Option<String>,
}

/// Starts a sign-in with a provider: a pre-session cookie, then off to the
/// provider's page.
async fn oauth_start(State(state): State<Shared>, headers: HeaderMap, jar: CookieJar, Query(q): Query<StartQuery>) -> Response {
    let Some(web) = state.oauth.clone() else {
        return (StatusCode::NOT_FOUND, Json(Error::not_found("OAuth sign-in is off on this server."))).into_response();
    };
    let Some(entry) = web.find(&q.provider) else {
        return (StatusCode::NOT_FOUND, Json(Error::not_found("Unknown sign-in provider."))).into_response();
    };
    if state.stopping.load(Ordering::SeqCst) {
        return redirect(&web.back(Some("network")));
    }
    let provider = match entry.provider().await {
        Ok(p) => p,
        Err(e) => {
            tracing::warn!(provider = entry.id, detail = ?e.detail, "OAuth provider unavailable: {}", e.message);
            return redirect(&web.back(Some(&crate::oauth::error_code(&e))));
        }
    };
    let hint = q.hint.as_deref().and_then(|h| state.config.normalize_login(h).ok());
    let request = match AuthRequest::new(&provider, &web.redirect_uri(), hint.as_deref()) {
        Ok(r) => r,
        Err(e) => return redirect(&web.back(Some(&crate::oauth::error_code(&e)))),
    };
    let url = request.url.clone();
    let id = web.begin(entry.id, request);
    let cookie = Cookie::build((crate::oauth::COOKIE, id))
        .http_only(true)
        // Lax: the provider's redirect back is a cross-site navigation.
        .same_site(SameSite::Lax)
        .secure(secure_request(&state, &headers))
        .path("/")
        // A browser-session cookie; the flow behind it expires here after
        // `FLOW_TTL` and is taken at the callback.
        .build();
    (jar.add(cookie), redirect(&url)).into_response()
}

#[derive(Deserialize)]
struct CallbackQuery {
    code: Option<String>,
    state: Option<String>,
    error: Option<String>,
    error_description: Option<String>,
}

/// The provider sends the browser back here with a code (or an error).
async fn oauth_callback(
    State(state): State<Shared>,
    ConnectInfo(addr): ConnectInfo<SocketAddr>,
    headers: HeaderMap,
    jar: CookieJar,
    Query(q): Query<CallbackQuery>,
) -> Response {
    let Some(web) = state.oauth.clone() else {
        return (StatusCode::NOT_FOUND, Json(Error::not_found("OAuth sign-in is off on this server."))).into_response();
    };
    let started = jar.get(crate::oauth::COOKIE).and_then(|c| web.take(c.value()));
    // The pre-session cookie goes in any case.
    let jar = jar.remove(Cookie::build(crate::oauth::COOKIE).path("/"));
    let fail = |jar: CookieJar, code: &str| (jar, redirect(&web.back(Some(code)))).into_response();
    let Some((provider_id, request)) = started else {
        return fail(jar, codes::STATE);
    };
    if let Some(error) = &q.error {
        let e = oauth::authorization_error(error, q.error_description.as_deref());
        tracing::info!(provider = provider_id, detail = ?e.detail, "OAuth sign-in not allowed at the provider");
        return fail(jar, &crate::oauth::error_code(&e));
    }
    if request.check_state(q.state.as_deref()).is_err() {
        return fail(jar, codes::STATE);
    }
    let Some(code) = q.code.as_deref().filter(|c| !c.is_empty()) else {
        return fail(jar, codes::STATE);
    };
    if state.stopping.load(Ordering::SeqCst) {
        return fail(jar, "network");
    }
    let ip = client_ip(&state, addr, &headers);
    match oauth_sign_in(&state, &web, provider_id, &request, code, ip).await {
        Ok((client, email)) => {
            let jar = start_session(&state, client, email, &headers, jar);
            (jar, redirect(&web.back(None))).into_response()
        }
        Err(code) => fail(jar, &code),
    }
}

/// Exchanges the code and signs in to the mail server with the token.
async fn oauth_sign_in(
    state: &AppState,
    web: &WebOAuth,
    provider_id: &str,
    request: &AuthRequest,
    code: &str,
    ip: IpAddr,
) -> Result<(Arc<MailClient>, String), String> {
    use crate::oauth::error_code;
    let entry = web.find(provider_id).ok_or_else(|| codes::STATE.to_string())?;
    let provider = entry.provider().await.map_err(|e| error_code(&e))?;
    if state.limiter.blocked(ip, "") {
        return Err("tooMany".into());
    }
    let grant = oauth::exchange_code(&provider, request, code).await.map_err(|e| {
        tracing::info!(provider = provider_id, %ip, detail = ?e.detail, "OAuth code exchange failed: {}", e.message);
        error_code(&e)
    })?;
    grant.check_scopes(&provider).map_err(|e| error_code(&e))?;
    let id_token = grant.id_token.as_deref().ok_or_else(|| codes::NO_EMAIL.to_string())?;
    let who = oauth::signed_in(&provider, id_token, Some(&request.nonce)).map_err(|e| {
        tracing::info!(provider = provider_id, %ip, detail = ?e.detail, "OAuth ID token refused: {}", e.message);
        error_code(&e)
    })?;
    let email = state.config.normalize_login(&who.email).map_err(|_| crate::oauth::DOMAIN.to_string())?;
    if state.limiter.blocked(ip, &email) {
        return Err("tooMany".into());
    }
    let account = match entry.kind() {
        ProviderKind::Google | ProviderKind::Microsoft => {
            let mut a = oauth::mail_servers(entry.kind(), &email).ok_or_else(|| codes::FAILED.to_string())?;
            a.id = email.clone();
            a
        }
        ProviderKind::Generic => state.config.account_for(&email),
    };
    // The refresh token stays inside the session's client, in memory.
    let source = TokenSource::new(provider, grant.refresh_token.clone().unwrap_or_default(), Some(&grant));
    let credentials = Credentials::OAuth(Arc::new(source));
    match MailClient::sign_in(account, credentials, state.store.clone(), email.clone(), state.config.pool_size, state.config.cache_policy())
        .await
    {
        Ok(client) => {
            state.limiter.succeeded(&email);
            tracing::info!(user = %email, %ip, provider = provider_id, "signed in with OAuth");
            Ok((client, email))
        }
        Err(e) => {
            if e.kind == ErrorKind::Auth {
                state.limiter.failed(ip, &email);
                tracing::info!(user = %email, %ip, provider = provider_id, code = ?e.code, "OAuth sign-in refused by the mail server");
            } else {
                tracing::warn!(user = %email, detail = ?e.detail, "could not reach the mail server: {}", e.message);
            }
            Err(error_code(&e))
        }
    }
}

async fn logout(State(state): State<Shared>, jar: CookieJar) -> (CookieJar, Json<Value>) {
    if let Some(c) = jar.get(COOKIE) {
        state.sessions.remove(c.value()).await;
    }
    (jar.remove(Cookie::build(COOKIE).path("/")), Json(json!({})))
}

async fn session_info(State(state): State<Shared>, jar: CookieJar) -> ApiResult<Json<Value>> {
    let (_, s) = session(&state, &jar)?;
    Ok(Json(json!({ "account": s.client.info() })))
}

async fn rpc(State(state): State<Shared>, jar: CookieJar, Path(method): Path<String>, body: Option<Json<Value>>) -> ApiResult<Json<Value>> {
    let (_, s) = session(&state, &jar)?;
    let params = body.map(|Json(v)| v).unwrap_or(Value::Null);
    let value = lowmail_core::rpc::dispatch(&s.client, &method, params).await?;
    Ok(Json(value))
}

async fn events(State(state): State<Shared>, jar: CookieJar) -> ApiResult<Sse<impl Stream<Item = Result<Event, Infallible>>>> {
    let (id, s) = session(&state, &jar)?;
    s.client.start_watching();
    let mail = BroadcastStream::new(s.client.subscribe())
        .filter_map(|e| e.ok())
        .map(|event| Event::default().json_data(event).unwrap_or_else(|_| Event::default().comment("bad event")));
    let shared = state.clone();
    let alive = IntervalStream::new(tokio::time::interval(Duration::from_secs(25))).map(move |_| {
        shared.sessions.touch(&id);
        Event::default().comment("ping")
    });
    // The stream ends when the server stops, after the sessions closed. The
    // mail events end when the closed client goes away, or a moment after
    // the stop, so the outcome of held messages sent on the way out still
    // gets through.
    let stopped = {
        let mut stopped = state.stopped.subscribe();
        async move {
            let _ = stopped.wait_for(|s| *s).await;
        }
    };
    let mail_stopped = {
        let mut stopped = state.stopped.subscribe();
        async move {
            let _ = stopped.wait_for(|s| *s).await;
            tokio::time::sleep(Duration::from_secs(1)).await;
        }
    };
    let mail = futures::StreamExt::take_until(mail, mail_stopped);
    let alive = futures::StreamExt::take_until(alive, stopped);
    let stream = mail.merge(alive).map(Ok::<_, Infallible>);
    Ok(Sse::new(stream).keep_alive(KeepAlive::default()))
}

async fn upload(State(state): State<Shared>, jar: CookieJar, mut multipart: Multipart) -> ApiResult<Json<Value>> {
    let (_, s) = session(&state, &jar)?;
    let mut uploads = Vec::new();
    while let Some(field) =
        multipart.next_field().await.map_err(|e| Error::invalid("The upload was interrupted.").with_detail(e.to_string()))?
    {
        let filename = field.file_name().unwrap_or("file").to_string();
        let content_type = field.content_type().unwrap_or("").to_string();
        let bytes = field.bytes().await.map_err(|e| {
            Error::new(ErrorKind::TooLarge, "The file is too large or the upload was interrupted.").with_detail(e.to_string())
        })?;
        uploads.push(s.client.add_upload(&filename, &content_type, bytes.to_vec())?);
    }
    Ok(Json(json!({ "uploads": uploads })))
}

/// `attachment; filename="..."; filename*=UTF-8''...` for any file name.
fn disposition(kind: &str, filename: &str) -> HeaderValue {
    let ascii: String = filename.chars().map(|c| if c.is_ascii_graphic() && c != '"' && c != '\\' || c == ' ' { c } else { '_' }).collect();
    let encoded = percent_encoding::utf8_percent_encode(filename, percent_encoding::NON_ALPHANUMERIC).to_string();
    HeaderValue::from_str(&format!("{kind}; filename=\"{ascii}\"; filename*=UTF-8''{encoded}"))
        .unwrap_or(HeaderValue::from_static("attachment"))
}

fn file_response(filename: &str, content_type: &str, bytes: Vec<u8>, inline: bool) -> Response {
    const PREVIEW: &[&str] = &["image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "application/pdf", "text/plain"];
    let ct = content_type.to_ascii_lowercase();
    let previewable = PREVIEW.contains(&ct.as_str()) || ct.starts_with("audio/") || ct.starts_with("video/");
    let inline = inline && previewable;
    let served_type = if !inline {
        "application/octet-stream".to_string()
    } else if ct == "text/plain" {
        "text/plain; charset=utf-8".to_string()
    } else {
        ct.clone()
    };
    let mut resp = Response::new(Body::from(bytes));
    let h = resp.headers_mut();
    h.insert(header::CONTENT_TYPE, HeaderValue::from_str(&served_type).unwrap_or(HeaderValue::from_static("application/octet-stream")));
    h.insert(header::CONTENT_DISPOSITION, disposition(if inline { "inline" } else { "attachment" }, filename));
    if ct != "application/pdf" {
        // Never let a downloaded file run as a page of this origin.
        h.insert(
            header::CONTENT_SECURITY_POLICY,
            HeaderValue::from_static("sandbox; default-src 'none'; img-src data:; media-src 'self'; style-src 'unsafe-inline'"),
        );
    }
    h.insert(header::CACHE_CONTROL, HeaderValue::from_static("private, max-age=300"));
    resp
}

#[derive(Deserialize)]
struct PartQuery {
    folder: String,
    uid: u32,
    part: String,
    #[serde(default)]
    inline: Option<u8>,
}

async fn download_attachment(State(state): State<Shared>, jar: CookieJar, Query(q): Query<PartQuery>) -> ApiResult<Response> {
    let (_, s) = session(&state, &jar)?;
    let (name, ct, bytes) = s.client.attachment(&q.folder, q.uid, &q.part).await?;
    Ok(file_response(&name, &ct, bytes, q.inline == Some(1)))
}

#[derive(Deserialize)]
struct MessageQuery {
    folder: String,
    uid: u32,
}

async fn download_message(State(state): State<Shared>, jar: CookieJar, Query(q): Query<MessageQuery>) -> ApiResult<Response> {
    let (_, s) = session(&state, &jar)?;
    let raw = s.client.raw(&q.folder, q.uid).await?;
    let name = MailClient::eml_name(&raw);
    Ok(file_response(&name, "message/rfc822", raw.as_ref().clone(), false))
}

async fn download_contacts(State(state): State<Shared>, jar: CookieJar) -> ApiResult<Response> {
    let (_, s) = session(&state, &jar)?;
    let contacts = s.client.store().contacts(s.client.owner(), "", false, 100_000)?;
    let vcf = lowmail_core::vcard::export(&contacts);
    let mut resp = file_response("contacts.vcf", "text/vcard", vcf.into_bytes(), false);
    resp.headers_mut().insert(header::CONTENT_TYPE, HeaderValue::from_static("text/vcard; charset=utf-8"));
    Ok(resp)
}

// ---- Web Push ----

fn push_service(state: &AppState) -> ApiResult<&Arc<Push>> {
    state
        .push
        .as_ref()
        .ok_or_else(|| Error::new(ErrorKind::Unsupported, "Notifications with the tab closed are off on this server.").into())
}

async fn push_key(State(state): State<Shared>, jar: CookieJar) -> ApiResult<Json<Value>> {
    session(&state, &jar)?;
    Ok(Json(json!({ "publicKey": push_service(&state)?.public_key() })))
}

#[derive(Deserialize)]
struct EndpointBody {
    endpoint: String,
}

/// Whether this browser's subscription is the signed-in user's.
async fn push_status(State(state): State<Shared>, jar: CookieJar, Json(body): Json<EndpointBody>) -> ApiResult<Json<Value>> {
    let (_, s) = session(&state, &jar)?;
    let push = push_service(&state)?;
    Ok(Json(json!({ "subscribed": push.is_subscribed(s.client.owner(), &body.endpoint)?, "publicKey": push.public_key() })))
}

async fn push_subscribe(State(state): State<Shared>, jar: CookieJar, Json(body): Json<SubscribeRequest>) -> ApiResult<Json<Value>> {
    let (_, s) = session(&state, &jar)?;
    push_service(&state)?.subscribe(s.client.owner(), body)?;
    // New mail is watched for from now on, even after the tab closes.
    s.client.start_watching();
    Ok(Json(json!({})))
}

async fn push_unsubscribe(State(state): State<Shared>, jar: CookieJar, Json(body): Json<EndpointBody>) -> ApiResult<Json<Value>> {
    session(&state, &jar)?;
    push_service(&state)?.unsubscribe(&body.endpoint)?;
    Ok(Json(json!({})))
}

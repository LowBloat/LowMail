//! The web server over HTTP against the in-memory mail server.

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use lowmail_core::model::Security;
use lowmail_server::app::AppState;
use lowmail_server::config::{Config, MailCacheMode, ServerTemplate};
use reqwest::StatusCode;
use serde_json::{Value, json};

struct Env {
    base: String,
    mail: lowmail_testserver::Server,
    state: Arc<AppState>,
    /// Starts the graceful shutdown, as Ctrl+C or SIGTERM does.
    stop: Option<tokio::sync::oneshot::Sender<()>>,
    served: tokio::task::JoinHandle<()>,
}

async fn start() -> Env {
    let mail = lowmail_testserver::start(lowmail_testserver::Config { imap_port: 0, smtp_port: 0, sieve_port: 0, ..Default::default() })
        .await
        .unwrap();
    let tpl = |addr: SocketAddr| ServerTemplate { host: addr.ip().to_string(), port: addr.port(), security: Security::None };
    let dir = std::env::temp_dir().join(format!("lowmail-http-{}", rand::random::<u64>()));
    let config = Config {
        listen: "127.0.0.1:0".parse().unwrap(),
        data_dir: dir,
        imap: tpl(mail.imap_addr()),
        smtp: tpl(mail.smtp_addr()),
        sieve: Some(tpl(mail.sieve_addr())),
        accept_invalid_certs: false,
        default_domain: Some("lowmail.test".into()),
        allowed_domains: vec!["lowmail.test".into()],
        login_local_part: false,
        session_idle: Duration::from_secs(600),
        secure_cookies: Some(false),
        product_name: "LowMail".into(),
        trust_proxy: false,
        pool_size: 2,
        smtp_auth: true,
        web_push: true,
        push_contact: None,
        mail_cache: MailCacheMode::Off,
    };
    let (router, state) = lowmail_server::build(config).unwrap();
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let (stop, stopped) = tokio::sync::oneshot::channel::<()>();
    let stopping = state.clone();
    // Shut down like `lowmail_server::serve`: sessions close inside the
    // shutdown signal, before the server waits for connections.
    let served = tokio::spawn(async move {
        axum::serve(listener, router.into_make_service_with_connect_info::<SocketAddr>())
            .with_graceful_shutdown(async move {
                let _ = stopped.await;
                stopping.shutdown().await;
            })
            .await
            .unwrap();
    });
    Env { base: format!("http://{addr}"), mail, state, stop: Some(stop), served }
}

/// Signs in as alice and holds a message to a remote address for 30 s.
async fn hold_message(env: &Env, c: &reqwest::Client, subject: &str) {
    let (status, _) = post(c, &format!("{}/api/login", env.base), json!({"email": "alice", "password": "alice"})).await;
    assert_eq!(status, StatusCode::OK);
    let (_, mut draft) = post(c, &format!("{}/api/rpc/compose.prepare", env.base), json!({"mode": "new"})).await;
    draft["to"] = json!([{"email": "carol@example.com"}]);
    draft["subject"] = json!(subject);
    draft["html"] = json!("<p>Oi</p>");
    let (status, item) =
        post(c, &format!("{}/api/rpc/messages.sendLater", env.base), json!({"draft": draft, "saveCopy": true, "delaySeconds": 30})).await;
    assert_eq!(status, StatusCode::OK, "{item}");
    assert_eq!(item["status"], "waiting");
    assert!(!sent_out(env, subject), "held, not sent yet");
}

/// The test mail server relayed a message with this subject.
fn sent_out(env: &Env, subject: &str) -> bool {
    env.mail.outbound().iter().any(|m| String::from_utf8_lossy(&m.raw).contains(&format!("Subject: {subject}")))
}

#[tokio::test]
async fn held_message_goes_out_on_sign_out() {
    let env = start().await;
    let c = client();
    hold_message(&env, &c, "Saindo").await;
    let (status, _) = post(&c, &format!("{}/api/logout", env.base), json!({})).await;
    assert_eq!(status, StatusCode::OK);
    assert!(sent_out(&env, "Saindo"), "signing out sends what was held");
}

#[tokio::test]
async fn held_message_goes_out_when_the_session_expires() {
    let env = start().await;
    let c = client();
    hold_message(&env, &c, "Expirou").await;
    tokio::time::sleep(Duration::from_millis(20)).await;
    env.state.sessions.reap(Duration::from_millis(1)).await;
    assert_eq!(env.state.sessions.count(), 0);
    assert!(sent_out(&env, "Expirou"), "an expired session sends what was held");
}

#[tokio::test]
async fn held_message_goes_out_on_shutdown_with_a_tab_open() {
    let mut env = start().await;
    let c = client();
    hold_message(&env, &c, "Desligando").await;
    // An open tab: its event stream must not hold the shutdown back.
    let events = c.get(format!("{}/api/events", env.base)).send().await.unwrap();
    assert_eq!(events.status(), StatusCode::OK);

    env.stop.take().unwrap().send(()).unwrap();
    tokio::time::timeout(Duration::from_secs(30), &mut env.served).await.expect("the server stopped").unwrap();
    assert!(sent_out(&env, "Desligando"), "shutting down sends what was held");
    // The tab heard about it before its stream ended.
    let body = tokio::time::timeout(Duration::from_secs(5), events.text()).await.expect("the stream ended").unwrap();
    assert!(body.contains("outboxSent"), "{body}");

    // Nobody signs in while the server stops.
    assert!(env.state.stopping.load(std::sync::atomic::Ordering::SeqCst));
}

fn now_ms() -> i64 {
    lowmail_core::outbox::now_ms()
}

/// Signs in as alice and schedules a message an hour from now; returns its id.
async fn schedule_message(env: &Env, c: &reqwest::Client, subject: &str) -> String {
    let (status, _) = post(c, &format!("{}/api/login", env.base), json!({"email": "alice", "password": "alice"})).await;
    assert_eq!(status, StatusCode::OK);
    let (_, mut draft) = post(c, &format!("{}/api/rpc/compose.prepare", env.base), json!({"mode": "new"})).await;
    draft["to"] = json!([{"email": "carol@example.com"}]);
    draft["subject"] = json!(subject);
    draft["html"] = json!("<p>Oi</p>");
    let body = json!({"draft": draft, "saveCopy": true, "sendAt": now_ms() + 3_600_000});
    let (status, item) = post(c, &format!("{}/api/rpc/scheduled.create", env.base), body).await;
    assert_eq!(status, StatusCode::OK, "{item}");
    item["id"].as_str().unwrap().to_string()
}

/// Waits until a message with `subject` went out (ten seconds at most).
async fn wait_sent(env: &Env, subject: &str) -> bool {
    for _ in 0..100 {
        if sent_out(env, subject) {
            return true;
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    false
}

#[tokio::test]
async fn scheduled_message_waits_for_a_session_on_the_web() {
    let env = start().await;
    let c = client();
    let id = schedule_message(&env, &c, "Agendada na web").await;
    // Signing out does not send it (unlike a held message): it waits.
    let (status, _) = post(&c, &format!("{}/api/logout", env.base), json!({})).await;
    assert_eq!(status, StatusCode::OK);
    assert!(!sent_out(&env, "Agendada na web"));

    // Its time passes while the user is away: still nothing.
    env.state.store.reschedule("alice@lowmail.test", &id, now_ms() - 1000).unwrap();
    tokio::time::sleep(Duration::from_millis(500)).await;
    assert!(!sent_out(&env, "Agendada na web"), "no session, no sending");

    // The next sign-in sends it.
    let (status, _) = post(&c, &format!("{}/api/login", env.base), json!({"email": "alice", "password": "alice"})).await;
    assert_eq!(status, StatusCode::OK);
    assert!(wait_sent(&env, "Agendada na web").await);
    let (_, list) = post(&c, &format!("{}/api/rpc/scheduled.list", env.base), json!({})).await;
    assert_eq!(list, json!([]));
}

#[tokio::test]
async fn scheduled_message_goes_once_with_two_sessions_open() {
    let env = start().await;
    let (a, b) = (client(), client());
    let id = schedule_message(&env, &a, "Duas sessoes").await;
    let (status, _) = post(&b, &format!("{}/api/login", env.base), json!({"email": "alice", "password": "alice"})).await;
    assert_eq!(status, StatusCode::OK);
    let (_, list) = post(&b, &format!("{}/api/rpc/scheduled.list", env.base), json!({})).await;
    assert_eq!(list.as_array().unwrap().len(), 1, "every session sees the list");

    // Due now: each session's client looks; the store lets one send it
    // (see `scheduled::tests::two_clients_of_one_owner_send_once`).
    let (status, _) = post(&b, &format!("{}/api/rpc/scheduled.reschedule", env.base), json!({"id": id, "sendAt": now_ms() - 1})).await;
    assert_eq!(status, StatusCode::OK);
    assert!(wait_sent(&env, "Duas sessoes").await);
    // Signing one out leaves the other working; nothing goes twice.
    let (status, _) = post(&a, &format!("{}/api/logout", env.base), json!({})).await;
    assert_eq!(status, StatusCode::OK);
    tokio::time::sleep(Duration::from_millis(500)).await;
    let copies = env.mail.outbound().iter().filter(|m| String::from_utf8_lossy(&m.raw).contains("Subject: Duas sessoes")).count();
    assert_eq!(copies, 1);
    let (_, list) = post(&b, &format!("{}/api/rpc/scheduled.list", env.base), json!({})).await;
    assert_eq!(list, json!([]));
}

fn client() -> reqwest::Client {
    reqwest::Client::builder().cookie_store(true).build().unwrap()
}

async fn post(c: &reqwest::Client, url: &str, body: Value) -> (StatusCode, Value) {
    let res = c.post(url).header("x-lowmail", "1").json(&body).send().await.unwrap();
    let status = res.status();
    (status, res.json().await.unwrap_or(Value::Null))
}

#[tokio::test]
async fn sign_in_and_csrf() {
    let env = start().await;
    let c = client();
    let cfg: Value = c.get(format!("{}/api/config", env.base)).send().await.unwrap().json().await.unwrap();
    assert_eq!(cfg["domain"], "lowmail.test");

    // No CSRF header: refused before anything else.
    let res = c.post(format!("{}/api/login", env.base)).json(&json!({"email": "alice", "password": "alice"})).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::FORBIDDEN);

    // Other domains are refused.
    let (status, body) = post(&c, &format!("{}/api/login", env.base), json!({"email": "x@evil.example", "password": "x"})).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");

    let (status, body) = post(&c, &format!("{}/api/login", env.base), json!({"email": "alice", "password": "wrong"})).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);
    assert_eq!(body["kind"], "auth");

    // Not signed in yet.
    let (status, body) = post(&c, &format!("{}/api/rpc/folders.list", env.base), json!({})).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);
    assert_eq!(body["kind"], "sessionExpired");

    let res = c
        .post(format!("{}/api/login", env.base))
        .header("x-lowmail", "1")
        .json(&json!({"email": "alice", "password": "alice"}))
        .send()
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::OK);
    let cookie = res.headers().get("set-cookie").unwrap().to_str().unwrap().to_string();
    assert!(cookie.contains("HttpOnly") && cookie.contains("SameSite=Strict"), "{cookie}");
    let body: Value = res.json().await.unwrap();
    assert_eq!(body["account"]["email"], "alice@lowmail.test");

    let (status, folders) = post(&c, &format!("{}/api/rpc/folders.list", env.base), json!({})).await;
    assert_eq!(status, StatusCode::OK);
    assert!(folders.as_array().unwrap().iter().any(|f| f["role"] == "sent"));
    let (status, _) = post(&c, &format!("{}/api/rpc/no.such", env.base), json!({})).await;
    assert_eq!(status, StatusCode::NOT_FOUND);

    let (status, _) = post(&c, &format!("{}/api/logout", env.base), json!({})).await;
    assert_eq!(status, StatusCode::OK);
    let (status, _) = post(&c, &format!("{}/api/rpc/folders.list", env.base), json!({})).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);
}

#[tokio::test]
async fn password_guessing_is_slowed_down() {
    let env = start().await;
    let c = client();
    let mut last = StatusCode::OK;
    for _ in 0..10 {
        let (status, _) = post(&c, &format!("{}/api/login", env.base), json!({"email": "bob", "password": "nope"})).await;
        last = status;
    }
    assert_eq!(last, StatusCode::TOO_MANY_REQUESTS);
    // Even the right password waits.
    let (status, _) = post(&c, &format!("{}/api/login", env.base), json!({"email": "bob", "password": "bob"})).await;
    assert_eq!(status, StatusCode::TOO_MANY_REQUESTS);
}

#[tokio::test]
async fn upload_send_and_download() {
    let env = start().await;
    let c = client();
    let (status, _) = post(&c, &format!("{}/api/login", env.base), json!({"email": "alice@lowmail.test", "password": "alice"})).await;
    assert_eq!(status, StatusCode::OK);

    let form = reqwest::multipart::Form::new()
        .part("file", reqwest::multipart::Part::bytes(b"conteudo".to_vec()).file_name("nota fiscal.txt").mime_str("text/plain").unwrap());
    let res = c.post(format!("{}/api/upload", env.base)).header("x-lowmail", "1").multipart(form).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::OK);
    let up: Value = res.json().await.unwrap();
    let up = &up["uploads"][0];
    assert_eq!(up["filename"], "nota fiscal.txt");

    let (_, draft) = post(&c, &format!("{}/api/rpc/compose.prepare", env.base), json!({"mode": "new"})).await;
    let mut draft = draft;
    draft["to"] = json!([{"email": "bob@lowmail.test"}]);
    draft["subject"] = json!("Pela web");
    draft["html"] = json!("<p>Oi</p>");
    draft["attachments"] =
        json!([{"source": "upload", "id": up["id"], "filename": up["filename"], "contentType": up["contentType"], "size": up["size"]}]);
    let (status, sent) = post(&c, &format!("{}/api/rpc/compose.send", env.base), json!({"draft": draft})).await;
    assert_eq!(status, StatusCode::OK, "{sent}");
    assert_eq!(sent["saved"], true);

    // Attachment of the sent copy, as a download and as a preview.
    let (_, page) = post(&c, &format!("{}/api/rpc/messages.list", env.base), json!({"folder": "Sent", "limit": 1})).await;
    let uid = page["items"][0]["uid"].as_u64().unwrap();
    let (_, msg) = post(&c, &format!("{}/api/rpc/messages.get", env.base), json!({"folder": "Sent", "uid": uid})).await;
    let part = msg["attachments"][0]["part"].as_str().unwrap().to_string();
    let res = c.get(format!("{}/api/download/attachment?folder=Sent&uid={uid}&part={part}", env.base)).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::OK);
    let h = res.headers().clone();
    assert!(h["content-disposition"].to_str().unwrap().starts_with("attachment;"));
    assert!(h["content-disposition"].to_str().unwrap().contains("filename*=UTF-8''nota%20fiscal%2Etxt"));
    assert_eq!(h["content-type"], "application/octet-stream");
    assert_eq!(h["x-content-type-options"], "nosniff");
    assert!(h["content-security-policy"].to_str().unwrap().starts_with("sandbox"));
    assert_eq!(res.bytes().await.unwrap().as_ref(), b"conteudo");
    let res = c.get(format!("{}/api/download/attachment?folder=Sent&uid={uid}&part={part}&inline=1", env.base)).send().await.unwrap();
    assert_eq!(res.headers()["content-type"], "text/plain; charset=utf-8");

    let res = c.get(format!("{}/api/download/message?folder=Sent&uid={uid}", env.base)).send().await.unwrap();
    assert!(res.headers()["content-disposition"].to_str().unwrap().contains("Pela web.eml"));

    // Another browser without the cookie cannot download.
    let res = client().get(format!("{}/api/download/attachment?folder=Sent&uid={uid}&part={part}", env.base)).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::UNAUTHORIZED);
}

#[tokio::test]
async fn security_headers() {
    let env = start().await;
    let res = client().get(format!("{}/healthz", env.base)).send().await.unwrap();
    let h = res.headers();
    assert_eq!(h["x-frame-options"], "DENY");
    assert_eq!(h["referrer-policy"], "no-referrer");
    assert_eq!(h["x-content-type-options"], "nosniff");
    if lowmail_server::assets::available() {
        let res = client().get(format!("{}/", env.base)).send().await.unwrap();
        let csp = res.headers()["content-security-policy"].to_str().unwrap().to_string();
        assert!(csp.contains("frame-ancestors 'none'") && csp.contains("object-src 'none'"), "{csp}");
        assert!(!csp.contains("'unsafe-inline'; img") || csp.contains("script-src 'self' 'sha256-"), "{csp}");
    }
}

//! Web Push over HTTP: subscribing browsers, and a push reaching a (fake)
//! push service when new mail arrives, encrypted for the browser.

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use aws_lc_rs::agreement::{ECDH_P256, PrivateKey};
use axum::body::Bytes;
use axum::http::HeaderMap;
use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD as B64;
use lowmail_core::model::Security;
use lowmail_server::app::AppState;
use lowmail_server::config::{Config, MailCacheMode, ServerTemplate};
use reqwest::StatusCode;
use serde_json::{Value, json};
use tokio::sync::mpsc;

struct Env {
    base: String,
    mail: lowmail_testserver::Server,
    state: Arc<AppState>,
}

async fn start(web_push: bool) -> Env {
    let mail = lowmail_testserver::start(lowmail_testserver::Config { imap_port: 0, smtp_port: 0, sieve_port: 0, ..Default::default() })
        .await
        .unwrap();
    let tpl = |addr: SocketAddr| ServerTemplate { host: addr.ip().to_string(), port: addr.port(), security: Security::None };
    let config = Config {
        listen: "127.0.0.1:0".parse().unwrap(),
        data_dir: std::env::temp_dir().join(format!("lowmail-push-http-{}", rand::random::<u64>())),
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
        web_push,
        push_contact: None,
        mail_cache: MailCacheMode::Off,
    };
    let (router, state) = lowmail_server::build(config).unwrap();
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        axum::serve(listener, router.into_make_service_with_connect_info::<SocketAddr>()).await.unwrap();
    });
    Env { base: format!("http://{addr}"), mail, state }
}

fn client() -> reqwest::Client {
    reqwest::Client::builder().cookie_store(true).build().unwrap()
}

async fn post(c: &reqwest::Client, url: &str, body: Value) -> (StatusCode, Value) {
    let res = c.post(url).header("x-lowmail", "1").json(&body).send().await.unwrap();
    let status = res.status();
    (status, res.json().await.unwrap_or(Value::Null))
}

async fn sign_in(env: &Env, user: &str) -> reqwest::Client {
    let c = client();
    let (status, _) = post(&c, &format!("{}/api/login", env.base), json!({"email": user, "password": user})).await;
    assert_eq!(status, StatusCode::OK);
    c
}

/// A browser's subscription keys: its private key stays here.
fn browser() -> (PrivateKey, [u8; 16], Value) {
    let private = PrivateKey::generate(&ECDH_P256).unwrap();
    let auth: [u8; 16] = rand::random();
    let keys = json!({ "p256dh": B64.encode(private.compute_public_key().unwrap().as_ref()), "auth": B64.encode(auth) });
    (private, auth, keys)
}

#[tokio::test]
async fn subscribe_status_and_unsubscribe() {
    let env = start(true).await;
    let anonymous = client();
    let res = anonymous.get(format!("{}/api/push/key", env.base)).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::UNAUTHORIZED, "the key is for signed-in users");

    let alice = sign_in(&env, "alice").await;
    let cfg: Value = alice.get(format!("{}/api/config", env.base)).send().await.unwrap().json().await.unwrap();
    assert_eq!(cfg["push"], true);
    let key: Value = alice.get(format!("{}/api/push/key", env.base)).send().await.unwrap().json().await.unwrap();
    let public = B64.decode(key["publicKey"].as_str().unwrap()).unwrap();
    assert_eq!((public.len(), public[0]), (65, 4), "an uncompressed P-256 point");

    let endpoint = "https://push.example.net/send/alice-laptop";
    let (_, _, keys) = browser();
    let body = json!({ "endpoint": endpoint, "keys": keys, "strings": { "one": "Nova mensagem", "many": "{n} novas", "noSubject": "-" } });

    // State-changing calls need the CSRF header.
    let res = alice.post(format!("{}/api/push/subscribe", env.base)).json(&body).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::FORBIDDEN);

    let (status, _) = post(&alice, &format!("{}/api/push/subscribe", env.base), body.clone()).await;
    assert_eq!(status, StatusCode::OK);
    let (_, st) = post(&alice, &format!("{}/api/push/status", env.base), json!({ "endpoint": endpoint })).await;
    assert_eq!(st["subscribed"], true);
    assert_eq!(st["publicKey"], key["publicKey"]);
    // Subscribing again (a reload) keeps one subscription.
    post(&alice, &format!("{}/api/push/subscribe", env.base), body.clone()).await;
    assert_eq!(env.state.push.as_ref().unwrap().count("alice@lowmail.test"), 1);

    // Bob signs in on the same browser and turns them on: they are his now.
    let bob = sign_in(&env, "bob").await;
    let (_, st) = post(&bob, &format!("{}/api/push/status", env.base), json!({ "endpoint": endpoint })).await;
    assert_eq!(st["subscribed"], false);
    let (status, _) = post(&bob, &format!("{}/api/push/subscribe", env.base), body.clone()).await;
    assert_eq!(status, StatusCode::OK);
    let (_, st) = post(&alice, &format!("{}/api/push/status", env.base), json!({ "endpoint": endpoint })).await;
    assert_eq!(st["subscribed"], false);

    let (status, _) = post(&bob, &format!("{}/api/push/unsubscribe", env.base), json!({ "endpoint": endpoint })).await;
    assert_eq!(status, StatusCode::OK);
    let (_, st) = post(&bob, &format!("{}/api/push/status", env.base), json!({ "endpoint": endpoint })).await;
    assert_eq!(st["subscribed"], false);

    // Push services are public HTTPS servers; the keys must be real.
    for endpoint in ["http://push.example.net/x", "https://10.0.0.8/x", "https://127.0.0.1:1/x"] {
        let (status, err) = post(&alice, &format!("{}/api/push/subscribe", env.base), json!({ "endpoint": endpoint, "keys": keys })).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{endpoint}: {err}");
    }
    let (status, _) = post(
        &alice,
        &format!("{}/api/push/subscribe", env.base),
        json!({ "endpoint": "https://push.example.net/y", "keys": { "p256dh": B64.encode([4u8; 65]), "auth": B64.encode([0u8; 16]) } }),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
}

#[tokio::test]
async fn turned_off_on_the_server() {
    let env = start(false).await;
    let alice = sign_in(&env, "alice").await;
    let cfg: Value = alice.get(format!("{}/api/config", env.base)).send().await.unwrap().json().await.unwrap();
    assert_eq!(cfg["push"], false);
    let res = alice.get(format!("{}/api/push/key", env.base)).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::NOT_IMPLEMENTED);
}

#[tokio::test]
async fn service_worker_headers() {
    let env = start(true).await;
    let res = client().get(format!("{}/sw.js", env.base)).send().await.unwrap();
    if res.status() == StatusCode::OK {
        let h = res.headers();
        assert_eq!(h["cache-control"], "no-cache", "a new build must be found on the next visit");
        assert!(h["content-type"].to_str().unwrap().starts_with("text/javascript"));
        assert!(h["content-security-policy"].to_str().unwrap().contains("default-src 'self'"));
        assert!(h.get("service-worker-allowed").is_none(), "its scope stays the app's folder");
        let body = res.text().await.unwrap();
        assert!(body.contains("lowmail-shell-") && !body.contains("__LOWMAIL_"), "built with its version and file list");
    } else {
        // Without a built interface: missing, never the app page in its place.
        assert_eq!(res.status(), StatusCode::NOT_FOUND);
    }
}

/// A push service on this machine that hands over what it receives.
async fn fake_push_service() -> (String, mpsc::UnboundedReceiver<(HeaderMap, Bytes)>) {
    let (tx, rx) = mpsc::unbounded_channel();
    let app = axum::Router::new().route(
        "/push/{id}",
        axum::routing::post(move |headers: HeaderMap, body: Bytes| {
            let tx = tx.clone();
            async move {
                let _ = tx.send((headers, body));
                StatusCode::CREATED
            }
        }),
    );
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
    (format!("http://{addr}"), rx)
}

#[tokio::test]
async fn new_mail_is_pushed_encrypted() {
    let env = start(true).await;
    let push = env.state.push.as_ref().unwrap();
    push.allow_local_endpoints();
    let (service, mut received) = fake_push_service().await;

    let alice = sign_in(&env, "alice").await;
    let (private, auth, keys) = browser();
    let endpoint = format!("{service}/push/alice-phone");
    let (status, err) = post(
        &alice,
        &format!("{}/api/push/subscribe", env.base),
        json!({ "endpoint": endpoint, "keys": keys, "strings": { "one": "Nova mensagem", "many": "{n} mensagens novas", "noSubject": "(sem assunto)" } }),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{err}");
    // The watcher starts with the subscription (no tab, no event stream).
    tokio::time::sleep(Duration::from_millis(500)).await;

    let subject = format!("Proposta {}", rand::random::<u32>());
    env.mail.deliver(
        "alice@lowmail.test",
        "INBOX",
        format!("From: Carol <carol@example.com>\r\nTo: alice@lowmail.test\r\nSubject: {subject}\r\nMessage-ID: <push@example.com>\r\n\r\nOi!\r\n")
            .as_bytes(),
        &[],
    );
    let (headers, body) = tokio::time::timeout(Duration::from_secs(20), received.recv()).await.expect("a push arrived").unwrap();
    assert_eq!(headers["content-encoding"], "aes128gcm");
    assert_eq!(headers["topic"], "newmail");
    assert!(headers["ttl"].to_str().unwrap().parse::<u32>().unwrap() > 0);
    let authorization = headers["authorization"].to_str().unwrap();
    assert!(authorization.starts_with("vapid t=") && authorization.contains(&format!(", k={}", push.public_key())), "{authorization}");
    // The JWT is for this push service's origin.
    let token = authorization.trim_start_matches("vapid t=").split(',').next().unwrap();
    let claims: Value = serde_json::from_slice(&B64.decode(token.split('.').nth(1).unwrap()).unwrap()).unwrap();
    assert_eq!(claims["aud"], service);
    assert_eq!(claims["sub"], "mailto:postmaster@lowmail.test");

    assert!(!String::from_utf8_lossy(&body).contains(&subject), "the body is encrypted");
    let plain = lowmail_server::push::ece::decrypt(&body, &private, &auth).expect("the browser can decrypt it");
    let payload: Value = serde_json::from_slice(&plain).unwrap();
    assert_eq!(payload["title"], "Carol");
    assert_eq!(payload["body"], subject);
    assert_eq!(payload["folder"], "INBOX");
    assert_eq!(payload["account"], "alice@lowmail.test");
    assert!(payload["uid"].as_u64().unwrap() > 0);

    // With previews off, only "New message" leaves the server.
    let (status, _) = post(&alice, &format!("{}/api/rpc/settings.set", env.base), json!({ "settings": { "pushPreview": false } })).await;
    assert_eq!(status, StatusCode::OK);
    env.mail.deliver(
        "alice@lowmail.test",
        "INBOX",
        b"From: Dora <dora@example.com>\r\nTo: alice@lowmail.test\r\nSubject: Segredo\r\nMessage-ID: <push2@example.com>\r\n\r\nOi!\r\n",
        &[],
    );
    let (_, body) = tokio::time::timeout(Duration::from_secs(20), received.recv()).await.expect("a second push").unwrap();
    let payload: Value = serde_json::from_slice(&lowmail_server::push::ece::decrypt(&body, &private, &auth).unwrap()).unwrap();
    assert_eq!(payload["title"], "Nova mensagem");
    assert_eq!(payload["body"], "");
    assert!(!payload.to_string().contains("Segredo") && !payload.to_string().contains("Dora"));

    // Signing out ends the session: nothing is watched or pushed any more.
    post(&alice, &format!("{}/api/logout", env.base), json!({})).await;
    env.mail.deliver(
        "alice@lowmail.test",
        "INBOX",
        b"From: Eva <eva@example.com>\r\nTo: alice@lowmail.test\r\nSubject: Depois\r\nMessage-ID: <push3@example.com>\r\n\r\nOi!\r\n",
        &[],
    );
    assert!(tokio::time::timeout(Duration::from_secs(3), received.recv()).await.is_err(), "no push after the session ended");
}

#[tokio::test]
async fn ended_subscriptions_are_forgotten() {
    let env = start(true).await;
    let push = env.state.push.as_ref().unwrap();
    push.allow_local_endpoints();
    // A push service that says the subscription is gone.
    let app = axum::Router::new().route("/push/{id}", axum::routing::post(|| async { StatusCode::GONE }));
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });

    let alice = sign_in(&env, "alice").await;
    let (_, _, keys) = browser();
    let (status, _) =
        post(&alice, &format!("{}/api/push/subscribe", env.base), json!({ "endpoint": format!("http://{addr}/push/old"), "keys": keys }))
            .await;
    assert_eq!(status, StatusCode::OK);
    tokio::time::sleep(Duration::from_millis(500)).await;
    env.mail.deliver(
        "alice@lowmail.test",
        "INBOX",
        b"From: Carol <carol@example.com>\r\nTo: alice@lowmail.test\r\nSubject: Oi\r\nMessage-ID: <gone@example.com>\r\n\r\nOi!\r\n",
        &[],
    );
    let deadline = tokio::time::Instant::now() + Duration::from_secs(20);
    while push.count("alice@lowmail.test") > 0 {
        assert!(tokio::time::Instant::now() < deadline, "the subscription was not dropped");
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
}

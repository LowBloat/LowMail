//! "Sign in with …" on the web server, against the test mail server and its
//! stub authorization server (nothing leaves the machine).

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use lowmail_core::model::Security;
use lowmail_core::oauth::{Discovered, Provider, ProviderKind};
use lowmail_server::app::AppState;
use lowmail_server::config::{Config, MailCacheMode, ServerTemplate};
use lowmail_server::oauth::{WebOAuth, WebProvider};
use reqwest::StatusCode;
use reqwest::header::{LOCATION, SET_COOKIE};
use serde_json::Value;

struct Env {
    base: String,
    mail: lowmail_testserver::Server,
    state: Arc<AppState>,
}

async fn start(allowed: &str, oauth: bool) -> Env {
    let mail = lowmail_testserver::start(lowmail_testserver::Config {
        imap_port: 0,
        smtp_port: 0,
        sieve_port: 0,
        oauth: Some(lowmail_testserver::OAuthConfig { port: 0, ..Default::default() }),
        ..Default::default()
    })
    .await
    .unwrap();
    let tpl = |addr: SocketAddr| ServerTemplate { host: addr.ip().to_string(), port: addr.port(), security: Security::None };
    let dir = std::env::temp_dir().join(format!("lowmail-oauth-{}", rand::random::<u64>()));
    let config = Config {
        listen: "127.0.0.1:0".parse().unwrap(),
        data_dir: dir,
        imap: tpl(mail.imap_addr()),
        smtp: tpl(mail.smtp_addr()),
        sieve: Some(tpl(mail.sieve_addr())),
        accept_invalid_certs: false,
        default_domain: Some("lowmail.test".into()),
        allowed_domains: vec![allowed.into()],
        login_local_part: false,
        session_idle: Duration::from_secs(600),
        secure_cookies: Some(false),
        product_name: "LowMail".into(),
        trust_proxy: false,
        pool_size: 2,
        smtp_auth: true,
        web_push: false,
        push_contact: None,
        mail_cache: MailCacheMode::Off,
    };
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let base = format!("http://{}", listener.local_addr().unwrap());
    let web = oauth.then(|| {
        let issuer = mail.oauth_issuer().unwrap();
        // Endpoints come from the issuer's discovery document on first use.
        let endpoints = Discovered { auth_url: String::new(), token_url: String::new(), issuer: Some(issuer.clone()) };
        let scopes = ["openid", "email", "offline_access", lowmail_testserver::MAIL_SCOPE].map(String::from).to_vec();
        let mut provider = Provider::generic("Test provider", "lowmail-test", None, endpoints, scopes);
        provider.mail_scopes = vec![lowmail_testserver::MAIL_SCOPE.into()];
        WebOAuth::new(&base, vec![WebProvider::new(ProviderKind::Generic, None, provider, Some(issuer))]).unwrap()
    });
    let (router, state) = lowmail_server::build_with(config, web).unwrap();
    tokio::spawn(async move {
        axum::serve(listener, router.into_make_service_with_connect_info::<SocketAddr>()).await.unwrap();
    });
    Env { base, mail, state }
}

/// A browser that does not follow redirects, so each step can be checked.
fn browser() -> reqwest::Client {
    reqwest::Client::builder().cookie_store(true).redirect(reqwest::redirect::Policy::none()).build().unwrap()
}

fn location(res: &reqwest::Response) -> String {
    res.headers().get(LOCATION).expect("a redirect").to_str().unwrap().to_string()
}

fn cookies(res: &reqwest::Response) -> Vec<String> {
    res.headers().get_all(SET_COOKIE).iter().map(|v| v.to_str().unwrap().to_string()).collect()
}

/// Starts a sign-in: returns the provider URL and the pre-session cookie.
async fn begin(env: &Env, c: &reqwest::Client) -> (String, String) {
    let res = c.get(format!("{}/api/oauth/start?provider=generic&hint=alice", env.base)).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::FOUND);
    let set = cookies(&res);
    let cookie = set.iter().find(|c| c.starts_with("lowmail_oauth=")).expect("a pre-session cookie").clone();
    (location(&res), cookie)
}

async fn signed_in_as(env: &Env, c: &reqwest::Client) -> Option<String> {
    let res = c.get(format!("{}/api/session", env.base)).send().await.unwrap();
    if res.status() != StatusCode::OK {
        return None;
    }
    let body: Value = res.json().await.unwrap();
    body["account"]["email"].as_str().map(str::to_string)
}

fn with_param(url: &str, key: &str, value: &str) -> String {
    let mut u = reqwest::Url::parse(url).unwrap();
    let pairs: Vec<(String, String)> = u.query_pairs().filter(|(k, _)| k != key).map(|(k, v)| (k.into(), v.into())).collect();
    u.query_pairs_mut().clear().extend_pairs(pairs).append_pair(key, value);
    u.to_string()
}

#[tokio::test]
async fn buttons_only_when_configured() {
    let env = start("lowmail.test", true).await;
    let cfg: Value = browser().get(format!("{}/api/config", env.base)).send().await.unwrap().json().await.unwrap();
    assert_eq!(cfg["oauth"], serde_json::json!([{ "id": "generic", "name": "Test provider" }]));

    let off = start("lowmail.test", false).await;
    let cfg: Value = browser().get(format!("{}/api/config", off.base)).send().await.unwrap().json().await.unwrap();
    assert_eq!(cfg["oauth"], serde_json::json!([]));
    let res = browser().get(format!("{}/api/oauth/start?provider=generic", off.base)).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::NOT_FOUND);
    let res = browser().get(format!("{}/api/oauth/start?provider=google", env.base)).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::NOT_FOUND, "a provider that is not configured");
}

#[tokio::test]
async fn sign_in_with_the_provider() {
    let env = start("lowmail.test", true).await;
    let c = browser();
    let (to, cookie) = begin(&env, &c).await;
    let issuer = env.mail.oauth_issuer().unwrap();
    assert!(to.starts_with(&format!("{issuer}/authorize?")), "{to}");
    for part in ["code_challenge_method=S256", "code_challenge=", "state=", "nonce=", "login_hint=alice%40lowmail.test"] {
        assert!(to.contains(part), "{part} missing from {to}");
    }
    assert!(!to.contains("verifier"), "{to}");
    // The pre-session cookie: HttpOnly, Lax (the redirect back is cross-site), no token.
    assert!(cookie.contains("HttpOnly") && cookie.contains("SameSite=Lax") && cookie.contains("Path=/"), "{cookie}");
    assert_eq!(env.state.oauth.as_ref().unwrap().pending(), 1);

    let back = env.mail.approve_authorization(&to, "alice@lowmail.test", true).unwrap();
    assert!(back.starts_with(&format!("{}/api/oauth/callback?", env.base)), "{back}");
    let res = c.get(&back).send().await.unwrap();
    assert_eq!(res.status(), StatusCode::FOUND);
    assert_eq!(location(&res), format!("{}/", env.base), "back to the app, nothing in the URL");
    let set = cookies(&res);
    let session = set.iter().find(|c| c.starts_with("lowmail_session=")).expect("a session cookie");
    assert!(session.contains("HttpOnly") && session.contains("SameSite=Strict"), "{session}");
    assert!(set.iter().any(|c| c.starts_with("lowmail_oauth=;") || c.starts_with("lowmail_oauth=\"\"")), "the pre-session goes: {set:?}");
    assert_eq!(env.state.oauth.as_ref().unwrap().pending(), 0);
    assert_eq!(env.mail.token_requests(), 1, "one code exchange, no refresh yet");

    assert_eq!(signed_in_as(&env, &c).await.as_deref(), Some("alice@lowmail.test"));
    let res = c.post(format!("{}/api/rpc/folders.list", env.base)).header("x-lowmail", "1").send().await.unwrap();
    assert_eq!(res.status(), StatusCode::OK, "the mailbox opens with the token");

    // The same redirect again: the pre-session is gone.
    let c2 = browser();
    let res = c2.get(&back).send().await.unwrap();
    assert_eq!(location(&res), format!("{}/#oauth-error=oauthState", env.base));
    assert_eq!(signed_in_as(&env, &c2).await, None);

    // Password sign-in is unchanged next to it.
    let c3 = browser();
    let res = c3
        .post(format!("{}/api/login", env.base))
        .header("x-lowmail", "1")
        .json(&serde_json::json!({"email": "bob", "password": "bob"}))
        .send()
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::OK);
    assert_eq!(signed_in_as(&env, &c3).await.as_deref(), Some("bob@lowmail.test"));
}

#[tokio::test]
async fn wrong_state_or_missing_pre_session() {
    let env = start("lowmail.test", true).await;
    let c = browser();
    let (to, _) = begin(&env, &c).await;
    let back = env.mail.approve_authorization(&to, "alice@lowmail.test", true).unwrap();

    // Another browser (no pre-session cookie) cannot use the redirect.
    let other = browser();
    let res = other.get(&back).send().await.unwrap();
    assert_eq!(location(&res), format!("{}/#oauth-error=oauthState", env.base));
    assert_eq!(signed_in_as(&env, &other).await, None);

    // A tampered state fails, and spends the pre-session.
    let res = c.get(with_param(&back, "state", "forged")).send().await.unwrap();
    assert_eq!(location(&res), format!("{}/#oauth-error=oauthState", env.base));
    assert_eq!(signed_in_as(&env, &c).await, None);
    let res = c.get(&back).send().await.unwrap();
    assert_eq!(location(&res), format!("{}/#oauth-error=oauthState", env.base), "the pre-session works once");
    assert_eq!(env.mail.token_requests(), 0, "no code was exchanged");
}

#[tokio::test]
async fn refusals_come_back_as_codes() {
    let env = start("lowmail.test", true).await;

    // The user said no at the provider.
    let c = browser();
    let (to, _) = begin(&env, &c).await;
    let state = reqwest::Url::parse(&to).unwrap().query_pairs().find(|(k, _)| k == "state").unwrap().1.to_string();
    let denied = format!("{}/api/oauth/callback?error=access_denied&error_description=No&state={state}", env.base);
    let res = c.get(denied).send().await.unwrap();
    assert_eq!(location(&res), format!("{}/#oauth-error=oauthDenied", env.base));

    // Signed in, but without the mail permission.
    let c = browser();
    let (to, _) = begin(&env, &c).await;
    let back = env.mail.approve_authorization(&to, "alice@lowmail.test", false).unwrap();
    let res = c.get(&back).send().await.unwrap();
    assert_eq!(location(&res), format!("{}/#oauth-error=oauthScope", env.base));
    assert_eq!(signed_in_as(&env, &c).await, None);

    // Revoked at the provider between consent and sign-in: the mail server refuses the token.
    let c = browser();
    let (to, _) = begin(&env, &c).await;
    let back = env.mail.approve_authorization(&to, "alice@lowmail.test", true).unwrap();
    env.mail.set_token_lifetime(Duration::ZERO);
    let res = c.get(&back).send().await.unwrap();
    let to = location(&res);
    assert!(to.starts_with(&format!("{}/#oauth-error=oauth", env.base)), "{to}");
    assert_eq!(signed_in_as(&env, &c).await, None);
}

#[tokio::test]
async fn domains_this_server_does_not_handle() {
    let env = start("example.org", true).await;
    let c = browser();
    let res = c.get(format!("{}/api/oauth/start?provider=generic", env.base)).send().await.unwrap();
    let to = location(&res);
    let back = env.mail.approve_authorization(&to, "alice@lowmail.test", true).unwrap();
    let res = c.get(&back).send().await.unwrap();
    assert_eq!(location(&res), format!("{}/#oauth-error=oauthDomain", env.base));
    assert_eq!(signed_in_as(&env, &c).await, None);
}

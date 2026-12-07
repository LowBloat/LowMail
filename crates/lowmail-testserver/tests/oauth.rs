//! XOAUTH2 / OAUTHBEARER on IMAP, SMTP and ManageSieve, and the stub OAuth
//! authorization server.

mod common;

use std::time::Duration;

use base64::Engine as _;
use base64::engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD};
use common::*;
use lowmail_testserver::{Config, OAuthConfig, Server};
use sha2::Digest as _;
use tokio::io::{AsyncReadExt, AsyncWriteExt};

async fn oauth_server(secret: Option<&str>) -> Server {
    lowmail_testserver::start(Config {
        imap_port: 0,
        smtp_port: 0,
        sieve_port: 0,
        seed_demo_data: false,
        oauth: Some(OAuthConfig { client_secret: secret.map(str::to_string), ..OAuthConfig::default() }),
        ..Config::default()
    })
    .await
    .expect("server starts")
}

fn xoauth2(user: &str, token: &str) -> String {
    STANDARD.encode(format!("user={user}\x01auth=Bearer {token}\x01\x01"))
}

fn oauthbearer(user: &str, token: &str) -> String {
    STANDARD.encode(format!("n,a={user},\x01host=localhost\x01port=1\x01auth=Bearer {token}\x01\x01"))
}

fn json_status(challenge_b64: &str) -> String {
    let raw = STANDARD.decode(challenge_b64.trim()).unwrap();
    let v: serde_json::Value = serde_json::from_slice(&raw).unwrap();
    v["status"].as_str().unwrap().to_string()
}

#[tokio::test]
async fn imap_takes_tokens() {
    let server = oauth_server(None).await;
    let token = server.issue_token(ALICE, Duration::from_secs(60));
    let mut c = Raw::connect(server.imap_addr()).await;
    let greeting = c.line().await;
    assert!(greeting.contains("AUTH=XOAUTH2") && greeting.contains("AUTH=OAUTHBEARER"), "{greeting}");

    // A token for another user: the JSON error as a challenge, then NO.
    c.send(&format!("a1 AUTHENTICATE XOAUTH2 {}\r\n", xoauth2(BOB, &token))).await;
    let challenge = c.line().await;
    assert!(challenge.starts_with("+ "), "{challenge}");
    assert_eq!(json_status(&challenge[2..]), "invalid_token");
    c.send("\r\n").await;
    assert!(c.line().await.starts_with("a1 NO"));

    // Without an initial response.
    c.send("a2 AUTHENTICATE OAUTHBEARER\r\n").await;
    assert_eq!(c.line().await, "+ ");
    c.send(&format!("{}\r\n", oauthbearer(ALICE, &token))).await;
    assert!(c.line().await.starts_with("a2 OK"));
    c.send("a3 SELECT INBOX\r\n").await;
    assert!(c.until("a3 ").await.last().unwrap().starts_with("a3 OK"));
}

#[tokio::test]
async fn imap_refuses_expired_revoked_and_scopeless_tokens() {
    let server = oauth_server(None).await;
    let expired = server.issue_token(ALICE, Duration::ZERO);
    let mut c = Raw::connect(server.imap_addr()).await;
    c.line().await;
    c.send(&format!("a1 AUTHENTICATE XOAUTH2 {}\r\n", xoauth2(ALICE, &expired))).await;
    assert!(c.line().await.starts_with("+ "));
    c.send("\r\n").await;
    assert!(c.line().await.starts_with("a1 NO"));

    let revoked = server.issue_token(ALICE, Duration::from_secs(60));
    server.revoke_tokens(ALICE);
    c.send(&format!("a2 AUTHENTICATE XOAUTH2 {}\r\n", xoauth2(ALICE, &revoked))).await;
    assert!(c.line().await.starts_with("+ "));
    c.send("\r\n").await;
    assert!(c.line().await.starts_with("a2 NO"));

    // A token without the mail scope (unchecked on the consent page).
    let authorize = "http://stub/authorize?response_type=code&client_id=lowmail-test&redirect_uri=http%3A%2F%2F127.0.0.1%3A9%2F&state=s&scope=openid+mail&code_challenge=E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM&code_challenge_method=S256";
    let redirect = server.approve_authorization(authorize, ALICE, false).unwrap();
    let code = redirect.split("code=").nth(1).unwrap().split('&').next().unwrap().to_string();
    let answer = http(&server, "POST", "/token", &format!("grant_type=authorization_code&code={code}&redirect_uri=http%3A%2F%2F127.0.0.1%3A9%2F&client_id=lowmail-test&code_verifier=dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk")).await;
    let v: serde_json::Value = serde_json::from_str(&answer.1).unwrap();
    assert_eq!(v["scope"], "openid");
    c.send(&format!("a3 AUTHENTICATE OAUTHBEARER {}\r\n", oauthbearer(ALICE, v["access_token"].as_str().unwrap()))).await;
    let challenge = c.line().await;
    assert_eq!(json_status(&challenge[2..]), "insufficient_scope");
    c.send("AQ==\r\n").await;
    assert!(c.line().await.starts_with("a3 NO"));
}

#[tokio::test]
async fn smtp_takes_tokens() {
    let server = oauth_server(None).await;
    let token = server.issue_token(ALICE, Duration::from_secs(60));
    let mut c = Raw::connect(server.smtp_addr()).await;
    c.line().await;
    c.send("EHLO test\r\n").await;
    let ehlo = c.until("250 ").await.join("\n");
    assert!(ehlo.contains("AUTH PLAIN LOGIN XOAUTH2 OAUTHBEARER"), "{ehlo}");
    c.send(&format!("AUTH XOAUTH2 {}\r\n", xoauth2(ALICE, "nope"))).await;
    let challenge = c.line().await;
    assert!(challenge.starts_with("334 "));
    assert_eq!(json_status(&challenge[4..]), "invalid_token");
    c.send("\r\n").await;
    assert!(c.line().await.starts_with("535"));
    c.send(&format!("AUTH OAUTHBEARER {}\r\n", oauthbearer(ALICE, &token))).await;
    assert!(c.line().await.starts_with("235"));
}

#[tokio::test]
async fn sieve_takes_tokens() {
    let server = oauth_server(None).await;
    let token = server.issue_token(ALICE, Duration::from_secs(60));
    let mut c = Raw::connect(server.sieve_addr()).await;
    let greeting = c.until("OK").await;
    assert!(greeting.contains(&"\"SASL\" \"PLAIN XOAUTH2 OAUTHBEARER\"".to_owned()));
    c.send(&format!("AUTHENTICATE \"XOAUTH2\" \"{}\"\r\n", xoauth2(ALICE, "bad"))).await;
    let challenge = c.line().await;
    assert!(challenge.starts_with('"'));
    assert_eq!(json_status(challenge.trim_matches('"')), "invalid_token");
    c.send("\"\"\r\n").await;
    assert!(c.line().await.starts_with("NO"));
    c.send(&format!("AUTHENTICATE \"OAUTHBEARER\" \"{}\"\r\n", oauthbearer(ALICE, &token))).await;
    assert!(c.line().await.starts_with("OK"));
    c.send("LISTSCRIPTS\r\n").await;
    assert!(c.line().await.starts_with("OK"));
}

/// One HTTP request to the stub: `(status, body)`, plus the Location header.
async fn http_full(server: &Server, method: &str, path: &str, body: &str) -> (u16, String, Option<String>) {
    let issuer = server.oauth_issuer().unwrap();
    let addr = issuer.trim_start_matches("http://");
    let mut s = tokio::net::TcpStream::connect(addr).await.unwrap();
    let req = format!(
        "{method} {path} HTTP/1.1\r\nHost: {addr}\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: {}\r\n\r\n{body}",
        body.len()
    );
    s.write_all(req.as_bytes()).await.unwrap();
    let mut out = String::new();
    tokio::time::timeout(TIMEOUT, s.read_to_string(&mut out)).await.unwrap().unwrap();
    let (head, body) = out.split_once("\r\n\r\n").unwrap();
    let status = head.split(' ').nth(1).unwrap().parse().unwrap();
    let location = head.lines().find_map(|l| l.strip_prefix("Location: ")).map(str::to_string);
    (status, body.to_string(), location)
}

async fn http(server: &Server, method: &str, path: &str, body: &str) -> (u16, String) {
    let (status, body, _) = http_full(server, method, path, body).await;
    (status, body)
}

fn token_form(code: &str, verifier: &str, extra: &str) -> String {
    format!(
        "grant_type=authorization_code&code={code}&redirect_uri=http%3A%2F%2F127.0.0.1%3A9%2Fcb&client_id=lowmail-test&code_verifier={verifier}{extra}"
    )
}

#[tokio::test]
async fn stub_runs_the_code_flow_with_pkce() {
    let server = oauth_server(Some("s3cret")).await;
    let issuer = server.oauth_issuer().unwrap();
    let (status, body) = http(&server, "GET", "/.well-known/openid-configuration", "").await;
    assert_eq!(status, 200);
    let doc: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_eq!(doc["issuer"], issuer.as_str());
    assert_eq!(doc["token_endpoint"], format!("{issuer}/token"));

    let verifier = "a".repeat(43) + "-verifier";
    let challenge = URL_SAFE_NO_PAD.encode(sha2::Sha256::digest(verifier.as_bytes()));
    let query = format!(
        "response_type=code&client_id=lowmail-test&redirect_uri=http%3A%2F%2F127.0.0.1%3A9%2Fcb&state=st8&nonce=n0&scope=openid+email+mail&code_challenge={challenge}&code_challenge_method=S256&login_hint=alice%40lowmail.test"
    );
    // The sign-in page, then the user's answer.
    let (status, page) = http(&server, "GET", &format!("/authorize?{query}"), "").await;
    assert_eq!(status, 200);
    assert!(page.contains("value=\"alice@lowmail.test\""));
    let id = page.split("name=\"request\" value=\"").nth(1).unwrap().split('"').next().unwrap();
    let (status, _, location) =
        http_full(&server, "POST", "/authorize", &format!("request={id}&email=alice%40lowmail.test&mail=on&decision=allow")).await;
    assert_eq!(status, 302);
    let location = location.unwrap();
    assert!(location.starts_with("http://127.0.0.1:9/cb?code=") && location.ends_with("&state=st8"), "{location}");
    let code = location.split("code=").nth(1).unwrap().split('&').next().unwrap();

    // Without the secret, then with a wrong verifier: refused (and the code
    // is spent by the second attempt).
    assert_eq!(http(&server, "POST", "/token", &token_form(code, &verifier, "")).await.0, 401);
    let (status, body) =
        http(&server, "POST", "/token", &token_form(code, "wrong-verifier-wrong-verifier-wrong-verifier", "&client_secret=s3cret")).await;
    assert_eq!((status, body.contains("invalid_grant")), (400, true));
    assert_eq!(http(&server, "POST", "/token", &token_form(code, &verifier, "&client_secret=s3cret")).await.0, 400);

    // A new sign-in, done right.
    let (_, page) = http(&server, "GET", &format!("/authorize?{query}"), "").await;
    let id = page.split("name=\"request\" value=\"").nth(1).unwrap().split('"').next().unwrap();
    let (_, _, location) =
        http_full(&server, "POST", "/authorize", &format!("request={id}&email=alice%40lowmail.test&mail=on&decision=allow")).await;
    let code = location.unwrap().split("code=").nth(1).unwrap().split('&').next().unwrap().to_string();
    let (status, body) = http(&server, "POST", "/token", &token_form(&code, &verifier, "&client_secret=s3cret")).await;
    assert_eq!(status, 200, "{body}");
    let grant: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_eq!(grant["token_type"], "Bearer");
    let claims = grant["id_token"].as_str().unwrap().split('.').nth(1).unwrap();
    let claims: serde_json::Value = serde_json::from_slice(&URL_SAFE_NO_PAD.decode(claims).unwrap()).unwrap();
    assert_eq!(
        (claims["email"].as_str(), claims["nonce"].as_str(), claims["aud"].as_str()),
        (Some(ALICE), Some("n0"), Some("lowmail-test"))
    );

    // Refresh tokens rotate: the old one stops working.
    let refresh = grant["refresh_token"].as_str().unwrap();
    let form = format!("grant_type=refresh_token&refresh_token={refresh}&client_id=lowmail-test&client_secret=s3cret");
    let (status, body) = http(&server, "POST", "/token", &form).await;
    assert_eq!(status, 200);
    let next: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_ne!(next["refresh_token"], grant["refresh_token"]);
    assert_eq!(http(&server, "POST", "/token", &form).await.0, 400);
    // Revoked: refresh fails.
    server.revoke_tokens(ALICE);
    let form = format!(
        "grant_type=refresh_token&refresh_token={}&client_id=lowmail-test&client_secret=s3cret",
        next["refresh_token"].as_str().unwrap()
    );
    let (status, body) = http(&server, "POST", "/token", &form).await;
    assert_eq!((status, body.contains("invalid_grant")), (400, true));
}

#[tokio::test]
async fn stub_reports_denial_and_bad_requests() {
    let server = oauth_server(None).await;
    let good = "response_type=code&client_id=lowmail-test&redirect_uri=http%3A%2F%2F127.0.0.1%3A9%2F&state=xyz&scope=openid&code_challenge=E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM&code_challenge_method=S256";
    let (_, page) = http(&server, "GET", &format!("/authorize?{good}"), "").await;
    let id = page.split("name=\"request\" value=\"").nth(1).unwrap().split('"').next().unwrap();
    let (status, _, location) = http_full(&server, "POST", "/authorize", &format!("request={id}&email=&decision=deny")).await;
    assert_eq!((status, location.as_deref()), (302, Some("http://127.0.0.1:9/?error=access_denied&state=xyz")));
    // No PKCE, or another client: a page, never a redirect.
    for bad in [good.replace("&code_challenge_method=S256", "&code_challenge_method=plain"), good.replace("lowmail-test", "other")] {
        let (status, _, location) = http_full(&server, "GET", &format!("/authorize?{bad}"), "").await;
        assert_eq!((status, location), (400, None));
    }
    // An unknown account stays on the page.
    let (_, page) = http(&server, "GET", &format!("/authorize?{good}"), "").await;
    let id = page.split("name=\"request\" value=\"").nth(1).unwrap().split('"').next().unwrap();
    let (status, page, _) =
        http_full(&server, "POST", "/authorize", &format!("request={id}&email=eve%40lowmail.test&decision=allow")).await;
    assert_eq!(status, 200);
    assert!(page.contains("Unknown account"));
}

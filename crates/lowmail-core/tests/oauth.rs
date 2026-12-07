//! OAuth sign-in against the test server's stub authorization server:
//! discovery, the code flow with PKCE, the ID token, XOAUTH2/OAUTHBEARER on
//! IMAP, SMTP and ManageSieve, and token refresh.

use std::sync::Arc;
use std::time::Duration;

use lowmail_core::model::*;
use lowmail_core::oauth::{self, AuthRequest, Credentials, Grant, Provider, TokenSource, codes};
use lowmail_core::service::MailClient;
use lowmail_core::store::Store;
use lowmail_core::{ErrorKind, sieve, smtp};
use lowmail_testserver::{Config, OAuthConfig, Server};
use parking_lot::Mutex;

const ALICE: &str = "alice@lowmail.test";
const BOB: &str = "bob@lowmail.test";

async fn server() -> Server {
    lowmail_testserver::start(Config {
        imap_port: 0,
        smtp_port: 0,
        sieve_port: 0,
        oauth: Some(OAuthConfig { client_secret: Some("stub-secret".into()), ..OAuthConfig::default() }),
        ..Config::default()
    })
    .await
    .unwrap()
}

fn account(server: &Server) -> AccountConfig {
    let ep = |addr: std::net::SocketAddr| Endpoint {
        host: addr.ip().to_string(),
        port: addr.port(),
        security: Security::None,
        accept_invalid_certs: false,
    };
    AccountConfig {
        id: ALICE.into(),
        label: String::new(),
        name: "Alice".into(),
        email: ALICE.into(),
        username: ALICE.into(),
        imap: ep(server.imap_addr()),
        smtp: ep(server.smtp_addr()),
        sieve: Some(ep(server.sieve_addr())),
        smtp_auth: true,
    }
}

async fn provider(server: &Server) -> Provider {
    let endpoints = oauth::discover(&server.oauth_issuer().unwrap()).await.unwrap();
    let mut p = Provider::generic(
        "Stub",
        "lowmail-test",
        Some("stub-secret".into()),
        endpoints,
        vec!["openid".into(), "email".into(), lowmail_testserver::MAIL_SCOPE.into()],
    );
    p.mail_scopes = vec![lowmail_testserver::MAIL_SCOPE.into()];
    p
}

fn param(url: &str, name: &str) -> Option<String> {
    let url = url::Url::parse(url).unwrap();
    url.query_pairs().find(|(k, _)| k == name).map(|(_, v)| v.into_owned())
}

/// The whole sign-in: request, approval at the stub, code exchange.
async fn sign_in(server: &Server, provider: &Provider, mail: bool) -> (AuthRequest, Grant) {
    let request = AuthRequest::new(provider, "http://127.0.0.1:9/", Some(ALICE)).unwrap();
    let redirect = server.approve_authorization(&request.url, ALICE, mail).unwrap();
    request.check_state(param(&redirect, "state").as_deref()).unwrap();
    let grant = oauth::exchange_code(provider, &request, &param(&redirect, "code").unwrap()).await.unwrap();
    (request, grant)
}

fn source(provider: Provider, grant: &Grant) -> Arc<TokenSource> {
    Arc::new(TokenSource::new(provider, grant.refresh_token.clone().unwrap_or_default(), Some(grant)))
}

#[tokio::test]
async fn signs_in_reads_sends_and_filters_with_tokens() {
    let server = server().await;
    let provider = provider(&server).await;
    let (request, grant) = sign_in(&server, &provider, true).await;
    grant.check_scopes(&provider).unwrap();
    let who = oauth::signed_in(&provider, grant.id_token.as_deref().unwrap(), Some(&request.nonce)).unwrap();
    assert_eq!(who.email, ALICE);
    // The nonce of another request does not fit.
    assert!(oauth::signed_in(&provider, grant.id_token.as_deref().unwrap(), Some("other")).is_err());

    let credentials = Credentials::OAuth(source(provider, &grant));
    let store = Arc::new(Store::memory().unwrap());
    let client = MailClient::sign_in(account(&server), credentials.clone(), store, ALICE.into(), 2, None).await.unwrap();
    assert_eq!(client.password(), "");
    let folders = client.folders(true).await.unwrap();
    assert!(folders.iter().any(|f| f.path == "INBOX"));

    let raw = b"From: alice@lowmail.test\r\nTo: bob@lowmail.test\r\nSubject: token mail\r\n\r\nHi\r\n";
    smtp::send(&account(&server), &credentials, ALICE, &[BOB.into()], raw).await.unwrap();
    let filters = sieve::load(&account(&server), &credentials).await.unwrap();
    assert!(filters.filters.rules.is_empty());
    // One code exchange, no refresh: the first access token was enough.
    assert_eq!(server.token_requests(), 1);
}

#[tokio::test]
async fn refreshes_before_expiry_once_for_everyone_and_saves_rotated_tokens() {
    let server = server().await;
    let provider = provider(&server).await;
    let (_, grant) = sign_in(&server, &provider, true).await;
    let rotated: Arc<Mutex<Vec<String>>> = Arc::default();
    let seen = rotated.clone();
    // An access token about to expire is refreshed before use.
    let nearly = Grant { expires_in: 30, ..grant.clone() };
    let source = Arc::new(
        TokenSource::new(provider.clone(), grant.refresh_token.clone().unwrap(), Some(&nearly))
            .on_rotate(Arc::new(move |t: &str| seen.lock().push(t.to_string()))),
    );
    let before = server.token_requests();
    let tokens = futures::future::join_all((0..5).map(|_| source.access_token())).await;
    let tokens: Vec<String> = tokens.into_iter().map(Result::unwrap).collect();
    assert!(tokens.iter().all(|t| *t == tokens[0]) && tokens[0] != grant.access_token);
    assert_eq!(server.token_requests(), before + 1, "five callers, one refresh");
    // The stub rotates refresh tokens: the new one was handed over.
    assert_eq!(rotated.lock().len(), 1);
    assert_ne!(rotated.lock()[0], grant.refresh_token.clone().unwrap());
    // Still fresh: no request.
    source.access_token().await.unwrap();
    assert_eq!(server.token_requests(), before + 1);
}

#[tokio::test]
async fn a_refused_token_is_refreshed_and_tried_once_more() {
    let server = server().await;
    let provider = provider(&server).await;
    let (_, grant) = sign_in(&server, &provider, true).await;
    // The provider thinks the token is valid for an hour, the server does
    // not know it (revoked early, say).
    let stale = Grant { access_token: "at-unknown".into(), ..grant.clone() };
    let credentials = Credentials::OAuth(source(provider.clone(), &stale));
    let before = server.token_requests();
    let store = Arc::new(Store::memory().unwrap());
    let client = MailClient::sign_in(account(&server), credentials, store, ALICE.into(), 1, None).await.unwrap();
    assert_eq!(server.token_requests(), before + 1);
    client.folders(true).await.unwrap();

    // SMTP goes the same way (lettre gives up on the error challenge).
    let stale = Grant { access_token: "at-unknown".into(), refresh_token: None, ..grant.clone() };
    let fresh = sign_in(&server, &provider, true).await.1;
    let credentials = Credentials::OAuth(Arc::new(TokenSource::new(provider.clone(), fresh.refresh_token.unwrap(), Some(&stale))));
    let raw = b"From: alice@lowmail.test\r\nTo: bob@lowmail.test\r\nSubject: retry\r\n\r\nHi\r\n";
    smtp::send(&account(&server), &credentials, ALICE, &[BOB.into()], raw).await.unwrap();
    // And ManageSieve.
    let credentials = Credentials::OAuth(source(
        provider.clone(),
        &Grant { access_token: "at-unknown".into(), ..sign_in(&server, &provider, true).await.1 },
    ));
    sieve::load(&account(&server), &credentials).await.unwrap();
}

#[tokio::test]
async fn revoked_consent_and_missing_scopes_are_explained() {
    let server = server().await;
    let provider = provider(&server).await;
    let (_, grant) = sign_in(&server, &provider, true).await;
    server.revoke_tokens(ALICE);
    let credentials = Credentials::OAuth(source(provider.clone(), &grant));
    let store = Arc::new(Store::memory().unwrap());
    let err = MailClient::sign_in(account(&server), credentials, store.clone(), ALICE.into(), 1, None).await.err().unwrap();
    assert_eq!((err.kind, err.code.as_deref()), (ErrorKind::Auth, Some(codes::REVOKED)));

    // The mail permission unchecked at the consent page.
    let (_, narrow) = sign_in(&server, &provider, false).await;
    assert_eq!(narrow.check_scopes(&provider).unwrap_err().code.as_deref(), Some(codes::SCOPE));
    let before = server.token_requests();
    let credentials = Credentials::OAuth(source(provider.clone(), &narrow));
    let err = MailClient::sign_in(account(&server), credentials, store, ALICE.into(), 1, None).await.err().unwrap();
    assert_eq!(err.code.as_deref(), Some(codes::SCOPE));
    // Not worth a refresh: the permission is missing, not the token.
    assert_eq!(server.token_requests(), before);
}

#[tokio::test]
async fn passwords_still_work_beside_tokens() {
    let server = server().await;
    let store = Arc::new(Store::memory().unwrap());
    let client = MailClient::connect(account(&server), "alice".into(), store.clone(), ALICE.into(), 1).await.unwrap();
    client.folders(true).await.unwrap();
    let err = MailClient::connect(account(&server), "wrong".into(), store, ALICE.into(), 1).await.err().unwrap();
    assert_eq!((err.kind, err.code), (ErrorKind::Auth, None));
    // A token is no password.
    let token = server.issue_token(ALICE, Duration::from_secs(60));
    let store = Arc::new(Store::memory().unwrap());
    assert!(MailClient::connect(account(&server), token, store, ALICE.into(), 1).await.is_err());
}

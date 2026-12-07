use base64::Engine as _;
use serde_json::json;

use super::*;

fn jwt(claims: Value) -> String {
    let enc = |v: &Value| base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(serde_json::to_vec(v).unwrap());
    format!("{}.{}.sig", enc(&json!({"alg": "RS256"})), enc(&claims))
}

fn generic() -> Provider {
    Provider::generic(
        "Company",
        "client-1",
        None,
        Discovered {
            auth_url: "https://id.example.com/auth".into(),
            token_url: "https://id.example.com/token".into(),
            issuer: Some("https://id.example.com".into()),
        },
        vec![],
    )
}

#[test]
fn authorization_request_carries_pkce_state_and_nonce() {
    let provider = Provider::google("abc.apps.googleusercontent.com", Some("not-secret".into()));
    let req = AuthRequest::new(&provider, "http://127.0.0.1:5555/", Some("ana@gmail.com")).unwrap();
    let url = Url::parse(&req.url).unwrap();
    assert_eq!(url.host_str(), Some("accounts.google.com"));
    let q: std::collections::HashMap<String, String> = url.query_pairs().into_owned().collect();
    assert_eq!(q["response_type"], "code");
    assert_eq!(q["client_id"], "abc.apps.googleusercontent.com");
    assert_eq!(q["redirect_uri"], "http://127.0.0.1:5555/");
    assert_eq!(q["code_challenge_method"], "S256");
    assert_eq!(q["code_challenge"], pkce::challenge(&req.verifier));
    assert_eq!(q["state"], req.state);
    assert_eq!(q["nonce"], req.nonce);
    assert_eq!(q["login_hint"], "ana@gmail.com");
    assert_eq!(q["access_type"], "offline");
    assert!(q["scope"].split(' ').any(|s| s == GOOGLE_MAIL_SCOPE));
    // Neither the verifier nor the secret is in the URL.
    assert!(!req.url.contains(&req.verifier));
    assert!(!req.url.contains("not-secret"));
    // Each request is new.
    let other = AuthRequest::new(&provider, "http://127.0.0.1:5555/", None).unwrap();
    assert_ne!(other.state, req.state);
    assert_ne!(other.verifier, req.verifier);
    assert!(!other.url.contains("login_hint"));
}

#[test]
fn state_is_checked() {
    let req = AuthRequest::new(&generic(), "https://mail.example.com/api/oauth/callback", None).unwrap();
    assert!(req.check_state(Some(&req.state)).is_ok());
    let err = req.check_state(Some("forged")).unwrap_err();
    assert_eq!(err.code.as_deref(), Some(codes::STATE));
    assert!(req.check_state(None).is_err());
    assert!(req.check_state(Some("")).is_err());
}

#[test]
fn debug_output_hides_secrets() {
    let provider = Provider::microsoft("cid", Some("s3cret".into()), "");
    assert!(!format!("{provider:?}").contains("s3cret"));
    let req = AuthRequest::new(&provider, "http://127.0.0.1:1/", None).unwrap();
    let shown = format!("{req:?}");
    assert!(!shown.contains(&req.verifier) && !shown.contains(&req.state));
    let grant = Grant { access_token: "at-123".into(), refresh_token: Some("rt-456".into()), ..Default::default() };
    let shown = format!("{grant:?}");
    assert!(!shown.contains("at-123") && !shown.contains("rt-456"));
    let creds = Credentials::from("hunter2");
    assert!(!format!("{creds:?}").contains("hunter2"));
    // Never serialized either.
    assert!(!serde_json::to_string(&provider).unwrap().contains("s3cret"));
}

#[test]
fn endpoints_must_be_https_except_on_this_machine() {
    assert!(check_endpoint("https://id.example.com/token").is_ok());
    assert!(check_endpoint("http://127.0.0.1:8080/token").is_ok());
    assert!(check_endpoint("http://localhost/token").is_ok());
    assert!(check_endpoint("http://[::1]:9/token").is_ok());
    assert!(check_endpoint("http://id.example.com/token").is_err());
    assert!(check_endpoint("https://user:pw@id.example.com/token").is_err());
    assert!(check_endpoint("ftp://id.example.com").is_err());
    assert!(Provider { client_id: " ".into(), ..generic() }.validate().is_err());
}

#[test]
fn microsoft_tenant_and_scopes() {
    let p = Provider::microsoft("cid", None, "contoso.onmicrosoft.com");
    assert_eq!(p.auth_url, "https://login.microsoftonline.com/contoso.onmicrosoft.com/oauth2/v2.0/authorize");
    assert!(p.scopes.contains(&"offline_access".to_string()));
    assert_eq!(Provider::microsoft("cid", None, " ").token_url, "https://login.microsoftonline.com/common/oauth2/v2.0/token");
    let servers = mail_servers(ProviderKind::Microsoft, "Ana@Contoso.com").unwrap();
    assert_eq!((servers.imap.host.as_str(), servers.smtp.port, servers.sieve.is_none()), ("outlook.office365.com", 587, true));
    assert_eq!(servers.username, "ana@contoso.com");
    assert!(mail_servers(ProviderKind::Generic, "a@b.c").is_none());
}

#[test]
fn grants_are_parsed_and_scopes_checked() {
    let g = Grant::parse(br#"{"access_token":"at","token_type":"Bearer","expires_in":"1800","refresh_token":"rt","scope":"openid https://mail.google.com/"}"#)
        .unwrap();
    assert_eq!((g.access_token.as_str(), g.expires_in, g.refresh_token.as_deref()), ("at", 1800, Some("rt")));
    let google = Provider::google("cid", None);
    assert!(g.check_scopes(&google).is_ok());
    let narrow = Grant { scope: Some("openid email".into()), ..g.clone() };
    assert_eq!(narrow.check_scopes(&google).unwrap_err().code.as_deref(), Some(codes::SCOPE));
    // No scope in the answer: nothing to check.
    assert!(Grant { scope: None, ..g }.check_scopes(&google).is_ok());
    assert!(Grant::parse(br#"{"token_type":"Bearer"}"#).is_err());
    assert!(Grant::parse(br#"{"access_token":"x","token_type":"mac"}"#).is_err());
    assert_eq!(Grant::parse(br#"{"access_token":"x"}"#).unwrap().expires_in, DEFAULT_LIFETIME);
}

#[test]
fn id_tokens_give_the_address() {
    let p = generic();
    let exp = chrono::Utc::now().timestamp() + 600;
    let good =
        json!({"iss": "https://id.example.com", "aud": "client-1", "exp": exp, "nonce": "n1", "email": "Ana@Example.com", "name": "Ana"});
    let who = signed_in(&p, &jwt(good.clone()), Some("n1")).unwrap();
    assert_eq!(who, SignedIn { email: "ana@example.com".into(), name: Some("Ana".into()) });
    // Audience as a list.
    let mut list = good.clone();
    list["aud"] = json!(["other", "client-1"]);
    assert!(signed_in(&p, &jwt(list), Some("n1")).is_ok());

    let broken = |key: &str, value: Value| {
        let mut c = good.clone();
        c[key] = value;
        signed_in(&p, &jwt(c), Some("n1")).unwrap_err()
    };
    assert_eq!(broken("aud", json!("someone-else")).detail.as_deref(), Some("audience"));
    assert_eq!(broken("exp", json!(1000)).detail.as_deref(), Some("expired"));
    assert_eq!(broken("nonce", json!("n2")).detail.as_deref(), Some("nonce"));
    assert_eq!(broken("iss", json!("https://evil.example.com")).detail.as_deref(), Some("issuer"));
    assert_eq!(broken("email", json!("not an address")).code.as_deref(), Some(codes::NO_EMAIL));
    assert_eq!(broken("email_verified", json!(false)).code.as_deref(), Some(codes::NO_EMAIL));
    assert!(signed_in(&p, "garbage", None).is_err());

    // Microsoft: any tenant's issuer, and the user name when there is no `email`.
    let ms = Provider::microsoft("client-1", None, "common");
    let claims = json!({"iss": "https://login.microsoftonline.com/9188040d-6c67-4c5b-b112-36a304b66dad/v2.0", "aud": "client-1", "exp": exp, "nonce": "n", "preferred_username": "bo@contoso.com"});
    assert_eq!(signed_in(&ms, &jwt(claims), Some("n")).unwrap().email, "bo@contoso.com");
    let google = Provider::google("client-1", None);
    let claims =
        json!({"iss": "https://login.microsoftonline.com/x/v2.0", "aud": "client-1", "exp": exp, "nonce": "n", "email": "a@gmail.com"});
    assert!(signed_in(&google, &jwt(claims), Some("n")).is_err());
}

#[test]
fn provider_errors_at_the_redirect() {
    assert_eq!(authorization_error("access_denied", Some("The user said no")).code.as_deref(), Some(codes::DENIED));
    let e = authorization_error("server_error", Some("bad\r\nthing"));
    assert_eq!(e.code.as_deref(), Some(codes::FAILED));
    assert!(!e.detail.unwrap().contains('\n'));
}

#[test]
fn refusals_explain_themselves() {
    let scope = sasl::SaslError { status: "403".into(), scope: None };
    assert_eq!(refused("mail server", Some(&scope), "AUTHENTICATE failed").code.as_deref(), Some(codes::SCOPE));
    assert_eq!(
        refused("mail server", None, "[ALERT] Your account is not enabled for IMAP use.").code.as_deref(),
        Some(codes::IMAP_DISABLED)
    );
    let plain = refused("mail server", Some(&sasl::SaslError { status: "400".into(), scope: None }), "Invalid credentials");
    assert_eq!((plain.kind, plain.code.as_deref()), (ErrorKind::Auth, Some(codes::REJECTED)));
}

#[test]
fn provider_kinds() {
    assert_eq!(ProviderKind::parse("Gmail"), Some(ProviderKind::Google));
    assert_eq!(ProviderKind::parse("office365"), Some(ProviderKind::Microsoft));
    assert_eq!(ProviderKind::parse("oidc"), Some(ProviderKind::Generic));
    assert_eq!(ProviderKind::parse("yahoo"), None);
    assert_eq!(ProviderKind::Microsoft.id(), "microsoft");
}

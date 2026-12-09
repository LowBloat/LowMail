//! `lowmail`: the LowMail webmail server.
//!
//!   lowmail serve        run the server (default)
//!   lowmail healthcheck  exit 0 when the local server answers
//!   lowmail demo         run with a built-in test mail server (needs the `demo` feature)

use std::time::Duration;

use anyhow::Context;
use lowmail_server::config::Config;
use lowmail_server::serve;
use tracing_subscriber::EnvFilter;

#[tokio::main]
async fn main() -> anyhow::Result<()> {
    tracing_subscriber::fmt().with_env_filter(EnvFilter::try_from_env("LOWMAIL_LOG").unwrap_or_else(|_| EnvFilter::new("info"))).init();
    let command = std::env::args().nth(1).unwrap_or_else(|| "serve".into());
    match command.as_str() {
        "serve" => serve(Config::from_env()?).await,
        "healthcheck" => healthcheck().await,
        "demo" => demo().await,
        "check" => check().await,
        "--version" | "-V" | "version" => {
            println!("lowmail {}", env!("CARGO_PKG_VERSION"));
            Ok(())
        }
        _ => {
            eprintln!(
                "usage: lowmail [serve|check|healthcheck|demo|version]\n  lowmail check <address> [--send-to <address>]   test an account against the configured servers\nSettings come from LOWMAIL_* environment variables (see README)."
            );
            std::process::exit(2);
        }
    }
}

/// `lowmail check <address> [--send-to <address>]`. The password comes from
/// LOWMAIL_CHECK_PASSWORD or is asked without echo.
async fn check() -> anyhow::Result<()> {
    let args: Vec<String> = std::env::args().skip(2).collect();
    let mut email = None;
    let mut send_to = None;
    let mut i = 0;
    while i < args.len() {
        if args[i] == "--send-to" {
            send_to = args.get(i + 1).cloned();
            i += 2;
        } else {
            email = Some(args[i].clone());
            i += 1;
        }
    }
    let email = match email {
        Some(e) => e,
        None => {
            eprint!("E-mail address: ");
            let mut line = String::new();
            std::io::stdin().read_line(&mut line)?;
            line.trim().to_string()
        }
    };
    let password = match std::env::var("LOWMAIL_CHECK_PASSWORD") {
        Ok(p) if !p.is_empty() => p,
        _ => rpassword::prompt_password(format!("Password for {email}: ")).context("reading the password")?,
    };
    let ok = lowmail_server::check::run(Config::from_env()?, &email, password, send_to).await;
    std::process::exit(if ok { 0 } else { 1 });
}

async fn healthcheck() -> anyhow::Result<()> {
    let listen = std::env::var("LOWMAIL_LISTEN").unwrap_or_else(|_| "127.0.0.1:8480".into());
    let port = listen.rsplit(':').next().unwrap_or("8480");
    let mut stream = tokio::time::timeout(Duration::from_secs(3), tokio::net::TcpStream::connect(format!("127.0.0.1:{port}")))
        .await
        .context("timeout")??;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    stream.write_all(b"GET /healthz HTTP/1.0\r\nHost: localhost\r\n\r\n").await?;
    let mut buf = Vec::new();
    stream.read_to_end(&mut buf).await?;
    if String::from_utf8_lossy(&buf).starts_with("HTTP/1.0 200") || String::from_utf8_lossy(&buf).starts_with("HTTP/1.1 200") {
        Ok(())
    } else {
        anyhow::bail!("unhealthy")
    }
}

#[cfg(feature = "demo")]
async fn demo() -> anyhow::Result<()> {
    let mail = lowmail_testserver::start(demo_mail_config()?).await?;
    let set = |k: &str, v: String| {
        if std::env::var(format!("LOWMAIL_{k}")).is_err() {
            // SAFETY: single-threaded at this point of start-up for these variables.
            unsafe { std::env::set_var(format!("LOWMAIL_{k}"), v) };
        }
    };
    set("IMAP_HOST", mail.imap_addr().ip().to_string());
    set("IMAP_PORT", mail.imap_addr().port().to_string());
    set("IMAP_SECURITY", "none".into());
    set("SMTP_HOST", mail.smtp_addr().ip().to_string());
    set("SMTP_PORT", mail.smtp_addr().port().to_string());
    set("SMTP_SECURITY", "none".into());
    set("SIEVE_HOST", mail.sieve_addr().ip().to_string());
    set("SIEVE_PORT", mail.sieve_addr().port().to_string());
    set("SIEVE_SECURITY", "none".into());
    set("DAV_URL", format!("http://{}/", mail.dav_addr()));
    set("DOMAIN", "lowmail.test".into());
    set("LISTEN", "127.0.0.1:8480".into());
    if let Some(issuer) = mail.oauth_issuer() {
        // The stub authorization server signs in the demo users too.
        let listen = std::env::var("LOWMAIL_LISTEN").unwrap_or_default();
        set("OAUTH", "generic".into());
        set("OAUTH_GENERIC_ISSUER", issuer);
        set("OAUTH_GENERIC_CLIENT_ID", "lowmail-test".into());
        set("OAUTH_GENERIC_NAME", "Demo provider".into());
        set("OAUTH_GENERIC_SCOPES", format!("openid email offline_access {}", lowmail_testserver::MAIL_SCOPE));
        set("OAUTH_GENERIC_MAIL_SCOPES", lowmail_testserver::MAIL_SCOPE.into());
        set("PUBLIC_URL", format!("http://{listen}"));
    }
    tracing::info!("demo mail server running; sign in as alice@lowmail.test / alice or bob@lowmail.test / bob");
    let result = serve(Config::from_env()?).await;
    mail.shutdown().await;
    result
}

/// The demo mail server's ports: `LOWMAIL_DEMO_IMAP_PORT`, `LOWMAIL_DEMO_SMTP_PORT`,
/// `LOWMAIL_DEMO_SIEVE_PORT` and `LOWMAIL_DEMO_DAV_PORT` (0 picks a free
/// port), else 1143, 1025, 4190 and 5232.
#[cfg(feature = "demo")]
fn demo_mail_config() -> anyhow::Result<lowmail_testserver::Config> {
    let mut config = lowmail_testserver::Config::default();
    let port = |name: &str, default: u16| -> anyhow::Result<u16> {
        match std::env::var(format!("LOWMAIL_DEMO_{name}_PORT")).ok().map(|v| v.trim().to_string()).filter(|v| !v.is_empty()) {
            Some(v) => v.parse().with_context(|| format!("LOWMAIL_DEMO_{name}_PORT is not a port number")),
            None => Ok(default),
        }
    };
    config.imap_port = port("IMAP", config.imap_port)?;
    config.smtp_port = port("SMTP", config.smtp_port)?;
    config.sieve_port = port("SIEVE", config.sieve_port)?;
    // LOWMAIL_DEMO_OAUTH=1: a stub OAuth provider too (on a free port, or
    // LOWMAIL_DEMO_OAUTH_PORT), offered on the sign-in page.
    if std::env::var("LOWMAIL_DEMO_OAUTH").is_ok_and(|v| v.trim() == "1") {
        config.oauth = Some(lowmail_testserver::OAuthConfig { port: port("OAUTH", 0)?, ..Default::default() });
    }
    config.dav_port = port("DAV", 5232)?;
    Ok(config)
}

#[cfg(not(feature = "demo"))]
async fn demo() -> anyhow::Result<()> {
    anyhow::bail!("this build has no demo mail server; run `cargo run -p lowmail-server --features demo -- demo`")
}

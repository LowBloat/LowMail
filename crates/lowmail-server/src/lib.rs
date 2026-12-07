//! LowMail webmail server as a library, so tests can run it in-process.

pub mod app;
pub mod assets;
pub mod check;
pub mod config;
pub mod oauth;
pub mod push;
pub mod sessions;

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use anyhow::Context;
use lowmail_core::store::Store;

use crate::app::AppState;
use crate::config::Config;

/// The router and its state for `config`, without listening.
pub fn build(config: Config) -> anyhow::Result<(axum::Router, Arc<AppState>)> {
    build_with(config, oauth::WebOAuth::from_env()?)
}

/// `build` with the OAuth providers given rather than read from the
/// environment.
pub fn build_with(config: Config, oauth: Option<oauth::WebOAuth>) -> anyhow::Result<(axum::Router, Arc<AppState>)> {
    let db = config.data_dir.join("lowmail.db");
    let store = Arc::new(Store::open(&db).context("opening the database")?);
    let push = if config.web_push { Some(Arc::new(push::Push::open(&db, config.push_subject())?)) } else { None };
    let mut state = AppState::new(config, store);
    state.push = push;
    state.ai = Arc::new(config::ai_policy()?);
    state.oauth = oauth.map(Arc::new);
    state.dav = config::dav_policy()?;
    let state = Arc::new(state);
    Ok((app::router(state.clone()), state))
}

/// Resolves on Ctrl+C or, on Unix, SIGTERM (what `docker stop` and systemd
/// send).
async fn stop_signal() {
    let ctrl_c = async {
        let _ = tokio::signal::ctrl_c().await;
    };
    #[cfg(unix)]
    let term = async {
        match tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate()) {
            Ok(mut s) => {
                s.recv().await;
            }
            Err(e) => {
                tracing::warn!("cannot listen for SIGTERM: {e}");
                std::future::pending::<()>().await;
            }
        }
    };
    #[cfg(not(unix))]
    let term = std::future::pending::<()>();
    tokio::select! {
        _ = ctrl_c => {}
        _ = term => {}
    }
}

fn state_config_hosts(state: &AppState) -> Vec<String> {
    let c = &state.config;
    let mut hosts = vec![c.imap.host.clone(), c.smtp.host.clone()];
    if let Some(s) = &c.sieve {
        hosts.push(s.host.clone());
    }
    hosts
}

fn config_uses_domain_template(hosts: &[String]) -> bool {
    hosts.iter().any(|h| h.contains("{domain}"))
}

pub async fn serve(config: Config) -> anyhow::Result<()> {
    let listen = config.listen;
    let idle = config.session_idle;
    tracing::info!(
        imap = %format!("{}:{}", config.imap.host, config.imap.port),
        smtp = %format!("{}:{}", config.smtp.host, config.smtp.port),
        "LowMail {} listening on http://{listen}",
        env!("CARGO_PKG_VERSION")
    );
    match config.mail_cache {
        // Copies of sessions a crash or a restart cut short go too.
        config::MailCacheMode::Session => {
            let _ = std::fs::remove_dir_all(config.cache_dir());
            tracing::info!("mail cache on for each session, wiped at sign-out");
        }
        config::MailCacheMode::On => tracing::info!("mail cache on: copies of mail are kept in {}", config.cache_dir().display()),
        config::MailCacheMode::Off => {}
    }
    if !assets::available() {
        tracing::warn!("the web interface is missing: run `bun run build` before building the server");
    }
    let (router, state) = build(config)?;
    if config_uses_domain_template(&state_config_hosts(&state)) && state.config.allowed_domains.is_empty() {
        tracing::warn!(
            "server host names use {{domain}} but LOWMAIL_ALLOWED_DOMAINS is empty: anyone can make this server connect to imap.<their domain>. Set LOWMAIL_ALLOWED_DOMAINS."
        );
    }
    let reaper = state.clone();
    tokio::spawn(async move {
        let mut tick = tokio::time::interval(Duration::from_secs(60));
        loop {
            tick.tick().await;
            reaper.sessions.reap(idle).await;
        }
    });
    let listener = tokio::net::TcpListener::bind(listen).await.with_context(|| format!("listening on {listen}"))?;
    let stopping = state.clone();
    axum::serve(listener, router.into_make_service_with_connect_info::<SocketAddr>())
        .with_graceful_shutdown(async move {
            stop_signal().await;
            tracing::info!("shutting down");
            // Messages held for "undo send" go out before the process ends,
            // then the event streams close so open tabs do not hold the
            // shutdown back.
            stopping.shutdown().await;
        })
        .await?;
    Ok(())
}

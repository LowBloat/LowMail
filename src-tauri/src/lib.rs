//! LowMail app (desktop and Android): the shared engine (`lowmail-core`)
//! behind Tauri commands. Accounts live in the local database, passwords in
//! the system's credential store (see `secrets`), and accounts can sign in
//! with Google, Microsoft or an OpenID provider instead (see `oauth`).

mod files;
mod oauth;
mod secrets;
#[cfg(desktop)]
mod tray;
mod updates;
mod window;

use std::collections::{HashMap, HashSet};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};

use lowmail_core::cache::CachePolicy;
use lowmail_core::model::{AccountConfig, Upload};
use lowmail_core::oauth::Credentials;
use lowmail_core::service::{AccountInfo, MailClient};
use lowmail_core::store::Store;
use lowmail_core::{Error, ErrorKind, Result};
use parking_lot::Mutex;
use serde::Serialize;
use tauri::{AppHandle, Emitter, Manager, State};

/// IMAP connections per account on the desktop.
const POOL_SIZE: usize = 3;

/// AI assistant keys, in the system's credential store beside the account
/// passwords (`ai-<account id>`), never in the database.
struct AiKeys;

impl lowmail_core::ai::KeyStore for AiKeys {
    fn get(&self, owner: &str) -> Option<String> {
        secrets::stored(&format!("ai-{owner}"))
    }

    fn set(&self, owner: &str, key: &str) -> Result<()> {
        secrets::remember(&format!("ai-{owner}"), key)
    }

    fn forget(&self, owner: &str) -> Result<()> {
        secrets::forget(&format!("ai-{owner}"));
        Ok(())
    }
}

/// The desktop's assistant may reach a model on this computer or network
/// (Ollama, llama.cpp) and keeps keys in the credential store.
fn ai_policy() -> Arc<lowmail_core::ai::Policy> {
    static POLICY: std::sync::OnceLock<Arc<lowmail_core::ai::Policy>> = std::sync::OnceLock::new();
    POLICY
        .get_or_init(|| Arc::new(lowmail_core::ai::Policy { allow_private: true, keys: Some(Arc::new(AiKeys)), ..Default::default() }))
        .clone()
}

pub struct AppState {
    store: Arc<Store>,
    /// Locked only briefly, never across a sign-in, so quitting does not
    /// wait for a connection that hangs.
    clients: tokio::sync::Mutex<HashMap<String, Arc<MailClient>>>,
    /// One sign-in at a time per account.
    connecting: Mutex<HashMap<String, Arc<tokio::sync::Mutex<()>>>>,
    watching: Mutex<HashSet<String>>,
    /// No new message is held for "undo send" (an update is installing, or
    /// the app is quitting); accounts signed in meanwhile start that way.
    outbox_closed: AtomicBool,
    /// The app is quitting: the outboxes never open again.
    exiting: AtomicBool,
    /// Set once the held messages were sent on the way out; quitting waits
    /// for it, however many times it is asked.
    exit_flush: tokio::sync::OnceCell<()>,
    /// Folder of the accounts' local copies of their mail (`cache.rs`).
    cache_dir: std::path::PathBuf,
}

impl AppState {
    /// The app keeps a copy of the mail unless the user turns it off. An
    /// account whose stored password signed in before may open from it
    /// while the server cannot be reached.
    fn cache_policy(&self, typed_password: bool) -> CachePolicy {
        CachePolicy { dir: Some(self.cache_dir.clone()), default_on: true, wipe_on_close: false, offline_start: !typed_password }
    }

    fn account(&self, id: &str) -> Result<AccountConfig> {
        self.store.accounts()?.into_iter().find(|a| a.id == id).ok_or_else(|| Error::not_found("Account not found."))
    }

    /// The signed-in client of an account, signing in when needed.
    async fn client(&self, id: Option<&str>, password: Option<String>) -> Result<Arc<MailClient>> {
        let id = id.ok_or_else(|| Error::invalid("No account selected."))?;
        if password.is_none()
            && let Some(c) = self.clients.lock().await.get(id)
        {
            return Ok(c.clone());
        }
        let gate = self.connecting.lock().entry(id.to_string()).or_default().clone();
        let _signing_in = gate.lock().await;
        // Another call may have signed in while this one waited.
        if password.is_none()
            && let Some(c) = self.clients.lock().await.get(id)
        {
            return Ok(c.clone());
        }
        let account = self.account(id)?;
        let typed = password.is_some();
        let credentials = match password {
            Some(p) => Credentials::Password(p),
            None => match oauth::stored_credentials(&self.store, id)? {
                Some(c) => c,
                None => match secrets::stored(id) {
                    Some(p) => Credentials::Password(p),
                    None => return Err(Error::new(ErrorKind::Auth, "password-required")),
                },
            },
        };
        let policy = self.cache_policy(typed);
        let client = MailClient::sign_in(account, credentials.clone(), self.store.clone(), id.to_string(), POOL_SIZE, Some(policy)).await?;
        client.ai().set_policy(ai_policy());
        // Calendar and contacts servers on this computer or network are fine here.
        client.set_dav_policy(lowmail_core::dav::Policy { allow_private: true, ..Default::default() });
        if let (true, Credentials::Password(p)) = (typed, &credentials) {
            let _ = secrets::remember(id, p);
        }
        if self.outbox_closed.load(Ordering::SeqCst) {
            client.set_outbox_open(false);
        }
        let old = self.clients.lock().await.insert(id.to_string(), client.clone());
        if let Some(old) = old {
            tokio::spawn(async move { old.close().await });
        }
        Ok(client)
    }

    /// Sends the messages every account still holds for "undo send", all
    /// together, and holds no new ones until `open_outboxes`.
    async fn close_outboxes(&self) {
        self.outbox_closed.store(true, Ordering::SeqCst);
        let clients: Vec<Arc<MailClient>> = self.clients.lock().await.values().cloned().collect();
        for client in &clients {
            client.set_outbox_open(false);
        }
        futures::future::join_all(clients.iter().map(|c| c.flush_outbox())).await;
    }

    /// Holds messages again (the update did not install).
    async fn open_outboxes(&self) {
        if self.exiting.load(Ordering::SeqCst) {
            return;
        }
        self.outbox_closed.store(false, Ordering::SeqCst);
        for client in self.clients.lock().await.values() {
            client.set_outbox_open(true);
        }
    }

    async fn drop_client(&self, id: &str) {
        let removed = self.clients.lock().await.remove(id);
        self.watching.lock().remove(id);
        if let Some(c) = removed {
            c.close().await;
        }
    }
}

#[tauri::command]
async fn rpc(
    state: State<'_, AppState>,
    account_id: Option<String>,
    method: String,
    params: serde_json::Value,
) -> Result<serde_json::Value> {
    let client = state.client(account_id.as_deref(), None).await?;
    lowmail_core::rpc::dispatch(&client, &method, params).await
}

#[tauri::command]
fn accounts_list(state: State<'_, AppState>) -> Result<Vec<AccountConfig>> {
    state.store.accounts()
}

#[tauri::command]
async fn account_save(
    state: State<'_, AppState>,
    signing_in: State<'_, oauth::OAuthState>,
    mut account: AccountConfig,
    password: Option<String>,
    oauth_grant: Option<String>,
) -> Result<AccountConfig> {
    account.email = account.email.trim().to_string();
    lowmail_core::compose::validate_address(&account.email)?;
    if account.username.trim().is_empty() {
        account.username = account.email.clone();
    }
    if account.id.is_empty() {
        account.id = uuid::Uuid::new_v4().to_string();
    }
    let password = password.filter(|p| !p.is_empty());
    let oauth_grant = oauth_grant.filter(|g| !g.is_empty());
    if oauth_grant.is_some() {
        // The provider's user name is the address.
        account.username = account.email.clone();
    }
    // The credentials first: an address that does not match the provider's
    // sign-in leaves the account as it was.
    if let Some(grant) = &oauth_grant {
        signing_in.save(&state.store, grant, &account)?;
    } else if let Some(p) = &password {
        secrets::remember(&account.id, p)?;
        // A password replaces the provider sign-in.
        oauth::forget(&state.store, &account.id)?;
    }
    state.store.save_account(&account)?;
    // The identity name follows the account name the first time.
    if !account.name.trim().is_empty() {
        let ids = state.store.identities(&account.id)?;
        if ids.is_empty() {
            let _ = state.store.identities_or_default(&account.id, &account.email, account.name.trim());
        }
    }
    // Server settings may have changed: sign in again on next use.
    state.drop_client(&account.id).await;
    Ok(account)
}

#[tauri::command]
async fn account_delete(state: State<'_, AppState>, id: String) -> Result<()> {
    state.drop_client(&id).await;
    secrets::forget(&id);
    let _ = oauth::forget(&state.store, &id);
    secrets::forget(&format!("ai-{id}"));
    lowmail_core::cache::remove_files(&state.cache_dir, &id);
    state.store.delete_account(&id)
}

#[tauri::command]
async fn account_test(
    state: State<'_, AppState>,
    signing_in: State<'_, oauth::OAuthState>,
    account: AccountConfig,
    password: Option<String>,
    oauth_grant: Option<String>,
) -> Result<()> {
    let credentials = if let Some(grant) = oauth_grant.filter(|g| !g.is_empty()) {
        signing_in.peek(&grant)?
    } else if let Some(p) = password.filter(|p| !p.is_empty()) {
        Credentials::Password(p)
    } else if let Some(c) = oauth::stored_credentials(&state.store, &account.id)? {
        c
    } else {
        Credentials::Password(secrets::stored(&account.id).ok_or_else(|| Error::invalid("Enter the password."))?)
    };
    lowmail_core::service::test_account(&account, &credentials).await
}

#[tauri::command]
async fn account_discover(email: String) -> Result<AccountConfig> {
    lowmail_core::discover::discover(&email).await
}

#[tauri::command]
async fn account_connect(
    state: State<'_, AppState>,
    signing_in: State<'_, oauth::OAuthState>,
    id: String,
    password: Option<String>,
    oauth_grant: Option<String>,
) -> Result<AccountInfo> {
    if let Some(grant) = oauth_grant.filter(|g| !g.is_empty()) {
        // Signed in again with the provider: the new token replaces the old.
        let account = state.account(&id)?;
        signing_in.save(&state.store, &grant, &account)?;
        state.drop_client(&id).await;
    }
    let client = state.client(Some(&id), password.filter(|p| !p.is_empty())).await?;
    Ok(client.info())
}

/// The account can sign in without asking: a saved password or token.
#[tauri::command]
fn account_has_password(state: State<'_, AppState>, id: String) -> bool {
    match oauth::settings(&state.store, &id) {
        Some(_) => oauth::has_token(&id),
        None => secrets::stored(&id).is_some(),
    }
}

#[derive(Clone, Serialize)]
#[serde(rename_all = "camelCase")]
struct EventPayload {
    account_id: String,
    event: lowmail_core::model::MailEvent,
}

/// Starts watching an account for new mail; events reach the page as `mail-event`.
#[tauri::command]
async fn watch(app: AppHandle, state: State<'_, AppState>, account_id: Option<String>) -> Result<()> {
    let client = state.client(account_id.as_deref(), None).await?;
    let id = account_id.unwrap_or_default();
    if !state.watching.lock().insert(id.clone()) {
        return Ok(());
    }
    client.start_watching();
    let mut events = client.subscribe();
    tokio::spawn(async move {
        loop {
            match events.recv().await {
                Ok(event) => {
                    let _ = app.emit("mail-event", EventPayload { account_id: id.clone(), event });
                }
                Err(tokio::sync::broadcast::error::RecvError::Lagged(_)) => continue,
                Err(_) => break,
            }
        }
    });
    Ok(())
}

/// Attachment bytes sent as the raw request body.
#[tauri::command]
async fn upload(state: State<'_, AppState>, request: tauri::ipc::Request<'_>) -> Result<Upload> {
    let tauri::ipc::InvokeBody::Raw(bytes) = request.body() else {
        return Err(Error::invalid("Invalid upload."));
    };
    let header = |name: &str| {
        request
            .headers()
            .get(name)
            .and_then(|v| v.to_str().ok())
            .map(|v| percent_encoding::percent_decode_str(v).decode_utf8_lossy().into_owned())
            .unwrap_or_default()
    };
    let account = header("x-account");
    let client = state.client(Some(&account), None).await?;
    client.add_upload(&header("x-filename"), &header("x-content-type"), bytes.clone())
}

/// Sends the held messages now and holds no new ones: the page calls it
/// right before installing a downloaded update, since the installer may end
/// the process without warning. `outbox_open` undoes it if the install fails.
#[tauri::command]
async fn outbox_close(state: State<'_, AppState>) -> Result<()> {
    state.close_outboxes().await;
    Ok(())
}

#[tauri::command]
async fn outbox_open(state: State<'_, AppState>) -> Result<()> {
    state.open_outboxes().await;
    Ok(())
}

/// Quitting waits for the messages held for "undo send": they go out at once
/// and the app exits afterwards. Every exit request until they are out is
/// held back too (a second Quit, the OS closing the app), and each exits
/// once the one flush is done. A restart cannot be held back, so it sends
/// them before returning.
fn on_exit_requested(app: &AppHandle, code: Option<i32>, api: &tauri::ExitRequestApi) {
    let Some(state) = app.try_state::<AppState>() else { return };
    if state.exit_flush.initialized() {
        return;
    }
    if code == Some(tauri::RESTART_EXIT_CODE) {
        tauri::async_runtime::block_on(flush_before_exit(app.clone()));
        return;
    }
    api.prevent_exit();
    let app = app.clone();
    tauri::async_runtime::spawn(async move {
        flush_before_exit(app.clone()).await;
        app.exit(code.unwrap_or(0));
    });
}

/// Sends the held messages once; a call made while that runs waits for it.
async fn flush_before_exit(app: AppHandle) {
    let Some(state) = app.try_state::<AppState>() else { return };
    state
        .exit_flush
        .get_or_init(|| async {
            state.exiting.store(true, Ordering::SeqCst);
            state.close_outboxes().await;
        })
        .await;
}

/// `mailto:` links the app was started with (the OS passes them on launch).
#[tauri::command]
fn startup_urls(app: AppHandle) -> Vec<String> {
    use tauri_plugin_deep_link::DeepLinkExt;
    app.deep_link().get_current().ok().flatten().map(|urls| urls.into_iter().map(|u| u.to_string()).collect()).unwrap_or_default()
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    tracing_subscriber::fmt()
        .with_env_filter(tracing_subscriber::EnvFilter::try_from_env("LOWMAIL_LOG").unwrap_or_else(|_| "warn".into()))
        .init();
    let policy = updates::UpdatePolicy::detect();
    #[allow(unused_mut)]
    let mut builder = tauri::Builder::default();
    #[cfg(desktop)]
    {
        builder = builder.plugin(tauri_plugin_single_instance::init(|app, _args, _cwd| window::show(app)));
        builder = builder
            .plugin(tauri_plugin_autostart::init(tauri_plugin_autostart::MacosLauncher::LaunchAgent, Some(vec![tray::AUTOSTART_ARG])));
        builder = builder.on_window_event(|window, event| {
            if let tauri::WindowEvent::CloseRequested { api, .. } = event
                && window.label() == "main"
                && tray::closes_to_tray(window.app_handle())
            {
                api.prevent_close();
                let _ = window.hide();
            }
        });
        // Signed updates from GitHub Releases (see `updates`).
        let mut updater = tauri_plugin_updater::Builder::new();
        if let Some(target) = &policy.target {
            updater = updater.target(target);
        }
        builder = builder.plugin(updater.build());
    }
    builder
        .manage(policy)
        .plugin(tauri_plugin_deep_link::init())
        .plugin(tauri_plugin_fs::init())
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_notification::init())
        .plugin(tauri_plugin_process::init())
        .manage(window::FirstShow::default())
        .manage(oauth::OAuthState::default())
        .setup(|app| {
            let dir = app.path().app_data_dir()?;
            #[cfg(mobile)]
            secrets::init(dir.join("secrets"));
            let store = Store::open(&dir.join("lowmail.db")).map_err(|e| anyhow_like(e.to_string()))?;
            app.manage(AppState {
                store: Arc::new(store),
                clients: tokio::sync::Mutex::new(HashMap::new()),
                connecting: Mutex::new(HashMap::new()),
                watching: Mutex::new(HashSet::new()),
                outbox_closed: AtomicBool::new(false),
                exiting: AtomicBool::new(false),
                exit_flush: tokio::sync::OnceCell::new(),
                cache_dir: dir.join("cache"),
            });
            #[cfg(desktop)]
            tray::setup(app.handle())?;
            window::start_fallback(app.handle());
            // Accounts with scheduled or snoozed messages sign in now (with
            // their saved password), so overdue ones go at once and the rest
            // on time while the app runs, even before the window asks.
            let timed = app.handle().clone();
            tauri::async_runtime::spawn(async move {
                let state = timed.state::<AppState>();
                for id in state.store.owners_with_timers().unwrap_or_default() {
                    if secrets::stored(&id).is_some() || oauth::has_token(&id) {
                        // A failure (offline) is retried when the window signs in.
                        let _ = state.client(Some(&id), None).await;
                    }
                }
            });
            // mailto: links opened while LowMail runs reach the page as `open-url`.
            use tauri_plugin_deep_link::DeepLinkExt;
            let handle = app.handle().clone();
            app.deep_link().on_open_url(move |event| {
                for url in event.urls() {
                    let _ = handle.emit("open-url", url.to_string());
                }
                window::show(&handle);
            });
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            rpc,
            accounts_list,
            account_save,
            account_delete,
            account_test,
            account_discover,
            account_connect,
            account_has_password,
            oauth::oauth_providers,
            oauth::oauth_sign_in,
            oauth::oauth_cancel,
            oauth::account_oauth,
            watch,
            upload,
            files::upload_pick,
            files::attachment_save,
            files::attachment_open,
            files::message_save,
            files::text_save,
            window::window_painted,
            startup_urls,
            outbox_close,
            outbox_open,
            updates::update_policy,
            #[cfg(desktop)]
            tray::desktop_settings,
            #[cfg(desktop)]
            tray::set_close_to_tray,
            #[cfg(desktop)]
            tray::set_autostart,
            #[cfg(desktop)]
            tray::set_tray_language,
            #[cfg(desktop)]
            tray::set_tray_unread,
        ])
        .build(tauri::generate_context!())
        .expect("error while running LowMail")
        .run(|app, event| match event {
            tauri::RunEvent::ExitRequested { code, api, .. } => on_exit_requested(app, code, &api),
            // Paths that skip the request above still send held messages.
            tauri::RunEvent::Exit => tauri::async_runtime::block_on(flush_before_exit(app.clone())),
            // On macOS the Dock icon reopens a window hidden in the tray.
            #[cfg(target_os = "macos")]
            tauri::RunEvent::Reopen { .. } => window::show(app),
            _ => {}
        });
}

fn anyhow_like(message: String) -> Box<dyn std::error::Error> {
    message.into()
}

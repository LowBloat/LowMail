//! The optional AI assistant: summaries, reply drafts, rewrites and
//! natural-language search, each started by the user (`ai.start`) and sent
//! to the provider the user configured (Anthropic, or any OpenAI-compatible
//! endpoint such as a local model), or to the one the web server's admin
//! offers. Off until the user turns it on.
//!
//! Answers stream through a long poll that works the same in both shells:
//! `ai.start` returns an id at once, `ai.poll { id, offset }` waits up to
//! `POLL_WAIT` for text past `offset` and returns it with `next`, until
//! `done`. `ai.cancel` stops the request; a request nobody polls for a
//! minute stops by itself (the tab closed). Nothing the model writes is
//! acted on by the engine: the interface shows it as text for the user to
//! review, insert or run.
//!
//! The API key is kept by the engine (the store on the web server, the OS
//! credential store on the desktop) and never returned by any method.

mod prompt;
mod provider;

use std::collections::HashMap;
use std::fmt;
use std::sync::Arc;
use std::time::{Duration, Instant};

use parking_lot::{Mutex, RwLock};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use tokio::sync::watch;

use crate::error::{Error, ErrorKind, Result};
use crate::model::MessageRef;
use crate::rpc::{ok, params};
use crate::service::MailClient;
use crate::store::Store;

pub use prompt::Style;
pub use provider::{ANTHROPIC_URL, DEFAULT_MODEL, Endpoint, ProviderKind, check_url};

use prompt::MailText;
use provider::Request;

/// How long one `ai.poll` waits for more text.
const POLL_WAIT: Duration = Duration::from_secs(20);
/// A running request nobody polled for this long is stopped.
const ABANDONED: Duration = Duration::from_secs(60);
/// Finished requests are forgotten after this.
const KEEP_FINISHED: Duration = Duration::from_secs(120);
/// The whole of one request.
const TOTAL_TIMEOUT: Duration = Duration::from_secs(300);
/// Requests running at once per account.
const MAX_RUNNING: usize = 4;
const KEY_KV: &str = "aiKey";
/// Where the saved key may be sent (see `destination`).
const KEY_FOR_KV: &str = "aiKeyFor";
const SETTINGS_KV: &str = "ai";

/// Where API keys are kept.
pub trait KeyStore: Send + Sync {
    fn get(&self, owner: &str) -> Option<String>;
    fn set(&self, owner: &str, key: &str) -> Result<()>;
    fn forget(&self, owner: &str) -> Result<()>;
}

/// The engine's store (`kv` key `aiKey`): the web server's default.
struct StoreKeys(Arc<Store>);

impl KeyStore for StoreKeys {
    fn get(&self, owner: &str) -> Option<String> {
        self.0.get_value(owner, KEY_KV).ok().flatten().and_then(|v| v.as_str().map(str::to_string)).filter(|k| !k.is_empty())
    }

    fn set(&self, owner: &str, key: &str) -> Result<()> {
        self.0.set_value(owner, KEY_KV, &Value::String(key.to_string()))
    }

    fn forget(&self, owner: &str) -> Result<()> {
        self.0.set_value(owner, KEY_KV, &Value::Null)
    }
}

/// A provider the web server's admin configured (`LOWMAIL_AI_*`), which
/// users can choose without a key of their own. `Debug` hides the key.
#[derive(Clone)]
pub struct SharedProvider {
    pub kind: ProviderKind,
    pub base_url: String,
    pub model: String,
    pub api_key: String,
}

impl fmt::Debug for SharedProvider {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("SharedProvider").field("kind", &self.kind).field("base_url", &self.base_url).field("model", &self.model).finish()
    }
}

/// What the shell allows. The default is the web server's: public HTTPS
/// addresses only, keys in the store.
#[derive(Clone)]
pub struct Policy {
    /// The assistant exists here (`LOWMAIL_AI=off` hides it on a web server).
    pub available: bool,
    /// Users may point it at private and loopback addresses and plain
    /// `http:` (a model on the same machine): the desktop, or a web server
    /// with `LOWMAIL_AI_PRIVATE_URLS`.
    pub allow_private: bool,
    pub shared: Option<SharedProvider>,
    /// Where keys are kept; the engine's store when `None`.
    pub keys: Option<Arc<dyn KeyStore>>,
}

impl Default for Policy {
    fn default() -> Self {
        Policy { available: true, allow_private: false, shared: None, keys: None }
    }
}

impl fmt::Debug for Policy {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Policy")
            .field("available", &self.available)
            .field("allow_private", &self.allow_private)
            .field("shared", &self.shared)
            .finish_non_exhaustive()
    }
}

impl Policy {
    fn keys(&self, store: &Arc<Store>) -> Arc<dyn KeyStore> {
        self.keys.clone().unwrap_or_else(|| Arc::new(StoreKeys(store.clone())))
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "lowercase")]
pub enum Choice {
    #[default]
    Anthropic,
    Openai,
    /// The provider the web server's admin offers.
    Server,
}

/// The user's choices (`kv` key `ai`); never the key.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase", default)]
pub struct Settings {
    pub enabled: bool,
    pub provider: Choice,
    /// Empty: the provider's default (Anthropic).
    pub model: String,
    /// Empty: Anthropic's own address. Required for OpenAI-compatible endpoints.
    pub base_url: String,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ServerOffer {
    pub provider: ProviderKind,
    pub model: String,
}

/// What `ai.get` and `ai.save` return: the settings, whether a key is
/// saved (never the key) and what this shell allows.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct View {
    pub available: bool,
    #[serde(flatten)]
    pub settings: Settings,
    pub key_saved: bool,
    pub server: Option<ServerOffer>,
    pub allow_private: bool,
    pub default_model: &'static str,
}

fn load_settings(store: &Store, owner: &str) -> Settings {
    store.get_value(owner, SETTINGS_KV).ok().flatten().and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default()
}

/// Where the user's own key goes with these settings: the provider and its
/// address. `None` for the server's provider, which uses the admin's key.
fn destination(settings: &Settings) -> Option<String> {
    match settings.provider {
        Choice::Anthropic => Some(format!("anthropic {}", if settings.base_url.is_empty() { ANTHROPIC_URL } else { &settings.base_url })),
        Choice::Openai => Some(format!("openai {}", settings.base_url)),
        Choice::Server => None,
    }
}

/// The saved key, only if it was saved for where these settings send it: a
/// key typed for one provider never goes to another address.
fn key_for(store: &Arc<Store>, owner: &str, policy: &Policy, settings: &Settings) -> Option<String> {
    let to = destination(settings)?;
    let saved_for = store.get_value(owner, KEY_FOR_KV).ok().flatten().and_then(|v| v.as_str().map(str::to_string));
    if saved_for.as_deref() != Some(to.as_str()) {
        return None;
    }
    policy.keys(store).get(owner)
}

pub fn view(store: &Arc<Store>, owner: &str, policy: &Policy) -> View {
    let settings = load_settings(store, owner);
    View {
        available: policy.available,
        key_saved: key_for(store, owner, policy, &settings).is_some(),
        server: policy.shared.as_ref().map(|s| ServerOffer { provider: s.kind, model: s.model.clone() }),
        allow_private: policy.allow_private,
        default_model: DEFAULT_MODEL,
        settings,
    }
}

/// Saves the settings and, when given, a new key (`api_key`) or none
/// (`remove_key`), after checking they can work.
pub fn save(
    store: &Arc<Store>,
    owner: &str,
    policy: &Policy,
    mut settings: Settings,
    api_key: Option<String>,
    remove_key: bool,
) -> Result<View> {
    if !policy.available {
        return Err(Error::unsupported("The AI assistant is off on this server."));
    }
    settings.model = settings.model.trim().to_string();
    if settings.model.chars().count() > 200 || settings.model.chars().any(char::is_control) {
        return Err(Error::invalid("Enter a valid model name."));
    }
    settings.base_url = settings.base_url.trim().to_string();
    if !settings.base_url.is_empty() {
        let url = check_url(&settings.base_url, policy.allow_private)?;
        settings.base_url = url.as_str().trim_end_matches('/').to_string();
    }
    let keys = policy.keys(store);
    let api_key = api_key.map(|k| k.trim().to_string()).filter(|k| !k.is_empty());
    if let Some(k) = &api_key
        && (k.len() > 1000 || k.chars().any(|c| c.is_whitespace() || c.is_control()))
    {
        return Err(Error::invalid("That does not look like an API key."));
    }
    let to = destination(&settings);
    // A new key is for the provider chosen with it; the saved one stays
    // only while the provider and address it was saved for do.
    let key_after = if remove_key || to.is_none() { None } else { api_key.clone().or_else(|| key_for(store, owner, policy, &settings)) };
    if settings.enabled {
        match settings.provider {
            Choice::Server if policy.shared.is_none() => return Err(Error::invalid("This server offers no AI provider.")),
            Choice::Anthropic if key_after.is_none() => return Err(Error::invalid("Enter the API key of your Anthropic account.")),
            Choice::Openai if settings.base_url.is_empty() => {
                return Err(Error::invalid("Enter the address of the OpenAI-compatible endpoint."));
            }
            Choice::Openai if settings.model.is_empty() => return Err(Error::invalid("Enter the model's name.")),
            _ => {}
        }
    }
    if remove_key {
        keys.forget(owner)?;
        store.set_value(owner, KEY_FOR_KV, &Value::Null)?;
    } else if let (Some(k), Some(to)) = (&api_key, &to) {
        keys.set(owner, k)?;
        store.set_value(owner, KEY_FOR_KV, &Value::String(to.clone()))?;
    } else if to.is_some() && key_after.is_none() && keys.get(owner).is_some() {
        // Another provider or address: the old key is not sent there.
        keys.forget(owner)?;
        store.set_value(owner, KEY_FOR_KV, &Value::Null)?;
    }
    store.set_value(owner, SETTINGS_KV, &serde_json::to_value(&settings).unwrap_or(Value::Null))?;
    Ok(view(store, owner, policy))
}

/// Where requests go with these settings.
pub fn endpoint(store: &Arc<Store>, owner: &str, policy: &Policy) -> Result<Endpoint> {
    if !policy.available {
        return Err(Error::unsupported("The AI assistant is off on this server."));
    }
    let settings = load_settings(store, owner);
    if !settings.enabled {
        return Err(Error::invalid("Turn the AI assistant on in Settings first."));
    }
    match settings.provider {
        Choice::Server => {
            let s = policy.shared.as_ref().ok_or_else(|| Error::invalid("This server no longer offers an AI provider."))?;
            let base = if s.base_url.is_empty() && s.kind == ProviderKind::Anthropic { ANTHROPIC_URL } else { &s.base_url };
            // The admin chose the address: it may be on the server's network.
            Ok(Endpoint {
                kind: s.kind,
                base_url: check_url(base, true)?,
                model: if s.model.is_empty() { DEFAULT_MODEL.to_string() } else { s.model.clone() },
                api_key: s.api_key.clone(),
                allow_private: true,
            })
        }
        Choice::Anthropic => {
            let key = key_for(store, owner, policy, &settings)
                .ok_or_else(|| Error::invalid("Enter the API key of your Anthropic account in Settings."))?;
            let base = if settings.base_url.is_empty() { ANTHROPIC_URL } else { &settings.base_url };
            Ok(Endpoint {
                kind: ProviderKind::Anthropic,
                base_url: check_url(base, policy.allow_private)?,
                model: if settings.model.is_empty() { DEFAULT_MODEL.to_string() } else { settings.model },
                api_key: key,
                allow_private: policy.allow_private,
            })
        }
        Choice::Openai => {
            if settings.base_url.is_empty() || settings.model.is_empty() {
                return Err(Error::invalid("Enter the endpoint's address and model in Settings."));
            }
            let api_key = key_for(store, owner, policy, &settings).unwrap_or_default();
            Ok(Endpoint {
                kind: ProviderKind::OpenAi,
                base_url: check_url(&settings.base_url, policy.allow_private)?,
                model: settings.model,
                api_key,
                allow_private: policy.allow_private,
            })
        }
    }
}

// ---- requests ---------------------------------------------------------------

/// What one request has produced so far.
#[derive(Debug, Clone, Default)]
struct Progress {
    text: String,
    done: bool,
    error: Option<Error>,
    /// The answer stopped at a length limit.
    cut: bool,
    /// Part of the mail was left out (too long).
    input_cut: bool,
    finished: Option<Instant>,
}

struct Job {
    progress: watch::Sender<Progress>,
    task: Mutex<Option<tokio::task::AbortHandle>>,
    polled: Mutex<Instant>,
}

impl Job {
    fn finish(&self, error: Option<Error>) {
        self.progress.send_modify(|p| {
            if !p.done {
                p.done = true;
                p.error = error;
                p.finished = Some(Instant::now());
            }
        });
    }

    fn stop(&self) {
        if let Some(task) = self.task.lock().take() {
            task.abort();
        }
        self.finish(Some(Error::invalid("The AI request was stopped.")));
    }
}

/// One account's assistant: its policy and running requests.
#[derive(Default)]
pub struct Assistant {
    policy: RwLock<Arc<Policy>>,
    jobs: Mutex<HashMap<String, Arc<Job>>>,
}

impl Assistant {
    pub fn set_policy(&self, policy: Arc<Policy>) {
        *self.policy.write() = policy;
    }

    pub fn policy(&self) -> Arc<Policy> {
        self.policy.read().clone()
    }

    /// Stops every request (sign-out).
    pub fn close(&self) {
        let jobs: Vec<Arc<Job>> = self.jobs.lock().drain().map(|(_, j)| j).collect();
        for job in jobs {
            job.stop();
        }
    }

    fn prune(&self) {
        let mut jobs = self.jobs.lock();
        jobs.retain(|_, job| {
            let p = job.progress.borrow();
            match p.finished {
                Some(at) => at.elapsed() < KEEP_FINISHED,
                None => true,
            }
        });
    }

    fn job(&self, id: &str) -> Result<Arc<Job>> {
        self.jobs.lock().get(id).cloned().ok_or_else(|| Error::not_found("This AI request is over."))
    }
}

#[derive(Debug, Deserialize)]
#[serde(tag = "task", rename_all = "camelCase", rename_all_fields = "camelCase")]
enum Task {
    /// A message, or its whole conversation.
    Summarize {
        folder: String,
        uid: u32,
        #[serde(default)]
        thread: bool,
        #[serde(default)]
        language: String,
    },
    /// A reply (to `source`) or a new message, from the user's instruction.
    Draft {
        #[serde(default)]
        source: Option<MessageRef>,
        instruction: String,
        #[serde(default)]
        draft: String,
        #[serde(default)]
        subject: String,
    },
    Rewrite {
        text: String,
        style: Style,
    },
    /// A description turned into search operators.
    Search {
        request: String,
        #[serde(default)]
        today: String,
        #[serde(default)]
        folders: Vec<String>,
        #[serde(default)]
        labels: Vec<String>,
    },
}

impl Task {
    fn check(&self) -> Result<()> {
        let empty = |s: &str| s.trim().is_empty();
        match self {
            Task::Draft { instruction, .. } if empty(instruction) => Err(Error::invalid("Say what the message should say.")),
            Task::Draft { instruction, .. } if instruction.chars().count() > prompt::MAX_INSTRUCTION => {
                Err(Error::invalid("The instruction is too long."))
            }
            Task::Rewrite { text, .. } if empty(text) => Err(Error::invalid("Select the text to rewrite.")),
            Task::Rewrite { text, .. } if text.chars().count() > prompt::MAX_TEXT => {
                Err(Error::new(ErrorKind::TooLarge, "Select less text to rewrite (at most 20 000 characters)."))
            }
            Task::Search { request, .. } if empty(request) => Err(Error::invalid("Describe the mail you are looking for.")),
            Task::Search { request, .. } if request.chars().count() > prompt::MAX_INSTRUCTION => {
                Err(Error::invalid("The description is too long."))
            }
            _ => Ok(()),
        }
    }
}

/// The messages a summary or a reply reads, oldest first.
async fn read_mail(client: &MailClient, folder: &str, uid: u32, thread: bool) -> Result<Vec<MailText>> {
    let message = client.message(folder, uid, false, false).await?;
    if !thread {
        return Ok(vec![MailText::of(&message)]);
    }
    let list = client.thread(folder, uid).await.unwrap_or_default();
    if list.len() < 2 {
        return Ok(vec![MailText::of(&message)]);
    }
    let skip = list.len().saturating_sub(prompt::MAX_MESSAGES);
    let mut out = Vec::new();
    for s in &list[skip..] {
        if s.folder == folder && s.uid == uid {
            out.push(MailText::of(&message));
        } else if let Ok(m) = client.message(&s.folder, s.uid, false, false).await {
            out.push(MailText::of(&m));
        }
    }
    Ok(out)
}

async fn build(client: &MailClient, task: Task) -> Result<(Request, bool)> {
    Ok(match task {
        Task::Summarize { folder, uid, thread, language } => {
            let mails = read_mail(client, &folder, uid, thread).await?;
            prompt::summarize(&mails, &language)
        }
        Task::Draft { source, instruction, draft, subject } => {
            let original = match source {
                // The conversation gives the context of the reply.
                Some(r) => read_mail(client, &r.folder, r.uid, true).await?,
                None => Vec::new(),
            };
            prompt::draft(&original, &instruction, &draft, &subject)
        }
        Task::Rewrite { text, style } => (prompt::rewrite(&text, style), false),
        Task::Search { request, today, folders, labels } => (prompt::search(&request, &today, &folders, &labels), false),
    })
}

async fn run(client: Arc<MailClient>, endpoint: Endpoint, task: Task, job: Arc<Job>) {
    let built = build(&client, task).await;
    drop(client);
    let (request, input_cut) = match built {
        Ok(b) => b,
        Err(e) => return job.finish(Some(e)),
    };
    job.progress.send_modify(|p| p.input_cut = input_cut);
    let mut sink = |piece: &str| {
        if job.polled.lock().elapsed() > ABANDONED {
            return false;
        }
        let mut more = true;
        job.progress.send_modify(|p| {
            let room = provider::MAX_OUTPUT.saturating_sub(p.text.len());
            if piece.len() > room {
                let mut end = room;
                while !piece.is_char_boundary(end) {
                    end -= 1;
                }
                p.text.push_str(&piece[..end]);
                p.cut = true;
                more = false;
            } else {
                p.text.push_str(piece);
            }
        });
        more
    };
    let result = tokio::time::timeout(TOTAL_TIMEOUT, provider::complete(&endpoint, &request, &mut sink)).await;
    match result {
        Ok(Ok(outcome)) => {
            if outcome.cut {
                job.progress.send_modify(|p| p.cut = true);
            }
            job.finish(None);
        }
        Ok(Err(e)) => {
            tracing::debug!(kind = ?e.kind, detail = ?e.detail, "AI request failed: {}", e.message);
            job.finish(Some(e));
        }
        Err(_) => job.finish(Some(Error::new(ErrorKind::Network, "The AI provider took too long."))),
    }
}

#[derive(Debug, Serialize)]
#[serde(rename_all = "camelCase")]
struct Poll {
    /// The text after `offset`.
    text: String,
    /// The offset to ask for next.
    next: usize,
    done: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    error: Option<Error>,
    cut: bool,
    input_cut: bool,
}

pub(crate) async fn dispatch(client: &Arc<MailClient>, method: &str, p: Value) -> Result<Value> {
    let assistant = client.ai();
    let policy = assistant.policy();
    let store = client.store();
    let owner = client.owner();
    match method {
        "ai.get" => ok(view(store, owner, &policy)),
        "ai.save" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                settings: Settings,
                #[serde(default)]
                api_key: Option<String>,
                #[serde(default)]
                remove_key: bool,
            }
            let a: A = params(p)?;
            ok(save(store, owner, &policy, a.settings, a.api_key, a.remove_key)?)
        }
        "ai.start" => {
            let task: Task = params(p)?;
            task.check()?;
            let endpoint = endpoint(store, owner, &policy)?;
            assistant.prune();
            let running = assistant.jobs.lock().values().filter(|j| !j.progress.borrow().done).count();
            if running >= MAX_RUNNING {
                return Err(Error::invalid("Too many AI requests at once. Wait for one to finish."));
            }
            let id = uuid::Uuid::new_v4().to_string();
            let job = Arc::new(Job {
                progress: watch::channel(Progress::default()).0,
                task: Mutex::new(None),
                polled: Mutex::new(Instant::now()),
            });
            assistant.jobs.lock().insert(id.clone(), job.clone());
            let handle = tokio::spawn(run(client.clone(), endpoint, task, job.clone()));
            *job.task.lock() = Some(handle.abort_handle());
            ok(json!({ "id": id }))
        }
        "ai.poll" => {
            #[derive(Deserialize)]
            struct A {
                id: String,
                #[serde(default)]
                offset: usize,
            }
            let a: A = params(p)?;
            let job = assistant.job(&a.id)?;
            *job.polled.lock() = Instant::now();
            let mut rx = job.progress.subscribe();
            // Offsets only ever come from `next`: anything past the text is wrong.
            if a.offset > rx.borrow().text.len() {
                return Err(Error::invalid("Invalid request."));
            }
            let _ = tokio::time::timeout(POLL_WAIT, rx.wait_for(|p| p.text.len() > a.offset || p.done)).await;
            *job.polled.lock() = Instant::now();
            let p = rx.borrow().clone();
            if a.offset > p.text.len() || !p.text.is_char_boundary(a.offset) {
                return Err(Error::invalid("Invalid request."));
            }
            ok(Poll {
                text: p.text[a.offset..].to_string(),
                next: p.text.len(),
                done: p.done,
                error: p.error,
                cut: p.cut,
                input_cut: p.input_cut,
            })
        }
        "ai.cancel" => {
            #[derive(Deserialize)]
            struct A {
                id: String,
            }
            let a: A = params(p)?;
            if let Some(job) = assistant.jobs.lock().remove(&a.id) {
                job.stop();
            }
            ok(())
        }
        _ => Err(Error::not_found(format!("Unknown method: {method}"))),
    }
}

#[cfg(test)]
mod tests;

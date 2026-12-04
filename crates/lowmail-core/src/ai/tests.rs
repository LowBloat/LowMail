//! The assistant against a local HTTP stub: request shapes, streaming for
//! both providers, errors, stopping, the address guard and the key never
//! leaving the engine. No real provider is ever called.

use std::time::Duration;

use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::mpsc;

use super::provider::{Outcome, Request, complete};
use super::*;

#[derive(Debug)]
struct Seen {
    path: String,
    headers: Vec<(String, String)>,
    body: Value,
}

impl Seen {
    fn header(&self, name: &str) -> Option<&str> {
        self.headers.iter().find(|(n, _)| n.eq_ignore_ascii_case(name)).map(|(_, v)| v.as_str())
    }
}

async fn read_request(sock: &mut TcpStream) -> Option<Seen> {
    let mut buf = Vec::new();
    let mut tmp = [0u8; 4096];
    let head_end = loop {
        let n = sock.read(&mut tmp).await.ok()?;
        if n == 0 {
            return None;
        }
        buf.extend_from_slice(&tmp[..n]);
        if let Some(at) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
            break at + 4;
        }
    };
    let head = String::from_utf8_lossy(&buf[..head_end]).to_string();
    let mut lines = head.split("\r\n");
    let path = lines.next()?.split(' ').nth(1)?.to_string();
    let headers: Vec<(String, String)> =
        lines.filter_map(|l| l.split_once(':')).map(|(n, v)| (n.trim().to_string(), v.trim().to_string())).collect();
    let len: usize = headers.iter().find(|(n, _)| n.eq_ignore_ascii_case("content-length")).and_then(|(_, v)| v.parse().ok()).unwrap_or(0);
    while buf.len() < head_end + len {
        let n = sock.read(&mut tmp).await.ok()?;
        if n == 0 {
            break;
        }
        buf.extend_from_slice(&tmp[..n]);
    }
    let body = serde_json::from_slice(&buf[head_end..]).unwrap_or(Value::Null);
    Some(Seen { path, headers, body })
}

/// Answers every request with `head` (status line and headers) and the
/// `pieces` of the body one after another; keeps the connection open
/// afterwards when `hold` (a provider that stops talking).
async fn stub(head: &'static str, pieces: Vec<String>, hold: bool) -> (String, mpsc::UnboundedReceiver<Seen>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let (tx, rx) = mpsc::unbounded_channel();
    tokio::spawn(async move {
        while let Ok((mut sock, _)) = listener.accept().await {
            let tx = tx.clone();
            let pieces = pieces.clone();
            tokio::spawn(async move {
                let Some(seen) = read_request(&mut sock).await else { return };
                let _ = tx.send(seen);
                let _ = sock.write_all(format!("{head}\r\nconnection: close\r\n\r\n").as_bytes()).await;
                for p in pieces {
                    let _ = sock.write_all(p.as_bytes()).await;
                    let _ = sock.flush().await;
                    tokio::time::sleep(Duration::from_millis(5)).await;
                }
                if hold {
                    tokio::time::sleep(Duration::from_secs(60)).await;
                }
            });
        }
    });
    (format!("http://{addr}"), rx)
}

fn sse(events: &[&str]) -> Vec<String> {
    events.iter().map(|e| format!("data: {e}\n\n")).collect()
}

const SSE_OK: &str = "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream";

fn anthropic_events() -> Vec<String> {
    let mut out = vec!["event: message_start\n".to_string()];
    out.extend(sse(&[
        r#"{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5"}}"#,
        r#"{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}"#,
        r#"{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"- Ana asks "}}"#,
        r#"{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"for the report."}}"#,
        r#"{"type":"content_block_stop","index":0}"#,
        r#"{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}"#,
        r#"{"type":"message_stop"}"#,
    ]));
    out
}

fn to_stub(kind: ProviderKind, base: &str, key: &str, model: &str) -> Endpoint {
    Endpoint { kind, base_url: check_url(base, true).unwrap(), model: model.into(), api_key: key.into(), allow_private: true }
}

async fn collect(e: &Endpoint) -> (Result<Outcome>, String) {
    let mut text = String::new();
    let r = complete(e, &Request { system: "sys".into(), user: "hello".into() }, &mut |p: &str| {
        text.push_str(p);
        true
    })
    .await;
    (r, text)
}

#[tokio::test]
async fn anthropic_request_and_stream() {
    let (base, mut seen) = stub(SSE_OK, anthropic_events(), false).await;
    let (r, text) = collect(&to_stub(ProviderKind::Anthropic, &base, "sk-ant-test-123", "claude-opus-5-5")).await;
    assert_eq!(r.unwrap(), Outcome { cut: false });
    assert_eq!(text, "- Ana asks for the report.");
    let s = seen.recv().await.unwrap();
    assert_eq!(s.path, "/v1/messages");
    assert_eq!(s.header("x-api-key"), Some("sk-ant-test-123"));
    assert_eq!(s.header("anthropic-version"), Some("2026-10-21"));
    assert_eq!(s.header("anthropic-beta"), Some("server-side-fallback-2026-07-01"));
    assert!(s.header("authorization").is_none() && s.header("cookie").is_none());
    assert_eq!(s.body["model"], "claude-opus-5-5");
    assert_eq!(s.body["stream"], true);
    assert_eq!(s.body["messages"][0]["content"], "hello");
    assert_eq!(s.body["system"][0]["text"], "sys");
}

#[tokio::test]
async fn openai_request_and_stream() {
    let mut pieces = sse(&[
        r#"{"id":"c1","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}"#,
        r#"{"id":"c1","choices":[{"index":0,"delta":{"content":"Olá, "}}]}"#,
        r#"{"id":"c1","choices":[{"index":0,"delta":{"content":"Ana."},"finish_reason":"length"}]}"#,
    ]);
    pieces.push("data: [DONE]\n\n".into());
    let (base, mut seen) = stub(SSE_OK, pieces, false).await;
    let (r, text) = collect(&to_stub(ProviderKind::OpenAi, &format!("{base}/v1"), "local-key", "llama3.1")).await;
    assert_eq!(r.unwrap(), Outcome { cut: true });
    assert_eq!(text, "Olá, Ana.");
    let s = seen.recv().await.unwrap();
    assert_eq!(s.path, "/v1/chat/completions");
    assert_eq!(s.header("authorization"), Some("Bearer local-key"));
    assert_eq!(s.body["model"], "llama3.1");
    assert_eq!(s.body["messages"][0]["role"], "system");
    assert_eq!(s.body["messages"][1]["content"], "hello");
    // No key: no Authorization header (local servers).
    let (base, mut seen) = stub(SSE_OK, sse(&["[DONE]"]), false).await;
    let (r, _) = collect(&to_stub(ProviderKind::OpenAi, &format!("{base}/v1"), "", "llama3.1")).await;
    r.unwrap();
    assert!(seen.recv().await.unwrap().header("authorization").is_none());
}

#[tokio::test]
async fn answers_that_are_not_streamed() {
    let body = r#"{"choices":[{"message":{"role":"assistant","content":"whole"},"finish_reason":"stop"}]}"#.to_string();
    let (base, _seen) = stub("HTTP/1.1 200 OK\r\ncontent-type: application/json", vec![body], false).await;
    let (r, text) = collect(&to_stub(ProviderKind::OpenAi, &base, "", "m")).await;
    r.unwrap();
    assert_eq!(text, "whole");
}

#[tokio::test]
async fn provider_errors() {
    let (base, _s) = stub(
        "HTTP/1.1 429 Too Many Requests\r\ncontent-type: application/json\r\nretry-after: 7",
        vec![r#"{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}"#.into()],
        false,
    )
    .await;
    let (r, _) = collect(&to_stub(ProviderKind::Anthropic, &base, "sk-ant-test-123", "claude-opus-5-5")).await;
    let e = r.unwrap_err();
    assert_eq!(e.kind, ErrorKind::Server);
    assert!(e.message.contains("rate limit"));
    let detail = e.detail.unwrap();
    assert!(detail.contains("429") && detail.contains("slow down") && detail.contains("retry after 7"), "{detail}");

    let (base, _s) = stub(
        "HTTP/1.1 401 Unauthorized\r\ncontent-type: application/json",
        vec![r#"{"error":{"message":"Incorrect API key provided: sk-wrong-key-999"}}"#.into()],
        false,
    )
    .await;
    let (r, _) = collect(&to_stub(ProviderKind::OpenAi, &base, "sk-wrong-key-999", "m")).await;
    let e = r.unwrap_err();
    assert!(e.message.contains("API key"));
    assert!(!format!("{e:?}").contains("sk-wrong-key-999"));

    // An error inside the stream, after some text.
    let mut pieces = sse(&[r#"{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"par"}}"#]);
    pieces.extend(sse(&[r#"{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}"#]));
    let (base, _s) = stub(SSE_OK, pieces, false).await;
    let (r, text) = collect(&to_stub(ProviderKind::Anthropic, &base, "k-123456", "claude-opus-5-5")).await;
    assert_eq!(r.unwrap_err().kind, ErrorKind::Network);
    assert_eq!(text, "par");

    // The connection closes before the end.
    let pieces = sse(&[r#"{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"half"}}"#]);
    let (base, _s) = stub(SSE_OK, pieces, false).await;
    let (r, text) = collect(&to_stub(ProviderKind::Anthropic, &base, "k-123456", "claude-opus-5-5")).await;
    assert!(r.unwrap_err().message.contains("cut off"));
    assert_eq!(text, "half");
}

#[tokio::test]
async fn stops_when_told() {
    let pieces = sse(&[r#"{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"first"}}"#]);
    let (base, _s) = stub(SSE_OK, pieces, true).await;
    let e = to_stub(ProviderKind::Anthropic, &base, "k-123456", "claude-opus-5-5");
    let started = Instant::now();
    let mut pieces = 0;
    let r = complete(&e, &Request { system: String::new(), user: String::new() }, &mut |_: &str| {
        pieces += 1;
        false
    })
    .await;
    assert!(r.is_ok());
    assert_eq!(pieces, 1);
    assert!(started.elapsed() < Duration::from_secs(10));
}

#[tokio::test]
async fn private_addresses_are_refused_on_the_web() {
    let (base, mut seen) = stub(SSE_OK, anthropic_events(), false).await;
    let port = base.rsplit(':').next().unwrap().to_string();
    let mut e = to_stub(ProviderKind::Anthropic, &base, "k-123456", "claude-opus-5-5");
    e.allow_private = false;
    let (r, _) = collect(&e).await;
    assert_eq!(r.unwrap_err().kind, ErrorKind::Invalid);
    // A name that resolves to a loopback address is refused when connecting.
    e.base_url = Url::parse(&format!("https://localhost:{port}")).unwrap();
    let (r, _) = collect(&e).await;
    assert!(r.is_err());
    assert!(seen.try_recv().is_err(), "nothing reached the local server");
}

use reqwest::Url;

/// Keys kept apart, like the desktop's credential store.
#[derive(Default)]
struct MemoryKeys(Mutex<HashMap<String, String>>);

impl KeyStore for MemoryKeys {
    fn get(&self, owner: &str) -> Option<String> {
        self.0.lock().get(owner).cloned()
    }
    fn set(&self, owner: &str, key: &str) -> Result<()> {
        self.0.lock().insert(owner.into(), key.into());
        Ok(())
    }
    fn forget(&self, owner: &str) -> Result<()> {
        self.0.lock().remove(owner);
        Ok(())
    }
}

fn settings(enabled: bool, provider: Choice, base_url: &str, model: &str) -> Settings {
    Settings { enabled, provider, model: model.into(), base_url: base_url.into() }
}

#[test]
fn the_key_never_leaves_the_engine() {
    let store = Arc::new(Store::memory().unwrap());
    let web = Policy::default();
    let owner = "ana@example.com";
    // Turning it on needs a key.
    let e = save(&store, owner, &web, settings(true, Choice::Anthropic, "", ""), None, false).unwrap_err();
    assert_eq!(e.kind, ErrorKind::Invalid);
    let v = save(&store, owner, &web, settings(true, Choice::Anthropic, "", ""), Some(" sk-ant-secret-0001 ".into()), false).unwrap();
    assert!(v.key_saved && v.settings.enabled);
    let json = serde_json::to_string(&v).unwrap();
    assert!(!json.contains("sk-ant-secret-0001"), "{json}");
    assert!(json.contains("\"keySaved\":true"));
    let kept = serde_json::to_string(&store.get_value(owner, SETTINGS_KV).unwrap()).unwrap();
    assert!(!kept.contains("secret"));
    assert_eq!(endpoint(&store, owner, &web).unwrap().api_key, "sk-ant-secret-0001");
    // Saving again without a key keeps it; changing the model keeps it.
    let v = save(&store, owner, &web, settings(true, Choice::Anthropic, "", "claude-sonnet-5-5"), None, false).unwrap();
    assert!(v.key_saved);
    assert_eq!(endpoint(&store, owner, &web).unwrap().model, "claude-sonnet-5-5");
    // Removing it while on is refused for Anthropic; off it works.
    assert!(save(&store, owner, &web, settings(true, Choice::Anthropic, "", ""), None, true).is_err());
    let v = save(&store, owner, &web, settings(false, Choice::Anthropic, "", ""), None, true).unwrap();
    assert!(!v.key_saved);
    assert!(endpoint(&store, owner, &web).is_err());
    assert!(save(&store, owner, &web, Settings::default(), Some("has space".into()), false).is_err());
}

#[test]
fn a_key_goes_only_where_it_was_saved_for() {
    let store = Arc::new(Store::memory().unwrap());
    let web = Policy::default();
    let owner = "ana";
    save(&store, owner, &web, settings(true, Choice::Anthropic, "", ""), Some("sk-ant-mine".into()), false).unwrap();
    // Pointing the assistant somewhere else does not take the key along.
    let v = save(&store, owner, &web, settings(true, Choice::Openai, "https://llm.example.net/v1", "m"), None, false).unwrap();
    assert!(!v.key_saved);
    assert_eq!(endpoint(&store, owner, &web).unwrap().api_key, "");
    assert!(save(&store, owner, &web, settings(true, Choice::Anthropic, "", ""), None, false).is_err());
    // Nor does a gateway address for the same provider.
    save(&store, owner, &web, settings(true, Choice::Anthropic, "", ""), Some("sk-ant-mine".into()), false).unwrap();
    let e = save(&store, owner, &web, settings(true, Choice::Anthropic, "https://gw.example.net", ""), None, false).unwrap_err();
    assert_eq!(e.kind, ErrorKind::Invalid);
    assert_eq!(endpoint(&store, owner, &web).unwrap().api_key, "sk-ant-mine");
    // The server's provider leaves the key as it is, for coming back.
    let shared = SharedProvider { kind: ProviderKind::Anthropic, base_url: String::new(), model: String::new(), api_key: "admin".into() };
    let policy = Policy { shared: Some(shared), ..Policy::default() };
    save(&store, owner, &policy, settings(true, Choice::Server, "", ""), None, false).unwrap();
    let v = save(&store, owner, &policy, settings(true, Choice::Anthropic, "", ""), None, false).unwrap();
    assert!(v.key_saved);
    assert_eq!(endpoint(&store, owner, &policy).unwrap().api_key, "sk-ant-mine");
}

#[test]
fn addresses_follow_the_shell() {
    let store = Arc::new(Store::memory().unwrap());
    let web = Policy::default();
    let desktop = Policy { allow_private: true, keys: Some(Arc::new(MemoryKeys::default())), ..Policy::default() };
    let owner = "ana";
    let local = settings(true, Choice::Openai, "http://localhost:11434/v1/", "llama3.1");
    assert!(save(&store, owner, &web, local.clone(), None, false).is_err());
    assert!(save(&store, owner, &web, settings(true, Choice::Openai, "https://10.1.2.3/v1", "m"), None, false).is_err());
    let v = save(&store, owner, &desktop, local, None, false).unwrap();
    assert_eq!(v.settings.base_url, "http://localhost:11434/v1");
    assert!(v.allow_private && !v.key_saved);
    let e = endpoint(&store, owner, &desktop).unwrap();
    assert_eq!((e.kind, e.api_key.as_str(), e.allow_private), (ProviderKind::OpenAi, "", true));
    assert!(save(&store, owner, &desktop, settings(true, Choice::Openai, "", "m"), None, false).is_err());
    assert!(save(&store, owner, &desktop, settings(true, Choice::Openai, "https://x.example/v1", ""), None, false).is_err());
    // The desktop keeps keys in its own store, not in the database.
    save(&store, owner, &desktop, settings(true, Choice::Openai, "https://x.example/v1", "m"), Some("desk-key-1".into()), false).unwrap();
    assert_eq!(endpoint(&store, owner, &desktop).unwrap().api_key, "desk-key-1");
    assert!(store.get_value(owner, KEY_KV).unwrap().is_none());
}

#[test]
fn the_servers_provider() {
    let store = Arc::new(Store::memory().unwrap());
    let owner = "ana";
    let none = Policy::default();
    assert!(save(&store, owner, &none, settings(true, Choice::Server, "", ""), None, false).is_err());
    let shared = SharedProvider {
        kind: ProviderKind::OpenAi,
        base_url: "http://10.0.0.5:8000/v1".into(),
        model: "qwen".into(),
        api_key: "admin-key-77".into(),
    };
    let policy = Policy { shared: Some(shared), ..Policy::default() };
    assert!(!format!("{policy:?}").contains("admin-key-77"));
    let v = save(&store, owner, &policy, settings(true, Choice::Server, "", ""), None, false).unwrap();
    let json = serde_json::to_string(&v).unwrap();
    assert!(!json.contains("admin-key-77") && !json.contains("10.0.0.5"), "{json}");
    let e = endpoint(&store, owner, &policy).unwrap();
    assert_eq!((e.api_key.as_str(), e.model.as_str(), e.allow_private), ("admin-key-77", "qwen", true));
    let off = Policy { available: false, ..Policy::default() };
    assert!(!view(&store, owner, &off).available);
    assert_eq!(endpoint(&store, owner, &off).unwrap_err().kind, ErrorKind::Unsupported);
}

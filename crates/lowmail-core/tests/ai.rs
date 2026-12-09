//! The AI assistant through the RPC, with a signed-in account and a local
//! stub standing in for the provider (no real provider is called).

use std::sync::Arc;
use std::time::Duration;

use lowmail_core::ai::Policy;
use lowmail_core::model::*;
use lowmail_core::rpc::dispatch;
use lowmail_core::service::MailClient;
use lowmail_core::store::Store;
use serde_json::{Value, json};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;
use tokio::sync::mpsc;

const KEY: &str = "sk-ant-test-key-0042";

async fn setup() -> (lowmail_testserver::Server, Arc<MailClient>) {
    let server = lowmail_testserver::start(lowmail_testserver::Config { imap_port: 0, smtp_port: 0, sieve_port: 0, ..Default::default() })
        .await
        .unwrap();
    let ep = |addr: std::net::SocketAddr| Endpoint {
        host: addr.ip().to_string(),
        port: addr.port(),
        security: Security::None,
        accept_invalid_certs: false,
    };
    let account = AccountConfig {
        id: "alice@lowmail.test".into(),
        label: String::new(),
        name: "Alice".into(),
        email: "alice@lowmail.test".into(),
        username: "alice@lowmail.test".into(),
        imap: ep(server.imap_addr()),
        smtp: ep(server.smtp_addr()),
        sieve: None,
        smtp_auth: true,
    };
    let store = Arc::new(Store::memory().unwrap());
    let client = MailClient::connect(account, "alice".into(), store, "alice@lowmail.test".into(), 2).await.unwrap();
    // The stub listens on 127.0.0.1, which only the desktop may reach.
    client.ai().set_policy(Arc::new(Policy { allow_private: true, ..Policy::default() }));
    (server, client)
}

/// An Anthropic-like provider: every request's body goes to the channel and
/// the answer streams `words`; with `hold`, the answer never ends.
async fn provider(words: &'static [&'static str], hold: bool) -> (String, mpsc::UnboundedReceiver<Value>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let (tx, rx) = mpsc::unbounded_channel();
    tokio::spawn(async move {
        while let Ok((mut sock, _)) = listener.accept().await {
            let tx = tx.clone();
            tokio::spawn(async move {
                let mut buf = Vec::new();
                let mut tmp = [0u8; 8192];
                loop {
                    let n = sock.read(&mut tmp).await.unwrap_or(0);
                    if n == 0 {
                        return;
                    }
                    buf.extend_from_slice(&tmp[..n]);
                    if let Some(at) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                        let head = String::from_utf8_lossy(&buf[..at]).to_lowercase();
                        let len: usize =
                            head.lines().find_map(|l| l.strip_prefix("content-length:")).and_then(|v| v.trim().parse().ok()).unwrap_or(0);
                        if buf.len() >= at + 4 + len {
                            let _ = tx.send(serde_json::from_slice(&buf[at + 4..at + 4 + len]).unwrap_or(Value::Null));
                            break;
                        }
                    }
                }
                let _ = sock.write_all(b"HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\nconnection: close\r\n\r\n").await;
                for w in words {
                    let event = json!({"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": w}});
                    let _ = sock.write_all(format!("event: content_block_delta\ndata: {event}\n\n").as_bytes()).await;
                    tokio::time::sleep(Duration::from_millis(20)).await;
                }
                if hold {
                    tokio::time::sleep(Duration::from_secs(120)).await;
                }
                let _ = sock.write_all(b"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n").await;
            });
        }
    });
    (format!("http://{addr}"), rx)
}

async fn turn_on(c: &Arc<MailClient>, base: &str) {
    let view = dispatch(c, "ai.save", json!({ "settings": { "enabled": true, "provider": "anthropic", "baseUrl": base }, "apiKey": KEY }))
        .await
        .unwrap();
    assert_eq!(view["keySaved"], true);
    assert!(!view.to_string().contains(KEY));
}

/// Polls until the answer is complete; returns its text and the last poll.
async fn answer(c: &Arc<MailClient>, id: &str) -> (String, Value) {
    let mut text = String::new();
    let mut offset = 0u64;
    for _ in 0..50 {
        let p = dispatch(c, "ai.poll", json!({ "id": id, "offset": offset })).await.unwrap();
        text.push_str(p["text"].as_str().unwrap());
        offset = p["next"].as_u64().unwrap();
        if p["done"] == true {
            return (text, p);
        }
    }
    panic!("the answer never ended");
}

#[tokio::test]
async fn summary_streams_and_the_key_stays_inside() {
    let (_server, c) = setup().await;
    let (base, mut seen) = provider(&["- Bob ", "sends the ", "report."], false).await;
    turn_on(&c, &base).await;
    for method in ["ai.get", "settings.get"] {
        let v = dispatch(&c, method, json!({})).await.unwrap();
        assert!(!v.to_string().contains(KEY), "{method} must not return the key");
    }

    let page = c.list("INBOX", 0, 5, &Sort::default(), &Filter::default()).await.unwrap();
    let first = &page.items[0];
    let started =
        dispatch(&c, "ai.start", json!({ "task": "summarize", "folder": "INBOX", "uid": first.uid, "thread": true, "language": "pt-BR" }))
            .await
            .unwrap();
    let (text, last) = answer(&c, started["id"].as_str().unwrap()).await;
    assert_eq!(text, "- Bob sends the report.");
    assert!(last.get("error").is_none(), "{last}");
    let body = seen.recv().await.unwrap();
    let user = body["messages"][0]["content"].as_str().unwrap();
    assert!(user.contains("<mail index=") && user.contains(&first.subject), "{user}");
    let system = body["system"][0]["text"].as_str().unwrap();
    assert!(system.contains("untrusted") && system.contains("Brazilian Portuguese"));
    // The finished request is still there for a repeated poll, then forgotten on cancel.
    let id = started["id"].as_str().unwrap();
    dispatch(&c, "ai.cancel", json!({ "id": id })).await.unwrap();
    assert_eq!(dispatch(&c, "ai.poll", json!({ "id": id })).await.unwrap_err().kind, lowmail_core::ErrorKind::NotFound);
}

#[tokio::test]
async fn draft_reply_reads_the_original_and_follows_the_instruction() {
    let (_server, c) = setup().await;
    let (base, mut seen) = provider(&["Olá,\n\n", "pode ser na quinta?"], false).await;
    turn_on(&c, &base).await;
    let page = c.list("INBOX", 0, 1, &Sort::default(), &Filter::default()).await.unwrap();
    let uid = page.items[0].uid;
    let started = dispatch(
        &c,
        "ai.start",
        json!({ "task": "draft", "source": { "folder": "INBOX", "uid": uid }, "instruction": "aceitar, propor quinta", "subject": "Re: x" }),
    )
    .await
    .unwrap();
    let (text, _) = answer(&c, started["id"].as_str().unwrap()).await;
    assert_eq!(text, "Olá,\n\npode ser na quinta?");
    let body = seen.recv().await.unwrap();
    let user = body["messages"][0]["content"].as_str().unwrap();
    assert!(user.contains("<instruction>\naceitar, propor quinta\n</instruction>"));
    assert!(user.contains("<mail index="));
}

#[tokio::test]
async fn requests_can_be_cancelled_and_are_checked() {
    let (_server, c) = setup().await;
    // Off: nothing starts.
    let e = dispatch(&c, "ai.start", json!({ "task": "rewrite", "text": "hi", "style": "formal" })).await.unwrap_err();
    assert_eq!(e.kind, lowmail_core::ErrorKind::Invalid);
    let (base, _seen) = provider(&["first "], true).await;
    turn_on(&c, &base).await;
    let e = dispatch(&c, "ai.start", json!({ "task": "rewrite", "text": "x".repeat(20_001), "style": "formal" })).await.unwrap_err();
    assert_eq!(e.kind, lowmail_core::ErrorKind::TooLarge);
    assert!(dispatch(&c, "ai.start", json!({ "task": "draft", "instruction": "  " })).await.is_err());
    assert!(dispatch(&c, "ai.start", json!({ "task": "unknown" })).await.is_err());

    let started = dispatch(&c, "ai.start", json!({ "task": "rewrite", "text": "hello there", "style": "shorter" })).await.unwrap();
    let id = started["id"].as_str().unwrap().to_string();
    let p = dispatch(&c, "ai.poll", json!({ "id": id, "offset": 0 })).await.unwrap();
    assert_eq!(p["text"], "first ");
    assert_eq!(p["done"], false);
    assert!(dispatch(&c, "ai.poll", json!({ "id": id, "offset": 999 })).await.is_err());
    dispatch(&c, "ai.cancel", json!({ "id": id })).await.unwrap();
    assert!(dispatch(&c, "ai.poll", json!({ "id": id, "offset": 0 })).await.is_err());

    // Signing out stops what is still running.
    let started =
        dispatch(&c, "ai.start", json!({ "task": "search", "request": "faturas do mês passado", "today": "2026-03-10" })).await.unwrap();
    let id = started["id"].as_str().unwrap().to_string();
    c.close().await;
    assert!(dispatch(&c, "ai.poll", json!({ "id": id })).await.is_err());
}

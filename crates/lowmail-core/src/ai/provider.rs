//! The model providers: Anthropic's Messages API and OpenAI-compatible chat
//! completions (OpenAI, Ollama, llama.cpp, vLLM…), both streamed as
//! server-sent events over reqwest on rustls. No SDK: Rust has no official
//! Anthropic one and the two requests are small.
//!
//! Requests carry no cookies, go through no proxy, follow no redirects and,
//! unless the policy allows it (desktop, or an address the server's admin
//! chose), never reach private, loopback or link-local addresses: the names
//! are resolved through the same guard as one-click unsubscribe, so a user
//! of the web server cannot point it at the server's own network.

use std::fmt;
use std::net::IpAddr;
use std::time::Duration;

use reqwest::Url;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

use crate::error::{Error, ErrorKind, Result};
use crate::unsubscribe::{GuardedResolver, is_public_ip};

pub const ANTHROPIC_URL: &str = "https://api.anthropic.com";
/// The model used when the settings name none (Anthropic).
pub const DEFAULT_MODEL: &str = "claude-opus-5-5";
const ANTHROPIC_VERSION: &str = "2026-10-21";
/// Server-side refusal fallbacks (`fallbacks: "default"`), for the models that take them.
const FALLBACK_BETA: &str = "server-side-fallback-2026-07-01";
const CONNECT_TIMEOUT: Duration = Duration::from_secs(15);
/// Longest wait for the answer to start and for each next piece of it.
const IDLE_TIMEOUT: Duration = Duration::from_secs(90);
/// Output tokens asked for (thinking included); answers are short, the cap
/// only keeps a runaway answer bounded.
const MAX_TOKENS: u32 = 16000;
/// Longest answer kept, in bytes: the rest is dropped and the answer marked cut.
pub(crate) const MAX_OUTPUT: usize = 64 * 1024;
/// Raw bytes read from one answer (events, JSON, thinking blocks…).
const MAX_RAW: usize = 16 * 1024 * 1024;
/// A line of an event stream longer than this is not a provider talking.
const MAX_LINE: usize = 1024 * 1024;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
pub enum ProviderKind {
    #[default]
    #[serde(rename = "anthropic")]
    Anthropic,
    /// OpenAI's chat completions API, which most local model servers speak.
    #[serde(rename = "openai")]
    OpenAi,
}

/// Where one request goes. The key never leaves the engine: `Debug` hides it.
#[derive(Clone)]
pub struct Endpoint {
    pub kind: ProviderKind,
    /// Without a trailing slash: `https://api.anthropic.com`, `http://localhost:11434/v1`.
    pub base_url: Url,
    pub model: String,
    pub api_key: String,
    /// May reach private and loopback addresses and plain `http:`.
    pub allow_private: bool,
}

impl fmt::Debug for Endpoint {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Endpoint")
            .field("kind", &self.kind)
            .field("base_url", &self.base_url.as_str())
            .field("model", &self.model)
            .field("api_key", &if self.api_key.is_empty() { "" } else { "[hidden]" })
            .finish()
    }
}

/// One question: instructions, and the user turn (data and the task).
#[derive(Debug, Clone)]
pub struct Request {
    pub system: String,
    pub user: String,
}

/// How an answer ended.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct Outcome {
    /// The provider stopped at its length limit.
    pub cut: bool,
}

/// Checks an address typed in the settings: `https:` (or `http:` where
/// private addresses are allowed), no credentials, and no private IP
/// literal unless allowed. Names are checked when connecting.
pub fn check_url(text: &str, allow_private: bool) -> Result<Url> {
    let bad = || Error::invalid("Enter the provider's address, like https://api.example.com/v1.");
    let mut url = Url::parse(text.trim()).map_err(|_| bad())?;
    match url.scheme() {
        "https" => {}
        "http" if allow_private => {}
        "http" => return Err(Error::invalid("The AI provider's address must start with https://.")),
        _ => return Err(bad()),
    }
    if !url.username().is_empty() || url.password().is_some() {
        return Err(Error::invalid("Put the API key in its own field, not in the address."));
    }
    let host = url.host_str().unwrap_or_default().trim_start_matches('[').trim_end_matches(']').to_string();
    if host.is_empty() {
        return Err(bad());
    }
    if !allow_private
        && let Ok(ip) = host.parse::<IpAddr>()
        && !is_public_ip(ip)
    {
        return Err(Error::invalid("This server only lets the AI assistant reach public addresses."));
    }
    url.set_fragment(None);
    let path = url.path().trim_end_matches('/').to_string();
    url.set_path(&path);
    Ok(url)
}

/// `base` + `/path`, keeping the base's own path (`…/v1` + `/chat/completions`).
fn join(base: &Url, path: &str) -> Url {
    let mut url = base.clone();
    let joined = format!("{}/{}", base.path().trim_end_matches('/'), path);
    url.set_path(&joined);
    url
}

/// Models that take `output_config.effort` (the others reject it).
fn takes_effort(model: &str) -> bool {
    const PREFIXES: &[&str] = &[
        "claude-opus-5",
        "claude-sonnet-5",
        "claude-haiku-5",
        "claude-fable-",
        "claude-mythos-",
        "claude-opus-4-6",
        "claude-opus-4-7",
        "claude-opus-4-8",
        "claude-sonnet-4-6",
    ];
    PREFIXES.iter().any(|p| model.starts_with(p))
}

/// Models with server-side refusal fallbacks (`fallbacks: "default"`).
fn takes_fallbacks(model: &str) -> bool {
    matches!(model, "claude-opus-5-5" | "claude-opus-5" | "claude-sonnet-5-5" | "claude-fable-5-2" | "claude-fable-5-1")
}

pub(crate) fn anthropic_body(model: &str, request: &Request) -> Value {
    let mut body = json!({
        "model": model,
        "max_tokens": MAX_TOKENS,
        "stream": true,
        // The instructions are the same for every request of a task: cached
        // once they are long enough to be (short ones are silently not).
        "system": [{ "type": "text", "text": request.system, "cache_control": { "type": "ephemeral" } }],
        "messages": [{ "role": "user", "content": request.user }],
    });
    if takes_effort(model) {
        // Summaries and rewrites are simple tasks: low effort answers sooner.
        body["output_config"] = json!({ "effort": "low" });
    }
    if takes_fallbacks(model) {
        body["fallbacks"] = json!("default");
    }
    body
}

pub(crate) fn openai_body(model: &str, request: &Request) -> Value {
    json!({
        "model": model,
        "stream": true,
        "messages": [
            { "role": "system", "content": request.system },
            { "role": "user", "content": request.user },
        ],
    })
}

fn client(endpoint: &Endpoint) -> Result<reqwest::Client> {
    reqwest::Client::builder()
        .tls_backend_preconfigured((*crate::net::client_config(false)).clone())
        .no_proxy()
        .redirect(reqwest::redirect::Policy::none())
        .referer(false)
        .connect_timeout(CONNECT_TIMEOUT)
        .dns_resolver(GuardedResolver { allow_private: endpoint.allow_private })
        .user_agent(concat!("LowMail/", env!("CARGO_PKG_VERSION")))
        .build()
        .map_err(|e| Error::internal("Could not prepare the AI request.").with_detail(e.to_string()))
}

/// Removes the key from text that came back from the provider (some echo
/// part of a wrong key in their error message).
fn scrub(text: &str, key: &str) -> String {
    let mut out: String = text.chars().take(400).collect();
    if key.len() >= 6 {
        out = out.replace(key, "[key]");
    }
    out
}

/// The provider's own error message from a JSON error body, when it has one.
fn provider_message(body: &str) -> Option<String> {
    let v: Value = serde_json::from_str(body).ok()?;
    let e = v.get("error")?;
    e.get("message").and_then(Value::as_str).map(str::to_string).or_else(|| e.as_str().map(str::to_string))
}

fn status_error(status: reqwest::StatusCode, retry_after: Option<String>, body: &str, key: &str) -> Error {
    let code = status.as_u16();
    let error = match code {
        401 | 403 => Error::invalid("The AI provider did not accept the API key."),
        404 => Error::invalid("The AI provider does not know this model or address."),
        408 | 504 => Error::new(ErrorKind::Network, "The AI provider did not answer in time."),
        429 => Error::server("The AI provider's rate limit was reached. Try again in a moment."),
        400..=499 => Error::invalid("The AI provider refused the request."),
        _ => Error::new(ErrorKind::Network, "The AI provider is busy or unavailable. Try again later."),
    };
    let mut detail = format!("HTTP {code}");
    if let Some(m) = provider_message(body) {
        detail.push_str(": ");
        detail.push_str(&scrub(&m, key));
    }
    if let Some(r) = retry_after {
        detail.push_str(&format!(" (retry after {} s)", scrub(&r, key)));
    }
    error.with_detail(detail)
}

fn http_error(e: &reqwest::Error) -> Error {
    let mut detail = e.to_string();
    let mut source = std::error::Error::source(e);
    while let Some(s) = source {
        detail.push_str(": ");
        detail.push_str(&s.to_string());
        source = s.source();
    }
    let message = if e.is_timeout() { "The AI provider did not answer in time." } else { "Could not reach the AI provider." };
    Error::new(ErrorKind::Network, message).with_detail(detail)
}

/// An error event inside the stream (`overloaded_error`, `rate_limit_error`…).
fn stream_error(kind: &str, message: &str, key: &str) -> Error {
    let error = match kind {
        "rate_limit_error" => Error::server("The AI provider's rate limit was reached. Try again in a moment."),
        "overloaded_error" | "api_error" | "server_error" => {
            Error::new(ErrorKind::Network, "The AI provider is busy or unavailable. Try again later.")
        }
        _ => Error::server("The AI provider stopped with an error."),
    };
    error.with_detail(scrub(&format!("{kind}: {message}"), key))
}

fn refused() -> Error {
    Error::server("The AI provider declined to answer this request.")
}

// ---- server-sent events ----------------------------------------------------

#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct SseEvent {
    pub event: Option<String>,
    pub data: String,
}

/// Splits a byte stream into server-sent events (lines of `field: value`,
/// events ended by a blank line). Pieces may end anywhere, also inside a
/// UTF-8 character: only whole lines are decoded.
#[derive(Default)]
pub(crate) struct SseParser {
    buf: Vec<u8>,
    event: Option<String>,
    data: Option<String>,
}

impl SseParser {
    pub fn push(&mut self, chunk: &[u8]) -> Result<Vec<SseEvent>> {
        self.buf.extend_from_slice(chunk);
        let mut out = Vec::new();
        let mut start = 0;
        while let Some(at) = self.buf[start..].iter().position(|&b| b == b'\n') {
            let end = start + at;
            let mut line = &self.buf[start..end];
            if line.last() == Some(&b'\r') {
                line = &line[..line.len() - 1];
            }
            let line = String::from_utf8_lossy(line).into_owned();
            start = end + 1;
            self.line(&line, &mut out);
        }
        self.buf.drain(..start);
        if self.buf.len() > MAX_LINE {
            return Err(Error::server("The AI provider's answer could not be read.").with_detail("line too long"));
        }
        Ok(out)
    }

    /// The event left open when the stream ends without a blank line.
    pub fn finish(&mut self) -> Option<SseEvent> {
        let mut out = Vec::new();
        if !self.buf.is_empty() {
            let rest = String::from_utf8_lossy(&std::mem::take(&mut self.buf)).trim_end_matches('\r').to_string();
            self.line(&rest, &mut out);
        }
        self.line("", &mut out);
        out.pop()
    }

    fn line(&mut self, line: &str, out: &mut Vec<SseEvent>) {
        if line.is_empty() {
            if let Some(data) = self.data.take() {
                out.push(SseEvent { event: self.event.take(), data });
            }
            self.event = None;
            return;
        }
        if line.starts_with(':') {
            return;
        }
        let (field, value) = match line.split_once(':') {
            Some((f, v)) => (f, v.strip_prefix(' ').unwrap_or(v)),
            None => (line, ""),
        };
        match field {
            "data" => match &mut self.data {
                Some(d) => {
                    d.push('\n');
                    d.push_str(value);
                }
                None => self.data = Some(value.to_string()),
            },
            "event" => self.event = Some(value.to_string()),
            _ => {}
        }
    }
}

// ---- decoding the answers ---------------------------------------------------

#[derive(Default)]
pub(crate) struct Decoder {
    kind: ProviderKind,
    key: String,
    pub done: bool,
    pub cut: bool,
}

impl Decoder {
    pub fn new(kind: ProviderKind, key: &str) -> Self {
        Decoder { kind, key: key.to_string(), ..Default::default() }
    }

    /// The text one event adds, if any.
    pub fn event(&mut self, data: &str) -> Result<Option<String>> {
        match self.kind {
            ProviderKind::Anthropic => self.anthropic(data),
            ProviderKind::OpenAi => self.openai(data),
        }
    }

    fn anthropic(&mut self, data: &str) -> Result<Option<String>> {
        let Ok(v) = serde_json::from_str::<Value>(data) else { return Ok(None) };
        match v.get("type").and_then(Value::as_str).unwrap_or_default() {
            "content_block_delta" => {
                let delta = &v["delta"];
                if delta["type"] == "text_delta" {
                    return Ok(delta["text"].as_str().map(str::to_string));
                }
                Ok(None)
            }
            "message_delta" => {
                match v["delta"]["stop_reason"].as_str() {
                    Some("max_tokens") => self.cut = true,
                    Some("refusal") => return Err(refused()),
                    _ => {}
                }
                Ok(None)
            }
            "message_stop" => {
                self.done = true;
                Ok(None)
            }
            "error" => {
                let e = &v["error"];
                Err(stream_error(e["type"].as_str().unwrap_or("error"), e["message"].as_str().unwrap_or_default(), &self.key))
            }
            _ => Ok(None),
        }
    }

    fn openai(&mut self, data: &str) -> Result<Option<String>> {
        if data.trim() == "[DONE]" {
            self.done = true;
            return Ok(None);
        }
        let Ok(v) = serde_json::from_str::<Value>(data) else { return Ok(None) };
        if let Some(e) = v.get("error") {
            let message = e.get("message").and_then(Value::as_str).or_else(|| e.as_str()).unwrap_or_default();
            return Err(stream_error(e.get("type").and_then(Value::as_str).unwrap_or("error"), message, &self.key));
        }
        let choice = &v["choices"][0];
        match choice["finish_reason"].as_str() {
            Some("length") => self.cut = true,
            Some("content_filter") => return Err(refused()),
            _ => {}
        }
        Ok(choice["delta"]["content"].as_str().filter(|s| !s.is_empty()).map(str::to_string))
    }

    /// A whole answer, for servers that ignored `stream: true`.
    pub fn whole(&mut self, body: &str) -> Result<String> {
        let v: Value = serde_json::from_str(body).map_err(|_| Error::server("The AI provider's answer could not be read."))?;
        if let Some(e) = v.get("error") {
            let message = e.get("message").and_then(Value::as_str).unwrap_or_default();
            return Err(stream_error(e.get("type").and_then(Value::as_str).unwrap_or("error"), message, &self.key));
        }
        self.done = true;
        match self.kind {
            ProviderKind::Anthropic => {
                match v["stop_reason"].as_str() {
                    Some("refusal") => return Err(refused()),
                    Some("max_tokens") => self.cut = true,
                    _ => {}
                }
                let blocks = v["content"].as_array().cloned().unwrap_or_default();
                Ok(blocks.iter().filter(|b| b["type"] == "text").filter_map(|b| b["text"].as_str()).collect())
            }
            ProviderKind::OpenAi => {
                let choice = &v["choices"][0];
                if choice["finish_reason"] == "length" {
                    self.cut = true;
                }
                Ok(choice["message"]["content"].as_str().unwrap_or_default().to_string())
            }
        }
    }
}

/// Sends `request` and hands every piece of the answer to `sink` as it
/// arrives; `sink` returns false to stop reading (cancelled, or enough).
pub(crate) async fn complete(endpoint: &Endpoint, request: &Request, sink: &mut (dyn FnMut(&str) -> bool + Send)) -> Result<Outcome> {
    let (url, body) = match endpoint.kind {
        ProviderKind::Anthropic => (join(&endpoint.base_url, "v1/messages"), anthropic_body(&endpoint.model, request)),
        ProviderKind::OpenAi => (join(&endpoint.base_url, "chat/completions"), openai_body(&endpoint.model, request)),
    };
    // Checked here too: reqwest does not resolve IP literals, so the guard
    // in the resolver never sees them.
    check_url(url.as_str(), endpoint.allow_private)?;
    let mut builder = client(endpoint)?
        .post(url)
        .header(reqwest::header::CONTENT_TYPE, "application/json")
        .header(reqwest::header::ACCEPT, "text/event-stream");
    match endpoint.kind {
        ProviderKind::Anthropic => {
            builder = builder.header("x-api-key", &endpoint.api_key).header("anthropic-version", ANTHROPIC_VERSION);
            if takes_fallbacks(&endpoint.model) {
                builder = builder.header("anthropic-beta", FALLBACK_BETA);
            }
        }
        ProviderKind::OpenAi => {
            if !endpoint.api_key.is_empty() {
                builder = builder.bearer_auth(&endpoint.api_key);
            }
        }
    }
    let send = builder.body(body.to_string()).send();
    let mut response = match tokio::time::timeout(IDLE_TIMEOUT, send).await {
        Ok(r) => r.map_err(|e| http_error(&e))?,
        Err(_) => return Err(Error::new(ErrorKind::Network, "The AI provider did not answer in time.")),
    };
    let status = response.status();
    if !status.is_success() {
        let retry_after = response.headers().get("retry-after").and_then(|v| v.to_str().ok()).map(str::to_string);
        let mut text = Vec::new();
        while text.len() < 16 * 1024 {
            match tokio::time::timeout(IDLE_TIMEOUT, response.chunk()).await {
                Ok(Ok(Some(c))) => text.extend_from_slice(&c),
                _ => break,
            }
        }
        return Err(status_error(status, retry_after, &String::from_utf8_lossy(&text), &endpoint.api_key));
    }
    let streamed = response
        .headers()
        .get(reqwest::header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.to_ascii_lowercase().starts_with("text/event-stream"));
    let mut decoder = Decoder::new(endpoint.kind, &endpoint.api_key);
    let mut parser = SseParser::default();
    let mut raw = 0usize;
    let mut whole = Vec::new();
    loop {
        let chunk = match tokio::time::timeout(IDLE_TIMEOUT, response.chunk()).await {
            Err(_) => return Err(Error::new(ErrorKind::Network, "The AI provider stopped answering.")),
            Ok(Err(e)) => return Err(http_error(&e)),
            Ok(Ok(None)) => break,
            Ok(Ok(Some(c))) => c,
        };
        raw += chunk.len();
        if raw > MAX_RAW {
            return Err(Error::server("The AI provider's answer is too long."));
        }
        if !streamed {
            whole.extend_from_slice(&chunk);
            continue;
        }
        for event in parser.push(&chunk)? {
            if let Some(text) = decoder.event(&event.data)?
                && !sink(&text)
            {
                return Ok(Outcome { cut: decoder.cut });
            }
            if decoder.done {
                return Ok(Outcome { cut: decoder.cut });
            }
        }
    }
    if !streamed {
        let text = decoder.whole(&String::from_utf8_lossy(&whole))?;
        sink(&text);
        return Ok(Outcome { cut: decoder.cut });
    }
    if let Some(event) = parser.finish()
        && let Some(text) = decoder.event(&event.data)?
    {
        sink(&text);
    }
    if decoder.done || decoder.cut {
        Ok(Outcome { cut: decoder.cut })
    } else {
        Err(Error::new(ErrorKind::Network, "The AI provider's answer was cut off."))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn events_split_anywhere() {
        let stream = "event: message_start\ndata: {\"a\":1}\n\n: ping\r\ndata: caf\u{e9}\r\ndata: two\r\n\r\ndata: [DONE]\n\n";
        let bytes = stream.as_bytes();
        for cut in 0..bytes.len() {
            let mut p = SseParser::default();
            let mut events = p.push(&bytes[..cut]).unwrap();
            events.extend(p.push(&bytes[cut..]).unwrap());
            assert_eq!(
                events,
                vec![
                    SseEvent { event: Some("message_start".into()), data: "{\"a\":1}".into() },
                    SseEvent { event: None, data: "caf\u{e9}\ntwo".into() },
                    SseEvent { event: None, data: "[DONE]".into() },
                ],
                "cut at {cut}"
            );
        }
    }

    #[test]
    fn open_event_at_the_end() {
        let mut p = SseParser::default();
        assert!(p.push(b"data: last").unwrap().is_empty());
        assert_eq!(p.finish(), Some(SseEvent { event: None, data: "last".into() }));
    }

    #[test]
    fn anthropic_stream() {
        let mut d = Decoder::new(ProviderKind::Anthropic, "sk-secret");
        let events = [
            r#"{"type":"message_start","message":{"id":"msg_1"}}"#,
            r#"{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}"#,
            r#"{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}"#,
            r#"{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello"}}"#,
            r#"{"type":"ping"}"#,
            r#"{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":" world"}}"#,
            r#"{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":12}}"#,
        ];
        let text: String = events.iter().filter_map(|e| d.event(e).unwrap()).collect();
        assert_eq!(text, "Hello world");
        assert!(d.cut && !d.done);
        d.event(r#"{"type":"message_stop"}"#).unwrap();
        assert!(d.done);
    }

    #[test]
    fn anthropic_errors_and_refusals() {
        let mut d = Decoder::new(ProviderKind::Anthropic, "sk-secret-key");
        let e = d.event(r#"{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}"#).unwrap_err();
        assert_eq!(e.kind, ErrorKind::Network);
        let e = d.event(r#"{"type":"message_delta","delta":{"stop_reason":"refusal"}}"#).unwrap_err();
        assert!(e.message.contains("declined"));
        let e = d.event(r#"{"type":"error","error":{"type":"invalid_request_error","message":"bad key sk-secret-key"}}"#).unwrap_err();
        assert!(!e.detail.unwrap().contains("sk-secret-key"));
    }

    #[test]
    fn openai_stream() {
        let mut d = Decoder::new(ProviderKind::OpenAi, "");
        let events = [
            r#"{"choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}"#,
            r#"{"choices":[{"index":0,"delta":{"content":"Olá"}}]}"#,
            r#"{"choices":[{"index":0,"delta":{"content":", tudo bem?"},"finish_reason":null}]}"#,
            r#"{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}"#,
        ];
        let text: String = events.iter().filter_map(|e| d.event(e).unwrap()).collect();
        assert_eq!(text, "Olá, tudo bem?");
        assert!(!d.done);
        d.event("[DONE]").unwrap();
        assert!(d.done && !d.cut);
        let e = d.event(r#"{"error":{"message":"model not found","type":"invalid_request_error"}}"#).unwrap_err();
        assert_eq!(e.kind, ErrorKind::Server);
    }

    #[test]
    fn whole_answers() {
        let mut d = Decoder::new(ProviderKind::Anthropic, "");
        let body = r#"{"content":[{"type":"thinking","thinking":""},{"type":"text","text":"Hi"}],"stop_reason":"end_turn"}"#;
        assert_eq!(d.whole(body).unwrap(), "Hi");
        let mut d = Decoder::new(ProviderKind::OpenAi, "");
        let body = r#"{"choices":[{"message":{"role":"assistant","content":"Oi"},"finish_reason":"length"}]}"#;
        assert_eq!(d.whole(body).unwrap(), "Oi");
        assert!(d.cut);
    }

    #[test]
    fn request_bodies() {
        let r = Request { system: "sys".into(), user: "hello".into() };
        let b = anthropic_body("claude-opus-5-5", &r);
        assert_eq!(b["model"], "claude-opus-5-5");
        assert_eq!(b["stream"], true);
        assert_eq!(b["system"][0]["text"], "sys");
        assert_eq!(b["messages"][0]["role"], "user");
        assert_eq!(b["messages"][0]["content"], "hello");
        assert_eq!(b["output_config"]["effort"], "low");
        assert_eq!(b["fallbacks"], "default");
        assert!(b.get("temperature").is_none());
        let b = anthropic_body("claude-haiku-4-5", &r);
        assert!(b.get("output_config").is_none() && b.get("fallbacks").is_none());
        let b = openai_body("llama3.1", &r);
        assert_eq!(b["messages"][0]["role"], "system");
        assert_eq!(b["messages"][1]["content"], "hello");
        assert_eq!(b["stream"], true);
    }

    #[test]
    fn addresses() {
        assert_eq!(check_url("https://api.anthropic.com/", false).unwrap().as_str(), "https://api.anthropic.com/");
        assert_eq!(check_url("https://example.com/v1/", false).unwrap().as_str(), "https://example.com/v1");
        assert!(check_url("http://example.com/v1", false).is_err());
        assert!(check_url("http://localhost:11434/v1", true).is_ok());
        assert!(check_url("https://127.0.0.1/v1", false).is_err());
        assert!(check_url("https://[::1]/v1", false).is_err());
        assert!(check_url("https://10.0.0.2/v1", false).is_err());
        assert!(check_url("https://user:pw@example.com/v1", true).is_err());
        assert!(check_url("ftp://example.com", true).is_err());
        assert_eq!(join(&check_url("http://localhost:11434/v1", true).unwrap(), "chat/completions").path(), "/v1/chat/completions");
        assert_eq!(join(&check_url("https://api.anthropic.com", false).unwrap(), "v1/messages").path(), "/v1/messages");
    }

    #[test]
    fn keys_stay_hidden() {
        let e = Endpoint {
            kind: ProviderKind::Anthropic,
            base_url: Url::parse(ANTHROPIC_URL).unwrap(),
            model: DEFAULT_MODEL.into(),
            api_key: "sk-ant-very-secret".into(),
            allow_private: false,
        };
        assert!(!format!("{e:?}").contains("very-secret"));
        let err = status_error(
            reqwest::StatusCode::UNAUTHORIZED,
            None,
            r#"{"error":{"message":"Incorrect API key provided: sk-ant-very-secret"}}"#,
            &e.api_key,
        );
        assert!(!format!("{err:?}").contains("very-secret"));
    }
}

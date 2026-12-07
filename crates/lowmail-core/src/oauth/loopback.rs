//! The desktop's redirect target (RFC 8252, section 7.3): a listener on
//! 127.0.0.1 at a random port that waits for the browser to come back from
//! the provider with the authorization code.
//!
//! Only `GET /callback` with the `state` of the sign-in in progress counts;
//! anything else (another program poking the port, a stale tab, a favicon
//! request) gets a short answer and the wait goes on, so it can neither
//! finish nor cancel the sign-in. The page the browser shows carries no
//! token or code.

use std::time::Duration;

use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};

use super::{AuthRequest, authorization_error, codes};
use crate::{Error, ErrorKind, Result};

/// Longest request head read from the browser.
const MAX_HEAD: usize = 8 * 1024;
/// How long one connection may take to send its request.
const READ_TIMEOUT: Duration = Duration::from_secs(10);

pub struct Loopback {
    listener: TcpListener,
    redirect_uri: String,
}

/// What the browser tab shows once it is back.
#[derive(Debug, Clone)]
pub struct Pages {
    pub done: String,
    pub failed: String,
}

impl Default for Pages {
    fn default() -> Self {
        Pages {
            done: "You are signed in. Close this tab and return to LowMail.".into(),
            failed: "The sign-in did not finish. Return to LowMail and try again.".into(),
        }
    }
}

enum Outcome {
    Code(String),
    Refused(Error),
}

impl Loopback {
    /// Listens on 127.0.0.1 at a port the system picks.
    pub async fn bind() -> Result<Loopback> {
        let listener = TcpListener::bind(("127.0.0.1", 0))
            .await
            .map_err(|e| Error::internal("Could not wait for the browser to come back.").with_detail(e.to_string()))?;
        let port = listener.local_addr().map_err(|e| Error::internal("Could not wait for the browser.").with_detail(e.to_string()))?.port();
        Ok(Loopback { listener, redirect_uri: format!("http://127.0.0.1:{port}/callback") })
    }

    pub fn redirect_uri(&self) -> &str {
        &self.redirect_uri
    }

    /// Waits up to `limit` for the browser to bring back the code of
    /// `request`.
    pub async fn wait(self, request: &AuthRequest, limit: Duration, pages: &Pages) -> Result<String> {
        let waiting = async {
            loop {
                let Ok((stream, _)) = self.listener.accept().await else { continue };
                match answer(stream, request, pages).await {
                    Some(Outcome::Code(code)) => return Ok(code),
                    Some(Outcome::Refused(e)) => return Err(e),
                    None => continue,
                }
            }
        };
        match tokio::time::timeout(limit, waiting).await {
            Ok(result) => result,
            Err(_) => Err(Error::new(ErrorKind::Auth, "The sign-in was not finished in the browser in time.").with_code(codes::STATE)),
        }
    }
}

/// Reads one request; `None` when it is not the answer of this sign-in.
async fn answer(mut stream: TcpStream, request: &AuthRequest, pages: &Pages) -> Option<Outcome> {
    let head = tokio::time::timeout(READ_TIMEOUT, read_head(&mut stream)).await.ok()??;
    let line = head.lines().next().unwrap_or("");
    let mut parts = line.split(' ');
    let (method, target) = (parts.next().unwrap_or(""), parts.next().unwrap_or(""));
    let (path, query) = target.split_once('?').unwrap_or((target, ""));
    if method != "GET" || path != "/callback" {
        respond(&mut stream, "404 Not Found", "").await;
        return None;
    }
    let mut state = None;
    let mut code = None;
    let mut error = None;
    let mut description = None;
    for (k, v) in url::form_urlencoded::parse(query.as_bytes()) {
        match &*k {
            "state" => state = Some(v.into_owned()),
            "code" => code = Some(v.into_owned()),
            "error" => error = Some(v.into_owned()),
            "error_description" => description = Some(v.into_owned()),
            _ => {}
        }
    }
    if request.check_state(state.as_deref()).is_err() {
        respond(&mut stream, "400 Bad Request", &pages.failed).await;
        return None;
    }
    if let Some(error) = error {
        respond(&mut stream, "200 OK", &pages.failed).await;
        return Some(Outcome::Refused(authorization_error(&error, description.as_deref())));
    }
    match code.filter(|c| !c.is_empty()) {
        Some(code) => {
            respond(&mut stream, "200 OK", &pages.done).await;
            Some(Outcome::Code(code))
        }
        None => {
            respond(&mut stream, "400 Bad Request", &pages.failed).await;
            None
        }
    }
}

async fn read_head(stream: &mut TcpStream) -> Option<String> {
    let mut buf = Vec::with_capacity(1024);
    let mut chunk = [0u8; 1024];
    while !buf.windows(4).any(|w| w == b"\r\n\r\n") {
        let n = stream.read(&mut chunk).await.ok()?;
        if n == 0 || buf.len() + n > MAX_HEAD {
            return None;
        }
        buf.extend_from_slice(&chunk[..n]);
    }
    String::from_utf8(buf).ok()
}

async fn respond(stream: &mut TcpStream, status: &str, text: &str) {
    let text = text.replace('&', "&amp;").replace('<', "&lt;").replace('>', "&gt;");
    let body = format!(
        "<!doctype html><html><head><meta charset=\"utf-8\"><title>LowMail</title></head>\
         <body style=\"font-family:sans-serif;margin:3rem\"><p>{text}</p></body></html>"
    );
    let head = format!(
        "HTTP/1.1 {status}\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: {}\r\n\
         Cache-Control: no-store\r\nContent-Security-Policy: default-src 'none'; style-src 'unsafe-inline'\r\n\
         Referrer-Policy: no-referrer\r\nConnection: close\r\n\r\n",
        body.len()
    );
    let _ = stream.write_all(head.as_bytes()).await;
    let _ = stream.write_all(body.as_bytes()).await;
    let _ = stream.shutdown().await;
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::oauth::{Discovered, Provider};

    fn provider() -> Provider {
        let endpoints = Discovered {
            auth_url: "https://id.example.com/authorize".into(),
            token_url: "https://id.example.com/token".into(),
            issuer: Some("https://id.example.com".into()),
        };
        Provider::generic("Example", "client", None, endpoints, Vec::new())
    }

    async fn get(uri: &str, path: &str) -> String {
        let addr = uri.trim_start_matches("http://").split('/').next().unwrap().to_string();
        let mut s = TcpStream::connect(addr).await.unwrap();
        s.write_all(format!("GET {path} HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n").as_bytes()).await.unwrap();
        let mut out = String::new();
        s.read_to_string(&mut out).await.unwrap();
        out
    }

    #[tokio::test]
    async fn only_the_matching_state_finishes() {
        let lb = Loopback::bind().await.unwrap();
        let uri = lb.redirect_uri().to_string();
        assert!(uri.starts_with("http://127.0.0.1:") && uri.ends_with("/callback"), "{uri}");
        let request = AuthRequest::new(&provider(), &uri, None).unwrap();
        let state = request.state.clone();
        let waiting = tokio::spawn(async move { lb.wait(&request, Duration::from_secs(10), &Pages::default()).await });

        assert!(get(&uri, "/favicon.ico").await.starts_with("HTTP/1.1 404"));
        assert!(get(&uri, "/callback?code=evil&state=forged").await.starts_with("HTTP/1.1 400"));
        assert!(get(&uri, "/callback?error=access_denied&state=forged").await.starts_with("HTTP/1.1 400"), "no cancel without the state");
        let page = get(&uri, &format!("/callback?code=the-code&state={state}")).await;
        assert!(page.starts_with("HTTP/1.1 200") && page.contains("signed in"), "{page}");
        assert!(!page.contains("the-code"), "the page does not echo the code");
        assert_eq!(waiting.await.unwrap().unwrap(), "the-code");
    }

    #[tokio::test]
    async fn refusal_and_timeout() {
        let lb = Loopback::bind().await.unwrap();
        let uri = lb.redirect_uri().to_string();
        let request = AuthRequest::new(&provider(), &uri, None).unwrap();
        let state = request.state.clone();
        let waiting = tokio::spawn(async move { lb.wait(&request, Duration::from_secs(10), &Pages::default()).await });
        get(&uri, &format!("/callback?error=access_denied&state={state}")).await;
        let e = waiting.await.unwrap().unwrap_err();
        assert_eq!(e.code.as_deref(), Some(codes::DENIED));

        let lb = Loopback::bind().await.unwrap();
        let request = AuthRequest::new(&provider(), lb.redirect_uri(), None).unwrap();
        let e = lb.wait(&request, Duration::from_millis(50), &Pages::default()).await.unwrap_err();
        assert_eq!(e.code.as_deref(), Some(codes::STATE));
    }
}

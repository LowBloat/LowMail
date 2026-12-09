//! Guesses the servers of an address for the desktop account setup: the
//! usual host names, then the domain's MX hosts (hosted mail such as MXRoute
//! or cPanel serves IMAP there), on the usual ports. A server wins only when
//! its certificate is valid for its name, so a web host answering on
//! `imap.<domain>` with someone else's certificate is skipped. Everything it
//! picks can be changed. Gmail and Outlook / Microsoft 365 (also behind a
//! domain of your own, by its MX hosts) get their known servers, and the
//! interface offers to sign in with them through OAuth.

use std::time::Duration;

use tokio::io::{AsyncBufReadExt, AsyncWriteExt, BufReader};
use tokio::net::TcpStream;

use crate::error::{Error, Result};
use crate::model::{AccountConfig, Endpoint, Security};
use crate::net;
use crate::oauth::{self, ProviderKind};

const PROBE_TIMEOUT: Duration = Duration::from_secs(8);

#[derive(Clone, Copy, PartialEq)]
enum Protocol {
    Imap,
    Smtp,
}

#[derive(Clone, Copy, PartialEq, PartialOrd)]
enum Probe {
    Closed,
    /// Answers, but the secure connection failed (often a certificate for
    /// another name).
    Open,
    Verified,
}

async fn open(host: &str, port: u16) -> bool {
    matches!(tokio::time::timeout(PROBE_TIMEOUT, TcpStream::connect((host, port))).await, Ok(Ok(_)))
}

/// Connects and completes TLS, directly or after STARTTLS, with the normal
/// certificate checks.
async fn probe(host: &str, port: u16, security: Security, protocol: Protocol) -> Probe {
    let attempt = async {
        let Ok(stream) = net::connect_tcp(host, port).await else { return Probe::Closed };
        let stream = match security {
            Security::Tls => stream,
            Security::StartTls => match starttls(stream, protocol).await {
                Ok(s) => s,
                Err(_) => return Probe::Open,
            },
            Security::None => return Probe::Open,
        };
        match net::upgrade(stream, host, false).await {
            Ok(_) => Probe::Verified,
            Err(_) => Probe::Open,
        }
    };
    tokio::time::timeout(PROBE_TIMEOUT, attempt).await.unwrap_or(Probe::Closed)
}

/// Asks for STARTTLS and returns the socket ready for the TLS handshake.
async fn starttls(stream: TcpStream, protocol: Protocol) -> std::io::Result<TcpStream> {
    let refused = || std::io::Error::other("STARTTLS refused");
    let mut r = BufReader::new(stream);
    match protocol {
        Protocol::Imap => {
            let mut line = String::new();
            r.read_line(&mut line).await?;
            if !line.starts_with("* OK") {
                return Err(refused());
            }
            r.get_mut().write_all(b"a STARTTLS\r\n").await?;
            loop {
                line.clear();
                if r.read_line(&mut line).await? == 0 {
                    return Err(refused());
                }
                if line.starts_with("a ") {
                    break;
                }
            }
            if !line.to_ascii_uppercase().starts_with("A OK") {
                return Err(refused());
            }
        }
        Protocol::Smtp => {
            if smtp_reply(&mut r).await? != 220 {
                return Err(refused());
            }
            r.get_mut().write_all(b"EHLO lowmail\r\n").await?;
            if smtp_reply(&mut r).await? != 250 {
                return Err(refused());
            }
            r.get_mut().write_all(b"STARTTLS\r\n").await?;
            if smtp_reply(&mut r).await? != 220 {
                return Err(refused());
            }
        }
    }
    Ok(r.into_inner())
}

/// The code of a (possibly multi-line) SMTP reply.
async fn smtp_reply(r: &mut BufReader<TcpStream>) -> std::io::Result<u16> {
    let mut line = String::new();
    loop {
        line.clear();
        if r.read_line(&mut line).await? == 0 {
            return Err(std::io::ErrorKind::UnexpectedEof.into());
        }
        if line.as_bytes().get(3) != Some(&b'-') {
            return Ok(line.get(..3).and_then(|c| c.parse().ok()).unwrap_or(0));
        }
    }
}

/// The first candidate with a valid certificate, else the first that
/// answers (a server of your own with a self-signed certificate). All are
/// tried in parallel; the order of `candidates` is the preference.
async fn best(candidates: Vec<(String, u16, Security)>, protocol: Protocol) -> Option<(String, u16, Security)> {
    let probes = candidates.iter().map(|(h, p, s)| probe(h, *p, *s, protocol));
    let results = futures::future::join_all(probes).await;
    let pick = |level: Probe| candidates.iter().zip(&results).find(|(_, r)| **r == level).map(|(c, _)| c.clone());
    pick(Probe::Verified).or_else(|| pick(Probe::Open))
}

/// Mail exchangers of the domain, most preferred first.
pub async fn mx_hosts(domain: &str) -> Vec<String> {
    let lookup = async {
        let resolver = hickory_resolver::TokioResolver::builder_tokio().ok()?.build().ok()?;
        let answer = resolver.mx_lookup(format!("{domain}.")).await.ok()?;
        let mut mx: Vec<(u16, String)> = answer
            .answers()
            .iter()
            .filter_map(|r| match &r.data {
                hickory_resolver::proto::rr::RData::MX(mx) => {
                    Some((mx.preference, mx.exchange.to_utf8().trim_end_matches('.').to_ascii_lowercase()))
                }
                _ => None,
            })
            .filter(|(_, h)| !h.is_empty())
            .collect();
        mx.sort();
        Some(mx.into_iter().map(|(_, h)| h).collect::<Vec<_>>())
    };
    tokio::time::timeout(PROBE_TIMEOUT, lookup).await.ok().flatten().unwrap_or_default()
}

fn ports(hosts: &[String], first: (u16, Security), second: (u16, Security)) -> Vec<(String, u16, Security)> {
    hosts.iter().flat_map(|h| [(h.clone(), first.0, first.1), (h.clone(), second.0, second.1)]).collect()
}

/// The OAuth provider of addresses at well-known domains.
pub fn provider_for_domain(domain: &str) -> Option<ProviderKind> {
    let domain = domain.trim().trim_end_matches('.').to_ascii_lowercase();
    match domain.as_str() {
        "gmail.com" | "googlemail.com" => Some(ProviderKind::Google),
        "outlook.com" | "hotmail.com" | "live.com" | "msn.com" | "passport.com" => Some(ProviderKind::Microsoft),
        d if d.starts_with("outlook.") || d.starts_with("hotmail.") || d.starts_with("live.") => {
            // Country domains: outlook.com.br, hotmail.co.uk, live.fr…
            let rest = d.split_once('.').map(|(_, r)| r).unwrap_or("");
            (rest.len() <= 6 && !rest.is_empty() && rest.split('.').all(|p| p.len() <= 3)).then_some(ProviderKind::Microsoft)
        }
        _ => None,
    }
}

/// The OAuth provider behind a domain's mail exchangers: Google Workspace
/// (`aspmx.l.google.com`, `smtp.google.com`) or Microsoft 365
/// (`<tenant>.mail.protection.outlook.com`).
pub fn provider_for_mx(hosts: &[String]) -> Option<ProviderKind> {
    let first = hosts.first()?.trim_end_matches('.').to_ascii_lowercase();
    if first.ends_with(".google.com") || first.ends_with(".googlemail.com") {
        Some(ProviderKind::Google)
    } else if first.ends_with(".mail.protection.outlook.com") || first.ends_with(".olc.protection.outlook.com") {
        Some(ProviderKind::Microsoft)
    } else {
        None
    }
}

fn domain_of(email: &str) -> Result<String> {
    email
        .trim()
        .to_ascii_lowercase()
        .rsplit_once('@')
        .map(|(_, d)| d.to_string())
        .filter(|d| d.contains('.'))
        .ok_or_else(|| Error::invalid("Enter a valid e-mail address."))
}

/// The OAuth provider that hosts `email`'s mail: by domain, else by MX.
pub async fn oauth_provider(email: &str) -> Option<ProviderKind> {
    let domain = domain_of(email).ok()?;
    match provider_for_domain(&domain) {
        Some(kind) => Some(kind),
        None => provider_for_mx(&mx_hosts(&domain).await),
    }
}

pub async fn discover(email: &str) -> Result<AccountConfig> {
    let email = email.trim().to_ascii_lowercase();
    let domain = domain_of(&email)?;
    // Gmail and Outlook, also behind a domain of one's own: their servers
    // are known.
    if let Some(account) = provider_for_domain(&domain).and_then(|kind| oauth::mail_servers(kind, &email)) {
        return Ok(account);
    }
    let mx = mx_hosts(&domain).await;
    if let Some(account) = provider_for_mx(&mx).and_then(|kind| oauth::mail_servers(kind, &email)) {
        return Ok(account);
    }
    let with_mx = |mut hosts: Vec<String>| {
        for h in &mx {
            if !hosts.contains(h) {
                hosts.push(h.clone());
            }
        }
        hosts
    };
    let imap_hosts = with_mx(vec![format!("imap.{domain}"), format!("mail.{domain}"), domain.clone()]);
    let smtp_hosts = with_mx(vec![format!("smtp.{domain}"), format!("mail.{domain}"), domain.clone()]);
    let (imap, smtp) = tokio::join!(
        best(ports(&imap_hosts, (993, Security::Tls), (143, Security::StartTls)), Protocol::Imap),
        best(ports(&smtp_hosts, (465, Security::Tls), (587, Security::StartTls)), Protocol::Smtp),
    );
    let (imap_host, imap_port, imap_security) =
        imap.ok_or_else(|| Error::not_found(format!("No mail server found for {domain}. Fill in the server settings.")))?;
    let (smtp_host, smtp_port, smtp_security) = smtp.unwrap_or((imap_host.clone(), 587, Security::StartTls));
    let sieve = open(&imap_host, 4190).await.then(|| Endpoint {
        host: imap_host.clone(),
        port: 4190,
        security: Security::StartTls,
        accept_invalid_certs: false,
    });
    Ok(AccountConfig {
        id: String::new(),
        label: String::new(),
        name: String::new(),
        email: email.clone(),
        username: email,
        imap: Endpoint { host: imap_host, port: imap_port, security: imap_security, accept_invalid_certs: false },
        smtp: Endpoint { host: smtp_host, port: smtp_port, security: smtp_security, accept_invalid_certs: false },
        sieve,
        smtp_auth: true,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn known_providers() {
        assert_eq!(provider_for_domain("gmail.com"), Some(ProviderKind::Google));
        assert_eq!(provider_for_domain("Hotmail.co.uk"), Some(ProviderKind::Microsoft));
        assert_eq!(provider_for_domain("outlook.com.br"), Some(ProviderKind::Microsoft));
        assert_eq!(provider_for_domain("live.fr"), Some(ProviderKind::Microsoft));
        assert_eq!(provider_for_domain("outlook.example-company.com"), None);
        assert_eq!(provider_for_domain("example.com"), None);
        let mx = |h: &str| vec![h.to_string(), "other.example.net".to_string()];
        assert_eq!(provider_for_mx(&mx("aspmx.l.google.com")), Some(ProviderKind::Google));
        assert_eq!(provider_for_mx(&mx("smtp.google.com.")), Some(ProviderKind::Google));
        assert_eq!(provider_for_mx(&mx("contoso-com.mail.protection.outlook.com")), Some(ProviderKind::Microsoft));
        assert_eq!(provider_for_mx(&mx("mx1.mxroute.com")), None);
        assert_eq!(provider_for_mx(&[]), None);
    }

    #[tokio::test]
    async fn known_providers_get_their_servers_without_probing() {
        let gmail = discover("Ana@Gmail.com").await.unwrap();
        assert_eq!(
            (gmail.imap.host.as_str(), gmail.smtp.host.as_str(), gmail.email.as_str()),
            ("imap.gmail.com", "smtp.gmail.com", "ana@gmail.com")
        );
        assert!(gmail.sieve.is_none());
        assert_eq!(discover("bo@outlook.com").await.unwrap().imap.host, "outlook.office365.com");
        assert!(discover("no-domain").await.is_err());
    }
}

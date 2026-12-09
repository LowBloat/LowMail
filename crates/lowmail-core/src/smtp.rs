//! Sending through the account's SMTP (submission) server.

use std::time::Duration;

use lettre::address::Envelope;
use lettre::transport::smtp::authentication::{Credentials as SmtpCredentials, Mechanism};
use lettre::transport::smtp::client::{Tls, TlsParameters};
use lettre::{AsyncSmtpTransport, AsyncTransport, Tokio1Executor};

use crate::error::{Error, ErrorKind, Result};
use crate::model::{AccountConfig, Security};
use crate::oauth::{self, Credentials, Secret};

async fn transport(account: &AccountConfig, secret: &Secret) -> Result<AsyncSmtpTransport<Tokio1Executor>> {
    let ep = &account.smtp;
    // Find a reachable address first (IPv6 and IPv4 in parallel); lettre
    // then connects to it while TLS still checks the host name.
    let address =
        crate::net::connect_tcp(&ep.host, ep.port).await?.peer_addr().map(|a| a.ip().to_string()).unwrap_or_else(|_| ep.host.clone());
    let params = || {
        TlsParameters::builder(ep.host.clone())
            .dangerous_accept_invalid_certs(ep.accept_invalid_certs)
            .dangerous_accept_invalid_hostnames(ep.accept_invalid_certs)
            .build_rustls()
            .map_err(Error::from)
    };
    let tls = match ep.security {
        Security::Tls => Tls::Wrapper(params()?),
        Security::StartTls => Tls::Required(params()?),
        Security::None => Tls::None,
    };
    let mut builder =
        AsyncSmtpTransport::<Tokio1Executor>::builder_dangerous(address).port(ep.port).tls(tls).timeout(Some(Duration::from_secs(60)));
    if account.smtp_auth {
        builder = match secret {
            Secret::Password(password) => builder.credentials(SmtpCredentials::new(account.username.clone(), password.clone())),
            // lettre speaks XOAUTH2 (not OAUTHBEARER), which Gmail, Outlook
            // and Dovecot's submission service all take.
            Secret::Bearer(token) => {
                builder.credentials(SmtpCredentials::new(account.username.clone(), token.clone())).authentication(vec![Mechanism::Xoauth2])
            }
        };
    }
    Ok(builder.build())
}

/// An SMTP error, in OAuth terms when a token was refused (so it is
/// refreshed and tried once more). lettre gives up on the challenge that
/// carries a refusal's JSON, so that is a refusal too.
fn smtp_error(e: lettre::transport::smtp::Error, secret: &Secret) -> Error {
    let text = e.to_string();
    let err = Error::from(e);
    match secret {
        Secret::Bearer(_) if text.contains("No compatible authentication mechanism") => {
            Error::new(ErrorKind::Auth, "The outgoing server does not offer OAuth sign-in (XOAUTH2).")
                .with_code(oauth::codes::UNSUPPORTED)
                .with_detail(text)
        }
        Secret::Bearer(_) if err.kind == ErrorKind::Auth || text.contains("does not expect a challenge") => {
            oauth::refused("outgoing server", None, &text)
        }
        _ => err,
    }
}

/// Sends an already built message to `recipients`.
pub async fn send(account: &AccountConfig, credentials: &Credentials, from: &str, recipients: &[String], raw: &[u8]) -> Result<()> {
    if recipients.is_empty() {
        return Err(Error::invalid("Add at least one recipient."));
    }
    let from = from.parse()?;
    let to = recipients.iter().map(|r| r.parse()).collect::<std::result::Result<Vec<_>, _>>()?;
    let envelope = Envelope::new(Some(from), to).map_err(|e| Error::invalid("Invalid recipients.").with_detail(e.to_string()))?;
    let envelope = &envelope;
    credentials
        .sign_in(move |secret| async move {
            let transport = transport(account, &secret).await?;
            transport.send_raw(envelope, raw).await.map_err(|e| smtp_error(e, &secret))?;
            Ok(())
        })
        .await
}

/// Checks that the server accepts the connection and the credentials.
pub async fn test(account: &AccountConfig, credentials: &Credentials) -> Result<()> {
    credentials
        .sign_in(move |secret| async move {
            let transport = transport(account, &secret).await?;
            match transport.test_connection().await {
                Ok(true) => Ok(()),
                Ok(false) => Err(Error::server("The outgoing server did not accept the connection.")),
                Err(e) => Err(smtp_error(e, &secret)),
            }
        })
        .await
}

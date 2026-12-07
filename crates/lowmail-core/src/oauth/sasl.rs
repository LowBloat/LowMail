//! The two SASL mechanisms that carry an OAuth access token: Google's and
//! Microsoft's XOAUTH2 and the standard OAUTHBEARER (RFC 7628). Both send the
//! token in the first message; a refusal comes back as a challenge holding a
//! JSON error, which the client answers with a dummy message before the
//! server's final NO.

use serde::Deserialize;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Mechanism {
    XOAuth2,
    OAuthBearer,
}

impl Mechanism {
    pub fn name(self) -> &'static str {
        match self {
            Mechanism::XOAuth2 => "XOAUTH2",
            Mechanism::OAuthBearer => "OAUTHBEARER",
        }
    }

    /// The first message, before base64.
    pub fn initial_response(self, user: &str, token: &str, host: &str, port: u16) -> Vec<u8> {
        match self {
            Mechanism::XOAuth2 => xoauth2(user, token),
            Mechanism::OAuthBearer => oauthbearer(user, token, host, port),
        }
    }

    /// What the client sends after an error challenge: an empty response for
    /// XOAUTH2, `%x01` for OAUTHBEARER (RFC 7628 §3.2.3).
    pub fn after_error(self) -> &'static [u8] {
        match self {
            Mechanism::XOAuth2 => b"",
            Mechanism::OAuthBearer => b"\x01",
        }
    }

    /// The mechanism to use with a server that offers `offered` (names as
    /// the server announced them): OAUTHBEARER when offered, else XOAUTH2.
    pub fn pick<'a>(offered: impl IntoIterator<Item = &'a str>) -> Option<Mechanism> {
        let mut xoauth2 = false;
        for name in offered {
            if name.eq_ignore_ascii_case("OAUTHBEARER") {
                return Some(Mechanism::OAuthBearer);
            }
            xoauth2 |= name.eq_ignore_ascii_case("XOAUTH2");
        }
        xoauth2.then_some(Mechanism::XOAuth2)
    }
}

/// `user=<user>^Aauth=Bearer <token>^A^A`.
pub fn xoauth2(user: &str, token: &str) -> Vec<u8> {
    format!("user={user}\x01auth=Bearer {token}\x01\x01").into_bytes()
}

/// `n,a=<user>,^Ahost=<host>^Aport=<port>^Aauth=Bearer <token>^A^A`; the
/// GS2 authorization identity escapes `,` and `=` (RFC 5801).
pub fn oauthbearer(user: &str, token: &str, host: &str, port: u16) -> Vec<u8> {
    let user = user.replace('=', "=3D").replace(',', "=2C");
    format!("n,a={user},\x01host={host}\x01port={port}\x01auth=Bearer {token}\x01\x01").into_bytes()
}

/// The JSON error of a refused token (RFC 7628 §3.2.2; Google and Microsoft
/// send the same shape with XOAUTH2).
#[derive(Debug, Clone, Default, Deserialize, PartialEq, Eq)]
pub struct SaslError {
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub scope: Option<String>,
}

impl SaslError {
    /// Parses a decoded challenge; `None` when it is not such an error.
    pub fn parse(challenge: &[u8]) -> Option<SaslError> {
        let text = std::str::from_utf8(challenge).ok()?.trim();
        if !text.starts_with('{') {
            return None;
        }
        serde_json::from_str(text).ok()
    }

    /// The token lacks a permission the server needs (`insufficient_scope`,
    /// HTTP 403).
    pub fn is_scope(&self) -> bool {
        let s = self.status.to_ascii_lowercase();
        s == "403" || s == "insufficient_scope"
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn messages() {
        assert_eq!(xoauth2("ana@example.com", "tok"), b"user=ana@example.com\x01auth=Bearer tok\x01\x01");
        assert_eq!(
            oauthbearer("a,b=c@example.com", "tok", "imap.example.com", 993),
            b"n,a=a=2Cb=3Dc@example.com,\x01host=imap.example.com\x01port=993\x01auth=Bearer tok\x01\x01"
        );
        assert_eq!(Mechanism::OAuthBearer.after_error(), b"\x01");
    }

    #[test]
    fn picks_a_mechanism() {
        assert_eq!(Mechanism::pick(["PLAIN", "XOAUTH2", "OAUTHBEARER"]), Some(Mechanism::OAuthBearer));
        assert_eq!(Mechanism::pick(["plain", "xoauth2"]), Some(Mechanism::XOAuth2));
        assert_eq!(Mechanism::pick(["PLAIN", "LOGIN"]), None);
    }

    #[test]
    fn errors() {
        let e = SaslError::parse(br#"{"status":"400","schemes":"Bearer","scope":"https://mail.google.com/"}"#).unwrap();
        assert_eq!(e.status, "400");
        assert_eq!(e.scope.as_deref(), Some("https://mail.google.com/"));
        assert!(!e.is_scope());
        assert!(SaslError::parse(br#"{"status":"insufficient_scope"}"#).unwrap().is_scope());
        assert_eq!(SaslError::parse(b"not json"), None);
    }
}

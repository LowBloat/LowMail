//! SASL helpers shared by IMAP, SMTP and ManageSieve: PLAIN, and XOAUTH2 and
//! OAUTHBEARER (RFC 7628) for OAuth access tokens.

use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;

/// Decodes base64 text, ignoring surrounding whitespace.
pub(crate) fn decode_base64(text: &[u8]) -> Option<Vec<u8>> {
    let text: Vec<u8> = text.iter().copied().filter(|b| !b.is_ascii_whitespace()).collect();
    STANDARD.decode(text).ok()
}

pub(crate) fn encode_base64(data: &[u8]) -> String {
    STANDARD.encode(data)
}

/// Decodes a base64 SASL PLAIN response into `(authcid, password)`.
pub(crate) fn decode_plain(text: &[u8]) -> Option<(String, String)> {
    let raw = decode_base64(text)?;
    let mut parts = raw.split(|&b| b == 0);
    let _authzid = parts.next()?;
    let user = String::from_utf8(parts.next()?.to_vec()).ok()?;
    let pass = String::from_utf8(parts.next()?.to_vec()).ok()?;
    if parts.next().is_some() {
        return None;
    }
    Some((user, pass))
}

/// The SASL mechanisms that carry an OAuth access token.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum TokenMechanism {
    XOAuth2,
    OAuthBearer,
}

impl TokenMechanism {
    pub(crate) fn parse(name: &str) -> Option<TokenMechanism> {
        if name.eq_ignore_ascii_case("XOAUTH2") {
            Some(TokenMechanism::XOAuth2)
        } else if name.eq_ignore_ascii_case("OAUTHBEARER") {
            Some(TokenMechanism::OAuthBearer)
        } else {
            None
        }
    }

    /// Decodes the base64 first message into `(user, token)`.
    pub(crate) fn decode(self, text: &[u8]) -> Option<(String, String)> {
        let raw = String::from_utf8(decode_base64(text)?).ok()?;
        match self {
            TokenMechanism::XOAuth2 => decode_xoauth2(&raw),
            TokenMechanism::OAuthBearer => decode_oauthbearer(&raw),
        }
    }
}

/// `user=<user>^Aauth=Bearer <token>^A^A`.
fn decode_xoauth2(raw: &str) -> Option<(String, String)> {
    let mut user = None;
    let mut token = None;
    for field in raw.split('\x01').filter(|f| !f.is_empty()) {
        if let Some(u) = field.strip_prefix("user=") {
            user = Some(u.to_string());
        } else if let Some(auth) = field.strip_prefix("auth=") {
            token = bearer(auth);
        }
    }
    Some((user?, token?))
}

/// `n,a=<user>,^A<key>=<value>^A…^Aauth=Bearer <token>^A^A` (RFC 7628);
/// the GS2 header names the user.
fn decode_oauthbearer(raw: &str) -> Option<(String, String)> {
    let (gs2, rest) = raw.split_once('\x01')?;
    let mut parts = gs2.split(',');
    let flag = parts.next()?;
    if flag != "n" && flag != "y" {
        return None;
    }
    let user = parts.next()?.strip_prefix("a=")?.replace("=2C", ",").replace("=3D", "=");
    let token = rest.split('\x01').find_map(|f| f.strip_prefix("auth=")).and_then(bearer)?;
    Some((user, token))
}

fn bearer(auth: &str) -> Option<String> {
    let (scheme, token) = auth.split_once(' ')?;
    scheme.eq_ignore_ascii_case("bearer").then(|| token.trim().to_string()).filter(|t| !t.is_empty())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn plain() {
        let b64 = encode_base64(b"\0alice@lowmail.test\0alice");
        assert_eq!(decode_plain(b64.as_bytes()), Some(("alice@lowmail.test".into(), "alice".into())));
        assert_eq!(decode_plain(b"!!"), None);
    }

    #[test]
    fn token_mechanisms() {
        let x = encode_base64(b"user=alice@lowmail.test\x01auth=Bearer tok-1\x01\x01");
        assert_eq!(TokenMechanism::XOAuth2.decode(x.as_bytes()), Some(("alice@lowmail.test".into(), "tok-1".into())));
        let o = encode_base64(b"n,a=a=2Cb@lowmail.test,\x01host=localhost\x01port=143\x01auth=Bearer tok-2\x01\x01");
        assert_eq!(TokenMechanism::OAuthBearer.decode(o.as_bytes()), Some(("a,b@lowmail.test".into(), "tok-2".into())));
        assert_eq!(TokenMechanism::XOAuth2.decode(encode_base64(b"user=a\x01auth=Basic x\x01\x01").as_bytes()), None);
        assert_eq!(TokenMechanism::OAuthBearer.decode(encode_base64(b"p=x,a=b,\x01auth=Bearer t\x01\x01").as_bytes()), None);
        assert_eq!(TokenMechanism::parse("xoauth2"), Some(TokenMechanism::XOAuth2));
        assert_eq!(TokenMechanism::parse("PLAIN"), None);
    }
}

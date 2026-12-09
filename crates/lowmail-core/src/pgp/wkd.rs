//! Web Key Directory lookups (draft-koch-openpgp-webkey-service): the key
//! of `local@domain` lives at a well-known HTTPS address of the domain.
//! Requests go through the unsubscribe module's guard (public HTTPS
//! addresses only, also after redirects and in name lookups).

use sha1::{Digest, Sha1};
use url::Url;

use crate::error::{Error, Result};
use crate::unsubscribe::{self, Guard};

/// A key answer larger than this is refused.
const MAX_ANSWER: usize = 512 * 1024;

/// z-base-32 (RFC 6189 section 5.1.6), as WKD names keys.
pub fn zbase32(data: &[u8]) -> String {
    const ALPHABET: &[u8; 32] = b"ybndrfg8ejkmcpqxot1uwisza345h769";
    let mut out = String::with_capacity(data.len() * 8 / 5 + 1);
    let mut buffer: u32 = 0;
    let mut bits = 0;
    for &byte in data {
        buffer = (buffer << 8) | byte as u32;
        bits += 8;
        while bits >= 5 {
            bits -= 5;
            out.push(ALPHABET[((buffer >> bits) & 31) as usize] as char);
        }
    }
    if bits > 0 {
        out.push(ALPHABET[((buffer << (5 - bits)) & 31) as usize] as char);
    }
    out
}

/// The advanced and the direct WKD addresses of `email`.
pub fn urls(email: &str) -> Result<[Url; 2]> {
    let email = email.trim();
    let (local, domain) =
        email.rsplit_once('@').filter(|(l, d)| !l.is_empty() && !d.is_empty()).ok_or_else(|| Error::invalid("Invalid e-mail address."))?;
    let domain = domain.to_ascii_lowercase();
    if domain.contains(['/', '?', '#', ':', '@', ' ']) {
        return Err(Error::invalid("Invalid e-mail address."));
    }
    let hash = zbase32(&Sha1::digest(local.to_lowercase().as_bytes()));
    let advanced = format!("https://openpgpkey.{domain}/.well-known/openpgpkey/{domain}/hu/{hash}");
    let direct = format!("https://{domain}/.well-known/openpgpkey/hu/{hash}");
    let with_local = |s: String| -> Result<Url> {
        let mut url = Url::parse(&s).map_err(|_| Error::invalid("Invalid e-mail address."))?;
        url.query_pairs_mut().append_pair("l", local);
        Ok(url)
    };
    Ok([with_local(advanced)?, with_local(direct)?])
}

/// Fetches the key bytes of `email`: the advanced address first, then the
/// direct one. `None` when the domain publishes no key.
pub(crate) async fn fetch(email: &str, guard: Guard) -> Result<Option<Vec<u8>>> {
    fetch_from(&urls(email)?, guard).await
}

pub(crate) async fn fetch_from(urls: &[Url], guard: Guard) -> Result<Option<Vec<u8>>> {
    let mut last_error = None;
    let mut answered = false;
    for url in urls {
        match unsubscribe::get_public(url, guard, MAX_ANSWER).await {
            Ok(Some(bytes)) if !bytes.is_empty() => return Ok(Some(bytes)),
            Ok(_) => answered = true,
            Err(e) => last_error = Some(e),
        }
    }
    // A domain without the advanced name is normal: a failure is only
    // reported when no address answered at all.
    match last_error {
        Some(e) if !answered => Err(e),
        _ => Ok(None),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn names_keys_like_the_draft() {
        // The example of draft-koch-openpgp-webkey-service section 3.1.
        let [advanced, direct] = urls("Joe.Doe@Example.ORG").unwrap();
        assert_eq!(
            advanced.as_str(),
            "https://openpgpkey.example.org/.well-known/openpgpkey/example.org/hu/iy9q119eutrkn8s1mk4r39qejnbu3n5q?l=Joe.Doe"
        );
        assert_eq!(direct.as_str(), "https://example.org/.well-known/openpgpkey/hu/iy9q119eutrkn8s1mk4r39qejnbu3n5q?l=Joe.Doe");
        assert!(urls("no-at-sign").is_err());
        assert!(urls("a@evil.example/x").is_err());
    }
}

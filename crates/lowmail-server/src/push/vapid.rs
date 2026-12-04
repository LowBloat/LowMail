//! The server's identity toward push services (VAPID, RFC 8292): a P-256
//! signing key and the short-lived ES256 JWT sent with every push.

use aws_lc_rs::rand::SystemRandom;
use aws_lc_rs::signature::{ECDSA_P256_SHA256_FIXED_SIGNING, EcdsaKeyPair, KeyPair};
use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD as B64;
use serde_json::json;

/// How long a token is valid; push services refuse more than 24 hours.
pub const TOKEN_HOURS: i64 = 12;

pub struct Vapid {
    key: EcdsaKeyPair,
    pkcs8: Vec<u8>,
}

impl Vapid {
    pub fn generate() -> anyhow::Result<Vapid> {
        let doc = EcdsaKeyPair::generate_pkcs8(&ECDSA_P256_SHA256_FIXED_SIGNING, &SystemRandom::new())
            .map_err(|_| anyhow::anyhow!("could not generate the VAPID key"))?;
        Self::from_pkcs8(doc.as_ref())
    }

    pub fn from_pkcs8(pkcs8: &[u8]) -> anyhow::Result<Vapid> {
        let key = EcdsaKeyPair::from_pkcs8(&ECDSA_P256_SHA256_FIXED_SIGNING, pkcs8)
            .map_err(|e| anyhow::anyhow!("the stored VAPID key is not valid: {e}"))?;
        Ok(Vapid { key, pkcs8: pkcs8.to_vec() })
    }

    /// The private key, to be stored (PKCS#8 DER).
    pub fn pkcs8(&self) -> &[u8] {
        &self.pkcs8
    }

    /// The public key as browsers take it (`applicationServerKey`):
    /// the uncompressed point, base64url without padding.
    pub fn public_key(&self) -> String {
        B64.encode(self.key.public_key().as_ref())
    }

    /// A signed token for the push service at `audience` (the endpoint's
    /// origin), valid until `now + TOKEN_HOURS`.
    pub fn token(&self, audience: &str, subject: &str, now: i64) -> anyhow::Result<String> {
        let header = B64.encode(br#"{"typ":"JWT","alg":"ES256"}"#);
        let claims = B64.encode(json!({ "aud": audience, "exp": now + TOKEN_HOURS * 3600, "sub": subject }).to_string());
        let input = format!("{header}.{claims}");
        let signature =
            self.key.sign(&SystemRandom::new(), input.as_bytes()).map_err(|_| anyhow::anyhow!("could not sign the VAPID token"))?;
        Ok(format!("{input}.{}", B64.encode(signature.as_ref())))
    }

    /// The `Authorization` header value (RFC 8292 section 3).
    pub fn authorization(&self, audience: &str, subject: &str, now: i64) -> anyhow::Result<String> {
        Ok(format!("vapid t={}, k={}", self.token(audience, subject, now)?, self.public_key()))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use aws_lc_rs::signature::{ECDSA_P256_SHA256_FIXED, UnparsedPublicKey};
    use serde_json::Value;

    #[test]
    fn token_is_a_valid_es256_jwt() {
        let vapid = Vapid::generate().unwrap();
        let token = vapid.token("https://push.example.net", "mailto:postmaster@example.com", 1_700_000_000).unwrap();
        let parts: Vec<&str> = token.split('.').collect();
        assert_eq!(parts.len(), 3);
        let header: Value = serde_json::from_slice(&B64.decode(parts[0]).unwrap()).unwrap();
        assert_eq!(header["alg"], "ES256");
        assert_eq!(header["typ"], "JWT");
        let claims: Value = serde_json::from_slice(&B64.decode(parts[1]).unwrap()).unwrap();
        assert_eq!(claims["aud"], "https://push.example.net");
        assert_eq!(claims["sub"], "mailto:postmaster@example.com");
        assert_eq!(claims["exp"], 1_700_000_000 + TOKEN_HOURS * 3600);

        // The signature is the 64-byte r||s form JWS uses and checks out
        // against the public key browsers are given.
        let signature = B64.decode(parts[2]).unwrap();
        assert_eq!(signature.len(), 64);
        let public = B64.decode(vapid.public_key()).unwrap();
        assert_eq!(public.len(), 65);
        assert_eq!(public[0], 4);
        let verifier = UnparsedPublicKey::new(&ECDSA_P256_SHA256_FIXED, &public);
        verifier.verify(format!("{}.{}", parts[0], parts[1]).as_bytes(), &signature).unwrap();
        assert!(verifier.verify(b"something else", &signature).is_err());
    }

    #[test]
    fn stored_key_comes_back() {
        let vapid = Vapid::generate().unwrap();
        let again = Vapid::from_pkcs8(vapid.pkcs8()).unwrap();
        assert_eq!(vapid.public_key(), again.public_key());
        assert!(Vapid::from_pkcs8(b"not a key").is_err());
        let header = vapid.authorization("https://push.example.net", "mailto:a@b.c", 0).unwrap();
        assert!(header.starts_with("vapid t="));
        assert!(header.ends_with(&format!(", k={}", vapid.public_key())));
    }
}

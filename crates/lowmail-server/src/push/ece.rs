//! Message encryption for Web Push (RFC 8291): one `aes128gcm` record
//! (RFC 8188) keyed from an ECDH agreement between a fresh P-256 key of the
//! server and the browser's subscription key, mixed with the subscription's
//! authentication secret.

use aws_lc_rs::aead::{AES_128_GCM, Aad, LessSafeKey, Nonce, UnboundKey};
use aws_lc_rs::agreement::{self, ECDH_P256, PrivateKey, UnparsedPublicKey};
use aws_lc_rs::hkdf::{HKDF_SHA256, KeyType, Salt};
use aws_lc_rs::rand::{SecureRandom, SystemRandom};

/// Record size written in the header. The message is one record, so any
/// value larger than it works; 4096 is what RFC 8291 uses.
const RECORD_SIZE: u32 = 4096;
/// Largest plaintext that fits one record: the record size minus the
/// 16-byte tag and the padding delimiter. Push services accept at least
/// 4096 bytes of body, header included, so callers keep well below.
pub const MAX_PLAINTEXT: usize = 3800;
/// An uncompressed P-256 point.
pub const PUBLIC_KEY_LEN: usize = 65;
pub const AUTH_SECRET_LEN: usize = 16;
const SALT_LEN: usize = 16;
const TAG_LEN: usize = 16;

#[derive(Debug, PartialEq, Eq)]
pub enum EceError {
    /// The subscription's key is not a P-256 point, or its secret is not 16 bytes.
    BadKey,
    TooLong,
    /// The message could not be decrypted (wrong key, altered bytes).
    Invalid,
}

struct Len(usize);

impl KeyType for Len {
    fn len(&self) -> usize {
        self.0
    }
}

fn hkdf(salt: &[u8], ikm: &[u8], info: &[&[u8]], out: &mut [u8]) {
    Salt::new(HKDF_SHA256, salt)
        .extract(ikm)
        .expand(info, Len(out.len()))
        .and_then(|okm| okm.fill(out))
        .expect("HKDF output lengths are far below the limit");
}

/// The content key and nonce for a record (RFC 8291 section 3.4, RFC 8188 section 2.2).
fn keys(ecdh_secret: &[u8], auth_secret: &[u8], ua_public: &[u8], as_public: &[u8], salt: &[u8]) -> ([u8; 16], [u8; 12]) {
    let mut ikm = [0u8; 32];
    hkdf(auth_secret, ecdh_secret, &[b"WebPush: info\0", ua_public, as_public], &mut ikm);
    let mut cek = [0u8; 16];
    hkdf(salt, &ikm, &[b"Content-Encoding: aes128gcm\0"], &mut cek);
    let mut nonce = [0u8; 12];
    hkdf(salt, &ikm, &[b"Content-Encoding: nonce\0"], &mut nonce);
    (cek, nonce)
}

/// Encrypts `plaintext` for a subscription with a fresh server key and salt.
pub fn encrypt(plaintext: &[u8], ua_public: &[u8], auth_secret: &[u8]) -> Result<Vec<u8>, EceError> {
    let as_private = PrivateKey::generate(&ECDH_P256).map_err(|_| EceError::BadKey)?;
    let mut salt = [0u8; SALT_LEN];
    SystemRandom::new().fill(&mut salt).map_err(|_| EceError::BadKey)?;
    encrypt_with(plaintext, ua_public, auth_secret, &as_private, &salt)
}

/// Encrypts with a given server key and salt (fixed in tests, fresh otherwise).
pub fn encrypt_with(
    plaintext: &[u8],
    ua_public: &[u8],
    auth_secret: &[u8],
    as_private: &PrivateKey,
    salt: &[u8; SALT_LEN],
) -> Result<Vec<u8>, EceError> {
    if plaintext.len() > MAX_PLAINTEXT {
        return Err(EceError::TooLong);
    }
    if ua_public.len() != PUBLIC_KEY_LEN || auth_secret.len() != AUTH_SECRET_LEN {
        return Err(EceError::BadKey);
    }
    let as_public = as_private.compute_public_key().map_err(|_| EceError::BadKey)?;
    let as_public = as_public.as_ref();
    let peer = UnparsedPublicKey::new(&ECDH_P256, ua_public);
    let (cek, nonce) =
        agreement::agree(as_private, peer, EceError::BadKey, |secret| Ok(keys(secret, auth_secret, ua_public, as_public, salt)))?;
    let key = LessSafeKey::new(UnboundKey::new(&AES_128_GCM, &cek).map_err(|_| EceError::BadKey)?);
    let mut record = Vec::with_capacity(plaintext.len() + 1 + TAG_LEN);
    record.extend_from_slice(plaintext);
    // The last (and only) record ends with the delimiter 2 and no padding.
    record.push(2);
    key.seal_in_place_append_tag(Nonce::assume_unique_for_key(nonce), Aad::empty(), &mut record).map_err(|_| EceError::BadKey)?;

    let mut out = Vec::with_capacity(SALT_LEN + 5 + as_public.len() + record.len());
    out.extend_from_slice(salt);
    out.extend_from_slice(&RECORD_SIZE.to_be_bytes());
    out.push(as_public.len() as u8);
    out.extend_from_slice(as_public);
    out.extend_from_slice(&record);
    Ok(out)
}

/// Decrypts a message made by [`encrypt`] with the browser's private key:
/// what a browser does, for tests and tools.
pub fn decrypt(message: &[u8], ua_private: &PrivateKey, auth_secret: &[u8]) -> Result<Vec<u8>, EceError> {
    if message.len() < SALT_LEN + 5 {
        return Err(EceError::Invalid);
    }
    let salt = &message[..SALT_LEN];
    let id_len = message[SALT_LEN + 4] as usize;
    let body = SALT_LEN + 5 + id_len;
    if message.len() < body + TAG_LEN + 1 {
        return Err(EceError::Invalid);
    }
    let as_public = &message[SALT_LEN + 5..body];
    let ua_public = ua_private.compute_public_key().map_err(|_| EceError::BadKey)?;
    let ua_public = ua_public.as_ref();
    let peer = UnparsedPublicKey::new(&ECDH_P256, as_public);
    let (cek, nonce) =
        agreement::agree(ua_private, peer, EceError::Invalid, |secret| Ok(keys(secret, auth_secret, ua_public, as_public, salt)))?;
    let key = LessSafeKey::new(UnboundKey::new(&AES_128_GCM, &cek).map_err(|_| EceError::Invalid)?);
    let mut record = message[body..].to_vec();
    let plain = key.open_in_place(Nonce::assume_unique_for_key(nonce), Aad::empty(), &mut record).map_err(|_| EceError::Invalid)?;
    // Strip the padding: trailing zeros, then the delimiter 2.
    let end = plain.iter().rposition(|&b| b != 0).ok_or(EceError::Invalid)?;
    if plain[end] != 2 {
        return Err(EceError::Invalid);
    }
    Ok(plain[..end].to_vec())
}

/// True when `bytes` is a P-256 public key a message can be encrypted for.
pub fn valid_public_key(bytes: &[u8]) -> bool {
    if bytes.len() != PUBLIC_KEY_LEN || bytes[0] != 4 {
        return false;
    }
    let Ok(probe) = PrivateKey::generate(&ECDH_P256) else { return false };
    agreement::agree(&probe, UnparsedPublicKey::new(&ECDH_P256, bytes), (), |_| Ok(())).is_ok()
}

#[cfg(test)]
mod tests {
    use super::*;
    use base64::Engine;
    use base64::engine::general_purpose::URL_SAFE_NO_PAD as B64;

    fn b64(s: &str) -> Vec<u8> {
        B64.decode(s).unwrap()
    }

    // RFC 8291 section 5 and appendix A.
    const PLAINTEXT: &str = "When I grow up, I want to be a watermelon";
    const AS_PRIVATE: &str = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw";
    const AS_PUBLIC: &str = "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8";
    const UA_PRIVATE: &str = "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94";
    const UA_PUBLIC: &str = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4";
    const SALT: &str = "DGv6ra1nlYgDCS1FRnbzlw";
    const AUTH: &str = "BTBZMqHH6r4Tts7J_aSIgg";
    const MESSAGE: &str = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN";

    #[test]
    fn rfc8291_intermediate_keys() {
        let (cek, nonce) =
            keys(&b64("kyrL1jIIOHEzg3sM2ZWRHDRB62YACZhhSlknJ672kSs"), &b64(AUTH), &b64(UA_PUBLIC), &b64(AS_PUBLIC), &b64(SALT));
        assert_eq!(B64.encode(cek), "oIhVW04MRdy2XN9CiKLxTg");
        assert_eq!(B64.encode(nonce), "4h_95klXJ5E_qnoN");
    }

    #[test]
    fn rfc8291_example_message() {
        let as_private = PrivateKey::from_private_key(&ECDH_P256, &b64(AS_PRIVATE)).unwrap();
        assert_eq!(B64.encode(as_private.compute_public_key().unwrap().as_ref()), AS_PUBLIC);
        let salt: [u8; 16] = b64(SALT).try_into().unwrap();
        let out = encrypt_with(PLAINTEXT.as_bytes(), &b64(UA_PUBLIC), &b64(AUTH), &as_private, &salt).unwrap();
        assert_eq!(B64.encode(&out), MESSAGE);
    }

    #[test]
    fn rfc8291_example_decrypts() {
        let ua_private = PrivateKey::from_private_key(&ECDH_P256, &b64(UA_PRIVATE)).unwrap();
        assert_eq!(decrypt(&b64(MESSAGE), &ua_private, &b64(AUTH)).unwrap(), PLAINTEXT.as_bytes());
        // A changed byte or the wrong secret is refused.
        let mut altered = b64(MESSAGE);
        let last = altered.len() - 1;
        altered[last] ^= 1;
        assert_eq!(decrypt(&altered, &ua_private, &b64(AUTH)), Err(EceError::Invalid));
        assert_eq!(decrypt(&b64(MESSAGE), &ua_private, &[0u8; 16]), Err(EceError::Invalid));
    }

    #[test]
    fn fresh_keys_round_trip() {
        let ua_private = PrivateKey::generate(&ECDH_P256).unwrap();
        let ua_public = ua_private.compute_public_key().unwrap();
        let auth = [7u8; 16];
        let a = encrypt(b"{\"n\":1}", ua_public.as_ref(), &auth).unwrap();
        let b = encrypt(b"{\"n\":1}", ua_public.as_ref(), &auth).unwrap();
        assert_ne!(a, b, "a fresh salt and key every time");
        assert_eq!(decrypt(&a, &ua_private, &auth).unwrap(), b"{\"n\":1}");
    }

    #[test]
    fn refuses_bad_keys_and_long_messages() {
        let ua_private = PrivateKey::generate(&ECDH_P256).unwrap();
        let ua_public = ua_private.compute_public_key().unwrap();
        assert!(valid_public_key(ua_public.as_ref()));
        let mut off_curve = ua_public.as_ref().to_vec();
        off_curve[64] ^= 1;
        assert!(!valid_public_key(&off_curve));
        assert!(!valid_public_key(&[4u8; 65]));
        assert_eq!(encrypt(b"x", &off_curve, &[0u8; 16]), Err(EceError::BadKey));
        assert_eq!(encrypt(b"x", ua_public.as_ref(), &[0u8; 8]), Err(EceError::BadKey));
        assert_eq!(encrypt(&vec![b'a'; MAX_PLAINTEXT + 1], ua_public.as_ref(), &[0u8; 16]), Err(EceError::TooLong));
    }
}

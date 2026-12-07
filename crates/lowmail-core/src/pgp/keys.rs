//! OpenPGP keys: generating, reading, locking and unlocking, and picking the
//! subkey for each use. Secret keys only ever leave this module encrypted
//! with their passphrase (S2K), as OpenPGP exports them.

use std::io::Cursor;

use pgp::composed::{
    ArmorOptions, Deserializable, EncryptionCaps, KeyType, SecretKeyParamsBuilder, SignedPublicKey, SignedPublicSubKey, SignedSecretKey,
    SubkeyParamsBuilder,
};
use pgp::crypto::ecc_curve::ECCCurve;
use pgp::crypto::hash::HashAlgorithm;
use pgp::crypto::sym::SymmetricKeyAlgorithm;
use pgp::packet::{Signature, SignatureType};
use pgp::ser::Serialize as _;
use pgp::types::{KeyDetails, Password, SecretParams};
use smallvec_shim::smallvec;

use crate::error::{Error, Result};

/// Armored keys larger than this are refused (a key with photos is large,
/// a key of several megabytes is an attack).
pub const MAX_KEY_BYTES: usize = 1024 * 1024;

pub(crate) mod smallvec_shim {
    /// `smallvec!` without a direct dependency on the crate.
    macro_rules! smallvec {
        ($($x:expr),* $(,)?) => { [$($x),*].into_iter().collect() };
    }
    pub(crate) use smallvec;
}

pub fn rng() -> rand08::rngs::ThreadRng {
    rand08::thread_rng()
}

pub fn pgp_error(message: &str, e: impl std::fmt::Display) -> Error {
    Error::invalid(message).with_detail(e.to_string())
}

/// Upper-case hex fingerprint of a key.
pub fn fingerprint(key: &impl KeyDetails) -> String {
    format!("{:X}", key.fingerprint())
}

/// Upper-case hex key id (the last 8 bytes of a v4 fingerprint).
pub fn key_id_hex(id: &pgp::types::KeyId) -> String {
    id.as_ref().iter().map(|b| format!("{b:02X}")).collect()
}

/// The key ids of a key and its subkeys, upper-case hex.
pub fn key_ids(key: &SignedPublicKey) -> Vec<String> {
    let mut out = vec![key_id_hex(&key.primary_key.legacy_key_id())];
    out.extend(key.public_subkeys.iter().map(|s| key_id_hex(&s.key.legacy_key_id())));
    out
}

/// The user ids of a key, as text.
pub fn user_ids(key: &SignedPublicKey) -> Vec<String> {
    key.details.users.iter().map(|u| String::from_utf8_lossy(u.id.id()).trim().to_string()).collect()
}

/// The e-mail address inside a user id (`Name <a@b>` or a bare address),
/// lower case.
pub fn email_of_uid(uid: &str) -> Option<String> {
    let inner = match (uid.rfind('<'), uid.rfind('>')) {
        (Some(a), Some(b)) if a < b => &uid[a + 1..b],
        _ => uid,
    };
    let inner = inner.trim();
    (inner.contains('@') && !inner.contains(char::is_whitespace)).then(|| inner.to_ascii_lowercase())
}

/// Every address a key names, lower case, without repeats.
pub fn emails(key: &SignedPublicKey) -> Vec<String> {
    let mut out: Vec<String> = user_ids(key).iter().filter_map(|u| email_of_uid(u)).collect();
    out.sort();
    out.dedup();
    out
}

/// Whether the key names `email` in one of its user ids.
pub fn names(key: &SignedPublicKey, email: &str) -> bool {
    emails(key).iter().any(|e| e.eq_ignore_ascii_case(email.trim()))
}

/// The user id to show: the primary one, else the first.
pub fn primary_uid(key: &SignedPublicKey) -> String {
    key.details
        .users
        .iter()
        .find(|u| u.is_primary())
        .or(key.details.users.first())
        .map(|u| String::from_utf8_lossy(u.id.id()).trim().to_string())
        .unwrap_or_default()
}

fn now_secs() -> u64 {
    std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_secs()).unwrap_or(0)
}

fn newest<'a>(sigs: impl Iterator<Item = &'a Signature>) -> Option<&'a Signature> {
    sigs.max_by_key(|s| s.created().map(|t| t.as_secs()).unwrap_or(0))
}

/// A subkey is usable when its newest binding is not past its expiry and
/// it was not revoked.
fn subkey_usable(sub: &SignedPublicSubKey, now: u64) -> Option<&Signature> {
    if sub.signatures.iter().any(|s| s.typ() == Some(SignatureType::SubkeyRevocation)) {
        return None;
    }
    let binding = newest(sub.signatures.iter().filter(|s| s.typ() == Some(SignatureType::SubkeyBinding)))?;
    if let Some(expiry) = binding.key_expiration_time() {
        let created = sub.key.created_at().as_secs() as u64;
        if expiry.as_secs() != 0 && created + u64::from(expiry.as_secs()) <= now {
            return None;
        }
    }
    Some(binding)
}

/// Whether the whole key is revoked or expired (from its self-signatures).
pub fn key_expired_or_revoked(key: &SignedPublicKey) -> bool {
    if !key.details.revocation_signatures.is_empty() {
        return true;
    }
    let now = now_secs();
    let created = key.primary_key.created_at().as_secs() as u64;
    let selfsig = newest(key.details.users.iter().flat_map(|u| u.signatures.iter()).chain(key.details.direct_signatures.iter()));
    match selfsig.and_then(|s| s.key_expiration_time()) {
        Some(expiry) if expiry.as_secs() != 0 => created + u64::from(expiry.as_secs()) <= now,
        _ => false,
    }
}

/// When the key expires (seconds since the epoch), if it does.
pub fn expires_at(key: &SignedPublicKey) -> Option<i64> {
    let created = key.primary_key.created_at().as_secs() as i64;
    let selfsig = newest(key.details.users.iter().flat_map(|u| u.signatures.iter()).chain(key.details.direct_signatures.iter()))?;
    selfsig.key_expiration_time().filter(|d| d.as_secs() != 0).map(|d| created + i64::from(d.as_secs()))
}

/// The subkeys messages to this key are encrypted for: usable subkeys
/// flagged for encryption, else the primary when it can encrypt (old RSA keys).
pub enum EncryptTo<'a> {
    Subkeys(Vec<&'a SignedPublicSubKey>),
    Primary(&'a SignedPublicKey),
}

pub fn encryption_keys(key: &SignedPublicKey) -> Option<EncryptTo<'_>> {
    if key_expired_or_revoked(key) {
        return None;
    }
    let now = now_secs();
    let subs: Vec<&SignedPublicSubKey> = key
        .public_subkeys
        .iter()
        .filter(|s| s.key.algorithm().can_encrypt())
        .filter(|s| subkey_usable(s, now).is_some_and(|b| b.key_flags().encrypt_comms() || b.key_flags().encrypt_storage()))
        .collect();
    if !subs.is_empty() {
        return Some(EncryptTo::Subkeys(subs));
    }
    key.primary_key.algorithm().can_encrypt().then_some(EncryptTo::Primary(key))
}

/// Whether messages can be encrypted to this key.
pub fn can_encrypt(key: &SignedPublicKey) -> bool {
    encryption_keys(key).is_some()
}

/// The key that signs for a secret key: a signing subkey, else the primary.
pub enum SignWith<'a> {
    Subkey(&'a pgp::packet::SecretSubkey),
    Primary(&'a pgp::packet::SecretKey),
}

impl SignWith<'_> {
    pub fn signer(&self) -> &dyn pgp::types::SigningKey {
        match self {
            SignWith::Subkey(k) => *k,
            SignWith::Primary(k) => *k,
        }
    }
}

pub fn signing_key(key: &SignedSecretKey) -> Option<SignWith<'_>> {
    let now = now_secs();
    for sub in &key.secret_subkeys {
        let public = sub.signed_public_key();
        if public.key.algorithm().can_sign() && subkey_usable(&public, now).is_some_and(|b| b.key_flags().sign()) {
            return Some(SignWith::Subkey(&sub.key));
        }
    }
    key.primary_key.algorithm().can_sign().then_some(SignWith::Primary(&key.primary_key))
}

/// Reads one public key, armored or binary, and checks its self-signatures.
pub fn read_public(data: &[u8]) -> Result<SignedPublicKey> {
    read_public_many(data)?.into_iter().next().ok_or_else(|| Error::invalid("No OpenPGP public key was found."))
}

/// Reads every public key in `data` (armored or binary); a secret key is
/// read as its public part. Keys whose self-signatures do not check out are
/// left out.
pub fn read_public_many(data: &[u8]) -> Result<Vec<SignedPublicKey>> {
    if data.len() > MAX_KEY_BYTES {
        return Err(Error::new(crate::error::ErrorKind::TooLarge, "The key file is too large."));
    }
    let text = String::from_utf8_lossy(data);
    let mut out = Vec::new();
    if text.contains("-----BEGIN PGP PRIVATE KEY BLOCK-----") {
        for key in SignedSecretKey::from_armor_many(Cursor::new(data)).map_err(|e| pgp_error("The key could not be read.", e))?.0 {
            let key = key.map_err(|e| pgp_error("The key could not be read.", e))?;
            out.push(key.to_public_key());
        }
    } else {
        let (keys, _) = SignedPublicKey::from_reader_many(Cursor::new(data)).map_err(|e| pgp_error("The key could not be read.", e))?;
        for key in keys {
            match key {
                Ok(k) => out.push(k),
                Err(e) => tracing::debug!("skipping an unreadable public key: {e}"),
            }
        }
    }
    out.retain(|k| k.verify_bindings().is_ok());
    Ok(out)
}

/// Reads one secret key (armored).
pub fn read_secret(armored: &str) -> Result<SignedSecretKey> {
    if armored.len() > MAX_KEY_BYTES {
        return Err(Error::new(crate::error::ErrorKind::TooLarge, "The key file is too large."));
    }
    let (key, _) = SignedSecretKey::from_armor_single(Cursor::new(armored.as_bytes()))
        .map_err(|e| pgp_error("No OpenPGP secret key was found. Paste the whole block, from BEGIN to END.", e))?;
    key.verify_bindings().map_err(|e| pgp_error("The key's signatures are not valid.", e))?;
    Ok(key)
}

fn is_locked(params: &SecretParams) -> bool {
    matches!(params, SecretParams::Encrypted(_))
}

/// Whether every part of the secret key is protected by a passphrase.
pub fn fully_locked(key: &SignedSecretKey) -> bool {
    is_locked(key.primary_key.secret_params()) && key.secret_subkeys.iter().all(|s| is_locked(s.key.secret_params()))
}

/// A copy of the key with its secret parts decrypted, for use in memory
/// only. Fails with a clear message on a wrong passphrase.
pub fn unlock(key: &SignedSecretKey, passphrase: &str) -> Result<SignedSecretKey> {
    let pw = Password::from(passphrase);
    let mut plain = key.clone();
    let wrong = |e: pgp::errors::Error| Error::new(crate::error::ErrorKind::Auth, "Wrong passphrase.").with_detail(e.to_string());
    plain.primary_key.remove_password(&pw).map_err(wrong)?;
    for sub in &mut plain.secret_subkeys {
        sub.key.remove_password(&pw).map_err(wrong)?;
    }
    Ok(plain)
}

/// Protects every secret part of an unprotected key with `passphrase`.
pub fn lock(key: &mut SignedSecretKey, passphrase: &str) -> Result<()> {
    let pw = Password::from(passphrase);
    let fail = |e: pgp::errors::Error| Error::internal("The key could not be protected.").with_detail(e.to_string());
    if !is_locked(key.primary_key.secret_params()) {
        key.primary_key.set_password(rng(), &pw).map_err(fail)?;
    }
    for sub in &mut key.secret_subkeys {
        if !is_locked(sub.key.secret_params()) {
            sub.key.set_password(rng(), &pw).map_err(fail)?;
        }
    }
    Ok(())
}

/// The passphrase rule for new and imported keys.
pub fn check_passphrase(passphrase: &str) -> Result<()> {
    if passphrase.chars().count() < 8 {
        return Err(Error::invalid("Use a passphrase of at least 8 characters."));
    }
    Ok(())
}

/// A new key for `name <email>`: Ed25519 primary key (certify, sign) and a
/// Cv25519 encryption subkey, both OpenPGP v4 (readable by GnuPG 2.2+ and
/// every current client), locked with `passphrase`.
pub fn generate(name: &str, email: &str, passphrase: &str) -> Result<SignedSecretKey> {
    check_passphrase(passphrase)?;
    crate::compose::validate_address(email)?;
    let clean = |s: &str| s.chars().filter(|c| !c.is_control() && *c != '<' && *c != '>').collect::<String>().trim().to_string();
    let name = clean(name);
    let uid = if name.is_empty() { format!("<{}>", email.trim()) } else { format!("{name} <{}>", email.trim()) };
    let fail = |e: &dyn std::fmt::Display| Error::internal("The key could not be created.").with_detail(e.to_string());
    let subkey = SubkeyParamsBuilder::default()
        .key_type(KeyType::ECDH(ECCCurve::Curve25519Legacy))
        .can_sign(false)
        .can_encrypt(EncryptionCaps::All)
        .passphrase(Some(passphrase.to_string()))
        .build()
        .map_err(|e| fail(&e))?;
    let params = SecretKeyParamsBuilder::default()
        .key_type(KeyType::Ed25519Legacy)
        .can_certify(true)
        .can_sign(true)
        .can_encrypt(EncryptionCaps::None)
        .primary_user_id(uid)
        .passphrase(Some(passphrase.to_string()))
        .preferred_symmetric_algorithms(smallvec![SymmetricKeyAlgorithm::AES256, SymmetricKeyAlgorithm::AES128])
        .preferred_hash_algorithms(smallvec![HashAlgorithm::Sha256, HashAlgorithm::Sha512])
        .preferred_compression_algorithms(smallvec![])
        .subkeys(vec![subkey])
        .build()
        .map_err(|e| fail(&e))?;
    let key = params.generate(rng()).map_err(|e| fail(&e))?;
    key.verify_bindings().map_err(|e| fail(&e))?;
    Ok(key)
}

pub fn armor_secret(key: &SignedSecretKey) -> Result<String> {
    key.to_armored_string(ArmorOptions::default()).map_err(|e| Error::internal("The key could not be written.").with_detail(e.to_string()))
}

pub fn armor_public(key: &SignedPublicKey) -> Result<String> {
    key.to_armored_string(ArmorOptions::default()).map_err(|e| Error::internal("The key could not be written.").with_detail(e.to_string()))
}

/// The key in binary form (Autocrypt `keydata`), keeping only the user ids
/// naming `email` when there are any.
pub fn minimal_bytes(key: &SignedPublicKey, email: &str) -> Result<Vec<u8>> {
    let mut key = key.clone();
    let keep: Vec<_> = key
        .details
        .users
        .iter()
        .filter(|u| email_of_uid(&String::from_utf8_lossy(u.id.id())).as_deref() == Some(&email.to_ascii_lowercase()))
        .cloned()
        .collect();
    if !keep.is_empty() {
        key.details.users = keep;
    }
    key.details.user_attributes.clear();
    key.to_bytes().map_err(|e| Error::internal("The key could not be written.").with_detail(e.to_string()))
}

/// What the interface shows about a key.
#[derive(Debug, Clone, serde::Serialize)]
#[serde(rename_all = "camelCase")]
pub struct KeyFacts {
    pub fingerprint: String,
    pub user_id: String,
    pub emails: Vec<String>,
    /// Creation, milliseconds since the epoch.
    pub created: i64,
    pub expires: Option<i64>,
    pub algorithm: String,
    pub can_encrypt: bool,
}

pub fn facts(key: &SignedPublicKey) -> KeyFacts {
    KeyFacts {
        fingerprint: fingerprint(&key.primary_key),
        user_id: primary_uid(key),
        emails: emails(key),
        created: key.primary_key.created_at().as_secs() as i64 * 1000,
        expires: expires_at(key).map(|s| s * 1000),
        algorithm: algorithm_name(key),
        can_encrypt: can_encrypt(key),
    }
}

fn algorithm_name(key: &SignedPublicKey) -> String {
    use pgp::crypto::public_key::PublicKeyAlgorithm as A;
    match key.primary_key.algorithm() {
        A::EdDSALegacy | A::Ed25519 => "Ed25519".into(),
        A::Ed448 => "Ed448".into(),
        A::RSA | A::RSASign | A::RSAEncrypt => "RSA".into(),
        A::ECDSA => "ECDSA".into(),
        A::DSA => "DSA".into(),
        other => format!("{other:?}"),
    }
}

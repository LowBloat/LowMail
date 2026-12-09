//! OpenPGP: PGP/MIME (RFC 3156) and inline messages, Autocrypt Level 1 and
//! key management, on rPGP (the `pgp` crate: pure Rust, no C crypto).
//!
//! Secret keys are stored only as OpenPGP exports them, protected by their
//! passphrase (S2K). Unlocking keeps a decrypted copy in memory, in the
//! account's [`Keyring`], until it is locked again: by the user, after the
//! auto-lock time without use, or when the account closes (sign-out, the
//! end of a web session, quitting the desktop app). Passphrases are never
//! stored or logged. Decrypted mail is never written to the local copy
//! (`cache.rs`): the copy keeps the encrypted message as fetched, and its
//! search index skips encrypted messages.

use std::collections::HashMap;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

use parking_lot::Mutex;
use pgp::composed::SignedSecretKey;
use serde::{Deserialize, Serialize};

pub mod autocrypt;
pub mod keys;
pub mod mime;
mod service;
#[cfg(test)]
mod tests;
pub mod wkd;

pub use service::{OwnKeyInfo, PublicKeyInfo, Readiness, dispatch};
pub(crate) use service::{Purpose, hide_encrypted};

/// The OpenPGP state of a message in the reading pane.
#[derive(Debug, Clone, Serialize, Default, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct PgpInfo {
    /// The message was encrypted (PGP/MIME or an inline block).
    pub encrypted: bool,
    /// An inline block (in the text) rather than PGP/MIME.
    pub inline: bool,
    /// What happened to an encrypted message; `None` when it was only read
    /// for its headers (never decrypted there).
    pub decryption: Option<Decryption>,
    /// The account's keys that can open it, when they are all locked.
    pub keys: Vec<String>,
    pub signature: Option<SignatureStatus>,
    /// Why decrypting failed.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}

#[derive(Debug, Clone, Copy, Serialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub enum Decryption {
    Decrypted,
    /// One of the account's keys can open it once unlocked.
    Locked,
    /// Encrypted for keys the account does not have.
    NoKey,
    /// Broken or tampered with.
    Failed,
}

#[derive(Debug, Clone, Serialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct SignatureStatus {
    pub state: SignatureState,
    /// The signing key's user id.
    pub signer: Option<String>,
    pub fingerprint: Option<String>,
    /// The issuer key id from the signature (upper-case hex).
    pub key_id: Option<String>,
    /// Where the signing key came from: `own`, `import`, `attachment`,
    /// `wkd` or `autocrypt`.
    pub source: Option<String>,
    /// When it was signed, milliseconds.
    pub created: Option<i64>,
}

#[derive(Debug, Clone, Copy, Serialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub enum SignatureState {
    /// Good signature by a key that names the sender's address.
    Verified,
    /// Good signature by a known key for another address.
    Mismatch,
    /// Signed by a key the account does not know.
    UnknownKey,
    /// The signature does not match the message.
    Bad,
}

/// What the user chose for OpenPGP (`kv` key `pgp`).
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase", default)]
pub struct Settings {
    /// New messages start signed.
    pub sign_all: bool,
    /// Outgoing mail carries the Autocrypt header with the sender's key.
    pub autocrypt: bool,
    /// Autocrypt `prefer-encrypt=mutual`: encryption starts on when every
    /// recipient prefers it too.
    pub prefer_encrypt: bool,
    /// Minutes without use before an unlocked key is locked; 0 keeps it
    /// until the account closes.
    pub auto_lock_minutes: u32,
}

impl Default for Settings {
    fn default() -> Self {
        Settings { sign_all: false, autocrypt: true, prefer_encrypt: false, auto_lock_minutes: 15 }
    }
}

/// Per-message choices in the editor (`Draft.pgp`).
#[derive(Debug, Clone, Copy, Serialize, Deserialize, Default, PartialEq, Eq)]
#[serde(rename_all = "camelCase", default)]
pub struct DraftPgp {
    pub sign: bool,
    pub encrypt: bool,
}

impl DraftPgp {
    pub fn is_off(&self) -> bool {
        !self.sign && !self.encrypt
    }
}

struct Held {
    key: Arc<SignedSecretKey>,
    idle: Option<Duration>,
    until: Option<Instant>,
}

/// The account's unlocked secret keys, in memory only. Keys are dropped
/// (and their secret parts zeroed by rPGP) when locked.
#[derive(Default)]
pub struct Keyring {
    held: Mutex<HashMap<String, Held>>,
    ticking: AtomicBool,
}

impl std::fmt::Debug for Keyring {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Keyring").field("unlocked", &self.held.lock().len()).finish()
    }
}

impl Keyring {
    /// The unlocked key, when it is; using it restarts its idle time.
    pub fn get(&self, fingerprint: &str) -> Option<Arc<SignedSecretKey>> {
        let mut held = self.held.lock();
        let now = Instant::now();
        let entry = held.get_mut(fingerprint)?;
        if entry.until.is_some_and(|u| u <= now) {
            held.remove(fingerprint);
            return None;
        }
        if let Some(idle) = entry.idle {
            entry.until = Some(now + idle);
        }
        Some(entry.key.clone())
    }

    pub fn is_unlocked(&self, fingerprint: &str) -> bool {
        let held = self.held.lock();
        held.get(fingerprint).is_some_and(|h| h.until.is_none_or(|u| u > Instant::now()))
    }

    /// Keeps an unlocked key for `idle` without use (forever with `None`).
    pub fn insert(self: &Arc<Self>, fingerprint: &str, key: SignedSecretKey, idle: Option<Duration>) {
        self.held.lock().insert(fingerprint.to_string(), Held { key: Arc::new(key), idle, until: idle.map(|d| Instant::now() + d) });
        if idle.is_some() {
            self.start_ticking();
        }
    }

    /// Locks one key, or all of them.
    pub fn lock(&self, fingerprint: Option<&str>) {
        let mut held = self.held.lock();
        match fingerprint {
            Some(fp) => {
                held.remove(fp);
            }
            None => held.clear(),
        }
    }

    /// Drops keys past their time; false (and the ticker stops) when no key
    /// with a time is left. Decided under the lock, so a key inserted at
    /// the same moment starts a new ticker.
    fn expire(&self) -> bool {
        let mut held = self.held.lock();
        let now = Instant::now();
        held.retain(|_, h| h.until.is_none_or(|u| u > now));
        let timed = held.values().any(|h| h.until.is_some());
        if !timed {
            self.ticking.store(false, Ordering::SeqCst);
        }
        timed
    }

    /// Locks keys past their time even when nobody asks for them.
    fn start_ticking(self: &Arc<Self>) {
        if self.ticking.swap(true, Ordering::SeqCst) || tokio::runtime::Handle::try_current().is_err() {
            return;
        }
        let me = Arc::downgrade(self);
        tokio::spawn(async move {
            loop {
                tokio::time::sleep(Duration::from_secs(10)).await;
                let Some(ring) = me.upgrade() else { return };
                if !ring.expire() {
                    return;
                }
            }
        });
    }
}

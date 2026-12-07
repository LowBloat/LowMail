//! OpenPGP for one account (`MailClient`): reading protected messages,
//! protecting outgoing ones, the account's keys and the `pgp.*` RPCs.

use std::collections::HashMap;
use std::sync::Arc;
use std::time::Duration;

use pgp::composed::{SignedPublicKey, SignedSecretKey};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

use super::keys::{self, KeyFacts};
use super::mime::{self, Context, KnownKey, OwnKey, Protect};
use super::{Decryption, DraftPgp, PgpInfo, Settings, autocrypt, wkd};
use crate::error::{Error, ErrorKind, Result};
use crate::model::{Address, Draft, Message};
use crate::rpc::{ok, params};
use crate::service::MailClient;
use crate::store::{PublicKeyRecord, SecretKeyRecord};

/// The kv key of the OpenPGP settings.
const SETTINGS: &str = "pgp";
/// Public keys kept per account.
const MAX_PUBLIC_KEYS: usize = 5000;

/// Which copy of an outgoing message is being made.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Purpose {
    /// The copy handed to the SMTP server.
    Send,
    /// The copy kept in Sent.
    SentCopy,
    /// A draft saved in Drafts: encrypted to the sender only, never signed.
    Draft,
}

/// One of the account's keys, for the interface.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct OwnKeyInfo {
    #[serde(flatten)]
    pub facts: KeyFacts,
    /// The address it is bound to.
    pub email: String,
    pub unlocked: bool,
}

/// A correspondent's key, for the interface.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct PublicKeyInfo {
    pub email: String,
    pub fingerprint: String,
    pub user_id: String,
    pub source: String,
    pub prefer_encrypt: bool,
    pub seen_at: i64,
    pub can_encrypt: bool,
}

/// Whether the recipients of a message can get it encrypted.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Readiness {
    /// The sender has a key (to sign, and to read the Sent copy).
    pub own_key: bool,
    /// That key is unlocked (signing needs it).
    pub unlocked: bool,
    pub fingerprint: Option<String>,
    /// Recipients without a usable public key.
    pub missing: Vec<String>,
    /// Encryption should start on (Autocrypt: everyone prefers it).
    pub recommend: bool,
    /// New messages start signed.
    pub sign_default: bool,
}

fn now_ms() -> i64 {
    chrono::Utc::now().timestamp_millis()
}

fn locked_error(email: &str) -> Error {
    Error::invalid(format!("Unlock the OpenPGP key of {email} first.")).with_detail("pgp-locked")
}

fn public_info(r: &PublicKeyRecord) -> PublicKeyInfo {
    let can_encrypt = keys::read_public(r.armored.as_bytes()).map(|k| keys::can_encrypt(&k)).unwrap_or(false);
    PublicKeyInfo {
        email: r.email.clone(),
        fingerprint: r.fingerprint.clone(),
        user_id: r.user_id.clone(),
        source: r.source.clone(),
        prefer_encrypt: r.prefer_encrypt,
        seen_at: r.seen_at,
        can_encrypt,
    }
}

impl MailClient {
    pub fn pgp_settings(&self) -> Settings {
        self.store().get_value(self.owner(), SETTINGS).ok().flatten().and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default()
    }

    fn idle(&self) -> Option<Duration> {
        match self.pgp_settings().auto_lock_minutes {
            0 => None,
            m => Some(Duration::from_secs(m as u64 * 60)),
        }
    }

    fn own_records(&self) -> Vec<SecretKeyRecord> {
        self.store().pgp_secrets(self.owner()).unwrap_or_default()
    }

    /// The account's key for `email`: the one bound to it, else one whose
    /// user ids name it.
    fn own_for(&self, email: &str) -> Option<(SecretKeyRecord, SignedSecretKey)> {
        let records = self.own_records();
        let email = email.trim().to_ascii_lowercase();
        let parsed: Vec<(SecretKeyRecord, SignedSecretKey)> =
            records.into_iter().filter_map(|r| keys::read_secret(&r.armored).ok().map(|k| (r, k))).collect();
        let bound = parsed.iter().position(|(r, _)| r.email == email);
        let named = || parsed.iter().position(|(_, k)| keys::names(&k.to_public_key(), &email));
        let index = bound.or_else(named)?;
        parsed.into_iter().nth(index)
    }

    /// The public key messages to `email` are encrypted with: the account's
    /// own key for its addresses, else the correspondent's.
    fn key_for_recipient(
        &self,
        email: &str,
        own: &[(SecretKeyRecord, SignedSecretKey)],
    ) -> Option<(SignedPublicKey, Option<PublicKeyRecord>)> {
        let email = email.trim().to_ascii_lowercase();
        if let Some((_, k)) = own.iter().find(|(r, k)| r.email == email || keys::names(&k.to_public_key(), &email)) {
            return Some((k.to_public_key(), None));
        }
        let record = self.store().pgp_public(self.owner(), &email).ok().flatten()?;
        let key = keys::read_public(record.armored.as_bytes()).ok().filter(keys::can_encrypt)?;
        Some((key, Some(record)))
    }

    /// Runs `f` with what the account knows for reading: its keys (unlocked
    /// ones usable when `secret` is set) and the public keys it collected.
    fn with_context<R>(&self, secret: bool, f: impl FnOnce(&Context<'_>) -> R) -> R {
        struct Mine {
            fingerprint: String,
            ids: Vec<String>,
            unlocked: Option<Arc<SignedSecretKey>>,
            public: SignedPublicKey,
        }
        let own: Vec<Mine> = self
            .own_records()
            .into_iter()
            .filter_map(|r| {
                let public = keys::read_secret(&r.armored).ok()?.to_public_key();
                let unlocked = if secret { self.keyring().get(&r.fingerprint) } else { None };
                Some(Mine { ids: keys::key_ids(&public), fingerprint: r.fingerprint, unlocked, public })
            })
            .collect();
        let publics = self.store().pgp_publics(self.owner()).unwrap_or_default();
        let lookup = |ids: &[String]| -> Vec<KnownKey> {
            let mut out: Vec<KnownKey> = Vec::new();
            for m in &own {
                if m.ids.iter().any(|k| ids.contains(k)) {
                    out.push(KnownKey { key: m.public.clone(), source: "own".into() });
                }
            }
            for r in publics.iter().filter(|r| r.key_ids.iter().any(|k| ids.contains(k))) {
                if out.iter().any(|k| keys::fingerprint(&k.key.primary_key) == r.fingerprint) {
                    continue;
                }
                if let Ok(key) = keys::read_public(r.armored.as_bytes()) {
                    out.push(KnownKey { key, source: r.source.clone() });
                }
            }
            out
        };
        let ctx = Context {
            own: own
                .iter()
                .map(|m| OwnKey { fingerprint: m.fingerprint.clone(), key_ids: m.ids.clone(), unlocked: m.unlocked.as_deref() })
                .collect(),
            lookup: &lookup,
        };
        f(&ctx)
    }

    /// The reading-pane view of a message with OpenPGP applied: Autocrypt
    /// keys collected, encrypted parts decrypted with the unlocked keys,
    /// signatures checked. `message` is the message as parsed from `raw`.
    pub(crate) fn read_protected(&self, raw: &[u8], mut message: Message, opts: &crate::mime::ReadOptions) -> Result<Message> {
        self.collect_autocrypt(&message);
        if !mime::has_pgp(raw) {
            return Ok(message);
        }
        let from = message.summary.from.first().map(|a| a.email.clone());
        let opened = self.with_context(mime::is_encrypted(raw), |ctx| mime::open(raw, ctx, from.as_deref()));
        if let Some(shown) = &opened.raw {
            let summary = message.summary.clone();
            message = crate::mime::parse_message(shown, &summary.folder, summary.uid, summary.flags.clone(), opts)?;
            message.summary.size = summary.size;
        }
        apply(&mut message, opened.info, opened.inline_text, opts.allow_remote);
        Ok(message)
    }

    /// The message with its encrypted parts decrypted, for attachments and
    /// replies; the message itself when it is not PGP/MIME encrypted.
    pub(crate) async fn readable_raw(&self, folder: &str, uid: u32) -> Result<Arc<Vec<u8>>> {
        let raw = self.raw(folder, uid).await?;
        if !mime::is_mime_encrypted(&raw) {
            return Ok(raw);
        }
        let opened = self.with_context(true, |ctx| mime::open(&raw, ctx, None));
        match (opened.raw, opened.info.and_then(|i| i.decryption)) {
            (Some(shown), _) => Ok(Arc::new(shown)),
            (None, Some(Decryption::Locked)) => {
                Err(Error::invalid("Unlock your OpenPGP key to open this message.").with_detail("pgp-locked"))
            }
            (None, Some(Decryption::NoKey)) => Err(Error::invalid("This message is encrypted for a key you do not have.")),
            _ => Err(Error::invalid("This encrypted message could not be decrypted.")),
        }
    }

    /// Inline OpenPGP of a message being replied to or forwarded.
    pub(crate) fn open_inline(&self, raw: &[u8], message: &mut Message) {
        if mime::is_mime_encrypted(raw) || !mime::has_pgp(raw) {
            return;
        }
        let from = message.summary.from.first().map(|a| a.email.clone());
        let opened = self.with_context(true, |ctx| mime::open(raw, ctx, from.as_deref()));
        apply(message, opened.info, opened.inline_text, false);
    }

    /// Learns the sender's key from an `Autocrypt` header (Level 1, kept
    /// simple): only from messages whose sender is not in doubt, never over
    /// a key the user imported or looked up, and only from a message newer
    /// than the one the stored key came with.
    fn collect_autocrypt(&self, message: &Message) {
        let Some(from) = message.summary.from.first() else { return };
        let values: Vec<String> =
            message.headers.iter().filter(|(k, _)| k.eq_ignore_ascii_case("Autocrypt")).map(|(_, v)| v.clone()).collect();
        if values.is_empty() {
            return;
        }
        let trust = &message.trust;
        if trust.auth.as_ref().is_some_and(|a| a.verdict == crate::model::AuthVerdict::Fail) || !trust.warnings.is_empty() {
            return;
        }
        if self.identities().unwrap_or_default().iter().any(|i| i.email.eq_ignore_ascii_case(&from.email)) {
            return;
        }
        let Some(ac) = autocrypt::pick(&values, &from.email) else { return };
        let Ok(key) = keys::read_public(&ac.keydata) else { return };
        if !keys::can_encrypt(&key) {
            return;
        }
        let date = message.summary.date.min(now_ms());
        let fingerprint = keys::fingerprint(&key.primary_key);
        let existing = self.store().pgp_public(self.owner(), &ac.addr).ok().flatten();
        if let Some(e) = &existing {
            let unchanged = e.fingerprint == fingerprint && e.prefer_encrypt == ac.prefer_encrypt;
            if e.source != "autocrypt" || e.seen_at > date || (unchanged && e.seen_at == date) {
                return;
            }
        } else if self.store().pgp_publics(self.owner()).map(|l| l.len()).unwrap_or(0) >= MAX_PUBLIC_KEYS {
            return;
        }
        let Ok(armored) = keys::armor_public(&key) else { return };
        let record = PublicKeyRecord {
            email: ac.addr.clone(),
            fingerprint,
            key_ids: keys::key_ids(&key),
            user_id: keys::primary_uid(&key),
            source: "autocrypt".into(),
            prefer_encrypt: ac.prefer_encrypt,
            seen_at: date,
            armored,
        };
        if let Err(e) = self.store().save_pgp_public(self.owner(), &record) {
            tracing::warn!("autocrypt key not kept: {}", e.detail.unwrap_or(e.message));
        }
    }

    /// Signs and/or encrypts one copy of an outgoing message as the draft
    /// asks, and adds the Autocrypt header.
    pub(crate) fn pgp_outgoing(&self, draft: &Draft, from: &Address, raw: Vec<u8>, purpose: Purpose) -> Result<Vec<u8>> {
        let settings = self.pgp_settings();
        let choice = draft.pgp;
        let sign = choice.sign && purpose != Purpose::Draft;
        let own = self.own_for(&from.email);
        let autocrypt = match (&own, purpose) {
            (Some((_, key)), Purpose::Send | Purpose::SentCopy) if settings.autocrypt => {
                Some(autocrypt::header(&from.email, settings.prefer_encrypt, &keys::minimal_bytes(&key.to_public_key(), &from.email)?))
            }
            _ => None,
        };
        if !sign && !choice.encrypt {
            return mime::protect(&raw, &Protect { sign: None, encrypt_to: Vec::new(), hidden: Vec::new(), autocrypt });
        }
        let Some((record, secret)) = own else {
            return Err(Error::invalid(format!("There is no OpenPGP key for {}. Create or import one in Settings.", from.email)));
        };
        let unlocked = if sign { Some(self.keyring().get(&record.fingerprint).ok_or_else(|| locked_error(&from.email))?) } else { None };
        let mut to: Vec<SignedPublicKey> = Vec::new();
        let mut hidden: Vec<SignedPublicKey> = Vec::new();
        if choice.encrypt {
            to.push(secret.to_public_key());
            if purpose != Purpose::Draft {
                let own_all: Vec<(SecretKeyRecord, SignedSecretKey)> =
                    self.own_records().into_iter().filter_map(|r| keys::read_secret(&r.armored).ok().map(|k| (r, k))).collect();
                let mut missing = Vec::new();
                for (list, secret_list) in
                    [(draft.to.iter().chain(draft.cc.iter()).collect::<Vec<_>>(), false), (draft.bcc.iter().collect(), true)]
                {
                    for a in list {
                        match self.key_for_recipient(&a.email, &own_all) {
                            Some((key, _)) if secret_list => hidden.push(key),
                            Some((key, _)) => to.push(key),
                            None => missing.push(a.email.clone()),
                        }
                    }
                }
                if !missing.is_empty() {
                    return Err(
                        Error::invalid(format!("There is no OpenPGP key for: {}", missing.join(", "))).with_detail("pgp-missing-keys")
                    );
                }
            }
        }
        mime::protect(
            &raw,
            &Protect { sign: unlocked.as_deref(), encrypt_to: to.iter().collect(), hidden: hidden.iter().collect(), autocrypt },
        )
    }

    /// Fails at once when a message held for undo send could not be signed
    /// or encrypted (no key, a locked key, a recipient without a key).
    pub(crate) fn pgp_check(&self, draft: &Draft, from: &Address) -> Result<()> {
        if draft.pgp.is_off() {
            return Ok(());
        }
        let ready = self.readiness(&from.email, &crate::compose::envelope_recipients(draft));
        if !ready.own_key {
            return Err(Error::invalid(format!("There is no OpenPGP key for {}. Create or import one in Settings.", from.email)));
        }
        if draft.pgp.sign && !ready.unlocked {
            return Err(locked_error(&from.email));
        }
        if draft.pgp.encrypt && !ready.missing.is_empty() {
            return Err(
                Error::invalid(format!("There is no OpenPGP key for: {}", ready.missing.join(", "))).with_detail("pgp-missing-keys")
            );
        }
        Ok(())
    }

    /// What the editor shows for a sender and recipients.
    pub fn readiness(&self, from: &str, recipients: &[String]) -> Readiness {
        let settings = self.pgp_settings();
        let own = self.own_for(from);
        let own_all: Vec<(SecretKeyRecord, SignedSecretKey)> =
            self.own_records().into_iter().filter_map(|r| keys::read_secret(&r.armored).ok().map(|k| (r, k))).collect();
        let mut missing = Vec::new();
        let mut all_prefer = true;
        for r in recipients {
            match self.key_for_recipient(r, &own_all) {
                Some((_, Some(record))) => all_prefer &= record.prefer_encrypt,
                Some((_, None)) => {}
                None => {
                    missing.push(r.clone());
                    all_prefer = false;
                }
            }
        }
        let fingerprint = own.as_ref().map(|(r, _)| r.fingerprint.clone());
        Readiness {
            own_key: own.is_some(),
            unlocked: fingerprint.as_deref().is_some_and(|f| self.keyring().is_unlocked(f)),
            fingerprint,
            recommend: own.is_some() && settings.prefer_encrypt && !recipients.is_empty() && missing.is_empty() && all_prefer,
            sign_default: own.is_some() && settings.sign_all,
            missing,
        }
    }

    /// The OpenPGP choices a new message, reply or forward starts with.
    pub(crate) fn pgp_defaults(&self, draft: &Draft, original_encrypted: bool) -> DraftPgp {
        let from = draft.from.as_ref().map(|f| f.email.clone()).unwrap_or_else(|| self.account().email.clone());
        let recipients = crate::compose::envelope_recipients(draft);
        let ready = self.readiness(&from, &recipients);
        DraftPgp { sign: ready.sign_default, encrypt: ready.own_key && (original_encrypted || ready.recommend) }
    }

    // ---- keys ----------------------------------------------------------

    fn own_info(&self) -> Vec<OwnKeyInfo> {
        self.own_records()
            .into_iter()
            .filter_map(|r| {
                let key = keys::read_secret(&r.armored).ok()?;
                Some(OwnKeyInfo {
                    facts: keys::facts(&key.to_public_key()),
                    unlocked: self.keyring().is_unlocked(&r.fingerprint),
                    email: r.email,
                })
            })
            .collect()
    }

    fn status(&self) -> Value {
        json!({ "keys": self.own_info(), "settings": self.pgp_settings() })
    }

    fn keep_secret(&self, key: SignedSecretKey, passphrase: &str) -> Result<OwnKeyInfo> {
        let public = key.to_public_key();
        let fingerprint = keys::fingerprint(&key.primary_key);
        let identities = self.identities()?;
        let emails = keys::emails(&public);
        let email = emails
            .iter()
            .find(|e| identities.iter().any(|i| i.email.eq_ignore_ascii_case(e)))
            .or(emails.first())
            .cloned()
            .ok_or_else(|| Error::invalid("The key has no e-mail address in its user ids."))?;
        if !keys::fully_locked(&key) {
            return Err(Error::internal("Refusing to store a key without its passphrase protection."));
        }
        let unlocked = keys::unlock(&key, passphrase)?;
        let record = SecretKeyRecord {
            fingerprint: fingerprint.clone(),
            email: email.clone(),
            user_id: keys::primary_uid(&public),
            added_at: now_ms(),
            armored: keys::armor_secret(&key)?,
        };
        self.store().save_pgp_secret(self.owner(), &record)?;
        self.keyring().insert(&fingerprint, unlocked, self.idle());
        Ok(OwnKeyInfo { facts: keys::facts(&public), email, unlocked: true })
    }

    fn generate_key(&self, email: &str, name: &str, passphrase: &str) -> Result<OwnKeyInfo> {
        let identities = self.identities()?;
        if !identities.iter().any(|i| i.email.eq_ignore_ascii_case(email.trim()))
            && !self.account().email.eq_ignore_ascii_case(email.trim())
        {
            return Err(Error::invalid("Keys are made for the account's own addresses."));
        }
        let key = keys::generate(name, email, passphrase)?;
        self.keep_secret(key, passphrase)
    }

    fn import_secret(&self, armored: &str, passphrase: &str) -> Result<OwnKeyInfo> {
        let mut key = keys::read_secret(armored)?;
        if keys::fully_locked(&key) {
            // Checks the passphrase before anything is kept.
            keys::unlock(&key, passphrase)?;
        } else {
            // A key exported without protection is protected before storing.
            keys::check_passphrase(passphrase)?;
            key = keys::unlock(&key, "")?;
            keys::lock(&mut key, passphrase)?;
        }
        self.keep_secret(key, passphrase)
    }

    fn unlock(&self, fingerprint: Option<&str>, passphrase: &str) -> Result<Vec<String>> {
        let mut done = Vec::new();
        let mut last = None;
        for r in self.own_records().into_iter().filter(|r| fingerprint.is_none_or(|f| f.eq_ignore_ascii_case(&r.fingerprint))) {
            let key = keys::read_secret(&r.armored)?;
            match keys::unlock(&key, passphrase) {
                Ok(plain) => {
                    self.keyring().insert(&r.fingerprint, plain, self.idle());
                    done.push(r.fingerprint);
                }
                Err(e) => last = Some(e),
            }
        }
        if done.is_empty() {
            return Err(match last {
                Some(e) if e.kind == ErrorKind::Auth => Error::invalid("Wrong passphrase.").with_detail("pgp-wrong-passphrase"),
                Some(e) => e,
                None => Error::not_found("There is no OpenPGP key to unlock."),
            });
        }
        Ok(done)
    }

    fn keep_public(&self, key: &SignedPublicKey, source: &str, only: Option<&str>) -> Result<Vec<PublicKeyInfo>> {
        let armored = keys::armor_public(key)?;
        let mut out = Vec::new();
        let emails: Vec<String> = keys::emails(key).into_iter().filter(|e| only.is_none_or(|o| o.eq_ignore_ascii_case(e))).collect();
        if emails.is_empty() {
            return Err(Error::invalid("The key has no e-mail address in its user ids."));
        }
        if self.store().pgp_publics(self.owner())?.len() + emails.len() > MAX_PUBLIC_KEYS {
            return Err(Error::new(ErrorKind::TooLarge, "Too many public keys. Remove some first."));
        }
        for email in emails {
            let record = PublicKeyRecord {
                email,
                fingerprint: keys::fingerprint(&key.primary_key),
                key_ids: keys::key_ids(key),
                user_id: keys::primary_uid(key),
                source: source.into(),
                prefer_encrypt: false,
                seen_at: now_ms(),
                armored: armored.clone(),
            };
            self.store().save_pgp_public(self.owner(), &record)?;
            out.push(public_info(&record));
        }
        Ok(out)
    }

    fn import_public(&self, data: &[u8], source: &str) -> Result<Vec<PublicKeyInfo>> {
        let found = keys::read_public_many(data)?;
        if found.is_empty() {
            return Err(Error::invalid("No OpenPGP public key was found."));
        }
        let mut out = Vec::new();
        for key in &found {
            out.extend(self.keep_public(key, source, None)?);
        }
        Ok(out)
    }

    async fn lookup_wkd(&self, email: &str) -> Result<Vec<PublicKeyInfo>> {
        crate::compose::validate_address(email)?;
        let guard = crate::unsubscribe::Guard::STRICT;
        let bytes = wkd::fetch(email, guard).await?.ok_or_else(|| Error::not_found(format!("No key was published for {email}.")))?;
        let keys = keys::read_public_many(&bytes)?;
        let key =
            keys.iter().find(|k| keys::names(k, email)).ok_or_else(|| Error::not_found(format!("No key was published for {email}.")))?;
        self.keep_public(key, "wkd", Some(email))
    }
}

/// Puts the OpenPGP result on a parsed message: the decrypted inline text,
/// no body for what could not be decrypted, no signature parts listed.
fn apply(message: &mut Message, info: Option<PgpInfo>, inline_text: Option<String>, allow_remote: bool) {
    let Some(info) = info else { return };
    if let Some(text) = inline_text {
        let html = crate::sanitize::sanitize(&crate::sanitize::text_to_html(&text), &HashMap::new(), allow_remote);
        message.html = Some(html.html).filter(|h| !h.trim().is_empty());
        message.text = Some(text).filter(|t| !t.trim().is_empty());
    } else if info.encrypted && info.decryption != Some(Decryption::Decrypted) {
        message.html = None;
        message.text = None;
        if !info.inline {
            message.attachments.clear();
        }
    }
    message.attachments.retain(|a| a.content_type != "application/pgp-signature" && a.content_type != "application/pgp-encrypted");
    message.summary.has_attachments = message.attachments.iter().any(|a| !a.inline);
    message.pgp = Some(info);
}

/// For reads that never decrypt (the AI assistant, receipts): an encrypted
/// message shows no body at all.
pub(crate) fn hide_encrypted(raw: &[u8], message: &mut Message) {
    if !mime::is_encrypted(raw) {
        return;
    }
    let inline = !mime::is_mime_encrypted(raw);
    apply(message, Some(PgpInfo { encrypted: true, inline, ..Default::default() }), None, false);
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Passphrase {
    passphrase: String,
}

impl Drop for Passphrase {
    fn drop(&mut self) {
        zeroize::Zeroize::zeroize(&mut self.passphrase);
    }
}

/// The `pgp.*` methods.
pub async fn dispatch(client: &Arc<MailClient>, method: &str, p: Value) -> Result<Value> {
    match method {
        "pgp.status" => Ok(client.status()),
        "pgp.saveSettings" => {
            #[derive(Deserialize)]
            struct A {
                settings: Settings,
            }
            let a: A = params(p)?;
            let mut s = a.settings;
            s.auto_lock_minutes = s.auto_lock_minutes.min(24 * 60);
            client.store().set_value(client.owner(), SETTINGS, &serde_json::to_value(&s)?)?;
            Ok(client.status())
        }
        "pgp.generate" => {
            #[derive(Deserialize)]
            struct A {
                email: String,
                #[serde(default)]
                name: String,
            }
            let pw: Passphrase = params(p.clone())?;
            let a: A = params(p)?;
            let info = client.generate_key(&a.email, &a.name, &pw.passphrase)?;
            ok(info)
        }
        "pgp.importSecret" => {
            #[derive(Deserialize)]
            struct A {
                armored: String,
            }
            let pw: Passphrase = params(p.clone())?;
            let mut a: A = params(p)?;
            let result = client.import_secret(&a.armored, &pw.passphrase);
            zeroize::Zeroize::zeroize(&mut a.armored);
            ok(result?)
        }
        "pgp.unlock" => {
            #[derive(Deserialize)]
            struct A {
                #[serde(default)]
                fingerprint: Option<String>,
            }
            let pw: Passphrase = params(p.clone())?;
            let a: A = params(p)?;
            client.unlock(a.fingerprint.as_deref(), &pw.passphrase)?;
            Ok(client.status())
        }
        "pgp.lock" => {
            #[derive(Deserialize)]
            struct A {
                #[serde(default)]
                fingerprint: Option<String>,
            }
            let a: A = params(p)?;
            client.keyring().lock(a.fingerprint.as_deref());
            Ok(client.status())
        }
        "pgp.deleteSecret" => {
            #[derive(Deserialize)]
            struct A {
                fingerprint: String,
            }
            let a: A = params(p)?;
            client.keyring().lock(Some(&a.fingerprint));
            if !client.store().delete_pgp_secret(client.owner(), &a.fingerprint)? {
                return Err(Error::not_found("The key no longer exists."));
            }
            Ok(client.status())
        }
        "pgp.exportPublic" => {
            #[derive(Deserialize)]
            struct A {
                fingerprint: String,
            }
            let a: A = params(p)?;
            let record = client
                .own_records()
                .into_iter()
                .find(|r| r.fingerprint.eq_ignore_ascii_case(&a.fingerprint))
                .ok_or_else(|| Error::not_found("The key no longer exists."))?;
            let public = keys::read_secret(&record.armored)?.to_public_key();
            ok(
                json!({ "filename": format!("{}-{}.asc", record.email, &record.fingerprint[record.fingerprint.len().saturating_sub(8)..]), "armored": keys::armor_public(&public)? }),
            )
        }
        "pgp.attachPublicKey" => {
            #[derive(Deserialize)]
            struct A {
                email: String,
            }
            let a: A = params(p)?;
            let (record, secret) =
                client.own_for(&a.email).ok_or_else(|| Error::not_found(format!("There is no OpenPGP key for {}.", a.email)))?;
            let armored = keys::armor_public(&secret.to_public_key())?;
            let name = format!("OpenPGP_0x{}.asc", &record.fingerprint[record.fingerprint.len().saturating_sub(16)..]);
            ok(client.add_upload(&name, "application/pgp-keys", armored.into_bytes())?)
        }
        "pgp.publicKeys" => ok(client.store().pgp_publics(client.owner())?.iter().map(public_info).collect::<Vec<_>>()),
        "pgp.importPublic" => {
            #[derive(Deserialize)]
            struct A {
                armored: String,
            }
            let a: A = params(p)?;
            ok(client.import_public(a.armored.as_bytes(), "import")?)
        }
        "pgp.importAttachment" => {
            #[derive(Deserialize)]
            struct A {
                folder: String,
                uid: u32,
                part: String,
            }
            let a: A = params(p)?;
            let (_, _, bytes) = client.attachment(&a.folder, a.uid, &a.part).await?;
            ok(client.import_public(&bytes, "attachment")?)
        }
        "pgp.deletePublic" => {
            #[derive(Deserialize)]
            struct A {
                email: String,
            }
            let a: A = params(p)?;
            client.store().delete_pgp_public(client.owner(), &a.email)?;
            ok(())
        }
        "pgp.lookup" => {
            #[derive(Deserialize)]
            struct A {
                email: String,
            }
            let a: A = params(p)?;
            ok(client.lookup_wkd(&a.email).await?)
        }
        "pgp.recipients" => {
            #[derive(Deserialize)]
            struct A {
                from: String,
                #[serde(default)]
                emails: Vec<String>,
            }
            let a: A = params(p)?;
            ok(client.readiness(&a.from, &a.emails))
        }
        _ => Err(Error::not_found(format!("Unknown method: {method}"))),
    }
}

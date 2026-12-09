//! OpenPGP inside messages: PGP/MIME (RFC 3156) encrypted and signed
//! messages and inline blocks, read and written. Pure functions over bytes
//! and keys; the account's keys come in through [`Context`].

use std::io::{Cursor, Read};

use mail_parser::MessageParser;
use pgp::composed::{
    ArmorOptions, CleartextSignedMessage, Deserializable, DetachedSignature, Esk, Message as PgpMessage, MessageBuilder, SignedPublicKey,
    SignedSecretKey,
};
use pgp::crypto::hash::HashAlgorithm;
use pgp::crypto::sym::SymmetricKeyAlgorithm;
use pgp::packet::Signature;
use pgp::types::{KeyDetails, Password, VerifyingKey};

use super::keys::{self, EncryptTo};
use super::{Decryption, PgpInfo, SignatureState, SignatureStatus};
use crate::error::{Error, Result};

/// Decrypted messages larger than this are refused (compression bombs).
pub const MAX_PLAINTEXT: usize = 64 * 1024 * 1024;

const BEGIN_MESSAGE: &str = "-----BEGIN PGP MESSAGE-----";
const END_MESSAGE: &str = "-----END PGP MESSAGE-----";
const BEGIN_SIGNED: &str = "-----BEGIN PGP SIGNED MESSAGE-----";
const END_SIGNATURE: &str = "-----END PGP SIGNATURE-----";

/// One of the account's own keys, for decrypting.
pub struct OwnKey<'a> {
    pub fingerprint: String,
    /// Key ids of the key and its subkeys (upper-case hex).
    pub key_ids: Vec<String>,
    /// The key with its secret parts usable, when unlocked.
    pub unlocked: Option<&'a SignedSecretKey>,
}

/// A public key known for checking signatures, and where it came from.
pub struct KnownKey {
    pub key: SignedPublicKey,
    pub source: String,
}

/// What the account knows, for reading.
pub struct Context<'a> {
    pub own: Vec<OwnKey<'a>>,
    /// Public keys whose key or subkey has one of the given ids.
    pub lookup: &'a dyn Fn(&[String]) -> Vec<KnownKey>,
}

/// The result of opening a message.
#[derive(Default)]
pub struct Opened {
    /// The message to show when decrypting replaced its body: the outer
    /// headers with the decrypted entity.
    pub raw: Option<Vec<u8>>,
    pub info: Option<PgpInfo>,
    /// For inline OpenPGP: the text to show instead of the message's own.
    pub inline_text: Option<String>,
}

// ---- small MIME helpers on raw bytes -------------------------------------

/// The header block (with its last line break) and the body.
pub fn split_head(raw: &[u8]) -> (&[u8], &[u8]) {
    if raw.starts_with(b"\r\n") {
        return (&[], &raw[2..]);
    }
    if raw.starts_with(b"\n") {
        return (&[], &raw[1..]);
    }
    let crlf = raw.windows(4).position(|w| w == b"\r\n\r\n").map(|i| (i + 2, i + 4));
    let lf = raw.windows(2).position(|w| w == b"\n\n").map(|i| (i + 1, i + 2));
    match (crlf, lf) {
        (Some(a), Some(b)) => {
            let (h, b) = if a.0 <= b.0 { a } else { b };
            (&raw[..h], &raw[b..])
        }
        (Some((h, b)), None) | (None, Some((h, b))) => (&raw[..h], &raw[b..]),
        (None, None) => (raw, &[]),
    }
}

/// Header fields of a header block, each with its folded lines and line
/// breaks.
pub fn header_fields(head: &[u8]) -> Vec<&[u8]> {
    let mut out: Vec<&[u8]> = Vec::new();
    let mut start = 0;
    let mut pos = 0;
    while pos < head.len() {
        let end = head[pos..].iter().position(|&b| b == b'\n').map(|i| pos + i + 1).unwrap_or(head.len());
        let next_folds = head.get(end).is_some_and(|&b| b == b' ' || b == b'\t');
        if !next_folds {
            if end > start {
                out.push(&head[start..end]);
            }
            start = end;
        }
        pos = end;
    }
    out
}

fn field_name(field: &[u8]) -> String {
    let end = field.iter().position(|&b| b == b':').unwrap_or(field.len());
    String::from_utf8_lossy(&field[..end]).trim().to_ascii_lowercase()
}

/// The parts of a multipart body, as bytes: what lies between each
/// delimiter line and the line break before the next one (RFC 2046).
pub fn multipart_parts<'a>(body: &'a [u8], boundary: &str) -> Vec<&'a [u8]> {
    let delim = format!("--{boundary}");
    let mut parts = Vec::new();
    let mut start: Option<usize> = None;
    let mut pos = 0;
    while pos < body.len() {
        let end = body[pos..].iter().position(|&b| b == b'\n').map(|i| pos + i).unwrap_or(body.len());
        let line = &body[pos..end];
        let line = line.strip_suffix(b"\r").unwrap_or(line);
        if let Some(rest) = line.strip_prefix(delim.as_bytes()) {
            let closing = rest.starts_with(b"--");
            if closing || rest.iter().all(|b| b.is_ascii_whitespace()) {
                if let Some(s) = start {
                    let mut e = pos;
                    if e > s && body[e - 1] == b'\n' {
                        e -= 1;
                        if e > s && body[e - 1] == b'\r' {
                            e -= 1;
                        }
                    }
                    parts.push(&body[s..e.max(s)]);
                }
                if closing {
                    break;
                }
                start = Some((end + 1).min(body.len()));
            }
        }
        pos = end + 1;
    }
    parts
}

/// Lone LF to CRLF: the canonical form signatures are made over.
pub fn to_crlf(data: &[u8]) -> Vec<u8> {
    let mut out = Vec::with_capacity(data.len() + data.len() / 32);
    let mut prev = 0u8;
    for &b in data {
        if b == b'\n' && prev != b'\r' {
            out.push(b'\r');
        }
        out.push(b);
        prev = b;
    }
    out
}

fn root_type(msg: &mail_parser::Message<'_>) -> (String, Option<String>, Option<String>) {
    let root = msg.root_part();
    match root.content_type() {
        Some(ct) => (
            format!("{}/{}", ct.ctype(), ct.subtype().unwrap_or("")).to_ascii_lowercase(),
            ct.attribute("protocol").map(|p| p.trim().to_ascii_lowercase()),
            ct.attribute("boundary").map(str::to_string),
        ),
        None => ("text/plain".into(), None, None),
    }
}

fn is_encrypted_root(msg: &mail_parser::Message<'_>) -> bool {
    let (ct, protocol, _) = root_type(msg);
    ct == "multipart/encrypted" && protocol.as_deref() == Some("application/pgp-encrypted")
}

fn is_signed_root(msg: &mail_parser::Message<'_>) -> bool {
    let (ct, protocol, _) = root_type(msg);
    ct == "multipart/signed" && protocol.as_deref() == Some("application/pgp-signature")
}

/// The message's own text, where inline OpenPGP lives.
fn plain_text(msg: &mail_parser::Message<'_>) -> Option<String> {
    msg.body_text(0).map(|t| t.into_owned())
}

/// Whether the message is encrypted (PGP/MIME or an inline block), without
/// any key: cheap enough for every message read.
pub fn is_encrypted(raw: &[u8]) -> bool {
    let Some(msg) = MessageParser::new().parse(raw) else { return false };
    is_encrypted_root(&msg) || plain_text(&msg).is_some_and(|t| t.contains(BEGIN_MESSAGE))
}

/// Whether the message has anything OpenPGP: PGP/MIME or an inline block.
pub fn has_pgp(raw: &[u8]) -> bool {
    let Some(msg) = MessageParser::new().parse(raw) else { return false };
    is_encrypted_root(&msg)
        || is_signed_root(&msg)
        || plain_text(&msg).is_some_and(|t| t.contains(BEGIN_MESSAGE) || t.contains(BEGIN_SIGNED))
}

/// Whether the message is PGP/MIME encrypted (its parts are inside).
pub fn is_mime_encrypted(raw: &[u8]) -> bool {
    MessageParser::new().parse(raw).is_some_and(|m| is_encrypted_root(&m))
}

// ---- signatures ----------------------------------------------------------

fn issuer_ids(sig: &Signature) -> Vec<String> {
    let mut ids: Vec<String> = sig.issuer_key_id().iter().map(|id| keys::key_id_hex(id)).collect();
    for fp in sig.issuer_fingerprint() {
        let bytes = fp.as_bytes();
        if bytes.len() >= 8 {
            ids.push(bytes[bytes.len() - 8..].iter().map(|b| format!("{b:02X}")).collect());
        }
    }
    ids.sort();
    ids.dedup();
    ids
}

/// A key that may have made a signature.
pub enum Candidate<'a> {
    Primary(&'a pgp::packet::PublicKey),
    Subkey(&'a pgp::packet::PublicSubkey),
}

impl Candidate<'_> {
    fn as_dyn(&self) -> &dyn VerifyingKey {
        match self {
            Candidate::Primary(k) => *k,
            Candidate::Subkey(k) => *k,
        }
    }
}

/// Checks `sig` against the known keys with one of its issuer ids;
/// `verify` checks one candidate.
fn judge(sig: &Signature, ctx: &Context<'_>, from: Option<&str>, verify: &dyn Fn(&Candidate<'_>) -> bool) -> SignatureStatus {
    let ids = issuer_ids(sig);
    let created = sig.created().map(|t| t.as_secs() as i64 * 1000);
    let key_id = ids.first().cloned();
    let known = (ctx.lookup)(&ids);
    if known.is_empty() {
        return SignatureStatus { state: SignatureState::UnknownKey, signer: None, fingerprint: None, key_id, source: None, created };
    }
    for k in &known {
        let mut candidates = vec![Candidate::Primary(&k.key.primary_key)];
        candidates.extend(k.key.public_subkeys.iter().map(|s| Candidate::Subkey(&s.key)));
        let matching: Vec<&Candidate<'_>> = candidates
            .iter()
            .filter(|c| {
                let id = match c {
                    Candidate::Primary(p) => keys::key_id_hex(&p.legacy_key_id()),
                    Candidate::Subkey(s) => keys::key_id_hex(&s.legacy_key_id()),
                };
                ids.contains(&id)
            })
            .collect();
        if matching.iter().any(|c| verify(c)) {
            let names_sender = from.is_some_and(|f| keys::names(&k.key, f));
            return SignatureStatus {
                state: if names_sender { SignatureState::Verified } else { SignatureState::Mismatch },
                signer: Some(keys::primary_uid(&k.key)),
                fingerprint: Some(keys::fingerprint(&k.key.primary_key)),
                key_id,
                source: Some(k.source.clone()),
                created,
            };
        }
    }
    let k = &known[0];
    SignatureStatus {
        state: SignatureState::Bad,
        signer: Some(keys::primary_uid(&k.key)),
        fingerprint: Some(keys::fingerprint(&k.key.primary_key)),
        key_id,
        source: Some(k.source.clone()),
        created,
    }
}

/// Checks a detached signature (armored) over `data` (canonical CRLF).
pub fn verify_detached(armored: &[u8], data: &[u8], ctx: &Context<'_>, from: Option<&str>) -> SignatureStatus {
    let sig = match DetachedSignature::from_armor_single(Cursor::new(armored))
        .map(|(s, _)| s)
        .or_else(|_| DetachedSignature::from_bytes(Cursor::new(armored)))
    {
        Ok(sig) => sig,
        Err(_) => return bad_signature(),
    };
    judge(&sig.signature, ctx, from, &|c| match c {
        Candidate::Primary(k) => sig.verify(*k, data).is_ok(),
        Candidate::Subkey(k) => sig.verify(*k, data).is_ok(),
    })
}

fn bad_signature() -> SignatureStatus {
    SignatureStatus { state: SignatureState::Bad, signer: None, fingerprint: None, key_id: None, source: None, created: None }
}

/// The signature of a `multipart/signed` message (`raw`: headers and body).
fn verify_signed_message(raw: &[u8], msg: &mail_parser::Message<'_>, ctx: &Context<'_>, from: Option<&str>) -> SignatureStatus {
    let (_, _, boundary) = root_type(msg);
    let Some(boundary) = boundary else { return bad_signature() };
    let (_, body) = split_head(raw);
    let parts = multipart_parts(body, &boundary);
    let Some(signed) = parts.first() else { return bad_signature() };
    let signature = msg.root_part().children().skip(1).find(|p| {
        p.content_type().is_some_and(|ct| {
            ct.ctype().eq_ignore_ascii_case("application") && ct.subtype().is_some_and(|s| s.eq_ignore_ascii_case("pgp-signature"))
        })
    });
    let Some(signature) = signature else { return bad_signature() };
    verify_detached(&signature.decoded(), &to_crlf(signed), ctx, from)
}

// ---- decrypting ----------------------------------------------------------

/// What decrypting an OpenPGP message gave.
pub enum Decrypt {
    Done {
        plaintext: Vec<u8>,
        signature: Option<SignatureStatus>,
    },
    /// Our keys that can open it, all locked.
    Locked(Vec<String>),
    NoKey,
    Failed(String),
}

fn recipients(msg: &PgpMessage<'_>) -> Vec<String> {
    match msg {
        PgpMessage::Encrypted { esk, .. } => esk
            .iter()
            .filter_map(|e| match e {
                Esk::PublicKeyEncryptedSessionKey(p) => p.id().ok().map(keys::key_id_hex),
                Esk::SymKeyEncryptedSessionKey(_) => None,
            })
            .collect(),
        _ => Vec::new(),
    }
}

/// Decrypts an OpenPGP message (armored or binary) with the account's
/// keys, and checks a signature inside it.
pub fn decrypt(data: &[u8], ctx: &Context<'_>, from: Option<&str>) -> Decrypt {
    let parsed = if data.trim_ascii_start().starts_with(b"-----BEGIN") {
        PgpMessage::from_armor(Cursor::new(data)).map(|(m, _)| m)
    } else {
        PgpMessage::from_bytes(Cursor::new(data))
    };
    let msg = match parsed {
        Ok(m) => m,
        Err(e) => return Decrypt::Failed(e.to_string()),
    };
    if !msg.is_encrypted() {
        return Decrypt::Failed("not an encrypted message".into());
    }
    let ids = recipients(&msg);
    let anonymous = ids.iter().any(|id| id.chars().all(|c| c == '0'));
    let mine: Vec<&OwnKey<'_>> = ctx.own.iter().filter(|k| anonymous || k.key_ids.iter().any(|id| ids.contains(id))).collect();
    if mine.is_empty() {
        return Decrypt::NoKey;
    }
    let usable: Vec<&SignedSecretKey> = mine.iter().filter_map(|k| k.unlocked).collect();
    if usable.is_empty() {
        return Decrypt::Locked(mine.iter().map(|k| k.fingerprint.clone()).collect());
    }
    let empty = Password::empty();
    let mut msg = match msg.decrypt_with_keys(vec![&empty; usable.len()], usable) {
        Ok(m) => m,
        Err(e) => return Decrypt::Failed(e.to_string()),
    };
    for _ in 0..4 {
        if !msg.is_compressed() {
            break;
        }
        msg = match msg.decompress() {
            Ok(m) => m,
            Err(e) => return Decrypt::Failed(e.to_string()),
        };
    }
    let mut plaintext = Vec::new();
    match (&mut msg).take(MAX_PLAINTEXT as u64 + 1).read_to_end(&mut plaintext) {
        Ok(n) if n > MAX_PLAINTEXT => return Decrypt::Failed("the decrypted message is too large".into()),
        Ok(_) => {}
        // Integrity (MDC) failures land here: nothing decrypted is shown.
        Err(e) => return Decrypt::Failed(e.to_string()),
    }
    let signature = match &msg {
        PgpMessage::Signed { reader, .. } => {
            reader.signature(0).map(|sig| judge(sig, ctx, from, &|c| msg.verify_nested_explicit(0, c.as_dyn()).is_ok()))
        }
        _ => None,
    };
    Decrypt::Done { plaintext, signature }
}

/// The outer headers of `outer` (without their `Content-*` fields, and
/// without the subject when the inner part brings its own, RFC "protected
/// headers") followed by the decrypted MIME entity.
pub fn synthesize(outer: &[u8], inner: &[u8]) -> Vec<u8> {
    let (head, _) = split_head(outer);
    let (inner_head, _) = split_head(inner);
    let inner_names: Vec<String> = header_fields(inner_head).iter().map(|f| field_name(f)).collect();
    let protected_subject = inner_names.iter().any(|n| n == "subject");
    let mut out = Vec::with_capacity(head.len() + inner.len() + 2);
    for field in header_fields(head) {
        let name = field_name(field);
        if name.starts_with("content-") || (protected_subject && name == "subject") {
            continue;
        }
        out.extend_from_slice(field);
    }
    // An entity without headers is text/plain; its blank line ends ours.
    if inner_head.is_empty() && !inner.starts_with(b"\r\n") && !inner.starts_with(b"\n") {
        out.extend_from_slice(b"\r\n");
    }
    out.extend_from_slice(inner);
    out
}

/// The armored block starting with `begin` in `text` and ending with `end`.
fn armored_block<'t>(text: &'t str, begin: &str, end: &str) -> Option<(usize, usize, &'t str)> {
    let a = text.find(begin)?;
    let b = text[a..].find(end).map(|i| a + i + end.len())?;
    Some((a, b, &text[a..b]))
}

fn decryption_of(d: &Decrypt) -> (Option<Decryption>, Vec<String>, Option<String>) {
    match d {
        Decrypt::Done { .. } => (Some(Decryption::Decrypted), Vec::new(), None),
        Decrypt::Locked(fps) => (Some(Decryption::Locked), fps.clone(), None),
        Decrypt::NoKey => (Some(Decryption::NoKey), Vec::new(), None),
        Decrypt::Failed(e) => (Some(Decryption::Failed), Vec::new(), Some(e.clone())),
    }
}

/// Opens a message: decrypts PGP/MIME and inline blocks with the unlocked
/// keys and checks signatures. `from` is the sender's address.
pub fn open(raw: &[u8], ctx: &Context<'_>, from: Option<&str>) -> Opened {
    let Some(msg) = MessageParser::new().parse(raw) else { return Opened::default() };
    if is_encrypted_root(&msg) {
        let payload = msg.root_part().children().skip(1).find(|p| {
            !p.content_type().is_some_and(|ct| {
                ct.ctype().eq_ignore_ascii_case("application") && ct.subtype().is_some_and(|s| s.eq_ignore_ascii_case("pgp-encrypted"))
            }) && !p.is_multipart()
        });
        let result = match payload {
            Some(p) => decrypt(&p.decoded(), ctx, from),
            None => Decrypt::Failed("the encrypted part is missing".into()),
        };
        let (decryption, keys, error) = decryption_of(&result);
        let mut info = PgpInfo { encrypted: true, decryption, keys, error, ..Default::default() };
        let mut shown = None;
        if let Decrypt::Done { plaintext, signature } = result {
            let synth = synthesize(raw, &plaintext);
            // A signed entity inside (RFC 3156 section 6.1).
            let inner_sig =
                MessageParser::new().parse(&synth).filter(is_signed_root).map(|inner| verify_signed_message(&synth, &inner, ctx, from));
            info.signature = signature.or(inner_sig);
            shown = Some(synth);
        }
        return Opened { raw: shown, info: Some(info), inline_text: None };
    }
    if is_signed_root(&msg) {
        let signature = verify_signed_message(raw, &msg, ctx, from);
        return Opened { raw: None, info: Some(PgpInfo { signature: Some(signature), ..Default::default() }), inline_text: None };
    }
    let Some(text) = plain_text(&msg) else { return Opened::default() };
    if let Some((a, b, block)) = armored_block(&text, BEGIN_MESSAGE, END_MESSAGE) {
        let result = decrypt(block.as_bytes(), ctx, from);
        let (decryption, keys, error) = decryption_of(&result);
        let mut info = PgpInfo { encrypted: true, inline: true, decryption, keys, error, ..Default::default() };
        let mut inline_text = None;
        if let Decrypt::Done { plaintext, signature } = result {
            info.signature = signature;
            let clear = String::from_utf8_lossy(&plaintext).replace("\r\n", "\n");
            inline_text = Some(format!("{}{}{}", &text[..a], clear, &text[b..]));
        }
        return Opened { raw: None, info: Some(info), inline_text };
    }
    if let Some((a, b, block)) = armored_block(&text, BEGIN_SIGNED, END_SIGNATURE) {
        let Ok((signed, _)) = CleartextSignedMessage::from_string(block) else {
            return Opened {
                raw: None,
                info: Some(PgpInfo { inline: true, signature: Some(bad_signature()), ..Default::default() }),
                inline_text: None,
            };
        };
        let status = match signed.signatures().first() {
            Some(sig) => judge(sig, ctx, from, &|c| match c {
                Candidate::Primary(k) => signed.verify(*k).is_ok(),
                Candidate::Subkey(k) => signed.verify(*k).is_ok(),
            }),
            None => bad_signature(),
        };
        let clear = signed.signed_text().replace("\r\n", "\n");
        let inline_text = Some(format!("{}{}{}", &text[..a], clear, &text[b..]));
        return Opened { raw: None, info: Some(PgpInfo { inline: true, signature: Some(status), ..Default::default() }), inline_text };
    }
    Opened::default()
}

// ---- writing -------------------------------------------------------------

/// What to do to an outgoing message.
pub struct Protect<'a> {
    /// Sign with this (unlocked) key.
    pub sign: Option<&'a SignedSecretKey>,
    /// Encrypt to these keys (the sender's own key included) when not empty.
    pub encrypt_to: Vec<&'a SignedPublicKey>,
    /// Also encrypt to these keys without naming them (Bcc recipients).
    pub hidden: Vec<&'a SignedPublicKey>,
    /// A complete `Autocrypt:` header field (with its line break) to add.
    pub autocrypt: Option<String>,
}

fn boundary() -> String {
    format!("lm-pgp-{}", uuid::Uuid::new_v4().simple())
}

fn crlf_armor(text: &str) -> String {
    let mut out = String::with_capacity(text.len() + 64);
    for line in text.lines() {
        out.push_str(line.trim_end_matches('\r'));
        out.push_str("\r\n");
    }
    out
}

fn fail(message: &str) -> impl Fn(pgp::errors::Error) -> Error + '_ {
    move |e| Error::internal(message).with_detail(e.to_string())
}

/// Signs and/or encrypts a message built by `compose::build` as PGP/MIME:
/// its `Content-*` header fields and body become the protected entity, the
/// other header fields stay outside.
pub fn protect(raw: &[u8], p: &Protect<'_>) -> Result<Vec<u8>> {
    let autocrypt = p.autocrypt.as_deref().unwrap_or("").as_bytes();
    if p.sign.is_none() && p.encrypt_to.is_empty() {
        return Ok([autocrypt, raw].concat());
    }
    let (head, body) = split_head(raw);
    let mut outer: Vec<u8> = Vec::with_capacity(raw.len() + 4096);
    let mut entity: Vec<u8> = Vec::with_capacity(raw.len());
    outer.extend_from_slice(autocrypt);
    for field in header_fields(head) {
        if field_name(field).starts_with("content-") {
            entity.extend_from_slice(field);
        } else {
            outer.extend_from_slice(field);
        }
    }
    entity.extend_from_slice(b"\r\n");
    entity.extend_from_slice(body);
    let entity = to_crlf(&entity);

    let b = boundary();
    let mut out = outer;
    if p.encrypt_to.is_empty() {
        let key = p.sign.ok_or_else(|| Error::internal("Nothing to sign with."))?;
        let signer = keys::signing_key(key).ok_or_else(|| Error::invalid("This key cannot sign."))?;
        let sig = DetachedSignature::sign_binary_data(
            keys::rng(),
            &Box::new(signer.signer()),
            &Password::empty(),
            HashAlgorithm::Sha256,
            &entity[..],
        )
        .map_err(fail("The message could not be signed."))?;
        let armored = crlf_armor(&sig.to_armored_string(ArmorOptions::default()).map_err(fail("The message could not be signed."))?);
        out.extend_from_slice(
            format!(
                "Content-Type: multipart/signed; micalg=pgp-sha256;\r\n protocol=\"application/pgp-signature\"; boundary=\"{b}\"\r\n\r\n"
            )
            .as_bytes(),
        );
        out.extend_from_slice(b"This is an OpenPGP/MIME signed message (RFC 4880 and 3156)\r\n");
        out.extend_from_slice(format!("--{b}\r\n").as_bytes());
        out.extend_from_slice(&entity);
        out.extend_from_slice(format!("\r\n--{b}\r\n").as_bytes());
        out.extend_from_slice(
            b"Content-Type: application/pgp-signature; name=\"signature.asc\"\r\nContent-Description: OpenPGP digital signature\r\nContent-Disposition: attachment; filename=\"signature.asc\"\r\n\r\n",
        );
        out.extend_from_slice(armored.as_bytes());
        out.extend_from_slice(format!("--{b}--\r\n").as_bytes());
        return Ok(out);
    }

    let mut rng = keys::rng();
    let mut builder = MessageBuilder::from_bytes("", entity).seipd_v1(&mut rng, SymmetricKeyAlgorithm::AES256);
    let mut add = |key: &SignedPublicKey, hidden: bool| -> Result<()> {
        let missing = || Error::invalid(format!("The key {} cannot encrypt.", keys::fingerprint(&key.primary_key)));
        match keys::encryption_keys(key).ok_or_else(missing)? {
            EncryptTo::Subkeys(subs) => {
                for s in subs {
                    if hidden {
                        builder.encrypt_to_key_anonymous(keys::rng(), &s.key).map_err(fail("The message could not be encrypted."))?;
                    } else {
                        builder.encrypt_to_key(keys::rng(), &s.key).map_err(fail("The message could not be encrypted."))?;
                    }
                }
            }
            EncryptTo::Primary(k) => {
                if hidden {
                    builder.encrypt_to_key_anonymous(keys::rng(), &k.primary_key).map_err(fail("The message could not be encrypted."))?;
                } else {
                    builder.encrypt_to_key(keys::rng(), &k.primary_key).map_err(fail("The message could not be encrypted."))?;
                }
            }
        }
        Ok(())
    };
    for key in &p.encrypt_to {
        add(key, false)?;
    }
    for key in &p.hidden {
        add(key, true)?;
    }
    let signer = match p.sign {
        Some(key) => Some(keys::signing_key(key).ok_or_else(|| Error::invalid("This key cannot sign."))?),
        None => None,
    };
    if let Some(s) = &signer {
        builder.sign(s.signer(), Password::empty(), HashAlgorithm::Sha256);
    }
    let armored =
        crlf_armor(&builder.to_armored_string(&mut rng, ArmorOptions::default()).map_err(fail("The message could not be encrypted."))?);
    out.extend_from_slice(
        format!("Content-Type: multipart/encrypted;\r\n protocol=\"application/pgp-encrypted\"; boundary=\"{b}\"\r\n\r\n").as_bytes(),
    );
    out.extend_from_slice(b"This is an OpenPGP/MIME encrypted message (RFC 4880 and 3156)\r\n");
    out.extend_from_slice(format!("--{b}\r\n").as_bytes());
    out.extend_from_slice(
        b"Content-Type: application/pgp-encrypted\r\nContent-Description: PGP/MIME version identification\r\n\r\nVersion: 1\r\n\r\n",
    );
    out.extend_from_slice(format!("--{b}\r\n").as_bytes());
    out.extend_from_slice(
        b"Content-Type: application/octet-stream; name=\"encrypted.asc\"\r\nContent-Description: OpenPGP encrypted message\r\nContent-Disposition: inline; filename=\"encrypted.asc\"\r\n\r\n",
    );
    out.extend_from_slice(armored.as_bytes());
    out.extend_from_slice(format!("--{b}--\r\n").as_bytes());
    Ok(out)
}

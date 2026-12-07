//! OpenPGP round trips with keys made here: PGP/MIME (RFC 3156) signing and
//! encryption, inline blocks, wrong passphrases, unknown and bad
//! signatures, tampering, Autocrypt, the keyring's auto-lock and WKD
//! against a local stub.

use std::io::Cursor;
use std::sync::{Arc, LazyLock};
use std::time::Duration;

use base64::Engine;
use pgp::composed::{ArmorOptions, CleartextSignedMessage, Deserializable, MessageBuilder, SignedPublicKey, SignedSecretKey};
use pgp::crypto::hash::HashAlgorithm;
use pgp::crypto::sym::SymmetricKeyAlgorithm;
use pgp::types::Password;

use super::keys::{self, EncryptTo};
use super::mime::{self, Context, Decrypt, KnownKey, OwnKey, Protect};
use super::{Decryption, Keyring, SignatureState, autocrypt, wkd};
use crate::error::ErrorKind;

const PASSPHRASE: &str = "correct horse battery";

struct Party {
    email: &'static str,
    locked: SignedSecretKey,
    unlocked: SignedSecretKey,
    public: SignedPublicKey,
}

fn party(name: &str, email: &'static str) -> Party {
    let locked = keys::generate(name, email, PASSPHRASE).unwrap();
    let unlocked = keys::unlock(&locked, PASSPHRASE).unwrap();
    let public = locked.to_public_key();
    Party { email, locked, unlocked, public }
}

static ALICE: LazyLock<Party> = LazyLock::new(|| party("Alice", "alice@lowmail.test"));
static BOB: LazyLock<Party> = LazyLock::new(|| party("Bob", "bob@lowmail.test"));
static MALLORY: LazyLock<Party> = LazyLock::new(|| party("Mallory", "mallory@example.com"));

const SECRET_WORD: &str = "zanzibarquokka";

fn plain_message(from: &str, to: &str) -> Vec<u8> {
    format!(
        "From: {from}\r\nTo: {to}\r\nSubject: Plans\r\nDate: Mon, 7 Dec 2026 10:00:00 +0000\r\nMessage-ID: <plans@lowmail.test>\r\n\
         MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n\
         The {SECRET_WORD} meets at noon.\r\n-- \r\nAlice\r\n"
    )
    .into_bytes()
}

/// Runs `f` as `me` reading (its key unlocked or not), knowing `known`.
fn reading<R>(me: Option<&Party>, unlocked: bool, known: &[&Party], f: impl FnOnce(&Context<'_>) -> R) -> R {
    let lookup = |ids: &[String]| -> Vec<KnownKey> {
        known
            .iter()
            .filter(|p| keys::key_ids(&p.public).iter().any(|k| ids.contains(k)))
            .map(|p| KnownKey { key: p.public.clone(), source: "import".into() })
            .collect()
    };
    let own = me
        .map(|p| OwnKey {
            fingerprint: keys::fingerprint(&p.locked.primary_key),
            key_ids: keys::key_ids(&p.public),
            unlocked: unlocked.then_some(&p.unlocked),
        })
        .into_iter()
        .collect();
    f(&Context { own, lookup: &lookup })
}

fn signed_by(sender: &Party, raw: &[u8]) -> Vec<u8> {
    mime::protect(raw, &Protect { sign: Some(&sender.unlocked), encrypt_to: Vec::new(), hidden: Vec::new(), autocrypt: None }).unwrap()
}

fn text(raw: &[u8]) -> String {
    String::from_utf8_lossy(raw).into_owned()
}

#[test]
fn keys_are_generated_locked_and_need_their_passphrase() {
    let alice = &*ALICE;
    assert!(keys::fully_locked(&alice.locked), "secret parts are stored encrypted (S2K)");
    assert!(!keys::fully_locked(&alice.unlocked));
    assert!(keys::can_encrypt(&alice.public));
    assert!(keys::signing_key(&alice.unlocked).is_some());
    assert_eq!(keys::emails(&alice.public), vec!["alice@lowmail.test".to_string()]);
    assert!(matches!(keys::encryption_keys(&alice.public), Some(EncryptTo::Subkeys(s)) if s.len() == 1));

    let err = keys::unlock(&alice.locked, "not the passphrase").unwrap_err();
    assert_eq!(err.kind, ErrorKind::Auth);
    assert!(keys::generate("Short", "short@lowmail.test", "short").is_err(), "passphrases of 8 characters at least");

    // The armored export stays locked and reads back to the same key.
    let armored = keys::armor_secret(&alice.locked).unwrap();
    let back = keys::read_secret(&armored).unwrap();
    assert!(keys::fully_locked(&back));
    assert_eq!(keys::fingerprint(&back.primary_key), keys::fingerprint(&alice.locked.primary_key));
    assert!(keys::unlock(&back, PASSPHRASE).is_ok());

    // An unprotected key gets a passphrase before it is kept.
    let mut bare = alice.unlocked.clone();
    assert!(!keys::fully_locked(&bare));
    keys::lock(&mut bare, "another passphrase").unwrap();
    assert!(keys::fully_locked(&bare));
    assert!(keys::unlock(&bare, PASSPHRASE).is_err());
    assert!(keys::unlock(&bare, "another passphrase").is_ok());

    // The public key reads back; a private block is read as its public part.
    let public = keys::armor_public(&alice.public).unwrap();
    assert!(!public.contains("PRIVATE"));
    assert_eq!(keys::read_public(public.as_bytes()).unwrap().primary_key, alice.public.primary_key);
    assert_eq!(keys::read_public_many(armored.as_bytes()).unwrap().len(), 1);
    assert!(keys::read_public(b"not a key").is_err());
}

#[test]
fn signed_messages_follow_rfc_3156_and_verify() {
    let (alice, bob, mallory) = (&*ALICE, &*BOB, &*MALLORY);
    let raw = plain_message(alice.email, bob.email);
    let signed = signed_by(alice, &raw);
    let s = text(&signed);

    // Outer headers stay outside, the content headers move into the signed part.
    let (head, _) = mime::split_head(&signed);
    let head = text(head);
    assert!(head.contains("Subject: Plans\r\n"));
    assert!(head.contains("Content-Type: multipart/signed; micalg=pgp-sha256;\r\n protocol=\"application/pgp-signature\""));
    assert!(!head.contains("text/plain"));
    assert!(!head.contains("Content-Transfer-Encoding"));
    let parsed = mail_parser::MessageParser::new().parse(&signed).unwrap();
    let parts: Vec<_> = parsed.root_part().children().collect();
    assert_eq!(parts.len(), 2);
    assert!(parts[0].is_content_type("text", "plain"));
    assert!(parts[1].is_content_type("application", "pgp-signature"));
    assert!(text(&parts[1].decoded()).starts_with("-----BEGIN PGP SIGNATURE-----"));
    assert!(s.contains(SECRET_WORD), "signing does not hide the text");
    assert!(mime::has_pgp(&signed));
    assert!(!mime::is_encrypted(&signed));

    // Verified by a reader who knows the key; on any line breaks.
    let opened = reading(Some(bob), true, &[alice], |ctx| mime::open(&signed, ctx, Some(alice.email)));
    let info = opened.info.unwrap();
    let sig = info.signature.unwrap();
    assert_eq!(sig.state, SignatureState::Verified);
    assert_eq!(sig.fingerprint, Some(keys::fingerprint(&alice.public.primary_key)));
    assert_eq!(sig.signer.as_deref(), Some("Alice <alice@lowmail.test>"));
    assert!(!info.encrypted);
    assert!(opened.raw.is_none(), "a signed message is shown as it is");
    let lf = s.replace("\r\n", "\n").into_bytes();
    let again = reading(Some(bob), true, &[alice], |ctx| mime::open(&lf, ctx, Some(alice.email)));
    assert_eq!(again.info.unwrap().signature.unwrap().state, SignatureState::Verified);

    // Another sender's address: good signature, but not theirs.
    let other = reading(Some(bob), true, &[alice], |ctx| mime::open(&signed, ctx, Some(mallory.email)));
    assert_eq!(other.info.unwrap().signature.unwrap().state, SignatureState::Mismatch);

    // An unknown signer.
    let unknown = reading(Some(bob), true, &[mallory], |ctx| mime::open(&signed, ctx, Some(alice.email)));
    let sig = unknown.info.unwrap().signature.unwrap();
    assert_eq!(sig.state, SignatureState::UnknownKey);
    assert!(sig.key_id.is_some());
    assert!(sig.fingerprint.is_none());

    // Tampered text.
    let tampered = s.replace("meets at noon", "meets at nine").into_bytes();
    let bad = reading(Some(bob), true, &[alice], |ctx| mime::open(&tampered, ctx, Some(alice.email)));
    assert_eq!(bad.info.unwrap().signature.unwrap().state, SignatureState::Bad);

    // Signed by Mallory's key while claiming Alice's id: bad, never verified.
    let forged = signed_by(mallory, &raw);
    let forged = reading(Some(bob), true, &[alice, mallory], |ctx| mime::open(&forged, ctx, Some(alice.email)));
    assert_eq!(forged.info.unwrap().signature.unwrap().state, SignatureState::Mismatch);
}

#[test]
fn encrypted_messages_follow_rfc_3156_and_decrypt() {
    let (alice, bob, mallory) = (&*ALICE, &*BOB, &*MALLORY);
    let raw = plain_message(alice.email, bob.email);
    let sealed = mime::protect(
        &raw,
        &Protect { sign: Some(&alice.unlocked), encrypt_to: vec![&bob.public, &alice.public], hidden: Vec::new(), autocrypt: None },
    )
    .unwrap();
    let s = text(&sealed);
    assert!(!s.contains(SECRET_WORD), "nothing of the text is left in the clear");
    assert!(!s.contains("text/plain"), "nor its content type");
    assert!(s.contains("Subject: Plans\r\n"));
    let parsed = mail_parser::MessageParser::new().parse(&sealed).unwrap();
    let ct = parsed.root_part().content_type().unwrap();
    assert_eq!((ct.ctype(), ct.subtype()), ("multipart", Some("encrypted")));
    assert_eq!(ct.attribute("protocol"), Some("application/pgp-encrypted"));
    let parts: Vec<_> = parsed.root_part().children().collect();
    assert_eq!(parts.len(), 2);
    assert!(parts[0].is_content_type("application", "pgp-encrypted"));
    assert_eq!(text(&parts[0].decoded()).trim(), "Version: 1");
    assert!(parts[1].is_content_type("application", "octet-stream"));
    assert!(text(&parts[1].decoded()).starts_with("-----BEGIN PGP MESSAGE-----"));
    assert!(mime::is_encrypted(&sealed) && mime::is_mime_encrypted(&sealed));

    // Bob decrypts and sees Alice's signature.
    let opened = reading(Some(bob), true, &[alice], |ctx| mime::open(&sealed, ctx, Some(alice.email)));
    let info = opened.info.unwrap();
    assert!(info.encrypted && !info.inline);
    assert_eq!(info.decryption, Some(Decryption::Decrypted));
    assert_eq!(info.signature.unwrap().state, SignatureState::Verified);
    let shown = text(&opened.raw.unwrap());
    assert!(shown.contains(SECRET_WORD));
    assert!(shown.contains("Subject: Plans"));
    let message = crate::mime::parse_message(shown.as_bytes(), "INBOX", 1, Default::default(), &Default::default()).unwrap();
    assert!(message.text.unwrap().contains(SECRET_WORD));

    // Alice reads her own Sent copy.
    let own = reading(Some(alice), true, &[], |ctx| mime::open(&sealed, ctx, Some(alice.email)));
    assert_eq!(own.info.unwrap().decryption, Some(Decryption::Decrypted));

    // Locked: nothing decrypted, the key to unlock is named.
    let locked = reading(Some(bob), false, &[alice], |ctx| mime::open(&sealed, ctx, Some(alice.email)));
    let info = locked.info.unwrap();
    assert_eq!(info.decryption, Some(Decryption::Locked));
    assert_eq!(info.keys, vec![keys::fingerprint(&bob.locked.primary_key)]);
    assert!(locked.raw.is_none());

    // Not for Mallory.
    let other = reading(Some(mallory), true, &[alice], |ctx| mime::open(&sealed, ctx, Some(alice.email)));
    assert_eq!(other.info.unwrap().decryption, Some(Decryption::NoKey));
    assert!(other.raw.is_none());

    // Encrypted without a signature.
    let unsigned =
        mime::protect(&raw, &Protect { sign: None, encrypt_to: vec![&bob.public], hidden: Vec::new(), autocrypt: None }).unwrap();
    let opened = reading(Some(bob), true, &[alice], |ctx| mime::open(&unsigned, ctx, Some(alice.email)));
    let info = opened.info.unwrap();
    assert_eq!(info.decryption, Some(Decryption::Decrypted));
    assert!(info.signature.is_none());
}

#[test]
fn hidden_recipients_are_not_named() {
    let (alice, bob) = (&*ALICE, &*BOB);
    let raw = plain_message(alice.email, "someone@example.com");
    let sealed =
        mime::protect(&raw, &Protect { sign: None, encrypt_to: vec![&alice.public], hidden: vec![&bob.public], autocrypt: None }).unwrap();
    let opened = reading(Some(bob), true, &[], |ctx| mime::open(&sealed, ctx, Some(alice.email)));
    assert_eq!(opened.info.unwrap().decryption, Some(Decryption::Decrypted));
    let bob_ids = keys::key_ids(&bob.public);
    let armored = mail_parser::MessageParser::new().parse(&sealed).unwrap().root_part().children().nth(1).unwrap().decoded().into_owned();
    let (message, _) = pgp::composed::Message::from_armor(Cursor::new(&armored)).unwrap();
    let pgp::composed::Message::Encrypted { esk, .. } = &message else { panic!("encrypted") };
    let named: Vec<String> = esk
        .iter()
        .filter_map(|e| match e {
            pgp::composed::Esk::PublicKeyEncryptedSessionKey(p) => p.id().ok().map(keys::key_id_hex),
            _ => None,
        })
        .collect();
    assert_eq!(named.len(), 2);
    assert!(named.iter().all(|id| !bob_ids.contains(id)), "Bcc keys are anonymous");
}

#[test]
fn tampered_ciphertext_is_refused() {
    let (alice, bob) = (&*ALICE, &*BOB);
    let mut rng = keys::rng();
    let mut builder = MessageBuilder::from_bytes("", format!("The {SECRET_WORD} is safe.").into_bytes())
        .seipd_v1(&mut rng, SymmetricKeyAlgorithm::AES256);
    let Some(EncryptTo::Subkeys(subs)) = keys::encryption_keys(&bob.public) else { panic!("subkey") };
    builder.encrypt_to_key(keys::rng(), &subs[0].key).unwrap();
    let mut binary = builder.to_vec(&mut rng).unwrap();
    let good = reading(Some(bob), true, &[alice], |ctx| mime::decrypt(&binary, ctx, None));
    assert!(matches!(good, Decrypt::Done { ref plaintext, .. } if text(plaintext).contains(SECRET_WORD)));
    let at = binary.len() - 30;
    binary[at] ^= 0x55;
    let bad = reading(Some(bob), true, &[alice], |ctx| mime::decrypt(&binary, ctx, None));
    assert!(matches!(bad, Decrypt::Failed(_)), "the integrity check (MDC) fails");
}

#[test]
fn inline_blocks_decrypt_and_verify() {
    let (alice, bob, mallory) = (&*ALICE, &*BOB, &*MALLORY);
    // An inline encrypted and signed block, as older clients send.
    let mut rng = keys::rng();
    let mut builder = MessageBuilder::from_bytes("", format!("The {SECRET_WORD} is inline.\r\n").into_bytes())
        .seipd_v1(&mut rng, SymmetricKeyAlgorithm::AES256);
    let Some(EncryptTo::Subkeys(subs)) = keys::encryption_keys(&bob.public) else { panic!("subkey") };
    builder.encrypt_to_key(keys::rng(), &subs[0].key).unwrap();
    let signer = keys::signing_key(&alice.unlocked).unwrap();
    builder.sign(signer.signer(), Password::empty(), HashAlgorithm::Sha256);
    let block = builder.to_armored_string(&mut rng, ArmorOptions::default()).unwrap();
    let raw = format!(
        "From: {}\r\nTo: {}\r\nSubject: Inline\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nHello Bob,\r\n\r\n{}\r\nBye\r\n",
        alice.email,
        bob.email,
        block.replace('\n', "\r\n").replace("\r\r\n", "\r\n")
    )
    .into_bytes();
    assert!(mime::is_encrypted(&raw) && !mime::is_mime_encrypted(&raw));
    let opened = reading(Some(bob), true, &[alice], |ctx| mime::open(&raw, ctx, Some(alice.email)));
    let info = opened.info.unwrap();
    assert!(info.encrypted && info.inline);
    assert_eq!(info.decryption, Some(Decryption::Decrypted));
    assert_eq!(info.signature.unwrap().state, SignatureState::Verified);
    let shown = opened.inline_text.unwrap();
    assert!(shown.contains("Hello Bob,") && shown.contains(SECRET_WORD) && shown.contains("Bye"));
    assert!(!shown.contains("BEGIN PGP"));
    let locked = reading(Some(bob), false, &[alice], |ctx| mime::open(&raw, ctx, Some(alice.email)));
    assert_eq!(locked.info.unwrap().decryption, Some(Decryption::Locked));
    assert!(locked.inline_text.is_none());

    // A cleartext signed text.
    let signed =
        CleartextSignedMessage::sign(keys::rng(), "Meet me at noon.\n- Alice", &alice.unlocked.primary_key, &Password::empty()).unwrap();
    let armored = signed.to_armored_string(ArmorOptions::default()).unwrap();
    let raw = format!("From: {}\r\nTo: {}\r\nSubject: Signed\r\n\r\n{armored}", alice.email, bob.email).into_bytes();
    assert!(mime::has_pgp(&raw) && !mime::is_encrypted(&raw));
    let opened = reading(Some(bob), true, &[alice], |ctx| mime::open(&raw, ctx, Some(alice.email)));
    let info = opened.info.unwrap();
    assert!(info.inline && !info.encrypted);
    assert_eq!(info.signature.unwrap().state, SignatureState::Verified);
    let shown = opened.inline_text.unwrap();
    assert!(shown.contains("Meet me at noon.") && !shown.contains("BEGIN PGP"));
    let unknown = reading(Some(bob), true, &[mallory], |ctx| mime::open(&raw, ctx, Some(alice.email)));
    assert_eq!(unknown.info.unwrap().signature.unwrap().state, SignatureState::UnknownKey);
    let tampered = text(&raw).replace("at noon", "at nine").into_bytes();
    let bad = reading(Some(bob), true, &[alice], |ctx| mime::open(&tampered, ctx, Some(alice.email)));
    assert_eq!(bad.info.unwrap().signature.unwrap().state, SignatureState::Bad);
}

#[test]
fn attachments_travel_inside_the_encrypted_part() {
    let (alice, bob) = (&*ALICE, &*BOB);
    let raw = format!(
        "From: {}\r\nTo: {}\r\nSubject: Files\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n\
         --b1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nSee attached.\r\n\
         --b1\r\nContent-Type: application/octet-stream; name=\"{SECRET_WORD}.bin\"\r\nContent-Disposition: attachment; filename=\"{SECRET_WORD}.bin\"\r\nContent-Transfer-Encoding: base64\r\n\r\nAAECAw==\r\n\
         --b1--\r\n",
        alice.email, bob.email
    )
    .into_bytes();
    let sealed =
        mime::protect(&raw, &Protect { sign: Some(&alice.unlocked), encrypt_to: vec![&bob.public], hidden: Vec::new(), autocrypt: None })
            .unwrap();
    assert!(!text(&sealed).contains(SECRET_WORD), "file names are hidden too");
    let opened = reading(Some(bob), true, &[alice], |ctx| mime::open(&sealed, ctx, Some(alice.email)));
    let shown = opened.raw.unwrap();
    let message = crate::mime::parse_message(&shown, "INBOX", 1, Default::default(), &Default::default()).unwrap();
    assert_eq!(message.attachments.len(), 1);
    assert_eq!(message.attachments[0].filename, format!("{SECRET_WORD}.bin"));
    assert!(message.text.unwrap().contains("See attached."));
}

#[test]
fn autocrypt_headers_carry_the_key() {
    let alice = &*ALICE;
    let keydata = keys::minimal_bytes(&alice.public, alice.email).unwrap();
    let field = autocrypt::header(alice.email, true, &keydata);
    let value = field.strip_prefix("Autocrypt:").unwrap().replace("\r\n", "");
    assert!(field.lines().all(|l| l.len() <= 78), "folded");
    let found = autocrypt::pick(std::slice::from_ref(&value), alice.email).unwrap();
    assert!(found.prefer_encrypt);
    let key = keys::read_public(&found.keydata).unwrap();
    assert_eq!(keys::fingerprint(&key.primary_key), keys::fingerprint(&alice.public.primary_key));
    assert!(keys::can_encrypt(&key));
    assert!(autocrypt::pick(std::slice::from_ref(&value), "someone@else.test").is_none(), "only the sender's own header counts");
    assert!(autocrypt::pick(&[value.clone(), value], alice.email).is_none(), "several headers: none");

    // Outgoing mail carries it outside the protected part.
    let raw = plain_message(alice.email, BOB.email);
    let out = mime::protect(
        &raw,
        &Protect { sign: Some(&alice.unlocked), encrypt_to: Vec::new(), hidden: Vec::new(), autocrypt: Some(field.clone()) },
    )
    .unwrap();
    assert!(text(&out).starts_with("Autocrypt: addr=alice@lowmail.test; prefer-encrypt=mutual; keydata="));
    let plain = mime::protect(&raw, &Protect { sign: None, encrypt_to: Vec::new(), hidden: Vec::new(), autocrypt: Some(field) }).unwrap();
    assert!(plain.ends_with(&raw));
    let b64 = base64::engine::general_purpose::STANDARD.encode(&keydata);
    assert!(text(&plain).replace("\r\n ", "").contains(&b64));
}

#[test]
fn the_keyring_locks_after_the_idle_time() {
    let ring = Arc::new(Keyring::default());
    let fp = keys::fingerprint(&ALICE.locked.primary_key);
    ring.insert(&fp, ALICE.unlocked.clone(), Some(Duration::from_millis(400)));
    assert!(ring.is_unlocked(&fp));
    std::thread::sleep(Duration::from_millis(250));
    assert!(ring.get(&fp).is_some(), "use restarts the idle time");
    std::thread::sleep(Duration::from_millis(250));
    assert!(ring.is_unlocked(&fp), "past the first 400 ms, used since");
    std::thread::sleep(Duration::from_millis(450));
    assert!(!ring.is_unlocked(&fp));
    assert!(ring.get(&fp).is_none());

    ring.insert(&fp, ALICE.unlocked.clone(), None);
    std::thread::sleep(Duration::from_millis(20));
    assert!(ring.is_unlocked(&fp), "no auto-lock: until the account closes");
    ring.lock(None);
    assert!(!ring.is_unlocked(&fp));
    assert!(!format!("{ring:?}").contains("Secret"), "Debug shows no key material");
}

/// A one-request HTTP stub answering each path from `routes`.
async fn stub(routes: Vec<(&'static str, u16, Vec<u8>)>) -> (String, tokio::task::JoinHandle<Vec<String>>) {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let base = format!("http://{}", listener.local_addr().unwrap());
    let count = routes.len();
    let handle = tokio::spawn(async move {
        let mut seen = Vec::new();
        for _ in 0..count {
            let (mut stream, _) = listener.accept().await.unwrap();
            let mut buf = Vec::new();
            let mut chunk = [0u8; 4096];
            while !buf.windows(4).any(|w| w == b"\r\n\r\n") {
                let n = stream.read(&mut chunk).await.unwrap();
                if n == 0 {
                    break;
                }
                buf.extend_from_slice(&chunk[..n]);
            }
            let line = text(&buf).lines().next().unwrap_or_default().to_string();
            let path = line.split(' ').nth(1).unwrap_or_default().to_string();
            let (status, body) =
                routes.iter().find(|(p, _, _)| path.starts_with(p)).map(|(_, s, b)| (*s, b.clone())).unwrap_or((404, Vec::new()));
            let head = format!("HTTP/1.1 {status} X\r\nContent-Length: {}\r\nConnection: close\r\n\r\n", body.len());
            stream.write_all(head.as_bytes()).await.unwrap();
            stream.write_all(&body).await.unwrap();
            let _ = stream.shutdown().await;
            seen.push(path);
        }
        seen
    });
    (base, handle)
}

#[tokio::test]
async fn wkd_tries_the_advanced_then_the_direct_address() {
    let key = keys::minimal_bytes(&BOB.public, BOB.email).unwrap();
    let (base, server) = stub(vec![("/advanced", 404, Vec::new()), ("/direct", 200, key.clone())]).await;
    let urls = [url::Url::parse(&format!("{base}/advanced?l=bob")).unwrap(), url::Url::parse(&format!("{base}/direct?l=bob")).unwrap()];
    let got = wkd::fetch_from(&urls, crate::unsubscribe::Guard::LOCAL_TEST).await.unwrap().unwrap();
    assert_eq!(got, key);
    assert_eq!(server.await.unwrap(), vec!["/advanced?l=bob".to_string(), "/direct?l=bob".to_string()]);
    assert_eq!(keys::fingerprint(&keys::read_public(&got).unwrap().primary_key), keys::fingerprint(&BOB.public.primary_key));

    // Nothing published: no key, no error.
    let (base, server) = stub(vec![("/a", 404, Vec::new()), ("/b", 404, Vec::new())]).await;
    let urls = [url::Url::parse(&format!("{base}/a")).unwrap(), url::Url::parse(&format!("{base}/b")).unwrap()];
    assert!(wkd::fetch_from(&urls, crate::unsubscribe::Guard::LOCAL_TEST).await.unwrap().is_none());
    server.await.unwrap();

    // The strict guard (the one the app uses) refuses plain HTTP and local addresses.
    let err = wkd::fetch_from(&urls[..1], crate::unsubscribe::Guard::STRICT).await.unwrap_err();
    assert_eq!(err.kind, ErrorKind::Invalid);
}

#[test]
fn signed_entities_inside_encryption_are_checked() {
    // RFC 3156 section 6.1: sign first (multipart/signed), then encrypt.
    let (alice, bob) = (&*ALICE, &*BOB);
    let signed = signed_by(alice, &plain_message(alice.email, bob.email));
    let sealed =
        mime::protect(&signed, &Protect { sign: None, encrypt_to: vec![&bob.public], hidden: Vec::new(), autocrypt: None }).unwrap();
    let opened = reading(Some(bob), true, &[alice], |ctx| mime::open(&sealed, ctx, Some(alice.email)));
    let info = opened.info.unwrap();
    assert_eq!(info.decryption, Some(Decryption::Decrypted));
    assert_eq!(info.signature.unwrap().state, SignatureState::Verified);
    assert!(SignedSecretKey::from_armor_single(Cursor::new(b"garbage")).is_err());
}

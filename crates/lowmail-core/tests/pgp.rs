//! OpenPGP through the engine against the test server: keys over RPC,
//! sending signed and encrypted mail, reading it with the key locked and
//! unlocked, Autocrypt collection, and the local copy never keeping the
//! plaintext of encrypted mail.

use std::path::{Path, PathBuf};
use std::sync::Arc;

use lowmail_core::cache::CachePolicy;
use lowmail_core::model::*;
use lowmail_core::pgp::DraftPgp;
use lowmail_core::rpc::dispatch;
use lowmail_core::service::MailClient;
use lowmail_core::store::Store;
use serde_json::{Value, json};

const ALICE: &str = "alice@lowmail.test";
const BOB: &str = "bob@lowmail.test";
const PASSPHRASE: &str = "correct horse battery";
/// A word that appears only in encrypted bodies.
const SECRET_WORD: &str = "zanzibarquokka";
/// A word that appears only in plain bodies.
const PLAIN_WORD: &str = "ordinaryplatypus";

fn account(server: &lowmail_testserver::Server, email: &str, name: &str) -> AccountConfig {
    let ep = |addr: std::net::SocketAddr| Endpoint {
        host: addr.ip().to_string(),
        port: addr.port(),
        security: Security::None,
        accept_invalid_certs: false,
    };
    AccountConfig {
        id: email.into(),
        label: String::new(),
        name: name.into(),
        email: email.into(),
        username: email.into(),
        imap: ep(server.imap_addr()),
        smtp: ep(server.smtp_addr()),
        sieve: Some(ep(server.sieve_addr())),
        smtp_auth: true,
    }
}

async fn client(server: &lowmail_testserver::Server, email: &str, password: &str, name: &str, dir: Option<PathBuf>) -> Arc<MailClient> {
    let store = Arc::new(Store::memory().unwrap());
    let policy = CachePolicy { dir, default_on: true, wipe_on_close: false, offline_start: false };
    MailClient::connect_with(account(server, email, name), password.into(), store, email.into(), 2, Some(policy)).await.unwrap()
}

async fn generate(c: &Arc<MailClient>, email: &str, name: &str) -> String {
    let key = dispatch(c, "pgp.generate", json!({ "email": email, "name": name, "passphrase": PASSPHRASE })).await.unwrap();
    assert_eq!(key["unlocked"], true);
    assert_eq!(key["email"], email);
    key["fingerprint"].as_str().unwrap().to_string()
}

async fn exchange(from: &Arc<MailClient>, fingerprint: &str, to: &Arc<MailClient>) {
    let exported = dispatch(from, "pgp.exportPublic", json!({ "fingerprint": fingerprint })).await.unwrap();
    let armored = exported["armored"].as_str().unwrap();
    assert!(armored.contains("BEGIN PGP PUBLIC KEY BLOCK") && !armored.contains("PRIVATE"));
    let imported = dispatch(to, "pgp.importPublic", json!({ "armored": armored })).await.unwrap();
    assert_eq!(imported[0]["source"], "import");
}

fn draft(from: &str, to: &str, subject: &str, pgp: DraftPgp) -> Draft {
    Draft {
        from: Some(Address::new(None, from)),
        to: vec![Address::new(None, to)],
        subject: subject.into(),
        text: format!("The {} meets at noon.\n", if pgp.encrypt { SECRET_WORD } else { PLAIN_WORD }),
        pgp,
        ..Default::default()
    }
}

async fn newest(c: &Arc<MailClient>, folder: &str, subject: &str) -> u32 {
    let page = c.list(folder, 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    page.items.iter().find(|m| m.subject == subject).unwrap_or_else(|| panic!("\"{subject}\" in {folder}")).uid
}

async fn get(c: &Arc<MailClient>, folder: &str, uid: u32) -> Value {
    dispatch(c, "messages.get", json!({ "folder": folder, "uid": uid })).await.unwrap()
}

/// Every byte of every file under `dir`.
fn bytes_under(dir: &Path) -> Vec<u8> {
    let mut out = Vec::new();
    for entry in std::fs::read_dir(dir).unwrap().flatten() {
        let path = entry.path();
        if path.is_dir() {
            out.extend(bytes_under(&path));
        } else if let Ok(b) = std::fs::read(&path) {
            out.extend(b);
        }
    }
    out
}

fn contains(haystack: &[u8], needle: &str) -> bool {
    haystack.windows(needle.len()).any(|w| w == needle.as_bytes())
}

#[tokio::test]
async fn encrypted_mail_is_read_in_memory_and_never_kept_in_the_copy() {
    let server = lowmail_testserver::start(lowmail_testserver::Config { imap_port: 0, smtp_port: 0, sieve_port: 0, ..Default::default() })
        .await
        .unwrap();
    let dir = std::env::temp_dir().join(format!("lowmail-pgp-test-{}", uuid::Uuid::new_v4()));
    let alice = client(&server, ALICE, "alice", "Alice", Some(dir.clone())).await;
    let bob = client(&server, BOB, "bob", "Bob", None).await;
    let alice_fp = generate(&alice, ALICE, "Alice").await;
    let bob_fp = generate(&bob, BOB, "Bob").await;
    exchange(&alice, &alice_fp, &bob).await;
    exchange(&bob, &bob_fp, &alice).await;

    // Who can get encrypted mail.
    let ready = dispatch(&bob, "pgp.recipients", json!({ "from": BOB, "emails": [ALICE, "carol@example.com"] })).await.unwrap();
    assert_eq!(ready["ownKey"], true);
    assert_eq!(ready["unlocked"], true);
    assert_eq!(ready["missing"], json!(["carol@example.com"]));
    let to_carol = draft(BOB, "carol@example.com", "Nope", DraftPgp { sign: true, encrypt: true });
    let err = bob.send(to_carol.clone(), true).await.unwrap_err();
    assert_eq!(err.detail.as_deref(), Some("pgp-missing-keys"));
    assert!(err.message.contains("carol@example.com"));
    assert_eq!(bob.send_later(to_carol, true, i64::MAX).unwrap_err().detail.as_deref(), Some("pgp-missing-keys"));

    // Bob sends Alice a signed and encrypted message.
    let before = server.outbound().len();
    let sent = bob.send(draft(BOB, ALICE, "Secret plans", DraftPgp { sign: true, encrypt: true }), true).await.unwrap();
    assert!(sent.saved);
    assert_eq!(server.outbound().len(), before, "local delivery");
    // Bob's own Sent copy is encrypted too, and he can read it.
    let sent_uid = newest(&bob, "Sent", "Secret plans").await;
    let raw = bob.raw("Sent", sent_uid).await.unwrap();
    let raw_text = String::from_utf8_lossy(&raw);
    assert!(raw_text.contains("multipart/encrypted") && !raw_text.contains(SECRET_WORD));
    assert!(raw_text.contains("Autocrypt: addr=bob@lowmail.test;"));
    let own = get(&bob, "Sent", sent_uid).await;
    assert_eq!(own["pgp"]["decryption"], "decrypted");
    assert!(own["text"].as_str().unwrap().contains(SECRET_WORD));

    // Locked: Alice sees that it is encrypted, not what it says.
    dispatch(&alice, "pgp.lock", json!({})).await.unwrap();
    let uid = newest(&alice, "INBOX", "Secret plans").await;
    let locked = get(&alice, "INBOX", uid).await;
    assert_eq!(locked["pgp"]["encrypted"], true);
    assert_eq!(locked["pgp"]["decryption"], "locked");
    assert_eq!(locked["pgp"]["keys"], json!([alice_fp]));
    assert!(locked["text"].is_null() && locked["html"].is_null());
    let err =
        dispatch(&alice, "compose.prepare", json!({ "mode": "reply", "source": { "folder": "INBOX", "uid": uid } })).await.unwrap_err();
    assert_eq!(err.detail.as_deref(), Some("pgp-locked"));

    // A wrong passphrase, then the right one.
    let err = dispatch(&alice, "pgp.unlock", json!({ "passphrase": "not the passphrase" })).await.unwrap_err();
    assert_eq!(err.detail.as_deref(), Some("pgp-wrong-passphrase"));
    let status = dispatch(&alice, "pgp.unlock", json!({ "passphrase": PASSPHRASE })).await.unwrap();
    assert_eq!(status["keys"][0]["unlocked"], true);
    let open = get(&alice, "INBOX", uid).await;
    assert_eq!(open["pgp"]["decryption"], "decrypted");
    assert_eq!(open["pgp"]["signature"]["state"], "verified");
    assert_eq!(open["pgp"]["signature"]["fingerprint"], bob_fp.as_str());
    assert!(open["text"].as_str().unwrap().contains(SECRET_WORD));
    assert!(open["html"].as_str().unwrap().contains(SECRET_WORD), "through the same sanitizer");

    // Engine reads for itself (assistant, receipts) never decrypt.
    let internal = alice.message("INBOX", uid, false, false).await.unwrap();
    assert!(internal.text.is_none() && internal.html.is_none());
    assert!(internal.pgp.unwrap().encrypted);

    // A reply to an encrypted message starts encrypted.
    let reply = dispatch(&alice, "compose.prepare", json!({ "mode": "reply", "source": { "folder": "INBOX", "uid": uid } })).await.unwrap();
    assert_eq!(reply["pgp"]["encrypt"], true);
    assert!(
        reply["text"].as_str().unwrap_or_default().contains(SECRET_WORD)
            || reply["html"].as_str().unwrap_or_default().contains(SECRET_WORD)
    );

    // The local copy: kept as received (encrypted), never indexed.
    let local = alice.local().expect("a local copy");
    assert!(!local.has_text("INBOX", uid));
    let secret = Filter { text: SECRET_WORD.into(), scope: SearchScope::Body, ..Default::default() };
    assert!(alice.search_copy(&secret, 50).unwrap_or_default().is_empty());
    let filter = Filter { text: PLAIN_WORD.into(), scope: SearchScope::Body, ..Default::default() };
    // A plain message read the same way is indexed (the index works).
    let plain = bob.send(draft(BOB, ALICE, "Plain plans", DraftPgp::default()), true).await.unwrap();
    assert!(plain.saved);
    let plain_uid = newest(&alice, "INBOX", "Plain plans").await;
    get(&alice, "INBOX", plain_uid).await;
    assert!(local.has_text("INBOX", plain_uid));
    let hits = alice.search_copy(&filter, 50).unwrap();
    assert!(hits.iter().all(|h| h.uid != uid), "the encrypted one never matches");
    assert!(hits.iter().any(|h| h.uid == plain_uid));
    alice.close().await;
    drop(local);
    drop(alice);
    let on_disk = bytes_under(&dir);
    assert!(!on_disk.is_empty());
    // The plain message's text is in the copy; the decrypted one's is not.
    assert!(contains(&on_disk, PLAIN_WORD));
    assert!(!contains(&on_disk, SECRET_WORD));
    let _ = std::fs::remove_dir_all(&dir);
}

#[tokio::test]
async fn signed_mail_verifies_and_autocrypt_keys_are_collected() {
    let server = lowmail_testserver::start(lowmail_testserver::Config { imap_port: 0, smtp_port: 0, sieve_port: 0, ..Default::default() })
        .await
        .unwrap();
    let alice = client(&server, ALICE, "alice", "Alice", None).await;
    let bob = client(&server, BOB, "bob", "Bob", None).await;
    let alice_fp = generate(&alice, ALICE, "Alice").await;

    // Signed only, with no key exchanged: Bob learns Alice's key from the
    // Autocrypt header of her message and then verifies it.
    alice.send(draft(ALICE, BOB, "Signed hello", DraftPgp { sign: true, encrypt: false }), true).await.unwrap();
    let uid = newest(&bob, "INBOX", "Signed hello").await;
    let raw = bob.raw("INBOX", uid).await.unwrap();
    let raw_text = String::from_utf8_lossy(&raw);
    assert!(raw_text.contains("multipart/signed") && raw_text.contains("application/pgp-signature"));
    let m = get(&bob, "INBOX", uid).await;
    assert_eq!(m["pgp"]["encrypted"], false);
    assert_eq!(m["pgp"]["signature"]["state"], "verified");
    assert_eq!(m["pgp"]["signature"]["source"], "autocrypt");
    assert_eq!(m["pgp"]["signature"]["fingerprint"], alice_fp.as_str());
    assert!(m["attachments"].as_array().unwrap().is_empty(), "the signature part is not an attachment");
    let keys = dispatch(&bob, "pgp.publicKeys", json!({})).await.unwrap();
    assert_eq!(keys[0]["email"], ALICE);
    assert_eq!(keys[0]["source"], "autocrypt");
    assert_eq!(keys[0]["canEncrypt"], true);

    // Bob can now encrypt to Alice once he has a key himself.
    let ready = dispatch(&bob, "pgp.recipients", json!({ "from": BOB, "emails": [ALICE] })).await.unwrap();
    assert_eq!(ready["ownKey"], false);
    assert!(ready["missing"].as_array().unwrap().is_empty());
    let err = bob.send(draft(BOB, ALICE, "No key", DraftPgp { sign: true, encrypt: false }), true).await.unwrap_err();
    assert!(err.message.contains("no OpenPGP key"), "{err:?}");

    // A key Bob imported is never replaced by an Autocrypt header.
    let other = lowmail_core::pgp::keys::generate("Impostor", ALICE, PASSPHRASE).unwrap();
    let armored = lowmail_core::pgp::keys::armor_public(&other.to_public_key()).unwrap();
    dispatch(&bob, "pgp.importPublic", json!({ "armored": armored })).await.unwrap();
    alice.send(draft(ALICE, BOB, "Signed again", DraftPgp { sign: true, encrypt: false }), true).await.unwrap();
    let uid = newest(&bob, "INBOX", "Signed again").await;
    let m = get(&bob, "INBOX", uid).await;
    assert_eq!(m["pgp"]["signature"]["state"], "unknownKey", "the imported key did not sign it");
    let keys = dispatch(&bob, "pgp.publicKeys", json!({})).await.unwrap();
    assert_eq!(keys[0]["source"], "import");

    // Locking and settings.
    let status = dispatch(&alice, "pgp.lock", json!({ "fingerprint": alice_fp })).await.unwrap();
    assert_eq!(status["keys"][0]["unlocked"], false);
    let err = alice.send(draft(ALICE, BOB, "Locked", DraftPgp { sign: true, encrypt: false }), true).await.unwrap_err();
    assert_eq!(err.detail.as_deref(), Some("pgp-locked"));
    let saved = dispatch(&alice, "pgp.saveSettings", json!({ "settings": { "signAll": true, "autoLockMinutes": 99999 } })).await.unwrap();
    assert_eq!(saved["settings"]["signAll"], true);
    assert_eq!(saved["settings"]["autoLockMinutes"], 24 * 60);
    let fresh = dispatch(&alice, "compose.prepare", json!({ "mode": "new" })).await.unwrap();
    assert_eq!(fresh["pgp"]["sign"], true);
    let scheduled = draft(ALICE, BOB, "Later", DraftPgp { sign: true, encrypt: false });
    let err = dispatch(&alice, "scheduled.create", json!({ "draft": scheduled, "sendAt": chrono_now() + 3_600_000 })).await.unwrap_err();
    assert_eq!(err.detail.as_deref(), Some("pgp-scheduled"));

    // The public key as an attachment.
    let upload = dispatch(&alice, "pgp.attachPublicKey", json!({ "email": ALICE })).await.unwrap();
    assert_eq!(upload["contentType"], "application/pgp-keys");
    assert!(upload["filename"].as_str().unwrap().starts_with("OpenPGP_0x"));
}

fn chrono_now() -> i64 {
    std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).unwrap().as_millis() as i64
}

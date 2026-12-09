//! The OpenPGP demo material of the test server (`lowmail-testserver`,
//! `src/pgp_demo/`): made once by the ignored test below, checked by the
//! others against the seeded demo mailbox.
//!
//! To make it again (new keys, new messages):
//! `cargo test -p lowmail-core --test pgp_demo -- --ignored make_demo_material`

use std::path::Path;
use std::sync::Arc;

use lowmail_core::model::*;
use lowmail_core::pgp::keys::{self, EncryptTo};
use lowmail_core::pgp::mime::{self, Protect};
use lowmail_core::pgp::{autocrypt, keys::rng};
use pgp::composed::{ArmorOptions, MessageBuilder};
use pgp::crypto::hash::HashAlgorithm;
use pgp::crypto::sym::SymmetricKeyAlgorithm;
use pgp::types::Password;

/// For the demo only: documented in the README.
const DEMO_PASSPHRASE: &str = "lowmail-demo";

/// The protected entity of a message made by `mime::protect`: its
/// `Content-*` header fields and body (the seed adds the other headers).
fn entity_of(raw: &[u8]) -> String {
    let (head, body) = mime::split_head(raw);
    let mut out = String::new();
    for field in mime::header_fields(head) {
        if String::from_utf8_lossy(field).to_ascii_lowercase().starts_with("content-") {
            out.push_str(&String::from_utf8_lossy(field));
        }
    }
    out.push_str("\r\n");
    out.push_str(&String::from_utf8_lossy(body));
    lf(&out)
}

fn lf(text: &str) -> String {
    text.replace("\r\n", "\n")
}

fn crlf(text: &str) -> String {
    lf(text).replace('\n', "\r\n")
}

const OUTER: &str = "From: Bob <bob@lowmail.test>\nTo: Alice <alice@lowmail.test>\nSubject: demo\nMIME-Version: 1.0\n";

const ENCRYPTED_ENTITY: &str = "Content-Type: multipart/mixed; boundary=\"pgp-demo-mixed\"

--pgp-demo-mixed
Content-Type: text/plain; charset=utf-8
Content-Transfer-Encoding: 8bit

Oi Alice,

Segue o plano do projeto Aurora, só para você. O orçamento está no anexo.

- Fase 1: protótipo até sexta
- Fase 2: testes com três clientes
- Código da sala: 4417

Abraços,
Bob

--pgp-demo-mixed
Content-Type: text/csv; charset=utf-8; name=\"orcamento-aurora.csv\"
Content-Disposition: attachment; filename=\"orcamento-aurora.csv\"
Content-Transfer-Encoding: 8bit

item;valor
protótipo;12000
testes;8000

--pgp-demo-mixed--
";

const SIGNED_ENTITY: &str = "Content-Type: text/plain; charset=utf-8
Content-Transfer-Encoding: quoted-printable

Oi Alice,

Notas da reuni=C3=A3o de hoje:

- Deploy na quinta, 10h
- Revis=C3=A3o de seguran=C3=A7a com a equipe de infraestrutura

Esta mensagem est=C3=A1 assinada com a minha chave OpenPGP.

Bob
";

const INLINE_TEXT: &str = "Alice,\n\nA senha do Wi-Fi do escritório novo é aurora-2026.\n\nBob\n";

#[test]
#[ignore = "writes the demo material of the test server; run by hand"]
fn make_demo_material() {
    let dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("../lowmail-testserver/src/pgp_demo");
    std::fs::create_dir_all(&dir).unwrap();
    let write = |name: &str, text: &str| std::fs::write(dir.join(name), lf(text)).unwrap();

    let alice = keys::generate("Alice", "alice@lowmail.test", DEMO_PASSPHRASE).unwrap();
    let bob = keys::generate("Bob", "bob@lowmail.test", DEMO_PASSPHRASE).unwrap();
    let bob_plain = keys::unlock(&bob, DEMO_PASSPHRASE).unwrap();
    let (alice_public, bob_public) = (alice.to_public_key(), bob.to_public_key());
    write("alice.sec.asc", &keys::armor_secret(&alice).unwrap());
    write("bob.pub.asc", &keys::armor_public(&bob_public).unwrap());
    write(
        "bob.autocrypt.txt",
        &autocrypt::header("bob@lowmail.test", true, &keys::minimal_bytes(&bob_public, "bob@lowmail.test").unwrap()),
    );

    let raw = |entity: &str| crlf(&format!("{OUTER}{entity}")).into_bytes();
    let encrypted = mime::protect(
        &raw(ENCRYPTED_ENTITY),
        &Protect { sign: Some(&bob_plain), encrypt_to: vec![&alice_public, &bob_public], hidden: Vec::new(), autocrypt: None },
    )
    .unwrap();
    write("encrypted.eml", &entity_of(&encrypted));
    let signed = mime::protect(
        &raw(SIGNED_ENTITY),
        &Protect { sign: Some(&bob_plain), encrypt_to: Vec::new(), hidden: Vec::new(), autocrypt: None },
    )
    .unwrap();
    let signed = entity_of(&signed);
    write("signed.eml", &signed);
    assert!(signed.contains("quinta, 10h"));
    write("tampered.eml", &signed.replace("quinta, 10h", "sexta, 18h"));

    let mut random = rng();
    let mut builder = MessageBuilder::from_bytes("", crlf(INLINE_TEXT).into_bytes()).seipd_v1(&mut random, SymmetricKeyAlgorithm::AES256);
    for key in [&alice_public, &bob_public] {
        let Some(EncryptTo::Subkeys(subs)) = keys::encryption_keys(key) else { panic!("an encryption subkey") };
        builder.encrypt_to_key(rng(), &subs[0].key).unwrap();
    }
    let signer = keys::signing_key(&bob_plain).unwrap();
    builder.sign(signer.signer(), Password::empty(), HashAlgorithm::Sha256);
    write("inline.asc", &builder.to_armored_string(&mut random, ArmorOptions::default()).unwrap());
}

fn account(server: &lowmail_testserver::Server) -> AccountConfig {
    let ep = |addr: std::net::SocketAddr| Endpoint {
        host: addr.ip().to_string(),
        port: addr.port(),
        security: Security::None,
        accept_invalid_certs: false,
    };
    AccountConfig {
        id: "alice@lowmail.test".into(),
        label: String::new(),
        name: "Alice".into(),
        email: "alice@lowmail.test".into(),
        username: "alice@lowmail.test".into(),
        imap: ep(server.imap_addr()),
        smtp: ep(server.smtp_addr()),
        sieve: Some(ep(server.sieve_addr())),
        smtp_auth: true,
    }
}

#[tokio::test]
async fn the_demo_messages_open_with_the_demo_key() {
    use lowmail_core::rpc::dispatch;
    use lowmail_core::service::MailClient;
    use lowmail_testserver::pgp_demo;
    use serde_json::json;

    assert_eq!(pgp_demo::PASSPHRASE, DEMO_PASSPHRASE);
    let server = lowmail_testserver::start(lowmail_testserver::Config { imap_port: 0, smtp_port: 0, sieve_port: 0, ..Default::default() })
        .await
        .unwrap();
    let store = Arc::new(lowmail_core::store::Store::memory().unwrap());
    let c = MailClient::connect(account(&server), "alice".into(), store, "alice".into(), 1).await.unwrap();
    let err = dispatch(&c, "pgp.importSecret", json!({ "armored": pgp_demo::ALICE_SECRET_KEY, "passphrase": "wrong passphrase" }))
        .await
        .unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Auth, "nothing kept with a wrong passphrase");
    assert!(dispatch(&c, "pgp.status", json!({})).await.unwrap()["keys"].as_array().unwrap().is_empty());
    let key = dispatch(&c, "pgp.importSecret", json!({ "armored": pgp_demo::ALICE_SECRET_KEY, "passphrase": pgp_demo::PASSPHRASE }))
        .await
        .unwrap();
    assert_eq!(key["unlocked"], true);

    let page = c.list("INBOX", 0, 200, &Sort::default(), &Filter::default()).await.unwrap();
    let uid = |subject: &str| page.items.iter().find(|m| m.subject == subject).unwrap_or_else(|| panic!("{subject}")).uid;
    let get = |uid: u32| {
        let c = c.clone();
        async move { dispatch(&c, "messages.get", json!({ "folder": "INBOX", "uid": uid })).await.unwrap() }
    };

    let m = get(uid("Plano do projeto Aurora (criptografado)")).await;
    assert_eq!(m["pgp"]["decryption"], "decrypted");
    assert_eq!(m["pgp"]["signature"]["state"], "verified", "Bob's key came with the Autocrypt header");
    assert_eq!(m["pgp"]["signature"]["source"], "autocrypt");
    assert!(m["text"].as_str().unwrap().contains("projeto Aurora"));
    assert_eq!(m["attachments"][0]["filename"], "orcamento-aurora.csv");
    let csv =
        c.attachment("INBOX", uid("Plano do projeto Aurora (criptografado)"), m["attachments"][0]["part"].as_str().unwrap()).await.unwrap();
    assert!(String::from_utf8_lossy(&csv.2).contains("protótipo;12000"));

    let m = get(uid("Notas da reunião (assinada)")).await;
    assert_eq!(m["pgp"]["signature"]["state"], "verified");
    assert!(m["text"].as_str().unwrap().contains("Deploy na quinta"));
    let m = get(uid("Notas da reunião (alterada)")).await;
    assert_eq!(m["pgp"]["signature"]["state"], "bad");
    let m = get(uid("Senha do Wi-Fi (PGP inline)")).await;
    assert_eq!(m["pgp"]["inline"], true);
    assert_eq!(m["pgp"]["decryption"], "decrypted");
    assert_eq!(m["pgp"]["signature"]["state"], "verified");
    assert!(m["text"].as_str().unwrap().contains("aurora-2026"));

    let key_uid = uid("Minha chave pública OpenPGP");
    let m = get(key_uid).await;
    let part = m["attachments"][0]["part"].as_str().unwrap();
    let imported = dispatch(&c, "pgp.importAttachment", json!({ "folder": "INBOX", "uid": key_uid, "part": part })).await.unwrap();
    assert_eq!(imported[0]["email"], "bob@lowmail.test");
    assert_eq!(imported[0]["source"], "attachment");

    // Locked again: the encrypted message keeps its secret.
    dispatch(&c, "pgp.lock", json!({})).await.unwrap();
    let m = get(uid("Plano do projeto Aurora (criptografado)")).await;
    assert_eq!(m["pgp"]["decryption"], "locked");
    assert!(m["text"].is_null());
    assert!(m["attachments"].as_array().unwrap().is_empty());
}

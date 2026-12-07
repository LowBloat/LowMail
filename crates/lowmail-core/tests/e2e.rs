//! The engine against a real (in-memory) IMAP/SMTP/ManageSieve server.

use std::sync::Arc;
use std::time::Duration;

use lowmail_core::compose::QuoteStyle;
use lowmail_core::model::*;
use lowmail_core::rpc::dispatch;
use lowmail_core::service::{FlagChange, MailClient};
use lowmail_core::sieve;
use lowmail_core::store::Store;
use serde_json::json;

fn account(server: &lowmail_testserver::Server, email: &str) -> AccountConfig {
    let ep = |addr: std::net::SocketAddr| Endpoint {
        host: addr.ip().to_string(),
        port: addr.port(),
        security: Security::None,
        accept_invalid_certs: false,
    };
    AccountConfig {
        id: email.into(),
        label: String::new(),
        name: "Alice".into(),
        email: email.into(),
        username: email.into(),
        imap: ep(server.imap_addr()),
        smtp: ep(server.smtp_addr()),
        sieve: Some(ep(server.sieve_addr())),
        smtp_auth: true,
    }
}

async fn setup() -> (lowmail_testserver::Server, Arc<MailClient>) {
    let server = lowmail_testserver::start(lowmail_testserver::Config { imap_port: 0, smtp_port: 0, sieve_port: 0, ..Default::default() })
        .await
        .unwrap();
    let store = Arc::new(Store::memory().unwrap());
    let client =
        MailClient::connect(account(&server, "alice@lowmail.test"), "alice".into(), store, "alice@lowmail.test".into(), 3).await.unwrap();
    (server, client)
}

#[tokio::test]
async fn wrong_password_is_auth_error() {
    let server = lowmail_testserver::start(lowmail_testserver::Config { imap_port: 0, smtp_port: 0, sieve_port: 0, ..Default::default() })
        .await
        .unwrap();
    let store = Arc::new(Store::memory().unwrap());
    let err = MailClient::connect(account(&server, "alice@lowmail.test"), "nope".into(), store, "x".into(), 1).await.err().unwrap();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Auth);
}

#[tokio::test]
async fn folders_list_read_and_flags() {
    let (_server, c) = setup().await;
    let folders = c.folders(true).await.unwrap();
    let role = |r| folders.iter().find(|f| f.role == Some(r)).map(|f| f.path.clone());
    assert_eq!(role(FolderRole::Inbox).as_deref(), Some("INBOX"));
    assert_eq!(role(FolderRole::Sent).as_deref(), Some("Sent"));
    assert_eq!(role(FolderRole::Trash).as_deref(), Some("Trash"));
    let rel = folders.iter().find(|f| f.display_path == "Projetos/Relatórios").expect("decoded UTF-7 folder");
    assert_eq!(rel.depth, 1);
    let inbox = folders.iter().find(|f| f.path == "INBOX").unwrap();
    assert!(inbox.total >= 50 && inbox.unread > 0);

    let page = c.list("INBOX", 0, 20, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(page.total, inbox.total);
    assert_eq!(page.items.len(), 20);
    for w in page.items.windows(2) {
        assert!(w[0].date >= w[1].date, "newest first: {} {} / {} {}", w[0].subject, w[0].date, w[1].subject, w[1].date);
    }
    assert!(page.items.iter().all(|m| !m.from.is_empty()));

    // Every message parses (encrypted ones show no body until decrypted).
    for uid in page.uids.iter().take(60) {
        let m = c.message("INBOX", *uid, false, false).await.unwrap();
        let encrypted = m.pgp.as_ref().is_some_and(|p| p.encrypted);
        assert!(m.html.is_some() || m.text.is_some() || encrypted, "uid {uid} has a body");
    }

    let first = page.items.iter().find(|m| !m.flags.seen).expect("an unread message");
    let m = c.message("INBOX", first.uid, false, true).await.unwrap();
    assert!(m.summary.flags.seen);
    c.set_flags("INBOX", &[first.uid], &FlagChange { seen: Some(false), flagged: Some(true), ..Default::default() }).await.unwrap();
    let again = c.summaries("INBOX", &[first.uid]).await.unwrap();
    assert!(!again[0].flags.seen && again[0].flags.flagged);

    // Search.
    let found = c
        .list("INBOX", 0, 50, &Sort::default(), &Filter { text: "relatório".into(), scope: SearchScope::Everything, ..Default::default() })
        .await
        .unwrap();
    assert!(found.total >= 1, "UTF-8 search finds messages");
    let unread = c.list("INBOX", 0, 500, &Sort::default(), &Filter { unread: true, ..Default::default() }).await.unwrap();
    assert!(unread.items.iter().all(|m| !m.flags.seen));
    let everywhere = c.search_all(&Filter { text: "a".into(), ..Default::default() }).await.unwrap();
    assert!(everywhere.iter().any(|m| m.folder != "INBOX"));

    // Sorting by subject.
    let by_subject = c.list("INBOX", 0, 30, &Sort { field: SortField::Subject, descending: false }, &Filter::default()).await.unwrap();
    assert_eq!(by_subject.items.len(), 30);
}

#[tokio::test]
async fn attachments_inline_images_and_remote_content() {
    let (_server, c) = setup().await;
    let page = c.list("INBOX", 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
    let with_files = page.items.iter().filter(|m| m.has_attachments).collect::<Vec<_>>();
    assert!(!with_files.is_empty());
    let mut saw_pdf = false;
    for s in with_files {
        let m = c.message("INBOX", s.uid, false, false).await.unwrap();
        for a in m.attachments.iter().filter(|a| !a.inline) {
            let (name, ct, bytes) = c.attachment("INBOX", s.uid, &a.part).await.unwrap();
            assert_eq!(name, a.filename);
            assert_eq!(bytes.len() as u64, a.size);
            if ct == "application/pdf" {
                assert!(bytes.starts_with(b"%PDF"));
                saw_pdf = true;
            }
        }
    }
    assert!(saw_pdf);
    let mut saw_remote = false;
    let mut saw_cid = false;
    for uid in &page.uids {
        let m = c.message("INBOX", *uid, false, false).await.unwrap();
        let html = m.html.unwrap_or_default();
        assert!(!html.to_lowercase().contains("<script"));
        if m.remote_content {
            saw_remote = true;
            assert!(!html.contains("src=\"https://"), "remote images blocked");
            let allowed = c.message("INBOX", *uid, true, false).await.unwrap();
            assert!(allowed.html.unwrap().contains("https://"));
        }
        if html.contains("data:image/") && m.attachments.iter().any(|a| a.inline) {
            saw_cid = true;
        }
    }
    assert!(saw_remote && saw_cid);
}

#[tokio::test]
async fn move_delete_archive_junk() {
    let (_server, c) = setup().await;
    let page = c.list("INBOX", 0, 10, &Sort::default(), &Filter::default()).await.unwrap();
    let uids: Vec<u32> = page.uids[..4].to_vec();
    let total = page.total;
    c.move_messages("INBOX", &uids[..1], "Projetos/Clientes").await.unwrap();
    c.delete_messages("INBOX", &uids[1..2], false).await.unwrap();
    c.archive("INBOX", &uids[2..3]).await.unwrap();
    c.junk("INBOX", &uids[3..4], true).await.unwrap();
    let after = c.list("INBOX", 0, 10, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(after.total, total - 4);
    let trash = c.list("Trash", 0, 100, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(trash.total >= 1);
    // Deleting inside Trash removes for good.
    c.delete_messages("Trash", &trash.uids, false).await.unwrap();
    assert_eq!(c.list("Trash", 0, 10, &Sort::default(), &Filter::default()).await.unwrap().total, 0);
    let junk = c.list("Junk", 0, 100, &Sort::default(), &Filter::default()).await.unwrap();
    let back = junk.uids[0];
    c.junk("Junk", &[back], false).await.unwrap();
    assert_eq!(c.list("INBOX", 0, 10, &Sort::default(), &Filter::default()).await.unwrap().total, total - 3);
}

#[tokio::test]
async fn folder_management() {
    let (_server, c) = setup().await;
    let path = c.create_folder(None, "Notas fiscais").await.unwrap();
    assert_eq!(path, "Notas fiscais");
    let child = c.create_folder(Some(path.clone()), "2026").await.unwrap();
    assert_eq!(child, "Notas fiscais/2026");
    let renamed = c.rename_folder(&path, "Faturas", None).await.unwrap();
    let folders = c.folders(false).await.unwrap();
    assert!(folders.iter().any(|f| f.path == "Faturas/2026"), "children follow the rename");
    c.delete_folder(&renamed).await.unwrap();
    let folders = c.folders(false).await.unwrap();
    assert!(!folders.iter().any(|f| f.path.starts_with("Faturas")));
    assert!(c.delete_folder("INBOX").await.is_err());
}

#[tokio::test]
async fn compose_reply_send_and_drafts() {
    let (server, c) = setup().await;
    let page = c.list("INBOX", 0, 5, &Sort::default(), &Filter::default()).await.unwrap();
    let original = &page.items[0];
    let source = MessageRef { folder: "INBOX".into(), uid: original.uid };
    let mut draft = c.prepare(ComposeMode::Reply, Some(source.clone()), true, &QuoteStyle::default()).await.unwrap();
    assert!(draft.subject.starts_with("Re: "));
    assert_eq!(draft.to[0].email, original.from[0].email);
    draft.to = vec![Address::new(Some("Bob".into()), "bob@lowmail.test"), Address::new(None, "someone@example.com")];
    draft.bcc = vec![Address::new(None, "hidden@example.com")];
    draft.html = Some(format!("<p>Obrigado!</p>{}", draft.html.unwrap_or_default()));
    let up = c.add_upload("notas.txt", "text/plain", b"linha 1\nlinha 2".to_vec()).unwrap();
    draft.attachments.push(DraftAttachment {
        source: AttachmentSource::Upload { id: up.id.clone() },
        filename: up.filename,
        content_type: up.content_type,
        size: up.size,
        inline: false,
        content_id: None,
    });

    // Save as draft, then save again: one draft remains.
    let saved = c.save_draft(draft.clone()).await.unwrap();
    assert!(saved.draft_ref.is_some());
    let saved2 = c.save_draft(saved.clone()).await.unwrap();
    let drafts = c.list("Drafts", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(drafts.items.iter().filter(|m| m.subject == draft.subject).count(), 1);
    // Reopen the draft.
    let reopened = c.prepare(ComposeMode::Draft, saved2.draft_ref.clone(), true, &QuoteStyle::default()).await.unwrap();
    assert_eq!(reopened.subject, draft.subject);
    assert_eq!(reopened.bcc.len(), 1);
    assert_eq!(reopened.attachments.len(), 1);
    assert_eq!(reopened.source.as_ref().map(|s| s.uid), Some(original.uid));

    let result = c.send(reopened, true).await.unwrap();
    assert!(result.saved, "{:?}", result.warnings);
    // Remote recipients went out, Bcc only in the envelope.
    let out = server.outbound();
    let sent = out.last().unwrap();
    assert!(sent.rcpt.iter().any(|r| r == "someone@example.com"));
    assert!(sent.rcpt.iter().any(|r| r == "hidden@example.com"));
    assert!(!String::from_utf8_lossy(&sent.raw).contains("hidden@example.com"));
    // Bob received it.
    let bob = MailClient::connect(account(&server, "bob@lowmail.test"), "bob".into(), Arc::new(Store::memory().unwrap()), "bob".into(), 1)
        .await
        .unwrap();
    let bob_inbox = bob.list("INBOX", 0, 10, &Sort::default(), &Filter::default()).await.unwrap();
    let got = bob.message("INBOX", bob_inbox.items[0].uid, false, false).await.unwrap();
    assert_eq!(got.summary.subject, draft.subject);
    assert_eq!(got.attachments.iter().filter(|a| !a.inline).count(), 1);
    assert_eq!(got.summary.in_reply_to, original.message_id);
    // Sent copy keeps Bcc, the draft is gone and the original is answered.
    let sent_folder = c.list("Sent", 0, 5, &Sort::default(), &Filter::default()).await.unwrap();
    let copy = c.message("Sent", sent_folder.items[0].uid, false, false).await.unwrap();
    assert_eq!(copy.bcc[0].email, "hidden@example.com");
    let drafts = c.list("Drafts", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(drafts.items.iter().all(|m| m.subject != draft.subject));
    assert!(c.summaries("INBOX", &[original.uid]).await.unwrap()[0].flags.answered);
    // Recipients were collected for suggestions.
    assert!(!c.store().suggest(c.owner(), "bob", 5).unwrap().is_empty());
}

#[tokio::test]
async fn forward_keeps_attachments() {
    let (_server, c) = setup().await;
    let page = c.list("INBOX", 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
    let with_files = page.items.iter().find(|m| m.has_attachments).unwrap();
    let source = MessageRef { folder: "INBOX".into(), uid: with_files.uid };
    let fwd = c.prepare(ComposeMode::Forward, Some(source.clone()), true, &QuoteStyle::default()).await.unwrap();
    assert!(fwd.subject.starts_with("Fwd: "));
    assert!(!fwd.attachments.is_empty());
    let as_file = c.prepare(ComposeMode::ForwardAttachment, Some(source), true, &QuoteStyle::default()).await.unwrap();
    assert_eq!(as_file.attachments[0].content_type, "message/rfc822");
}

#[tokio::test]
async fn filters_round_trip() {
    let (server, c) = setup().await;
    let mut state = c.filters().await.unwrap();
    assert!(state.extensions.iter().any(|e| e == "fileinto"));
    state.filters.rules.push(sieve::Rule {
        id: "1".into(),
        name: "Boletos".into(),
        enabled: true,
        match_all: true,
        conditions: vec![sieve::Condition {
            field: sieve::Field::Subject,
            header: String::new(),
            op: sieve::Op::Contains,
            value: "boleto".into(),
        }],
        actions: vec![sieve::Action::Move { folder: "Projetos/Clientes".into() }],
        stop: true,
    });
    state.filters.vacation = sieve::Vacation { enabled: true, subject: "Ausente".into(), body: "Volto logo".into(), ..Default::default() };
    c.save_filters(&state.filters).await.unwrap();
    let scripts = server.sieve_scripts("alice@lowmail.test");
    assert!(scripts.iter().any(|(name, _, active)| name == "lowmail" && *active));
    let back = c.filters().await.unwrap();
    assert_eq!(back.filters.rules[0].name, "Boletos");
    assert!(back.filters.vacation.enabled);
}

#[tokio::test]
async fn rpc_and_events() {
    let (server, c) = setup().await;
    let folders = dispatch(&c, "folders.list", json!({})).await.unwrap();
    assert!(folders.as_array().unwrap().len() > 5);
    let list = dispatch(&c, "messages.list", json!({ "folder": "INBOX", "limit": 5 })).await.unwrap();
    assert_eq!(list["items"].as_array().unwrap().len(), 5);
    let err = dispatch(&c, "nope", json!({})).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::NotFound);
    dispatch(&c, "settings.set", json!({ "settings": { "layout": "rows" } })).await.unwrap();
    assert_eq!(dispatch(&c, "settings.get", json!({})).await.unwrap()["layout"], "rows");
    let quota = dispatch(&c, "quota.get", json!({})).await.unwrap();
    assert!(quota["limit"].as_u64().unwrap() > 0);
    let saved = dispatch(&c, "contacts.save", json!({ "contact": { "name": "Ana", "emails": ["ana@example.com"] } })).await.unwrap();
    assert!(!saved["id"].as_str().unwrap().is_empty());
    let imported =
        dispatch(&c, "contacts.import", json!({ "text": "BEGIN:VCARD\r\nFN:Zé\r\nEMAIL:ze@example.com\r\nEND:VCARD\r\n" })).await.unwrap();
    assert_eq!(imported["added"], 1);

    // New mail arrives while watching.
    let mut events = c.subscribe();
    c.start_watching();
    tokio::time::sleep(Duration::from_millis(500)).await;
    server.deliver("alice@lowmail.test", "INBOX", b"From: Carol <carol@example.com>\r\nTo: alice@lowmail.test\r\nSubject: Novidade\r\nDate: Mon, 26 Oct 2026 10:00:00 -0300\r\nMessage-ID: <new1@example.com>\r\n\r\nOi!\r\n", &[]);
    let event = tokio::time::timeout(Duration::from_secs(10), async {
        loop {
            if let Ok(MailEvent::NewMail { latest, .. }) = events.recv().await {
                return latest;
            }
        }
    })
    .await
    .expect("a new-mail event");
    assert_eq!(event[0].subject, "Novidade");
    c.close().await;
}

#[tokio::test]
async fn trust_signals() {
    let (server, c) = setup().await;
    let page = c.list("INBOX", 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
    let uid_of = |id: &str| page.items.iter().find(|m| m.message_id.as_deref() == Some(id)).map(|m| m.uid).expect(id);

    // DMARC fail, under a forged "pass" from another server.
    let m = c.message("INBOX", uid_of("trust-dmarc.seed@lowmail.test"), false, false).await.unwrap();
    let auth = m.trust.auth.as_ref().expect("trusted Authentication-Results");
    assert_eq!(auth.server, "mx.lowmail.test");
    assert_eq!(auth.verdict, AuthVerdict::Fail);
    assert_eq!(auth.dmarc.as_ref().unwrap().result, AuthResult::Fail);
    assert_eq!(auth.spf.as_ref().unwrap().details, vec!["smtp.mailfrom=bancoroxo.example"]);
    assert_eq!(m.trust.warnings, vec![TrustWarning::NotAuthenticated]);

    // Display name with another address; replies go elsewhere.
    let m = c.message("INBOX", uid_of("trust-display.seed@lowmail.test"), false, false).await.unwrap();
    assert_eq!(
        m.trust.warnings,
        vec![TrustWarning::DisplayNameAddress {
            shown: "suporte@bancoroxo.example".into(),
            actual: "atendimento@central-roxo.example".into()
        }]
    );
    assert_eq!(m.trust.reply_to_domain.as_deref(), Some("gmail.example"));
    // SPF passes for the real sender's domain, but "verified" would vouch
    // for the address in the name.
    assert_eq!(m.trust.auth.as_ref().unwrap().verdict, AuthVerdict::Partial);

    // A lookalike of the account's own domain, authenticated as itself.
    let m = c.message("INBOX", uid_of("trust-lookalike.seed@lowmail.test"), false, false).await.unwrap();
    assert_eq!(m.trust.warnings, vec![TrustWarning::Lookalike { domain: "1owmail.test".into(), imitates: "lowmail.test".into() }]);
    assert_eq!(m.trust.auth.as_ref().unwrap().verdict, AuthVerdict::Partial);

    // A deceptive link, marked in the HTML; the honest one is not.
    let m = c.message("INBOX", uid_of("trust-link.seed@lowmail.test"), false, false).await.unwrap();
    assert_eq!(m.trust.link_mismatches, 1);
    assert!(m.trust.warnings.is_empty());
    let html = m.html.unwrap();
    assert!(html.contains("data-lm-link-host=\"arquivos.example\""), "{html}");
    assert_eq!(html.matches("data-lm-link-host").count(), 1);
    // The mark stays in the reading pane: forwards and edits drop it.
    let source = MessageRef { folder: "INBOX".into(), uid: uid_of("trust-link.seed@lowmail.test") };
    for mode in [ComposeMode::Forward, ComposeMode::EditAsNew] {
        let draft = c.prepare(mode, Some(source.clone()), true, &QuoteStyle::default()).await.unwrap();
        let html = draft.html.unwrap();
        assert!(html.contains("arquivos.example") && !html.contains("data-lm-link-host"), "{html}");
    }

    // Tracking pixels, blocked even when images are shown.
    let m = c.message("INBOX", uid_of("trust-tracker.seed@lowmail.test"), false, false).await.unwrap();
    assert_eq!((m.trust.trackers, m.trust.blocked_images), (2, 3));
    assert!(m.trust.warnings.is_empty() && m.trust.reply_to_domain.is_none());
    let shown = c.message("INBOX", uid_of("trust-tracker.seed@lowmail.test"), true, false).await.unwrap();
    assert_eq!((shown.trust.trackers, shown.trust.blocked_images), (2, 0));
    let html = shown.html.unwrap();
    assert!(html.contains("https://img.lojaexemplo.example/black-friday.jpg"));
    assert!(!html.contains("sendgrid") && !html.contains("px.gif"), "{html}");

    // An ordinary message has no signals.
    let plain = c.message("INBOX", uid_of("simple0.seed@lowmail.test"), false, false).await.unwrap();
    assert!(plain.trust.auth.is_none() && plain.trust.warnings.is_empty() && plain.trust.link_mismatches == 0);

    // Contacts teach the engine which domains the user knows.
    dispatch(&c, "contacts.save", json!({ "contact": { "name": "Banco", "emails": ["fatura@bank.example"] } })).await.unwrap();
    server.deliver(
        "alice@lowmail.test",
        "INBOX",
        b"From: Bank <alerts@bnak.example>\r\nTo: alice@lowmail.test\r\nSubject: Conta bloqueada\r\nDate: Mon, 26 Oct 2026 10:00:00 -0300\r\nMessage-ID: <bnak@bnak.example>\r\n\r\nClique aqui.\r\n",
        &[],
    );
    let page = c.list("INBOX", 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
    let uid = page.items.iter().find(|m| m.message_id.as_deref() == Some("bnak@bnak.example")).unwrap().uid;
    let value = dispatch(&c, "messages.get", json!({ "folder": "INBOX", "uid": uid })).await.unwrap();
    assert_eq!(value["trust"]["warnings"][0], json!({ "kind": "lookalike", "domain": "bnak.example", "imitates": "bank.example" }));
    assert_eq!(value["trust"]["auth"], serde_json::Value::Null);
    assert_eq!(value["trust"]["linkMismatches"], 0);

    // A forged From in a domain without DMARC: SPF and DKIM pass, but for
    // the attacker's own domain. Not "verified".
    server.deliver(
        "alice@lowmail.test",
        "INBOX",
        b"Authentication-Results: mx.lowmail.test; spf=pass smtp.mailfrom=bounce@evil.example; dkim=pass header.d=evil.example; dmarc=none header.from=empresa.com.br\r\nFrom: Diretor <diretor@empresa.com.br>\r\nTo: alice@lowmail.test\r\nSubject: Pagamento urgente\r\nDate: Mon, 26 Oct 2026 11:00:00 -0300\r\nMessage-ID: <spoof@evil.example>\r\n\r\nPague hoje.\r\n",
        &[],
    );
    let page = c.list("INBOX", 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
    let uid = page.items.iter().find(|m| m.message_id.as_deref() == Some("spoof@evil.example")).unwrap().uid;
    let m = c.message("INBOX", uid, false, false).await.unwrap();
    assert_eq!(m.trust.auth.as_ref().unwrap().verdict, AuthVerdict::Partial);
}

#[tokio::test]
async fn conversation_and_image_previews() {
    let (_server, c) = setup().await;
    let page = c.list("INBOX", 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
    // The seeded reply thread: some message with References.
    let reply = page.items.iter().find(|m| !m.references.is_empty()).expect("a reply in the seed");
    let thread = c.thread("INBOX", reply.uid).await.unwrap();
    assert!(thread.len() >= 2, "conversation found: {}", thread.len());
    assert!(thread.windows(2).all(|w| w[0].date <= w[1].date), "oldest first");
    // A message without links has no conversation.
    let alone = page.items.iter().find(|m| m.references.is_empty() && m.in_reply_to.is_none()).unwrap();
    let t = c.thread("INBOX", alone.uid).await.unwrap();
    assert!(t.is_empty() || t.iter().any(|m| m.uid == alone.uid));

    let mut previewed = false;
    for m in page.items.iter().filter(|m| m.has_attachments) {
        let full = c.message("INBOX", m.uid, false, false).await.unwrap();
        for a in full.attachments.iter().filter(|a| a.content_type.starts_with("image/") && a.content_type != "image/svg+xml") {
            let url = c.attachment_data("INBOX", m.uid, &a.part).await.unwrap();
            assert!(url.starts_with("data:image/"));
            previewed = true;
        }
        if let Some(pdf) = full.attachments.iter().find(|a| a.content_type == "application/pdf") {
            assert!(c.attachment_data("INBOX", m.uid, &pdf.part).await.is_err());
        }
    }
    assert!(previewed, "the seed has image attachments");
}

#[tokio::test]
async fn groups_and_quick_filters() {
    let (_server, c) = setup().await;
    for (name, email) in [("Ana", "ana@example.com"), ("Bia", "bia@example.com")] {
        dispatch(&c, "contacts.save", json!({ "contact": { "name": name, "emails": [email], "groups": ["Equipe"] } })).await.unwrap();
    }
    let sug = dispatch(&c, "compose.suggest", json!({ "query": "equ" })).await.unwrap();
    assert_eq!(sug[0]["email"], "group:Equipe");
    let members = dispatch(&c, "contacts.groupMembers", json!({ "group": "Equipe" })).await.unwrap();
    assert_eq!(members.as_array().unwrap().len(), 2);

    let unanswered = c.list("INBOX", 0, 500, &Sort::default(), &Filter { unanswered: true, ..Default::default() }).await.unwrap();
    assert!(unanswered.total > 0 && unanswered.items.iter().all(|m| !m.flags.answered));
    let answered = c.list("INBOX", 0, 500, &Sort::default(), &Filter { answered: true, ..Default::default() }).await.unwrap();
    let all = c.list("INBOX", 0, 1, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(answered.total + unanswered.total, all.total);
}

#[tokio::test]
async fn moves_can_be_undone() {
    let (_server, c) = setup().await;
    let page = c.list("INBOX", 0, 3, &Sort::default(), &Filter::default()).await.unwrap();
    let total = page.total;
    let moved = c.delete_messages("INBOX", &page.uids[..2], false).await.unwrap().expect("moved to Trash");
    assert_eq!(moved.folder, "Trash");
    assert_eq!(moved.uids.len(), 2, "COPYUID tells the new UIDs");
    c.move_messages(&moved.folder, &moved.uids, "INBOX").await.unwrap();
    assert_eq!(c.list("INBOX", 0, 1, &Sort::default(), &Filter::default()).await.unwrap().total, total);
    assert!(c.delete_messages("INBOX", &page.uids[2..3], true).await.unwrap().is_none());
}

#[tokio::test]
async fn reused_connection_sees_new_messages() {
    let (server, _) = setup().await;
    // One connection only, so the same session keeps Trash selected.
    let one =
        MailClient::connect(account(&server, "alice@lowmail.test"), "alice".into(), Arc::new(Store::memory().unwrap()), "x".into(), 1)
            .await
            .unwrap();
    let before = one.list("Trash", 0, 10, &Sort::default(), &Filter::default()).await.unwrap().total;
    server.deliver("alice@lowmail.test", "Trash", b"From: a@example.com\r\nSubject: late\r\n\r\nx\r\n", &[]);
    assert_eq!(one.list("Trash", 0, 10, &Sort::default(), &Filter::default()).await.unwrap().total, before + 1);
    // And the folder actions that check the count work on it.
    one.empty_folder("Trash").await.unwrap();
    assert_eq!(one.list("Trash", 0, 10, &Sort::default(), &Filter::default()).await.unwrap().total, 0);
}

/// MXRoute dropped an idle pooled connection and the copy in Sent was lost:
/// saving must reconnect, and never store the message twice.
#[tokio::test]
async fn saves_survive_dropped_connections() {
    let (server, c) = setup().await;
    c.list("Sent", 0, 1, &Sort::default(), &Filter::default()).await.unwrap();
    c.list("Drafts", 0, 1, &Sort::default(), &Filter::default()).await.unwrap();

    server.drop_connections();
    tokio::time::sleep(Duration::from_millis(100)).await;
    let mut draft = c.prepare(ComposeMode::New, None, true, &QuoteStyle::default()).await.unwrap();
    draft.to = vec![Address::new(None, "someone@example.com")];
    draft.subject = "Depois da queda".into();
    draft.html = Some("<p>Oi</p>".into());
    let saved = c.save_draft(draft).await.unwrap();
    assert!(saved.draft_ref.is_some());
    let drafts = c.list("Drafts", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(drafts.items.iter().filter(|m| m.subject == "Depois da queda").count(), 1);

    server.drop_connections();
    tokio::time::sleep(Duration::from_millis(100)).await;
    let result = c.send(saved, true).await.unwrap();
    assert!(result.saved, "{:?}", result.warnings);
    let sent = c.list("Sent", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(sent.items.iter().filter(|m| m.subject == "Depois da queda").count(), 1);
}

fn list_mail(subject: &str, id: &str, extra: &str) -> Vec<u8> {
    format!(
        "From: Lista Rust <rust@lists.example>\r\nTo: alice@lowmail.test\r\nSubject: {subject}\r\nMessage-ID: <{id}>\r\nDate: Mon, 2 Mar 2026 10:00:00 -0300\r\n{extra}Content-Type: text/plain; charset=utf-8\r\n\r\nOi\r\n"
    )
    .into_bytes()
}

#[tokio::test]
async fn unsubscribe_by_mail_is_sent_and_remembered() {
    let (server, c) = setup().await;
    let extra = "List-Id: Rust <rust.lists.example>\r\nList-Unsubscribe: <mailto:leave%2Brust@lists.example?subject=bye%20now&body=remove%20alice>, <https://lists.example/rust/u>\r\n";
    let uid = server.deliver("alice@lowmail.test", "INBOX", &list_mail("Lista 1", "l1@lists.example", extra), &[]);
    let m = c.message("INBOX", uid, false, false).await.unwrap();
    let info = m.unsubscribe_info.clone().expect("unsubscribe offered");
    assert_eq!(info.method, UnsubscribeMethod::Mail, "no List-Unsubscribe-Post: the e-mail, not the page");
    assert_eq!(info.target, "leave+rust@lists.example");
    assert_eq!(info.list, "list:rust.lists.example");
    assert_eq!(info.subject.as_deref(), Some("bye now"), "shown before sending");
    assert_eq!(info.body.as_deref(), Some("remove alice"));
    assert_eq!(info.unsubscribed_at, None);

    let before = server.outbound().len();
    let result = dispatch(&c, "messages.unsubscribe", json!({ "folder": "INBOX", "uid": uid })).await.unwrap();
    assert_eq!(result["method"], "mail");
    assert_eq!(result["target"], "leave+rust@lists.example");
    assert!(result["unsubscribedAt"].as_i64().is_some());

    // Sent through the account's SMTP server, from the account.
    let out = server.outbound();
    assert_eq!(out.len(), before + 1);
    let mail = out.last().unwrap();
    assert_eq!(mail.from, "alice@lowmail.test");
    assert_eq!(mail.rcpt, vec!["leave+rust@lists.example".to_string()]);
    let raw = String::from_utf8_lossy(&mail.raw);
    assert!(raw.contains("Subject: bye now"), "{raw}");
    assert!(raw.contains("remove alice"), "{raw}");
    assert!(raw.contains("To: <leave+rust@lists.example>") || raw.contains("To: leave+rust@lists.example"), "{raw}");
    // A copy in Sent; the list address is not collected for suggestions.
    let sent = c.list("Sent", 0, 20, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(sent.items.iter().any(|s| s.subject == "bye now"));
    assert!(c.store().suggest(c.owner(), "leave", 5).unwrap().is_empty());

    // Later messages of the same list show it.
    let later = server.deliver("alice@lowmail.test", "INBOX", &list_mail("Lista 2", "l2@lists.example", extra), &[]);
    let m = c.message("INBOX", later, false, false).await.unwrap();
    assert_eq!(m.unsubscribe_info.unwrap().unsubscribed_at, result["unsubscribedAt"].as_i64());
    // Another list of the same sender is a different list.
    let other = extra.replace("rust.lists.example", "go.lists.example");
    let uid = server.deliver("alice@lowmail.test", "INBOX", &list_mail("Lista Go", "g1@lists.example", &other), &[]);
    assert_eq!(c.message("INBOX", uid, false, false).await.unwrap().unsubscribe_info.unwrap().unsubscribed_at, None);

    // With "Keep a copy in Sent" off, the e-mail goes out and Sent is left
    // alone (the server may keep its own copy).
    let other = other.replace("subject=bye%20now", "subject=sair%20do%20go");
    let uid = server.deliver("alice@lowmail.test", "INBOX", &list_mail("Lista Go 2", "g2@lists.example", &other), &[]);
    let before = server.outbound().len();
    let result = dispatch(&c, "messages.unsubscribe", json!({ "folder": "INBOX", "uid": uid, "saveCopy": false })).await.unwrap();
    assert_eq!(result["method"], "mail");
    assert_eq!(server.outbound().len(), before + 1);
    assert!(String::from_utf8_lossy(&server.outbound().last().unwrap().raw).contains("Subject: sair do go"));
    let sent = c.list("Sent", 0, 20, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(!sent.items.iter().any(|s| s.subject == "sair do go"), "no copy in Sent");
}

/// An HTTPS server on localhost with a self-signed certificate: answers
/// one request per connection with each of `answers` in turn, and hands
/// back the request lines and bodies it read.
async fn https_server(answers: Vec<&'static str>) -> (u16, tokio::task::JoinHandle<Vec<(String, String)>>) {
    use rustls::pki_types::{CertificateDer, PrivateKeyDer, PrivatePkcs8KeyDer};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let cert = rcgen::generate_simple_self_signed(vec!["localhost".into()]).unwrap();
    let der = CertificateDer::from(cert.cert.der().to_vec());
    let key = PrivateKeyDer::Pkcs8(PrivatePkcs8KeyDer::from(cert.signing_key.serialize_der()));
    let config = rustls::ServerConfig::builder_with_provider(Arc::new(rustls::crypto::aws_lc_rs::default_provider()))
        .with_safe_default_protocol_versions()
        .unwrap()
        .with_no_client_auth()
        .with_single_cert(vec![der], key)
        .unwrap();
    let tls = tokio_rustls::TlsAcceptor::from(Arc::new(config));
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    let task = tokio::spawn(async move {
        let mut seen = Vec::new();
        for answer in answers {
            let (tcp, _) = listener.accept().await.unwrap();
            let mut stream = tls.accept(tcp).await.unwrap();
            let mut buf = Vec::new();
            let mut chunk = [0u8; 4096];
            let head_end = loop {
                let n = stream.read(&mut chunk).await.unwrap();
                assert!(n > 0, "request ended early");
                buf.extend_from_slice(&chunk[..n]);
                if let Some(p) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                    break p;
                }
            };
            let head = String::from_utf8_lossy(&buf[..head_end]).to_string();
            let length: usize = head
                .lines()
                .filter_map(|l| l.split_once(':'))
                .find(|(k, _)| k.trim().eq_ignore_ascii_case("content-length"))
                .map(|(_, v)| v.trim().parse().unwrap())
                .unwrap_or(0);
            let mut body = buf[head_end + 4..].to_vec();
            while body.len() < length {
                let n = stream.read(&mut chunk).await.unwrap();
                assert!(n > 0, "body ended early");
                body.extend_from_slice(&chunk[..n]);
            }
            seen.push((head.lines().next().unwrap_or_default().to_string(), String::from_utf8_lossy(&body).to_string()));
            stream.write_all(answer.as_bytes()).await.unwrap();
            let _ = stream.shutdown().await;
        }
        seen
    });
    (port, task)
}

#[tokio::test]
async fn unsubscribe_one_click_posts_and_falls_back() {
    let (server, c) = setup().await;
    // Production refuses localhost; the engine tests may reach it.
    c.allow_local_unsubscribe_for_tests();
    let (port, http) = https_server(vec![
        "HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
        "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
    ])
    .await;

    // One-click succeeds: the engine POSTs and remembers the list.
    let extra = format!(
        "List-Id: Semanal <semanal.local.example>\r\nList-Unsubscribe: <mailto:sair@lists.example>, <https://localhost:{port}/u/1?t=abc>\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n"
    );
    let uid = server.deliver("alice@lowmail.test", "INBOX", &list_mail("Semanal", "s1@local.example", &extra), &[]);
    let info = c.message("INBOX", uid, false, false).await.unwrap().unsubscribe_info.unwrap();
    assert_eq!(info.method, UnsubscribeMethod::OneClick);
    assert_eq!(info.target, "localhost");
    assert_eq!(info.alternatives.iter().map(|a| a.method).collect::<Vec<_>>(), [UnsubscribeMethod::Mail, UnsubscribeMethod::Browser]);
    let before = server.outbound().len();
    let result = dispatch(&c, "messages.unsubscribe", json!({ "folder": "INBOX", "uid": uid })).await.unwrap();
    assert_eq!(result["method"], "oneClick");
    assert_eq!(result["target"], "localhost");
    let at = result["unsubscribedAt"].as_i64().expect("remembered");
    assert_eq!(server.outbound().len(), before, "no e-mail for one-click");
    let later = server.deliver("alice@lowmail.test", "INBOX", &list_mail("Semanal 2", "s2@local.example", &extra), &[]);
    assert_eq!(c.message("INBOX", later, false, false).await.unwrap().unsubscribe_info.unwrap().unsubscribed_at, Some(at));
    assert_eq!(c.store().unsubscribed_at(c.owner(), "list:semanal.local.example").unwrap(), Some(at));

    // One-click refused by the sender: nothing remembered, and the other
    // ways the message offers still work.
    let extra = extra.replace("semanal.local.example", "diario.local.example");
    let uid = server.deliver("alice@lowmail.test", "INBOX", &list_mail("Diario", "d1@local.example", &extra), &[]);
    let err = dispatch(&c, "messages.unsubscribe", json!({ "folder": "INBOX", "uid": uid })).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Server, "{err:?}");
    assert_eq!(c.store().unsubscribed_at(c.owner(), "list:diario.local.example").unwrap(), None);
    let seen = http.await.unwrap();
    assert_eq!(seen.len(), 2);
    for (line, body) in &seen {
        assert_eq!(line, "POST /u/1?t=abc HTTP/1.1");
        assert_eq!(body, "List-Unsubscribe=One-Click");
    }

    let page = dispatch(&c, "messages.unsubscribe", json!({ "folder": "INBOX", "uid": uid, "method": "browser" })).await.unwrap();
    assert_eq!(page["method"], "browser");
    assert_eq!(page["url"], format!("https://localhost:{port}/u/1?t=abc"));
    assert!(page["unsubscribedAt"].is_null());

    let mail = dispatch(&c, "messages.unsubscribe", json!({ "folder": "INBOX", "uid": uid, "method": "mail" })).await.unwrap();
    assert_eq!(mail["method"], "mail");
    assert_eq!(mail["target"], "sair@lists.example");
    assert_eq!(server.outbound().last().unwrap().rcpt, vec!["sair@lists.example".to_string()]);
    assert_eq!(c.store().unsubscribed_at(c.owner(), "list:diario.local.example").unwrap(), mail["unsubscribedAt"].as_i64());

    // A way the message does not offer is refused.
    let page_only = server.deliver(
        "alice@lowmail.test",
        "INBOX",
        &list_mail("Pagina", "p1@local.example", "List-Unsubscribe: <https://pages.example/u>\r\n"),
        &[],
    );
    let err = dispatch(&c, "messages.unsubscribe", json!({ "folder": "INBOX", "uid": page_only, "method": "mail" })).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Invalid);
}

#[tokio::test]
async fn unsubscribe_one_click_refuses_local_targets_and_pages_are_handed_back() {
    let (server, c) = setup().await;
    let before = server.outbound().len();
    for target in ["https://127.0.0.1:9/u", "https://localhost:9/u", "https://[::1]/u", "https://169.254.169.254/latest/meta-data"] {
        let extra =
            format!("List-Unsubscribe: <{target}>, <mailto:leave@lists.example>\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n");
        let uid =
            server.deliver("alice@lowmail.test", "INBOX", &list_mail("Um clique", &format!("{}@x.example", uid_id(target)), &extra), &[]);
        let m = c.message("INBOX", uid, false, false).await.unwrap();
        assert_eq!(m.unsubscribe_info.as_ref().unwrap().method, UnsubscribeMethod::OneClick);
        let err = dispatch(&c, "messages.unsubscribe", json!({ "folder": "INBOX", "uid": uid })).await.unwrap_err();
        assert_eq!(err.kind, lowmail_core::ErrorKind::Invalid, "{target}: {err:?}");
        // Not remembered, and no e-mail sent in its place.
        let m = c.message("INBOX", uid, false, false).await.unwrap();
        assert_eq!(m.unsubscribe_info.unwrap().unsubscribed_at, None);
    }
    assert_eq!(server.outbound().len(), before);

    // A page only: handed back for the browser, nothing remembered.
    let extra = "List-Unsubscribe: <https://eventos-tech.example/preferencias?u=alice>\r\n";
    let page = server.deliver("alice@lowmail.test", "INBOX", &list_mail("Agenda", "page@x.example", extra), &[]);
    let result = dispatch(&c, "messages.unsubscribe", json!({ "folder": "INBOX", "uid": page })).await.unwrap();
    assert_eq!(result["method"], "browser");
    assert_eq!(result["url"], "https://eventos-tech.example/preferencias?u=alice");
    assert_eq!(result["target"], "eventos-tech.example");
    assert!(result["unsubscribedAt"].is_null());
    let m = c.message("INBOX", page, false, false).await.unwrap();
    assert_eq!(m.unsubscribe_info.unwrap().unsubscribed_at, None);

    // One-click with a public https URI and a List-Id.
    let extra = "List-Id: LowMail Semanal <semanal.lowmail-news.example>\r\nList-Unsubscribe: <mailto:sair@lowmail-news.example>, <https://lowmail-news.example/u/1>\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n";
    let semanal = server.deliver("alice@lowmail.test", "INBOX", &list_mail("Semanal", "semanal@x.example", extra), &[]);
    let info = c.message("INBOX", semanal, false, false).await.unwrap().unsubscribe_info.unwrap();
    assert_eq!(info.method, UnsubscribeMethod::OneClick);
    assert_eq!(info.target, "lowmail-news.example");
    assert_eq!(info.list, "list:semanal.lowmail-news.example");

    // Messages without the header cannot be unsubscribed from.
    let plain = server.deliver("alice@lowmail.test", "INBOX", &list_mail("Sem lista", "plain@x.example", ""), &[]);
    let err = dispatch(&c, "messages.unsubscribe", json!({ "folder": "INBOX", "uid": plain })).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Invalid);
}

fn uid_id(target: &str) -> String {
    target.chars().filter(|c| c.is_ascii_alphanumeric()).collect()
}

// ---- search operators ----

fn query(q: Query) -> Filter {
    Filter { query: Some(q), ..Default::default() }
}

async fn found(c: &MailClient, q: Query) -> std::collections::BTreeSet<u32> {
    c.list("INBOX", 0, 500, &Sort::default(), &query(q)).await.unwrap().uids.into_iter().collect()
}

fn not(q: Query) -> Query {
    Query::Not { term: Box::new(q) }
}

#[tokio::test]
async fn search_operators() {
    use std::collections::BTreeSet;
    let (_server, c) = setup().await;
    let all = c.list("INBOX", 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(all.items.len() as u32, all.total, "the whole inbox in one page");
    let every: BTreeSet<u32> = all.uids.iter().copied().collect();
    let pick = |f: &dyn Fn(&MessageSummary) -> bool| all.items.iter().filter(|m| f(m)).map(|m| m.uid).collect::<BTreeSet<u32>>();

    // has:attachment matches the rows with a paperclip, alone, negated and inside OR.
    let with_files = pick(&|m| m.has_attachments);
    assert!(!with_files.is_empty() && with_files.len() < every.len());
    assert_eq!(found(&c, Query::HasAttachment).await, with_files);
    // Layouts outside multipart/mixed: Apple Mail's alternative > mixed, a single-part image.
    for subject in ["Orçamento no corpo do e-mail", "Foto do quadro"] {
        let m = all.items.iter().find(|m| m.subject == subject).expect(subject);
        assert!(m.has_attachments && with_files.contains(&m.uid), "{subject} has a paperclip and is found");
    }
    assert_eq!(found(&c, not(Query::HasAttachment)).await, &every - &with_files);
    // Again, now from the cached verdicts, and in another order.
    assert_eq!(found(&c, Query::HasAttachment).await, with_files);
    let by_size = c.list("INBOX", 0, 500, &Sort { field: SortField::Size, descending: true }, &query(Query::HasAttachment)).await.unwrap();
    assert_eq!(by_size.uids.iter().copied().collect::<BTreeSet<u32>>(), with_files);
    assert!(by_size.items.windows(2).all(|w| w[0].size >= w[1].size));
    let flagged = pick(&|m| m.flags.flagged);
    assert_eq!(found(&c, Query::Or { terms: vec![Query::HasAttachment, Query::Flagged] }).await, &with_files | &flagged);
    let unread = pick(&|m| !m.flags.seen);
    assert_eq!(
        found(&c, Query::And { terms: vec![Query::HasAttachment, not(Query::Read)] }).await,
        &with_files & &unread,
        "required has:attachment with other terms"
    );

    // Flags.
    assert_eq!(found(&c, Query::Unread).await, unread);
    assert_eq!(found(&c, Query::Read).await, &every - &unread);
    assert_eq!(found(&c, Query::Flagged).await, flagged);
    assert_eq!(found(&c, Query::Unflagged).await, &every - &flagged);
    let answered = pick(&|m| m.flags.answered);
    assert_eq!(found(&c, Query::Answered).await, answered);
    assert_eq!(found(&c, Query::Unanswered).await, &every - &answered);

    // Senders: from:, its negation, and OR between two.
    let first = all.items[0].from[0].email.to_lowercase();
    let other = all.items.iter().map(|m| m.from[0].email.to_lowercase()).find(|e| *e != first).expect("two senders");
    // FROM is a substring match on the whole header, name included.
    let sender_has = |m: &MessageSummary, needle: &str| {
        m.from.iter().any(|a| format!("{} {}", a.name.clone().unwrap_or_default(), a.email).to_lowercase().contains(needle))
    };
    let from_first = pick(&|m| sender_has(m, &first));
    let from_other = pick(&|m| sender_has(m, &other));
    assert_eq!(found(&c, Query::From { value: first.clone() }).await, from_first);
    assert_eq!(found(&c, not(Query::From { value: first.clone() })).await, &every - &from_first);
    let either = Query::Or { terms: vec![Query::From { value: first.clone() }, Query::From { value: other.clone() }] };
    assert_eq!(found(&c, either.clone()).await, &from_first | &from_other);
    // Nested: (from:a OR from:b) -is:unread.
    assert_eq!(found(&c, Query::And { terms: vec![either, not(Query::Unread)] }).await, &(&from_first | &from_other) - &unread);
    // Recipients.
    let to_me = found(&c, Query::To { value: "alice@lowmail.test".into() }).await;
    assert!(!to_me.is_empty());
    assert!(to_me.is_subset(&found(&c, Query::Text { value: "alice@lowmail.test".into() }).await), "words search the headers");

    // Sizes are strict.
    let mut sizes: Vec<u32> = all.items.iter().map(|m| m.size).collect();
    sizes.sort_unstable();
    let middle = sizes[sizes.len() / 2];
    assert_eq!(found(&c, Query::Larger { bytes: middle.into() }).await, pick(&|m| m.size > middle));
    assert_eq!(found(&c, Query::Smaller { bytes: middle.into() }).await, pick(&|m| m.size < middle));

    // Dates: before (exclusive) and after (inclusive) split the folder; on is inside after.
    let day = chrono::DateTime::from_timestamp_millis(all.items[all.items.len() / 2].date).unwrap().format("%Y-%m-%d").to_string();
    let before = found(&c, Query::Before { date: day.clone() }).await;
    let after = found(&c, Query::After { date: day.clone() }).await;
    assert!(before.is_disjoint(&after));
    assert_eq!(&before | &after, every);
    assert!(found(&c, Query::On { date: day.clone() }).await.is_subset(&after));
    assert_eq!(found(&c, Query::Before { date: "2999-01-01".into() }).await, every);
    assert!(found(&c, Query::After { date: "2999-01-01".into() }).await.is_empty());

    // UTF-8 words in a scope, and phrases with spaces.
    let f = Filter { scope: SearchScope::Everything, query: Some(Query::Text { value: "relatório".into() }), ..Default::default() };
    let utf8 = c.list("INBOX", 0, 500, &Sort::default(), &f).await.unwrap();
    assert!(utf8.total >= 1, "UTF-8 search finds messages");
    let subject =
        all.items.iter().map(|m| m.subject.clone()).find(|s| s.contains(' ') && !s.is_ascii()).expect("a non-ASCII subject with spaces");
    let phrase: String = subject.split(' ').take(2).collect::<Vec<_>>().join(" ");
    let hits = found(&c, Query::Subject { value: phrase.clone() }).await;
    assert!(hits.iter().all(|u| all.items.iter().find(|m| m.uid == *u).unwrap().subject.to_lowercase().contains(&phrase.to_lowercase())));
    assert!(!hits.is_empty(), "subject phrase {phrase:?}");

    // Sorting still applies to operator searches.
    let sorted = c.list("INBOX", 0, 500, &Sort { field: SortField::Size, descending: false }, &query(Query::Read)).await.unwrap();
    assert!(sorted.items.windows(2).all(|w| w[0].size <= w[1].size));

    // Every folder.
    let everywhere = c.search_all(&query(Query::HasAttachment)).await.unwrap();
    assert!(!everywhere.is_empty() && everywhere.iter().all(|m| m.has_attachments));
    let inbox_hits = everywhere.iter().filter(|m| m.folder == "INBOX").map(|m| m.uid).collect::<BTreeSet<u32>>();
    assert_eq!(inbox_hits, with_files, "every folder finds the same messages");
    let nested_everywhere = c.search_all(&query(Query::Or { terms: vec![Query::HasAttachment, Query::Flagged] })).await.unwrap();
    let inbox_hits = nested_everywhere.iter().filter(|m| m.folder == "INBOX").map(|m| m.uid).collect::<BTreeSet<u32>>();
    assert_eq!(inbox_hits, &with_files | &flagged);

    // Mistakes are refused, not run.
    let bad = query(Query::Before { date: "31/02/2026".into() });
    assert_eq!(c.list("INBOX", 0, 10, &Sort::default(), &bad).await.unwrap_err().kind, lowmail_core::ErrorKind::Invalid);
    assert_eq!(c.search_all(&bad).await.unwrap_err().kind, lowmail_core::ErrorKind::Invalid);
}

#[tokio::test]
async fn search_operators_and_saved_searches_over_rpc() {
    let (_server, c) = setup().await;
    // The tree as the interface sends it.
    let list = dispatch(
        &c,
        "messages.list",
        json!({ "folder": "INBOX", "limit": 500, "filter": { "query": { "kind": "and", "terms": [
            { "kind": "hasAttachment" },
            { "kind": "not", "term": { "kind": "larger", "bytes": 100000000u64 } }
        ] } } }),
    )
    .await
    .unwrap();
    let items = list["items"].as_array().unwrap();
    assert!(!items.is_empty());
    assert!(items.iter().all(|m| m["hasAttachments"] == true));
    let all = dispatch(&c, "messages.searchAll", json!({ "filter": { "query": { "kind": "unread" } } })).await.unwrap();
    assert!(all.as_array().unwrap().iter().all(|m| m["flags"]["seen"] == false));

    // Saved searches live in the store, next to the settings.
    assert_eq!(dispatch(&c, "searches.list", json!({})).await.unwrap(), json!([]));
    let saved =
        dispatch(&c, "searches.save", json!({ "search": { "name": "Anexos", "query": "has:attachment in:all", "scope": "everything" } }))
            .await
            .unwrap();
    let id = saved["id"].as_str().unwrap().to_string();
    assert!(!id.is_empty());
    let dup = dispatch(&c, "searches.save", json!({ "search": { "name": "anexos", "query": "x" } })).await.unwrap_err();
    assert_eq!(dup.kind, lowmail_core::ErrorKind::Invalid);
    dispatch(
        &c,
        "searches.save",
        json!({ "search": { "id": id, "name": "Com anexos", "query": "has:attachment in:all", "scope": "everything" } }),
    )
    .await
    .unwrap();
    let listed = dispatch(&c, "searches.list", json!({})).await.unwrap();
    assert_eq!(listed[0]["name"], "Com anexos");
    assert_eq!(listed[0]["scope"], "everything");
    dispatch(&c, "searches.delete", json!({ "id": id })).await.unwrap();
    assert_eq!(dispatch(&c, "searches.list", json!({})).await.unwrap(), json!([]));
}

// ---- outbox (undo send) ----

/// The next outbox event (a minute at most: refused connections are slow on Windows).
async fn outbox_event(events: &mut tokio::sync::broadcast::Receiver<MailEvent>) -> MailEvent {
    tokio::time::timeout(Duration::from_secs(60), async {
        loop {
            match events.recv().await {
                Ok(e @ (MailEvent::OutboxSent { .. } | MailEvent::OutboxFailed { .. })) => return e,
                Ok(_) => continue,
                Err(e) => panic!("event channel: {e}"),
            }
        }
    })
    .await
    .expect("an outbox event")
}

fn in_ms(ms: i64) -> i64 {
    lowmail_core::outbox::now_ms() + ms
}

#[tokio::test]
async fn held_message_goes_out_after_the_delay_like_a_normal_send() {
    let (server, c) = setup().await;
    let page = c.list("INBOX", 0, 5, &Sort::default(), &Filter::default()).await.unwrap();
    let original = page.items[0].clone();
    let source = MessageRef { folder: "INBOX".into(), uid: original.uid };
    let mut draft = c.prepare(ComposeMode::Reply, Some(source), true, &QuoteStyle::default()).await.unwrap();
    draft.to = vec![Address::new(None, "someone@example.com")];
    draft.subject = "Segura e envia".into();
    let saved = c.save_draft(draft).await.unwrap();
    let outbound_before = server.outbound().len();
    let mut events = c.subscribe();

    let item = c.send_later(saved, true, in_ms(700)).unwrap();
    assert_eq!(item.status, OutboxStatus::Waiting);
    assert_eq!(c.outbox().len(), 1);
    assert_eq!(c.pending_sends(), 1);
    assert_eq!(server.outbound().len(), outbound_before, "held, not sent yet");

    match outbox_event(&mut events).await {
        MailEvent::OutboxSent { id, subject, result } => {
            assert_eq!(id, item.id);
            assert_eq!(subject, "Segura e envia");
            assert!(result.saved, "{:?}", result.warnings);
        }
        other => panic!("unexpected {other:?}"),
    }
    assert!(c.outbox().is_empty());
    let out = server.outbound();
    assert_eq!(out.len(), outbound_before + 1);
    assert!(out.last().unwrap().rcpt.iter().any(|r| r == "someone@example.com"));
    // Copy in Sent, draft removed, original answered: exactly like `send`.
    let sent = c.list("Sent", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(sent.items.iter().filter(|m| m.subject == "Segura e envia").count(), 1);
    let drafts = c.list("Drafts", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(drafts.items.iter().all(|m| m.subject != "Segura e envia"));
    assert!(c.summaries("INBOX", &[original.uid]).await.unwrap()[0].flags.answered);
}

#[tokio::test]
async fn cancelled_message_comes_back_intact_and_is_never_sent() {
    let (server, c) = setup().await;
    let page = c.list("INBOX", 0, 5, &Sort::default(), &Filter::default()).await.unwrap();
    let source = MessageRef { folder: "INBOX".into(), uid: page.items[0].uid };
    let mut draft = c.prepare(ComposeMode::Reply, Some(source.clone()), true, &QuoteStyle::default()).await.unwrap();
    let identity = c.identities().unwrap()[0].id.clone();
    draft.identity_id = Some(identity.clone());
    draft.to = vec![Address::new(Some("Bob".into()), "bob@lowmail.test")];
    draft.cc = vec![Address::new(None, "carol@example.com")];
    draft.bcc = vec![Address::new(None, "hidden@example.com")];
    draft.subject = "Desfazer".into();
    draft.html = Some("<p>Oi <img src=\"data:image/png;base64,iVBORw0KGgo=\"></p>".into());
    draft.priority = Priority::High;
    draft.request_receipt = true;
    let up = c.add_upload("notas.txt", "text/plain", b"linha".to_vec()).unwrap();
    draft.attachments.push(DraftAttachment {
        source: AttachmentSource::Upload { id: up.id.clone() },
        filename: up.filename.clone(),
        content_type: up.content_type.clone(),
        size: up.size,
        inline: false,
        content_id: None,
    });
    let in_reply_to = draft.in_reply_to.clone();
    assert!(in_reply_to.is_some());
    let references = draft.references.clone();
    let outbound_before = server.outbound().len();

    // Through the RPC, as the UI does.
    let item = dispatch(&c, "messages.sendLater", json!({ "draft": draft, "saveCopy": true, "delaySeconds": 2 })).await.unwrap();
    let id = item["id"].as_str().unwrap().to_string();
    assert_eq!(item["status"], "waiting");
    assert_eq!(dispatch(&c, "messages.outbox", json!({})).await.unwrap().as_array().unwrap().len(), 1);
    let back: Draft = serde_json::from_value(dispatch(&c, "messages.cancelSend", json!({ "id": id })).await.unwrap()).unwrap();

    assert_eq!(back.identity_id.as_deref(), Some(identity.as_str()));
    assert_eq!(back.mode, ComposeMode::Reply);
    assert_eq!(back.source.as_ref().map(|s| s.uid), Some(source.uid));
    assert_eq!(back.to, draft.to);
    assert_eq!(back.cc, draft.cc);
    assert_eq!(back.bcc, draft.bcc, "the identity's automatic Bcc is not added to the editor");
    assert_eq!(back.subject, "Desfazer");
    assert_eq!(back.html, draft.html, "inline images stay in the body");
    assert_eq!(back.priority, Priority::High);
    assert!(back.request_receipt);
    assert_eq!(back.in_reply_to, in_reply_to);
    assert_eq!(back.references, references);
    assert_eq!(back.attachments.len(), 1);
    assert!(c.upload_bytes(&up.id).is_some(), "the attached file is still there");

    tokio::time::sleep(Duration::from_millis(2500)).await;
    assert_eq!(server.outbound().len(), outbound_before, "nothing was sent");
    let sent = c.list("Sent", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(sent.items.iter().all(|m| m.subject != "Desfazer"));
    let err = dispatch(&c, "messages.cancelSend", json!({ "id": id })).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::NotFound);
}

#[tokio::test]
async fn send_later_refuses_what_cannot_go_out() {
    let (_server, c) = setup().await;
    let mut draft = c.prepare(ComposeMode::New, None, true, &QuoteStyle::default()).await.unwrap();
    assert_eq!(c.send_later(draft.clone(), true, in_ms(5000)).unwrap_err().kind, lowmail_core::ErrorKind::Invalid);
    draft.to = vec![Address::new(None, "not an address")];
    assert!(c.send_later(draft.clone(), true, in_ms(5000)).is_err());
    draft.to = vec![Address::new(None, "bob@lowmail.test")];
    draft.attachments.push(DraftAttachment {
        source: AttachmentSource::Upload { id: "gone".into() },
        filename: "x.txt".into(),
        content_type: "text/plain".into(),
        size: 1,
        inline: false,
        content_id: None,
    });
    assert_eq!(c.send_later(draft, true, in_ms(5000)).unwrap_err().kind, lowmail_core::ErrorKind::NotFound);
    assert!(c.outbox().is_empty());
    let err = dispatch(&c, "messages.sendLater", json!({ "draft": { "to": [{ "email": "bob@lowmail.test" }] } })).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Invalid, "a time is required");
}

#[tokio::test]
async fn closing_the_account_sends_held_messages_at_once() {
    let (server, c) = setup().await;
    let mut draft = c.prepare(ComposeMode::New, None, true, &QuoteStyle::default()).await.unwrap();
    draft.to = vec![Address::new(None, "someone@example.com")];
    draft.subject = "Antes de sair".into();
    draft.html = Some("<p>Tchau</p>".into());
    let outbound_before = server.outbound().len();
    c.send_later(draft, true, in_ms(60_000)).unwrap();

    let started = std::time::Instant::now();
    c.close().await;
    assert!(started.elapsed() < Duration::from_secs(30), "did not wait for the timer");
    assert_eq!(server.outbound().len(), outbound_before + 1);
    assert!(c.outbox().is_empty());

    let again =
        MailClient::connect(account(&server, "alice@lowmail.test"), "alice".into(), Arc::new(Store::memory().unwrap()), "x".into(), 1)
            .await
            .unwrap();
    let sent = again.list("Sent", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(sent.items.iter().filter(|m| m.subject == "Antes de sair").count(), 1);
}

#[tokio::test]
async fn failed_send_is_reported_and_the_message_kept() {
    let (server, c) = setup().await;
    let mut draft = c.prepare(ComposeMode::New, None, true, &QuoteStyle::default()).await.unwrap();
    draft.to = vec![Address::new(None, "someone@example.com")];
    draft.subject = "Sem servidor".into();
    let mut events = c.subscribe();
    let item = c.send_later(draft, true, in_ms(500)).unwrap();
    // The mail server goes away before the timer fires.
    server.shutdown().await;

    match outbox_event(&mut events).await {
        MailEvent::OutboxFailed { id, subject, error, saved_in_drafts } => {
            assert_eq!(id, item.id);
            assert_eq!(subject, "Sem servidor");
            assert!(error.is_connection_error(), "{error:?}");
            assert!(!saved_in_drafts, "Drafts was unreachable too");
        }
        other => panic!("unexpected {other:?}"),
    }
    let listed = c.outbox();
    assert_eq!(listed.len(), 1);
    assert_eq!(listed[0].status, OutboxStatus::Failed);
    assert_eq!(c.pending_sends(), 0);
    let back = c.cancel_send(&item.id).unwrap();
    assert_eq!(back.subject, "Sem servidor");
    assert!(c.outbox().is_empty());
}

#[tokio::test]
async fn failed_send_is_saved_in_drafts_when_possible() {
    let (_server, c) = setup().await;
    let mut draft = c.prepare(ComposeMode::New, None, true, &QuoteStyle::default()).await.unwrap();
    // The test SMTP server refuses more than 100 recipients; IMAP still works.
    draft.to = (0..101).map(|i| Address::new(None, format!("pessoa{i}@example.com"))).collect();
    draft.subject = "Recusada".into();
    draft.html = Some("<p>Para todos</p>".into());
    let mut events = c.subscribe();
    let item = c.send_later(draft, true, in_ms(300)).unwrap();
    match outbox_event(&mut events).await {
        MailEvent::OutboxFailed { id, saved_in_drafts, .. } => {
            assert_eq!(id, item.id);
            assert!(saved_in_drafts);
        }
        other => panic!("unexpected {other:?}"),
    }
    let listed = c.outbox();
    assert_eq!(listed[0].status, OutboxStatus::Failed);
    assert!(listed[0].saved_in_drafts);
    let drafts = c.list("Drafts", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    let copy = drafts.items.iter().find(|m| m.subject == "Recusada").expect("a copy in Drafts");
    // Reopening continues that copy, so sending it later replaces it.
    let back = c.cancel_send(&item.id).unwrap();
    assert_eq!(back.draft_ref.as_ref().map(|r| r.uid), Some(copy.uid));
    assert_eq!(back.to.len(), 101);
}

// ---- invites-screener -------------------------------------------------------

/// The seeded invitations, and the iTIP REPLY sent to the organizer.
#[tokio::test]
async fn calendar_invitations_and_replies() {
    use lowmail_core::calendar::{self, Method, PartStat};
    let (server, c) = setup().await;
    let page = c.list("INBOX", 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
    let uid_of = |id: &str| page.items.iter().find(|m| m.message_id.as_deref() == Some(id)).map(|m| m.uid).expect(id);

    let uid = uid_of("invite-request.seed@lowmail.test");
    let m = c.message("INBOX", uid, false, false).await.unwrap();
    assert_eq!(m.invites.len(), 1);
    let inv = m.invites[0].clone();
    assert_eq!((inv.method, inv.summary.as_str()), (Method::Request, "Revisão do roadmap Q1"));
    assert!(inv.can_respond && inv.response.is_none());
    assert!(inv.attendees.iter().any(|a| a.me && a.email == "alice@lowmail.test" && a.status == PartStat::NeedsAction));
    let start = inv.start.clone().unwrap();
    assert_eq!(start.tz.as_deref(), Some("America/Sao_Paulo"));
    assert!(start.local.ends_with("T14:00:00"));
    // São Paulo is UTC-3 all year.
    let wall = chrono::NaiveDateTime::parse_from_str(&start.local, "%Y-%m-%dT%H:%M:%S").unwrap().and_utc().timestamp_millis();
    assert_eq!(start.utc, Some(wall + 3 * 3_600_000));

    // Only accept, maybe and decline are answers.
    let bad = dispatch(
        &c,
        "calendar.respond",
        json!({ "folder": "INBOX", "uid": uid, "part": inv.part, "eventUid": inv.uid, "status": "needsAction" }),
    );
    assert_eq!(bad.await.unwrap_err().kind, lowmail_core::ErrorKind::Invalid);

    let answer = dispatch(
        &c,
        "calendar.respond",
        json!({ "folder": "INBOX", "uid": uid, "part": inv.part, "eventUid": inv.uid, "status": "accepted", "comment": "Até lá, levo os números.", "subject": "Aceito: Revisão do roadmap Q1" }),
    )
    .await
    .unwrap();
    assert_eq!(answer["status"], "accepted");
    assert_eq!(answer["current"], true);

    let out = server.outbound();
    let sent = out.last().unwrap();
    assert_eq!(sent.rcpt, vec!["mariana.costa@acme.com.br".to_string()]);
    assert_eq!(sent.from, "alice@lowmail.test");
    let raw = String::from_utf8_lossy(&sent.raw).to_string();
    assert!(raw.to_ascii_lowercase().contains("text/calendar"), "{raw}");
    let reply = lowmail_core::mime::parse_message(&sent.raw, "x", 1, Flags::default(), &Default::default()).unwrap();
    assert_eq!(reply.summary.subject, "Aceito: Revisão do roadmap Q1");
    assert_eq!(reply.summary.in_reply_to.as_deref(), Some("invite-request.seed@lowmail.test"));
    assert_eq!(reply.summary.to[0].email, "mariana.costa@acme.com.br");
    assert!(reply.text.as_deref().unwrap_or_default().contains("Até lá, levo os números."));
    let card = &reply.invites[0];
    assert_eq!((card.method, card.uid.as_str(), card.sequence), (Method::Reply, inv.uid.as_str(), 0));
    assert_eq!(card.attendees.len(), 1);
    assert_eq!((card.attendees[0].email.as_str(), card.attendees[0].status), ("alice@lowmail.test", PartStat::Accepted));
    assert_eq!(card.organizer.as_ref().unwrap().email, "mariana.costa@acme.com.br");
    assert_eq!(card.start.as_ref().unwrap().utc, start.utc);
    let (_, ct, bytes) = lowmail_core::mime::extract_part(&sent.raw, &card.part).unwrap();
    assert_eq!(ct, "text/calendar");
    let ics = String::from_utf8(bytes).unwrap();
    let cal = &calendar::parse(&ics)[0];
    assert_eq!(cal.prop("METHOD").unwrap().value, "REPLY");
    let event = calendar::main_event(cal).unwrap();
    assert_eq!(event.text("COMMENT").as_deref(), Some("Até lá, levo os números."));
    assert!(event.prop("DTSTAMP").unwrap().value.ends_with('Z'));

    // A copy in Sent, and the card remembers the answer.
    let sent_box = c.list("Sent", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(sent_box.items.iter().any(|m| m.subject == "Aceito: Revisão do roadmap Q1"));
    let again = c.message("INBOX", uid, false, false).await.unwrap();
    let response = again.invites[0].response.clone().unwrap();
    assert_eq!((response.status, response.current), (PartStat::Accepted, true));
    assert!(response.at.is_some());

    // The other cards.
    let cancel_uid = uid_of("invite-cancel.seed@lowmail.test");
    let cancel = c.message("INBOX", cancel_uid, false, false).await.unwrap().invites[0].clone();
    assert_eq!((cancel.method, cancel.status.as_deref(), cancel.can_respond), (Method::Cancel, Some("cancelled"), false));
    let err = dispatch(
        &c,
        "calendar.respond",
        json!({ "folder": "INBOX", "uid": cancel_uid, "part": cancel.part, "eventUid": cancel.uid, "status": "accepted" }),
    )
    .await
    .unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Invalid);
    let answered = c.message("INBOX", uid_of("invite-reply.seed@lowmail.test"), false, false).await.unwrap().invites[0].clone();
    assert_eq!(answered.method, Method::Reply);
    assert!(!answered.can_respond, "the user organized it");
    assert_eq!((answered.attendees[0].name.as_deref(), answered.attendees[0].status), (Some("Sarah Johnson"), PartStat::Accepted));
    let all_day = c.message("INBOX", uid_of("invite-allday.seed@lowmail.test"), false, false).await.unwrap().invites[0].clone();
    assert_eq!(all_day.method, Method::Publish);
    assert!(all_day.start.as_ref().unwrap().all_day && !all_day.can_respond);
    let recurring = c.message("INBOX", uid_of("invite-recurring.seed@lowmail.test"), false, false).await.unwrap().invites[0].clone();
    let rule = recurring.recurrence.as_ref().unwrap();
    assert_eq!(
        (rule.freq.as_str(), rule.count, rule.by_day.clone()),
        ("weekly", Some(24), vec!["MO".to_string(), "WE".into(), "FR".into()])
    );
    assert!(recurring.end.is_some());
    let tz = c.message("INBOX", uid_of("invite-timezone.seed@lowmail.test"), false, false).await.unwrap();
    assert_eq!(tz.invites.len(), 1, "inline and attached: one card");
    assert_eq!(tz.invites[0].start.as_ref().unwrap().tz.as_deref(), Some("America/New_York"));
    assert!(tz.invites[0].start.as_ref().unwrap().utc.is_some());
}

fn stranger_mail(from: &str, subject: &str, id: &str, extra: &str) -> Vec<u8> {
    format!(
        "From: {from}\r\nTo: alice@lowmail.test\r\nSubject: {subject}\r\nMessage-ID: <{id}>\r\nDate: Mon, 26 Oct 2026 10:00:00 -0300\r\n{extra}Content-Type: text/plain; charset=utf-8\r\n\r\nOi!\r\n"
    )
    .into_bytes()
}

/// Waits until `folder` has (or no longer has) a message with `subject`.
async fn wait_for(c: &MailClient, folder: &str, subject: &str, present: bool) {
    for _ in 0..150 {
        let page = c.list(folder, 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
        if page.items.iter().any(|m| m.subject == subject) == present {
            return;
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    let mut seen = Vec::new();
    for f in ["INBOX", "Screener", "Junk"] {
        let page = c.list(f, 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
        seen.push(format!("{f}: {:?}", page.items.iter().take(8).map(|m| m.subject.clone()).collect::<Vec<_>>()));
    }
    panic!("{subject:?} {} {folder}; {seen:?}", if present { "never reached" } else { "never left" });
}

async fn total(c: &MailClient, folder: &str) -> u32 {
    c.list(folder, 0, 1, &Sort::default(), &Filter::default()).await.unwrap().total
}

#[tokio::test]
async fn screener_moves_first_time_senders() {
    let (server, c) = setup().await;
    let inbox = total(&c, "INBOX").await;
    let settings = dispatch(&c, "screener.setEnabled", json!({ "enabled": true })).await.unwrap();
    assert_eq!(settings["enabled"], true);
    assert_eq!(settings["folder"], "Screener");
    // Turning it on swept nothing.
    assert_eq!(total(&c, "INBOX").await, inbox);
    assert_eq!(total(&c, "Screener").await, 0);

    let mut events = c.subscribe();
    c.start_watching();
    tokio::time::sleep(Duration::from_millis(500)).await;
    let alice = "alice@lowmail.test";
    server.deliver(alice, "INBOX", &stranger_mail("Estranho <Stranger@Example.net>", "Olá, tudo bem?", "s1@example.net", ""), &[]);
    // Someone with mail in the inbox, a list, and a reply to a sent message.
    server.deliver(
        alice,
        "INBOX",
        &stranger_mail("Mariana Costa <mariana.costa@acme.com.br>", "Pauta de sexta", "k1@acme.com.br", ""),
        &[],
    );
    server.deliver(
        alice,
        "INBOX",
        &stranger_mail("Digest <digest@lists.example>", "Resumo da lista", "l1@lists.example", "List-Id: <digest.lists.example>\r\n"),
        &[],
    );
    server.deliver(
        alice,
        "INBOX",
        &stranger_mail(
            "Assistente <assistant@northwind.example>",
            "Re: Partnership proposal follow-up",
            "r1@northwind.example",
            "In-Reply-To: <sent1.seed@lowmail.test>\r\n",
        ),
        &[],
    );
    wait_for(&c, "Screener", "Olá, tudo bem?", true).await;
    for subject in ["Pauta de sexta", "Resumo da lista", "Re: Partnership proposal follow-up"] {
        wait_for(&c, "INBOX", subject, true).await;
    }
    wait_for(&c, "INBOX", "Olá, tudo bem?", false).await;
    assert_eq!(total(&c, "Screener").await, 1);
    // No notification for the screened message.
    while let Ok(e) = events.try_recv() {
        if let MailEvent::NewMail { latest, .. } = e {
            assert!(latest.iter().all(|m| m.subject != "Olá, tudo bem?"));
        }
    }

    let groups = dispatch(&c, "screener.list", json!({})).await.unwrap();
    let groups = groups.as_array().unwrap();
    assert_eq!(groups.len(), 1);
    assert_eq!(groups[0]["sender"]["email"], "Stranger@Example.net");
    assert_eq!(groups[0]["count"], 1);
    assert_eq!(groups[0]["messages"][0]["subject"], "Olá, tudo bem?");

    // Allow, undo, allow again: later mail stays in the inbox.
    let decision = dispatch(&c, "screener.decide", json!({ "email": "stranger@example.net", "verdict": "allow" })).await.unwrap();
    assert_eq!(decision["moved"]["folder"], "INBOX");
    wait_for(&c, "INBOX", "Olá, tudo bem?", true).await;
    dispatch(&c, "screener.undo", json!({ "email": "stranger@example.net", "moved": decision["moved"] })).await.unwrap();
    wait_for(&c, "Screener", "Olá, tudo bem?", true).await;
    assert!(dispatch(&c, "screener.get", json!({})).await.unwrap()["allowed"].as_array().unwrap().is_empty());
    dispatch(&c, "screener.decide", json!({ "email": "stranger@example.net", "verdict": "allow" })).await.unwrap();
    wait_for(&c, "INBOX", "Olá, tudo bem?", true).await;
    server.deliver(alice, "INBOX", &stranger_mail("Estranho <stranger@example.net>", "De novo", "s2@example.net", ""), &[]);
    wait_for(&c, "INBOX", "De novo", true).await;

    // Block: to Junk, and later mail too.
    server.deliver(alice, "INBOX", &stranger_mail("Promo <promo@spam.example>", "Ganhe já", "p1@spam.example", ""), &[]);
    wait_for(&c, "Screener", "Ganhe já", true).await;
    let blocked = dispatch(&c, "screener.decide", json!({ "email": "promo@spam.example", "verdict": "block" })).await.unwrap();
    assert_eq!(blocked["moved"]["folder"], "Junk");
    wait_for(&c, "Junk", "Ganhe já", true).await;
    server.deliver(alice, "INBOX", &stranger_mail("Promo <promo@spam.example>", "Última chance", "p2@spam.example", ""), &[]);
    wait_for(&c, "Junk", "Última chance", true).await;
    assert_eq!(total(&c, "Screener").await, 0);
    let settings = dispatch(&c, "screener.get", json!({})).await.unwrap();
    assert_eq!(settings["allowed"][0]["email"], "stranger@example.net");
    assert_eq!(settings["allowed"][0]["name"], "Estranho");
    assert_eq!(settings["blocked"][0]["email"], "promo@spam.example");
    c.close().await;

    // Mail that arrives while nobody is signed in is screened at sign-in.
    server.deliver(alice, "INBOX", &stranger_mail("Late <late@example.org>", "Cheguei tarde", "late@example.org", ""), &[]);
    let again = MailClient::connect(account(&server, alice), "alice".into(), c.store().clone(), alice.into(), 3).await.unwrap();
    again.start_watching();
    wait_for(&again, "Screener", "Cheguei tarde", true).await;
    wait_for(&again, "INBOX", "Cheguei tarde", false).await;
    // Turned off, nothing moves; the lists can be edited.
    dispatch(&again, "screener.setEnabled", json!({ "enabled": false })).await.unwrap();
    let left = dispatch(&again, "screener.forget", json!({ "email": "promo@spam.example" })).await.unwrap();
    assert!(left["blocked"].as_array().unwrap().is_empty());
    server.deliver(alice, "INBOX", &stranger_mail("Outro <outro@example.org>", "Sem triagem", "o1@example.org", ""), &[]);
    wait_for(&again, "INBOX", "Sem triagem", true).await;
    assert_eq!(total(&again, "Screener").await, 1);
    again.close().await;
}

// ---- labels, snooze, scheduled sending ----

const ALICE: &str = "alice@lowmail.test";

async fn connect_with(server: &lowmail_testserver::Server, store: &Arc<Store>) -> Arc<MailClient> {
    MailClient::connect(account(server, ALICE), "alice".into(), store.clone(), ALICE.into(), 2).await.unwrap()
}

/// The next event `pick` accepts (a minute at most).
async fn event_where<T>(events: &mut tokio::sync::broadcast::Receiver<MailEvent>, pick: impl Fn(MailEvent) -> Option<T>) -> T {
    tokio::time::timeout(Duration::from_secs(60), async {
        loop {
            match events.recv().await {
                Ok(e) => {
                    if let Some(t) = pick(e) {
                        return t;
                    }
                }
                Err(tokio::sync::broadcast::error::RecvError::Lagged(_)) => continue,
                Err(e) => panic!("event channel: {e}"),
            }
        }
    })
    .await
    .expect("the expected event")
}

async fn keyword_count(c: &MailClient, keyword: &str) -> usize {
    found(c, Query::Keyword { value: keyword.into() }).await.len()
}

#[tokio::test]
async fn labels_are_keywords_on_the_server() {
    let (server, c) = setup().await;
    let state = dispatch(&c, "labels.list", json!({})).await.unwrap();
    assert_eq!(state["canCreate"], true);
    assert_eq!(state["labels"], json!([]));
    let saved = dispatch(&c, "labels.save", json!({ "label": { "id": "", "name": "Trabalho Ágil", "color": "ocean" } })).await.unwrap();
    let work: Label = serde_json::from_value(saved).unwrap();
    assert_eq!(work.keyword, "$label_trabalho_agil");
    assert_eq!(work.color, "ocean");
    let err = dispatch(&c, "labels.save", json!({ "label": { "id": "", "name": "trabalho ágil" } })).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Invalid, "names are unique");

    let page = c.list("INBOX", 0, 3, &Sort::default(), &Filter::default()).await.unwrap();
    let uids: Vec<u32> = page.items.iter().take(2).map(|m| m.uid).collect();
    dispatch(&c, "messages.labels", json!({ "folder": "INBOX", "uids": uids, "add": [work.keyword] })).await.unwrap();
    let marked = c.summaries("INBOX", &uids).await.unwrap();
    assert!(marked.iter().all(|m| m.flags.keywords.contains(&work.keyword)));
    assert_eq!(found(&c, Query::Keyword { value: work.keyword.clone() }).await, uids.iter().copied().collect());
    // Only defined labels are added; keywords must be atoms.
    let err = dispatch(&c, "messages.labels", json!({ "folder": "INBOX", "uids": uids, "add": ["$label_other"] })).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Invalid);
    let err = dispatch(&c, "messages.labels", json!({ "folder": "INBOX", "uids": uids, "remove": ["a b)"] })).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Invalid);
    let bad = Filter { query: Some(Query::Keyword { value: "x) OR (ALL".into() }), ..Filter::default() };
    assert!(c.list("INBOX", 0, 10, &Sort::default(), &bad).await.is_err());

    // Renaming keeps the keyword, so the messages keep the label.
    let saved = dispatch(&c, "labels.save", json!({ "label": { "id": work.id, "name": "Projetos", "color": "crimson" } })).await.unwrap();
    let renamed: Label = serde_json::from_value(saved).unwrap();
    assert_eq!(renamed.keyword, work.keyword);
    assert_eq!(c.labels().await.unwrap().labels, vec![renamed.clone()]);
    assert_eq!(keyword_count(&c, &work.keyword).await, 2);

    // Removed from one message; deleting the label purges the rest.
    dispatch(&c, "messages.labels", json!({ "folder": "INBOX", "uids": [uids[0]], "remove": [work.keyword] })).await.unwrap();
    assert_eq!(keyword_count(&c, &work.keyword).await, 1);
    dispatch(&c, "labels.delete", json!({ "id": renamed.id })).await.unwrap();
    assert_eq!(keyword_count(&c, &work.keyword).await, 0);
    assert!(c.labels().await.unwrap().labels.is_empty());

    // A server without `\*` in PERMANENTFLAGS: creating is refused.
    // (PERMANENTFLAGS come with SELECT: a new sign-in sees the change.)
    server.lock_keywords(true);
    c.close().await;
    let c = connect_with(&server, c.store()).await;
    assert!(!c.labels().await.unwrap().can_create);
    let err = c.save_label(Label { name: "Nova".into(), ..Label::default() }).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Unsupported);
}

#[tokio::test]
async fn snoozed_message_wakes_at_sign_in_unread_and_on_top() {
    let (server, c) = setup().await;
    let store = c.store().clone();
    let page = c.list("INBOX", 0, 100, &Sort::default(), &Filter::default()).await.unwrap();
    let oldest = page.items.last().unwrap().clone();
    assert!(oldest.message_id.is_some());
    c.set_flags("INBOX", &[oldest.uid], &FlagChange { seen: Some(true), ..Default::default() }).await.unwrap();
    let err = c.snooze("INBOX", &[oldest.uid], in_ms(1000)).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Invalid, "too soon");

    let moved =
        dispatch(&c, "messages.snooze", json!({ "folder": "INBOX", "uids": [oldest.uid], "until": in_ms(3_600_000) })).await.unwrap();
    let snoozed = moved["folder"].as_str().unwrap().to_string();
    let folders = c.folders(false).await.unwrap();
    assert!(folders.iter().any(|f| f.path == snoozed && f.role == Some(FolderRole::Snoozed)), "created and recognised");
    let inbox = c.list("INBOX", 0, 100, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(inbox.items.iter().all(|m| m.message_id != oldest.message_id));
    let there = c.list(&snoozed, 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    let item = there.items.iter().find(|m| m.message_id == oldest.message_id).expect("in Snoozed");
    assert!(item.snooze.as_ref().is_some_and(|s| !s.back), "snoozed until a time");

    // Signed out while the time passes: the next sign-in wakes it.
    c.close().await;
    for mut r in store.snoozes(ALICE).unwrap() {
        r.wake_at = in_ms(-1000);
        store.add_snooze(ALICE, &r).unwrap();
    }
    let c = connect_with(&server, &store).await;
    let woke = tokio::time::timeout(Duration::from_secs(30), async {
        loop {
            let page = c.list("INBOX", 0, 100, &Sort::default(), &Filter::default()).await.unwrap();
            if page.items.first().is_some_and(|m| m.message_id == oldest.message_id) {
                return page.items[0].clone();
            }
            tokio::time::sleep(Duration::from_millis(200)).await;
        }
    })
    .await
    .expect("back on top of the inbox");
    assert!(!woke.flags.seen, "unread");
    assert!(woke.snooze.as_ref().is_some_and(|s| s.back), "marked as back from snooze");
    let there = c.list(&snoozed, 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(there.items.iter().all(|m| m.message_id != oldest.message_id));
    // Once read it is an ordinary message again, in date order.
    c.set_flags("INBOX", &[woke.uid], &FlagChange { seen: Some(true), ..Default::default() }).await.unwrap();
    let page = c.list("INBOX", 0, 100, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(page.items.last().unwrap().message_id, oldest.message_id);
}

#[tokio::test]
async fn snooze_again_unsnooze_and_wake_while_signed_in() {
    let (_server, c) = setup().await;
    let store = c.store().clone();
    let page = c.list("INBOX", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    let (a, b) = (page.items[0].clone(), page.items[1].clone());
    let moved = c.snooze("INBOX", &[a.uid, b.uid], in_ms(3_600_000)).await.unwrap();
    let records = store.snoozes(ALICE).unwrap();
    assert_eq!(records.len(), 2);
    assert!(records.iter().all(|r| r.origin == "INBOX" && r.folder == moved.folder));

    // Snoozing again inside Snoozed changes the time only.
    let there = c.list(&moved.folder, 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    let a_there = there.items.iter().find(|m| m.message_id == a.message_id).unwrap().clone();
    let b_there = there.items.iter().find(|m| m.message_id == b.message_id).unwrap().clone();
    let later = in_ms(7_200_000);
    c.snooze(&moved.folder, &[b_there.uid], later).await.unwrap();
    let mark = c.summaries(&moved.folder, &[b_there.uid]).await.unwrap()[0].snooze;
    assert_eq!(mark.map(|s| s.until), Some(later));

    // Unsnooze: back to the inbox now, its record gone.
    dispatch(&c, "messages.unsnooze", json!({ "folder": moved.folder, "uids": [b_there.uid] })).await.unwrap();
    let inbox = c.list("INBOX", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(inbox.items.iter().any(|m| m.message_id == b.message_id));
    assert_eq!(store.snoozes(ALICE).unwrap().len(), 1);

    // The other wakes while signed in.
    let mut events = c.subscribe();
    for mut r in store.snoozes(ALICE).unwrap() {
        r.wake_at = in_ms(-1);
        store.add_snooze(ALICE, &r).unwrap();
    }
    c.check_timers();
    let (folder, count) = event_where(&mut events, |e| match e {
        MailEvent::SnoozeWoke { folder, count } => Some((folder, count)),
        _ => None,
    })
    .await;
    assert_eq!((folder.as_str(), count), ("INBOX", 1));
    let inbox = c.list("INBOX", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(inbox.items[0].message_id, a_there.message_id);
}

fn scheduled_draft(c: &MailClient, subject: &str) -> Draft {
    let up = c.add_upload("plano.txt", "text/plain", b"passo 1".to_vec()).unwrap();
    Draft {
        to: vec![Address::new(None, "someone@example.com")],
        subject: subject.into(),
        html: Some("<p>Na hora certa</p>".into()),
        attachments: vec![DraftAttachment {
            source: AttachmentSource::Upload { id: up.id },
            filename: up.filename,
            content_type: up.content_type,
            size: up.size,
            inline: false,
            content_id: None,
        }],
        ..Draft::default()
    }
}

#[tokio::test]
async fn scheduled_message_goes_out_at_its_time_with_its_files() {
    let (server, c) = setup().await;
    let draft = c.save_draft(scheduled_draft(&c, "Agendada")).await.unwrap();
    let draft_uid = draft.draft_ref.as_ref().unwrap().uid;
    let outbound_before = server.outbound().len();
    let mut events = c.subscribe();
    let item = dispatch(&c, "scheduled.create", json!({ "draft": draft, "saveCopy": true, "sendAt": in_ms(1500) })).await.unwrap();
    let id = item["id"].as_str().unwrap().to_string();
    assert_eq!(item["files"], 1);
    assert_eq!(item["subject"], "Agendada");
    assert_eq!(item["status"], "waiting");
    // The Drafts copy went: the Scheduled list holds the message now.
    assert!(c.summaries("Drafts", &[draft_uid]).await.unwrap().is_empty());
    assert_eq!(dispatch(&c, "scheduled.list", json!({})).await.unwrap().as_array().unwrap().len(), 1);
    assert_eq!(server.outbound().len(), outbound_before);

    let (sent_id, result) = event_where(&mut events, |e| match e {
        MailEvent::ScheduledSent { id, result, .. } => Some((id, result)),
        _ => None,
    })
    .await;
    assert_eq!(sent_id, id);
    assert!(result.saved);
    assert!(c.scheduled().unwrap().is_empty());
    let out = server.outbound();
    assert_eq!(out.len(), outbound_before + 1);
    assert!(String::from_utf8_lossy(&out.last().unwrap().raw).contains("plano.txt"), "the file went with it");
    let sent = c.list("Sent", 0, 50, &Sort::default(), &Filter::default()).await.unwrap();
    assert_eq!(sent.items.iter().filter(|m| m.subject == "Agendada").count(), 1);
}

#[tokio::test]
async fn scheduled_messages_survive_a_restart_and_overdue_ones_go_at_sign_in() {
    let (server, c) = setup().await;
    let store = c.store().clone();
    let item = c.schedule_send(scheduled_draft(&c, "Depois do reinício"), true, in_ms(3_600_000)).await.unwrap();
    let keep = c.schedule_send(scheduled_draft(&c, "Fica para depois"), true, in_ms(3_600_000)).await.unwrap();
    let outbound_before = server.outbound().len();
    c.close().await;

    // A restart: the next client of the account finds both.
    let c = connect_with(&server, &store).await;
    assert_eq!(c.scheduled().unwrap().len(), 2);
    let at = in_ms(3_000_000);
    let changed = dispatch(&c, "scheduled.reschedule", json!({ "id": item.id, "sendAt": at })).await.unwrap();
    assert_eq!(changed["sendAt"], at);
    c.close().await;
    assert_eq!(server.outbound().len(), outbound_before, "closing does not send scheduled messages");

    // Its time passes while nobody is signed in: it goes at the next sign-in.
    store.reschedule(ALICE, &item.id, in_ms(-60_000)).unwrap();
    let c = connect_with(&server, &store).await;
    let mut events = c.subscribe();
    if c.scheduled().unwrap().len() == 2 {
        let id = event_where(&mut events, |e| match e {
            MailEvent::ScheduledSent { id, .. } => Some(id),
            _ => None,
        })
        .await;
        assert_eq!(id, item.id);
    }
    assert_eq!(server.outbound().len(), outbound_before + 1);
    let left = c.scheduled().unwrap();
    assert_eq!(left.len(), 1);
    assert_eq!(left[0].id, keep.id);

    // Cancel: the message comes back for the editor, its file uploaded again.
    let back: Draft = serde_json::from_value(dispatch(&c, "scheduled.cancel", json!({ "id": keep.id })).await.unwrap()).unwrap();
    assert_eq!(back.subject, "Fica para depois");
    assert_eq!(back.to, vec![Address::new(None, "someone@example.com")]);
    assert_eq!(back.attachments.len(), 1);
    let AttachmentSource::Upload { id: up } = &back.attachments[0].source else { panic!("an upload") };
    assert_eq!(c.upload_bytes(up).unwrap().1.as_slice(), b"passo 1");
    assert!(c.scheduled().unwrap().is_empty());
    let err = dispatch(&c, "scheduled.cancel", json!({ "id": keep.id })).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::NotFound);
}

/// The conversation of `uid` among `threads`.
fn conversation_of(threads: &[Vec<u32>], uid: u32) -> Vec<u32> {
    threads.iter().find(|t| t.contains(&uid)).cloned().unwrap_or_else(|| panic!("{uid} is in a conversation"))
}

#[tokio::test]
async fn conversations_in_the_list() {
    let (server, c) = setup().await;
    // The same account grouped in the engine, without the server's THREAD.
    let engine =
        MailClient::connect(account(&server, "alice@lowmail.test"), "alice".into(), Arc::new(Store::memory().unwrap()), "x".into(), 2)
            .await
            .unwrap();
    engine.disable_server_threads_for_tests();
    let (sort, all) = (Sort::default(), Filter::default());

    let flat = c.list("INBOX", 0, 500, &sort, &all).await.unwrap();
    assert!(flat.threads.is_none());
    let pos = |u: u32| flat.uids.iter().position(|x| *x == u).unwrap();
    // The seeded thread: four messages linked by References.
    let mut migration: Vec<u32> = flat.items.iter().filter(|m| m.subject.contains("Migração do servidor")).map(|m| m.uid).collect();
    assert_eq!(migration.len(), 4);
    migration.sort_by_key(|&u| pos(u));

    for client in [&c, &engine] {
        let page = client.list_conversations("INBOX", 0, 500, &sort, &all).await.unwrap();
        let threads = page.threads.clone().expect("grouped");
        // Every message once; `uids` is the conversations one after another.
        assert_eq!(page.uids, threads.concat());
        assert_eq!(page.total, flat.total);
        let mut sorted = page.uids.clone();
        sorted.sort_unstable();
        let mut expected = flat.uids.clone();
        expected.sort_unstable();
        assert_eq!(sorted, expected);
        // In list order: a conversation where its newest message is, its messages newest first.
        assert!(threads.windows(2).all(|w| pos(w[0][0]) < pos(w[1][0])));
        assert!(threads.iter().all(|t| t.windows(2).all(|w| pos(w[0]) < pos(w[1]))));
        assert_eq!(conversation_of(&threads, migration[0]), migration);
        assert!(threads.len() < flat.uids.len());
        // The first page's summaries follow the grouped order.
        assert_eq!(page.items.iter().map(|m| m.uid).collect::<Vec<_>>(), page.uids[..page.items.len()]);
    }

    // New mail joins its conversation: the cache sees the new UID.
    let reply = format!(
        "From: Carlos Pereira <carlos.pereira@acme.com.br>\r\nTo: alice@lowmail.test\r\nSubject: Re: Migração do servidor de e-mail\r\nDate: {}\r\nMessage-ID: <migracao-late@acme.com.br>\r\nIn-Reply-To: <migracao-4.seed@acme.com.br>\r\nReferences: <migracao-1.seed@acme.com.br> <migracao-4.seed@acme.com.br>\r\n\r\nMais uma coisa.\r\n",
        chrono::Utc::now().to_rfc2822()
    );
    let late = server.deliver("alice@lowmail.test", "INBOX", reply.as_bytes(), &[]);
    // A reply from a client that sends no references: joins by subject (engine fallback; RFC 5256 on the server).
    let orphan = format!(
        "From: Mariana Costa <mariana.costa@acme.com.br>\r\nTo: alice@lowmail.test\r\nSubject: RE: Migração do servidor de e-mail\r\nDate: {}\r\nMessage-ID: <migracao-orphan@acme.com.br>\r\n\r\nEsqueci de responder.\r\n",
        chrono::Utc::now().to_rfc2822()
    );
    let orphan = server.deliver("alice@lowmail.test", "INBOX", orphan.as_bytes(), &[]);
    for client in [&c, &engine] {
        let threads = client.list_conversations("INBOX", 0, 50, &sort, &all).await.unwrap().threads.unwrap();
        let conv = conversation_of(&threads, migration[0]);
        assert!(conv.contains(&late) && conv.contains(&orphan), "{conv:?}");
        assert_eq!(conv.len(), 6);
        assert_eq!(threads[0], conv, "the newest conversation comes first");
    }

    // A search is grouped among its results.
    let unread = Filter { unread: true, ..Default::default() };
    let page = c.list_conversations("INBOX", 0, 500, &sort, &unread).await.unwrap();
    let ids: std::collections::HashSet<u32> = page.uids.iter().copied().collect();
    let all_unread = c.list("INBOX", 0, 500, &sort, &unread).await.unwrap();
    assert_eq!(ids, all_unread.uids.iter().copied().collect());
    assert!(conversation_of(page.threads.as_ref().unwrap(), late).iter().all(|u| ids.contains(u)));

    // Through the RPC, and every folder at once: Alice's reply in Sent joins too.
    let res = dispatch(&c, "messages.list", json!({ "folder": "INBOX", "group": true, "limit": 5 })).await.unwrap();
    assert!(res["threads"].is_array() && res["uids"].as_array().unwrap().len() as u64 == res["total"].as_u64().unwrap());
    let res = dispatch(&c, "messages.list", json!({ "folder": "INBOX", "limit": 5 })).await.unwrap();
    assert!(res.get("threads").is_none());
    let res = dispatch(&c, "messages.searchAll", json!({ "filter": { "text": "Migração do servidor" }, "group": true })).await.unwrap();
    let items = res["items"].as_array().unwrap();
    let threads: Vec<Vec<usize>> = serde_json::from_value(res["threads"].clone()).unwrap();
    assert_eq!(threads.concat().len(), items.len());
    let folders: std::collections::HashSet<&str> = threads[0].iter().map(|&i| items[i]["folder"].as_str().unwrap()).collect();
    assert!(folders.contains("INBOX") && folders.contains("Sent"), "{folders:?}");
    let plain = dispatch(&c, "messages.searchAll", json!({ "filter": { "text": "Migração do servidor" } })).await.unwrap();
    assert!(plain.is_array());
}

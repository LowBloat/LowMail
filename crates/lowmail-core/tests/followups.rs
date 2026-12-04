//! Follow-up reminders (followup.rs) against the in-memory test server:
//! a reply drops a "no reply" reminder, no reply surfaces it, and "remind me
//! about this" works on any message.

use std::sync::Arc;
use std::time::Duration;

use lowmail_core::followup::{FollowUpAsk, FollowUpKind, FollowUpState};
use lowmail_core::model::*;
use lowmail_core::rpc::dispatch;
use lowmail_core::service::MailClient;
use lowmail_core::store::Store;
use serde_json::json;

const ALICE: &str = "alice@lowmail.test";
const DAY: i64 = 24 * 3600 * 1000;

fn account(server: &lowmail_testserver::Server) -> AccountConfig {
    let ep = |addr: std::net::SocketAddr| Endpoint {
        host: addr.ip().to_string(),
        port: addr.port(),
        security: Security::None,
        accept_invalid_certs: false,
    };
    AccountConfig {
        id: ALICE.into(),
        label: String::new(),
        name: "Alice".into(),
        email: ALICE.into(),
        username: ALICE.into(),
        imap: ep(server.imap_addr()),
        smtp: ep(server.smtp_addr()),
        sieve: None,
        smtp_auth: true,
    }
}

async fn setup() -> (lowmail_testserver::Server, Arc<MailClient>) {
    let server = lowmail_testserver::start(lowmail_testserver::Config { imap_port: 0, smtp_port: 0, sieve_port: 0, ..Default::default() })
        .await
        .unwrap();
    let store = Arc::new(Store::memory().unwrap());
    let client = MailClient::connect(account(&server), "alice".into(), store, ALICE.into(), 2).await.unwrap();
    (server, client)
}

fn in_ms(ms: i64) -> i64 {
    lowmail_core::outbox::now_ms() + ms
}

fn draft(subject: &str, days: i64) -> Draft {
    Draft {
        to: vec![Address::new(Some("Bob".into()), "bob@lowmail.test")],
        subject: subject.into(),
        text: "Pode confirmar?".into(),
        follow_up: Some(FollowUpAsk { at: None, after_ms: Some(days * DAY) }),
        ..Draft::default()
    }
}

/// Collects events until a `followUpDue` arrives (a minute at most).
async fn next_due(events: &mut tokio::sync::broadcast::Receiver<MailEvent>) -> (String, FollowUpKind, String) {
    tokio::time::timeout(Duration::from_secs(60), async {
        loop {
            match events.recv().await {
                Ok(MailEvent::FollowUpDue { id, kind, subject, .. }) => return (id, kind, subject),
                Ok(_) | Err(tokio::sync::broadcast::error::RecvError::Lagged(_)) => continue,
                Err(e) => panic!("event channel: {e}"),
            }
        }
    })
    .await
    .expect("a reminder comes due")
}

#[tokio::test]
async fn replies_drop_reminders_and_the_rest_come_due() {
    let (server, c) = setup().await;
    let store = c.store().clone();
    // Three messages that ask for a reminder; one without.
    for (subject, days) in [("Proposta A", 3), ("Contrato B", 3), ("Orçamento C", 7)] {
        let sent = c.send(draft(subject, days), true).await.unwrap();
        assert!(sent.saved);
    }
    c.send(Draft { follow_up: None, ..draft("Sem lembrete", 1) }, true).await.unwrap();
    let records = store.followups(ALICE).unwrap();
    assert_eq!(records.len(), 3, "only the messages that asked");
    let by = |s: &str| records.iter().find(|r| r.subject == s).unwrap().clone();
    let (a, b, c3) = (by("Proposta A"), by("Contrato B"), by("Orçamento C"));
    assert!(records.iter().all(|r| r.kind == FollowUpKind::NoReply && r.folder == "Sent" && r.uid > 0 && r.message_id.is_some()));
    assert_eq!(a.people, vec![Address::new(Some("Bob".into()), "bob@lowmail.test")]);
    let three_days = a.due_at - a.sent_at;
    assert!((3 * DAY - 5000..=3 * DAY + 5000).contains(&three_days), "due three days after sending");
    assert!(c3.due_at - c3.sent_at > 6 * DAY);
    // The Sent copy is the message the reminder points at.
    let sent = c.summaries("Sent", &[a.uid]).await.unwrap();
    assert_eq!(sent[0].message_id, a.message_id);

    // Bob answers A (In-Reply-To) and C (a reply without links); nobody answers B.
    let a_id = a.message_id.clone().unwrap();
    let reply = format!(
        "From: Bob <bob@lowmail.test>\r\nTo: alice@lowmail.test\r\nSubject: Re: Proposta A\r\nDate: {}\r\nMessage-ID: <reply-a@lowmail.test>\r\nIn-Reply-To: <{a_id}>\r\n\r\nFechado.\r\n",
        chrono::Utc::now().to_rfc2822()
    );
    server.deliver(ALICE, "INBOX", reply.as_bytes(), &[]);
    let later = (chrono::Utc::now() + chrono::Duration::minutes(5)).to_rfc2822();
    let loose = format!(
        "From: bob@lowmail.test\r\nTo: alice@lowmail.test\r\nSubject: RE: Orçamento C\r\nDate: {later}\r\nMessage-ID: <reply-c@lowmail.test>\r\n\r\nOk.\r\n"
    );
    server.deliver(ALICE, "INBOX", loose.as_bytes(), &[]);
    // Alice's own follow-up to B is no answer.
    let b_id = b.message_id.clone().unwrap();
    let own = format!(
        "From: alice@lowmail.test\r\nTo: bob@lowmail.test\r\nSubject: Re: Contrato B\r\nDate: {later}\r\nMessage-ID: <nudge-b@lowmail.test>\r\nIn-Reply-To: <{b_id}>\r\n\r\nE aí?\r\n"
    );
    server.deliver(ALICE, "INBOX", own.as_bytes(), &[]);

    // Their time comes (A and C first).
    let mut events = c.subscribe();
    for (r, at) in [(&a, -3000), (&c3, -2000), (&b, -1000)] {
        assert!(store.reschedule_followup(ALICE, &r.id, in_ms(at)).unwrap());
    }
    c.check_timers();
    let (id, kind, subject) = next_due(&mut events).await;
    assert_eq!((id.as_str(), kind, subject.as_str()), (b.id.as_str(), FollowUpKind::NoReply, "Contrato B"), "only B comes due");
    let left = store.followups(ALICE).unwrap();
    assert_eq!(left.len(), 1, "answered ones were dropped: {left:?}");
    assert_eq!(left[0].state, FollowUpState::Due);

    // Over RPC: listed as due; found again after it moved; done.
    let list = dispatch(&c, "followups.list", json!({})).await.unwrap();
    assert_eq!(list[0]["due"], true);
    assert_eq!(list[0]["kind"], "noReply");
    let archived = c.archive("Sent", &[b.uid]).await.unwrap();
    let found = dispatch(&c, "followups.locate", json!({ "id": b.id })).await.unwrap();
    assert_eq!(found["folder"], archived.folder.as_str());
    // Remind again later: it waits again.
    let again = dispatch(&c, "followups.reschedule", json!({ "id": b.id, "dueAt": in_ms(DAY) })).await.unwrap();
    assert_eq!(again["due"], false);
    dispatch(&c, "followups.delete", json!({ "id": b.id })).await.unwrap();
    assert!(store.followups(ALICE).unwrap().is_empty());
}

#[tokio::test]
async fn remind_me_about_any_message_without_moving_it() {
    let (_server, c) = setup().await;
    let store = c.store().clone();
    let page = c.list("INBOX", 0, 5, &Sort::default(), &Filter::default()).await.unwrap();
    let m = page.items[0].clone();
    let err = dispatch(&c, "followups.remind", json!({ "folder": "INBOX", "uid": m.uid, "dueAt": in_ms(1000) })).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Invalid, "too soon");
    let item = dispatch(&c, "followups.remind", json!({ "folder": "INBOX", "uid": m.uid, "dueAt": in_ms(3_600_000) })).await.unwrap();
    assert_eq!(item["kind"], "remind");
    assert_eq!(item["subject"], m.subject.as_str());
    assert_eq!(item["due"], false);
    // Still in the inbox.
    let page = c.list("INBOX", 0, 5, &Sort::default(), &Filter::default()).await.unwrap();
    assert!(page.items.iter().any(|x| x.uid == m.uid));

    // Its time passes while signed out: it comes due at the next sign-in.
    let id = item["id"].as_str().unwrap().to_string();
    assert_eq!(store.owners_with_timers().unwrap(), vec![ALICE.to_string()]);
    store.reschedule_followup(ALICE, &id, in_ms(-1)).unwrap();
    let mut events = c.subscribe();
    c.check_timers();
    let (due, kind, _) = next_due(&mut events).await;
    assert_eq!((due.as_str(), kind), (id.as_str(), FollowUpKind::Remind));
    let found = dispatch(&c, "followups.locate", json!({ "id": id })).await.unwrap();
    assert_eq!((found["folder"].as_str(), found["uid"].as_u64()), (Some("INBOX"), Some(m.uid as u64)));
    let err = dispatch(&c, "followups.nope", json!({})).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::NotFound);
}

#[tokio::test]
async fn a_saved_draft_keeps_its_reminder() {
    let (_server, c) = setup().await;
    let saved = c.save_draft(draft("Rascunho com lembrete", 3)).await.unwrap();
    let r = saved.draft_ref.clone().unwrap();
    let reopened = c.prepare(ComposeMode::Draft, Some(r), true, &Default::default()).await.unwrap();
    assert_eq!(reopened.follow_up, Some(FollowUpAsk { at: None, after_ms: Some(3 * DAY) }));
}

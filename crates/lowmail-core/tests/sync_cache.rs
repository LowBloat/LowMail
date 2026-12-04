//! The local copy of the mail (`cache.rs`, `service/sync.rs`) against the
//! test server: mod-sequence sync (CONDSTORE/QRESYNC), the fallback
//! without them, UIDVALIDITY resets, answers from the copy and offline.

use std::path::PathBuf;
use std::sync::Arc;

use lowmail_core::cache::CachePolicy;
use lowmail_core::model::*;
use lowmail_core::rpc::dispatch;
use lowmail_core::service::{FlagChange, MailClient};
use lowmail_core::store::Store;
use serde_json::json;

const ALICE: &str = "alice@lowmail.test";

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
        sieve: Some(ep(server.sieve_addr())),
        smtp_auth: true,
    }
}

async fn server() -> lowmail_testserver::Server {
    lowmail_testserver::start(lowmail_testserver::Config { imap_port: 0, smtp_port: 0, sieve_port: 0, ..Default::default() }).await.unwrap()
}

fn temp_dir() -> PathBuf {
    std::env::temp_dir().join(format!("lowmail-cache-test-{}", uuid::Uuid::new_v4()))
}

fn policy(dir: Option<PathBuf>) -> CachePolicy {
    CachePolicy { dir, default_on: true, wipe_on_close: false, offline_start: true }
}

/// A client with a copy (in memory without `dir`).
async fn cached_client(server: &lowmail_testserver::Server, dir: Option<PathBuf>) -> Arc<MailClient> {
    let store = Arc::new(Store::memory().unwrap());
    MailClient::connect_with(account(server), "alice".into(), store, ALICE.into(), 3, Some(policy(dir))).await.unwrap()
}

/// Another client of the same account, without a copy: "another device".
async fn other_client(server: &lowmail_testserver::Server) -> Arc<MailClient> {
    let store = Arc::new(Store::memory().unwrap());
    MailClient::connect(account(server), "alice".into(), store, ALICE.into(), 1).await.unwrap()
}

fn find(page: &MessagePage, uid: u32) -> Option<&MessageSummary> {
    page.items.iter().find(|m| m.uid == uid)
}

#[tokio::test]
async fn modseq_sync_follows_flags_expunges_and_uidvalidity() {
    let server = server().await;
    let dir = temp_dir();
    let c = cached_client(&server, Some(dir.clone())).await;
    let local = c.local().expect("the copy is on");
    let sort = Sort::default();
    let all = Filter::default();

    let page = c.list("INBOX", 0, 30, &sort, &all).await.unwrap();
    assert!(!page.cached && !page.offline);
    let state = local.folder_state("INBOX").unwrap().expect("INBOX is kept");
    assert_eq!(state.uid_validity, page.uid_validity);
    assert_eq!(Some(state.modseq), server.highest_modseq(ALICE, "INBOX"), "the mark is the server's HIGHESTMODSEQ");
    assert_eq!(local.uids("INBOX", page.uid_validity).unwrap().len(), 30);

    // The copy answers at once, with the same rows (the order of messages
    // with equal dates may differ from the server's SORT).
    let cached = c.list_cached("INBOX", 0, 30, &sort, &all, false).expect("a cached page");
    assert!(cached.cached);
    let set = |p: &MessagePage| p.items.iter().map(|m| m.uid).collect::<std::collections::BTreeSet<_>>();
    assert_eq!(set(&cached), set(&page));

    // Another device flags one message and deletes another.
    let other = other_client(&server).await;
    let (flagged, gone) = (page.items[2].uid, page.items[5].uid);
    let was_flagged = page.items[2].flags.flagged;
    other.set_flags("INBOX", &[flagged], &FlagChange { flagged: Some(!was_flagged), ..Default::default() }).await.unwrap();
    other.delete_messages("INBOX", &[gone], true).await.unwrap();

    // The copy still shows the old state until the server is asked...
    let stale = c.list_cached("INBOX", 0, 30, &sort, &all, false).unwrap();
    assert_eq!(find(&stale, flagged).unwrap().flags.flagged, was_flagged);
    // ...and the next list brings the changes (CHANGEDSINCE and VANISHED on
    // the connection that has INBOX selected).
    let fresh = c.list("INBOX", 0, 30, &sort, &all).await.unwrap();
    assert_eq!(find(&fresh, flagged).unwrap().flags.flagged, !was_flagged);
    assert!(find(&fresh, gone).is_none() && !fresh.uids.contains(&gone));
    assert!(!local.uids("INBOX", page.uid_validity).unwrap().contains(&gone));
    let kept = local.summaries("INBOX", page.uid_validity, &[flagged]).unwrap();
    assert_eq!(kept[&flagged].flags.flagged, !was_flagged);
    // The mark moved on, at most to the server's (a folder kept selected
    // does not hear of its HIGHESTMODSEQ again; a lower mark is only safe).
    let mark = local.folder_state("INBOX").unwrap().unwrap().modseq;
    assert!(mark > state.modseq && mark <= server.highest_modseq(ALICE, "INBOX").unwrap());

    // A new sign-in with the same copy: SELECT (QRESYNC ...) brings what
    // changed while it was away.
    c.close().await;
    drop(local);
    drop(c);
    let read = page.items[7].uid;
    other.set_flags("INBOX", &[read], &FlagChange { seen: Some(true), flagged: Some(true), ..Default::default() }).await.unwrap();
    let gone_too = page.items[8].uid;
    other.delete_messages("INBOX", &[gone_too], true).await.unwrap();
    let c = cached_client(&server, Some(dir.clone())).await;
    let local = c.local().unwrap();
    let before = local.uids("INBOX", page.uid_validity).unwrap();
    assert!(before.contains(&gone_too), "the copy survived the sign-out");
    let again = c.list("INBOX", 0, 30, &sort, &all).await.unwrap();
    let m = find(&again, read).unwrap();
    assert!(m.flags.seen && m.flags.flagged);
    assert!(!local.uids("INBOX", page.uid_validity).unwrap().contains(&gone_too));
    assert_eq!(local.folder_state("INBOX").unwrap().unwrap().modseq, server.highest_modseq(ALICE, "INBOX").unwrap());

    // A new UIDVALIDITY: every kept row of the folder is dropped.
    let validity = server.reset_uid_validity(ALICE, "INBOX");
    assert_ne!(validity, page.uid_validity);
    c.list("Sent", 0, 10, &sort, &all).await.unwrap();
    let reset = c.list("INBOX", 0, 10, &sort, &all).await.unwrap();
    assert_eq!(reset.uid_validity, validity);
    assert_eq!(local.folder_state("INBOX").unwrap().unwrap().uid_validity, validity);
    assert_eq!(local.uids("INBOX", validity).unwrap().len(), 10, "only the rows listed since");
    assert!(local.uids("INBOX", page.uid_validity).unwrap().is_empty());
    let cached = c.list_cached("INBOX", 0, 50, &sort, &all, false).unwrap();
    assert_eq!(cached.uid_validity, validity);
    assert_eq!(cached.total, 10);

    c.close().await;
    drop(local);
    drop(c);
    let _ = std::fs::remove_dir_all(dir);
}

#[tokio::test]
async fn without_condstore_the_copy_still_follows_the_server() {
    let server = server().await;
    server.set_condstore(false);
    let c = cached_client(&server, None).await;
    let local = c.local().unwrap();
    let (sort, all) = (Sort::default(), Filter::default());
    let page = c.list("INBOX", 0, 20, &sort, &all).await.unwrap();
    assert_eq!(local.folder_state("INBOX").unwrap().unwrap().modseq, 0, "no mark without CONDSTORE");

    let other = other_client(&server).await;
    let (changed, gone) = (page.items[1].uid, page.items[3].uid);
    let was_seen = page.items[1].flags.seen;
    other.set_flags("INBOX", &[changed], &FlagChange { seen: Some(!was_seen), ..Default::default() }).await.unwrap();
    other.delete_messages("INBOX", &[gone], true).await.unwrap();

    // The rows shown get their flags again; the full UID list drops the
    // message gone.
    let fresh = c.list("INBOX", 0, 20, &sort, &all).await.unwrap();
    assert_eq!(find(&fresh, changed).unwrap().flags.seen, !was_seen);
    assert!(find(&fresh, gone).is_none());
    assert!(!local.uids("INBOX", page.uid_validity).unwrap().contains(&gone));
    // Rows scrolled into view too.
    other.set_flags("INBOX", &[changed], &FlagChange { flagged: Some(true), ..Default::default() }).await.unwrap();
    let rows = c.summaries("INBOX", &[changed]).await.unwrap();
    assert!(rows[0].flags.flagged);
    // The user's own changes reach the copy at once.
    c.set_flags("INBOX", &[changed], &FlagChange { flagged: Some(false), ..Default::default() }).await.unwrap();
    assert!(!c.list_cached("INBOX", 0, 20, &sort, &all, false).unwrap().items.iter().any(|m| m.uid == changed && m.flags.flagged));
    let moved = page.items[4].uid;
    c.archive("INBOX", &[moved]).await.unwrap();
    assert!(!local.uids("INBOX", page.uid_validity).unwrap().contains(&moved));
}

#[tokio::test]
async fn search_answers_from_the_index_and_the_copy_can_be_turned_off() {
    let server = server().await;
    let c = cached_client(&server, None).await;
    let (sort, all) = (Sort::default(), Filter::default());
    let page = c.list("INBOX", 0, 60, &sort, &all).await.unwrap();

    // Subjects and people are indexed with the summaries.
    let target = page.items.iter().find(|m| m.subject.split_whitespace().any(|w| w.chars().count() >= 6)).unwrap();
    let word: String = target.subject.split_whitespace().find(|w| w.chars().count() >= 6).unwrap().to_string();
    let word: String = word.chars().filter(|c| c.is_alphanumeric()).collect();
    let by_subject = Filter { text: word.clone(), scope: SearchScope::Subject, ..Default::default() };
    let found = c.list_cached("INBOX", 0, 50, &sort, &by_subject, false).unwrap();
    assert!(found.uids.contains(&target.uid), "\"{word}\" finds \"{}\"", target.subject);
    let sender = target.from[0].email.split('@').next().unwrap().to_string();
    let from = Filter { query: Some(Query::From { value: sender.clone() }), ..Default::default() };
    let from_found = c.list_cached("INBOX", 0, 50, &sort, &from, false).unwrap();
    assert!(from_found.uids.contains(&target.uid), "from:{sender}");
    assert!(from_found.items.iter().all(|m| {
        m.from.iter().any(|a| a.email.contains(&sender) || a.name.as_deref().unwrap_or("").to_lowercase().contains(&sender.to_lowercase()))
    }));

    // Body text only once the message was read.
    let m = c.message("INBOX", target.uid, false, false).await.unwrap();
    let text = m.text.clone().unwrap_or_default();
    let body_word: String = text
        .split(|ch: char| !ch.is_alphanumeric())
        .find(|w| w.chars().count() >= 7 && !target.subject.to_lowercase().contains(&w.to_lowercase()))
        .expect("a long word in the body")
        .to_string();
    let in_body = Filter { text: body_word.clone(), scope: SearchScope::Body, ..Default::default() };
    let hits = c.search_copy(&in_body, 300).unwrap();
    assert!(hits.iter().any(|h| h.uid == target.uid && h.folder == "INBOX"), "body word \"{body_word}\"");

    // Over RPC: cached results at once, then the server's.
    c.folders(false).await.unwrap();
    let quick = dispatch(&c, "messages.searchAll", json!({ "filter": { "text": word }, "cached": true })).await.unwrap();
    assert!(quick.as_array().unwrap().iter().any(|h| h["uid"] == target.uid));
    let grouped = dispatch(&c, "messages.searchAll", json!({ "filter": { "text": word }, "cached": true, "group": true })).await.unwrap();
    assert!(grouped["threads"].is_array());
    let listed = dispatch(&c, "messages.list", json!({ "folder": "INBOX", "filter": { "unread": true }, "cached": true })).await.unwrap();
    assert_eq!(listed["cached"], true);
    assert!(listed["items"].as_array().unwrap().iter().all(|m| m["flags"]["seen"] == false));
    let grouped_list = dispatch(&c, "messages.list", json!({ "folder": "INBOX", "group": true, "cached": true })).await.unwrap();
    assert!(grouped_list["threads"].is_array());
    assert!(dispatch(&c, "messages.list", json!({ "folder": "Nowhere", "cached": true })).await.unwrap().is_null());

    // Status, size, clearing and turning off.
    let status = dispatch(&c, "cache.status", json!({})).await.unwrap();
    assert_eq!(status["available"], true);
    assert_eq!(status["enabled"], true);
    assert!(status["messages"].as_u64().unwrap() >= 60);
    assert_eq!(status["bodies"], 1);
    let sized = dispatch(&c, "cache.configure", json!({ "maxMb": 1 })).await.unwrap();
    assert_eq!(sized["maxMb"], lowmail_core::cache::MIN_MAX_MB);
    let cleared = dispatch(&c, "cache.clear", json!({})).await.unwrap();
    assert_eq!(cleared["messages"], 0);
    assert!(c.list_cached("INBOX", 0, 50, &sort, &all, false).is_none());
    let off = dispatch(&c, "cache.configure", json!({ "enabled": false })).await.unwrap();
    assert_eq!(off["enabled"], false);
    assert!(c.local().is_none());
    assert!(dispatch(&c, "messages.list", json!({ "folder": "INBOX", "cached": true })).await.unwrap().is_null());
    // Everything works as before without it.
    let plain = c.list("INBOX", 0, 10, &sort, &all).await.unwrap();
    assert_eq!(plain.items.len(), 10);
    let on = dispatch(&c, "cache.configure", json!({ "enabled": true })).await.unwrap();
    assert_eq!(on["enabled"], true);
    c.list("INBOX", 0, 10, &sort, &all).await.unwrap();
    assert_eq!(c.local().unwrap().uids("INBOX", plain.uid_validity).unwrap().len(), 10);
}

#[tokio::test]
async fn offline_the_copy_answers_and_changes_wait() {
    let server = server().await;
    let dir = temp_dir();
    let c = cached_client(&server, Some(dir.clone())).await;
    let (sort, all) = (Sort::default(), Filter::default());
    c.folders(true).await.unwrap();
    let page = c.list("INBOX", 0, 20, &sort, &all).await.unwrap();
    let opened = page.items.iter().find(|m| !m.flags.seen).unwrap().uid;
    let read = c.message("INBOX", opened, false, false).await.unwrap();
    let mut events = c.subscribe();

    server.shutdown().await;

    let offline = c.list("INBOX", 0, 20, &sort, &all).await.unwrap();
    assert!(offline.offline);
    assert_eq!(offline.items.len(), 20);
    assert!(c.is_offline());
    loop {
        if let MailEvent::Connection { online } = events.recv().await.unwrap() {
            assert!(!online);
            break;
        }
    }
    // Answered at once now, from the copy.
    let started = std::time::Instant::now();
    assert!(c.list("INBOX", 0, 20, &sort, &all).await.unwrap().offline);
    assert!(started.elapsed() < std::time::Duration::from_secs(1));
    assert!(!c.folders(true).await.unwrap().is_empty());
    let again = c.message("INBOX", opened, false, true).await.unwrap();
    assert_eq!(again.text, read.text);
    assert!(!again.summary.flags.seen, "offline nothing is marked read");
    let rows = c.summaries("INBOX", &page.uids[..5]).await.unwrap();
    assert_eq!(rows.len(), 5);
    let subject_word: String = page.items[0]
        .subject
        .split_whitespace()
        .find(|w| w.chars().count() >= 4)
        .unwrap()
        .chars()
        .filter(|c| c.is_alphanumeric())
        .collect();
    let found = c.search_all(&Filter { text: subject_word, ..Default::default() }).await.unwrap();
    assert!(found.iter().any(|m| m.uid == page.items[0].uid));
    // A message never opened is not there.
    let never = page.items.iter().find(|m| m.uid != opened).unwrap().uid;
    assert!(c.message("INBOX", never, false, false).await.is_err());
    // Changes need the server.
    let err = c.set_flags("INBOX", &[opened], &FlagChange { flagged: Some(true), ..Default::default() }).await.unwrap_err();
    assert_eq!(err.kind, lowmail_core::ErrorKind::Network);
    assert_eq!(dispatch(&c, "cache.status", json!({})).await.unwrap()["offline"], true);

    // Signing in again while the server is away opens from the copy.
    c.close().await;
    drop(c);
    let store = Arc::new(Store::memory().unwrap());
    let account = unreachable_account();
    let back = MailClient::connect_with(account.clone(), "alice".into(), store.clone(), ALICE.into(), 2, Some(policy(Some(dir.clone()))))
        .await
        .expect("opens offline");
    assert!(back.is_offline());
    assert!(back.list("INBOX", 0, 20, &sort, &all).await.unwrap().offline);
    // Not without the permission to (the web server's sign-in).
    let strict = CachePolicy { offline_start: false, ..policy(Some(dir.clone())) };
    assert!(MailClient::connect_with(account, "alice".into(), store, ALICE.into(), 2, Some(strict)).await.is_err());
    back.close().await;
    drop(back);
    let _ = std::fs::remove_dir_all(dir);
}

/// The account at an address where nothing listens.
fn unreachable_account() -> AccountConfig {
    // Any closed port: nothing listens there any more.
    let ep = Endpoint { host: "127.0.0.1".into(), port: 1, security: Security::None, accept_invalid_certs: false };
    AccountConfig {
        id: ALICE.into(),
        label: String::new(),
        name: "Alice".into(),
        email: ALICE.into(),
        username: ALICE.into(),
        imap: ep.clone(),
        smtp: ep,
        sieve: None,
        smtp_auth: true,
    }
}

#[tokio::test]
async fn web_sessions_wipe_the_copy_when_they_end() {
    let server = server().await;
    let dir = temp_dir();
    let store = Arc::new(Store::memory().unwrap());
    let session = CachePolicy { dir: Some(dir.clone()), default_on: true, wipe_on_close: true, offline_start: false };
    let c = MailClient::connect_with(account(&server), "alice".into(), store, ALICE.into(), 2, Some(session)).await.unwrap();
    let page = c.list("INBOX", 0, 10, &Sort::default(), &Filter::default()).await.unwrap();
    c.message("INBOX", page.items[0].uid, false, false).await.unwrap();
    let file = lowmail_core::cache::file_for(&dir, ALICE);
    assert!(file.exists());
    c.close().await;
    assert!(c.local().is_none());
    assert!(!file.exists(), "the copy is deleted at sign-out");
    let _ = std::fs::remove_dir_all(dir);
}

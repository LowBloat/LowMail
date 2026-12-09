//! Calendars and contacts against the test server's CalDAV/CardDAV: the
//! first sync, incremental ones (sync-collection and the etag fallback),
//! deletions and conflicts on both sides, the Agenda's writes, and
//! invitations filed in the calendar.

use std::sync::Arc;

use lowmail_core::dav::{Policy, Status};
use lowmail_core::model::*;
use lowmail_core::rpc::dispatch;
use lowmail_core::service::MailClient;
use lowmail_core::store::Store;
use serde_json::json;

async fn setup(user: &str, password: &str) -> (lowmail_testserver::Server, Arc<MailClient>) {
    let server = lowmail_testserver::start(lowmail_testserver::Config {
        imap_port: 0,
        smtp_port: 0,
        sieve_port: 0,
        dav_port: 0,
        ..Default::default()
    })
    .await
    .unwrap();
    let ep = |addr: std::net::SocketAddr| Endpoint {
        host: addr.ip().to_string(),
        port: addr.port(),
        security: Security::None,
        accept_invalid_certs: false,
    };
    let account = AccountConfig {
        id: user.into(),
        label: String::new(),
        name: "Test".into(),
        email: user.into(),
        username: user.into(),
        imap: ep(server.imap_addr()),
        smtp: ep(server.smtp_addr()),
        sieve: None,
        smtp_auth: true,
    };
    let store = Arc::new(Store::memory().unwrap());
    let client = MailClient::connect(account, password.into(), store, user.into(), 2).await.unwrap();
    // The admin's server (a private address is fine for it); no background
    // loop: the tests sync when they want.
    client.dav().set_policy(Policy { server_url: Some(format!("http://{}/", server.dav_addr())), ..Policy::default() });
    (server, client)
}

async fn sync(c: &MailClient) -> Status {
    let status = c.dav_sync().await;
    assert!(status.error.is_none(), "sync failed: {:?}", status.error);
    status
}

fn contacts(c: &MailClient) -> Vec<Contact> {
    c.store().contacts(c.owner(), "", false, 1000).unwrap()
}

fn contact(c: &MailClient, name: &str) -> Option<Contact> {
    contacts(c).into_iter().find(|x| x.name == name)
}

fn save(c: &MailClient, contact: Contact) -> Contact {
    c.store().save_contact(c.owner(), contact).unwrap()
}

fn person(name: &str, email: &str) -> Contact {
    Contact { name: name.into(), emails: vec![email.into()], ..Default::default() }
}

fn card(uid: &str, name: &str, email: &str, extra: &str) -> String {
    format!("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:{uid}\r\nFN:{name}\r\nEMAIL:{email}\r\n{extra}END:VCARD\r\n")
}

/// The server's card whose text contains `needle`.
fn server_card(server: &lowmail_testserver::Server, book: &str, needle: &str) -> Option<(String, String)> {
    server.dav_list(book).into_iter().find_map(|p| server.dav_get(&p).filter(|(body, _)| body.contains(needle)).map(|(body, _)| (p, body)))
}

#[tokio::test]
async fn contacts_sync_both_ways() {
    let (server, c) = setup("bob@lowmail.test", "bob").await;
    let book = server.dav_collection("bob@lowmail.test", false, "contatos");
    assert!(!c.dav_enabled() || c.dav_status().unwrap().cards == 0);

    // Before the first sync: a contact here, two cards there (one of them
    // the same person, by address).
    let ana = save(&c, Contact { phones: vec!["+55 11 1111".into()], ..person("Ana Local", "ana@example.com") });
    save(&c, person("Carla", "carla@example.com"));
    server
        .dav_put(&format!("{book}bruno.vcf"), &card("bruno", "Bruno Lima", "bruno@example.com", "ADR;TYPE=HOME:;;Rua A;Recife;;;BR\r\n"))
        .unwrap();
    server.dav_put(&format!("{book}ana.vcf"), &card("ana", "Ana Souza", "ana@example.com", "TITLE:Engenheira\r\n")).unwrap();

    let status = sync(&c).await;
    assert!(status.enabled && status.connected);
    assert_eq!(status.linked_book.as_deref(), Some(format!("http://{}{book}", server.dav_addr()).as_str()));
    assert_eq!(status.cards, 3);
    // Joined: one Ana, the server's name, both sides' details.
    let all = contacts(&c);
    assert_eq!(all.iter().filter(|x| x.emails.contains(&"ana@example.com".to_string())).count(), 1);
    let joined = contact(&c, "Ana Souza").expect("joined contact");
    assert_eq!(joined.id, ana.id);
    assert_eq!((joined.job_title.as_str(), joined.phones.clone()), ("Engenheira", vec!["+55 11 1111".to_string()]));
    assert!(contact(&c, "Bruno Lima").is_some());
    // Uploaded: Carla is new there, Ana's phone went into her card.
    assert!(server_card(&server, &book, "FN:Carla").is_some());
    assert!(server_card(&server, &book, "UID:ana").unwrap().1.contains("+55 11 1111"));

    // Nothing changed: nothing written.
    let puts = server.dav_requests("PUT");
    sync(&c).await;
    assert_eq!(server.dav_requests("PUT"), puts);

    // Changed there: changed here.
    server
        .dav_put(&format!("{book}bruno.vcf"), &card("bruno", "Bruno A. Lima", "bruno@example.com", "ADR;TYPE=HOME:;;Rua A;Recife;;;BR\r\n"))
        .unwrap();
    let status = sync(&c).await;
    assert_eq!(status.conflicts, 0);
    assert!(contact(&c, "Bruno A. Lima").is_some() && contact(&c, "Bruno Lima").is_none());

    // Changed here: written there, keeping what LowMail does not show.
    let mut bruno = contact(&c, "Bruno A. Lima").unwrap();
    bruno.notes = "Prefere WhatsApp".into();
    save(&c, bruno);
    sync(&c).await;
    let (_, body) = server_card(&server, &book, "UID:bruno").unwrap();
    assert!(body.contains("NOTE:Prefere WhatsApp") && body.contains("ADR;TYPE=HOME:;;Rua A;Recife;;;BR"), "{body}");

    // Changed on both sides: the server wins, the local edit stays as a copy.
    let mut local = contact(&c, "Bruno A. Lima").unwrap();
    local.name = "Bruno (meu)".into();
    save(&c, local);
    server.dav_put(&format!("{book}bruno.vcf"), &card("bruno", "Bruno Lima Filho", "bruno@example.com", "")).unwrap();
    let status = sync(&c).await;
    assert_eq!(status.conflicts, 1);
    assert!(contact(&c, "Bruno Lima Filho").is_some(), "the server's version");
    assert!(contact(&c, "Bruno (meu)").is_some(), "the local edit, as a copy");
    assert!(server_card(&server, &book, "FN:Bruno (meu)").is_some(), "the copy is uploaded");

    // Deleted there: deleted here; deleted here: deleted there.
    server.dav_delete(&format!("{book}bruno.vcf"));
    let carla = contact(&c, "Carla").unwrap();
    c.store().delete_contacts(c.owner(), &[carla.id]).unwrap();
    sync(&c).await;
    assert!(contact(&c, "Bruno Lima Filho").is_none());
    assert!(server_card(&server, &book, "FN:Carla").is_none());
    assert!(contact(&c, "Bruno (meu)").is_some());

    // Without sync-collection, and with tokens the server forgot: the same
    // changes come through etags.
    server.dav_set_sync_collection(false);
    server.dav_put(&format!("{book}dora.vcf"), &card("dora", "Dora", "dora@example.com", "")).unwrap();
    sync(&c).await;
    assert!(contact(&c, "Dora").is_some());
    server.dav_set_sync_collection(true);
    server.dav_forget_sync_tokens();
    server.dav_delete(&format!("{book}dora.vcf"));
    sync(&c).await;
    assert!(contact(&c, "Dora").is_none());

    // Different fields changed on each side: still a conflict (the card is
    // the unit); the server's card wins and the edit is kept as a copy.
    let mut ana = contact(&c, "Ana Souza").unwrap();
    ana.organization = "Acme".into();
    save(&c, ana);
    let (path, body) = server_card(&server, &book, "UID:ana").unwrap();
    server.dav_put(&path, &body.replace("TITLE:Engenheira", "TITLE:Diretora")).unwrap();
    let status = sync(&c).await;
    assert_eq!(status.conflicts, 1);
    let anas: Vec<Contact> = contacts(&c).into_iter().filter(|x| x.name == "Ana Souza").collect();
    assert_eq!(anas.len(), 2);
    assert!(anas.iter().any(|a| a.job_title == "Diretora" && a.organization.is_empty()));
    assert!(anas.iter().any(|a| a.job_title == "Engenheira" && a.organization == "Acme"));

    // Turning sync off keeps the contacts and forgets the links.
    let before = contacts(&c).len();
    let status = c.dav_configure(lowmail_core::dav::Settings { enabled: Some(false), ..Default::default() }).unwrap();
    assert!(!status.enabled && status.cards == 0 && status.address_books.is_empty());
    assert_eq!(contacts(&c).len(), before);
}

fn event(uid: &str, summary: &str, start: chrono::DateTime<chrono::Utc>, extra: &str) -> String {
    let at = |d: chrono::DateTime<chrono::Utc>| d.format("%Y%m%dT%H%M%SZ").to_string();
    format!(
        "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:{uid}\r\nDTSTAMP:{}\r\nDTSTART:{}\r\nDTEND:{}\r\nSUMMARY:{summary}\r\n{extra}END:VEVENT\r\nEND:VCALENDAR\r\n",
        at(start),
        at(start),
        at(start + chrono::Duration::hours(1))
    )
}

async fn agenda(c: &Arc<MailClient>, from: chrono::DateTime<chrono::Utc>, days: i64) -> Vec<serde_json::Value> {
    let to = from + chrono::Duration::days(days);
    let answer = dispatch(c, "agenda.events", json!({ "from": from.timestamp_millis(), "to": to.timestamp_millis() })).await.unwrap();
    answer["events"].as_array().unwrap().clone()
}

#[tokio::test]
async fn calendars_sync_and_the_agenda_writes() {
    let (server, c) = setup("bob@lowmail.test", "bob").await;
    let cal = server.dav_collection("bob@lowmail.test", true, "calendario");
    let now = chrono::Utc::now();
    let soon = now + chrono::Duration::days(2);
    server.dav_put(&format!("{cal}a.ics"), &event("a", "Planejamento", soon, "")).unwrap();
    server
        .dav_put(&format!("{cal}weekly.ics"), &event("weekly", "Semanal", now - chrono::Duration::days(60), "RRULE:FREQ=WEEKLY\r\n"))
        .unwrap();
    server.dav_put(&format!("{cal}far.ics"), &event("far", "Daqui a dois anos", now + chrono::Duration::days(800), "")).unwrap();

    sync(&c).await;
    let events = agenda(&c, now, 14).await;
    let titles: Vec<&str> = events.iter().map(|e| e["summary"].as_str().unwrap()).collect();
    assert!(titles.contains(&"Planejamento"));
    assert_eq!(titles.iter().filter(|t| **t == "Semanal").count(), 2, "{titles:?}");
    assert!(events.iter().any(|e| e["recurring"] == true));
    let later = agenda(&c, now + chrono::Duration::days(790), 20).await;
    assert!(!later.iter().any(|e| e["summary"] == "Daqui a dois anos"), "outside the kept window");
    assert!(later.iter().any(|e| e["summary"] == "Semanal"), "a series without end is kept whole");

    // Changed and deleted there.
    server.dav_put(&format!("{cal}a.ics"), &event("a", "Planejamento (sala 3)", soon, "")).unwrap();
    server.dav_delete(&format!("{cal}weekly.ics"));
    sync(&c).await;
    let titles: Vec<String> = agenda(&c, now, 14).await.iter().map(|e| e["summary"].as_str().unwrap().to_string()).collect();
    assert_eq!(titles, vec!["Planejamento (sala 3)".to_string()]);

    // Created, changed and deleted here.
    let start = (now + chrono::Duration::days(3)).format("%Y-%m-%dT10:00:00Z").to_string();
    let end = (now + chrono::Duration::days(3)).format("%Y-%m-%dT11:00:00Z").to_string();
    let saved = dispatch(
        &c,
        "agenda.save",
        json!({ "event": { "summary": "Dentista", "location": "Centro", "allDay": false, "start": start, "end": end } }),
    )
    .await
    .unwrap();
    let href = saved["href"].as_str().unwrap().to_string();
    let path = reqwest_path(&href);
    let (body, _) = server.dav_get(&path).expect("on the server");
    assert!(body.contains("SUMMARY:Dentista") && body.contains("LOCATION:Centro"));
    assert!(agenda(&c, now, 14).await.iter().any(|e| e["summary"] == "Dentista" && e["href"] == href.as_str()));
    dispatch(
        &c,
        "agenda.save",
        json!({ "href": href, "event": { "summary": "Dentista (retorno)", "allDay": false, "start": start, "end": end } }),
    )
    .await
    .unwrap();
    let (body, _) = server.dav_get(&path).unwrap();
    assert!(body.contains("SUMMARY:Dentista (retorno)") && body.contains("SEQUENCE:1") && !body.contains("LOCATION"));
    // Changed there meanwhile: the write is refused, nothing is lost.
    server.dav_put(&path, &body.replace("Dentista (retorno)", "Dentista (remarcado)")).unwrap();
    let refused =
        dispatch(&c, "agenda.save", json!({ "href": href, "event": { "summary": "Outro", "allDay": false, "start": start, "end": end } }))
            .await;
    assert_eq!(refused.unwrap_err().kind, lowmail_core::ErrorKind::Invalid);
    assert!(server.dav_get(&path).unwrap().0.contains("Dentista (remarcado)"));
    sync(&c).await;
    dispatch(&c, "agenda.delete", json!({ "href": href })).await.unwrap();
    assert!(server.dav_get(&path).is_none());
    assert!(!agenda(&c, now, 14).await.iter().any(|e| e["href"] == href.as_str()));

    // A whole-day event.
    let day = (now + chrono::Duration::days(4)).format("%Y-%m-%d").to_string();
    dispatch(&c, "agenda.save", json!({ "event": { "summary": "Feriado", "allDay": true, "start": day, "end": day } })).await.unwrap();
    let feriado = agenda(&c, now, 14).await.into_iter().find(|e| e["summary"] == "Feriado").unwrap();
    assert_eq!((feriado["allDay"].as_bool(), feriado["start"]["local"].as_str()), (Some(true), Some(day.as_str())));

    // A hidden calendar leaves the Agenda (and the store).
    let mut settings = c.dav_status().unwrap().settings;
    settings.hidden_calendars = vec![format!("http://{}{cal}", server.dav_addr())];
    c.dav_configure(settings).unwrap();
    sync(&c).await;
    assert!(agenda(&c, now, 14).await.is_empty());
}

/// `http://host:port/path` -> `/path`.
fn reqwest_path(href: &str) -> String {
    let rest = href.split_once("://").unwrap().1;
    rest[rest.find('/').unwrap()..].to_string()
}

#[tokio::test]
async fn invitations_go_into_the_calendar() {
    let (server, c) = setup("alice@lowmail.test", "alice").await;
    sync(&c).await;
    let page = c.list("INBOX", 0, 500, &Sort::default(), &Filter::default()).await.unwrap();
    let uid_of = |id: &str| page.items.iter().find(|m| m.message_id.as_deref() == Some(id)).map(|m| m.uid).expect(id);
    let in_calendar = |uid: &str| {
        ["trabalho", "pessoal"].iter().any(|slug| {
            let coll = server.dav_collection("alice@lowmail.test", true, slug);
            server.dav_list(&coll).iter().any(|p| server.dav_get(p).is_some_and(|(b, _)| b.contains(&format!("UID:{uid}"))))
        })
    };

    // Accepted: in the calendar, with the answer and without METHOD.
    let uid = uid_of("invite-request.seed@lowmail.test");
    let inv = c.message("INBOX", uid, false, false).await.unwrap().invites[0].clone();
    assert!(!inv.in_calendar);
    let answer = dispatch(
        &c,
        "calendar.respond",
        json!({ "folder": "INBOX", "uid": uid, "part": inv.part, "eventUid": inv.uid, "status": "accepted" }),
    )
    .await
    .unwrap();
    assert_eq!(answer["status"], "accepted");
    assert_eq!(answer["calendar"]["type"], "saved", "{answer}");
    assert!(in_calendar("roadmap-q1.seed@acme.com.br"));
    let card = c.message("INBOX", uid, false, false).await.unwrap().invites[0].clone();
    assert!(card.in_calendar);
    let row = c.store().dav_events_by_uid(c.owner(), "roadmap-q1.seed@acme.com.br").unwrap().remove(0);
    let unfolded = row.data.replace("\r\n ", "");
    assert!(!unfolded.contains("METHOD:") && unfolded.contains("PARTSTAT=ACCEPTED:mailto:alice@lowmail.test"), "{unfolded}");

    // Declined: out of it.
    let answer = dispatch(
        &c,
        "calendar.respond",
        json!({ "folder": "INBOX", "uid": uid, "part": inv.part, "eventUid": inv.uid, "status": "declined" }),
    )
    .await
    .unwrap();
    assert_eq!(answer["calendar"]["type"], "removed");
    assert!(!in_calendar("roadmap-q1.seed@acme.com.br"));

    // Cancelled by its organizer: removed when the user asks.
    assert!(in_calendar("fornecedores.seed@acme.com.br"));
    let cancel_uid = uid_of("invite-cancel.seed@lowmail.test");
    let cancel = c.message("INBOX", cancel_uid, false, false).await.unwrap().invites[0].clone();
    assert!(cancel.in_calendar);
    let removed =
        dispatch(&c, "calendar.removeEvent", json!({ "folder": "INBOX", "uid": cancel_uid, "part": cancel.part, "eventUid": cancel.uid }))
            .await
            .unwrap();
    assert_eq!(removed["type"], "removed");
    assert!(!in_calendar("fornecedores.seed@acme.com.br"));

    // A cancellation from someone else does not remove an event.
    let coll = server.dav_collection("alice@lowmail.test", true, "trabalho");
    let stolen = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:fornecedores.seed@acme.com.br\r\nDTSTART:20300101T100000Z\r\nDTEND:20300101T110000Z\r\nSUMMARY:Outro\r\nORGANIZER:mailto:someone@else.example\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n";
    server
        .dav_put(
            &format!("{coll}other.ics"),
            &stolen.replace("20300101", &(chrono::Utc::now() + chrono::Duration::days(3)).format("%Y%m%d").to_string()),
        )
        .unwrap();
    sync(&c).await;
    let refused =
        dispatch(&c, "calendar.removeEvent", json!({ "folder": "INBOX", "uid": cancel_uid, "part": cancel.part, "eventUid": cancel.uid }))
            .await;
    assert_eq!(refused.unwrap_err().kind, lowmail_core::ErrorKind::Invalid);
    assert!(in_calendar("fornecedores.seed@acme.com.br"));

    // An event sent to add (PUBLISH).
    let publish_uid = uid_of("invite-allday.seed@lowmail.test");
    let publish = c.message("INBOX", publish_uid, false, false).await.unwrap().invites[0].clone();
    let added =
        dispatch(&c, "calendar.addEvent", json!({ "folder": "INBOX", "uid": publish_uid, "part": publish.part, "eventUid": publish.uid }))
            .await
            .unwrap();
    assert_eq!(added["type"], "saved");
    assert!(in_calendar("recesso.seed@acme.com.br"));
    // Invitations are answered, not added.
    let request = dispatch(&c, "calendar.addEvent", json!({ "folder": "INBOX", "uid": uid, "part": inv.part, "eventUid": inv.uid })).await;
    assert_eq!(request.unwrap_err().kind, lowmail_core::ErrorKind::Invalid);
}

#[tokio::test]
async fn wrong_passwords_and_missing_servers_are_reported() {
    let (server, c) = setup("bob@lowmail.test", "bob").await;
    let mut settings = c.dav_status().unwrap().settings;
    settings.username = "alice@lowmail.test".into();
    c.dav_configure(settings).unwrap();
    let status = c.dav_sync().await;
    let error = status.error.expect("refused");
    assert_eq!(error.kind, lowmail_core::ErrorKind::Invalid);
    assert!(!status.connected);
    // The web server's users may not name private addresses themselves.
    let refused = c.dav_configure(lowmail_core::dav::Settings { url: format!("http://{}/", server.dav_addr()), ..Default::default() });
    assert_eq!(refused.unwrap_err().kind, lowmail_core::ErrorKind::Invalid);
}

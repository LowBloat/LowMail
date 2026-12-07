//! The CalDAV/CardDAV server over HTTP.

use base64::Engine as _;
use lowmail_testserver::{Config, Server};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

struct Answer {
    status: u16,
    headers: Vec<(String, String)>,
    body: String,
}

impl Answer {
    fn header(&self, name: &str) -> Option<&str> {
        self.headers.iter().find(|(n, _)| n.eq_ignore_ascii_case(name)).map(|(_, v)| v.as_str())
    }
}

async fn start(seed: bool) -> Server {
    lowmail_testserver::start(Config { imap_port: 0, smtp_port: 0, sieve_port: 0, dav_port: 0, seed_demo_data: seed, ..Config::default() })
        .await
        .expect("server starts")
}

async fn request(server: &Server, method: &str, path: &str, auth: Option<(&str, &str)>, headers: &[(&str, &str)], body: &str) -> Answer {
    let mut stream = tokio::net::TcpStream::connect(server.dav_addr()).await.unwrap();
    let mut text = format!("{method} {path} HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\nContent-Length: {}\r\n", body.len());
    if let Some((user, password)) = auth {
        let token = base64::engine::general_purpose::STANDARD.encode(format!("{user}:{password}"));
        text.push_str(&format!("Authorization: Basic {token}\r\n"));
    }
    for (name, value) in headers {
        text.push_str(&format!("{name}: {value}\r\n"));
    }
    text.push_str("\r\n");
    text.push_str(body);
    stream.write_all(text.as_bytes()).await.unwrap();
    let mut raw = Vec::new();
    stream.read_to_end(&mut raw).await.unwrap();
    let raw = String::from_utf8(raw).unwrap();
    let (head, body) = raw.split_once("\r\n\r\n").unwrap();
    let mut lines = head.lines();
    let status = lines.next().unwrap().split_whitespace().nth(1).unwrap().parse().unwrap();
    let headers = lines.filter_map(|l| l.split_once(':').map(|(n, v)| (n.trim().to_string(), v.trim().to_string()))).collect();
    Answer { status, headers, body: body.to_string() }
}

const ALICE: Option<(&str, &str)> = Some(("alice@lowmail.test", "alice"));

fn sync_body(token: &str) -> String {
    format!(
        r#"<?xml version="1.0"?><d:sync-collection xmlns:d="DAV:"><d:sync-token>{token}</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>"#
    )
}

fn token_in(body: &str) -> String {
    let start = body.rfind("<d:sync-token>").unwrap() + "<d:sync-token>".len();
    let end = body[start..].find("</d:sync-token>").unwrap() + start;
    body[start..end].to_string()
}

#[tokio::test]
async fn discovery_and_authentication() {
    let server = start(true).await;
    let r = request(&server, "PROPFIND", "/.well-known/caldav", None, &[], "").await;
    assert_eq!(r.status, 301);
    assert_eq!(r.header("Location"), Some("/dav/"));
    let r = request(&server, "PROPFIND", "/dav/", None, &[("Depth", "0")], "").await;
    assert_eq!(r.status, 401);
    let r = request(&server, "PROPFIND", "/dav/", Some(("alice@lowmail.test", "wrong")), &[("Depth", "0")], "").await;
    assert_eq!(r.status, 401);
    let r = request(&server, "PROPFIND", "/dav/", ALICE, &[("Depth", "0")], "").await;
    assert_eq!(r.status, 207);
    assert!(r.body.contains("<d:href>/dav/principals/alice@lowmail.test/</d:href>"));
    assert!(r.body.contains("/dav/calendars/alice@lowmail.test/") && r.body.contains("/dav/addressbooks/alice@lowmail.test/"));
    // The calendars of the demo, with their colours and sync tokens.
    let r = request(&server, "PROPFIND", "/dav/calendars/alice@lowmail.test/", ALICE, &[("Depth", "1")], "").await;
    assert_eq!(r.status, 207);
    assert!(r.body.contains("Trabalho") && r.body.contains("Pessoal") && r.body.contains("<c:comp name=\"VEVENT\"/>"));
    assert!(r.body.contains("<d:sync-token>http://lowmail.test/sync/"));
    // Someone else's calendars are off limits.
    let r = request(&server, "PROPFIND", "/dav/calendars/bob@lowmail.test/", ALICE, &[("Depth", "1")], "").await;
    assert_eq!(r.status, 403);
}

#[tokio::test]
async fn objects_sync_with_tokens_and_etags() {
    let server = start(false).await;
    let book = server.dav_collection("alice@lowmail.test", false, "contatos");
    let card = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:x\r\nFN:Ana\r\nEND:VCARD\r\n";

    // Initial sync: empty.
    let r = request(&server, "REPORT", &book, ALICE, &[("Depth", "0")], &sync_body("")).await;
    assert_eq!(r.status, 207);
    let token = token_in(&r.body);

    // A new card; creating it again is refused.
    let path = format!("{book}ana.vcf");
    let r = request(&server, "PUT", &path, ALICE, &[("If-None-Match", "*")], card).await;
    assert_eq!(r.status, 201);
    let etag = r.header("ETag").unwrap().to_string();
    assert!(etag.starts_with('"'));
    let r = request(&server, "PUT", &path, ALICE, &[("If-None-Match", "*")], card).await;
    assert_eq!(r.status, 412);
    let r = request(&server, "PUT", &path, ALICE, &[], "not a card").await;
    assert_eq!(r.status, 415);

    // Incremental sync: the new card.
    let r = request(&server, "REPORT", &book, ALICE, &[("Depth", "0")], &sync_body(&token)).await;
    assert!(r.body.contains(&path) && r.body.contains(&etag));
    let token = token_in(&r.body);

    // A stale etag is refused; the right one goes through.
    let r = request(&server, "PUT", &path, ALICE, &[("If-Match", "\"0-0\"")], card).await;
    assert_eq!(r.status, 412);
    let r = request(&server, "PUT", &path, ALICE, &[("If-Match", &etag)], &card.replace("Ana", "Ana Souza")).await;
    assert_eq!(r.status, 204);
    let etag2 = r.header("ETag").unwrap().to_string();
    assert_ne!(etag, etag2);

    // Multiget returns the data; a missing one is a 404 response.
    let body = format!(
        r#"<card:addressbook-multiget xmlns:d="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav"><d:prop><d:getetag/><card:address-data/></d:prop><d:href>{path}</d:href><d:href>{book}gone.vcf</d:href></card:addressbook-multiget>"#
    );
    let r = request(&server, "REPORT", &book, ALICE, &[("Depth", "1")], &body).await;
    assert!(r.body.contains("FN:Ana Souza") && r.body.contains("404 Not Found"));

    // Deleted: a 404 response in the next sync.
    let r = request(&server, "DELETE", &path, ALICE, &[("If-Match", &etag)], "").await;
    assert_eq!(r.status, 412);
    let r = request(&server, "DELETE", &path, ALICE, &[("If-Match", &etag2)], "").await;
    assert_eq!(r.status, 204);
    let r = request(&server, "REPORT", &book, ALICE, &[("Depth", "0")], &sync_body(&token)).await;
    assert!(r.body.contains(&path) && r.body.contains("404 Not Found"));

    // Forgotten tokens are refused with valid-sync-token.
    server.dav_forget_sync_tokens();
    let r = request(&server, "REPORT", &book, ALICE, &[("Depth", "0")], &sync_body(&token)).await;
    assert_eq!(r.status, 403);
    assert!(r.body.contains("valid-sync-token"));

    // Without sync-collection, no sync-token property either.
    server.dav_set_sync_collection(false);
    let r = request(&server, "PROPFIND", &book, ALICE, &[("Depth", "0")], "").await;
    assert!(!r.body.contains("sync-token") && r.body.contains("getctag"));
}

#[tokio::test]
async fn calendar_query_filters_by_time() {
    let server = start(false).await;
    let cal = server.dav_collection("alice@lowmail.test", true, "calendario");
    let event = |uid: &str, start: &str| {
        format!(
            "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:{uid}\r\nDTSTART:{start}\r\nDTEND:{start}\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
        )
    };
    server.dav_put(&format!("{cal}old.ics"), &event("old", "20200101T100000Z")).unwrap();
    server.dav_put(&format!("{cal}new.ics"), &event("new", "20300101T100000Z")).unwrap();
    let body = r#"<c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:getetag/></d:prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:time-range start="20291201T000000Z" end="20300201T000000Z"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>"#;
    let r = request(&server, "REPORT", &cal, ALICE, &[("Depth", "1")], body).await;
    assert_eq!(r.status, 207);
    assert!(r.body.contains("new.ics") && !r.body.contains("old.ics"));
    let r = request(&server, "GET", &format!("{cal}new.ics"), ALICE, &[], "").await;
    assert_eq!(r.status, 200);
    assert!(r.body.contains("UID:new") && r.header("ETag").is_some());
}

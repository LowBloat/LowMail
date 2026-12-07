//! A minimal in-memory CalDAV/CardDAV server (plain HTTP/1.1): enough of
//! RFC 4918, 4791, 6352 and 6578 for LowMail's sync and its tests.
//!
//! Layout, for a user `u` (the mail account's address and password, Basic
//! authentication):
//!
//! - `/.well-known/caldav`, `/.well-known/carddav` redirect to `/dav/`
//! - `/dav/` answers `current-user-principal`
//! - `/dav/principals/u/` has `calendar-home-set` and `addressbook-home-set`
//! - `/dav/calendars/u/<name>/` and `/dav/addressbooks/u/<name>/` hold the
//!   objects (`.ics`, `.vcf`)
//!
//! Supported: PROPFIND (depth 0 and 1), REPORT `sync-collection`,
//! `calendar-query` (time ranges compared roughly: a repeating event
//! matches from its first start on), `calendar-multiget` and
//! `addressbook-multiget`, and GET/PUT/DELETE with strong ETags and
//! `If-Match` / `If-None-Match: *`. No locking, ACLs, scheduling or
//! chunked bodies.

use std::collections::BTreeMap;
use std::sync::Arc;

use base64::Engine as _;
use chrono::{DateTime, Duration, FixedOffset, NaiveDate, NaiveDateTime, Utc};
use parking_lot::Mutex;
use quick_xml::events::Event;
use quick_xml::reader::Reader;
use tokio::io::{AsyncBufReadExt, AsyncReadExt, AsyncWriteExt, BufReader};
use tokio::net::TcpStream;

use crate::store::Store;

const MAX_HEADER: usize = 64 * 1024;
const MAX_BODY: usize = 10 * 1024 * 1024;
const TOKEN_PREFIX: &str = "http://lowmail.test/sync/";
const NS: &str = r#"xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:card="urn:ietf:params:xml:ns:carddav" xmlns:cs="http://calendarserver.org/ns/" xmlns:ic="http://apple.com/ns/ical/""#;

#[derive(Debug, Clone)]
struct Resource {
    body: String,
    etag: String,
    rev: u64,
}

#[derive(Debug, Clone)]
struct Collection {
    calendar: bool,
    name: String,
    color: Option<String>,
    readonly: bool,
    rev: u64,
    resources: BTreeMap<String, Resource>,
    /// (rev, name) of deleted objects, for sync-collection.
    tombstones: Vec<(u64, String)>,
    /// Tokens older than this are refused (`valid-sync-token`).
    min_rev: u64,
}

#[derive(Debug, Default)]
struct Inner {
    /// By path (`/dav/calendars/u/name/`).
    collections: BTreeMap<String, Collection>,
    /// Off: no `sync-token` property and no sync-collection report (the
    /// client falls back to etags).
    no_sync_collection: bool,
    /// Requests answered, by method (tests).
    requests: BTreeMap<String, u32>,
}

/// The calendars and address books of every user.
#[derive(Debug, Default)]
pub(crate) struct DavStore {
    inner: Mutex<Inner>,
}

fn kind_path(calendar: bool) -> &'static str {
    if calendar { "calendars" } else { "addressbooks" }
}

/// The path of a user's collection.
pub(crate) fn collection_path(user: &str, calendar: bool, name: &str) -> String {
    format!("/dav/{}/{}/{name}/", kind_path(calendar), user.to_ascii_lowercase())
}

fn new_etag(rev: u64, body: &str) -> String {
    let mut h: u32 = 2166136261;
    for b in body.bytes() {
        h = (h ^ b as u32).wrapping_mul(16777619);
    }
    format!("\"{rev}-{h:08x}\"")
}

impl DavStore {
    pub(crate) fn add_collection(&self, user: &str, calendar: bool, slug: &str, name: &str, color: Option<&str>) -> String {
        let path = collection_path(user, calendar, slug);
        self.inner.lock().collections.entry(path.clone()).or_insert_with(|| Collection {
            calendar,
            name: name.to_string(),
            color: color.map(str::to_string),
            readonly: false,
            rev: 1,
            resources: BTreeMap::new(),
            tombstones: Vec::new(),
            min_rev: 0,
        });
        path
    }

    /// Writes an object at `path` (in an existing collection); its ETag.
    pub(crate) fn put(&self, path: &str, body: &str) -> Option<String> {
        let (coll, name) = split(path)?;
        let mut inner = self.inner.lock();
        let c = inner.collections.get_mut(&coll)?;
        c.rev += 1;
        let etag = new_etag(c.rev, body);
        c.resources.insert(name, Resource { body: body.to_string(), etag: etag.clone(), rev: c.rev });
        Some(etag)
    }

    pub(crate) fn delete(&self, path: &str) -> bool {
        let Some((coll, name)) = split(path) else { return false };
        let mut inner = self.inner.lock();
        let Some(c) = inner.collections.get_mut(&coll) else { return false };
        if c.resources.remove(&name).is_none() {
            return false;
        }
        c.rev += 1;
        let rev = c.rev;
        c.tombstones.push((rev, name));
        true
    }

    pub(crate) fn get(&self, path: &str) -> Option<(String, String)> {
        let (coll, name) = split(path)?;
        let inner = self.inner.lock();
        inner.collections.get(&coll)?.resources.get(&name).map(|r| (r.body.clone(), r.etag.clone()))
    }

    /// The object paths of a collection.
    pub(crate) fn list(&self, coll: &str) -> Vec<String> {
        let inner = self.inner.lock();
        inner.collections.get(coll).map(|c| c.resources.keys().map(|n| format!("{coll}{n}")).collect()).unwrap_or_default()
    }

    pub(crate) fn set_sync_collection(&self, on: bool) {
        self.inner.lock().no_sync_collection = !on;
    }

    pub(crate) fn set_readonly(&self, coll: &str, readonly: bool) {
        if let Some(c) = self.inner.lock().collections.get_mut(coll) {
            c.readonly = readonly;
        }
    }

    /// Refuses every sync token handed out so far.
    pub(crate) fn forget_tokens(&self) {
        for c in self.inner.lock().collections.values_mut() {
            c.rev += 1;
            c.min_rev = c.rev;
        }
    }

    pub(crate) fn requests(&self, method: &str) -> u32 {
        self.inner.lock().requests.get(method).copied().unwrap_or(0)
    }
}

/// `/dav/kind/u/coll/name` -> (`/dav/kind/u/coll/`, `name`).
fn split(path: &str) -> Option<(String, String)> {
    let (coll, name) = path.rsplit_once('/')?;
    (!name.is_empty()).then(|| (format!("{coll}/"), name.to_string()))
}

// ---- HTTP ----------------------------------------------------------------------

struct Request {
    method: String,
    path: String,
    headers: Vec<(String, String)>,
    body: String,
}

impl Request {
    fn header(&self, name: &str) -> Option<&str> {
        self.headers.iter().find(|(n, _)| n.eq_ignore_ascii_case(name)).map(|(_, v)| v.as_str())
    }
}

struct Response {
    status: u16,
    headers: Vec<(&'static str, String)>,
    body: String,
}

impl Response {
    fn new(status: u16) -> Response {
        Response { status, headers: Vec::new(), body: String::new() }
    }

    fn xml(status: u16, body: String) -> Response {
        Response { status, headers: vec![("Content-Type", "application/xml; charset=utf-8".into())], body }
    }
}

fn reason(status: u16) -> &'static str {
    match status {
        200 => "OK",
        201 => "Created",
        204 => "No Content",
        207 => "Multi-Status",
        301 => "Moved Permanently",
        400 => "Bad Request",
        401 => "Unauthorized",
        403 => "Forbidden",
        404 => "Not Found",
        405 => "Method Not Allowed",
        411 => "Length Required",
        412 => "Precondition Failed",
        413 => "Payload Too Large",
        415 => "Unsupported Media Type",
        _ => "Status",
    }
}

async fn read_request(reader: &mut BufReader<tokio::net::tcp::OwnedReadHalf>) -> Option<Request> {
    let mut head = Vec::new();
    loop {
        let mut line = String::new();
        let n = reader.read_line(&mut line).await.ok()?;
        if n == 0 {
            return None;
        }
        let line = line.trim_end_matches(['\r', '\n']).to_string();
        if line.is_empty() {
            if head.is_empty() {
                continue;
            }
            break;
        }
        head.push(line);
        if head.iter().map(String::len).sum::<usize>() > MAX_HEADER {
            return None;
        }
    }
    let mut first = head[0].split_whitespace();
    let method = first.next()?.to_ascii_uppercase();
    let target = first.next()?.to_string();
    let headers: Vec<(String, String)> =
        head[1..].iter().filter_map(|l| l.split_once(':').map(|(n, v)| (n.trim().to_string(), v.trim().to_string()))).collect();
    let mut request = Request { method, path: decode_path(target.split('?').next().unwrap_or("/")), headers, body: String::new() };
    if request.header("transfer-encoding").is_some() {
        return None;
    }
    let len: usize = request.header("content-length").and_then(|v| v.parse().ok()).unwrap_or(0);
    if len > MAX_BODY {
        return None;
    }
    let mut body = vec![0u8; len];
    reader.read_exact(&mut body).await.ok()?;
    request.body = String::from_utf8_lossy(&body).into_owned();
    Some(request)
}

fn decode_path(path: &str) -> String {
    let bytes = path.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%'
            && let Some(v) = path.get(i + 1..i + 3).and_then(|h| u8::from_str_radix(h, 16).ok())
        {
            out.push(v);
            i += 3;
            continue;
        }
        out.push(bytes[i]);
        i += 1;
    }
    String::from_utf8_lossy(&out).into_owned()
}

/// Serves one connection (keep-alive) until it closes.
pub(crate) async fn handle(stream: TcpStream, store: Arc<Store>, dav: Arc<DavStore>) {
    let (read, mut write) = stream.into_split();
    let mut reader = BufReader::new(read);
    while let Some(request) = read_request(&mut reader).await {
        let close = request.header("connection").is_some_and(|v| v.eq_ignore_ascii_case("close"));
        let response = dav.respond(&store, &request);
        let mut out = format!("HTTP/1.1 {} {}\r\nContent-Length: {}\r\n", response.status, reason(response.status), response.body.len());
        for (name, value) in &response.headers {
            out.push_str(&format!("{name}: {value}\r\n"));
        }
        out.push_str("\r\n");
        out.push_str(&response.body);
        if write.write_all(out.as_bytes()).await.is_err() || close {
            return;
        }
    }
}

// ---- WebDAV ----------------------------------------------------------------------

fn esc(text: &str) -> String {
    quick_xml::escape::partial_escape(text).into_owned()
}

fn multistatus(responses: &[String], extra: &str) -> String {
    format!(r#"<?xml version="1.0" encoding="utf-8"?><d:multistatus {NS}>{}{extra}</d:multistatus>"#, responses.concat())
}

fn ok_response(href: &str, props: &str) -> String {
    format!(
        "<d:response><d:href>{}</d:href><d:propstat><d:prop>{props}</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>",
        esc(href)
    )
}

fn missing_response(href: &str) -> String {
    format!("<d:response><d:href>{}</d:href><d:status>HTTP/1.1 404 Not Found</d:status></d:response>", esc(href))
}

fn principal(user: &str) -> String {
    format!("/dav/principals/{user}/")
}

/// What a request body asks for: its root element, the texts of the
/// elements named `href` and `sync-token`, and the time range.
#[derive(Default)]
struct Query {
    root: String,
    hrefs: Vec<String>,
    token: Option<String>,
    range: Option<(Option<String>, Option<String>)>,
    wants_data: bool,
}

fn query(body: &str) -> Query {
    let mut q = Query::default();
    let mut reader = Reader::from_str(body);
    let mut current = String::new();
    let mut text = String::new();
    loop {
        match reader.read_event() {
            Ok(Event::Start(e)) | Ok(Event::Empty(e)) => {
                let name = e.local_name().as_ref().to_string();
                if q.root.is_empty() {
                    q.root = name.clone();
                }
                if name == "calendar-data" || name == "address-data" {
                    q.wants_data = true;
                }
                if name == "time-range" {
                    let attr =
                        |key: &str| e.attributes().flatten().find(|a| a.key.local_name().as_ref() == key).map(|a| a.value.to_string());
                    q.range = Some((attr("start"), attr("end")));
                }
                if name == "sync-token" {
                    q.token.get_or_insert_with(String::new);
                }
                current = name;
                text.clear();
            }
            Ok(Event::Text(t)) => text.push_str(&t.xml10_content()),
            Ok(Event::GeneralRef(r)) => text.push_str(match r.as_ref() {
                "amp" => "&",
                "lt" => "<",
                "gt" => ">",
                "quot" => "\"",
                "apos" => "'",
                _ => "",
            }),
            Ok(Event::End(_)) => {
                let value = text.trim().to_string();
                match current.as_str() {
                    "href" if !value.is_empty() => q.hrefs.push(decode_path(&value)),
                    "sync-token" => q.token = Some(value),
                    _ => {}
                }
                current.clear();
                text.clear();
            }
            Ok(Event::Eof) | Err(_) => break,
            _ => {}
        }
    }
    q
}

/// `20260101T100000Z`, `20260101T100000` or `20260101` as milliseconds,
/// read as UTC.
fn ics_ms(value: &str) -> Option<i64> {
    let v = value.trim();
    let date = NaiveDate::parse_from_str(v.get(..8)?, "%Y%m%d").ok()?;
    let time = v.get(9..15).and_then(|t| chrono::NaiveTime::parse_from_str(t, "%H%M%S").ok()).unwrap_or_default();
    Some(NaiveDateTime::new(date, time).and_utc().timestamp_millis())
}

/// Whether a calendar object may have an event in `start..end` (with a
/// day of margin for time zones).
fn in_range(body: &str, start: Option<i64>, end: Option<i64>) -> bool {
    let value = |name: &str| {
        body.lines().find_map(|l| {
            let (prop, v) = l.split_once(':')?;
            let prop_name = prop.split(';').next()?;
            prop_name.eq_ignore_ascii_case(name).then(|| v.trim().to_string())
        })
    };
    let Some(first) = value("DTSTART").and_then(|v| ics_ms(&v)) else { return true };
    let day = 24 * 3600 * 1000;
    let last = if value("RRULE").is_some() || value("RDATE").is_some() {
        i64::MAX
    } else {
        value("DTEND").and_then(|v| ics_ms(&v)).unwrap_or(first + day)
    };
    start.is_none_or(|s| last.saturating_add(day) > s) && end.is_none_or(|e| first - day < e)
}

impl DavStore {
    fn respond(&self, store: &Store, req: &Request) -> Response {
        *self.inner.lock().requests.entry(req.method.clone()).or_default() += 1;
        let path = req.path.as_str();
        if path == "/.well-known/caldav" || path == "/.well-known/carddav" {
            let mut r = Response::new(301);
            r.headers.push(("Location", "/dav/".into()));
            return r;
        }
        if !path.starts_with("/dav/") && path != "/dav" {
            return Response::new(404);
        }
        let Some(user) = authenticate(store, req) else {
            let mut r = Response::new(401);
            r.headers.push(("WWW-Authenticate", r#"Basic realm="LowMail test DAV""#.into()));
            return r;
        };
        if req.method == "OPTIONS" {
            let mut r = Response::new(200);
            r.headers.push(("DAV", "1, 3, calendar-access, addressbook".into()));
            r.headers.push(("Allow", "OPTIONS, GET, PUT, DELETE, PROPFIND, REPORT".into()));
            return r;
        }
        let segments: Vec<&str> = path.trim_matches('/').split('/').collect();
        let owner = segments.get(2).copied();
        if owner.is_some_and(|o| !o.eq_ignore_ascii_case(&user)) {
            return Response::new(403);
        }
        match (segments.as_slice(), req.method.as_str()) {
            (["dav"], "PROPFIND") | (["dav", "principals", _], "PROPFIND") => {
                let props = format!(
                    "<d:current-user-principal><d:href>{p}</d:href></d:current-user-principal><d:resourcetype><d:collection/><d:principal/></d:resourcetype><c:calendar-home-set><d:href>/dav/calendars/{u}/</d:href></c:calendar-home-set><card:addressbook-home-set><d:href>/dav/addressbooks/{u}/</d:href></card:addressbook-home-set>",
                    p = esc(&principal(&user)),
                    u = esc(&user)
                );
                let href = if segments.len() == 1 { "/dav/".to_string() } else { principal(&user) };
                Response::xml(207, multistatus(&[ok_response(&href, &props)], ""))
            }
            ([_, kind @ ("calendars" | "addressbooks"), _], "PROPFIND") => self.home(&user, *kind == "calendars", req),
            ([_, "calendars" | "addressbooks", _, _], "PROPFIND") => {
                self.propfind_collection(&format!("{}/", path.trim_end_matches('/')), req)
            }
            ([_, "calendars" | "addressbooks", _, _], "REPORT") => self.report(&format!("{}/", path.trim_end_matches('/')), req),
            ([_, "calendars" | "addressbooks", _, _, _], method) => self.object(path, method, req),
            (_, "PROPFIND" | "REPORT" | "GET" | "PUT" | "DELETE") => Response::new(404),
            _ => Response::new(405),
        }
    }

    fn collection_props(c: &Collection, no_sync: bool) -> String {
        let kind = if c.calendar { "<c:calendar/>" } else { "<card:addressbook/>" };
        let mut props = format!(
            "<d:resourcetype><d:collection/>{kind}</d:resourcetype><d:displayname>{}</d:displayname><cs:getctag>\"{}\"</cs:getctag>",
            esc(&c.name),
            c.rev
        );
        if !no_sync {
            props.push_str(&format!("<d:sync-token>{TOKEN_PREFIX}{}</d:sync-token>", c.rev));
        }
        if c.calendar {
            props.push_str(r#"<c:supported-calendar-component-set><c:comp name="VEVENT"/></c:supported-calendar-component-set>"#);
            if let Some(color) = &c.color {
                props.push_str(&format!("<ic:calendar-color>{}</ic:calendar-color>", esc(color)));
            }
        }
        let write = if c.readonly { "" } else { "<d:privilege><d:write/></d:privilege>" };
        props
            .push_str(&format!("<d:current-user-privilege-set><d:privilege><d:read/></d:privilege>{write}</d:current-user-privilege-set>"));
        props
    }

    fn object_props(c: &Collection, r: &Resource, data: bool) -> String {
        let (ty, tag) = if c.calendar {
            ("text/calendar; charset=utf-8", "c:calendar-data")
        } else {
            ("text/vcard; charset=utf-8", "card:address-data")
        };
        let mut props = format!("<d:getetag>{}</d:getetag><d:getcontenttype>{ty}</d:getcontenttype><d:resourcetype/>", esc(&r.etag));
        if data {
            props.push_str(&format!("<{tag}>{}</{tag}>", esc(&r.body)));
        }
        props
    }

    fn home(&self, user: &str, calendar: bool, req: &Request) -> Response {
        let inner = self.inner.lock();
        let home = format!("/dav/{}/{user}/", kind_path(calendar));
        let mut responses = vec![ok_response(&home, "<d:resourcetype><d:collection/></d:resourcetype>")];
        if req.header("depth") != Some("0") {
            for (path, c) in inner.collections.iter().filter(|(p, c)| p.starts_with(&home) && c.calendar == calendar) {
                responses.push(ok_response(path, &Self::collection_props(c, inner.no_sync_collection)));
            }
        }
        Response::xml(207, multistatus(&responses, ""))
    }

    fn propfind_collection(&self, path: &str, req: &Request) -> Response {
        let inner = self.inner.lock();
        let Some(c) = inner.collections.get(path) else { return Response::new(404) };
        let mut responses = vec![ok_response(path, &Self::collection_props(c, inner.no_sync_collection))];
        if req.header("depth") != Some("0") {
            for (name, r) in &c.resources {
                responses.push(ok_response(&format!("{path}{name}"), &Self::object_props(c, r, false)));
            }
        }
        Response::xml(207, multistatus(&responses, ""))
    }

    fn report(&self, path: &str, req: &Request) -> Response {
        let q = query(&req.body);
        let inner = self.inner.lock();
        let Some(c) = inner.collections.get(path) else { return Response::new(404) };
        match q.root.as_str() {
            "sync-collection" => {
                if inner.no_sync_collection {
                    return Response::new(403);
                }
                let token = q.token.unwrap_or_default();
                let since = if token.is_empty() {
                    Some(0)
                } else {
                    token.strip_prefix(TOKEN_PREFIX).and_then(|t| t.parse::<u64>().ok()).filter(|t| *t >= c.min_rev && *t <= c.rev)
                };
                let Some(since) = since else {
                    return Response::xml(
                        403,
                        format!(r#"<?xml version="1.0" encoding="utf-8"?><d:error {NS}><d:valid-sync-token/></d:error>"#),
                    );
                };
                let mut responses: Vec<String> = c
                    .resources
                    .iter()
                    .filter(|(_, r)| r.rev > since)
                    .map(|(name, r)| ok_response(&format!("{path}{name}"), &Self::object_props(c, r, q.wants_data)))
                    .collect();
                if since > 0 {
                    for (_, name) in c.tombstones.iter().filter(|(rev, name)| *rev > since && !c.resources.contains_key(name)) {
                        responses.push(missing_response(&format!("{path}{name}")));
                    }
                }
                Response::xml(207, multistatus(&responses, &format!("<d:sync-token>{TOKEN_PREFIX}{}</d:sync-token>", c.rev)))
            }
            "calendar-query" if c.calendar => {
                let (start, end) = q.range.clone().unwrap_or_default();
                let (start, end) = (start.as_deref().and_then(ics_ms), end.as_deref().and_then(ics_ms));
                let responses: Vec<String> = c
                    .resources
                    .iter()
                    .filter(|(_, r)| in_range(&r.body, start, end))
                    .map(|(name, r)| ok_response(&format!("{path}{name}"), &Self::object_props(c, r, q.wants_data)))
                    .collect();
                Response::xml(207, multistatus(&responses, ""))
            }
            "calendar-multiget" | "addressbook-multiget" if c.calendar == (q.root == "calendar-multiget") => {
                let responses: Vec<String> = q
                    .hrefs
                    .iter()
                    .map(|href| match href.strip_prefix(path).and_then(|name| c.resources.get(name)) {
                        Some(r) => ok_response(href, &Self::object_props(c, r, true)),
                        None => missing_response(href),
                    })
                    .collect();
                Response::xml(207, multistatus(&responses, ""))
            }
            _ => Response::new(400),
        }
    }

    fn object(&self, path: &str, method: &str, req: &Request) -> Response {
        let Some((coll, name)) = split(path) else { return Response::new(404) };
        let mut inner = self.inner.lock();
        let Some(c) = inner.collections.get_mut(&coll) else { return Response::new(404) };
        let existing = c.resources.get(&name).cloned();
        let if_match = req.header("if-match");
        if let Some(tag) = if_match
            && tag != "*"
            && existing.as_ref().is_none_or(|r| r.etag != tag)
        {
            return Response::new(412);
        }
        match method {
            "GET" => match existing {
                Some(r) => {
                    let ty = if c.calendar { "text/calendar; charset=utf-8" } else { "text/vcard; charset=utf-8" };
                    Response { status: 200, headers: vec![("Content-Type", ty.into()), ("ETag", r.etag)], body: r.body }
                }
                None => Response::new(404),
            },
            "PROPFIND" => match existing {
                Some(r) => Response::xml(207, multistatus(&[ok_response(path, &Self::object_props(c, &r, false))], "")),
                None => Response::new(404),
            },
            "PUT" => {
                if c.readonly {
                    return Response::new(403);
                }
                if req.header("if-none-match") == Some("*") && existing.is_some() {
                    return Response::new(412);
                }
                let kind_ok = if c.calendar { req.body.starts_with("BEGIN:VCALENDAR") } else { req.body.starts_with("BEGIN:VCARD") };
                if !kind_ok {
                    return Response::new(415);
                }
                c.rev += 1;
                let etag = new_etag(c.rev, &req.body);
                c.resources.insert(name, Resource { body: req.body.clone(), etag: etag.clone(), rev: c.rev });
                Response { status: if existing.is_some() { 204 } else { 201 }, headers: vec![("ETag", etag)], body: String::new() }
            }
            "DELETE" => {
                if c.readonly {
                    return Response::new(403);
                }
                if existing.is_none() {
                    return Response::new(404);
                }
                c.resources.remove(&name);
                c.rev += 1;
                let rev = c.rev;
                c.tombstones.push((rev, name));
                Response::new(204)
            }
            _ => Response::new(405),
        }
    }
}

fn authenticate(store: &Store, req: &Request) -> Option<String> {
    let value = req.header("authorization")?;
    let (scheme, data) = value.split_once(' ')?;
    if !scheme.eq_ignore_ascii_case("basic") {
        return None;
    }
    let decoded = base64::engine::general_purpose::STANDARD.decode(data.trim()).ok()?;
    let text = String::from_utf8(decoded).ok()?;
    let (user, password) = text.split_once(':')?;
    let user = user.to_ascii_lowercase();
    let inner = store.lock();
    (inner.account(&user)?.password == password).then_some(user)
}

// ---- demo data -------------------------------------------------------------------

/// A calendar and an address book for every user; the first one's hold
/// demo events (around `now`) and contacts.
pub(crate) fn seed(dav: &DavStore, users: &[(String, String)], now: DateTime<Utc>, demo: bool) {
    for (i, (email, _)) in users.iter().enumerate() {
        let user = email.to_ascii_lowercase();
        if i > 0 || !demo {
            dav.add_collection(&user, true, "calendario", "Calendário", Some("#3E63DDFF"));
            dav.add_collection(&user, false, "contatos", "Contatos", None);
            continue;
        }
        let work = dav.add_collection(&user, true, "trabalho", "Trabalho", Some("#E5484DFF"));
        let personal = dav.add_collection(&user, true, "pessoal", "Pessoal", Some("#30A46CFF"));
        let book = dav.add_collection(&user, false, "contatos", "Contatos", None);
        for (path, body) in demo_events(&user, now, &work, &personal).into_iter().chain(demo_cards(&book)) {
            dav.put(&path, &body);
        }
    }
}

fn ics(body: &str) -> String {
    format!("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//LowMail demo//EN\r\n{}END:VCALENDAR\r\n", body.replace('\n', "\r\n"))
}

const SAO_PAULO: &str = "BEGIN:VTIMEZONE\nTZID:America/Sao_Paulo\nBEGIN:STANDARD\nTZOFFSETFROM:-0300\nTZOFFSETTO:-0300\nTZNAME:-03\nDTSTART:19700101T000000\nEND:STANDARD\nEND:VTIMEZONE\n";

fn demo_events(user: &str, now: DateTime<Utc>, work: &str, personal: &str) -> Vec<(String, String)> {
    let local = now.with_timezone(&FixedOffset::west_opt(3 * 3600).expect("valid offset"));
    let day = |d: i64| (local + Duration::days(d)).format("%Y%m%d").to_string();
    let stamp = now.format("%Y%m%dT%H%M%SZ").to_string();
    let event = |uid: &str, extra: &str| format!("BEGIN:VEVENT\nUID:{uid}\nDTSTAMP:{stamp}\n{extra}END:VEVENT\n");
    vec![
        (
            format!("{work}planejamento.ics"),
            ics(&format!(
                "{SAO_PAULO}{}",
                event(
                    "planejamento.seed@lowmail.test",
                    &format!(
                        "DTSTART;TZID=America/Sao_Paulo:{d}T150000\nDTEND;TZID=America/Sao_Paulo:{d}T160000\nSUMMARY:Reunião de planejamento\nLOCATION:Sala 2\nDESCRIPTION:Prioridades da semana.\n",
                        d = day(0)
                    )
                )
            )),
        ),
        (
            format!("{work}one-on-one.ics"),
            ics(&format!(
                "{SAO_PAULO}{}",
                event(
                    "one-on-one.seed@lowmail.test",
                    &format!(
                        "DTSTART;TZID=America/Sao_Paulo:{}T100000\nDURATION:PT30M\nRRULE:FREQ=WEEKLY\nSUMMARY:1:1 com Carlos\nORGANIZER;CN=Carlos Pereira:mailto:carlos@acme.com.br\nATTENDEE;CN=Carlos Pereira;PARTSTAT=ACCEPTED:mailto:carlos@acme.com.br\nATTENDEE;PARTSTAT=ACCEPTED:mailto:{user}\n",
                        day(-14)
                    )
                )
            )),
        ),
        (
            format!("{work}fornecedores.ics"),
            ics(&event(
                "fornecedores.seed@acme.com.br",
                &format!(
                    "SEQUENCE:0\nDTSTART:{d}T150000Z\nDTEND:{d}T163000Z\nSUMMARY:Almoço com fornecedores\nORGANIZER;CN=Pedro Almeida:mailto:pedro.almeida@acme.com.br\nATTENDEE;PARTSTAT=ACCEPTED:mailto:{user}\n",
                    d = day(5)
                ),
            )),
        ),
        (
            format!("{personal}aniversario.ics"),
            ics(&event(
                "aniversario.seed@lowmail.test",
                &format!("DTSTART;VALUE=DATE:{}\nDTEND;VALUE=DATE:{}\nSUMMARY:Aniversário da Ana\nTRANSP:TRANSPARENT\n", day(2), day(3)),
            )),
        ),
        (
            format!("{personal}dentista.ics"),
            ics(&format!(
                "{SAO_PAULO}{}",
                event(
                    "dentista.seed@lowmail.test",
                    &format!(
                        "DTSTART;TZID=America/Sao_Paulo:{d}T090000\nDTEND;TZID=America/Sao_Paulo:{d}T100000\nSUMMARY:Dentista\n",
                        d = day(7)
                    )
                )
            )),
        ),
    ]
}

fn demo_cards(book: &str) -> Vec<(String, String)> {
    let card = |uid: &str, body: &str| {
        (format!("{book}{uid}.vcf"), format!("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:{uid}\r\n{}END:VCARD\r\n", body.replace('\n', "\r\n")))
    };
    vec![
        card(
            "mariana-costa",
            "FN:Mariana Costa\nN:Costa;Mariana;;;\nEMAIL;TYPE=WORK:mariana.costa@acme.com.br\nTEL;TYPE=CELL:+55 11 98888-1000\nORG:Acme\nTITLE:Gerente de produto\n",
        ),
        card(
            "pedro-almeida",
            "FN:Pedro Almeida\nN:Almeida;Pedro;;;\nEMAIL;TYPE=WORK:pedro.almeida@acme.com.br\nORG:Acme\nCATEGORIES:Fornecedores\n",
        ),
        card(
            "emily-chen",
            "FN:Emily Chen\nN:Chen;Emily;;;\nEMAIL;TYPE=WORK:emily.chen@fabrikam.example\nORG:Fabrikam\nADR;TYPE=WORK:;;5th Avenue\\, 100;New York;NY;;USA\n",
        ),
        card("sarah-johnson", "FN:Sarah Johnson\nN:Johnson;Sarah;;;\nEMAIL:sarah@northwind.example\nTEL:+1 555 0100\nORG:Northwind\n"),
    ]
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_request_bodies() {
        let q = query(
            r#"<?xml version="1.0"?><d:sync-collection xmlns:d="DAV:"><d:sync-token>http://lowmail.test/sync/3</d:sync-token><d:prop><d:getetag/></d:prop></d:sync-collection>"#,
        );
        assert_eq!(q.root, "sync-collection");
        assert_eq!(q.token.as_deref(), Some("http://lowmail.test/sync/3"));
        let q = query(
            r#"<C:calendar-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><C:calendar-data/></D:prop><D:href>/dav/calendars/a%40b/x/1.ics</D:href></C:calendar-multiget>"#,
        );
        assert_eq!(q.root, "calendar-multiget");
        assert!(q.wants_data);
        assert_eq!(q.hrefs, vec!["/dav/calendars/a@b/x/1.ics"]);
        let q = query(
            r#"<c:calendar-query xmlns:c="urn:ietf:params:xml:ns:caldav"><c:time-range start="20260101T000000Z" end="20260201T000000Z"/></c:calendar-query>"#,
        );
        assert_eq!(q.range, Some((Some("20260101T000000Z".into()), Some("20260201T000000Z".into()))));
        assert!(query("<d:sync-collection xmlns:d=\"DAV:\"><d:sync-token/></d:sync-collection>").token.is_some_and(|t| t.is_empty()));
    }

    #[test]
    fn time_ranges_are_rough() {
        let event = "BEGIN:VEVENT\r\nDTSTART:20260110T100000Z\r\nDTEND:20260110T110000Z\r\nEND:VEVENT\r\n";
        let ms = |s: &str| ics_ms(s);
        assert!(in_range(event, ms("20260101T000000Z"), ms("20260201T000000Z")));
        assert!(!in_range(event, ms("20260201T000000Z"), ms("20260301T000000Z")));
        let series = "BEGIN:VEVENT\r\nDTSTART;TZID=X:20250110T100000\r\nRRULE:FREQ=WEEKLY\r\nEND:VEVENT\r\n";
        assert!(in_range(series, ms("20260201T000000Z"), ms("20260301T000000Z")));
        assert!(!in_range(series, ms("20240101T000000Z"), ms("20240201T000000Z")));
    }

    #[test]
    fn objects_keep_etags_and_tombstones() {
        let dav = DavStore::default();
        let coll = dav.add_collection("a@b", false, "book", "Book", None);
        let etag = dav.put(&format!("{coll}x.vcf"), "BEGIN:VCARD\r\nEND:VCARD\r\n").unwrap();
        assert_eq!(dav.get(&format!("{coll}x.vcf")).unwrap().1, etag);
        assert_eq!(dav.list(&coll), vec![format!("{coll}x.vcf")]);
        assert!(dav.delete(&format!("{coll}x.vcf")));
        assert!(dav.list(&coll).is_empty());
        assert!(!dav.delete(&format!("{coll}x.vcf")));
    }
}

//! The XML of WebDAV: request bodies written as text, answers read into a
//! small tree with namespaces resolved (servers use any prefix, or none).

use quick_xml::events::Event;
use quick_xml::reader::NsReader;

use crate::error::{Error, Result};

pub const DAV: &str = "DAV:";
pub const CALDAV: &str = "urn:ietf:params:xml:ns:caldav";
pub const CARDDAV: &str = "urn:ietf:params:xml:ns:carddav";
/// `getctag` (CalendarServer), the collection tag before RFC 6578.
pub const CS: &str = "http://calendarserver.org/ns/";
/// `calendar-color`.
pub const APPLE: &str = "http://apple.com/ns/ical/";

/// Deepest nesting read; multistatus answers need about 8.
const MAX_DEPTH: usize = 64;
/// Most elements read from one answer.
const MAX_ELEMENTS: usize = 500_000;

/// An element: its namespace and local name, children and text.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Element {
    pub ns: String,
    pub name: String,
    pub children: Vec<Element>,
    /// The character data directly inside, unescaped (not trimmed).
    pub text: String,
    /// Attributes by local name (`name="VEVENT"`), unescaped.
    pub attrs: Vec<(String, String)>,
}

impl Element {
    pub fn is(&self, ns: &str, name: &str) -> bool {
        self.ns == ns && self.name == name
    }

    pub fn child(&self, ns: &str, name: &str) -> Option<&Element> {
        self.children.iter().find(|c| c.is(ns, name))
    }

    pub fn children_named<'a>(&'a self, ns: &'a str, name: &'a str) -> impl Iterator<Item = &'a Element> {
        self.children.iter().filter(move |c| c.is(ns, name))
    }

    pub fn attr(&self, name: &str) -> Option<&str> {
        self.attrs.iter().find(|(n, _)| n == name).map(|(_, v)| v.as_str())
    }

    /// The text, trimmed.
    pub fn value(&self) -> &str {
        self.text.trim()
    }

    /// The trimmed text of the child `ns:name`.
    pub fn child_value(&self, ns: &str, name: &str) -> Option<&str> {
        self.child(ns, name).map(Element::value)
    }

    /// Every `DAV:href` inside (at any depth), trimmed.
    pub fn hrefs(&self) -> Vec<String> {
        let mut out = Vec::new();
        self.collect_hrefs(&mut out);
        out
    }

    fn collect_hrefs(&self, out: &mut Vec<String>) {
        if self.is(DAV, "href") {
            out.push(self.value().to_string());
        }
        for c in &self.children {
            c.collect_hrefs(out);
        }
    }
}

/// Parses an XML document into its root element.
pub fn parse(text: &str) -> Result<Element> {
    let bad = |detail: String| Error::server("The calendar and contacts server sent an answer LowMail cannot read.").with_detail(detail);
    let mut reader = NsReader::from_str(text);
    let mut stack: Vec<Element> = Vec::new();
    let mut root: Option<Element> = None;
    let mut count = 0usize;
    loop {
        let (ns, event) = reader.read_resolved_event().map_err(|e| bad(e.to_string()))?;
        let ns = match ns {
            quick_xml::name::ResolveResult::Bound(n) => n.0.to_string(),
            _ => String::new(),
        };
        let empty = matches!(event, Event::Empty(_));
        match event {
            Event::Start(start) | Event::Empty(start) if root.is_none() => {
                count += 1;
                if count > MAX_ELEMENTS || stack.len() >= MAX_DEPTH {
                    return Err(bad("too large or too deep".into()));
                }
                let attrs = start
                    .attributes()
                    .flatten()
                    .filter_map(|a| {
                        Some((
                            a.key.local_name().as_ref().to_string(),
                            a.normalized_value(quick_xml::XmlVersion::Implicit1_0).ok()?.into_owned(),
                        ))
                    })
                    .collect();
                stack.push(Element { ns, name: start.local_name().as_ref().to_string(), attrs, ..Default::default() });
                if empty {
                    // An empty element has no end tag: it closes at once.
                    let done = stack.pop().unwrap_or_default();
                    match stack.last_mut() {
                        Some(parent) => parent.children.push(done),
                        None => root = Some(done),
                    }
                }
            }
            Event::End(_) => {
                let Some(done) = stack.pop() else { continue };
                match stack.last_mut() {
                    Some(parent) => parent.children.push(done),
                    None => root = Some(done),
                }
            }
            Event::Text(t) => {
                if let Some(top) = stack.last_mut() {
                    top.text.push_str(&t.xml10_content());
                }
            }
            Event::CData(c) => {
                if let Some(top) = stack.last_mut() {
                    top.text.push_str(&c.into_inner());
                }
            }
            Event::GeneralRef(r) => {
                if let Some(top) = stack.last_mut() {
                    if r.is_char_ref() {
                        if let Ok(Some(c)) = r.resolve_char_ref() {
                            top.text.push(c);
                        }
                    } else if let Some(s) = quick_xml::escape::resolve_predefined_entity(&r.xml10_content()) {
                        top.text.push_str(s);
                    }
                }
            }
            Event::Eof => break,
            _ => {}
        }
    }
    root.ok_or_else(|| bad("no root element".into()))
}

/// Escapes text for an element or a double-quoted attribute.
pub fn escape(text: &str) -> String {
    quick_xml::escape::escape(text).into_owned()
}

/// One `DAV:response` of a multistatus answer.
#[derive(Debug, Clone, Default)]
pub struct Response {
    pub href: String,
    /// The response's own status (`404` for a removed member in a
    /// sync-collection report), when it has one.
    pub status: Option<u16>,
    /// The properties found with a 2xx status.
    pub props: Vec<Element>,
}

impl Response {
    pub fn prop(&self, ns: &str, name: &str) -> Option<&Element> {
        self.props.iter().find(|p| p.is(ns, name))
    }

    pub fn prop_value(&self, ns: &str, name: &str) -> Option<String> {
        self.prop(ns, name).map(|p| p.value().to_string()).filter(|v| !v.is_empty())
    }

    /// `getetag`, without surrounding spaces.
    pub fn etag(&self) -> Option<String> {
        self.prop_value(DAV, "getetag")
    }

    pub fn is_collection(&self) -> bool {
        self.prop(DAV, "resourcetype").is_some_and(|r| r.child(DAV, "collection").is_some())
    }

    pub fn resource_type(&self, ns: &str, name: &str) -> bool {
        self.prop(DAV, "resourcetype").is_some_and(|r| r.child(ns, name).is_some())
    }
}

/// `HTTP/1.1 404 Not Found` -> 404.
pub fn status_code(line: &str) -> Option<u16> {
    line.split_whitespace().nth(1)?.parse().ok()
}

/// A multistatus answer: its responses and, for sync-collection, the new
/// `sync-token`.
#[derive(Debug, Clone, Default)]
pub struct Multistatus {
    pub responses: Vec<Response>,
    pub sync_token: Option<String>,
}

pub fn multistatus(text: &str) -> Result<Multistatus> {
    let root = parse(text)?;
    if !root.is(DAV, "multistatus") {
        return Err(Error::server("The calendar and contacts server sent an unexpected answer.").with_detail(format!("root {}", root.name)));
    }
    let mut out =
        Multistatus { sync_token: root.child_value(DAV, "sync-token").map(str::to_string).filter(|s| !s.is_empty()), ..Default::default() };
    for r in root.children_named(DAV, "response") {
        let Some(href) = r.child_value(DAV, "href") else { continue };
        let mut response =
            Response { href: href.to_string(), status: r.child_value(DAV, "status").and_then(status_code), props: Vec::new() };
        for ps in r.children_named(DAV, "propstat") {
            let ok = ps.child_value(DAV, "status").and_then(status_code).is_none_or(|s| (200..300).contains(&s));
            if !ok {
                continue;
            }
            if let Some(prop) = ps.child(DAV, "prop") {
                response.props.extend(prop.children.iter().cloned());
            }
        }
        out.responses.push(response);
    }
    Ok(out)
}

/// Whether an error answer names this precondition (`<D:error><D:valid-sync-token/></D:error>`).
pub fn has_precondition(text: &str, ns: &str, name: &str) -> bool {
    parse(text).is_ok_and(|root| root.is(DAV, "error") && root.child(ns, name).is_some())
}

// ---- request bodies ----------------------------------------------------------

const PREFIXES: &str = r#"xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:card="urn:ietf:params:xml:ns:carddav" xmlns:cs="http://calendarserver.org/ns/" xmlns:ic="http://apple.com/ns/ical/""#;

/// `<d:propfind>` asking for `props` (already prefixed: `d:getetag`).
pub fn propfind(props: &[&str]) -> String {
    let list: String = props.iter().map(|p| format!("<{p}/>")).collect();
    format!(r#"<?xml version="1.0" encoding="utf-8"?><d:propfind {PREFIXES}><d:prop>{list}</d:prop></d:propfind>"#)
}

/// RFC 6578 sync-collection from `token` (empty: the first one).
pub fn sync_collection(token: &str) -> String {
    format!(
        r#"<?xml version="1.0" encoding="utf-8"?><d:sync-collection {PREFIXES}><d:sync-token>{}</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>"#,
        escape(token)
    )
}

/// calendar-multiget / addressbook-multiget of `hrefs` with their data.
pub fn multiget(calendar: bool, hrefs: &[String]) -> String {
    let (root, data) =
        if calendar { ("c:calendar-multiget", "c:calendar-data") } else { ("card:addressbook-multiget", "card:address-data") };
    let list: String = hrefs.iter().map(|h| format!("<d:href>{}</d:href>", escape(h))).collect();
    format!(r#"<?xml version="1.0" encoding="utf-8"?><{root} {PREFIXES}><d:prop><d:getetag/><{data}/></d:prop>{list}</{root}>"#)
}

/// calendar-query for the VEVENTs overlapping `start`..`end` (UTC,
/// `20260101T000000Z`), etags only.
pub fn calendar_query(start: &str, end: &str) -> String {
    format!(
        r#"<?xml version="1.0" encoding="utf-8"?><c:calendar-query {PREFIXES}><d:prop><d:getetag/></d:prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:time-range start="{start}" end="{end}"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>"#
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_multistatus_with_any_prefix() {
        let text = r#"<?xml version="1.0"?>
<multistatus xmlns="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:x="http://calendarserver.org/ns/">
  <response>
    <href>/dav/calendars/alice/home/</href>
    <propstat>
      <prop>
        <resourcetype><collection/><C:calendar/></resourcetype>
        <displayname>Casa &amp; trabalho</displayname>
        <x:getctag>"42"</x:getctag>
      </prop>
      <status>HTTP/1.1 200 OK</status>
    </propstat>
    <propstat>
      <prop><sync-token/></prop>
      <status>HTTP/1.1 404 Not Found</status>
    </propstat>
  </response>
  <response>
    <href>/dav/calendars/alice/home/gone.ics</href>
    <status>HTTP/1.1 404 Not Found</status>
  </response>
  <sync-token>http://example.com/sync/7</sync-token>
</multistatus>"#;
        let m = multistatus(text).unwrap();
        assert_eq!(m.sync_token.as_deref(), Some("http://example.com/sync/7"));
        assert_eq!(m.responses.len(), 2);
        let first = &m.responses[0];
        assert!(first.is_collection() && first.resource_type(CALDAV, "calendar"));
        assert_eq!(first.prop_value(DAV, "displayname").as_deref(), Some("Casa & trabalho"));
        assert_eq!(first.prop_value(CS, "getctag").as_deref(), Some("\"42\""));
        assert!(first.prop(DAV, "sync-token").is_none(), "a 404 propstat is left out");
        assert_eq!(m.responses[1].status, Some(404));
    }

    #[test]
    fn reads_cdata_and_character_references() {
        let text = "<d:multistatus xmlns:d=\"DAV:\" xmlns:cal=\"urn:ietf:params:xml:ns:caldav\"><d:response><d:href>/a.ics</d:href><d:propstat><d:prop><cal:calendar-data><![CDATA[BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n]]></cal:calendar-data><d:getetag>&quot;1&#45;2&quot;</d:getetag></d:prop></d:propstat></d:response></d:multistatus>";
        let m = multistatus(text).unwrap();
        assert_eq!(m.responses[0].prop(CALDAV, "calendar-data").unwrap().text, "BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n");
        assert_eq!(m.responses[0].etag().as_deref(), Some("\"1-2\""));
    }

    #[test]
    fn refuses_other_documents() {
        assert!(multistatus("<html><body>Login</body></html>").is_err());
        assert!(multistatus("not xml at all <").is_err());
        assert!(has_precondition(r#"<D:error xmlns:D="DAV:"><D:valid-sync-token/></D:error>"#, DAV, "valid-sync-token"));
    }

    #[test]
    fn escapes_request_values() {
        let body = multiget(false, &["/book/a&b.vcf".into()]);
        assert!(body.contains("<d:href>/book/a&amp;b.vcf</d:href>"));
        assert!(sync_collection("").contains("<d:sync-token></d:sync-token>"));
    }
}

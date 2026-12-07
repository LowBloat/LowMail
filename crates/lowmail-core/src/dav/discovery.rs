//! Finding the user's calendars and address books (RFC 6764, RFC 4791,
//! RFC 6352): the principal (`current-user-principal`, from the address
//! itself or `/.well-known/caldav|carddav`), its `calendar-home-set` and
//! `addressbook-home-set`, and the collections inside them. Without an
//! address, the e-mail domain's DNS SRV records (`_caldavs._tcp`,
//! `_carddavs._tcp`, with a TXT `path=`) and then the domain itself.

use std::time::Duration;

use reqwest::Url;

use super::http::{Http, Reply, status_error};
use super::xml::{self, APPLE, CALDAV, CARDDAV, CS, DAV};
use crate::error::{Error, ErrorKind, Result};

/// Where the calendars and address books live.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Homes {
    pub calendar: Option<Url>,
    pub addressbook: Option<Url>,
}

/// A calendar or address book as listed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Listed {
    pub url: Url,
    pub calendar: bool,
    pub name: String,
    pub color: Option<String>,
    pub readonly: bool,
    pub sync_token: Option<String>,
    pub ctag: Option<String>,
}

fn depth(d: &str) -> Vec<(&'static str, String)> {
    vec![("Depth", d.to_string())]
}

/// The principal named at `url`, or the address itself when it carries the
/// home sets; `None` when it is not a DAV address.
async fn principal_at(http: &Http, url: &Url) -> Result<Option<(Url, Option<Homes>)>> {
    let body = xml::propfind(&["d:current-user-principal", "c:calendar-home-set", "card:addressbook-home-set"]);
    let reply = match http.send_following("PROPFIND", url, &depth("0"), Some(body)).await {
        Ok(r) => r,
        // Another site, a refused redirect: try the next candidate.
        Err(e) if e.kind == ErrorKind::Server => return Ok(None),
        Err(e) => return Err(e),
    };
    if reply.status != 207 {
        return Ok(None);
    }
    let Ok(ms) = xml::multistatus(&reply.body) else { return Ok(None) };
    let Some(r) = ms.responses.first() else { return Ok(None) };
    let homes = homes_of(http, &reply, r)?;
    if let Some(href) = r.prop(DAV, "current-user-principal").and_then(|p| p.hrefs().into_iter().next()) {
        return Ok(Some((http.resolve(&reply.url, &href)?, homes)));
    }
    Ok(homes.map(|h| (reply.url.clone(), Some(h))))
}

fn homes_of(http: &Http, reply: &Reply, r: &xml::Response) -> Result<Option<Homes>> {
    let home = |ns: &str, name: &str| -> Result<Option<Url>> {
        match r.prop(ns, name).and_then(|p| p.hrefs().into_iter().next()) {
            Some(href) => Ok(Some(http.resolve(&reply.url, &href)?)),
            None => Ok(None),
        }
    };
    let homes = Homes { calendar: home(CALDAV, "calendar-home-set")?, addressbook: home(CARDDAV, "addressbook-home-set")? };
    Ok((homes.calendar.is_some() || homes.addressbook.is_some()).then_some(homes))
}

/// The homes for a server address: the address, then its `.well-known`
/// ones.
pub(crate) async fn find(http: &Http, start: &Url) -> Result<Homes> {
    let mut candidates = vec![start.clone()];
    for well_known in ["/.well-known/caldav", "/.well-known/carddav"] {
        if let Ok(u) = start.join(well_known)
            && !candidates.contains(&u)
        {
            candidates.push(u);
        }
    }
    let mut principal = None;
    for url in &candidates {
        if let Some(found) = principal_at(http, url).await? {
            principal = Some(found);
            break;
        }
    }
    let (principal, homes) = principal.ok_or_else(|| {
        Error::not_found("No calendars or address books were found at this address. Check the server address in Settings.")
            .with_detail(format!("no current-user-principal at {start}"))
    })?;
    if let Some(h) = homes.filter(|h| h.calendar.is_some() && h.addressbook.is_some()) {
        return Ok(h);
    }
    let body = xml::propfind(&["c:calendar-home-set", "card:addressbook-home-set"]);
    let reply = http.send_following("PROPFIND", &principal, &depth("0"), Some(body)).await?;
    if reply.status != 207 {
        return Err(status_error(&reply, "the principal"));
    }
    let ms = xml::multistatus(&reply.body)?;
    let found = match ms.responses.first() {
        Some(r) => homes_of(http, &reply, r)?,
        None => None,
    };
    found.ok_or_else(|| {
        Error::not_found("This server has no calendars or address books for your account.").with_detail(format!("principal {principal}"))
    })
}

/// Candidate addresses for an e-mail domain: its DNS SRV records, then the
/// domain and `mail_host` themselves (https).
pub(crate) async fn candidates(domain: &str, mail_host: &str) -> Vec<Url> {
    let mut out: Vec<Url> = Vec::new();
    for service in ["_caldavs._tcp", "_carddavs._tcp"] {
        for url in srv(service, domain).await {
            if !out.contains(&url) {
                out.push(url);
            }
        }
    }
    for host in [domain, mail_host] {
        if let Ok(u) = Url::parse(&format!("https://{host}/"))
            && !host.is_empty()
            && !out.contains(&u)
        {
            out.push(u);
        }
    }
    out
}

/// `https://target:port/path` of the service's SRV record (RFC 6764).
async fn srv(service: &str, domain: &str) -> Vec<Url> {
    let lookup = async {
        let resolver = hickory_resolver::TokioResolver::builder_tokio().ok()?.build().ok()?;
        let name = format!("{service}.{domain}.");
        let answer = resolver.srv_lookup(name.clone()).await.ok()?;
        let mut targets: Vec<(u16, String, u16)> = answer
            .answers()
            .iter()
            .filter_map(|r| match &r.data {
                hickory_resolver::proto::rr::RData::SRV(s) => {
                    Some((s.priority, s.target.to_utf8().trim_end_matches('.').to_ascii_lowercase(), s.port))
                }
                _ => None,
            })
            .filter(|(_, host, port)| !host.is_empty() && *port != 0)
            .collect();
        targets.sort();
        let path = match resolver.txt_lookup(name).await {
            Ok(txt) => txt
                .answers()
                .iter()
                .filter_map(|r| match &r.data {
                    hickory_resolver::proto::rr::RData::TXT(t) => t
                        .txt_data
                        .iter()
                        .filter_map(|d| std::str::from_utf8(d).ok())
                        .find_map(|s| s.strip_prefix("path=").map(str::to_string)),
                    _ => None,
                })
                .next(),
            Err(_) => None,
        };
        let path = path.filter(|p| p.starts_with('/')).unwrap_or_else(|| "/".into());
        Some(targets.into_iter().filter_map(|(_, host, port)| Url::parse(&format!("https://{host}:{port}{path}")).ok()).collect::<Vec<_>>())
    };
    tokio::time::timeout(Duration::from_secs(8), lookup).await.ok().flatten().unwrap_or_default()
}

/// The calendars (with events) and address books in a home.
pub(crate) async fn list(http: &Http, home: &Url) -> Result<Vec<Listed>> {
    let body = xml::propfind(&[
        "d:resourcetype",
        "d:displayname",
        "d:sync-token",
        "d:current-user-privilege-set",
        "cs:getctag",
        "ic:calendar-color",
        "c:supported-calendar-component-set",
    ]);
    let reply = http.send("PROPFIND", home, &depth("1"), Some(body)).await?;
    if reply.status != 207 {
        return Err(status_error(&reply, "the collections"));
    }
    let ms = xml::multistatus(&reply.body)?;
    let mut out = Vec::new();
    for r in &ms.responses {
        let calendar = r.resource_type(CALDAV, "calendar");
        if !calendar && !r.resource_type(CARDDAV, "addressbook") {
            continue;
        }
        if calendar
            && let Some(set) = r.prop(CALDAV, "supported-calendar-component-set")
            && !set.children.is_empty()
            && !set.children.iter().any(|c| c.is(CALDAV, "comp") && c.attr("name").is_some_and(|n| n.eq_ignore_ascii_case("VEVENT")))
        {
            continue;
        }
        let Ok(url) = http.resolve(&reply.url, &r.href) else { continue };
        let readonly = r.prop(DAV, "current-user-privilege-set").is_some_and(|set| {
            let names: Vec<&str> = set.children_named(DAV, "privilege").flat_map(|p| p.children.iter().map(|c| c.name.as_str())).collect();
            !names.iter().any(|n| matches!(*n, "all" | "write" | "write-content" | "bind"))
        });
        let name = r.prop_value(DAV, "displayname").unwrap_or_else(|| {
            url.path_segments().and_then(|mut s| s.rfind(|x| !x.is_empty()).map(str::to_string)).unwrap_or_else(|| url.path().to_string())
        });
        out.push(Listed {
            url,
            calendar,
            name: name.chars().take(200).collect(),
            color: r.prop_value(APPLE, "calendar-color").filter(|c| valid_color(c)).map(|c| c[..7].to_ascii_lowercase()),
            readonly,
            sync_token: r.prop_value(DAV, "sync-token"),
            ctag: r.prop_value(CS, "getctag"),
        });
    }
    Ok(out)
}

/// `#rrggbb` or `#rrggbbaa`.
fn valid_color(c: &str) -> bool {
    let c = c.trim();
    (c.len() == 7 || c.len() == 9) && c.starts_with('#') && c[1..].chars().all(|x| x.is_ascii_hexdigit())
}

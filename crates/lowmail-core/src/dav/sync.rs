//! Two-way CardDAV sync of the contacts with one address book, and CalDAV
//! sync of the calendars' events inside the stored window.
//!
//! Changes on the server come from `sync-collection` (RFC 6578) when the
//! collection has a sync token, else from comparing etags (a PROPFIND of
//! the address book, a `calendar-query` of the window), skipped while the
//! sync token or `getctag` is the same as last time. Changed objects are
//! fetched with `addressbook-multiget` / `calendar-multiget`.
//!
//! Contacts: every saved contact (not the collected addresses) is a card.
//! The store remembers each card's href, etag, the server's text and the
//! contact's fields when both last matched (`snapshot`), so a sync knows
//! which side changed. Writes are conditional (`If-Match`, `If-None-Match`).
//! When both changed, the server wins and the local edit is kept as a copy
//! (a new contact, uploaded as a new card); a contact deleted here but
//! changed on the server comes back; one changed here but deleted there is
//! kept and uploaded again. A write refused with 412 (changed meanwhile)
//! runs the round once more, which then sees the server's change.

use std::collections::{HashMap, HashSet};

use reqwest::Url;

use super::discovery::Listed;
use super::events;
use super::http::{Http, Reply, status_error};
use super::xml::{self, CALDAV, CARDDAV};
use crate::compose;
use crate::error::{Error, Result};
use crate::model::Contact;
use crate::store::{CardRow, CollectionRow, EventRow, Store};
use crate::vcard;

/// Objects asked for in one multiget.
const MULTIGET_BATCH: usize = 50;
/// The calendar's window is compared whole at least this often (it moves).
const FULL_EVERY_MS: i64 = 24 * 3600 * 1000;
/// Rounds of a truncated sync-collection answer (507) followed.
const MAX_SYNC_PAGES: usize = 20;

pub(crate) struct Ctx<'a> {
    pub http: &'a Http,
    pub store: &'a Store,
    pub owner: &'a str,
}

/// The key of an object: its absolute address, normalized.
pub(crate) fn key(http: &Http, base: &Url, href: &str) -> Result<String> {
    Ok(http.resolve(base, href)?.to_string())
}

/// What changed on the server since the stored marks.
#[derive(Debug, Default)]
struct Changes {
    changed: Vec<String>,
    removed: Vec<String>,
    token: Option<String>,
    ctag: Option<String>,
    /// From a whole listing (not incremental).
    full: bool,
}

fn depth(d: &str) -> (&'static str, String) {
    ("Depth", d.to_string())
}

/// `sync-collection` from `token`: (href, etag or `None` when removed) and
/// the new token; `None` when the server no longer takes the token.
async fn sync_report(ctx: &Ctx<'_>, coll: &Listed, token: &str) -> Result<Option<(Vec<(String, Option<String>)>, Option<String>)>> {
    let mut items = Vec::new();
    let mut token = token.to_string();
    for _ in 0..MAX_SYNC_PAGES {
        let reply = ctx.http.send("REPORT", &coll.url, &[depth("0")], Some(xml::sync_collection(&token))).await?;
        if matches!(reply.status, 400 | 403 | 404 | 409 | 412 | 415 | 501) {
            // An expired or unknown token (`valid-sync-token`), or no support.
            return Ok(None);
        }
        if reply.status != 207 {
            return Err(status_error(&reply, "the changes"));
        }
        let ms = xml::multistatus(&reply.body)?;
        let mut truncated = false;
        for r in &ms.responses {
            let k = key(ctx.http, &reply.url, &r.href)?;
            if k == coll.url.as_str() {
                truncated |= r.status == Some(507);
                continue;
            }
            match r.status {
                Some(404) | Some(410) => items.push((k, None)),
                _ => {
                    if let Some(etag) = r.etag() {
                        items.push((k, Some(etag)));
                    } else if r.status.is_none_or(|s| (200..300).contains(&s)) {
                        // No etag given: fetch it to know.
                        items.push((k, Some(String::new())));
                    }
                }
            }
        }
        let Some(next) = ms.sync_token else { return Ok(Some((items, None))) };
        token = next;
        if !truncated {
            return Ok(Some((items, Some(token))));
        }
    }
    Ok(Some((items, Some(token))))
}

/// (href, etag) of the cards of an address book.
async fn list_cards(ctx: &Ctx<'_>, coll: &Listed) -> Result<Vec<(String, String)>> {
    let reply = ctx.http.send("PROPFIND", &coll.url, &[depth("1")], Some(xml::propfind(&["d:getetag", "d:resourcetype"]))).await?;
    if reply.status != 207 {
        return Err(status_error(&reply, "the address book"));
    }
    members(ctx, coll, &reply)
}

/// (href, etag) of the events overlapping `window`.
async fn list_events(ctx: &Ctx<'_>, coll: &Listed, window: (i64, i64)) -> Result<Vec<(String, String)>> {
    let stamp = |ms: i64| chrono::DateTime::from_timestamp_millis(ms).map(|d| d.format("%Y%m%dT%H%M%SZ").to_string()).unwrap_or_default();
    let body = xml::calendar_query(&stamp(window.0), &stamp(window.1));
    let reply = ctx.http.send("REPORT", &coll.url, &[depth("1")], Some(body)).await?;
    if reply.status != 207 {
        return Err(status_error(&reply, "the calendar"));
    }
    members(ctx, coll, &reply)
}

fn members(ctx: &Ctx<'_>, coll: &Listed, reply: &Reply) -> Result<Vec<(String, String)>> {
    let ms = xml::multistatus(&reply.body)?;
    let mut out = Vec::new();
    for r in &ms.responses {
        let k = key(ctx.http, &reply.url, &r.href)?;
        if k == coll.url.as_str() || r.is_collection() || r.status.is_some_and(|s| !(200..300).contains(&s)) {
            continue;
        }
        out.push((k, r.etag().unwrap_or_default()));
    }
    Ok(out)
}

/// What changed since the marks of `stored`; `None` when nothing did.
async fn changes(
    ctx: &Ctx<'_>,
    coll: &Listed,
    stored: Option<&CollectionRow>,
    known: &HashMap<String, Option<String>>,
    window: Option<(i64, i64)>,
    force_full: bool,
) -> Result<Option<Changes>> {
    let stored_token = stored.and_then(|s| s.sync_token.clone());
    let same_token = coll.sync_token.is_some() && stored_token == coll.sync_token;
    let same_ctag = coll.ctag.is_some() && stored.and_then(|s| s.ctag.clone()) == coll.ctag;
    if !force_full && (same_token || (coll.sync_token.is_none() && same_ctag)) {
        return Ok(None);
    }
    let is_new = |k: &str, etag: &str| etag.is_empty() || known.get(k).is_none_or(|e| e.as_deref() != Some(etag));
    if !force_full
        && coll.sync_token.is_some()
        && let Some(token) = stored_token
        && let Some((items, next)) = sync_report(ctx, coll, &token).await?
    {
        let mut ch = Changes { token: next.or_else(|| coll.sync_token.clone()), ctag: coll.ctag.clone(), ..Default::default() };
        for (k, etag) in items {
            match etag {
                None => ch.removed.push(k),
                Some(e) if is_new(&k, &e) => ch.changed.push(k),
                Some(_) => {}
            }
        }
        return Ok(Some(ch));
    }
    let listed = match window {
        Some(w) => list_events(ctx, coll, w).await?,
        None => list_cards(ctx, coll).await?,
    };
    let present: HashSet<&str> = listed.iter().map(|(k, _)| k.as_str()).collect();
    Ok(Some(Changes {
        changed: listed.iter().filter(|(k, e)| is_new(k, e)).map(|(k, _)| k.clone()).collect(),
        removed: known.keys().filter(|k| !present.contains(k.as_str())).cloned().collect(),
        token: coll.sync_token.clone(),
        ctag: coll.ctag.clone(),
        full: true,
    }))
}

/// The objects at `keys` with their etags and text; keys the server no
/// longer has come back in the second list.
async fn multiget(ctx: &Ctx<'_>, coll: &Listed, keys: &[String]) -> Result<(Vec<(String, Option<String>, String)>, Vec<String>)> {
    let (ns, data) = if coll.calendar { (CALDAV, "calendar-data") } else { (CARDDAV, "address-data") };
    let mut found = Vec::new();
    let mut missing = Vec::new();
    for batch in keys.chunks(MULTIGET_BATCH) {
        let paths: Vec<String> = batch.iter().filter_map(|k| Url::parse(k).ok()).map(|u| u.path().to_string()).collect();
        let reply = ctx.http.send("REPORT", &coll.url, &[depth("1")], Some(xml::multiget(coll.calendar, &paths))).await?;
        if reply.status != 207 {
            return Err(status_error(&reply, "the changed items"));
        }
        let ms = xml::multistatus(&reply.body)?;
        let mut seen = HashSet::new();
        for r in &ms.responses {
            let k = key(ctx.http, &reply.url, &r.href)?;
            if let Some(text) = r.prop(ns, data).map(|d| d.text.clone()).filter(|t| !t.trim().is_empty()) {
                seen.insert(k.clone());
                found.push((k, r.etag(), text));
            }
        }
        missing.extend(batch.iter().filter(|k| !seen.contains(*k)).cloned());
    }
    Ok((found, missing))
}

/// The etag of what a write left on the server: the answer's (strong), else
/// asked for.
async fn etag_after_write(http: &Http, url: &Url, reply: &Reply) -> Option<String> {
    if let Some(e) = reply.etag.as_ref().filter(|e| !e.starts_with("W/")) {
        return Some(e.clone());
    }
    let r = http.send("PROPFIND", url, &[depth("0")], Some(xml::propfind(&["d:getetag"]))).await.ok()?;
    if r.status != 207 {
        return None;
    }
    xml::multistatus(&r.body).ok()?.responses.first()?.etag()
}

/// Writes an object: a new one (`etag` `None` and `create`), or over the
/// version `etag`.
pub(crate) async fn put(http: &Http, url: &Url, body: String, etag: Option<&str>, create: bool) -> Result<Reply> {
    let mut headers = Vec::new();
    if create {
        headers.push(("If-None-Match", "*".to_string()));
    } else if let Some(e) = etag {
        headers.push(("If-Match", e.to_string()));
    }
    http.send("PUT", url, &headers, Some(body)).await
}

pub(crate) async fn delete(http: &Http, url: &Url, etag: Option<&str>) -> Result<Reply> {
    let headers: Vec<(&str, String)> = etag.map(|e| vec![("If-Match", e.to_string())]).unwrap_or_default();
    http.send("DELETE", url, &headers, None).await
}

pub(crate) async fn written_etag(http: &Http, url: &Url, reply: &Reply) -> Option<String> {
    etag_after_write(http, url, reply).await
}

// ---- contacts -------------------------------------------------------------------

#[derive(Debug, Default, Clone, Copy)]
pub(crate) struct CardReport {
    pub changed: bool,
    pub conflicts: u32,
}

/// A card as a contact LowMail can keep: addresses it cannot send to and
/// overlong fields left out.
fn contact_of(data: &str) -> Option<Contact> {
    let mut c = vcard::import(data).into_iter().next()?;
    c.emails.retain(|e| compose::validate_address(e.trim()).is_ok());
    c.emails.truncate(50);
    c.phones.truncate(50);
    c.groups.truncate(50);
    c.name = c.name.chars().take(500).collect();
    c.notes = c.notes.chars().take(20_000).collect();
    if c.name.trim().is_empty() && c.emails.is_empty() {
        return None;
    }
    Some(c)
}

fn union(into: &mut Vec<String>, from: &[String], same: impl Fn(&str, &str) -> bool) {
    for x in from {
        if !into.iter().any(|y| same(x, y)) {
            into.push(x.clone());
        }
    }
}

pub(crate) async fn sync_cards(ctx: &Ctx<'_>, book: &Listed) -> Result<CardReport> {
    let mut report = CardReport::default();
    for round in 0..3 {
        if !cards_round(ctx, book, round > 0, &mut report).await? {
            break;
        }
    }
    Ok(report)
}

/// One round; true when a write was refused because the card changed on
/// the server meanwhile (the next round fetches it).
async fn cards_round(ctx: &Ctx<'_>, book: &Listed, force_full: bool, report: &mut CardReport) -> Result<bool> {
    let book_key = book.url.to_string();
    let cards = ctx.store.dav_cards(ctx.owner)?;
    let known: HashMap<String, Option<String>> = cards.iter().map(|c| (c.href.clone(), c.etag.clone())).collect();
    let stored = ctx.store.dav_collections(ctx.owner)?.into_iter().find(|c| c.href == book_key);
    let force = force_full || stored.as_ref().is_none_or(|s| s.sync_token.is_none() && s.ctag.is_none());
    if let Some(ch) = changes(ctx, book, stored.as_ref(), &known, None, force).await? {
        let (found, missing) = multiget(ctx, book, &ch.changed).await?;
        let mut unlinked = None;
        for (k, etag, data) in found {
            apply_card(ctx, &k, etag, &data, &mut unlinked, report)?;
        }
        for k in ch.removed.iter().chain(&missing) {
            remove_card(ctx, k, report)?;
        }
        ctx.store.set_dav_marks(ctx.owner, &book_key, ch.token.as_deref(), ch.ctag.as_deref(), None)?;
    }
    push_cards(ctx, book, report).await
}

/// The contacts not linked to a card yet, read once per round.
type Unlinked = Option<Vec<Contact>>;

fn apply_card(ctx: &Ctx<'_>, k: &str, etag: Option<String>, data: &str, unlinked: &mut Unlinked, report: &mut CardReport) -> Result<()> {
    let Some(mut remote) = contact_of(data) else { return Ok(()) };
    let store = ctx.store;
    match store.dav_card_by_href(ctx.owner, k)? {
        Some(card) => {
            if etag.is_some() && card.etag == etag {
                return Ok(());
            }
            let local = store.contact(ctx.owner, &card.contact_id).ok().filter(|c| !c.collected);
            if let Some(local) =
                local.filter(|l| vcard::sync_fields(l) != card.snapshot && vcard::sync_fields(l) != vcard::sync_fields(&remote))
            {
                // Changed on both sides: the server's wins, the local edit stays as a copy.
                let copy = Contact { id: String::new(), ..local };
                if store.save_contact(ctx.owner, copy).is_ok() {
                    report.conflicts += 1;
                }
            }
            remote.id = card.contact_id.clone();
            let saved = store.save_contact(ctx.owner, remote)?;
            store.put_dav_card(
                ctx.owner,
                &CardRow {
                    contact_id: saved.id.clone(),
                    href: k.to_string(),
                    etag,
                    raw: data.to_string(),
                    snapshot: vcard::sync_fields(&saved),
                },
            )?;
        }
        None => {
            // New on the server. A contact here with one of its addresses
            // that is no card yet is the same person: they are joined (the
            // server's fields win; addresses, phones and groups add up).
            let wanted: Vec<String> = remote.emails.iter().map(|e| e.to_lowercase()).collect();
            let same = if wanted.is_empty() {
                None
            } else {
                if unlinked.is_none() {
                    let linked: HashSet<String> = store.dav_cards(ctx.owner)?.into_iter().map(|c| c.contact_id).collect();
                    *unlinked =
                        Some(store.contacts(ctx.owner, "", false, 100_000)?.into_iter().filter(|c| !linked.contains(&c.id)).collect());
                }
                let list = unlinked.as_mut().expect("read above");
                list.iter().position(|c| c.emails.iter().any(|e| wanted.contains(&e.trim().to_lowercase()))).map(|i| list.swap_remove(i))
            };
            let (saved, snapshot) = match same {
                Some(local) => {
                    remote.id = local.id.clone();
                    let snapshot = vcard::sync_fields(&remote);
                    let mut merged = remote.clone();
                    union(&mut merged.emails, &local.emails, |a, b| a.trim().eq_ignore_ascii_case(b.trim()));
                    union(&mut merged.phones, &local.phones, |a, b| a.trim() == b.trim());
                    union(&mut merged.groups, &local.groups, |a, b| a == b);
                    for (field, mine) in [
                        (&mut merged.organization, &local.organization),
                        (&mut merged.job_title, &local.job_title),
                        (&mut merged.notes, &local.notes),
                    ] {
                        if field.trim().is_empty() {
                            field.clone_from(mine);
                        }
                    }
                    if merged.birthday.is_none() {
                        merged.birthday.clone_from(&local.birthday);
                    }
                    (store.save_contact(ctx.owner, merged)?, snapshot)
                }
                None => {
                    remote.id = String::new();
                    let saved = store.save_contact(ctx.owner, remote)?;
                    let snapshot = vcard::sync_fields(&saved);
                    (saved, snapshot)
                }
            };
            store.put_dav_card(ctx.owner, &CardRow { contact_id: saved.id, href: k.to_string(), etag, raw: data.to_string(), snapshot })?;
        }
    }
    report.changed = true;
    Ok(())
}

fn remove_card(ctx: &Ctx<'_>, k: &str, report: &mut CardReport) -> Result<()> {
    let Some(card) = ctx.store.dav_card_by_href(ctx.owner, k)? else { return Ok(()) };
    match ctx.store.contact(ctx.owner, &card.contact_id).ok() {
        // Changed here, deleted there: kept, and uploaded again.
        Some(local) if vcard::sync_fields(&local) != card.snapshot => report.conflicts += 1,
        Some(_) => {
            ctx.store.delete_contacts(ctx.owner, std::slice::from_ref(&card.contact_id))?;
            report.changed = true;
        }
        None => {}
    }
    ctx.store.delete_dav_card(ctx.owner, &card.contact_id)
}

/// Uploads new and changed contacts and deletes the cards of deleted ones.
async fn push_cards(ctx: &Ctx<'_>, book: &Listed, report: &mut CardReport) -> Result<bool> {
    if book.readonly {
        // A read-only address book only comes here.
        return Ok(false);
    }
    let http = ctx.http;
    let cards: HashMap<String, CardRow> = ctx.store.dav_cards(ctx.owner)?.into_iter().map(|c| (c.contact_id.clone(), c)).collect();
    let contacts = ctx.store.contacts(ctx.owner, "", false, 100_000)?;
    let ids: HashSet<&str> = contacts.iter().map(|c| c.id.as_str()).collect();
    let mut again = false;
    let mut first_error: Option<Error> = None;
    for c in &contacts {
        let fields = vcard::sync_fields(c);
        let (url, body, etag, create) = match cards.get(&c.id) {
            None => {
                let name = format!("{}.vcf", events::file_name(&c.id));
                let url = book.url.join(&name).map_err(|_| Error::internal("Invalid card address."))?;
                (url, vcard::write_card(None, &c.id, c), None, true)
            }
            Some(card) if card.snapshot != fields => {
                let url = http.resolve(&book.url, &card.href)?;
                (url, vcard::write_card(Some(&card.raw), &c.id, c), card.etag.clone(), false)
            }
            Some(_) => continue,
        };
        let reply = match put(http, &url, body.clone(), etag.as_deref(), create).await {
            Ok(r) => r,
            Err(e) => {
                first_error.get_or_insert(e);
                continue;
            }
        };
        match reply.status {
            200..=299 => {
                let etag = etag_after_write(http, &url, &reply).await;
                ctx.store.put_dav_card(
                    ctx.owner,
                    &CardRow { contact_id: c.id.clone(), href: url.to_string(), etag, raw: body, snapshot: fields },
                )?;
                report.changed = true;
            }
            412 => again = true,
            404 | 410 if !create => {
                // Deleted on the server meanwhile: uploaded again as new.
                ctx.store.delete_dav_card(ctx.owner, &c.id)?;
                again = true;
            }
            _ => {
                first_error.get_or_insert(status_error(&reply, "a contact"));
            }
        }
    }
    for card in cards.values().filter(|c| !ids.contains(c.contact_id.as_str())) {
        let url = http.resolve(&book.url, &card.href)?;
        match delete(http, &url, card.etag.as_deref()).await {
            Ok(r) if r.ok() || matches!(r.status, 404 | 410) => {
                ctx.store.delete_dav_card(ctx.owner, &card.contact_id)?;
                report.changed = true;
            }
            Ok(r) if r.status == 412 => again = true,
            Ok(r) => {
                first_error.get_or_insert(status_error(&r, "a contact"));
            }
            Err(e) => {
                first_error.get_or_insert(e);
            }
        }
    }
    match first_error {
        Some(e) => Err(e),
        None => Ok(again),
    }
}

// ---- calendars ------------------------------------------------------------------

/// Brings the stored events of one calendar up to date; true when any
/// changed.
pub(crate) async fn sync_calendar(ctx: &Ctx<'_>, cal: &Listed, now: i64) -> Result<bool> {
    let cal_key = cal.url.to_string();
    let window = events::window(now);
    let known: HashMap<String, Option<String>> = ctx.store.dav_event_tags(ctx.owner, &cal_key)?.into_iter().collect();
    let stored = ctx.store.dav_collections(ctx.owner)?.into_iter().find(|c| c.href == cal_key);
    let force_full = stored.as_ref().is_none_or(|s| now - s.full_at > FULL_EVERY_MS);
    let Some(ch) = changes(ctx, cal, stored.as_ref(), &known, Some(window), force_full).await? else { return Ok(false) };
    let (found, missing) = multiget(ctx, cal, &ch.changed).await?;
    let mut changed = false;
    for (k, etag, data) in found {
        if known.get(&k).is_some_and(|e| e.is_some() && *e == etag) {
            continue;
        }
        match events::bounds(&data) {
            Some((uid, lo, hi)) if hi > window.0 && lo < window.1 => {
                ctx.store.put_dav_event(
                    ctx.owner,
                    &EventRow { href: k, calendar: cal_key.clone(), etag, uid, data, start_ms: lo, end_ms: hi },
                )?;
                changed = true;
            }
            _ => {
                if known.contains_key(&k) {
                    ctx.store.delete_dav_event(ctx.owner, &k)?;
                    changed = true;
                }
            }
        }
    }
    for k in ch.removed.iter().chain(&missing) {
        if known.contains_key(k) {
            ctx.store.delete_dav_event(ctx.owner, k)?;
            changed = true;
        }
    }
    ctx.store.set_dav_marks(ctx.owner, &cal_key, ch.token.as_deref(), ch.ctag.as_deref(), ch.full.then_some(now))?;
    Ok(changed)
}

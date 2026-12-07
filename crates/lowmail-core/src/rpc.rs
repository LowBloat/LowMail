//! The one API of the UI: `dispatch(method, params)`. The web server exposes
//! it as `POST /api/rpc/<method>` and the desktop app as the `rpc` command,
//! so both front ends run exactly the same code. Binary transfers (uploads,
//! downloads) are handled by each host.

use std::sync::Arc;

use serde::Deserialize;
use serde::de::DeserializeOwned;
use serde_json::{Value, json};

use crate::compose::QuoteStyle;
use crate::error::{Error, Result};
use crate::model::*;
use crate::service::{FlagChange, MailClient};
use crate::sieve::Filters;
use crate::vcard;

pub(crate) fn params<T: DeserializeOwned>(value: Value) -> Result<T> {
    let value = if value.is_null() { json!({}) } else { value };
    serde_json::from_value(value).map_err(|e| Error::invalid("Invalid request.").with_detail(e.to_string()))
}

pub(crate) fn ok<T: serde::Serialize>(value: T) -> Result<Value> {
    serde_json::to_value(value).map_err(|e| Error::internal("Could not encode the answer.").with_detail(e.to_string()))
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct FolderArg {
    path: String,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct MessagesArg {
    folder: String,
    uids: Vec<u32>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct MessageArg {
    folder: String,
    uid: u32,
}

pub async fn dispatch(client: &Arc<MailClient>, method: &str, p: Value) -> Result<Value> {
    let owner = client.owner().to_string();
    let store = client.store().clone();
    match method {
        "account.info" => ok(client.info()),

        // ---- folders ----
        "folders.list" => {
            #[derive(Deserialize)]
            struct A {
                #[serde(default = "yes")]
                counts: bool,
            }
            let a: A = params(p)?;
            ok(client.folders(a.counts).await?)
        }
        "folders.counts" => {
            #[derive(Deserialize)]
            struct A {
                paths: Vec<String>,
            }
            let a: A = params(p)?;
            ok(client.counts(&a.paths).await?)
        }
        "folders.create" => {
            #[derive(Deserialize)]
            struct A {
                parent: Option<String>,
                name: String,
            }
            let a: A = params(p)?;
            ok(json!({ "path": client.create_folder(a.parent, &a.name).await? }))
        }
        "folders.rename" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                path: String,
                name: String,
                /// Present to move the folder; `null` moves it to the top level.
                #[serde(default, deserialize_with = "double_option")]
                parent: Option<Option<String>>,
            }
            let a: A = params(p)?;
            ok(json!({ "path": client.rename_folder(&a.path, &a.name, a.parent).await? }))
        }
        "folders.delete" => {
            let a: FolderArg = params(p)?;
            client.delete_folder(&a.path).await?;
            ok(())
        }
        "folders.subscribe" => {
            #[derive(Deserialize)]
            struct A {
                path: String,
                subscribed: bool,
            }
            let a: A = params(p)?;
            client.set_subscribed(&a.path, a.subscribed).await?;
            ok(())
        }
        "folders.empty" => {
            let a: FolderArg = params(p)?;
            client.empty_folder(&a.path).await?;
            ok(())
        }
        "folders.markRead" => {
            let a: FolderArg = params(p)?;
            client.mark_folder_read(&a.path).await?;
            ok(())
        }

        // ---- messages ----
        "messages.list" => {
            #[derive(Deserialize)]
            struct A {
                folder: String,
                #[serde(default)]
                offset: u32,
                #[serde(default = "page_size")]
                limit: u32,
                #[serde(default)]
                sort: Sort,
                #[serde(default)]
                filter: Filter,
                /// Grouped by conversation (the page carries `threads`).
                #[serde(default)]
                group: bool,
                /// From the local copy alone, at once: the page, or `null`
                /// when the folder is not kept (see `cache.rs`).
                #[serde(default)]
                cached: bool,
            }
            let a: A = params(p)?;
            if a.cached {
                ok(client.list_cached(&a.folder, a.offset, a.limit, &a.sort, &a.filter, a.group))
            } else if a.group {
                ok(client.list_conversations(&a.folder, a.offset, a.limit, &a.sort, &a.filter).await?)
            } else {
                ok(client.list(&a.folder, a.offset, a.limit, &a.sort, &a.filter).await?)
            }
        }
        "messages.summaries" => {
            let a: MessagesArg = params(p)?;
            ok(client.summaries(&a.folder, &a.uids).await?)
        }
        "messages.searchAll" => {
            #[derive(Deserialize)]
            struct A {
                filter: Filter,
                /// Grouped by conversation: `{ items, threads }` instead of the list.
                #[serde(default)]
                group: bool,
                /// From the local copy's index alone, at once (`null`
                /// without a copy).
                #[serde(default)]
                cached: bool,
            }
            let a: A = params(p)?;
            if a.cached {
                if let Some(q) = &a.filter.query {
                    crate::imap::validate_query(q)?;
                }
                let found = client.search_copy(&a.filter, 300);
                return match found {
                    Some(items) if a.group => {
                        let threads = crate::threads::group_summaries(&items);
                        ok(GroupedResults { items, threads })
                    }
                    other => ok(other),
                };
            }
            if a.group { ok(client.search_all_conversations(&a.filter).await?) } else { ok(client.search_all(&a.filter).await?) }
        }
        "messages.get" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                folder: String,
                uid: u32,
                #[serde(default)]
                allow_remote: bool,
                #[serde(default)]
                mark_seen: bool,
            }
            let a: A = params(p)?;
            ok(client.open_message(&a.folder, a.uid, a.allow_remote, a.mark_seen).await?)
        }
        "messages.thread" => {
            let a: MessageArg = params(p)?;
            ok(client.thread(&a.folder, a.uid).await?)
        }
        "messages.attachmentData" => {
            #[derive(Deserialize)]
            struct A {
                folder: String,
                uid: u32,
                part: String,
            }
            let a: A = params(p)?;
            ok(json!({ "url": client.attachment_data(&a.folder, a.uid, &a.part).await? }))
        }
        "messages.source" => {
            let a: MessageArg = params(p)?;
            let raw = client.raw(&a.folder, a.uid).await?;
            ok(json!({ "source": String::from_utf8_lossy(&raw) }))
        }
        "messages.flags" => {
            #[derive(Deserialize)]
            struct A {
                folder: String,
                uids: Vec<u32>,
                change: FlagChange,
            }
            let a: A = params(p)?;
            client.set_flags(&a.folder, &a.uids, &a.change).await?;
            ok(())
        }
        "messages.move" | "messages.copy" => {
            #[derive(Deserialize)]
            struct A {
                folder: String,
                uids: Vec<u32>,
                dest: String,
            }
            let a: A = params(p)?;
            if method == "messages.move" {
                ok(client.move_messages(&a.folder, &a.uids, &a.dest).await?)
            } else {
                ok(client.copy_messages(&a.folder, &a.uids, &a.dest).await?)
            }
        }
        "messages.delete" => {
            #[derive(Deserialize)]
            struct A {
                folder: String,
                uids: Vec<u32>,
                #[serde(default)]
                permanent: bool,
            }
            let a: A = params(p)?;
            ok(client.delete_messages(&a.folder, &a.uids, a.permanent).await?)
        }
        "messages.archive" => {
            let a: MessagesArg = params(p)?;
            ok(client.archive(&a.folder, &a.uids).await?)
        }
        "messages.junk" => {
            #[derive(Deserialize)]
            struct A {
                folder: String,
                uids: Vec<u32>,
                junk: bool,
            }
            let a: A = params(p)?;
            ok(client.junk(&a.folder, &a.uids, a.junk).await?)
        }
        "messages.sendReceipt" => {
            let a: MessageArg = params(p)?;
            client.send_receipt(&a.folder, a.uid).await?;
            ok(())
        }
        "messages.unsubscribe" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                folder: String,
                uid: u32,
                /// Another way the message offers, after the first one failed.
                #[serde(default)]
                method: Option<UnsubscribeMethod>,
                /// The "Keep a copy in Sent" setting, for the e-mail.
                #[serde(default = "yes")]
                save_copy: bool,
            }
            let a: A = params(p)?;
            ok(client.unsubscribe(&a.folder, a.uid, a.method, a.save_copy).await?)
        }

        // ---- composing ----
        "compose.prepare" => {
            #[derive(Deserialize)]
            struct A {
                #[serde(default)]
                mode: ComposeMode,
                #[serde(default)]
                source: Option<MessageRef>,
                #[serde(default = "yes")]
                html: bool,
                #[serde(default)]
                style: QuoteStyle,
            }
            let a: A = params(p)?;
            ok(client.prepare(a.mode, a.source, a.html, &a.style).await?)
        }
        "compose.saveDraft" => {
            #[derive(Deserialize)]
            struct A {
                draft: Draft,
            }
            let a: A = params(p)?;
            ok(client.save_draft(a.draft).await?)
        }
        "compose.discardDraft" => {
            let a: MessageArg = params(p)?;
            client.discard_draft(&MessageRef { folder: a.folder, uid: a.uid }).await?;
            ok(())
        }
        "compose.send" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                draft: Draft,
                #[serde(default = "yes")]
                save_copy: bool,
            }
            let a: A = params(p)?;
            ok(client.send(a.draft, a.save_copy).await?)
        }
        // ---- outbox (undo send) ----
        "messages.sendLater" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                #[serde(alias = "message")]
                draft: Draft,
                #[serde(default = "yes")]
                save_copy: bool,
                /// Seconds from now, measured by the engine's clock (undo send).
                #[serde(default)]
                delay_seconds: Option<u32>,
                /// Milliseconds since the epoch.
                #[serde(default)]
                send_at: Option<i64>,
            }
            let a: A = params(p)?;
            let send_at = match (a.send_at, a.delay_seconds) {
                (Some(at), _) => at,
                (None, Some(secs)) => crate::outbox::now_ms() + i64::from(secs) * 1000,
                (None, None) => return Err(Error::invalid("Say when to send the message.")),
            };
            ok(client.send_later(a.draft, a.save_copy, send_at)?)
        }
        "messages.cancelSend" => {
            #[derive(Deserialize)]
            struct A {
                id: String,
            }
            let a: A = params(p)?;
            ok(client.cancel_send(&a.id)?)
        }
        "messages.outboxDismiss" => {
            #[derive(Deserialize)]
            struct A {
                id: String,
            }
            let a: A = params(p)?;
            client.dismiss_send(&a.id)?;
            ok(())
        }
        "messages.outbox" => ok(client.outbox()),
        // ---- scheduled sending (kept in the store) ----
        "scheduled.create" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                draft: Draft,
                #[serde(default = "yes")]
                save_copy: bool,
                /// Milliseconds since the epoch.
                send_at: i64,
            }
            let a: A = params(p)?;
            ok(client.schedule_send(a.draft, a.save_copy, a.send_at).await?)
        }
        "scheduled.list" => ok(client.scheduled()?),
        "scheduled.cancel" => {
            #[derive(Deserialize)]
            struct A {
                id: String,
            }
            let a: A = params(p)?;
            ok(client.cancel_scheduled(&a.id)?)
        }
        "scheduled.reschedule" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                id: String,
                send_at: i64,
            }
            let a: A = params(p)?;
            ok(client.reschedule(&a.id, a.send_at)?)
        }
        // ---- snooze ----
        "messages.snooze" => {
            #[derive(Deserialize)]
            struct A {
                folder: String,
                uids: Vec<u32>,
                /// Milliseconds since the epoch.
                until: i64,
            }
            let a: A = params(p)?;
            ok(client.snooze(&a.folder, &a.uids, a.until).await?)
        }
        "messages.unsnooze" => {
            let a: MessagesArg = params(p)?;
            client.unsnooze(&a.folder, &a.uids).await?;
            ok(())
        }
        // ---- labels ----
        "labels.list" => ok(client.labels().await?),
        "labels.save" => {
            #[derive(Deserialize)]
            struct A {
                label: Label,
            }
            let a: A = params(p)?;
            ok(client.save_label(a.label).await?)
        }
        "labels.delete" => {
            #[derive(Deserialize)]
            struct A {
                id: String,
            }
            let a: A = params(p)?;
            client.delete_label(&a.id).await?;
            ok(())
        }
        "messages.labels" => {
            #[derive(Deserialize)]
            struct A {
                folder: String,
                uids: Vec<u32>,
                #[serde(default)]
                add: Vec<String>,
                #[serde(default)]
                remove: Vec<String>,
            }
            let a: A = params(p)?;
            client.set_labels(&a.folder, &a.uids, &a.add, &a.remove).await?;
            ok(())
        }
        "compose.suggest" => {
            #[derive(Deserialize)]
            struct A {
                query: String,
            }
            let a: A = params(p)?;
            // Contact groups come first, as `group:<name>`; picking one adds its members.
            let q = a.query.trim().to_lowercase();
            let mut out: Vec<Address> = store
                .contact_groups(&owner)?
                .into_iter()
                .filter(|g| !q.is_empty() && g.to_lowercase().contains(&q))
                .take(3)
                .map(|g| Address::new(Some(g.clone()), format!("group:{g}")))
                .collect();
            out.extend(store.suggest(&owner, &a.query, 12)?);
            ok(out)
        }
        "contacts.groupMembers" => {
            #[derive(Deserialize)]
            struct A {
                group: String,
            }
            let a: A = params(p)?;
            let members: Vec<Address> = store
                .contacts(&owner, "", false, 100_000)?
                .into_iter()
                .filter(|c| c.groups.iter().any(|g| g == &a.group))
                .filter_map(|c| c.emails.first().map(|e| Address::new(Some(c.name.clone()), e.clone())))
                .collect();
            ok(members)
        }
        "uploads.delete" => {
            #[derive(Deserialize)]
            struct A {
                id: String,
            }
            let a: A = params(p)?;
            client.delete_upload(&a.id);
            ok(())
        }

        // ---- identities ----
        "identities.list" => ok(client.identities()?),
        "identities.save" => {
            #[derive(Deserialize)]
            struct A {
                identity: Identity,
            }
            let a: A = params(p)?;
            ok(store.save_identity(&owner, a.identity)?)
        }
        "identities.delete" => {
            #[derive(Deserialize)]
            struct A {
                id: String,
            }
            let a: A = params(p)?;
            store.delete_identity(&owner, &a.id)?;
            ok(())
        }

        // ---- contacts ----
        "contacts.list" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                #[serde(default)]
                query: String,
                #[serde(default)]
                include_collected: bool,
            }
            let a: A = params(p)?;
            ok(store.contacts(&owner, &a.query, a.include_collected, 5000)?)
        }
        "contacts.get" => {
            #[derive(Deserialize)]
            struct A {
                id: String,
            }
            let a: A = params(p)?;
            ok(store.contact(&owner, &a.id)?)
        }
        "contacts.save" => {
            #[derive(Deserialize)]
            struct A {
                contact: Contact,
            }
            let a: A = params(p)?;
            let saved = store.save_contact(&owner, a.contact)?;
            client.dav_touch();
            ok(saved)
        }
        "contacts.delete" => {
            #[derive(Deserialize)]
            struct A {
                ids: Vec<String>,
            }
            let a: A = params(p)?;
            store.delete_contacts(&owner, &a.ids)?;
            client.dav_touch();
            ok(())
        }
        "contacts.groups" => ok(store.contact_groups(&owner)?),
        "contacts.import" => {
            #[derive(Deserialize)]
            struct A {
                text: String,
                #[serde(default)]
                group: Option<String>,
            }
            let a: A = params(p)?;
            let text = a.text.trim_start_matches('\u{feff}');
            let contacts = if text.trim_start().to_ascii_uppercase().starts_with("BEGIN:VCARD") {
                vcard::import(text)
            } else {
                vcard::import_csv(text)
            };
            let existing = store.contacts(&owner, "", false, 100_000)?;
            let (mut added, mut skipped) = (0, 0);
            for mut c in contacts {
                let duplicate = c.emails.iter().any(|e| existing.iter().any(|x| x.emails.iter().any(|y| y.eq_ignore_ascii_case(e))));
                if duplicate {
                    skipped += 1;
                    continue;
                }
                if let Some(g) = a.group.as_ref().filter(|g| !g.trim().is_empty())
                    && !c.groups.contains(g)
                {
                    c.groups.push(g.trim().to_string());
                }
                c.emails.retain(|e| crate::compose::validate_address(e).is_ok());
                match store.save_contact(&owner, c) {
                    Ok(_) => added += 1,
                    Err(_) => skipped += 1,
                }
            }
            if added > 0 {
                client.dav_touch();
            }
            ok(json!({ "added": added, "skipped": skipped }))
        }
        "contacts.export" => {
            #[derive(Deserialize)]
            struct A {
                #[serde(default)]
                ids: Option<Vec<String>>,
            }
            let a: A = params(p)?;
            let mut contacts = store.contacts(&owner, "", false, 100_000)?;
            if let Some(ids) = a.ids {
                contacts.retain(|c| ids.contains(&c.id));
            }
            ok(json!({ "vcard": vcard::export(&contacts) }))
        }

        // ---- settings, quota, filters ----
        "settings.get" => ok(store.get_value(&owner, "settings")?.unwrap_or_else(|| json!({}))),
        "settings.set" => {
            #[derive(Deserialize)]
            struct A {
                settings: Value,
            }
            let a: A = params(p)?;
            store.set_value(&owner, "settings", &a.settings)?;
            ok(())
        }
        // The local copy of the mail (`cache.rs`).
        "cache.status" => ok(client.cache_status()),
        "cache.configure" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                #[serde(default)]
                enabled: Option<bool>,
                #[serde(default)]
                max_mb: Option<u32>,
            }
            let a: A = params(p)?;
            ok(client.configure_cache(a.enabled, a.max_mb)?)
        }
        "cache.clear" => ok(client.clear_cache()?),
        "searches.list" => ok(store.saved_searches(&owner)?),
        "searches.save" => {
            #[derive(Deserialize)]
            struct A {
                search: SavedSearch,
            }
            let a: A = params(p)?;
            ok(store.save_search(&owner, a.search)?)
        }
        "searches.delete" => {
            #[derive(Deserialize)]
            struct A {
                id: String,
            }
            let a: A = params(p)?;
            store.delete_search(&owner, &a.id)?;
            ok(())
        }
        "quota.get" => ok(client.quota().await?),
        "filters.get" => ok(client.filters().await?),
        "filters.save" => {
            #[derive(Deserialize)]
            struct A {
                filters: Filters,
            }
            let a: A = params(p)?;
            client.save_filters(&a.filters).await?;
            ok(())
        }
        // ---- invitations and the screener ----
        "calendar.respond" => ok(client.respond_invite(params(p)?).await?),
        "calendar.addEvent" | "calendar.removeEvent" => {
            #[derive(Deserialize)]
            #[serde(rename_all = "camelCase")]
            struct A {
                folder: String,
                uid: u32,
                part: String,
                event_uid: String,
                #[serde(default)]
                calendar: Option<String>,
            }
            let a: A = params(p)?;
            if method == "calendar.addEvent" {
                ok(client.calendar_add_event(&a.folder, a.uid, &a.part, &a.event_uid, a.calendar).await?)
            } else {
                ok(client.calendar_remove_event(&a.folder, a.uid, &a.part, &a.event_uid).await?)
            }
        }
        m if m.starts_with("dav.") || m.starts_with("agenda.") => crate::dav::dispatch(client, m, p).await,
        m if m.starts_with("screener.") => crate::screener::dispatch(client, m, p).await,
        m if m.starts_with("ai.") => crate::ai::dispatch(client, m, p).await,
        m if m.starts_with("followups.") => crate::followup::dispatch(client, m, p).await,
        m if m.starts_with("pgp.") => crate::pgp::dispatch(client, m, p).await,
        _ => Err(Error::not_found(format!("Unknown method: {method}"))),
    }
}

fn yes() -> bool {
    true
}

fn page_size() -> u32 {
    100
}

fn double_option<'de, D>(deserializer: D) -> std::result::Result<Option<Option<String>>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    Option::<String>::deserialize(deserializer).map(Some)
}

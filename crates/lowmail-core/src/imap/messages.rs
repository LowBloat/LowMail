//! Listing, reading, flagging and moving messages.

use std::collections::{HashMap, HashSet};

use async_imap::imap_proto::{BodyStructure, MailboxDatum, Response};
use async_imap::types::Flag;
use futures::TryStreamExt;

use super::search::{self, Attachments, build_criteria_with};
use super::{Conn, quote, uid_set};
use crate::error::{Error, Result};
use crate::mime;
use crate::model::{Filter, Flags, MessageSummary, Sort, SortField};
use crate::threads::{self, Links};

/// Header fields the list needs; the rest of the message stays on the server.
const LIST_HEADERS: &str = "DATE FROM TO CC SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE";
/// Most UIDs per command, to keep command lines reasonable.
const CHUNK: usize = 500;
/// Most messages whose BODYSTRUCTURE one `has:attachment` search checks.
const MAX_CHECKS: usize = 10_000;
/// What conversations need of a message.
const THREAD_QUERY: &str = "(UID INTERNALDATE BODY.PEEK[HEADER.FIELDS (DATE SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES)])";
/// Largest `THREAD` answer read (a folder of a million messages fits).
const MAX_THREAD_ANSWER: usize = 64 << 20;

/// The size of the literal announced at the end of a response line (`{12}`).
fn literal_size(line: &str) -> usize {
    let Some(open) = line.strip_suffix('}').and_then(|l| l.rfind('{').map(|i| &l[i + 1..])) else { return 0 };
    open.trim_end_matches('+').parse().unwrap_or(0)
}

/// What decides whether a message matches a query with `has:attachment`.
#[derive(Debug, Clone, Copy)]
enum Need {
    Always,
    Never,
    /// Matches if it has files.
    Files,
    /// Matches if it has none.
    NoFiles,
}

impl Need {
    fn depends(self) -> bool {
        matches!(self, Need::Files | Need::NoFiles)
    }
}

impl Conn {
    /// UIDs of the selected folder matching `filter`, in `sort` order.
    pub async fn sorted_uids(&mut self, sort: &Sort, filter: &Filter) -> Result<Vec<u32>> {
        self.query_uids(filter, Some(sort), usize::MAX).await
    }

    /// Up to `limit` UIDs matching `filter`, newest (highest UID) first.
    pub async fn newest_uids(&mut self, filter: &Filter, limit: usize) -> Result<Vec<u32>> {
        self.query_uids(filter, None, limit).await
    }

    /// Up to `limit` UIDs matching `filter`, in `sort` order or newest first.
    ///
    /// `has:attachment` (see `search.rs`) is searched twice: once as the
    /// content-type approximation, once as "no message has files". A message
    /// both searches agree on needs no check; for the others the answer
    /// depends on whether it really has files, which its BODYSTRUCTURE tells.
    /// This is exact for any tree (OR, NOT) and needs no UID set in the
    /// command. Messages are checked in result order, so a limited search
    /// stops early; verdicts are cached; at most [`MAX_CHECKS`] unchecked
    /// messages are looked at per search, and past that the content type
    /// decides (later searches check further).
    async fn query_uids(&mut self, filter: &Filter, sort: Option<&Sort>, limit: usize) -> Result<Vec<u32>> {
        if let Some(q) = &filter.query {
            search::validate(q)?;
        }
        let literal_plus = self.caps.has("LITERAL+");
        let usage = search::attachment_use(filter.query.as_ref());
        let (approx, utf8) = build_criteria_with(filter, literal_plus, Attachments::Approx);
        if !usage.top_level && !usage.nested {
            let mut uids = self.ordered_uids(sort, &approx, utf8).await?;
            uids.truncate(limit);
            return Ok(uids);
        }
        let needs: Vec<(u32, Need)> = if usage.nested {
            let (never, _) = build_criteria_with(filter, literal_plus, Attachments::Never);
            let ordered = self.ordered_uids(sort, &format!("OR ({approx}) ({never})"), utf8).await?;
            let with_files: HashSet<u32> = self.raw_search(&approx, utf8).await?.into_iter().collect();
            let without: HashSet<u32> = self.raw_search(&never, utf8).await?.into_iter().collect();
            ordered
                .into_iter()
                .map(|uid| {
                    let need = match (with_files.contains(&uid), without.contains(&uid)) {
                        (true, true) => Need::Always,
                        (true, false) => Need::Files,
                        (false, true) => Need::NoFiles,
                        // Changed between the commands.
                        (false, false) => Need::Never,
                    };
                    (uid, need)
                })
                .collect()
        } else {
            // Required: a message without files never matches.
            self.ordered_uids(sort, &approx, utf8).await?.into_iter().map(|uid| (uid, Need::Files)).collect()
        };
        self.resolve_attachments(&needs, limit).await
    }

    /// UIDs matching `criteria`, in `sort` order or newest first.
    async fn ordered_uids(&mut self, sort: Option<&Sort>, criteria: &str, utf8: bool) -> Result<Vec<u32>> {
        match sort {
            Some(sort) => self.sort_criteria(sort, criteria, utf8).await,
            None => {
                let mut uids = self.raw_search(criteria, utf8).await?;
                uids.sort_unstable_by(|a, b| b.cmp(a));
                Ok(uids)
            }
        }
    }

    /// The first `limit` of `needs` that match, checking BODYSTRUCTURE where
    /// the answer depends on attachments.
    async fn resolve_attachments(&mut self, needs: &[(u32, Need)], limit: usize) -> Result<Vec<u32>> {
        let (folder, validity) = self.selected.as_ref().map(|s| (s.path.clone(), s.uid_validity)).unwrap_or_default();
        let mut out = Vec::new();
        let mut checked = 0usize;
        let mut i = 0;
        while i < needs.len() && out.len() < limit {
            // The next window: up to CHUNK messages without a verdict yet.
            let mut unknown = Vec::new();
            let mut end = i;
            {
                let verdicts = self.verdicts.lock();
                while end < needs.len() && unknown.len() < CHUNK {
                    let (uid, need) = needs[end];
                    if need.depends() && verdicts.get(&folder, validity, uid).is_none() {
                        unknown.push(uid);
                    }
                    end += 1;
                }
            }
            let attempted = !unknown.is_empty() && checked < MAX_CHECKS;
            let fresh = if attempted {
                checked += unknown.len();
                self.attachment_verdicts(&folder, validity, &unknown).await?
            } else {
                HashMap::new()
            };
            {
                let verdicts = self.verdicts.lock();
                for &(uid, need) in &needs[i..end] {
                    let files = fresh.get(&uid).copied().or_else(|| verdicts.get(&folder, validity, uid));
                    let keep = match (need, files) {
                        (Need::Always, _) => true,
                        (Need::Never, _) => false,
                        (Need::Files, Some(f)) => f,
                        (Need::NoFiles, Some(f)) => !f,
                        // Checked but gone: deleted meanwhile.
                        (_, None) if attempted => false,
                        // Past the budget: the content type decides.
                        (Need::Files, None) => true,
                        (Need::NoFiles, None) => false,
                    };
                    if keep {
                        out.push(uid);
                        if out.len() >= limit {
                            break;
                        }
                    }
                }
            }
            i = end;
        }
        Ok(out)
    }

    /// Whether each of `uids` has files attached, by its BODYSTRUCTURE; also
    /// remembered in the account's verdicts.
    async fn attachment_verdicts(&mut self, folder: &str, validity: u32, uids: &[u32]) -> Result<HashMap<u32, bool>> {
        let mut out = HashMap::new();
        for chunk in uids.chunks(CHUNK) {
            let fetches: Vec<_> = self.session.uid_fetch(uid_set(chunk), "(UID BODYSTRUCTURE)").await?.try_collect().await?;
            for fetch in &fetches {
                if let (Some(uid), Some(structure)) = (fetch.uid, fetch.bodystructure()) {
                    out.insert(uid, has_attachments(structure));
                }
            }
        }
        self.drain_unsolicited();
        let mut verdicts = self.verdicts.lock();
        for (&uid, &files) in &out {
            verdicts.put(folder, validity, uid, files);
        }
        Ok(out)
    }

    /// `UID SORT` with these criteria, or a search ordered by arrival when
    /// the server cannot sort.
    async fn sort_criteria(&mut self, sort: &Sort, criteria: &str, utf8: bool) -> Result<Vec<u32>> {
        if self.caps.has("SORT") {
            let key = match sort.field {
                SortField::Date => "DATE",
                SortField::Arrival => "ARRIVAL",
                SortField::From => "FROM",
                SortField::To => "TO",
                SortField::Subject => "SUBJECT",
                SortField::Size => "SIZE",
            };
            let program = if sort.descending { format!("REVERSE {key}") } else { key.to_string() };
            // Some servers only sort in US-ASCII; plain criteria are fine with it.
            let charsets: &[&str] = if utf8 { &["UTF-8"] } else { &["UTF-8", "US-ASCII"] };
            for charset in charsets {
                let mut uids: Vec<u32> = Vec::new();
                let result = self
                    .raw_each(&format!("UID SORT ({program}) {charset} {criteria}"), |resp| {
                        if let Response::MailboxData(MailboxDatum::Sort(list)) = resp {
                            uids.extend_from_slice(list);
                        }
                    })
                    .await;
                match result {
                    Ok(()) => return Ok(uids),
                    Err(e) if e.kind == crate::error::ErrorKind::Server => continue,
                    Err(e) => return Err(e),
                }
            }
            // SORT refused: search and order by arrival below.
        }
        let mut uids = self.raw_search(criteria, utf8).await?;
        // Without SORT, UIDs follow arrival order, which is close to date order.
        uids.sort_unstable();
        if sort.descending {
            uids.reverse();
        }
        Ok(uids)
    }

    /// `UID SEARCH` with these criteria. Retries without `CHARSET UTF-8`
    /// for servers that refuse it (UTF-8 inside quotes still works on most).
    async fn raw_search(&mut self, criteria: &str, utf8: bool) -> Result<Vec<u32>> {
        let attempts: &[&str] = if utf8 { &["CHARSET UTF-8 ", ""] } else { &[""] };
        let mut last = None;
        for charset in attempts {
            let mut uids = Vec::new();
            let result = self
                .raw_each(&format!("UID SEARCH {charset}{criteria}"), |resp| {
                    if let Response::MailboxData(MailboxDatum::Search(list)) = resp {
                        uids.extend_from_slice(list);
                    }
                })
                .await;
            match result {
                Ok(()) => return Ok(uids),
                Err(e) if e.kind == crate::error::ErrorKind::Server => last = Some(e),
                Err(e) => return Err(e),
            }
        }
        Err(last.unwrap_or_else(|| crate::error::Error::server("The server refused the search.")))
    }

    /// Summaries of `uids` in the selected folder, in the order given.
    pub async fn fetch_summaries(&mut self, folder: &str, uids: &[u32]) -> Result<Vec<MessageSummary>> {
        if uids.is_empty() {
            return Ok(Vec::new());
        }
        let query = format!("(UID FLAGS INTERNALDATE RFC822.SIZE BODYSTRUCTURE BODY.PEEK[HEADER.FIELDS ({LIST_HEADERS})])");
        let mut found: HashMap<u32, MessageSummary> = HashMap::new();
        for chunk in uids.chunks(CHUNK) {
            let fetches: Vec<_> = self.session.uid_fetch(uid_set(chunk), &query).await?.try_collect().await?;
            for fetch in &fetches {
                let Some(uid) = fetch.uid else { continue };
                let flags = flags_of(fetch.flags());
                let internal = fetch.internal_date().map(|d| d.timestamp_millis());
                let has_attachments = fetch.bodystructure().map(has_attachments).unwrap_or(false);
                let header = fetch.header().unwrap_or_default();
                let summary = mime::summary_from_headers(header, folder, uid, fetch.size.unwrap_or(0), internal, flags, has_attachments);
                found.insert(uid, summary);
            }
        }
        self.drain_unsolicited();
        // The paperclips are has:attachment's verdicts too.
        if let Some(sel) = self.selected.as_ref().filter(|s| s.path == folder) {
            let mut verdicts = self.verdicts.lock();
            for s in found.values() {
                verdicts.put(folder, sel.uid_validity, s.uid, s.has_attachments);
            }
        }
        Ok(uids.iter().filter_map(|u| found.remove(u)).collect())
    }

    /// The whole message, without marking it read.
    pub async fn fetch_raw(&mut self, uid: u32) -> Result<(Vec<u8>, Flags)> {
        let fetches: Vec<_> = self.session.uid_fetch(uid.to_string(), "(UID FLAGS BODY.PEEK[])").await?.try_collect().await?;
        self.drain_unsolicited();
        for fetch in &fetches {
            if fetch.uid == Some(uid)
                && let Some(body) = fetch.body()
            {
                return Ok((body.to_vec(), flags_of(fetch.flags())));
            }
        }
        Err(Error::not_found("The message no longer exists. It may have been moved or deleted."))
    }

    /// Adds and removes flags (`\Seen`, `$Forwarded`...) on `uids`.
    pub async fn store_flags(&mut self, uids: &[u32], add: &[&str], remove: &[&str]) -> Result<()> {
        for chunk in uids.chunks(CHUNK) {
            let set = uid_set(chunk);
            if !add.is_empty() {
                self.raw(&format!("UID STORE {set} +FLAGS.SILENT ({})", add.join(" "))).await?;
            }
            if !remove.is_empty() {
                self.raw(&format!("UID STORE {set} -FLAGS.SILENT ({})", remove.join(" "))).await?;
            }
        }
        self.drain_unsolicited();
        Ok(())
    }

    /// Flags every message of the selected folder.
    pub async fn store_flags_all(&mut self, add: &[&str]) -> Result<()> {
        if self.selected.as_ref().is_some_and(|s| s.exists == 0) {
            return Ok(());
        }
        self.raw(&format!("UID STORE 1:* +FLAGS.SILENT ({})", add.join(" "))).await?;
        self.drain_unsolicited();
        Ok(())
    }

    /// Runs a COPY or MOVE and returns the UIDs the messages got in the
    /// destination (`COPYUID`, UIDPLUS), when the server tells them.
    async fn transfer(&mut self, command: &str) -> Result<Vec<u32>> {
        use async_imap::imap_proto::ResponseCode;
        use async_imap::imap_proto::rfc4315::UidSetMember;
        let mut created = Vec::new();
        self.raw_each(command, |resp| {
            let outcome = match resp {
                Response::Data { outcome, .. } | Response::Done { outcome, .. } => outcome,
                _ => return,
            };
            if let Some(ResponseCode::CopyUid(_, _, dest)) = &outcome.code {
                for member in dest {
                    match member {
                        UidSetMember::Uid(u) => created.push(*u),
                        UidSetMember::UidRange(r) => created.extend(r.clone()),
                    }
                }
            }
        })
        .await?;
        Ok(created)
    }

    pub async fn copy_uids(&mut self, uids: &[u32], dest: &str) -> Result<Vec<u32>> {
        let mut created = Vec::new();
        for chunk in uids.chunks(CHUNK) {
            created.extend(self.transfer(&format!("UID COPY {} {}", uid_set(chunk), quote(dest))).await?);
        }
        Ok(created)
    }

    /// Moves `uids` to `dest`; returns their new UIDs there when known.
    pub async fn move_uids(&mut self, uids: &[u32], dest: &str) -> Result<Vec<u32>> {
        let mut created = Vec::new();
        if self.caps.has("MOVE") {
            for chunk in uids.chunks(CHUNK) {
                created.extend(self.transfer(&format!("UID MOVE {} {}", uid_set(chunk), quote(dest))).await?);
            }
        } else {
            created = self.copy_uids(uids, dest).await?;
            self.store_flags(uids, &["\\Deleted"], &[]).await?;
            self.expunge_uids(uids).await?;
        }
        self.drain_unsolicited();
        Ok(created)
    }

    /// Removes `uids` for good (they must already be flagged `\Deleted`).
    pub async fn expunge_uids(&mut self, uids: &[u32]) -> Result<()> {
        if self.caps.has("UIDPLUS") {
            for chunk in uids.chunks(CHUNK) {
                self.raw(&format!("UID EXPUNGE {}", uid_set(chunk))).await?;
            }
        } else {
            // Plain EXPUNGE removes every \Deleted message. Messages another
            // client flagged must survive, so they lose the flag meanwhile.
            let mut others: Vec<u32> = Vec::new();
            self.raw_each("UID SEARCH DELETED", |resp| {
                if let Response::MailboxData(MailboxDatum::Search(list)) = resp {
                    others.extend(list.iter().copied().filter(|u| !uids.contains(u)));
                }
            })
            .await?;
            for chunk in others.chunks(CHUNK) {
                self.raw(&format!("UID STORE {} -FLAGS.SILENT (\\Deleted)", uid_set(chunk))).await?;
            }
            let expunged = self.raw("EXPUNGE").await;
            for chunk in others.chunks(CHUNK) {
                let _ = self.raw(&format!("UID STORE {} +FLAGS.SILENT (\\Deleted)", uid_set(chunk))).await;
            }
            expunged?;
        }
        self.drain_unsolicited();
        Ok(())
    }

    /// Leaves the selected folder without expunging it (CLOSE would).
    pub async fn unselect(&mut self) {
        if self.selected.take().is_some() {
            if self.caps.has("UNSELECT") {
                let _ = self.raw("UNSELECT").await;
            } else {
                // Selecting another folder deselects without expunging.
                let _ = self.raw("EXAMINE INBOX").await;
            }
        }
    }

    pub async fn delete_uids(&mut self, uids: &[u32]) -> Result<()> {
        self.store_flags(uids, &["\\Deleted"], &[]).await?;
        self.expunge_uids(uids).await
    }

    /// Empties the selected folder.
    pub async fn delete_all(&mut self) -> Result<()> {
        if self.selected.as_ref().is_some_and(|s| s.exists == 0) {
            return Ok(());
        }
        self.raw("UID STORE 1:* +FLAGS.SILENT (\\Deleted)").await?;
        self.raw("EXPUNGE").await?;
        self.drain_unsolicited();
        Ok(())
    }

    /// UIDs in the selected folder of messages with one of `ids` as their
    /// Message-ID or among their References (one conversation).
    pub async fn related_uids(&mut self, ids: &[String]) -> Result<Vec<u32>> {
        let keys: Vec<String> = ids
            .iter()
            .take(20)
            .map(|id| {
                let id = super::search::astring(&format!("<{}>", id.trim_matches(|c| c == '<' || c == '>')), false);
                format!("OR HEADER Message-ID {id} HEADER References {id}")
            })
            .collect();
        let Some((first, rest)) = keys.split_first() else { return Ok(Vec::new()) };
        // OR is binary: OR (OR a b) c ...
        let criteria = rest.iter().fold(first.clone(), |acc, k| format!("OR ({acc}) ({k})"));
        let mut uids = Vec::new();
        self.raw_each(&format!("UID SEARCH UNDELETED ({criteria})"), |resp| {
            if let Response::MailboxData(MailboxDatum::Search(list)) = resp {
                uids.extend_from_slice(list);
            }
        })
        .await?;
        Ok(uids)
    }

    /// Every UID of the selected folder.
    pub async fn all_uids(&mut self) -> Result<Vec<u32>> {
        if self.selected.as_ref().is_some_and(|s| s.exists == 0) {
            return Ok(Vec::new());
        }
        self.raw_search("ALL", false).await
    }

    /// What threading needs of `uids` (ids, subject, date), fetched in
    /// batches of [`CHUNK`].
    pub async fn thread_links(&mut self, uids: &[u32]) -> Result<Vec<(u32, Links)>> {
        let mut out = Vec::with_capacity(uids.len());
        for chunk in uids.chunks(CHUNK) {
            let fetches: Vec<_> = self.session.uid_fetch(uid_set(chunk), THREAD_QUERY).await?.try_collect().await?;
            for fetch in &fetches {
                let Some(uid) = fetch.uid else { continue };
                let internal = fetch.internal_date().map(|d| d.timestamp_millis());
                let s = mime::summary_from_headers(fetch.header().unwrap_or_default(), "", uid, 0, internal, Flags::default(), false);
                out.push((uid, Links::of(&s)));
            }
        }
        self.drain_unsolicited();
        Ok(out)
    }

    /// `UID THREAD REFERENCES UTF-8 ALL` (RFC 5256): the UIDs of each
    /// top-level thread of the selected folder.
    ///
    /// async-imap cannot parse `* THREAD` (its parser would fail and leave
    /// the connection unusable), so the answer is read here from the stream
    /// itself, up to the command's tagged completion. Nothing else is in
    /// flight on the connection at that moment.
    pub async fn thread_references(&mut self) -> Result<Vec<Vec<u32>>> {
        use tokio::io::AsyncReadExt;
        let tag = self.session.run_command("UID THREAD REFERENCES UTF-8 ALL").await?.0;
        let done = format!("{tag} ");
        let mut threads: Option<Vec<Vec<u32>>> = None;
        let mut buf: Vec<u8> = Vec::new();
        let mut chunk = vec![0u8; 64 * 1024];
        // Bytes of a literal still to skip (`{n}` at the end of a line).
        let mut skip = 0usize;
        let mut total = 0usize;
        // Where the search for the end of the line goes on (a long line comes
        // in many reads).
        let mut scanned = 0usize;
        loop {
            let n = self.session.get_mut().read(&mut chunk).await?;
            if n == 0 {
                return Err(Error::new(crate::error::ErrorKind::Network, "The server closed the connection."));
            }
            total += n;
            if total > MAX_THREAD_ANSWER {
                return Err(Error::new(crate::error::ErrorKind::Network, "The server's thread list is too large."));
            }
            buf.extend_from_slice(&chunk[..n]);
            loop {
                if skip > 0 {
                    let take = skip.min(buf.len());
                    buf.drain(..take);
                    skip -= take;
                    scanned = 0;
                    if skip > 0 {
                        break;
                    }
                }
                let from = scanned.saturating_sub(1);
                let Some(end) = buf[from..].windows(2).position(|w| w == b"\r\n").map(|i| i + from) else {
                    scanned = buf.len();
                    break;
                };
                let line = String::from_utf8_lossy(&buf[..end]).into_owned();
                buf.drain(..end + 2);
                scanned = 0;
                if let Some(rest) = line.strip_prefix(&done) {
                    let status = rest.split(' ').next().unwrap_or("").to_ascii_uppercase();
                    if status != "OK" {
                        return Err(Error::server("The server refused the operation.").with_detail(rest.to_string()));
                    }
                    return threads.ok_or_else(|| Error::server("The server sent no thread list."));
                }
                if let Some(list) = line.strip_prefix("* THREAD") {
                    threads =
                        Some(threads::parse_thread_response(list).ok_or_else(|| Error::server("The server's thread list is not valid."))?);
                } else if let Some(sel) = self.selected.as_mut() {
                    // Changes the server reports meanwhile keep the count right.
                    let words: Vec<&str> = line.split(' ').collect();
                    if let ["*", vanished, set] = words.as_slice()
                        && vanished.eq_ignore_ascii_case("VANISHED")
                    {
                        // QRESYNC reports removals as `* VANISHED 3,5:7`.
                        let gone: u32 = set
                            .split(',')
                            .map(|r| match r.split_once(':') {
                                Some((a, b)) => {
                                    let (a, b) = (a.parse::<u32>().unwrap_or(0), b.parse::<u32>().unwrap_or(0));
                                    a.max(b) - a.min(b) + 1
                                }
                                None => 1,
                            })
                            .sum();
                        sel.exists = sel.exists.saturating_sub(gone);
                    } else if let ["*", n, kind, ..] = words.as_slice() {
                        match kind.to_ascii_uppercase().as_str() {
                            "EXISTS" => sel.exists = n.parse().unwrap_or(sel.exists),
                            "EXPUNGE" => sel.exists = sel.exists.saturating_sub(1),
                            _ => {}
                        }
                    }
                }
                skip = literal_size(&line);
            }
        }
    }

    /// UID of the message with `message_id` in the selected folder.
    pub async fn find_by_message_id(&mut self, message_id: &str) -> Result<Option<u32>> {
        let id = format!("<{}>", message_id.trim_matches(|c| c == '<' || c == '>'));
        let mut uids = Vec::new();
        self.raw_each(&format!("UID SEARCH HEADER Message-ID {}", super::search::astring(&id, false)), |resp| {
            if let Response::MailboxData(MailboxDatum::Search(list)) = resp {
                uids.extend_from_slice(list);
            }
        })
        .await?;
        Ok(uids.into_iter().max())
    }

    /// Usage and limit of the account's storage quota, in bytes.
    pub async fn quota(&mut self) -> Result<Option<(u64, u64)>> {
        if !self.caps.has("QUOTA") {
            return Ok(None);
        }
        let (_, quotas) = self.session.get_quota_root("INBOX").await?;
        for quota in quotas {
            for res in quota.resources {
                if res.name == async_imap::types::QuotaResourceName::Storage {
                    return Ok(Some((res.usage * 1024, res.limit * 1024)));
                }
            }
        }
        Ok(None)
    }
}

pub fn flags_of<'a>(flags: impl Iterator<Item = Flag<'a>>) -> Flags {
    let mut out = Flags::default();
    for flag in flags {
        match flag {
            Flag::Seen => out.seen = true,
            Flag::Answered => out.answered = true,
            Flag::Flagged => out.flagged = true,
            Flag::Deleted => out.deleted = true,
            Flag::Draft => out.draft = true,
            Flag::Custom(k) => {
                let lower = k.to_ascii_lowercase();
                match lower.as_str() {
                    "$forwarded" => out.forwarded = true,
                    "$junk" | "junk" => out.junk = true,
                    "$notjunk" | "notjunk" | "nonjunk" | "\\recent" => {}
                    _ if !k.starts_with('\\') => out.keywords.push(k.to_string()),
                    _ => {}
                }
            }
            _ => {}
        }
    }
    out
}

/// Whether the structure has parts people would call attachments: files,
/// not the body or images shown inside it.
pub fn has_attachments(structure: &BodyStructure<'_>) -> bool {
    fn walk(part: &BodyStructure<'_>, in_related: bool, top: bool) -> bool {
        match part {
            BodyStructure::Multipart { common, bodies, .. } => {
                // OpenPGP (RFC 3156): what is encrypted is unknown until it is
                // opened, and a signature is not a file.
                if common.ty.subtype.eq_ignore_ascii_case("encrypted") {
                    return false;
                }
                if common.ty.subtype.eq_ignore_ascii_case("signed") {
                    return bodies.first().is_some_and(|b| walk(b, in_related, top));
                }
                let related = common.ty.subtype.eq_ignore_ascii_case("related");
                bodies.iter().enumerate().any(|(i, b)| walk(b, related || (in_related && i > 0), false))
            }
            BodyStructure::Message { .. } => true,
            BodyStructure::Text { common, .. } => {
                let attachment = common.disposition.as_ref().is_some_and(|d| d.ty.eq_ignore_ascii_case("attachment"));
                let named = common
                    .disposition
                    .as_ref()
                    .and_then(|d| d.params.as_ref())
                    .is_some_and(|p| p.iter().any(|(k, _)| k.eq_ignore_ascii_case("filename")));
                !top && (attachment || named)
            }
            BodyStructure::Basic { common, other, .. } => {
                let disposition = common.disposition.as_ref().map(|d| d.ty.to_ascii_lowercase());
                match disposition.as_deref() {
                    Some("attachment") => true,
                    Some("inline") if other.id.is_some() || in_related => false,
                    _ => !(in_related && other.id.is_some()),
                }
            }
        }
    }
    walk(structure, false, true)
}

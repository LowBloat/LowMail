//! Conversations: which messages of a folder belong together.
//!
//! Servers that offer `THREAD=REFERENCES` (RFC 5256) group the folder
//! themselves ([`parse_thread_response`] reads their answer). Otherwise
//! [`group`] links the messages in the engine: a message belongs with every
//! message its Message-ID, In-Reply-To and References name (the connected
//! groups of that graph; a message whose parent is missing still joins the
//! others through the ids they share). As a fallback for clients that send
//! replies without those headers, a reply ("Re: x") that names no message
//! joins the nearest earlier message with the same base subject, sent at most
//! [`SUBJECT_WINDOW_MS`] before it. Nothing else is merged by subject.
//!
//! A folder's grouping is cached per UIDVALIDITY ([`ThreadCache`]): the
//! server's answer, or the links of every message (ids hashed to 8 bytes),
//! fetched in batches the first time and then only for new messages.

use std::collections::{HashMap, HashSet};
use std::hash::{DefaultHasher, Hash, Hasher};

use crate::model::MessageSummary;

/// How far back a reply without references looks for its conversation.
pub const SUBJECT_WINDOW_MS: i64 = 30 * 24 * 3600 * 1000;
/// References kept per message: the first (the conversation's start) and the
/// nearest ancestors.
const MAX_REFS: usize = 20;
/// Links kept for every folder together; beyond that the cache starts over.
const MAX_LINKS: usize = 500_000;

/// Reply prefixes in several languages ("Re:", "AW:", "SV:", "RES:"...).
const REPLY_PREFIXES: &[&str] = &["re", "aw", "sv", "vs", "res", "antw", "odp", "ynt", "rif", "atb", "回复", "答复"];

/// What threading needs of one message, with the ids hashed.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Links {
    pub id: Option<u64>,
    /// The messages it answers: References, then In-Reply-To.
    pub refs: Vec<u64>,
    /// Hash of the base subject (no `Re:`, `Fwd:` or list tags); 0 for none.
    pub subject: u64,
    /// The subject says it is a reply.
    pub reply: bool,
    /// Milliseconds since the epoch.
    pub date: i64,
}

impl Links {
    pub fn new(message_id: Option<&str>, in_reply_to: Option<&str>, references: &[String], subject: &str, date: i64) -> Links {
        let id = message_id.and_then(hash_id);
        let mut refs: Vec<u64> = Vec::new();
        for r in references.iter().map(String::as_str).chain(in_reply_to) {
            if let Some(h) = hash_id(r)
                && Some(h) != id
                && !refs.contains(&h)
            {
                refs.push(h);
            }
        }
        if refs.len() > MAX_REFS {
            let tail = refs.split_off(refs.len() - (MAX_REFS - 1));
            refs.truncate(1);
            refs.extend(tail);
        }
        let base = mail_parser::thread_name(subject).trim().to_lowercase();
        Links { id, refs, subject: if base.is_empty() { 0 } else { hash(&base) }, reply: is_reply(subject), date }
    }

    pub fn of(m: &MessageSummary) -> Links {
        Links::new(m.message_id.as_deref(), m.in_reply_to.as_deref(), &m.references, &m.subject, m.date)
    }
}

fn hash(s: &str) -> u64 {
    // Fixed keys: the same id gives the same hash in every message.
    let mut h = DefaultHasher::new();
    s.hash(&mut h);
    h.finish()
}

fn hash_id(raw: &str) -> Option<u64> {
    let id = raw.trim().trim_start_matches('<').trim_end_matches('>').trim();
    (!id.is_empty()).then(|| hash(id))
}

/// Whether the subject starts with a reply prefix, after list tags like
/// `[team]`: `Re:`, `RE[2]:`, `AW:`, `Res:`...
pub fn is_reply(subject: &str) -> bool {
    let mut s = subject.trim_start();
    while s.starts_with('[') {
        match s.find(']') {
            Some(end) => s = s[end + 1..].trim_start(),
            None => break,
        }
    }
    let Some((prefix, _)) = s.split_once([':', '：']) else { return false };
    let prefix = prefix.trim().to_lowercase();
    // RE[2], Re(3), Re^2
    let word = prefix.trim_end_matches(|c: char| c.is_ascii_digit() || "[]()^ ".contains(c));
    REPLY_PREFIXES.contains(&word)
}

/// Groups messages into conversations. Returns, for each message, the index
/// of the first message of its conversation (the smallest index).
pub fn group(items: &[Links]) -> Vec<usize> {
    let n = items.len();
    let mut sets = Sets::new(n);
    let mut by_id: HashMap<u64, usize> = HashMap::with_capacity(n);
    for (i, links) in items.iter().enumerate() {
        if let Some(id) = links.id {
            match by_id.get(&id) {
                // The same message twice (a copy): one conversation.
                Some(&other) => sets.union(i, other),
                None => {
                    by_id.insert(id, i);
                }
            }
        }
    }
    for (i, links) in items.iter().enumerate() {
        for r in &links.refs {
            // A parent not in the folder is a node of its own, so the
            // messages that name it still meet there.
            let node = match by_id.get(r) {
                Some(&node) => node,
                None => {
                    let node = sets.add();
                    by_id.insert(*r, node);
                    node
                }
            };
            sets.union(i, node);
        }
    }
    // Fallback: replies that name no message, by subject.
    let mut by_subject: HashMap<u64, Vec<usize>> = HashMap::new();
    for (i, links) in items.iter().enumerate() {
        if links.subject != 0 {
            by_subject.entry(links.subject).or_default().push(i);
        }
    }
    for list in by_subject.values_mut() {
        if !list.iter().any(|&i| items[i].reply && items[i].refs.is_empty()) {
            continue;
        }
        list.sort_by_key(|&i| (items[i].date, i));
        for w in 1..list.len() {
            let (prev, cur) = (list[w - 1], list[w]);
            let orphan = items[cur].reply && items[cur].refs.is_empty();
            if orphan && items[cur].date - items[prev].date <= SUBJECT_WINDOW_MS {
                sets.union(cur, prev);
            }
        }
    }
    (0..n).map(|i| sets.find(i)).collect()
}

/// Union-find where the smallest index leads its set, so messages (added
/// first) lead over the missing parents added after them.
struct Sets(Vec<usize>);

impl Sets {
    fn new(n: usize) -> Sets {
        Sets((0..n).collect())
    }

    fn add(&mut self) -> usize {
        self.0.push(self.0.len());
        self.0.len() - 1
    }

    fn find(&mut self, mut x: usize) -> usize {
        while self.0[x] != x {
            self.0[x] = self.0[self.0[x]];
            x = self.0[x];
        }
        x
    }

    fn union(&mut self, a: usize, b: usize) {
        let (a, b) = (self.find(a), self.find(b));
        if a != b {
            let (low, high) = if a < b { (a, b) } else { (b, a) };
            self.0[high] = low;
        }
    }
}

/// Conversations of messages listed in `order`: each in the place of its
/// first message there, its messages in that order. `thread_of` gives a
/// message's conversation id; unknown messages stand alone.
pub fn conversations(order: &[u32], thread_of: impl Fn(u32) -> Option<u32>) -> Vec<Vec<u32>> {
    let mut index: HashMap<u32, usize> = HashMap::new();
    let mut out: Vec<Vec<u32>> = Vec::new();
    for &uid in order {
        // A conversation id is a UID of the conversation, so an unknown
        // message's own UID cannot meet another conversation's id.
        let id = thread_of(uid).unwrap_or(uid);
        match index.get(&id) {
            Some(&i) => out[i].push(uid),
            None => {
                index.insert(id, out.len());
                out.push(vec![uid]);
            }
        }
    }
    out
}

/// Conversations among `items` (search results of several folders), as
/// indexes into `items`, in the order of their first message there.
pub fn group_summaries(items: &[MessageSummary]) -> Vec<Vec<u32>> {
    let links: Vec<Links> = items.iter().map(Links::of).collect();
    let leaders = group(&links);
    let order: Vec<u32> = (0..items.len() as u32).collect();
    conversations(&order, |i| Some(leaders[i as usize] as u32))
}

/// Reads the answer to `UID THREAD`: `(1 2 (3)(4 5))(6)` gives one list of
/// UIDs per top-level thread. `None` when the text is not a thread list.
pub fn parse_thread_response(text: &str) -> Option<Vec<Vec<u32>>> {
    let mut out: Vec<Vec<u32>> = Vec::new();
    let mut depth = 0usize;
    let mut number: Option<u32> = None;
    for c in text.chars().chain(std::iter::once(' ')) {
        if let Some(d) = c.to_digit(10) {
            if depth == 0 {
                return None;
            }
            number = Some(number.unwrap_or(0).checked_mul(10)?.checked_add(d)?);
            continue;
        }
        if let Some(uid) = number.take() {
            out.last_mut()?.push(uid);
        }
        match c {
            '(' => {
                if depth == 0 {
                    out.push(Vec::new());
                }
                depth += 1;
            }
            ')' => depth = depth.checked_sub(1)?,
            ' ' | '\t' | '\r' | '\n' => {}
            _ => return None,
        }
    }
    if depth != 0 {
        return None;
    }
    out.retain(|t| !t.is_empty());
    Some(out)
}

/// How a folder was grouped.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
enum Source {
    #[default]
    None,
    /// The server's `THREAD=REFERENCES`.
    Server,
    /// [`group`] over the cached links.
    Engine,
}

/// One folder's conversations, for one UIDVALIDITY.
#[derive(Default)]
struct FolderThreads {
    validity: u32,
    source: Source,
    /// Engine threading: the links of every message fetched so far.
    links: HashMap<u32, Links>,
    /// Message → conversation id (a UID of the conversation).
    thread_of: HashMap<u32, u32>,
    /// The server refused `THREAD` here; group in the engine.
    server_refused: bool,
}

/// Conversations of an account's folders.
#[derive(Default)]
pub struct ThreadCache {
    folders: HashMap<String, FolderThreads>,
}

impl ThreadCache {
    fn folder(&mut self, path: &str, validity: u32) -> &mut FolderThreads {
        let f = self.folders.entry(path.to_string()).or_default();
        if f.validity != validity {
            *f = FolderThreads { validity, ..Default::default() };
        }
        f
    }

    /// The conversations of `order` when every message of it is known.
    pub fn ready(&mut self, path: &str, validity: u32, order: &[u32]) -> Option<Vec<Vec<u32>>> {
        let f = self.folder(path, validity);
        if f.source == Source::None || !order.iter().all(|u| f.thread_of.contains_key(u)) {
            return None;
        }
        Some(conversations(order, |u| f.thread_of.get(&u).copied()))
    }

    /// The conversations of `order` as far as they are known: a message
    /// still unknown (gone before its headers came) stands alone.
    pub fn known(&mut self, path: &str, validity: u32, order: &[u32]) -> Vec<Vec<u32>> {
        let f = self.folder(path, validity);
        conversations(order, |u| f.thread_of.get(&u).copied())
    }

    /// Whether to ask the server (it offers THREAD and did not refuse it here).
    pub fn try_server(&mut self, path: &str, validity: u32) -> bool {
        !self.folder(path, validity).server_refused
    }

    pub fn server_refused(&mut self, path: &str, validity: u32) {
        self.folder(path, validity).server_refused = true;
    }

    /// Keeps the server's threads (lists of UIDs).
    pub fn set_server(&mut self, path: &str, validity: u32, threads: &[Vec<u32>]) {
        let f = self.folder(path, validity);
        f.source = Source::Server;
        f.links.clear();
        f.thread_of.clear();
        for thread in threads {
            let Some(&id) = thread.iter().min() else { continue };
            for &uid in thread {
                f.thread_of.insert(uid, id);
            }
        }
    }

    /// Messages of `all` (every UID of the folder) whose links are not known.
    pub fn missing(&mut self, path: &str, validity: u32, all: &[u32]) -> Vec<u32> {
        let f = self.folder(path, validity);
        all.iter().copied().filter(|u| !f.links.contains_key(u)).collect()
    }

    pub fn add_links(&mut self, path: &str, validity: u32, links: Vec<(u32, Links)>) {
        if self.folders.values().map(|f| f.links.len()).sum::<usize>() + links.len() > MAX_LINKS {
            // Start over, keeping only this folder.
            self.folders.retain(|p, _| p == path);
        }
        self.folder(path, validity).links.extend(links);
    }

    /// Groups the folder from the cached links of the messages in `all`
    /// (links of messages gone from the folder are dropped).
    pub fn regroup(&mut self, path: &str, validity: u32, all: &[u32]) {
        let f = self.folder(path, validity);
        let present: HashSet<u32> = all.iter().copied().collect();
        f.links.retain(|uid, _| present.contains(uid));
        let mut uids: Vec<u32> = f.links.keys().copied().collect();
        uids.sort_unstable();
        let items: Vec<Links> = uids.iter().map(|u| f.links[u].clone()).collect();
        let leaders = group(&items);
        f.thread_of = uids.iter().zip(leaders).map(|(&uid, leader)| (uid, uids[leader])).collect();
        f.source = Source::Engine;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn links(id: &str, refs: &[&str], subject: &str, date: i64) -> Links {
        let refs: Vec<String> = refs.iter().map(|s| s.to_string()).collect();
        Links::new((!id.is_empty()).then_some(id), None, &refs, subject, date)
    }

    /// Conversations as lists of indexes.
    fn groups(items: &[Links]) -> Vec<Vec<usize>> {
        let leaders = group(items);
        let order: Vec<u32> = (0..items.len() as u32).collect();
        conversations(&order, |i| Some(leaders[i as usize] as u32))
            .into_iter()
            .map(|g| g.into_iter().map(|i| i as usize).collect())
            .collect()
    }

    const DAY: i64 = 24 * 3600 * 1000;

    #[test]
    fn links_by_references_and_in_reply_to() {
        let items = vec![
            links("a@x", &[], "Plan", 0),
            links("b@x", &["<a@x>"], "Re: Plan", DAY),
            Links::new(Some("<c@x>"), Some("<b@x>"), &[], "Re: Plan", 2 * DAY),
            links("d@x", &[], "Other", 3 * DAY),
        ];
        assert_eq!(groups(&items), vec![vec![0, 1, 2], vec![3]]);
    }

    #[test]
    fn missing_parents_and_broken_references() {
        // The first message is not in the folder: its two replies still meet.
        let items = vec![
            links("b@x", &["root@x"], "Re: Trip", DAY),
            links("unrelated@x", &[], "Lunch", DAY),
            links("c@x", &["root@x", "b@x"], "Re: Trip", 2 * DAY),
            // Only the root is named (a client that keeps one reference).
            links("d@x", &["<root@x>"], "Re: Trip", 3 * DAY),
            // Garbage and empty ids are ignored.
            links("", &["", "<>", "  "], "Lonely", 0),
        ];
        assert_eq!(groups(&items), vec![vec![0, 2, 3], vec![1], vec![4]]);
        // The same message twice (a copy) is one conversation.
        let dup = vec![links("a@x", &[], "Hi", 0), links("a@x", &[], "Hi", 0)];
        assert_eq!(groups(&dup), vec![vec![0, 1]]);
    }

    #[test]
    fn subject_fallback_only_for_replies_without_references() {
        let items = vec![
            links("a@x", &[], "Budget", 0),
            // A reply without references: joins by subject.
            links("b@x", &[], "RE: Budget", DAY),
            // Same subject, not a reply: a new conversation.
            links("c@x", &[], "Budget", 2 * DAY),
            // A reply too long after anything with this subject.
            links("d@x", &[], "Re: Budget", 3 * DAY + SUBJECT_WINDOW_MS + 1),
            // A reply with references to elsewhere is not moved by subject.
            links("e@x", &["far@x"], "Re: Budget", 3 * DAY),
            // A forward is not a reply.
            links("f@x", &[], "Fwd: Budget", 3 * DAY),
        ];
        assert_eq!(groups(&items), vec![vec![0, 1], vec![2], vec![3], vec![4], vec![5]]);
        // The nearest earlier message wins, and orphans chain.
        let items = vec![
            links("a@x", &[], "Q", 0),
            links("b@x", &[], "Q", 10 * DAY),
            links("c@x", &[], "Re: Q", 11 * DAY),
            links("d@x", &[], "Re: Q", 12 * DAY),
        ];
        assert_eq!(groups(&items), vec![vec![0], vec![1, 2, 3]]);
    }

    #[test]
    fn reply_prefixes() {
        for s in ["Re: x", "RE[2]: x", "Aw: x", "SV: x", "Res: x", "[list] Re: x", "re(3): x", "回复：x"] {
            assert!(is_reply(s), "{s}");
        }
        for s in ["Fwd: x", "Enc: x", "Report: x", "x", "Resumo do dia", ""] {
            assert!(!is_reply(s), "{s}");
        }
    }

    #[test]
    fn long_reference_lists_keep_the_root() {
        let refs: Vec<String> = (0..50).map(|i| format!("r{i}@x")).collect();
        let l = Links::new(Some("me@x"), None, &refs, "Re: long", 0);
        assert_eq!(l.refs.len(), MAX_REFS);
        assert_eq!(l.refs[0], hash("r0@x"));
        assert_eq!(*l.refs.last().unwrap(), hash("r49@x"));
    }

    #[test]
    fn conversations_follow_the_list_order() {
        // Sorted newest first: 9 (thread 1), 8 (thread 2), 5 (thread 1)...
        let thread = |u: u32| match u {
            1 | 5 | 9 => Some(1),
            2 | 8 => Some(2),
            _ => None,
        };
        assert_eq!(conversations(&[9, 8, 7, 5, 2, 1], thread), vec![vec![9, 5, 1], vec![8, 2], vec![7]]);
        assert!(conversations(&[], thread).is_empty());
    }

    #[test]
    fn thread_responses() {
        assert_eq!(parse_thread_response("(2)(3 6 (4 23)(44 7 96))"), Some(vec![vec![2], vec![3, 6, 4, 23, 44, 7, 96]]));
        assert_eq!(parse_thread_response("((3)(5))"), Some(vec![vec![3, 5]]));
        assert_eq!(parse_thread_response(""), Some(vec![]));
        assert_eq!(parse_thread_response("(1 2"), None);
        assert_eq!(parse_thread_response("1 2"), None);
        assert_eq!(parse_thread_response("(1 x)"), None);
        assert_eq!(parse_thread_response("(99999999999)"), None);
    }

    #[test]
    fn cache_per_uidvalidity() {
        let mut c = ThreadCache::default();
        assert!(c.ready("INBOX", 1, &[1]).is_none());
        c.set_server("INBOX", 1, &[vec![1, 3], vec![2]]);
        assert_eq!(c.ready("INBOX", 1, &[3, 2, 1]), Some(vec![vec![3, 1], vec![2]]));
        // A new message: not ready until grouped again.
        assert!(c.ready("INBOX", 1, &[4, 3]).is_none());
        // Another UIDVALIDITY: nothing is known.
        assert!(c.ready("INBOX", 2, &[1]).is_none());

        assert_eq!(c.missing("Sent", 5, &[1, 2]), vec![1, 2]);
        c.add_links(
            "Sent",
            5,
            vec![(1, links("a@x", &[], "A", 0)), (2, links("b@x", &["a@x"], "Re: A", 1)), (9, links("z@x", &[], "Z", 0))],
        );
        assert!(c.missing("Sent", 5, &[1, 2]).is_empty());
        // 9 left the folder: dropped.
        c.regroup("Sent", 5, &[1, 2]);
        assert_eq!(c.ready("Sent", 5, &[2, 1]), Some(vec![vec![2, 1]]));
        assert!(c.ready("Sent", 5, &[9]).is_none());
        assert!(c.try_server("Sent", 5));
        c.server_refused("Sent", 5);
        assert!(!c.try_server("Sent", 5));
    }
}

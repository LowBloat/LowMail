//! THREAD (RFC 5256) with the REFERENCES algorithm.

use std::cmp::Ordering;
use std::collections::HashMap;

use mail_parser::MessageParser;

use super::parser::{PResult, ParseError, Parser};
use super::search::Candidate;

/// Parses the algorithm name; only REFERENCES is offered.
pub(crate) fn parse_algorithm(p: &mut Parser<'_>) -> PResult<()> {
    let name = p.atom()?;
    if name.eq_ignore_ascii_case("REFERENCES") { Ok(()) } else { Err(ParseError(format!("unsupported thread algorithm {name}"))) }
}

/// One container of the algorithm: a message, or a dummy for a message
/// that is only referenced.
#[derive(Default)]
struct Node {
    msg: Option<usize>,
    parent: Option<usize>,
    children: Vec<usize>,
}

struct Info {
    /// Sent date (else arrival), then position, for sorting.
    date: (i64, u32),
    base_subject: String,
    /// The subject had a `Re:`/`Fwd:` prefix.
    reply: bool,
}

/// The answer of `THREAD REFERENCES` for the matching `candidates`, without
/// the leading `THREAD`: `(1 2 (3)(4))(5)`. Numbers are UIDs or sequence
/// numbers.
pub(crate) fn references(candidates: &[Candidate], uid: bool) -> String {
    let mut nodes: Vec<Node> = Vec::new();
    let mut by_id: HashMap<String, usize> = HashMap::new();
    let mut infos = Vec::with_capacity(candidates.len());

    // Steps 1A-1C: containers linked by References (or In-Reply-To).
    for (i, c) in candidates.iter().enumerate() {
        let meta = c.data.meta();
        let date = meta.sent.map_or(c.internal_date.timestamp(), |s| s.timestamp);
        infos.push(Info { date: (date, c.seq), base_subject: meta.base_subject.clone(), reply: is_reply_or_forward(&meta.subject) });

        let (message_id, refs) = ids(c.data.header());
        // Messages without a Message-ID, or with one already taken, get one of their own.
        let own = match message_id {
            Some(id) if by_id.get(&id).is_none_or(|&n| nodes[n].msg.is_none()) => id,
            _ => format!("\0{i}"),
        };
        let me = node(&mut nodes, &mut by_id, &own);
        nodes[me].msg = Some(i);

        let chain: Vec<usize> = refs.iter().map(|r| node(&mut nodes, &mut by_id, r)).collect();
        for pair in chain.windows(2) {
            let (parent, child) = (pair[0], pair[1]);
            if nodes[child].parent.is_none() && !reaches(&nodes, child, parent) {
                link(&mut nodes, parent, child);
            }
        }
        // The message's parent is the last reference, replacing any other.
        match chain.last() {
            Some(&parent) if !reaches(&nodes, me, parent) => link(&mut nodes, parent, me),
            Some(_) => {}
            None => unlink(&mut nodes, me),
        }
    }

    // Steps 2-3: the root set, without empty dummies.
    let roots: Vec<usize> = (0..nodes.len()).filter(|&n| nodes[n].parent.is_none()).collect();
    let mut roots: Vec<usize> = roots.into_iter().flat_map(|r| prune(&mut nodes, r, true)).collect();
    for &r in &roots {
        nodes[r].parent = None;
    }

    // Step 4: sort.
    for &r in &roots {
        sort_children(&mut nodes, &infos, r);
    }
    roots.sort_by(|&a, &b| compare(&nodes, &infos, a, b));

    // Step 5: roots with the same base subject come together.
    let subject_of =
        |nodes: &Vec<Node>, n: usize| -> Option<usize> { nodes[n].msg.or_else(|| nodes[n].children.first().and_then(|&c| nodes[c].msg)) };
    let mut table: HashMap<String, usize> = HashMap::new();
    for &r in &roots {
        let Some(m) = subject_of(&nodes, r) else { continue };
        let subject = &infos[m].base_subject;
        if subject.is_empty() {
            continue;
        }
        match table.get(subject) {
            None => {
                table.insert(subject.clone(), r);
            }
            Some(&old) => {
                let old_reply = subject_of(&nodes, old).is_some_and(|o| infos[o].reply);
                let better = (nodes[r].msg.is_none() && nodes[old].msg.is_some()) || (old_reply && !infos[m].reply);
                if better {
                    table.insert(subject.clone(), r);
                }
            }
        }
    }
    let mut merged: Vec<usize> = Vec::new();
    for &r in &roots {
        let target = subject_of(&nodes, r).map(|m| &infos[m].base_subject).filter(|s| !s.is_empty()).and_then(|s| table.get(s).copied());
        let Some(target) = target.filter(|&t| t != r) else {
            merged.push(r);
            continue;
        };
        let (target_dummy, r_dummy) = (nodes[target].msg.is_none(), nodes[r].msg.is_none());
        if target_dummy && r_dummy {
            let children = std::mem::take(&mut nodes[r].children);
            for c in children {
                link(&mut nodes, target, c);
            }
        } else if target_dummy || (nodes[r].msg.is_some_and(|m| infos[m].reply) && !nodes[target].msg.is_some_and(|m| infos[m].reply)) {
            // Under the table's dummy, or a reply under the original.
            link(&mut nodes, target, r);
        } else {
            // Both under a new dummy, in the table's place.
            let dummy = nodes.len();
            nodes.push(Node::default());
            link(&mut nodes, dummy, target);
            link(&mut nodes, dummy, r);
            match merged.iter_mut().find(|x| **x == target) {
                Some(slot) => *slot = dummy,
                // The table's root comes later: it joins the dummy then.
                None => merged.push(dummy),
            }
            for v in table.values_mut() {
                if *v == target {
                    *v = dummy;
                }
            }
        }
    }

    // Step 6: sort again after the merge.
    for &r in &merged {
        sort_children(&mut nodes, &infos, r);
    }
    merged.sort_by(|&a, &b| compare(&nodes, &infos, a, b));

    let number = |m: usize| if uid { candidates[m].uid } else { candidates[m].seq };
    let mut out = String::new();
    for r in merged {
        out.push('(');
        write(&nodes, r, &number, &mut out);
        out.push(')');
    }
    out
}

/// The Message-ID and the references of a message (References, else the
/// first In-Reply-To), without angle brackets.
fn ids(header: &[u8]) -> (Option<String>, Vec<String>) {
    let Some(msg) = MessageParser::new().parse_headers(header) else { return (None, Vec::new()) };
    let clean = |s: &str| s.trim().trim_start_matches('<').trim_end_matches('>').trim().to_string();
    let list = |l: Option<mail_parser::TextList<'_>>| -> Vec<String> {
        l.map(|l| l.iter().map(&clean).filter(|s| !s.is_empty()).collect()).unwrap_or_default()
    };
    let mut refs = list(msg.references());
    if refs.is_empty() {
        refs = list(msg.in_reply_to()).into_iter().take(1).collect();
    }
    (msg.message_id().map(clean).filter(|s| !s.is_empty()), refs)
}

fn is_reply_or_forward(subject: &str) -> bool {
    mail_parser::thread_name(subject).trim() != subject.trim()
}

fn node(nodes: &mut Vec<Node>, by_id: &mut HashMap<String, usize>, id: &str) -> usize {
    *by_id.entry(id.to_string()).or_insert_with(|| {
        nodes.push(Node::default());
        nodes.len() - 1
    })
}

/// Whether `from` is `to` or one of its ancestors.
fn reaches(nodes: &[Node], from: usize, to: usize) -> bool {
    let mut at = Some(to);
    while let Some(n) = at {
        if n == from {
            return true;
        }
        at = nodes[n].parent;
    }
    false
}

fn unlink(nodes: &mut [Node], child: usize) {
    if let Some(old) = nodes[child].parent.take() {
        nodes[old].children.retain(|&c| c != child);
    }
}

fn link(nodes: &mut [Node], parent: usize, child: usize) {
    unlink(nodes, child);
    nodes[child].parent = Some(parent);
    nodes[parent].children.push(child);
}

/// Step 3: drops dummies without children and promotes the children of the
/// others, except to the root level, unless there is only one child.
fn prune(nodes: &mut Vec<Node>, n: usize, root: bool) -> Vec<usize> {
    let children = std::mem::take(&mut nodes[n].children);
    let kept: Vec<usize> = children.into_iter().flat_map(|c| prune(nodes, c, false)).collect();
    for &c in &kept {
        nodes[c].parent = Some(n);
    }
    if nodes[n].msg.is_none() && (kept.is_empty() || !root || kept.len() == 1) {
        return kept;
    }
    nodes[n].children = kept;
    vec![n]
}

/// The date a node sorts by: its message's, or its first child's.
fn date(nodes: &[Node], infos: &[Info], n: usize) -> Option<(i64, u32)> {
    match nodes[n].msg {
        Some(m) => Some(infos[m].date),
        None => nodes[n].children.first().and_then(|&c| date(nodes, infos, c)),
    }
}

fn compare(nodes: &[Node], infos: &[Info], a: usize, b: usize) -> Ordering {
    date(nodes, infos, a).cmp(&date(nodes, infos, b))
}

fn sort_children(nodes: &mut Vec<Node>, infos: &[Info], n: usize) {
    let mut children = std::mem::take(&mut nodes[n].children);
    for &c in &children {
        sort_children(nodes, infos, c);
    }
    children.sort_by(|&a, &b| compare(nodes, infos, a, b));
    nodes[n].children = children;
}

/// A node and what follows it: one child continues the line, several
/// children are each in parentheses.
fn write(nodes: &[Node], n: usize, number: &impl Fn(usize) -> u32, out: &mut String) {
    let children = &nodes[n].children;
    if let Some(m) = nodes[n].msg {
        out.push_str(&number(m).to_string());
        if !children.is_empty() {
            out.push(' ');
        }
    }
    match children.as_slice() {
        [] => {}
        [only] if nodes[n].msg.is_some() => write(nodes, *only, number, out),
        many => {
            for &c in many {
                out.push('(');
                write(nodes, c, number, out);
                out.push(')');
            }
        }
    }
}

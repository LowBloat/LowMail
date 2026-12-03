//! IMAP SEARCH criteria from the list filter and the search operators.
//!
//! The operators typed in the search box arrive as a [`Query`] tree (AND, OR,
//! NOT and terms) and become one IMAP search key: `OR` is binary and prefix
//! (`OR a OR b c`), several keys in one operand are grouped in parentheses,
//! strings are quoted or sent as LITERAL+ literals, and any non-ASCII string
//! asks for `CHARSET UTF-8`.
//!
//! `has:attachment` has no IMAP key. Messages that can carry files have a
//! top-level `Content-Type` of `multipart/mixed`, `multipart/signed`,
//! `multipart/report` or `application/...`: `HEADER Content-Type` narrows to
//! those, and their `BODYSTRUCTURE` tells which really have files (the same
//! test as the paperclip of the list). See `Conn::query_uids`.

use chrono::{Days, NaiveDate};

use crate::error::{Error, Result};
use crate::model::{Filter, Query, SearchScope};

/// Deepest nesting of AND/OR/NOT accepted from the interface.
pub const MAX_DEPTH: usize = 16;
/// Most terms in one query.
pub const MAX_TERMS: usize = 100;
/// Longest string in a term, in bytes.
const MAX_VALUE: usize = 1000;
/// A `UID` set longer than this is not put in a command line; `has:attachment`
/// then falls back to the `Content-Type` approximation.
pub const MAX_UID_SET: usize = 8000;

/// A string argument: quoted when 7-bit, otherwise a non-synchronizing
/// literal (LITERAL+), or UTF-8 inside quotes, which most servers accept.
pub fn astring(s: &str, literal_plus: bool) -> String {
    let clean: String = s.chars().filter(|c| !matches!(c, '\r' | '\n' | '\0')).collect();
    let ascii = clean.bytes().all(|b| (0x20..0x7f).contains(&b));
    if !ascii && literal_plus {
        return format!("{{{}+}}\r\n{}", clean.len(), clean);
    }
    format!("\"{}\"", clean.replace('\\', "\\\\").replace('"', "\\\""))
}

fn imap_date(date: NaiveDate) -> String {
    date.format("%-d-%b-%Y").to_string()
}

fn parse_date(d: &str) -> Option<NaiveDate> {
    NaiveDate::parse_from_str(d.trim(), "%Y-%m-%d").ok()
}

/// How `has:attachment` terms become search keys.
#[derive(Debug, Clone, Copy)]
pub enum Attachments<'a> {
    /// Messages whose top-level type can carry files: a superset of the
    /// messages with attachments, narrowed afterwards by BODYSTRUCTURE.
    Approx,
    /// Exactly these UIDs have attachments.
    Uids(&'a [u32]),
}

/// The key matching messages whose top-level type can carry files.
pub const ATTACHMENT_CANDIDATES: &str = "OR OR OR HEADER Content-Type \"multipart/mixed\" HEADER Content-Type \"multipart/signed\" \
     HEADER Content-Type \"multipart/report\" HEADER Content-Type \"application/\"";

/// Where `has:attachment` appears in a query.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct AttachmentUse {
    /// Required by the whole query (alone or inside the top-level AND, not
    /// negated): the results can simply be narrowed afterwards.
    pub top_level: bool,
    /// Inside OR or NOT: the exact set must be known before searching.
    pub nested: bool,
}

pub fn attachment_use(query: Option<&Query>) -> AttachmentUse {
    fn walk(q: &Query, top: bool, out: &mut AttachmentUse) {
        match q {
            Query::HasAttachment if top => out.top_level = true,
            Query::HasAttachment => out.nested = true,
            Query::And { terms } => terms.iter().for_each(|t| walk(t, top, out)),
            Query::Or { terms } => terms.iter().for_each(|t| walk(t, false, out)),
            Query::Not { term } => walk(term, false, out),
            _ => {}
        }
    }
    let mut out = AttachmentUse::default();
    if let Some(q) = query {
        walk(q, true, &mut out);
    }
    out
}

/// Checks a query from the interface: bounded size and nesting, valid dates,
/// no empty or huge strings.
pub fn validate(query: &Query) -> Result<()> {
    fn walk(q: &Query, depth: usize, count: &mut usize) -> Result<()> {
        *count += 1;
        if depth > MAX_DEPTH || *count > MAX_TERMS {
            return Err(Error::invalid("The search is too complex. Use fewer terms."));
        }
        match q {
            Query::And { terms } | Query::Or { terms } => terms.iter().try_for_each(|t| walk(t, depth + 1, count)),
            Query::Not { term } => walk(term, depth + 1, count),
            Query::Text { value }
            | Query::From { value }
            | Query::To { value }
            | Query::Cc { value }
            | Query::Subject { value }
            | Query::Body { value } => {
                if value.trim().is_empty() {
                    Err(Error::invalid("A search term is empty."))
                } else if value.len() > MAX_VALUE {
                    Err(Error::invalid("A search term is too long."))
                } else {
                    Ok(())
                }
            }
            Query::Before { date } | Query::After { date } | Query::On { date } => match parse_date(date) {
                Some(_) => Ok(()),
                None => Err(Error::invalid(format!("Invalid date in the search: {date}"))),
            },
            _ => Ok(()),
        }
    }
    walk(query, 0, &mut 0)
}

/// Builds the keys of one query node as a single search key (several keys
/// are grouped in parentheses). Sets `utf8` when a string is not ASCII.
struct KeyBuilder<'a> {
    scope: SearchScope,
    literal_plus: bool,
    attachments: Attachments<'a>,
    utf8: bool,
}

impl KeyBuilder<'_> {
    fn string(&mut self, s: &str) -> String {
        let s = s.trim();
        if !s.is_ascii() {
            self.utf8 = true;
        }
        astring(s, self.literal_plus)
    }

    fn scoped(&mut self, scope: SearchScope, text: &str) -> String {
        let s = self.string(text);
        match scope {
            SearchScope::Headers => format!("OR OR OR FROM {s} TO {s} CC {s} SUBJECT {s}"),
            SearchScope::From => format!("FROM {s}"),
            SearchScope::To => format!("OR TO {s} CC {s}"),
            SearchScope::Subject => format!("SUBJECT {s}"),
            SearchScope::Body => format!("BODY {s}"),
            SearchScope::Everything => format!("TEXT {s}"),
        }
    }

    fn group(keys: Vec<String>) -> String {
        match keys.len() {
            0 => "ALL".into(),
            1 => keys.into_iter().next().unwrap_or_default(),
            _ => format!("({})", keys.join(" ")),
        }
    }

    fn key(&mut self, q: &Query) -> String {
        match q {
            Query::And { terms } => {
                let keys = terms.iter().map(|t| self.key(t)).collect();
                Self::group(keys)
            }
            Query::Or { terms } => {
                let mut keys: Vec<String> = terms.iter().map(|t| self.key(t)).collect();
                match keys.len() {
                    // An empty OR matches nothing.
                    0 => "NOT ALL".into(),
                    1 => keys.remove(0),
                    _ => {
                        // OR is binary: OR a OR b c.
                        let last = keys.pop().unwrap_or_default();
                        keys.into_iter().rev().fold(last, |acc, k| format!("OR {k} {acc}"))
                    }
                }
            }
            Query::Not { term } => format!("NOT {}", self.key(term)),
            Query::Text { value } => self.scoped(self.scope, value),
            Query::From { value } => format!("FROM {}", self.string(value)),
            Query::To { value } => format!("TO {}", self.string(value)),
            Query::Cc { value } => format!("CC {}", self.string(value)),
            Query::Subject { value } => format!("SUBJECT {}", self.string(value)),
            Query::Body { value } => format!("BODY {}", self.string(value)),
            Query::HasAttachment => match self.attachments {
                Attachments::Approx => format!("({ATTACHMENT_CANDIDATES})"),
                Attachments::Uids([]) => "NOT ALL".into(),
                Attachments::Uids(uids) => format!("UID {}", super::uid_set(uids)),
            },
            Query::Unread => "UNSEEN".into(),
            Query::Read => "SEEN".into(),
            Query::Flagged => "FLAGGED".into(),
            Query::Unflagged => "UNFLAGGED".into(),
            Query::Answered => "ANSWERED".into(),
            Query::Unanswered => "UNANSWERED".into(),
            Query::Before { date } => date_key("BEFORE", date),
            Query::After { date } => date_key("SINCE", date),
            Query::On { date } => date_key("ON", date),
            Query::Larger { bytes } => format!("LARGER {}", (*bytes).min(u64::from(u32::MAX))),
            Query::Smaller { bytes } => format!("SMALLER {}", (*bytes).min(u64::from(u32::MAX))),
        }
    }
}

/// A date key; dates are checked by [`validate`] first, so a bad one here
/// matches nothing rather than everything.
fn date_key(key: &str, date: &str) -> String {
    match parse_date(date) {
        Some(d) => format!("{key} {}", imap_date(d)),
        None => "NOT ALL".into(),
    }
}

/// Search keys for `filter` and whether they need `CHARSET UTF-8`, with
/// `has:attachment` approximated by the top-level content type.
pub fn build_criteria(filter: &Filter, literal_plus: bool) -> (String, bool) {
    build_criteria_with(filter, literal_plus, Attachments::Approx)
}

/// Search keys for `filter` and whether they need `CHARSET UTF-8`.
pub fn build_criteria_with(filter: &Filter, literal_plus: bool, attachments: Attachments<'_>) -> (String, bool) {
    let mut b = KeyBuilder { scope: filter.scope, literal_plus, attachments, utf8: false };
    let mut keys: Vec<String> = vec!["UNDELETED".into()];
    let text = filter.text.trim();
    if !text.is_empty() {
        keys.push(b.scoped(filter.scope, text));
    }
    if filter.unread {
        keys.push("UNSEEN".into());
    }
    if filter.flagged {
        keys.push("FLAGGED".into());
    }
    if filter.answered {
        keys.push("ANSWERED".into());
    }
    if filter.unanswered {
        keys.push("UNANSWERED".into());
    }
    if let Some(d) = filter.since.as_deref().and_then(parse_date) {
        keys.push(format!("SINCE {}", imap_date(d)));
    }
    if let Some(d) = filter.before.as_deref().and_then(parse_date) {
        // BEFORE is exclusive; the filter's end date is inclusive.
        let next = d.checked_add_days(Days::new(1)).unwrap_or(d);
        keys.push(format!("BEFORE {}", imap_date(next)));
    }
    if let Some(n) = filter.larger {
        keys.push(format!("LARGER {n}"));
    }
    if let Some(q) = &filter.query {
        // The top-level AND is spread, so simple queries stay flat.
        match q {
            Query::And { terms } => keys.extend(terms.iter().map(|t| b.key(t))),
            other => keys.push(b.key(other)),
        }
    }
    (keys.join(" "), b.utf8)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn text(v: &str) -> Query {
        Query::Text { value: v.into() }
    }

    fn with(query: Query) -> Filter {
        Filter { query: Some(query), ..Default::default() }
    }

    #[test]
    fn criteria() {
        let f = Filter { text: "relatório".into(), unread: true, since: Some("2026-03-01".into()), ..Default::default() };
        let (c, utf8) = build_criteria(&f, true);
        assert!(utf8);
        assert!(c.starts_with("UNDELETED OR OR OR FROM {10+}\r\nrelatório TO"));
        assert!(c.ends_with("UNSEEN SINCE 1-Mar-2026"));
        let (c, _) = build_criteria(&Filter { text: "say \"hi\"".into(), scope: SearchScope::Subject, ..Default::default() }, false);
        assert_eq!(c, "UNDELETED SUBJECT \"say \\\"hi\\\"\"");
    }

    #[test]
    fn query_terms() {
        let q = Query::And {
            terms: vec![
                Query::From { value: "ana".into() },
                Query::Not { term: Box::new(Query::Read) },
                Query::Before { date: "2026-02-10".into() },
                Query::After { date: "2026-01-01".into() },
                Query::On { date: "2026-01-05".into() },
                Query::Larger { bytes: 10 * 1024 },
                Query::Smaller { bytes: 5 * 1024 * 1024 },
                Query::Cc { value: "bob".into() },
                Query::To { value: "carla".into() },
                Query::Subject { value: "a b".into() },
                Query::Body { value: "x".into() },
                Query::Flagged,
                Query::Unflagged,
                Query::Answered,
                Query::Unanswered,
                Query::Unread,
            ],
        };
        let (c, utf8) = build_criteria(&with(q), false);
        assert!(!utf8);
        assert_eq!(
            c,
            "UNDELETED FROM \"ana\" NOT SEEN BEFORE 10-Feb-2026 SINCE 1-Jan-2026 ON 5-Jan-2026 LARGER 10240 SMALLER 5242880 \
             CC \"bob\" TO \"carla\" SUBJECT \"a b\" BODY \"x\" FLAGGED UNFLAGGED ANSWERED UNANSWERED UNSEEN"
        );
    }

    #[test]
    fn or_and_not_nest() {
        // (from:a OR from:b OR subject:c) -(is:flagged is:unread)
        let q = Query::And {
            terms: vec![
                Query::Or {
                    terms: vec![Query::From { value: "a".into() }, Query::From { value: "b".into() }, Query::Subject { value: "c".into() }],
                },
                Query::Not { term: Box::new(Query::And { terms: vec![Query::Flagged, Query::Unread] }) },
            ],
        };
        let (c, _) = build_criteria(&with(q), false);
        assert_eq!(c, "UNDELETED OR FROM \"a\" OR FROM \"b\" SUBJECT \"c\" NOT (FLAGGED UNSEEN)");
        // A multi-key operand of OR is grouped.
        let q = Query::Or { terms: vec![Query::And { terms: vec![Query::Flagged, Query::Unread] }, Query::Answered] };
        assert_eq!(build_criteria(&with(q), false).0, "UNDELETED OR (FLAGGED UNSEEN) ANSWERED");
        // Degenerate groups.
        assert_eq!(build_criteria(&with(Query::Or { terms: vec![] }), false).0, "UNDELETED NOT ALL");
        assert_eq!(build_criteria(&with(Query::Not { term: Box::new(Query::And { terms: vec![] }) }), false).0, "UNDELETED NOT ALL");
    }

    #[test]
    fn scope_applies_to_words() {
        let f = Filter { scope: SearchScope::Body, query: Some(text("olá mundo")), ..Default::default() };
        let (c, utf8) = build_criteria(&f, true);
        assert!(utf8);
        assert_eq!(c, "UNDELETED BODY {10+}\r\nolá mundo");
        // Without LITERAL+, UTF-8 goes inside quotes; quotes and backslashes escaped,
        // line breaks dropped.
        let f = with(Query::Subject { value: "a\"b\\c\r\nd".into() });
        assert_eq!(build_criteria(&f, true).0, "UNDELETED SUBJECT \"a\\\"b\\\\cd\"");
        let f = Filter { scope: SearchScope::Everything, query: Some(text("café")), ..Default::default() };
        assert_eq!(build_criteria(&f, false), ("UNDELETED TEXT \"café\"".into(), true));
    }

    #[test]
    fn attachments() {
        let q = Query::And { terms: vec![Query::HasAttachment, Query::Not { term: Box::new(Query::HasAttachment) }] };
        let f = with(q.clone());
        assert_eq!(attachment_use(Some(&q)), AttachmentUse { top_level: true, nested: true });
        assert_eq!(attachment_use(Some(&Query::HasAttachment)), AttachmentUse { top_level: true, nested: false });
        assert_eq!(
            attachment_use(Some(&Query::Or { terms: vec![Query::HasAttachment, Query::Flagged] })),
            AttachmentUse { top_level: false, nested: true }
        );
        assert_eq!(attachment_use(None), AttachmentUse::default());
        let (c, _) = build_criteria(&f, false);
        assert_eq!(c, format!("UNDELETED ({ATTACHMENT_CANDIDATES}) NOT ({ATTACHMENT_CANDIDATES})"));
        let (c, _) = build_criteria_with(&f, false, Attachments::Uids(&[3, 1, 2, 9]));
        assert_eq!(c, "UNDELETED UID 1:3,9 NOT UID 1:3,9");
        let (c, _) = build_criteria_with(&f, false, Attachments::Uids(&[]));
        assert_eq!(c, "UNDELETED NOT ALL NOT NOT ALL");
    }

    #[test]
    fn validation() {
        assert!(validate(&Query::Before { date: "2026-13-01".into() }).is_err());
        assert!(validate(&Query::After { date: "2026-12-31".into() }).is_ok());
        assert!(validate(&Query::From { value: "  ".into() }).is_err());
        assert!(validate(&Query::Body { value: "x".repeat(2000) }).is_err());
        let mut deep = Query::Flagged;
        for _ in 0..40 {
            deep = Query::Not { term: Box::new(deep) };
        }
        assert!(validate(&deep).is_err());
        let wide = Query::And { terms: (0..150).map(|_| Query::Flagged).collect() };
        assert!(validate(&wide).is_err());
        let ok =
            Query::And { terms: vec![Query::Or { terms: vec![Query::Flagged, text("a")] }, Query::Not { term: Box::new(Query::Read) }] };
        assert!(validate(&ok).is_ok());
    }

    #[test]
    fn query_json() {
        let json = r#"{"kind":"and","terms":[{"kind":"from","value":"ana"},{"kind":"not","term":{"kind":"hasAttachment"}},{"kind":"larger","bytes":10240},{"kind":"before","date":"2026-01-02"}]}"#;
        let q: Query = serde_json::from_str(json).unwrap();
        assert_eq!(
            q,
            Query::And {
                terms: vec![
                    Query::From { value: "ana".into() },
                    Query::Not { term: Box::new(Query::HasAttachment) },
                    Query::Larger { bytes: 10240 },
                    Query::Before { date: "2026-01-02".into() },
                ]
            }
        );
        assert_eq!(serde_json::to_string(&q).unwrap(), json);
    }
}

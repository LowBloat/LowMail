//! Makes received HTML safe to show: no scripts, forms or active content, and
//! no remote images, styles or fonts unless the reader allows them (they
//! tell the sender the message was opened). The UI also shows the result in
//! a sandboxed frame with a Content-Security-Policy; this is the first line.

use std::borrow::Cow;
use std::collections::{HashMap, HashSet};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};

/// 1x1 transparent GIF that keeps the layout of blocked images.
pub const BLOCKED_IMAGE: &str = "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7";

pub struct Sanitized {
    pub html: String,
    /// Remote content was found (and removed unless allowed).
    pub remote: bool,
    /// `cid:` references that were resolved, so those parts are not listed
    /// as attachments.
    pub used_cids: HashSet<String>,
    /// Tracking pixels and images from known trackers (blocked even when
    /// remote content is allowed).
    pub trackers: u32,
    /// Remote images replaced by a blank image.
    pub blocked_images: u32,
    /// Links marked with `data-lm-link-host` because their text shows
    /// another site than the one they open.
    pub link_mismatches: u32,
}

/// Attribute set on links whose text names another site; its value is the
/// host the text shows. Mail cannot carry it: the allowlist drops `data-*`.
pub const LINK_HOST_ATTR: &str = "data-lm-link-host";

const EXTRA_TAGS: &[&str] = &[
    "style",
    "center",
    "font",
    "big",
    "small",
    "strike",
    "u",
    "s",
    "tt",
    "caption",
    "col",
    "colgroup",
    "tbody",
    "thead",
    "tfoot",
    "wbr",
    "picture",
    "section",
    "article",
    "header",
    "footer",
    "main",
    "nav",
    "aside",
    "figure",
    "figcaption",
    "mark",
    "time",
];

const GENERIC_ATTRS: &[&str] = &[
    "style",
    "class",
    "id",
    "align",
    "valign",
    "bgcolor",
    "width",
    "height",
    "border",
    "cellpadding",
    "cellspacing",
    "color",
    "face",
    "size",
    "dir",
    "lang",
    "title",
    "role",
    "colspan",
    "rowspan",
    "nowrap",
    "start",
    "type",
    "alt",
];

/// Sanitizes an HTML body. `cids` maps Content-IDs (without brackets) to
/// data: URLs of the inline parts.
pub fn sanitize(input: &str, cids: &HashMap<String, String>, allow_remote: bool) -> Sanitized {
    let remote = Arc::new(AtomicBool::new(false));
    let used = Arc::new(parking_lot::Mutex::new(HashSet::new()));
    let cids = Arc::new(cids.clone());
    // Blocked remote images become the blank image plus a fragment naming
    // their original address (`#lm-<nonce>-<index>`), so the pass over the
    // result can judge them with the rest of their attributes. The nonce
    // keeps a message from forging the marker.
    let blocked = Arc::new(parking_lot::Mutex::new(Vec::<String>::new()));
    let marker = format!("{BLOCKED_IMAGE}#lm-{:016x}-", rand::random::<u64>());

    let mut builder = ammonia::Builder::default();
    builder
        .rm_clean_content_tags(["style"])
        .add_tags(EXTRA_TAGS)
        .add_generic_attributes(GENERIC_ATTRS)
        .add_tag_attributes("img", ["src", "width", "height", "border", "alt", "title", "hspace", "vspace"])
        .add_tag_attributes("a", ["href", "name", "target"])
        .add_tag_attributes("td", ["background"])
        .add_tag_attributes("table", ["background", "summary"])
        .add_url_schemes(["data", "cid"])
        .link_rel(Some("noopener noreferrer"))
        .set_tag_attribute_value("a", "target", "_blank")
        .strip_comments(true)
        .url_relative(ammonia::UrlRelative::Deny);

    let (remote_cb, used_cb, cids_cb, blocked_cb, marker_cb) =
        (remote.clone(), used.clone(), cids.clone(), blocked.clone(), marker.clone());
    builder.attribute_filter(move |element, attribute, value| match (element, attribute) {
        (_, "style") => Some(Cow::Owned(filter_css(value, allow_remote, &remote_cb))),
        ("img", "src") => {
            let v = value.trim();
            let lower = v.to_ascii_lowercase();
            if let Some(cid) = lower.strip_prefix("cid:") {
                let key = cid.trim_matches(|c| c == '<' || c == '>');
                let found = cids_cb.iter().find(|(k, _)| k.eq_ignore_ascii_case(key));
                if let Some((k, url)) = found {
                    used_cb.lock().insert(k.clone());
                    return Some(Cow::Owned(url.clone()));
                }
                return Some(Cow::Borrowed(BLOCKED_IMAGE));
            }
            if lower.starts_with("data:image/") {
                return Some(Cow::Owned(v.to_string()));
            }
            if lower.starts_with("http://") || lower.starts_with("https://") || lower.starts_with("//") {
                remote_cb.store(true, Ordering::Relaxed);
                if allow_remote {
                    return Some(Cow::Owned(v.to_string()));
                }
                let mut list = blocked_cb.lock();
                list.push(v.to_string());
                return Some(Cow::Owned(format!("{marker_cb}{}", list.len() - 1)));
            }
            None
        }
        (_, "background") => {
            let lower = value.trim().to_ascii_lowercase();
            if lower.starts_with("http") {
                remote_cb.store(true, Ordering::Relaxed);
                if allow_remote {
                    return Some(Cow::Owned(value.to_string()));
                }
            }
            None
        }
        ("a", "href") => {
            let lower = value.trim().to_ascii_lowercase();
            if lower.starts_with("data:") || lower.starts_with("cid:") { None } else { Some(Cow::Owned(value.to_string())) }
        }
        _ => Some(Cow::Owned(value.to_string())),
    });

    let cleaned = builder.clean(input).to_string();
    let html = filter_style_blocks(&cleaned, allow_remote, &remote);
    let blocked = blocked.lock().clone();
    let (html, found) = inspect(&html, &blocked, &marker);
    let used_cids = used.lock().clone();
    Sanitized {
        html,
        remote: remote.load(Ordering::Relaxed),
        used_cids,
        trackers: found.trackers,
        blocked_images: found.blocked_images,
        link_mismatches: found.link_mismatches,
    }
}

#[derive(Default)]
struct Findings {
    trackers: u32,
    blocked_images: u32,
    link_mismatches: u32,
}

/// A start tag of the sanitized HTML, attribute values unescaped.
struct Tag {
    name: String,
    attrs: Vec<(String, String)>,
}

impl Tag {
    fn get(&self, name: &str) -> Option<&str> {
        self.attrs.iter().find(|(k, _)| k == name).map(|(_, v)| v.as_str())
    }

    fn set(&mut self, name: &str, value: &str) {
        match self.attrs.iter_mut().find(|(k, _)| k == name) {
            Some((_, v)) => *v = value.to_string(),
            None => self.attrs.push((name.to_string(), value.to_string())),
        }
    }

    fn render(&self) -> String {
        let mut out = format!("<{}", self.name);
        for (k, v) in &self.attrs {
            out.push_str(&format!(" {k}=\"{}\"", escape_attr(v)));
        }
        out.push('>');
        out
    }
}

fn escape_attr(s: &str) -> String {
    s.replace('&', "&amp;").replace('"', "&quot;").replace('\u{a0}', "&nbsp;")
}

fn unescape(s: &str) -> String {
    if !s.contains('&') {
        return s.to_string();
    }
    s.replace("&quot;", "\"")
        .replace("&#39;", "'")
        .replace("&lt;", "<")
        .replace("&gt;", ">")
        .replace("&nbsp;", "\u{a0}")
        .replace("&amp;", "&")
}

/// Parses the start tag at the beginning of `s` (`<name attr="value">`);
/// returns it and its length in bytes. The input is the serializer's
/// output, so values are quoted and tags are well formed.
fn parse_start_tag(s: &str) -> Option<(Tag, usize)> {
    let b = s.as_bytes();
    if b.first() != Some(&b'<') {
        return None;
    }
    let mut i = 1;
    while i < b.len() && (b[i].is_ascii_alphanumeric() || b[i] == b'-' || b[i] == b':') {
        i += 1;
    }
    if i == 1 {
        return None;
    }
    let name = s[1..i].to_ascii_lowercase();
    let mut attrs = Vec::new();
    loop {
        while i < b.len() && b[i].is_ascii_whitespace() {
            i += 1;
        }
        match b.get(i)? {
            b'>' => return Some((Tag { name, attrs }, i + 1)),
            b'/' => {
                i += 1;
                continue;
            }
            _ => {}
        }
        let start = i;
        while i < b.len() && !b[i].is_ascii_whitespace() && !matches!(b[i], b'=' | b'>' | b'/') {
            i += 1;
        }
        let attr = s[start..i].to_ascii_lowercase();
        let mut value = String::new();
        if b.get(i) == Some(&b'=') {
            i += 1;
            match b.get(i) {
                Some(&q @ (b'"' | b'\'')) => {
                    let end = i + 1 + s[i + 1..].find(q as char)?;
                    value = unescape(&s[i + 1..end]);
                    i = end + 1;
                }
                _ => {
                    let from = i;
                    while i < b.len() && !b[i].is_ascii_whitespace() && b[i] != b'>' {
                        i += 1;
                    }
                    value = unescape(&s[from..i]);
                }
            }
        }
        attrs.push((attr, value));
    }
}

/// `rest` starts with the start tag `<name` (not a longer name).
fn starts_tag(rest: &str, name: &str) -> bool {
    rest.len() > name.len() + 1
        && rest.as_bytes()[1..=name.len()].eq_ignore_ascii_case(name.as_bytes())
        && matches!(rest.as_bytes()[name.len() + 1], b' ' | b'\t' | b'\n' | b'\r' | b'>' | b'/')
}

/// Elements without an end tag.
const VOID_TAGS: &[&str] = &["area", "br", "col", "embed", "hr", "img", "input", "source", "track", "wbr"];

/// Where the element whose start tag `name` ends at `from` closes (after
/// its end tag), counting nested elements of the same name.
fn element_end(html: &str, from: usize, name: &str) -> usize {
    let close = format!("</{name}>");
    let mut depth = 1;
    let mut i = from;
    while let Some(offset) = html[i..].find('<') {
        let at = i + offset;
        let rest = &html[at..];
        if rest.len() >= close.len() && rest.as_bytes()[..close.len()].eq_ignore_ascii_case(close.as_bytes()) {
            depth -= 1;
            if depth == 0 {
                return at + close.len();
            }
            i = at + close.len();
            continue;
        }
        i = match parse_start_tag(rest) {
            Some((tag, n)) => {
                if tag.name == name {
                    depth += 1;
                }
                at + n
            }
            None => at + 1,
        };
    }
    html.len()
}

/// Some element in the fragment makes its text show again (its own
/// non-zero `font-size` or `visibility:visible`).
fn has_reset_element(html: &str) -> bool {
    html.match_indices('<')
        .any(|(at, _)| parse_start_tag(&html[at..]).is_some_and(|(tag, _)| tag.get("style").is_some_and(crate::trust::shows_text)))
}

/// The text of an HTML fragment as the reader sees it: tags removed, and
/// elements hidden by their inline style left out (unless an element inside
/// may show again: `font-size:0` around text with its own size).
fn visible_text(html: &str) -> String {
    use crate::trust::{Hidden, hides_text};
    let mut text = String::new();
    let mut i = 0;
    while let Some(offset) = html[i..].find('<') {
        let at = i + offset;
        text.push_str(&html[i..at]);
        let tail = &html[at..];
        i = match parse_start_tag(tail) {
            Some((tag, n)) if !VOID_TAGS.contains(&tag.name.as_str()) => {
                let end = || element_end(html, at + n, &tag.name);
                match tag.get("style").map_or(Hidden::No, hides_text) {
                    Hidden::Always => end(),
                    Hidden::UnlessReset if !has_reset_element(&html[at + n..end()]) => end(),
                    _ => at + n,
                }
            }
            Some((_, n)) => at + n,
            None => tail.find('>').map_or(html.len(), |e| at + e + 1),
        };
    }
    text.push_str(&html[i..]);
    unescape(&text).split_whitespace().collect::<Vec<_>>().join(" ")
}

/// Where the `</a>` closing the link whose content starts at `from` is.
/// Tags are stepped over whole, so a `</a>` inside an attribute value (the
/// serializer leaves `<` and `>` there as they are) does not end the link.
fn anchor_end(html: &str, from: usize) -> usize {
    let mut i = from;
    while let Some(offset) = html[i..].find('<') {
        let at = i + offset;
        let rest = &html[at..];
        if rest.len() >= 4 && rest.as_bytes()[..4].eq_ignore_ascii_case(b"</a>") {
            return at;
        }
        i = if starts_tag(rest, "style") {
            rest.find("</style>").map(|e| at + e + "</style>".len()).unwrap_or(html.len())
        } else {
            parse_start_tag(rest).map(|(_, n)| at + n).unwrap_or(at + 1)
        };
    }
    html.len()
}

/// Removes the engine's link marks (`data-lm-link-host`), for HTML that
/// leaves the reading pane (a reply, a forward, a message edited as new).
pub fn strip_link_marks(html: &str) -> String {
    if !html.contains(LINK_HOST_ATTR) {
        return html.to_string();
    }
    let mut out = String::with_capacity(html.len());
    let mut i = 0;
    while let Some(offset) = html[i..].find('<') {
        let start = i + offset;
        out.push_str(&html[i..start]);
        let rest = &html[start..];
        if starts_tag(rest, "style") {
            let end = rest.find("</style>").map(|e| start + e + "</style>".len()).unwrap_or(html.len());
            out.push_str(&html[start..end]);
            i = end;
            continue;
        }
        match parse_start_tag(rest) {
            Some((mut tag, len)) if tag.name == "a" && tag.get(LINK_HOST_ATTR).is_some() => {
                tag.attrs.retain(|(k, _)| k != LINK_HOST_ATTR);
                out.push_str(&tag.render());
                i = start + len;
            }
            Some((_, len)) => {
                out.push_str(&rest[..len]);
                i = start + len;
            }
            None => {
                out.push('<');
                i = start + 1;
            }
        }
    }
    out.push_str(&html[i..]);
    out
}

fn is_remote_url(src: &str) -> bool {
    let lower = src.trim().to_ascii_lowercase();
    lower.starts_with("http://") || lower.starts_with("https://") || lower.starts_with("//")
}

/// The pass over the sanitized HTML: blocked images get the plain blank
/// image back, tracking pixels are blocked even when remote images are
/// allowed, and links whose text names another site are marked.
fn inspect(html: &str, blocked: &[String], marker: &str) -> (String, Findings) {
    let mut found = Findings::default();
    let mut out = String::with_capacity(html.len());
    let mut i = 0;
    while let Some(offset) = html[i..].find('<') {
        let start = i + offset;
        out.push_str(&html[i..start]);
        let rest = &html[start..];
        // Style text is not markup.
        if starts_tag(rest, "style") {
            let end = rest.find("</style>").map(|e| start + e + "</style>".len()).unwrap_or(html.len());
            out.push_str(&html[start..end]);
            i = end;
            continue;
        }
        let Some((mut tag, len)) = parse_start_tag(rest) else {
            out.push('<');
            i = start + 1;
            continue;
        };
        let after = start + len;
        let mut changed = false;
        if tag.name == "img" {
            if let Some(src) = tag.get("src").map(str::to_string) {
                let original = match src.strip_prefix(marker) {
                    Some(index) => {
                        found.blocked_images += 1;
                        tag.set("src", BLOCKED_IMAGE);
                        changed = true;
                        index.parse::<usize>().ok().and_then(|n| blocked.get(n).cloned())
                    }
                    None if is_remote_url(&src) => Some(src.clone()),
                    None => None,
                };
                if let Some(url) = original {
                    let tracker = crate::trust::href_host(&url).is_some_and(|h| crate::trust::is_tracker_host(&h))
                        || crate::trust::is_pixel(tag.get("width"), tag.get("height"), tag.get("style"));
                    if tracker {
                        found.trackers += 1;
                        tag.set("src", BLOCKED_IMAGE);
                        changed = true;
                    }
                }
            }
        } else if tag.name == "a" {
            let close = anchor_end(html, after);
            let text = visible_text(&html[after..close]);
            if let Some(shown) = tag.get("href").and_then(|href| crate::trust::link_mismatch(&text, href)) {
                found.link_mismatches += 1;
                tag.set(LINK_HOST_ATTR, &shown);
                changed = true;
            }
        }
        if changed {
            out.push_str(&tag.render());
        } else {
            out.push_str(&rest[..len]);
        }
        i = after;
    }
    out.push_str(&html[i..]);
    (out, found)
}

/// Removes remote `url(...)`, `@import` and behaviours from CSS.
fn filter_css(css: &str, allow_remote: bool, remote: &AtomicBool) -> String {
    let mut out = String::with_capacity(css.len());
    let lower = css.to_ascii_lowercase();
    let mut i = 0;
    while i < css.len() {
        if lower[i..].starts_with("url(") {
            let close = lower[i..].find(')').map(|e| i + e);
            let end = close.map(|c| c + 1).unwrap_or(css.len());
            let inner = css[i + 4..close.unwrap_or(css.len())].trim().trim_matches(|c| c == '"' || c == '\'');
            let inner_lower = inner.to_ascii_lowercase();
            if inner_lower.starts_with("data:image/") {
                out.push_str(&css[i..end]);
            } else if inner_lower.starts_with("http") || inner_lower.starts_with("//") {
                remote.store(true, Ordering::Relaxed);
                if allow_remote {
                    out.push_str(&css[i..end]);
                } else {
                    out.push_str("none");
                }
            } else {
                out.push_str("none");
            }
            i = end;
            continue;
        }
        if lower[i..].starts_with("@import") {
            let end = lower[i..].find(';').map(|e| i + e + 1).unwrap_or(css.len());
            remote.store(true, Ordering::Relaxed);
            i = end;
            continue;
        }
        if lower[i..].starts_with("expression(") || lower[i..].starts_with("behavior") || lower[i..].starts_with("-moz-binding") {
            out.push_str("x-removed");
            i += 1;
            while i < css.len() && !css.is_char_boundary(i) {
                i += 1;
            }
            continue;
        }
        let ch = css[i..].chars().next().unwrap_or(' ');
        // Keep position: fixed from covering the reader's interface.
        out.push(ch);
        i += ch.len_utf8();
    }
    out.replace("position:fixed", "position:static").replace("position: fixed", "position: static")
}

fn filter_style_blocks(html: &str, allow_remote: bool, remote: &AtomicBool) -> String {
    let mut out = String::with_capacity(html.len());
    let mut rest = html;
    loop {
        let lower = rest.to_ascii_lowercase();
        let Some(start) = lower.find("<style") else {
            out.push_str(rest);
            break;
        };
        let Some(open_end) = lower[start..].find('>').map(|e| start + e + 1) else {
            out.push_str(rest);
            break;
        };
        let close = lower[open_end..].find("</style>").map(|e| open_end + e).unwrap_or(rest.len());
        out.push_str(&rest[..open_end]);
        out.push_str(&filter_css(&rest[open_end..close], allow_remote, remote));
        rest = &rest[close..];
        if rest.len() >= 8 && rest[..8].eq_ignore_ascii_case("</style>") {
            out.push_str("</style>");
            rest = &rest[8..];
        }
    }
    out
}

/// Removes `<style>` blocks, for HTML that is quoted into the editor where
/// the original's global styles would restyle the reply.
pub fn strip_style_blocks(html: &str) -> String {
    let mut out = String::with_capacity(html.len());
    let mut rest = html;
    loop {
        let lower = rest.to_ascii_lowercase();
        let Some(start) = lower.find("<style") else {
            out.push_str(rest);
            return out;
        };
        out.push_str(&rest[..start]);
        match lower[start..].find("</style>") {
            Some(end) => rest = &rest[start + end + 8..],
            None => return out,
        }
    }
}

/// Plain text as HTML: escaped, links clickable, `>` quotes as blockquotes.
pub fn text_to_html(text: &str) -> String {
    let mut out = String::from("<div class=\"lm-plain\" style=\"white-space: pre-wrap\">");
    let mut depth = 0usize;
    for line in text.replace("\r\n", "\n").split('\n') {
        let mut level = 0;
        let mut rest = line;
        loop {
            let trimmed = rest.trim_start_matches(' ');
            if let Some(r) = trimmed.strip_prefix('>') {
                level += 1;
                rest = r.strip_prefix(' ').unwrap_or(r);
            } else {
                break;
            }
        }
        if level == 0 {
            rest = line;
        }
        while depth < level {
            out.push_str("<blockquote type=\"cite\">");
            depth += 1;
        }
        while depth > level {
            out.push_str("</blockquote>");
            depth -= 1;
        }
        out.push_str(&linkify_escaped(rest));
        out.push('\n');
    }
    while depth > 0 {
        out.push_str("</blockquote>");
        depth -= 1;
    }
    out.push_str("</div>");
    out
}

pub fn escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for c in s.chars() {
        match c {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&#39;"),
            _ => out.push(c),
        }
    }
    out
}

fn linkify_escaped(text: &str) -> String {
    let finder = linkify::LinkFinder::new();
    let mut out = String::new();
    for span in finder.spans(text) {
        match span.kind() {
            Some(linkify::LinkKind::Url) => {
                let url = span.as_str();
                out.push_str(&format!("<a href=\"{}\" target=\"_blank\" rel=\"noopener noreferrer\">{}</a>", escape(url), escape(url)));
            }
            Some(linkify::LinkKind::Email) => {
                let email = span.as_str();
                out.push_str(&format!("<a href=\"mailto:{}\">{}</a>", escape(email), escape(email)));
            }
            _ => out.push_str(&escape(span.as_str())),
        }
    }
    out
}

/// HTML to readable plain text (for the text part of sent messages and quotes).
pub fn html_to_text(html: &str) -> String {
    let html = plain_breaks(html);
    let text = html2text::config::plain().string_from_read(html.as_bytes(), 78).unwrap_or_else(|_| ammonia::clean_text(&html));
    text.lines().map(|l| l.trim_end()).collect::<Vec<_>>().join("\n").trim().to_string()
}

/// Line breaks inside `lm-plain` blocks (plain text shown with
/// `white-space: pre-wrap`) as `<br>`, which HTML-to-text converters keep.
fn plain_breaks(html: &str) -> String {
    let mut out = String::with_capacity(html.len());
    let mut rest = html;
    while let Some(start) = rest.find("<div class=\"lm-plain\"") {
        out.push_str(&rest[..start]);
        let block = &rest[start..];
        // The end of the block: the `</div>` that closes it.
        let mut depth = 0usize;
        let mut end = block.len();
        let mut i = 0;
        while i < block.len() {
            if block[i..].starts_with("<div") {
                depth += 1;
                i += 4;
            } else if block[i..].starts_with("</div>") {
                depth = depth.saturating_sub(1);
                i += 6;
                if depth == 0 {
                    end = i;
                    break;
                }
            } else {
                i += block[i..].chars().next().map_or(1, char::len_utf8);
            }
        }
        out.push_str(&block[..end].replace("\r\n", "\n").replace('\n', "<br>"));
        rest = &block[end..];
    }
    out.push_str(rest);
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn plain_text_round_trip_keeps_lines() {
        let html = format!("<p>Oi</p>{}<p>fim</p>", text_to_html("linha 1\nlinha 2\n\n> citado"));
        let text = html_to_text(&html);
        assert!(text.contains("linha 1\nlinha 2"), "{text}");
        assert!(text.contains("fim"));
    }

    #[test]
    fn removes_scripts_and_remote_images() {
        let input = r#"<p onclick="x()">Hi<script>alert(1)</script><img src="https://t.example/p.gif"><img src="cid:logo@x"></p>
            <style>@import url(https://x/y.css); body { background: url('https://x/bg.png') } p { color: red }</style>
            <a href="javascript:alert(1)">bad</a><a href="https://ok.example">ok</a><form><input></form>"#;
        let mut cids = HashMap::new();
        cids.insert("logo@x".to_string(), "data:image/png;base64,AAAA".to_string());
        let s = sanitize(input, &cids, false);
        assert!(s.remote);
        assert!(!s.html.contains("script"));
        assert!(!s.html.contains("onclick"));
        assert!(!s.html.contains("https://t.example"));
        assert!(!s.html.contains("https://x/bg.png"));
        assert!(!s.html.contains("@import"));
        assert!(s.html.contains("color: red"));
        assert!(s.html.contains("data:image/png;base64,AAAA"));
        assert!(!s.html.contains("javascript"));
        assert!(s.html.contains("https://ok.example"));
        assert!(!s.html.contains("<input"));
        assert!(s.used_cids.contains("logo@x"));

        let allowed = sanitize(input, &cids, true);
        assert!(allowed.html.contains("https://t.example/p.gif"));
    }

    #[test]
    fn counts_and_blocks_trackers() {
        let input = r#"<p>Hi</p>
            <img src="https://images.shop.example/hero.jpg" width="600" alt="Hero">
            <img src="https://track.shop.example/open.gif?u=1" width="1" height="1">
            <img src="https://shop.example/o.png" style="display:none">
            <img src="https://t.list-manage.com/track/open.php?u=2" width="20" height="20">
            <img src="cid:missing@x"><img src="data:image/png;base64,AAAA" width="1" height="1">"#;
        let s = sanitize(input, &HashMap::new(), false);
        assert_eq!(s.trackers, 3);
        assert_eq!(s.blocked_images, 4);
        assert!(s.remote);
        assert!(!s.html.contains("#lm-"), "markers are removed: {}", s.html);
        assert!(!s.html.contains("example/"), "{}", s.html);
        assert!(s.html.contains("alt=\"Hero\""));
        assert!(s.html.contains("data:image/png;base64,AAAA"), "inline images are not trackers");

        // Showing images still blocks the trackers.
        let shown = sanitize(input, &HashMap::new(), true);
        assert_eq!(shown.trackers, 3);
        assert_eq!(shown.blocked_images, 0);
        assert!(shown.html.contains("https://images.shop.example/hero.jpg"));
        assert!(!shown.html.contains("track.shop.example"));
        assert!(!shown.html.contains("list-manage"));
        assert!(!shown.html.contains("shop.example/o.png"));

        let none = sanitize("<p>plain <b>text</b></p>", &HashMap::new(), false);
        assert_eq!((none.trackers, none.blocked_images, none.link_mismatches), (0, 0, 0));
        assert_eq!(none.html, "<p>plain <b>text</b></p>");
    }

    #[test]
    fn a_forged_marker_is_not_trusted() {
        let input = r#"<img src="data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7#lm-0000000000000000-0">"#;
        let s = sanitize(input, &HashMap::new(), false);
        assert_eq!(s.blocked_images, 0);
    }

    #[test]
    fn marks_links_whose_text_names_another_site() {
        let input = r#"<p><a href="https://evil.example/login?a=1&amp;b=2">https://bank.example/login</a>
            <a href="https://click.bank.example/c/1"><b>bank.example</b>/offers</a>
            <a href="https://evil.example">Read more</a>
            <a href="https://www.bank.example">www.bank.example</a>
            <a href="mailto:x@bank.example">bank.example</a>
            <a href="https://evil.example" data-lm-link-host="trusted.example">evil</a>
            <abbr title="x">bank.example</abbr></p>
            <style>/* <a href="https://evil.example">bank.example</a> */ p { color: red }</style>"#;
        let s = sanitize(input, &HashMap::new(), false);
        assert_eq!(s.link_mismatches, 1, "{}", s.html);
        assert!(s.html.contains(r#"data-lm-link-host="bank.example""#), "{}", s.html);
        assert!(s.html.contains("href=\"https://evil.example/login?a=1&amp;b=2\""), "{}", s.html);
        assert!(!s.html.contains("trusted.example"), "mail cannot set the mark itself");
        assert!(s.html.contains("rel=\"noopener noreferrer\""));
        assert_eq!(s.html.matches(LINK_HOST_ATTR).count(), 1);

        // Marks are removed again for HTML that leaves the reading pane.
        let stripped = strip_link_marks(&s.html);
        assert!(!stripped.contains(LINK_HOST_ATTR), "{stripped}");
        assert!(stripped.contains("href=\"https://evil.example/login?a=1&amp;b=2\""), "{stripped}");
        assert_eq!(strip_link_marks("<p>x</p>"), "<p>x</p>");
    }

    #[test]
    fn a_closing_tag_inside_an_attribute_does_not_end_the_link() {
        for input in [
            r#"<a href="https://evil.example/login"><span title="</a>">https://bank.example/login</span></a>"#,
            r#"<a href="https://evil.example/login"><img alt="</a>" src="data:image/gif;base64,R0lGODlhAQABAAAAACw=">https://bank.example/login</a>"#,
        ] {
            let s = sanitize(input, &HashMap::new(), false);
            assert_eq!(s.link_mismatches, 1, "{}", s.html);
            assert!(s.html.contains(r#"data-lm-link-host="bank.example""#), "{}", s.html);
        }
    }

    #[test]
    fn hidden_text_in_a_link_does_not_hide_the_mismatch() {
        for input in [
            // A hidden space splitting the address.
            r#"<a href="https://evil.example/login">https://bank.example/<span style="font-size:0"> </span>login</a>"#,
            // A styled child that does not make the text show again.
            r#"<a href="https://evil.example/login">https://bank.example/<span style="font-size:0"><b style="color:red"> </b></span>login</a>"#,
            r#"<a href="https://evil.example/login">bank.example<span style="display:none"> x</span>/login</a>"#,
            // A hidden decoy naming the real destination first.
            r#"<a href="https://evil.example/login"><span style="display:none">https://evil.example </span>https://bank.example/login</a>"#,
            r#"<a href="https://evil.example/login"><div style="opacity:0"><b style="color:red">evil.example</b></div>bank.example</a>"#,
            // A zero-width space inside the domain.
            "<a href=\"https://evil.example\">bank&#8203;.example</a>",
            "<a href=\"https://evil.example\">bank\u{200b}.example</a>",
        ] {
            let s = sanitize(input, &HashMap::new(), false);
            assert_eq!(s.link_mismatches, 1, "{input} -> {}", s.html);
            assert!(s.html.contains(r#"data-lm-link-host="bank.example""#), "{}", s.html);
        }
        // Text inside a font-size:0 wrapper that sets its own size shows.
        let input =
            r#"<a href="https://evil.example"><span style="font-size:0"><span style="font-size:16px">bank.example</span></span></a>"#;
        assert_eq!(sanitize(input, &HashMap::new(), false).link_mismatches, 1);
        // Hidden text is ignored, not the link: an honest one stays unmarked.
        let input = r#"<a href="https://bank.example"><span style="display:none">evil.example</span>bank.example</a>"#;
        assert_eq!(sanitize(input, &HashMap::new(), false).link_mismatches, 0);
        assert_eq!(visible_text(r#"a<span style="display:none">b<span>c</span>d</span>e<br>f"#), "aef");
    }

    #[test]
    fn plain_text_quotes() {
        let html = text_to_html("Hello <you>\n> quoted https://example.com\n>> deeper\nback");
        assert!(html.contains("Hello &lt;you&gt;"));
        assert!(html.contains("<blockquote type=\"cite\">quoted <a href=\"https://example.com\""));
        assert!(html.contains("<blockquote type=\"cite\">deeper"));
        assert!(html.ends_with("back\n</div>"));
    }
}

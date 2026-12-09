//! Trust signals for the reading pane: who vouches for the sender
//! (Authentication-Results, RFC 8601), spoofed display names and lookalike
//! domains, links whose text names another site, and known trackers.
//!
//! Which Authentication-Results are trusted: a receiving server adds its
//! header on top of the message and should remove copies carrying its own
//! authserv-id that arrived with it (RFC 8601 section 5), so anything below
//! may have been written by the sender. LowMail therefore looks only at the
//! topmost header. It is the receiving server's when its authserv-id
//! belongs to the account's own organisation (the same registrable domain
//! as the account's e-mail address or IMAP host: `mx.example.com` for
//! `ana@example.com`), when it is the message's only header (single-server
//! setups often name themselves with a bare host name), or when it has no
//! authserv-id at all (Microsoft 365 writes none). Results are then read
//! from that header and from the headers right below it carrying exactly
//! the same authserv-id (a server may add one per check), stopping at the
//! first header with another id: nothing under it is read, not even a copy
//! of the same id further down, nor a sibling id in the same organisation. An id-less topmost header is used alone. In every
//! other case nothing is trusted and no badge is shown.
//!
//! Registrable domains are approximated without the Public Suffix List:
//! the last two labels, or three under the usual second-level labels of
//! country domains (`example.com.br`, `example.co.uk`).

use std::collections::BTreeSet;
use std::net::IpAddr;

use crate::model::{Address, AuthCheck, AuthResult, AuthSummary, AuthVerdict, Trust, TrustWarning};

/// What the engine knows about the reader, for judging a message.
#[derive(Debug, Clone, Default)]
pub struct TrustContext {
    /// The account's own domains (e-mail domain, IMAP host): authserv-ids
    /// under them are the receiving server.
    pub account_domains: Vec<String>,
    /// Domains the reader knows: their own, identities, contacts and the
    /// people they have written to. Lookalikes of these are reported.
    pub known_domains: Vec<String>,
}

/// The parts of a message the sender checks look at.
pub struct Sender<'a> {
    pub from: Option<&'a Address>,
    pub reply_to: &'a [Address],
    /// Raw `Authentication-Results` values, top to bottom.
    pub auth_results: &'a [String],
    /// The domains of the mailing list the message came through
    /// (`List-Id`/`List-Post`, see [`list_domains`]).
    pub list_domains: &'a [String],
}

/// Header checks (authentication, spoofing, Reply-To). Link and tracker
/// counts come from the sanitizer and are filled in by the caller.
pub fn assess(sender: &Sender<'_>, ctx: &TrustContext) -> Trust {
    let from_domain = sender.from.and_then(|a| domain_of(&a.email));
    let mut auth = auth_summary(sender.auth_results, &ctx.account_domains, from_domain.as_deref());
    let mut warnings = Vec::new();
    if auth.as_ref().is_some_and(|a| a.verdict == AuthVerdict::Fail) {
        warnings.push(TrustWarning::NotAuthenticated);
    }
    let (sender_warnings, reply_to_domain) = sender_signals(sender.from, sender.reply_to, sender.list_domains, ctx);
    // A domain that imitates another, or a name showing someone else's
    // address, may well authenticate as itself; "Sender verified" next to
    // that warning would read as a vouch for whom it pretends to be.
    if let Some(a) = auth.as_mut().filter(|a| a.verdict == AuthVerdict::Pass && !sender_warnings.is_empty()) {
        a.verdict = AuthVerdict::Partial;
    }
    warnings.extend(sender_warnings);
    Trust { auth, warnings, reply_to_domain, ..Default::default() }
}

// ---------------------------------------------------------------------------
// Domains

/// Second-level labels under which country-code domains are registered.
const SECOND_LEVEL: &[&str] = &[
    "ac", "adv", "art", "blog", "co", "com", "edu", "eng", "go", "gob", "gouv", "gov", "ind", "inf", "ltd", "med", "mil", "ne", "net",
    "nic", "nom", "or", "org", "plc", "sch",
];

/// The part of a host name an organisation registers (`mail.example.com`
/// -> `example.com`, `www.example.com.br` -> `example.com.br`).
pub fn registrable_domain(host: &str) -> String {
    let host = host.trim().trim_end_matches('.').to_lowercase();
    if host.starts_with('[') || host.parse::<IpAddr>().is_ok() {
        return host;
    }
    let labels: Vec<&str> = host.split('.').filter(|l| !l.is_empty()).collect();
    let n = labels.len();
    if n <= 2 {
        return labels.join(".");
    }
    let keep = if labels[n - 1].len() == 2 && SECOND_LEVEL.contains(&labels[n - 2]) { 3 } else { 2 };
    labels[n - keep..].join(".")
}

/// The domain of an e-mail address, lowercase.
pub fn domain_of(email: &str) -> Option<String> {
    let domain = email.rsplit_once('@')?.1.trim().trim_end_matches('>').trim_end_matches('.').to_lowercase();
    (!domain.is_empty()).then_some(domain)
}

/// A domain in its ASCII (punycode) form.
fn to_ascii(domain: &str) -> String {
    let d = domain.trim().trim_end_matches('.').to_lowercase();
    let ascii = url::quirks::domain_to_ascii(&d);
    if ascii.is_empty() { d } else { ascii }
}

/// A domain as it is displayed (punycode decoded).
fn to_unicode(domain: &str) -> String {
    let unicode = url::quirks::domain_to_unicode(domain);
    if unicode.is_empty() { domain.to_string() } else { unicode }
}

/// The ASCII letter a character passes for: digits that look like letters,
/// accented Latin letters, and Cyrillic, Greek and Armenian homoglyphs.
fn confusable(c: char) -> char {
    match c {
        '0' => 'o',
        '1' => 'l',
        '\u{e0}'..='\u{e5}' | '\u{101}' | '\u{103}' | '\u{105}' | '\u{430}' | '\u{3b1}' => 'a',
        '\u{e7}' | '\u{107}' | '\u{10d}' | '\u{441}' | '\u{3f2}' => 'c',
        '\u{10f}' | '\u{111}' | '\u{501}' => 'd',
        '\u{e8}'..='\u{eb}' | '\u{113}' | '\u{117}' | '\u{119}' | '\u{11b}' | '\u{435}' | '\u{451}' | '\u{3b5}' => 'e',
        '\u{11f}' | '\u{261}' => 'g',
        '\u{4bb}' => 'h',
        '\u{ec}'..='\u{ef}' | '\u{12b}' | '\u{12f}' | '\u{131}' | '\u{269}' | '\u{456}' | '\u{457}' | '\u{3b9}' => 'i',
        '\u{458}' | '\u{3f3}' => 'j',
        '\u{43a}' | '\u{3ba}' => 'k',
        '\u{142}' | '\u{4cf}' => 'l',
        '\u{f1}' | '\u{144}' | '\u{148}' | '\u{578}' => 'n',
        '\u{f2}'..='\u{f6}' | '\u{f8}' | '\u{14d}' | '\u{151}' | '\u{43e}' | '\u{3bf}' | '\u{585}' => 'o',
        '\u{440}' | '\u{3c1}' => 'p',
        '\u{51b}' => 'q',
        '\u{15b}' | '\u{15f}' | '\u{161}' | '\u{455}' => 's',
        '\u{163}' | '\u{165}' | '\u{3c4}' => 't',
        '\u{f9}'..='\u{fc}' | '\u{16b}' | '\u{16f}' | '\u{171}' | '\u{173}' | '\u{3c5}' | '\u{57d}' => 'u',
        '\u{3bd}' => 'v',
        '\u{51d}' => 'w',
        '\u{445}' | '\u{3c7}' => 'x',
        '\u{fd}' | '\u{ff}' | '\u{443}' => 'y',
        '\u{17a}' | '\u{17c}' | '\u{17e}' => 'z',
        // Fullwidth Latin letters.
        '\u{ff41}'..='\u{ff5a}' => char::from_u32(c as u32 - 0xff41 + 'a' as u32).unwrap_or(c),
        _ => c,
    }
}

/// How a domain reads at a glance: homoglyphs folded to ASCII, `rn` read as
/// `m` and `vv` as `w`.
fn skeleton(domain: &str) -> String {
    let folded: String = domain.chars().flat_map(char::to_lowercase).map(confusable).collect();
    folded.replace("rn", "m").replace("vv", "w")
}

/// Damerau-Levenshtein distance (optimal string alignment: insertions,
/// deletions, substitutions and swaps of neighbours).
fn edit_distance(a: &str, b: &str) -> usize {
    let a: Vec<char> = a.chars().collect();
    let b: Vec<char> = b.chars().collect();
    let mut d = vec![vec![0usize; b.len() + 1]; a.len() + 1];
    for (i, row) in d.iter_mut().enumerate() {
        row[0] = i;
    }
    for (j, cell) in d[0].iter_mut().enumerate() {
        *cell = j;
    }
    for i in 1..=a.len() {
        for j in 1..=b.len() {
            let cost = usize::from(a[i - 1] != b[j - 1]);
            let mut v = (d[i - 1][j] + 1).min(d[i][j - 1] + 1).min(d[i - 1][j - 1] + cost);
            if i > 1 && j > 1 && a[i - 1] == b[j - 2] && a[i - 2] == b[j - 1] {
                v = v.min(d[i - 2][j - 2] + 1);
            }
            d[i][j] = v;
        }
    }
    d[a.len()][b.len()]
}

/// The registrable domains of `domains`, in ASCII form.
pub fn registrable_set<'a>(domains: impl IntoIterator<Item = &'a String>) -> BTreeSet<String> {
    domains.into_iter().map(|d| registrable_domain(&to_ascii(d))).filter(|d| !d.is_empty()).collect()
}

/// Large mail providers. Their addresses are never reported as imitating
/// another known domain: `mail.com` and `email.com` are not typos of
/// `gmail.com`.
const MAIL_PROVIDERS: &[&str] = &[
    "aol.com",
    "bol.com.br",
    "email.com",
    "fastmail.com",
    "gmail.com",
    "gmx.com",
    "gmx.de",
    "gmx.net",
    "googlemail.com",
    "hey.com",
    "hotmail.com",
    "icloud.com",
    "ig.com.br",
    "live.com",
    "mac.com",
    "mail.com",
    "mail.ru",
    "me.com",
    "msn.com",
    "outlook.com",
    "pm.me",
    "proton.me",
    "protonmail.com",
    "terra.com.br",
    "tutanota.com",
    "uol.com.br",
    "web.de",
    "yahoo.com",
    "yahoo.com.br",
    "yandex.com",
    "yandex.ru",
    "ymail.com",
    "zoho.com",
];

/// The known domain `domain` imitates, if any: the same skeleton (IDN
/// homographs, confusable characters), or a name one or two edits away
/// from a known one under the same suffix (two only for names of 8
/// characters or more; names shorter than 4 are not compared). Not
/// lookalikes: subdomains of known domains, the same name under another
/// suffix (`acme.co` and `acme.com`), a name that is another one with
/// letters added in front (`cloud.com` and `icloud.com`), and the large
/// mail providers.
pub fn lookalike(domain: &str, known: &BTreeSet<String>) -> Option<String> {
    let reg = registrable_domain(&to_ascii(domain));
    if reg.is_empty() || reg.parse::<IpAddr>().is_ok() || known.contains(&reg) || MAIL_PROVIDERS.contains(&reg.as_str()) {
        return None;
    }
    let skel = skeleton(&to_unicode(&reg));
    let (name, suffix) = skel.split_once('.').unwrap_or((skel.as_str(), ""));
    let mut best: Option<(usize, &String)> = None;
    for k in known {
        if k.parse::<IpAddr>().is_ok() {
            continue;
        }
        let ks = skeleton(&to_unicode(k));
        if ks == skel {
            return Some(k.clone());
        }
        let (known_name, known_suffix) = ks.split_once('.').unwrap_or((ks.as_str(), ""));
        if known_suffix != suffix {
            continue;
        }
        let name_len = known_name.chars().count();
        if name_len < 4 {
            continue;
        }
        if name.len() != known_name.len() && (name.ends_with(known_name) || known_name.ends_with(name)) {
            continue;
        }
        let max = if name_len >= 8 { 2 } else { 1 };
        let d = edit_distance(name, known_name);
        if (1..=max).contains(&d) && best.is_none_or(|(bd, _)| d < bd) {
            best = Some((d, k));
        }
    }
    best.map(|(_, k)| k.clone())
}

// ---------------------------------------------------------------------------
// Sender

/// E-mail addresses written inside a text (a display name).
fn addresses_in(text: &str) -> Vec<String> {
    text.split(|c: char| c.is_whitespace() || "<>()[]\"',;:".contains(c))
        .map(|t| t.trim_matches('.').to_lowercase())
        .filter(|t| match t.split_once('@') {
            Some((local, domain)) => !local.is_empty() && domain.contains('.') && !domain.starts_with('.') && !domain.contains('@'),
            None => false,
        })
        .collect()
}

/// The domains a mailing list names in its `List-Id` (`<list.example.org>`,
/// the id is a dotted name under the list's domain) and `List-Post`
/// (`<mailto:list@example.org>`) headers.
pub fn list_domains(list_id: Option<&str>, list_post: Option<&str>) -> Vec<String> {
    let mut domains = Vec::new();
    if let Some(id) = list_id {
        let id = id.rsplit_once('<').map_or(id, |(_, rest)| rest.split('>').next().unwrap_or(""));
        let id = id.trim().trim_end_matches('.').to_lowercase();
        if id.contains('.') && !id.contains(char::is_whitespace) {
            domains.push(id);
        }
    }
    if let Some(post) = list_post {
        for target in post.split(',') {
            let target = target.trim().trim_start_matches('<').split('>').next().unwrap_or("").trim();
            if let Some(mailto) = target.get(..7).filter(|s| s.eq_ignore_ascii_case("mailto:")).map(|_| &target[7..]) {
                domains.extend(domain_of(mailto.split('?').next().unwrap_or("")));
            }
        }
    }
    domains
}

/// Display-name and lookalike warnings, and the Reply-To domain when it
/// differs from the sender's.
pub fn sender_signals(
    from: Option<&Address>,
    reply_to: &[Address],
    list_domains: &[String],
    ctx: &TrustContext,
) -> (Vec<TrustWarning>, Option<String>) {
    let mut warnings = Vec::new();
    let Some(from) = from else { return (warnings, None) };
    let email = from.email.trim().to_lowercase();
    let from_domain = domain_of(&email);
    let from_org = from_domain.as_deref().map(registrable_domain);

    // `"support@bank.example" <someone@elsewhere.example>`. Mailing lists
    // that rewrite the sender to the list's own address write
    // `alice@example.com via List`; that is only accepted when the From
    // address really is in the list's domain.
    if let Some(name) = &from.name {
        let from_list = from_org.as_ref().is_some_and(|org| list_domains.iter().any(|d| registrable_domain(d) == *org));
        let rewritten_by_list = from_list && name.to_lowercase().contains(" via ");
        if !rewritten_by_list {
            let shown = addresses_in(name).into_iter().find(|a| *a != email && domain_of(a).as_deref().map(registrable_domain) != from_org);
            if let Some(shown) = shown {
                warnings.push(TrustWarning::DisplayNameAddress { shown, actual: from.email.clone() });
            }
        }
    }

    if let Some(domain) = &from_domain {
        let known = registrable_set(&ctx.known_domains);
        if let Some(imitates) = lookalike(domain, &known) {
            warnings.push(TrustWarning::Lookalike { domain: domain.clone(), imitates });
        }
    }

    let reply_to_domain =
        from_org.and_then(|org| reply_to.iter().filter_map(|a| domain_of(&a.email)).find(|d| registrable_domain(d) != org));
    (warnings, reply_to_domain)
}

// ---------------------------------------------------------------------------
// Authentication-Results (RFC 8601)

/// One `Authentication-Results` header.
#[derive(Debug, Clone, PartialEq)]
pub struct AuthHeader {
    pub authserv_id: String,
    pub results: Vec<MethodResult>,
}

#[derive(Debug, Clone, PartialEq)]
pub struct MethodResult {
    /// `spf`, `dkim`, `dmarc`, ... (lowercase, without version).
    pub method: String,
    /// `None` for values outside RFC 8601.
    pub result: Option<AuthResult>,
    pub details: Vec<String>,
}

/// Removes `(comments)`, nested or not, outside quoted strings.
fn strip_comments(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut depth = 0usize;
    let mut quoted = false;
    let mut escaped = false;
    for c in s.chars() {
        if escaped {
            escaped = false;
            if depth == 0 {
                out.push(c);
            }
            continue;
        }
        match c {
            '\\' if quoted || depth > 0 => {
                escaped = true;
                if depth == 0 {
                    out.push(c);
                }
            }
            '"' if depth == 0 => {
                quoted = !quoted;
                out.push(c);
            }
            '(' if !quoted => depth += 1,
            ')' if !quoted && depth > 0 => {
                depth -= 1;
                if depth == 0 {
                    out.push(' ');
                }
            }
            _ if depth == 0 => out.push(c),
            _ => {}
        }
    }
    out
}

/// Removes whitespace around `=` outside quoted strings (`dkim = pass`).
fn tighten_equals(s: &str) -> String {
    let chars: Vec<char> = s.chars().collect();
    let mut out = String::with_capacity(s.len());
    let mut quoted = false;
    for (i, &c) in chars.iter().enumerate() {
        if c == '"' {
            quoted = !quoted;
        }
        if !quoted && c.is_whitespace() {
            let next = chars[i + 1..].iter().find(|c| !c.is_whitespace());
            if out.ends_with('=') || next == Some(&'=') {
                continue;
            }
        }
        out.push(c);
    }
    out
}

/// Splits at characters matching `sep` outside quoted strings; empty pieces
/// are dropped.
fn split_unquoted(s: &str, sep: impl Fn(char) -> bool) -> Vec<String> {
    let mut parts = Vec::new();
    let mut current = String::new();
    let mut quoted = false;
    for c in s.chars() {
        if c == '"' {
            quoted = !quoted;
        }
        if !quoted && sep(c) {
            if !current.trim().is_empty() {
                parts.push(current.trim().to_string());
            }
            current.clear();
        } else {
            current.push(c);
        }
    }
    if !current.trim().is_empty() {
        parts.push(current.trim().to_string());
    }
    parts
}

fn parse_result(value: &str) -> Option<AuthResult> {
    Some(match value.trim_matches('"').to_ascii_lowercase().as_str() {
        "pass" => AuthResult::Pass,
        "fail" | "hardfail" => AuthResult::Fail,
        "softfail" => AuthResult::Softfail,
        "neutral" => AuthResult::Neutral,
        "none" => AuthResult::None,
        "temperror" => AuthResult::Temperror,
        "permerror" => AuthResult::Permerror,
        "policy" => AuthResult::Policy,
        _ => return None,
    })
}

/// Parses one header value: `authserv-id [version]; method=result
/// [reason=...] [ptype.property=value ...]; ...`. Microsoft 365 leaves the
/// authserv-id out and starts with the first result; the id is then empty.
pub fn parse_auth_header(value: &str) -> Option<AuthHeader> {
    let clean = tighten_equals(&strip_comments(value));
    let parts = split_unquoted(&clean, |c| c == ';');
    let first = parts.first()?;
    let first_token = first.split_whitespace().next()?;
    let (authserv_id, parts) = if first_token.contains('=') {
        (String::new(), &parts[..])
    } else {
        let id = first_token.trim_matches('"').to_lowercase();
        if id.is_empty() {
            return None;
        }
        (id, &parts[1..])
    };
    let mut results = Vec::new();
    for part in parts {
        let tokens = split_unquoted(part, char::is_whitespace);
        let Some((head, rest)) = tokens.split_first() else { continue };
        let Some((method, value)) = head.split_once('=') else { continue };
        let method = method.split('/').next().unwrap_or("").to_ascii_lowercase();
        if method.is_empty() {
            continue;
        }
        let details = rest
            .iter()
            .filter_map(|t| t.split_once('='))
            .map(|(k, v)| format!("{}={}", k.to_ascii_lowercase(), v.trim_matches('"')))
            .collect();
        results.push(MethodResult { method, result: parse_result(value), details });
    }
    Some(AuthHeader { authserv_id, results })
}

/// The domain a check vouches for: `smtp.mailfrom` (SPF; an address or a
/// bare domain, `smtp.helo` when there is no envelope sender) or
/// `header.d` (DKIM; `header.i` as a fallback).
fn checked_domain(method: &str, details: &[String]) -> Option<String> {
    let keys: &[&str] = if method == "spf" { &["smtp.mailfrom", "smtp.helo"] } else { &["header.d", "header.i"] };
    keys.iter().find_map(|key| {
        let value = details.iter().find_map(|d| d.split_once('=').filter(|(k, _)| k == key).map(|(_, v)| v))?;
        let domain = value.rsplit_once('@').map_or(value, |(_, d)| d).trim().trim_end_matches('.').to_lowercase();
        (!domain.is_empty()).then_some(domain)
    })
}

/// A check vouches for the From domain (DMARC relaxed alignment: the same
/// registrable domain).
fn aligned(method: &str, details: &[String], from_domain: Option<&str>) -> bool {
    let Some(from) = from_domain.map(registrable_domain).filter(|d| !d.is_empty()) else { return false };
    checked_domain(method, details).is_some_and(|d| registrable_domain(&d) == from)
}

/// SPF/DKIM/DMARC from the trusted headers (see the module notes).
/// `from_domain` is the domain of the From address: without a DMARC pass,
/// a passing SPF or DKIM only verifies the sender when it is for that
/// domain.
pub fn auth_summary(values: &[String], account_domains: &[String], from_domain: Option<&str>) -> Option<AuthSummary> {
    let headers: Vec<AuthHeader> = values.iter().filter_map(|v| parse_auth_header(v)).collect();
    let top = headers.first()?;
    let ours: Vec<String> = account_domains.iter().map(|d| registrable_domain(d)).filter(|d| !d.is_empty()).collect();
    let trusted: Vec<&AuthHeader> = if top.authserv_id.is_empty() {
        vec![top]
    } else if headers.len() == 1 || ours.contains(&registrable_domain(&top.authserv_id)) {
        headers.iter().take_while(|h| h.authserv_id == top.authserv_id).collect()
    } else {
        return None;
    };

    // The topmost trusted header that reports the method; of several DKIM
    // signatures, a passing one for the From domain, then any passing one.
    let pick = |method: &str| -> Option<AuthCheck> {
        trusted.iter().find_map(|h| {
            let all: Vec<&MethodResult> = h.results.iter().filter(|r| r.method == method && r.result.is_some()).collect();
            let passing = |r: &&&MethodResult| r.result == Some(AuthResult::Pass);
            let best = all
                .iter()
                .find(|r| passing(r) && aligned(method, &r.details, from_domain))
                .or_else(|| all.iter().find(passing))
                .or(all.first())?;
            Some(AuthCheck { result: best.result?, details: best.details.clone() })
        })
    };
    let (spf, dkim, dmarc) = (pick("spf"), pick("dkim"), pick("dmarc"));
    if spf.is_none() && dkim.is_none() && dmarc.is_none() {
        return None;
    }
    let verdict = verdict(spf.as_ref(), dkim.as_ref(), dmarc.as_ref(), from_domain);
    Some(AuthSummary { server: trusted[0].authserv_id.clone(), verdict, spf, dkim, dmarc })
}

/// Fail: DMARC failed, or SPF failed (or soft-failed) and DKIM failed too.
/// SPF failing with no DKIM signature is only partial: forwarded mail
/// soft-fails SPF and small senders often do not sign. Pass: DMARC passed,
/// or, with nothing failing and no DMARC policy, SPF or DKIM passed for the
/// From domain (relaxed alignment: the same registrable domain). A pass for
/// another domain says nothing about the From address: anyone can sign
/// their own mail. Anything else is partial.
fn verdict(spf: Option<&AuthCheck>, dkim: Option<&AuthCheck>, dmarc: Option<&AuthCheck>, from_domain: Option<&str>) -> AuthVerdict {
    let aligned_pass = |method: &str, check: Option<&AuthCheck>| {
        check.is_some_and(|c| c.result == AuthResult::Pass && aligned(method, &c.details, from_domain))
    };
    let passes = aligned_pass("spf", spf) || aligned_pass("dkim", dkim);
    let (spf, dkim, dmarc) = (spf.map(|c| c.result), dkim.map(|c| c.result), dmarc.map(|c| c.result));
    let spf_fails = matches!(spf, Some(AuthResult::Fail | AuthResult::Softfail));
    let dkim_fails = matches!(dkim, Some(AuthResult::Fail));
    if dmarc == Some(AuthResult::Fail) || (spf_fails && dkim_fails) {
        return AuthVerdict::Fail;
    }
    if dmarc == Some(AuthResult::Pass) {
        return AuthVerdict::Pass;
    }
    if passes && !spf_fails && !dkim_fails && matches!(dmarc, None | Some(AuthResult::None)) {
        AuthVerdict::Pass
    } else {
        AuthVerdict::Partial
    }
}

// ---------------------------------------------------------------------------
// Links

/// Endings that make `name.ext` a file or a code library (`Node.js`)
/// rather than a domain.
const FILE_EXTENSIONS: &[&str] = &[
    "asp", "aspx", "csv", "doc", "docx", "eml", "gif", "htm", "html", "ics", "jpeg", "jpg", "js", "json", "jsp", "jsx", "md", "mp3", "mp4",
    "odt", "pdf", "php", "png", "ppt", "pptx", "py", "rb", "svg", "ts", "tsx", "txt", "vcf", "webp", "xls", "xlsx", "xml",
];

/// Characters that take no room on screen: zero-width spaces and joiners,
/// soft hyphens, bidirectional controls and the byte-order mark. A link
/// text can hide them inside a domain (`bank&#8203;.example`).
fn is_invisible(c: char) -> bool {
    matches!(c, '\u{ad}' | '\u{34f}' | '\u{61c}' | '\u{180e}' | '\u{200b}'..='\u{200f}' | '\u{202a}'..='\u{202e}' | '\u{2060}'..='\u{2064}' | '\u{2066}'..='\u{2069}' | '\u{feff}')
}

/// The host a link's visible text names, when the text is or contains a
/// URL or a domain (`https://bank.example/login`, `www.bank.example`,
/// `bank.example`, `Acesse https://bank.example/ agora`): the first such
/// word counts. In ASCII (punycode) form.
pub fn text_host(text: &str) -> Option<String> {
    let text: String = text.chars().filter(|c| !is_invisible(*c)).collect();
    text.split_whitespace().find_map(word_host)
}

/// The host one word of a link text names (see [`text_host`]). A bare
/// domain (no scheme, no `www.`) must end in a lowercase suffix that is not
/// a file extension, unless a path follows: `Node.js` and `ASP.NET` are
/// names, not sites.
fn word_host(word: &str) -> Option<String> {
    let t = word.trim_start_matches(['(', '<', '[', '"', '\'']).trim_end_matches(['.', ',', ';', ':', '!', '?', ')', '>', ']', '"', '\'']);
    if t.is_empty() {
        return None;
    }
    let lower = t.to_lowercase();
    let has_scheme = lower.starts_with("http://") || lower.starts_with("https://");
    // An `@` before the path is an e-mail address (or user info); one in
    // the path or query (`/login?u=ana@bank.example`) is fine.
    let authority = lower.split_once("://").map_or(lower.as_str(), |(_, rest)| rest);
    if authority.split(['/', '?', '#']).next().unwrap_or("").contains('@') {
        return None;
    }
    if !has_scheme && !lower.starts_with("www.") {
        let host = lower.split(['/', '?', '#']).next()?;
        let labels: Vec<&str> = host.split('.').collect();
        if labels.len() < 2 || labels.iter().any(|l| l.is_empty() || !l.chars().all(|c| c.is_alphanumeric() || c == '-')) {
            return None;
        }
        let tld = labels[labels.len() - 1];
        if tld.chars().count() < 2 || !tld.chars().all(char::is_alphabetic) {
            return None;
        }
        let written_tld = t.split(['/', '?', '#']).next().unwrap_or("").rsplit('.').next().unwrap_or("");
        let has_path = lower.contains('/');
        if !has_path && (FILE_EXTENSIONS.contains(&tld) || written_tld.chars().any(char::is_uppercase)) {
            return None;
        }
    }
    let candidate = if has_scheme { lower } else { format!("http://{lower}") };
    let url = url::Url::parse(&candidate).ok()?;
    let host = url.host_str()?.trim_end_matches('.').to_string();
    host.contains('.').then_some(host)
}

/// How an inline style hides an element's text, so a link text can slip a
/// word break or a decoy into it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Hidden {
    No,
    /// `display:none`, `opacity:0`: nothing inside shows.
    Always,
    /// `font-size:0`, `visibility:hidden`: an element inside can show
    /// again with its own style.
    UnlessReset,
}

/// The declarations of an inline style: lowercase property, lowercase value
/// without `!important`, and whether the value is a zero number.
fn style_decls(style: &str) -> impl Iterator<Item = (String, String, bool)> + '_ {
    style.split(';').filter_map(|decl| {
        let (prop, value) = decl.split_once(':')?;
        let prop = prop.trim().to_ascii_lowercase();
        let value = value.trim().trim_end_matches("!important").trim().to_ascii_lowercase();
        let number: String = value.chars().take_while(|c| c.is_ascii_digit() || *c == '.').collect();
        let zero = number.parse::<f32>().is_ok_and(|n| n <= 0.0);
        Some((prop, value, zero))
    })
}

pub fn hides_text(style: &str) -> Hidden {
    let mut hidden = Hidden::No;
    for (prop, value, zero) in style_decls(style) {
        match prop.as_str() {
            "display" if value == "none" => return Hidden::Always,
            "opacity" if zero => return Hidden::Always,
            "visibility" if value == "hidden" || value == "collapse" => hidden = Hidden::UnlessReset,
            "font-size" if zero => hidden = Hidden::UnlessReset,
            _ => {}
        }
    }
    hidden
}

/// An inline style that makes text show again inside a
/// [`Hidden::UnlessReset`] element: a non-zero `font-size` or
/// `visibility:visible`.
pub fn shows_text(style: &str) -> bool {
    style_decls(style).any(|(prop, value, zero)| (prop == "font-size" && !zero) || (prop == "visibility" && value == "visible"))
}

/// The host of an `http(s)` link.
pub fn href_host(href: &str) -> Option<String> {
    let href = href.trim();
    let url = if href.starts_with("//") { url::Url::parse(&format!("https:{href}")) } else { url::Url::parse(href) }.ok()?;
    if !matches!(url.scheme(), "http" | "https") {
        return None;
    }
    url.host_str().map(|h| h.trim_end_matches('.').to_lowercase())
}

/// The host a link's text shows when it belongs to another organisation
/// than the one the link opens (`www.` and subdomains of the same
/// registrable domain are fine).
pub fn link_mismatch(text: &str, href: &str) -> Option<String> {
    let shown = text_host(text)?;
    let actual = href_host(href)?;
    (registrable_domain(&shown) != registrable_domain(&actual)).then_some(shown)
}

// ---------------------------------------------------------------------------
// Trackers

/// Hosts that serve open-tracking pixels for mailing services and e-mail
/// trackers (matched with their subdomains).
const TRACKER_HOSTS: &[&str] = &[
    "awstrack.me",
    "bananatag.com",
    "doubleclick.net",
    "emltrk.com",
    "exct.net",
    "getnotify.com",
    "google-analytics.com",
    "list-manage.com",
    "mailfoogae.appspot.com",
    "mailtrack.io",
    "mandrillapp.com",
    "mixpanel.com",
    "sendgrid.net",
    "yesware.com",
];

pub fn is_tracker_host(host: &str) -> bool {
    let host = host.trim_end_matches('.').to_ascii_lowercase();
    TRACKER_HOSTS.iter().any(|t| host == *t || host.strip_suffix(t).is_some_and(|rest| rest.ends_with('.')))
}

/// A CSS or attribute length in pixels (`1`, `1px`).
fn px(value: &str) -> Option<f32> {
    let v = value.trim().to_ascii_lowercase();
    v.strip_suffix("px").unwrap_or(&v).trim().parse::<f32>().ok()
}

/// An image nobody is meant to see: 1x1 (or zero-sized) by its attributes or
/// style, or hidden with `display:none`, `visibility:hidden` or `opacity:0`.
pub fn is_pixel(width: Option<&str>, height: Option<&str>, style: Option<&str>) -> bool {
    let mut w = width.and_then(px);
    let mut h = height.and_then(px);
    for decl in style.unwrap_or("").split(';') {
        let Some((prop, value)) = decl.split_once(':') else { continue };
        let prop = prop.trim().to_ascii_lowercase();
        let value = value.trim().trim_end_matches("!important").trim().to_ascii_lowercase();
        match prop.as_str() {
            "display" if value == "none" => return true,
            "visibility" if value == "hidden" => return true,
            "opacity" if value.parse::<f32>().is_ok_and(|o| o <= 0.0) => return true,
            "max-width" | "max-height" if px(&value).is_some_and(|v| v <= 0.0) => return true,
            "width" => w = px(&value).or(w),
            "height" => h = px(&value).or(h),
            _ => {}
        }
    }
    match (w, h) {
        (Some(w), Some(h)) => w <= 1.0 && h <= 1.0,
        (Some(v), None) | (None, Some(v)) => v <= 0.0,
        (None, None) => false,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ctx(known: &[&str]) -> TrustContext {
        TrustContext {
            account_domains: vec!["example.com".into(), "imap.example.com".into()],
            known_domains: known.iter().map(|s| s.to_string()).collect(),
        }
    }

    fn addr(name: Option<&str>, email: &str) -> Address {
        Address::new(name.map(str::to_string), email)
    }

    #[test]
    fn registrable_domains() {
        assert_eq!(registrable_domain("mail.example.com"), "example.com");
        assert_eq!(registrable_domain("www.example.com.br"), "example.com.br");
        assert_eq!(registrable_domain("a.b.example.co.uk."), "example.co.uk");
        assert_eq!(registrable_domain("example.io"), "example.io");
        assert_eq!(registrable_domain("x.y.example.de"), "example.de");
        assert_eq!(registrable_domain("127.0.0.1"), "127.0.0.1");
        assert_eq!(domain_of("Ana@Example.COM").as_deref(), Some("example.com"));
    }

    #[test]
    fn parses_authentication_results() {
        let h = parse_auth_header(
            "mx.example.com 1; spf=pass (sender IP is 192.0.2.1) smtp.mailfrom=bank.example; dkim = pass header.d=bank.example header.s=\"sel 1\"; dmarc=pass (p=reject dis=none) header.from=bank.example; arc=none",
        )
        .unwrap();
        assert_eq!(h.authserv_id, "mx.example.com");
        assert_eq!(h.results.len(), 4);
        assert_eq!(h.results[0].method, "spf");
        assert_eq!(h.results[0].result, Some(AuthResult::Pass));
        assert_eq!(h.results[0].details, vec!["smtp.mailfrom=bank.example"]);
        assert_eq!(h.results[1].details, vec!["header.d=bank.example", "header.s=sel 1"]);
        assert_eq!(h.results[2].result, Some(AuthResult::Pass));
        assert_eq!(h.results[3].result, Some(AuthResult::None));

        let none = parse_auth_header("mx.example.com; none").unwrap();
        assert!(none.results.is_empty());
        let versioned = parse_auth_header("mx.example.com; dkim/1=fail reason=\"bad signature\"; spf=hardfail").unwrap();
        assert_eq!(versioned.results[0].method, "dkim");
        assert_eq!(versioned.results[0].details, vec!["reason=bad signature"]);
        assert_eq!(versioned.results[1].result, Some(AuthResult::Fail));
        assert_eq!(parse_auth_header("mx.example.com; spf=bogus").unwrap().results[0].result, None);
        assert!(parse_auth_header("").is_none());
    }

    #[test]
    fn trusts_only_the_receiving_server() {
        let ours = "mx.example.com; spf=fail smtp.mailfrom=bank.example; dkim=none; dmarc=fail header.from=bank.example".to_string();
        let forged = "mail.attacker.example; spf=pass; dkim=pass; dmarc=pass".to_string();
        let account = vec!["example.com".to_string()];
        let s = auth_summary(&[ours.clone(), forged.clone()], &account, None).unwrap();
        assert_eq!(s.server, "mx.example.com");
        assert_eq!(s.verdict, AuthVerdict::Fail);
        assert_eq!(s.dmarc.unwrap().result, AuthResult::Fail);
        // A foreign header on top means the receiving server added none:
        // nothing can be trusted.
        assert!(auth_summary(&[forged.clone(), ours], &account, None).is_none());
        // A single header from an unknown server is used.
        let s = auth_summary(std::slice::from_ref(&forged), &account, None).unwrap();
        assert_eq!(s.verdict, AuthVerdict::Pass);
        // Several, none ours: nothing to trust.
        assert!(auth_summary(&[forged.clone(), forged], &account, None).is_none());
        assert!(auth_summary(&[], &account, None).is_none());
        assert!(auth_summary(&["mx.example.com; none".to_string()], &account, None).is_none());
    }

    #[test]
    fn sibling_ids_are_not_merged() {
        // The server only checks SPF; the sender adds DKIM and DMARC under
        // another id of the same organisation, which the server does not
        // strip.
        let account = vec!["example.com".to_string()];
        let real = "mx.example.com; spf=fail smtp.mailfrom=bank.example".to_string();
        for id in ["example.com", "auth.example.com"] {
            let forged = format!("{id}; dkim=pass header.d=bank.example; dmarc=pass header.from=bank.example");
            let s = auth_summary(&[real.clone(), forged], &account, None).unwrap();
            assert_eq!(s.server, "mx.example.com");
            assert_eq!(s.spf.as_ref().unwrap().result, AuthResult::Fail);
            assert!(s.dkim.is_none() && s.dmarc.is_none(), "{id}: {s:?}");
            assert_ne!(s.verdict, AuthVerdict::Pass);
        }
        // Hosted domain: the provider's header does not match the account;
        // a forged one below in the account's domain is not used either.
        let google = "mx.google.com; spf=fail smtp.mailfrom=bank.example; dmarc=fail header.from=bank.example".to_string();
        let forged = "example.com; spf=pass; dkim=pass; dmarc=pass".to_string();
        assert!(auth_summary(&[google.clone(), forged], &account, None).is_none());
        assert_eq!(auth_summary(&[google], &account, None).unwrap().verdict, AuthVerdict::Fail);
        // One server adding a header per check: all of them are read.
        let s = auth_summary(&["mx.example.com; dkim=pass".to_string(), "mx.example.com; spf=pass".to_string()], &account, None).unwrap();
        assert!(s.spf.is_some() && s.dkim.is_some());
        // Only the run at the top: the same id below another header is not.
        let s = auth_summary(
            &[
                "mx.example.com; spf=fail".to_string(),
                "relay.other.example; spf=pass".to_string(),
                "mx.example.com; dkim=pass; dmarc=pass".to_string(),
            ],
            &account,
            None,
        )
        .unwrap();
        assert!(s.dkim.is_none() && s.dmarc.is_none(), "{s:?}");
    }

    #[test]
    fn header_without_authserv_id() {
        // Microsoft 365 / Outlook.com.
        let ms = "spf=pass (sender IP is 192.0.2.1) smtp.mailfrom=bank.example; dkim=pass (signature was verified) header.d=bank.example;dmarc=fail action=quarantine header.from=bank.example;compauth=fail reason=000";
        let h = parse_auth_header(ms).unwrap();
        assert_eq!(h.authserv_id, "");
        assert_eq!(h.results.len(), 4);
        assert_eq!(h.results[0].method, "spf");
        let account = vec!["company.example".to_string(), "outlook.office365.com".to_string()];
        let forged = "spf=pass; dkim=pass; dmarc=pass".to_string();
        let s = auth_summary(&[ms.to_string(), forged.clone()], &account, None).unwrap();
        assert_eq!(s.server, "");
        assert_eq!(s.verdict, AuthVerdict::Fail);
        // Only the topmost id-less header is read.
        let s = auth_summary(&["spf=fail".to_string(), forged], &account, None).unwrap();
        assert!(s.dkim.is_none() && s.dmarc.is_none());
    }

    #[test]
    fn verdicts() {
        let account = vec!["example.com".to_string()];
        let v = |s: &str| auth_summary(&[format!("mx.example.com; {s}")], &account, Some("bank.example")).unwrap().verdict;
        assert_eq!(v("spf=pass; dkim=pass; dmarc=pass"), AuthVerdict::Pass);
        assert_eq!(v("spf=fail; dkim=pass; dmarc=pass"), AuthVerdict::Pass, "DKIM vouches, DMARC passes");
        assert_eq!(v("spf=softfail; dkim=fail"), AuthVerdict::Fail);
        assert_eq!(v("spf=fail"), AuthVerdict::Partial, "unsigned, SPF alone");
        assert_eq!(v("spf=softfail; dkim=none; dmarc=none"), AuthVerdict::Partial, "forwarded through an alias");
        assert_eq!(v("spf=fail; dkim=fail; dmarc=none"), AuthVerdict::Fail);
        assert_eq!(v("spf=pass smtp.mailfrom=bounce@bank.example; dkim=none; dmarc=none"), AuthVerdict::Pass);
        assert_eq!(v("spf=pass smtp.mailfrom=mail.bank.example"), AuthVerdict::Pass, "relaxed alignment");
        assert_eq!(v("dkim=pass header.d=bank.example; dmarc=none"), AuthVerdict::Pass);
        assert_eq!(v("dkim=pass header.i=@news.bank.example"), AuthVerdict::Pass);
        assert_eq!(v("spf=pass; dkim=none; dmarc=none"), AuthVerdict::Partial, "for which domain?");
        assert_eq!(v("spf=pass smtp.mailfrom=bank.example; dkim=fail"), AuthVerdict::Partial);
        assert_eq!(v("spf=neutral"), AuthVerdict::Partial);
        assert_eq!(v("spf=pass; dkim=pass; dmarc=fail"), AuthVerdict::Fail);
        // Several DKIM signatures: one passing is enough.
        let s = auth_summary(&["mx.example.com; dkim=fail header.d=a.example; dkim=pass header.d=b.example".to_string()], &account, None)
            .unwrap();
        assert_eq!(s.dkim.unwrap().details, vec!["header.d=b.example"]);
    }

    #[test]
    fn passes_for_another_domain_do_not_verify_the_sender() {
        // A forged From in a domain without DMARC, sent from the attacker's
        // own server: SPF and DKIM pass, for the attacker's domain.
        let account = vec!["lowmail.test".to_string()];
        let spoof =
            "mx.lowmail.test; spf=pass smtp.mailfrom=evil.example; dkim=pass header.d=evil.example; dmarc=none header.from=empresa.com.br";
        let s = auth_summary(&[spoof.to_string()], &account, Some("empresa.com.br")).unwrap();
        assert_eq!(s.verdict, AuthVerdict::Partial);
        // SPF alone, unaligned.
        let v = |s: &str| auth_summary(&[format!("mx.lowmail.test; {s}")], &account, Some("empresa.com.br")).unwrap().verdict;
        assert_eq!(v("spf=pass smtp.mailfrom=bounce@evil.example; dmarc=none"), AuthVerdict::Partial);
        // DKIM alone, unaligned; a lookalike suffix is not the same domain.
        assert_eq!(v("dkim=pass header.d=evil.example; dmarc=none"), AuthVerdict::Partial);
        assert_eq!(v("dkim=pass header.d=empresa.com.br.evil.example"), AuthVerdict::Partial);
        // An unknown From domain cannot be aligned with.
        assert_eq!(auth_summary(&[spoof.to_string()], &account, None).unwrap().verdict, AuthVerdict::Partial);
        // A DMARC pass is aligned by definition.
        assert_eq!(v("spf=pass smtp.mailfrom=evil.example; dmarc=pass header.from=empresa.com.br"), AuthVerdict::Pass);
        // Of several passing signatures, the From domain's is shown.
        let s = auth_summary(
            &["mx.lowmail.test; dkim=pass header.d=esp.example; dkim=pass header.d=empresa.com.br; dmarc=none".to_string()],
            &account,
            Some("news.empresa.com.br"),
        )
        .unwrap();
        assert_eq!(s.verdict, AuthVerdict::Pass);
        assert_eq!(s.dkim.unwrap().details, vec!["header.d=empresa.com.br"]);
    }

    #[test]
    fn spoofing_caps_a_pass() {
        // The lookalike domain authenticates as itself: not "verified".
        let c = ctx(&["bank.example"]);
        let from = addr(Some("Bank"), "alerts@bnak.example");
        let results = ["mx.example.com; spf=pass smtp.mailfrom=bnak.example; dkim=pass header.d=bnak.example; dmarc=pass".to_string()];
        let sender = Sender { from: Some(&from), reply_to: &[], auth_results: &results, list_domains: &[] };
        let t = assess(&sender, &c);
        assert_eq!(t.auth.unwrap().verdict, AuthVerdict::Partial);
        assert_eq!(t.warnings, vec![TrustWarning::Lookalike { domain: "bnak.example".into(), imitates: "bank.example".into() }]);
        // Without a warning the pass stands.
        let from = addr(Some("Bank"), "alerts@bank.example");
        let results = ["mx.example.com; spf=pass smtp.mailfrom=bank.example; dmarc=none".to_string()];
        let sender = Sender { from: Some(&from), reply_to: &[], auth_results: &results, list_domains: &[] };
        let t = assess(&sender, &c);
        assert_eq!(t.auth.unwrap().verdict, AuthVerdict::Pass);
        assert!(t.warnings.is_empty());
    }

    #[test]
    fn display_name_with_another_address() {
        let c = ctx(&[]);
        let from = addr(Some("support@bank.example"), "random@elsewhere.example");
        let (w, _) = sender_signals(Some(&from), &[], &[], &c);
        assert_eq!(
            w,
            vec![TrustWarning::DisplayNameAddress { shown: "support@bank.example".into(), actual: "random@elsewhere.example".into() }]
        );
        // The same address, or the same organisation, is fine.
        for (name, email) in [
            ("ana@example.org", "ana@example.org"),
            ("Ana <ANA@example.org>", "ana@example.org"),
            ("support@example.org", "noreply@mail.example.org"),
        ] {
            let (w, _) = sender_signals(Some(&addr(Some(name), email)), &[], &[], &c);
            assert!(w.is_empty(), "{name} <{email}>: {w:?}");
        }
        // Mailing lists that rewrite From to the list's address.
        let list = addr(Some("'alice@example.org' via Rustaceans"), "rustaceans@lists.example.net");
        let list_id = list_domains(Some("Rust users <rustaceans.lists.example.net>"), None);
        assert_eq!(list_id, vec!["rustaceans.lists.example.net"]);
        assert!(sender_signals(Some(&list), &[], &list_id, &c).0.is_empty());
        let list_post = list_domains(None, Some("<mailto:rustaceans@lists.example.net>"));
        assert_eq!(list_post, vec!["lists.example.net"]);
        assert!(sender_signals(Some(&list), &[], &list_post, &c).0.is_empty());
        assert!(!sender_signals(Some(&list), &[], &[], &c).0.is_empty());
        // A List-Id naming another domain does not excuse the From address.
        let phish = addr(Some("support@bank.example via Alerts"), "x@evil.example");
        let elsewhere = list_domains(Some("<a.b>"), Some("<mailto:list@lists.other.example>"));
        assert_eq!(
            sender_signals(Some(&phish), &[], &elsewhere, &c).0,
            vec![TrustWarning::DisplayNameAddress { shown: "support@bank.example".into(), actual: "x@evil.example".into() }]
        );
        assert_eq!(list_domains(Some("no id here"), Some("NO")), Vec::<String>::new());
    }

    #[test]
    fn lookalike_domains() {
        let known =
            registrable_set(&["example.com".to_string(), "paypal.com".to_string(), "lowmail.test".to_string(), "uol.com.br".to_string()]);
        assert_eq!(lookalike("examp1e.com", &known).as_deref(), Some("example.com"));
        assert_eq!(lookalike("exarnple.com", &known).as_deref(), Some("example.com"));
        assert_eq!(lookalike("1owmail.test", &known).as_deref(), Some("lowmail.test"));
        assert_eq!(lookalike("paypa.com", &known).as_deref(), Some("paypal.com"));
        assert_eq!(lookalike("exmaple.com", &known).as_deref(), Some("example.com"), "swapped letters");
        assert_eq!(lookalike("examp1e.com.br", &known), None, "another suffix");
        // IDN homograph: Cyrillic a, in Unicode and punycode.
        let cyrillic = "p\u{430}ypal.com";
        let puny = url::quirks::domain_to_ascii(cyrillic);
        assert!(puny.starts_with("xn--"), "{puny}");
        assert_eq!(lookalike(cyrillic, &known).as_deref(), Some("paypal.com"));
        assert_eq!(lookalike(&puny, &known).as_deref(), Some("paypal.com"));
        // Not lookalikes: known domains, their subdomains, distant or short names.
        assert_eq!(lookalike("example.com", &known), None);
        assert_eq!(lookalike("news.example.com", &known), None);
        assert_eq!(lookalike("mail.paypal.com", &known), None);
        assert_eq!(lookalike("bol.com.br", &known), None, "a mail provider");
        assert_eq!(lookalike("another.org", &known), None);
        assert_eq!(lookalike("10.0.0.1", &known), None);
    }

    #[test]
    fn lookalike_false_positives() {
        let known = registrable_set(&[
            "gmail.com".to_string(),
            "icloud.com".to_string(),
            "acme.com".to_string(),
            "lowmail.test".to_string(),
            "dot.com".to_string(),
        ]);
        // Real providers one edit away from another one.
        assert_eq!(lookalike("mail.com", &known), None);
        assert_eq!(lookalike("email.com", &known), None);
        // Another word with letters in front, not a typo.
        assert_eq!(lookalike("cloud.com", &known), None);
        assert_eq!(lookalike("bigacme.com", &known), None);
        // The same name under another suffix.
        assert_eq!(lookalike("acme.co", &known), None);
        assert_eq!(lookalike("acme.com.br", &known), None);
        assert_eq!(lookalike("lowmail.example", &known), None);
        // Short names are not compared.
        assert_eq!(lookalike("dog.com", &known), None);
        // Typos are still caught.
        assert_eq!(lookalike("gmai1.com", &known).as_deref(), Some("gmail.com"));
        assert_eq!(lookalike("acne.com", &known).as_deref(), Some("acme.com"));
        assert_eq!(lookalike("icluod.com", &known).as_deref(), Some("icloud.com"));
    }

    #[test]
    fn lookalike_warning_and_reply_to() {
        let c = ctx(&["bank.example"]);
        let from = addr(Some("Bank"), "alerts@bnak.example");
        let (w, reply) = sender_signals(Some(&from), &[addr(None, "help@gmail.example")], &[], &c);
        assert_eq!(w, vec![TrustWarning::Lookalike { domain: "bnak.example".into(), imitates: "bank.example".into() }]);
        assert_eq!(reply.as_deref(), Some("gmail.example"));
        // Reply-To in the same organisation is not noted.
        let from = addr(Some("Bank"), "news@mail.bank.example");
        let (w, reply) = sender_signals(Some(&from), &[addr(None, "support@bank.example")], &[], &c);
        assert!(w.is_empty());
        assert_eq!(reply, None);
    }

    #[test]
    fn link_hosts() {
        assert_eq!(text_host("https://bank.example/login").as_deref(), Some("bank.example"));
        assert_eq!(text_host("www.bank.example").as_deref(), Some("www.bank.example"));
        assert_eq!(text_host(" bank.example/offers. ").as_deref(), Some("bank.example"));
        assert_eq!(text_host("Click here"), None);
        assert_eq!(text_host("report.pdf"), None);
        assert_eq!(text_host("v1.2"), None);
        assert_eq!(text_host("ana@example.com"), None);
        assert_eq!(text_host("mailto:ana@example.com"), None);
        assert_eq!(text_host("https://bank.example/login?u=ana@bank.example").as_deref(), Some("bank.example"));
        assert_eq!(text_host("https://bank.example/@account").as_deref(), Some("bank.example"));
        assert_eq!(text_host("bank.example/@account").as_deref(), Some("bank.example"));
        assert_eq!(link_mismatch("https://bank.example/login?u=ana@bank.example", "https://evil.example").as_deref(), Some("bank.example"));
        assert_eq!(href_host("https://Evil.example/x").as_deref(), Some("evil.example"));
        assert_eq!(href_host("mailto:ana@example.com"), None);

        assert_eq!(link_mismatch("https://bank.example/login", "https://evil.example/login").as_deref(), Some("bank.example"));
        assert_eq!(link_mismatch("bank.example", "http://bank-login.example").as_deref(), Some("bank.example"));
        // Same organisation, plain text, or no host in the text.
        assert_eq!(link_mismatch("example.com", "https://www.example.com/"), None);
        assert_eq!(link_mismatch("example.com/news", "https://click.example.com/c/123"), None);
        assert_eq!(link_mismatch("www.example.com.br", "https://example.com.br"), None);
        assert_eq!(link_mismatch("Read more", "https://evil.example"), None);
        assert_eq!(link_mismatch("bank.example", "mailto:x@bank.example"), None);
    }

    #[test]
    fn link_text_evasions() {
        // Invisible characters inside the domain.
        assert_eq!(link_mismatch("bank\u{200b}.example", "https://evil.example").as_deref(), Some("bank.example"));
        assert_eq!(link_mismatch("ba\u{ad}nk.example", "https://evil.example").as_deref(), Some("bank.example"));
        assert_eq!(link_mismatch("\u{feff}https://bank\u{2060}.example/login", "https://evil.example").as_deref(), Some("bank.example"));
        // A space (made invisible in the HTML) splitting the address, or
        // words around it: the first address counts.
        assert_eq!(link_mismatch("https://bank.example/ login", "https://evil.example/login").as_deref(), Some("bank.example"));
        assert_eq!(link_mismatch("Acesse https://bank.example agora", "https://evil.example").as_deref(), Some("bank.example"));
        assert_eq!(link_mismatch("Acesse bank.example/conta", "https://evil.example").as_deref(), Some("bank.example"));
        assert_eq!(link_mismatch("Acesse www.bank.example agora", "https://www.bank.example/x"), None);
    }

    #[test]
    fn link_text_false_positives() {
        // Library and product names are not sites.
        for name in ["Node.js", "node.js", "ASP.NET", "Vue.js", "Next.js", "README.md", "Get started with Node.js today"] {
            assert_eq!(text_host(name), None, "{name}");
            assert_eq!(link_mismatch(name, "https://nodejs.org"), None, "{name}");
        }
        assert_eq!(link_mismatch("Learn ASP.NET Core", "https://dotnet.microsoft.com"), None);
        // Plain words, numbers and sentences without a domain.
        for text in ["Veja mais", "R$ 1.299,90", "v2.0 lançada", "Sr. Silva", "e.g. this", "fim.Veja"] {
            assert_eq!(text_host(text), None, "{text}");
        }
        // A mixed-case name still counts with a lowercase suffix or a path.
        assert_eq!(text_host("PayPal.com").as_deref(), Some("paypal.com"));
        assert_eq!(text_host("Bank.Example/login").as_deref(), Some("bank.example"));
    }

    #[test]
    fn hidden_styles() {
        assert_eq!(hides_text("font-size:0"), Hidden::UnlessReset);
        assert_eq!(hides_text("FONT-SIZE: 0px !important"), Hidden::UnlessReset);
        assert_eq!(hides_text("visibility:hidden"), Hidden::UnlessReset);
        assert_eq!(hides_text("color:red; display:none"), Hidden::Always);
        assert_eq!(hides_text("opacity:0"), Hidden::Always);
        assert_eq!(hides_text("font-size:0.8em"), Hidden::No);
        assert_eq!(hides_text("font-size:10px; opacity:0.5"), Hidden::No);
        assert_eq!(hides_text(""), Hidden::No);
        assert!(shows_text("font-size:16px") && shows_text("visibility: visible"));
        assert!(!shows_text("font-size:0") && !shows_text("color:red"));
    }

    #[test]
    fn trackers() {
        assert!(is_tracker_host("t.list-manage.com"));
        assert!(is_tracker_host("u123.ct.sendgrid.net"));
        assert!(is_tracker_host("mailtrack.io"));
        assert!(!is_tracker_host("notlist-manage.com"));
        assert!(!is_tracker_host("images.example.com"));

        assert!(is_pixel(Some("1"), Some("1"), None));
        assert!(is_pixel(Some("1px"), Some("0"), None));
        assert!(is_pixel(None, None, Some("width:1px;height:1px")));
        assert!(is_pixel(None, None, Some("display: none !important")));
        assert!(is_pixel(Some("600"), None, Some("visibility:hidden")));
        assert!(is_pixel(Some("0"), None, None));
        assert!(!is_pixel(Some("600"), Some("300"), None));
        assert!(!is_pixel(Some("1"), None, None), "a 1px-wide spacer of unknown height");
        assert!(!is_pixel(None, None, Some("max-width:100%; width: 40px")));
        assert!(!is_pixel(None, None, None));
    }

    #[test]
    fn skeleton_and_distance() {
        assert_eq!(skeleton("RNicrosoft.com"), "microsoft.com");
        assert_eq!(skeleton("\u{ff41}pple.com"), "apple.com");
        assert_eq!(edit_distance("abcd", "abdc"), 1);
        assert_eq!(edit_distance("kitten", "sitting"), 3);
        assert_eq!(edit_distance("", "abc"), 3);
    }
}

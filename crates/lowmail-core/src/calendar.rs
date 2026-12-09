//! Calendar invitations: iCalendar objects (RFC 5545) sent by e-mail (iMIP,
//! RFC 6047) with a scheduling method (iTIP, RFC 5546).
//!
//! A small parser of our own: content lines are unfolded, parameters read
//! with their quoting (and RFC 6868 caret escapes), text values unescaped.
//! Times with a `TZID` are converted with the `VTIMEZONE` the object carries
//! (RFC 5545 requires one for every `TZID` used), its `STANDARD`/`DAYLIGHT`
//! observances with their yearly `RRULE` or `RDATE`s. A `TZID` without one
//! is handed to the interface as written (its `utc` stays empty), which
//! converts IANA names with the browser's time zone data; times without a
//! zone are floating (the same wall-clock time everywhere).

use std::collections::HashMap;

use chrono::{Datelike, NaiveDate, NaiveDateTime, TimeDelta, Weekday};
use mail_parser::{MessageParser, PartKind};
use serde::{Deserialize, Serialize};

use crate::model::Address;

/// Larger calendar parts are not read.
const MAX_ICS: usize = 1024 * 1024;
/// Most content lines read from one object.
const MAX_LINES: usize = 20_000;
/// Most nested components (VCALENDAR > VEVENT > VALARM is 3).
const MAX_DEPTH: usize = 8;
/// Most attendees listed on a card.
const MAX_ATTENDEES: usize = 200;
/// Longest line written, in octets, before folding (RFC 5545 3.1).
const FOLD_AT: usize = 75;

// ---- content lines ---------------------------------------------------------

/// One property: `NAME;PARAM=value:VALUE`, the value still escaped.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Property {
    pub name: String,
    pub params: Vec<(String, String)>,
    pub value: String,
}

impl Property {
    pub fn param(&self, name: &str) -> Option<&str> {
        self.params.iter().find(|(n, _)| n.eq_ignore_ascii_case(name)).map(|(_, v)| v.as_str())
    }

    /// The property as a content line, unfolded.
    pub(crate) fn line(&self) -> String {
        let mut out = self.name.clone();
        for (name, value) in &self.params {
            out.push(';');
            out.push_str(name);
            out.push('=');
            out.push_str(&param_value(value));
        }
        out.push(':');
        out.push_str(&self.value);
        out
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Component {
    pub name: String,
    pub props: Vec<Property>,
    pub children: Vec<Component>,
}

impl Component {
    pub fn prop(&self, name: &str) -> Option<&Property> {
        self.props.iter().find(|p| p.name == name)
    }

    pub fn props_named<'a>(&'a self, name: &'a str) -> impl Iterator<Item = &'a Property> {
        self.props.iter().filter(move |p| p.name == name)
    }

    /// A text property, unescaped and trimmed; `None` when missing or empty.
    pub fn text(&self, name: &str) -> Option<String> {
        self.prop(name).map(|p| unescape(&p.value).trim().to_string()).filter(|s| !s.is_empty())
    }

    pub(crate) fn children_named<'a>(&'a self, name: &'a str) -> impl Iterator<Item = &'a Component> {
        self.children.iter().filter(move |c| c.name == name)
    }

    /// Writes the component back as content lines (folded, CRLF).
    pub(crate) fn write(&self, out: &mut String) {
        push_line(out, &format!("BEGIN:{}", self.name));
        for p in &self.props {
            push_line(out, &p.line());
        }
        for c in &self.children {
            c.write(out);
        }
        push_line(out, &format!("END:{}", self.name));
    }
}

/// Joins folded lines (a line starting with a space or tab continues the
/// previous one) and drops empty ones.
fn unfold(text: &str) -> Vec<String> {
    let mut lines: Vec<String> = Vec::new();
    for line in text.split('\n') {
        let line = line.strip_suffix('\r').unwrap_or(line);
        if let Some(rest) = line.strip_prefix([' ', '\t'])
            && let Some(last) = lines.last_mut()
        {
            last.push_str(rest);
            continue;
        }
        if !line.trim().is_empty() {
            if lines.len() >= MAX_LINES {
                break;
            }
            lines.push(line.to_string());
        }
    }
    lines
}

/// RFC 6868: `^n` newline, `^'` double quote, `^^` caret.
fn caret_decode(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut chars = s.chars().peekable();
    while let Some(c) = chars.next() {
        if c == '^' {
            match chars.peek() {
                Some('n') | Some('N') => {
                    chars.next();
                    out.push('\n');
                    continue;
                }
                Some('\'') => {
                    chars.next();
                    out.push('"');
                    continue;
                }
                Some('^') => {
                    chars.next();
                    out.push('^');
                    continue;
                }
                _ => {}
            }
        }
        out.push(c);
    }
    out
}

/// Parses one content line. Parameter values may be quoted (and then
/// contain `;`, `:` and `,`); several values of one parameter are kept
/// joined by commas.
fn parse_line(line: &str) -> Option<Property> {
    let bytes = line.as_bytes();
    let end = bytes.iter().position(|&b| b == b';' || b == b':')?;
    let name = line[..end].trim().to_ascii_uppercase();
    if name.is_empty() || !name.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-') {
        return None;
    }
    let mut params = Vec::new();
    let mut i = end;
    while bytes.get(i) == Some(&b';') {
        i += 1;
        let eq = i + line[i..].find(['=', ':', ';'])?;
        if bytes[eq] != b'=' {
            // A parameter without a value: skip it.
            i = eq;
            continue;
        }
        let pname = line[i..eq].trim().to_ascii_uppercase();
        i = eq + 1;
        let mut values: Vec<String> = Vec::new();
        loop {
            if bytes.get(i) == Some(&b'"') {
                let close = i + 1 + line[i + 1..].find('"')?;
                values.push(caret_decode(&line[i + 1..close]));
                i = close + 1;
            } else {
                let stop = line[i..].find([',', ';', ':']).map(|p| i + p).unwrap_or(line.len());
                values.push(caret_decode(&line[i..stop]));
                i = stop;
            }
            if bytes.get(i) == Some(&b',') {
                i += 1;
                continue;
            }
            break;
        }
        params.push((pname, values.join(",")));
    }
    if bytes.get(i) != Some(&b':') {
        return None;
    }
    Some(Property { name, params, value: line[i + 1..].to_string() })
}

/// Parses iCalendar text into its top-level components (normally one
/// VCALENDAR). Unclosed components are closed at the end; stray END lines
/// are ignored.
pub fn parse(text: &str) -> Vec<Component> {
    let mut roots = Vec::new();
    let mut stack: Vec<Component> = Vec::new();
    for line in unfold(text) {
        let Some(p) = parse_line(&line) else { continue };
        match p.name.as_str() {
            "BEGIN" => {
                if stack.len() >= MAX_DEPTH {
                    break;
                }
                stack.push(Component { name: p.value.trim().to_ascii_uppercase(), ..Default::default() });
            }
            "END" => {
                let name = p.value.trim().to_ascii_uppercase();
                if !stack.iter().any(|c| c.name == name) {
                    continue;
                }
                while let Some(c) = stack.pop() {
                    let done = c.name == name;
                    match stack.last_mut() {
                        Some(parent) => parent.children.push(c),
                        None => roots.push(c),
                    }
                    if done {
                        break;
                    }
                }
            }
            _ => {
                if let Some(c) = stack.last_mut() {
                    c.props.push(p);
                }
            }
        }
    }
    while let Some(c) = stack.pop() {
        match stack.last_mut() {
            Some(parent) => parent.children.push(c),
            None => roots.push(c),
        }
    }
    roots
}

/// TEXT values: `\\`, `\;`, `\,` and `\n` (RFC 5545 3.3.11).
pub fn unescape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut chars = s.chars();
    while let Some(c) = chars.next() {
        if c != '\\' {
            out.push(c);
            continue;
        }
        match chars.next() {
            Some('n') | Some('N') => out.push('\n'),
            Some(other) => out.push(other),
            None => out.push('\\'),
        }
    }
    out
}

pub fn escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for c in s.chars() {
        match c {
            '\\' => out.push_str("\\\\"),
            ';' => out.push_str("\\;"),
            ',' => out.push_str("\\,"),
            '\n' => out.push_str("\\n"),
            '\r' => {}
            c if c.is_control() => {}
            c => out.push(c),
        }
    }
    out
}

/// A parameter value, quoted when it has to be (no double quotes or
/// control characters inside: RFC 6868 caret escapes are not written).
fn param_value(v: &str) -> String {
    let clean: String = v.chars().filter(|c| *c != '"' && !c.is_control()).collect();
    if clean.contains([';', ':', ',']) { format!("\"{clean}\"") } else { clean }
}

/// Appends a content line folded at 75 octets (on character boundaries),
/// ending with CRLF.
pub(crate) fn push_line(out: &mut String, line: &str) {
    let mut width = 0;
    for c in line.chars() {
        let len = c.len_utf8();
        if width + len > FOLD_AT {
            out.push_str("\r\n ");
            width = 1;
        }
        out.push(c);
        width += len;
    }
    out.push_str("\r\n");
}

// ---- values ------------------------------------------------------------------

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum DateValue {
    Date(NaiveDate),
    /// Wall-clock time, with or without a TZID.
    Local(NaiveDateTime),
    Utc(NaiveDateTime),
}

pub(crate) fn parse_date_value(value: &str) -> Option<DateValue> {
    let v = value.trim();
    // A list (RDATE, EXDATE): the first one.
    let v = v.split(',').next().unwrap_or(v).trim();
    if v.len() == 8 {
        return NaiveDate::parse_from_str(v, "%Y%m%d").ok().map(DateValue::Date);
    }
    let (v, utc) = match v.strip_suffix(['Z', 'z']) {
        Some(rest) => (rest, true),
        None => (v, false),
    };
    let dt = NaiveDateTime::parse_from_str(v, "%Y%m%dT%H%M%S").or_else(|_| NaiveDateTime::parse_from_str(v, "%Y%m%dT%H%M")).ok()?;
    Some(if utc { DateValue::Utc(dt) } else { DateValue::Local(dt) })
}

/// `[+-]P[nW][nD][T[nH][nM][nS]]` (RFC 5545 3.3.6).
pub(crate) fn parse_duration(value: &str) -> Option<TimeDelta> {
    let v = value.trim();
    let (negative, v) = match v.as_bytes().first() {
        Some(b'-') => (true, &v[1..]),
        Some(b'+') => (false, &v[1..]),
        _ => (false, v),
    };
    let v = v.strip_prefix(['P', 'p'])?;
    let mut total: i64 = 0;
    let mut number = String::new();
    let mut in_time = false;
    let mut any = false;
    for c in v.chars() {
        match c.to_ascii_uppercase() {
            'T' => in_time = true,
            d if d.is_ascii_digit() => number.push(d),
            unit => {
                let n: i64 = number.parse().ok()?;
                number.clear();
                any = true;
                total += n.checked_mul(match (unit, in_time) {
                    ('W', false) => 7 * 86_400,
                    ('D', false) => 86_400,
                    ('H', true) => 3_600,
                    ('M', true) => 60,
                    ('S', true) => 1,
                    _ => return None,
                })?;
            }
        }
    }
    if !any || !number.is_empty() {
        return None;
    }
    TimeDelta::try_seconds(if negative { -total } else { total })
}

/// `+0100`, `-0330`, `+013045` in seconds east of UTC.
fn parse_offset(value: &str) -> Option<i32> {
    let v = value.trim();
    let sign = match v.as_bytes().first()? {
        b'+' => 1,
        b'-' => -1,
        _ => return None,
    };
    let digits = &v[1..];
    if !(digits.len() == 4 || digits.len() == 6) || !digits.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    let h: i32 = digits[0..2].parse().ok()?;
    let m: i32 = digits[2..4].parse().ok()?;
    let s: i32 = if digits.len() == 6 { digits[4..6].parse().ok()? } else { 0 };
    Some(sign * (h * 3600 + m * 60 + s))
}

pub(crate) fn weekday(code: &str) -> Option<Weekday> {
    Some(match code.to_ascii_uppercase().as_str() {
        "MO" => Weekday::Mon,
        "TU" => Weekday::Tue,
        "WE" => Weekday::Wed,
        "TH" => Weekday::Thu,
        "FR" => Weekday::Fri,
        "SA" => Weekday::Sat,
        "SU" => Weekday::Sun,
        _ => return None,
    })
}

/// `2SU`, `-1SU`, `SU` as (ordinal, weekday); 0 means every one.
pub(crate) fn parse_by_day(code: &str) -> Option<(i32, Weekday)> {
    let code = code.trim();
    let split = code.len().checked_sub(2)?;
    let wd = weekday(&code[split..])?;
    let n = if split == 0 { 0 } else { code[..split].trim_start_matches('+').parse().ok()? };
    Some((n, wd))
}

/// The `n`th `wd` of a month (negative: from the end).
pub(crate) fn nth_weekday(year: i32, month: u32, n: i32, wd: Weekday) -> Option<NaiveDate> {
    if n > 0 {
        let first = NaiveDate::from_ymd_opt(year, month, 1)?;
        let shift = (7 + wd.num_days_from_monday() as i64 - first.weekday().num_days_from_monday() as i64) % 7;
        let day = first + TimeDelta::days(shift + 7 * (n as i64 - 1));
        (day.month() == month).then_some(day)
    } else {
        let next = if month == 12 { NaiveDate::from_ymd_opt(year + 1, 1, 1)? } else { NaiveDate::from_ymd_opt(year, month + 1, 1)? };
        let last = next - TimeDelta::days(1);
        let shift = (7 + last.weekday().num_days_from_monday() as i64 - wd.num_days_from_monday() as i64) % 7;
        let day = last - TimeDelta::days(shift + 7 * (n.unsigned_abs() as i64 - 1));
        (day.month() == month).then_some(day)
    }
}

/// The parts of an RRULE (`FREQ=WEEKLY;BYDAY=MO,WE`), names upper-cased.
pub(crate) fn rule_parts(value: &str) -> Vec<(String, String)> {
    value
        .split(';')
        .filter_map(|kv| {
            let (k, v) = kv.split_once('=')?;
            Some((k.trim().to_ascii_uppercase(), v.trim().to_string()))
        })
        .collect()
}

// ---- time zones --------------------------------------------------------------

/// A STANDARD or DAYLIGHT observance of a VTIMEZONE.
#[derive(Debug, Clone)]
pub(crate) struct Observance {
    from: i32,
    to: i32,
    /// First onset, in local time before the change (TZOFFSETFROM).
    start: NaiveDateTime,
    rule: Option<YearlyRule>,
    rdates: Vec<NaiveDateTime>,
}

/// The yearly rules time zones use (`FREQ=YEARLY;BYMONTH=3;BYDAY=2SU`).
#[derive(Debug, Clone)]
struct YearlyRule {
    month: u32,
    by_day: Option<(i32, Weekday)>,
    month_days: Vec<u32>,
    /// UNTIL, in UTC.
    until: Option<NaiveDateTime>,
    last_year: Option<i32>,
}

impl Observance {
    fn from_component(c: &Component) -> Option<Observance> {
        let from = parse_offset(&c.prop("TZOFFSETFROM")?.value)?;
        let to = parse_offset(&c.prop("TZOFFSETTO")?.value)?;
        let start = match parse_date_value(&c.prop("DTSTART")?.value)? {
            DateValue::Local(dt) | DateValue::Utc(dt) => dt,
            DateValue::Date(d) => d.and_hms_opt(0, 0, 0)?,
        };
        let rule = c.prop("RRULE").and_then(|p| {
            let parts = rule_parts(&p.value);
            let get = |k: &str| parts.iter().find(|(n, _)| n == k).map(|(_, v)| v.as_str());
            if get("FREQ").is_some_and(|f| !f.eq_ignore_ascii_case("YEARLY")) {
                return None;
            }
            let month = get("BYMONTH").and_then(|m| m.split(',').next()?.trim().parse().ok()).unwrap_or(start.month());
            let until = get("UNTIL").and_then(parse_date_value).map(|v| match v {
                DateValue::Utc(dt) => dt,
                // A local UNTIL is read in the offset before the change.
                DateValue::Local(dt) => dt - TimeDelta::seconds(from as i64),
                DateValue::Date(d) => d.and_hms_opt(23, 59, 59).unwrap_or_default(),
            });
            let last_year = get("COUNT").and_then(|c| c.parse::<i32>().ok()).map(|c| start.year() + c.max(1) - 1);
            Some(YearlyRule {
                month,
                by_day: get("BYDAY").and_then(|d| parse_by_day(d.split(',').next()?)),
                month_days: get("BYMONTHDAY").map(|d| d.split(',').filter_map(|x| x.trim().parse().ok()).collect()).unwrap_or_default(),
                until,
                last_year,
            })
        });
        let rdates = c
            .props_named("RDATE")
            .flat_map(|p| p.value.split(',').map(str::to_string).collect::<Vec<_>>())
            .filter_map(|v| match parse_date_value(&v)? {
                DateValue::Local(dt) | DateValue::Utc(dt) => Some(dt),
                DateValue::Date(d) => Some(d.and_time(start.time())),
            })
            .collect();
        Some(Observance { from, to, start, rule, rdates })
    }

    /// The onset the rule gives in `year`, in local time.
    fn onset_in(&self, year: i32) -> Option<NaiveDateTime> {
        let rule = self.rule.as_ref()?;
        if year < self.start.year() || rule.last_year.is_some_and(|l| year > l) {
            return None;
        }
        let day = match rule.by_day {
            Some((n, wd)) if n != 0 => nth_weekday(year, rule.month, n, wd)?,
            Some((_, wd)) => {
                let mut days = rule.month_days.clone();
                days.sort_unstable();
                if days.is_empty() {
                    days = (1..=7).collect();
                }
                days.into_iter().filter_map(|d| NaiveDate::from_ymd_opt(year, rule.month, d)).find(|d| d.weekday() == wd)?
            }
            None => NaiveDate::from_ymd_opt(year, rule.month, rule.month_days.first().copied().unwrap_or(self.start.day()))?,
        };
        let onset = day.and_time(self.start.time());
        let onset_utc = onset - TimeDelta::seconds(self.from as i64);
        if rule.until.is_some_and(|u| onset_utc > u) {
            return None;
        }
        Some(onset)
    }

    /// The latest onset at or before `utc`, as a UTC time.
    fn last_onset(&self, utc: NaiveDateTime) -> Option<NaiveDateTime> {
        let mut candidates = vec![self.start];
        candidates.extend(self.rdates.iter().copied());
        for year in [utc.year() - 1, utc.year(), utc.year() + 1] {
            candidates.extend(self.onset_in(year));
        }
        candidates
            .into_iter()
            .filter(|local| *local >= self.start)
            .map(|local| local - TimeDelta::seconds(self.from as i64))
            .filter(|onset| *onset <= utc)
            .max()
    }
}

/// The VTIMEZONEs of one VCALENDAR, by TZID.
#[derive(Debug, Clone, Default)]
pub struct Zones(HashMap<String, Vec<Observance>>);

impl Zones {
    pub fn from_calendar(cal: &Component) -> Zones {
        let mut map = HashMap::new();
        for tz in cal.children_named("VTIMEZONE") {
            let Some(id) = tz.prop("TZID").map(|p| p.value.trim().to_string()) else { continue };
            let observances: Vec<Observance> = tz.children.iter().filter_map(Observance::from_component).collect();
            if !observances.is_empty() {
                map.insert(id, observances);
            }
        }
        Zones(map)
    }

    pub(crate) fn get(&self, tzid: &str) -> Option<&Vec<Observance>> {
        let id = tzid.trim();
        self.0.get(id).or_else(|| self.0.iter().find(|(k, _)| k.eq_ignore_ascii_case(id)).map(|(_, v)| v))
    }

    /// The offset (seconds east of UTC) of zone `tzid` at `utc`.
    fn offset_at(observances: &[Observance], utc: NaiveDateTime) -> i32 {
        let latest = observances.iter().filter_map(|o| o.last_onset(utc).map(|at| (at, o.to))).max_by_key(|(at, _)| *at);
        match latest {
            Some((_, offset)) => offset,
            // Before every onset: the offset the earliest one changes from.
            None => observances.iter().min_by_key(|o| o.start).map(|o| o.from).unwrap_or(0),
        }
    }

    /// The UTC time of the wall-clock time `local` in zone `tzid`. In a
    /// repeated hour the first one counts; a time skipped by a change is
    /// read with the offset before it (RFC 5545 3.3.5).
    pub(crate) fn to_utc(observances: &[Observance], local: NaiveDateTime) -> NaiveDateTime {
        let mut offsets: Vec<i32> = observances.iter().flat_map(|o| [o.to, o.from]).collect();
        offsets.sort_unstable_by(|a, b| b.cmp(a));
        offsets.dedup();
        for &off in &offsets {
            let utc = local - TimeDelta::seconds(off as i64);
            if Self::offset_at(observances, utc) == off {
                return utc;
            }
        }
        let first = offsets.first().copied().unwrap_or(0);
        local - TimeDelta::seconds(Self::offset_at(observances, local - TimeDelta::seconds(first as i64)) as i64)
    }
}

pub(crate) fn is_utc_name(tzid: &str) -> bool {
    matches!(tzid.trim().to_ascii_uppercase().as_str(), "UTC" | "GMT" | "Z" | "ETC/UTC" | "ETC/GMT" | "UNIVERSAL" | "ZULU")
}

/// A start or end time of an event.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct EventTime {
    /// Milliseconds since the epoch, when the zone is known; `None` for
    /// dates, floating times and zones the calendar does not describe.
    pub utc: Option<i64>,
    /// As written: `2026-12-10` for dates, `2026-12-10T10:00:00` for times
    /// (the wall-clock time in `tz`).
    pub local: String,
    /// The TZID (`UTC` for times in UTC); `None` for dates and floating times.
    pub tz: Option<String>,
    pub all_day: bool,
}

pub(crate) fn ms(dt: NaiveDateTime) -> i64 {
    dt.and_utc().timestamp_millis()
}

pub(crate) fn event_time(value: DateValue, tzid: Option<&str>, zones: &Zones) -> EventTime {
    match value {
        DateValue::Date(d) => EventTime { utc: None, local: d.format("%Y-%m-%d").to_string(), tz: None, all_day: true },
        DateValue::Utc(dt) => {
            EventTime { utc: Some(ms(dt)), local: dt.format("%Y-%m-%dT%H:%M:%S").to_string(), tz: Some("UTC".into()), all_day: false }
        }
        DateValue::Local(dt) => {
            let local = dt.format("%Y-%m-%dT%H:%M:%S").to_string();
            let Some(tzid) = tzid.map(str::trim).filter(|t| !t.is_empty()) else {
                return EventTime { utc: None, local, tz: None, all_day: false };
            };
            let utc = if is_utc_name(tzid) { Some(ms(dt)) } else { zones.get(tzid).map(|obs| ms(Zones::to_utc(obs, dt))) };
            EventTime { utc, local, tz: Some(tzid.to_string()), all_day: false }
        }
    }
}

pub(crate) fn add(value: DateValue, by: TimeDelta) -> DateValue {
    match value {
        DateValue::Date(d) => DateValue::Date(d + TimeDelta::days(by.num_days().max(1))),
        DateValue::Local(dt) => DateValue::Local(dt + by),
        DateValue::Utc(dt) => DateValue::Utc(dt + by),
    }
}

// ---- events ------------------------------------------------------------------

/// The iTIP method of a calendar object.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum Method {
    /// An invitation, or an update of one.
    Request,
    Cancel,
    /// An attendee's answer.
    Reply,
    /// An event to add to a calendar, nothing to answer (also `.ics` files
    /// without a method).
    Publish,
    /// Anything else (COUNTER, REFRESH, ADD, DECLINECOUNTER): shown, not answered.
    Other,
}

impl Method {
    fn parse(value: Option<&str>) -> Method {
        match value.map(|v| v.trim().to_ascii_uppercase()).as_deref() {
            Some("REQUEST") => Method::Request,
            Some("CANCEL") => Method::Cancel,
            Some("REPLY") => Method::Reply,
            Some("PUBLISH") | None | Some("") => Method::Publish,
            Some(_) => Method::Other,
        }
    }
}

/// An attendee's participation status (PARTSTAT).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum PartStat {
    NeedsAction,
    Accepted,
    Declined,
    Tentative,
    Delegated,
    Other,
}

impl PartStat {
    pub fn parse(value: Option<&str>) -> PartStat {
        match value.map(|v| v.trim().to_ascii_uppercase()).as_deref() {
            None | Some("NEEDS-ACTION") | Some("") => PartStat::NeedsAction,
            Some("ACCEPTED") => PartStat::Accepted,
            Some("DECLINED") => PartStat::Declined,
            Some("TENTATIVE") => PartStat::Tentative,
            Some("DELEGATED") => PartStat::Delegated,
            Some(_) => PartStat::Other,
        }
    }

    pub fn as_ical(self) -> &'static str {
        match self {
            PartStat::NeedsAction | PartStat::Other => "NEEDS-ACTION",
            PartStat::Accepted => "ACCEPTED",
            PartStat::Declined => "DECLINED",
            PartStat::Tentative => "TENTATIVE",
            PartStat::Delegated => "DELEGATED",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub enum Role {
    Chair,
    #[default]
    Required,
    Optional,
    NonParticipant,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Attendee {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    pub email: String,
    pub status: PartStat,
    pub role: Role,
    /// One of the user's addresses (filled in by the engine).
    pub me: bool,
}

/// A recurrence rule, for a readable summary (not expanded).
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Recurrence {
    /// `daily`, `weekly`, `monthly`, `yearly` (or another FREQ, lower-cased).
    pub freq: String,
    pub interval: u32,
    pub count: Option<u32>,
    /// The last day, `YYYY-MM-DD`.
    pub until: Option<String>,
    /// `MO`, `1MO`, `-1FR`...
    pub by_day: Vec<String>,
    pub by_month_day: Vec<i32>,
    pub by_month: Vec<u32>,
    /// The rule as written.
    pub rule: String,
}

pub(crate) fn recurrence(value: &str) -> Option<Recurrence> {
    let parts = rule_parts(value);
    let get = |k: &str| parts.iter().find(|(n, _)| n == k).map(|(_, v)| v.as_str());
    let freq = get("FREQ")?.to_ascii_lowercase();
    let list = |k: &str| {
        get(k).map(|v| v.split(',').map(|x| x.trim().to_string()).filter(|x| !x.is_empty()).collect::<Vec<_>>()).unwrap_or_default()
    };
    Some(Recurrence {
        freq,
        interval: get("INTERVAL").and_then(|i| i.parse().ok()).filter(|i| *i > 0).unwrap_or(1),
        count: get("COUNT").and_then(|c| c.parse().ok()),
        until: get("UNTIL").and_then(parse_date_value).map(|v| match v {
            DateValue::Date(d) => d.format("%Y-%m-%d").to_string(),
            DateValue::Local(dt) | DateValue::Utc(dt) => dt.format("%Y-%m-%d").to_string(),
        }),
        by_day: list("BYDAY").into_iter().map(|d| d.to_ascii_uppercase()).filter(|d| parse_by_day(d).is_some()).collect(),
        by_month_day: list("BYMONTHDAY").iter().filter_map(|d| d.parse().ok()).collect(),
        by_month: list("BYMONTH").iter().filter_map(|d| d.parse().ok()).collect(),
        rule: value.trim().to_string(),
    })
}

/// The e-mail address of a `mailto:` calendar address.
pub fn mailto(value: &str) -> Option<String> {
    let v = value.trim();
    let addr = if v.len() >= 7 && v[..7].eq_ignore_ascii_case("mailto:") { &v[7..] } else { v };
    let addr = addr.trim();
    (addr.contains('@') && !addr.contains(char::is_whitespace) && !addr.contains(':')).then(|| addr.to_string())
}

fn cn(p: &Property) -> Option<String> {
    p.param("CN").map(|n| n.trim().trim_matches('"').trim().to_string()).filter(|n| !n.is_empty())
}

/// The user's response to an invitation, as the card shows it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MyResponse {
    pub status: PartStat,
    /// When the user answered from LowMail, in milliseconds since the epoch.
    pub at: Option<i64>,
    /// False when the answer was to an earlier version (lower SEQUENCE).
    pub current: bool,
}

/// A calendar object found in a message, as the reading pane shows it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Invite {
    /// The MIME part with the calendar, to download it as an .ics file.
    pub part: String,
    pub method: Method,
    pub uid: String,
    pub sequence: u32,
    /// The occurrence this is about, for one occurrence of a series.
    pub recurrence_id: Option<EventTime>,
    pub summary: String,
    pub location: Option<String>,
    pub description: Option<String>,
    pub start: Option<EventTime>,
    pub end: Option<EventTime>,
    /// STATUS, lower-cased: `confirmed`, `tentative`, `cancelled`.
    pub status: Option<String>,
    pub organizer: Option<Address>,
    pub attendees: Vec<Attendee>,
    /// More attendees than the card lists.
    pub more_attendees: u32,
    pub recurrence: Option<Recurrence>,
    /// The user's answer (filled in by the engine).
    pub response: Option<MyResponse>,
    /// The user can answer: a REQUEST with an organizer who is not the user
    /// (filled in by the engine).
    pub can_respond: bool,
    /// The event is in one of the user's CalDAV calendars (filled in by the
    /// engine, `dav`).
    pub in_calendar: bool,
}

impl Invite {
    /// Key under which the user's answer is remembered.
    pub fn response_key(&self) -> String {
        format!("{}|{}", self.uid, self.recurrence_id.as_ref().map(|r| r.local.as_str()).unwrap_or(""))
    }
}

/// The event an object is about: the master (no RECURRENCE-ID), else the
/// first one.
pub fn main_event(cal: &Component) -> Option<&Component> {
    let mut events = cal.children_named("VEVENT");
    let first = events.next()?;
    if first.prop("RECURRENCE-ID").is_none() {
        return Some(first);
    }
    cal.children_named("VEVENT").find(|e| e.prop("RECURRENCE-ID").is_none()).or(Some(first))
}

pub(crate) fn time_of(event: &Component, name: &str, zones: &Zones) -> Option<(DateValue, EventTime)> {
    let p = event.prop(name)?;
    let mut value = parse_date_value(&p.value)?;
    if p.param("VALUE").is_some_and(|v| v.eq_ignore_ascii_case("DATE"))
        && let DateValue::Local(dt) | DateValue::Utc(dt) = value
    {
        value = DateValue::Date(dt.date());
    }
    Some((value, event_time(value, p.param("TZID"), zones)))
}

/// Reads the invitation in a VCALENDAR; `None` when it has no event.
pub fn invite_from(cal: &Component, part: &str) -> Option<Invite> {
    if cal.name != "VCALENDAR" {
        return None;
    }
    let event = main_event(cal)?;
    let zones = Zones::from_calendar(cal);
    let start = time_of(event, "DTSTART", &zones);
    let end = time_of(event, "DTEND", &zones).map(|(_, t)| t).or_else(|| {
        let start = start.as_ref()?;
        let tzid = event.prop("DTSTART").and_then(|p| p.param("TZID"));
        match event.prop("DURATION").and_then(|p| parse_duration(&p.value)) {
            Some(d) => Some(event_time(add(start.0, d), tzid, &zones)),
            // A date without an end lasts the day; a time, no time at all.
            None => matches!(start.0, DateValue::Date(_)).then(|| event_time(add(start.0, TimeDelta::days(1)), tzid, &zones)),
        }
    });
    let mut attendees = Vec::new();
    let mut more = 0u32;
    for p in event.props_named("ATTENDEE") {
        let Some(email) = mailto(&p.value) else { continue };
        if attendees.len() >= MAX_ATTENDEES {
            more += 1;
            continue;
        }
        let role = match p.param("ROLE").map(|r| r.trim().to_ascii_uppercase()).as_deref() {
            Some("CHAIR") => Role::Chair,
            Some("OPT-PARTICIPANT") => Role::Optional,
            Some("NON-PARTICIPANT") => Role::NonParticipant,
            _ => Role::Required,
        };
        attendees.push(Attendee { name: cn(p), email, status: PartStat::parse(p.param("PARTSTAT")), role, me: false });
    }
    let organizer = event.prop("ORGANIZER").and_then(|p| mailto(&p.value).map(|email| Address::new(cn(p), email)));
    Some(Invite {
        part: part.to_string(),
        method: Method::parse(cal.prop("METHOD").map(|p| p.value.as_str())),
        uid: event.text("UID").unwrap_or_default(),
        sequence: event.prop("SEQUENCE").and_then(|p| p.value.trim().parse().ok()).unwrap_or(0),
        recurrence_id: time_of(event, "RECURRENCE-ID", &zones).map(|(_, t)| t),
        summary: event.text("SUMMARY").unwrap_or_default(),
        location: event.text("LOCATION"),
        description: event.text("DESCRIPTION"),
        start: start.map(|(_, t)| t),
        end,
        status: event.text("STATUS").map(|s| s.to_ascii_lowercase()),
        organizer,
        attendees,
        more_attendees: more,
        recurrence: event.prop("RRULE").and_then(|p| recurrence(&p.value)),
        response: None,
        can_respond: false,
        in_calendar: false,
    })
}

fn is_calendar_part(part: &mail_parser::MessagePart<'_>) -> bool {
    let ct =
        part.content_type().map(|ct| format!("{}/{}", ct.ctype(), ct.subtype().unwrap_or("")).to_ascii_lowercase()).unwrap_or_default();
    if ct == "text/calendar" || ct == "application/ics" || ct == "text/x-vcalendar" {
        return true;
    }
    let name = part.attachment_name().unwrap_or("").to_ascii_lowercase();
    name.ends_with(".ics") && matches!(ct.as_str(), "" | "application/octet-stream" | "text/plain")
}

/// The text of a calendar part (any charset, UTF-8 by default).
pub fn part_text(part: &mail_parser::MessagePart<'_>) -> Option<String> {
    if part.decoded_len() > MAX_ICS {
        return None;
    }
    Some(match part.text() {
        Some(t) => t.into_owned(),
        None => String::from_utf8_lossy(&part.decoded()).into_owned(),
    })
}

/// The calendar objects of a message (not of messages attached to it), one
/// per event: an invitation sent both inline and as a file shows once.
pub fn invites_in(msg: &mail_parser::Message) -> Vec<Invite> {
    let mut out: Vec<Invite> = Vec::new();
    for part in msg.root().parts() {
        if matches!(part.kind(), PartKind::Multipart | PartKind::Message(_)) || !is_calendar_part(&part) {
            continue;
        }
        let Some(text) = part_text(&part) else { continue };
        for cal in parse(&text) {
            let Some(invite) = invite_from(&cal, &part.id().to_string()) else { continue };
            let duplicate = out.iter().any(|o| o.uid == invite.uid && o.recurrence_id == invite.recurrence_id && o.method == invite.method);
            if !duplicate {
                out.push(invite);
            }
        }
        if out.len() >= 5 {
            break;
        }
    }
    out
}

/// The VCALENDAR of part `part` of a raw message with the event `uid`.
pub fn calendar_in(raw: &[u8], part: &str, uid: &str) -> Option<Component> {
    let msg = MessageParser::new().parse(raw)?;
    let id: u32 = part.parse().ok()?;
    let p = msg.part(id)?;
    if !is_calendar_part(&p) {
        return None;
    }
    parse(&part_text(&p)?)
        .into_iter()
        .find(|c| c.name == "VCALENDAR" && main_event(c).and_then(|e| e.text("UID")).unwrap_or_default() == uid)
}

// ---- answering ---------------------------------------------------------------

/// The iTIP REPLY of attendee `me` to the main event of `cal`: METHOD:REPLY,
/// the same UID, SEQUENCE and RECURRENCE-ID, the organizer, the event's
/// times (with the time zones they use) and summary, and one ATTENDEE with
/// the answer. `now` is the DTSTAMP.
pub fn build_reply(cal: &Component, me: &Address, status: PartStat, comment: Option<&str>, now: NaiveDateTime) -> Option<String> {
    let event = main_event(cal)?;
    let uid = event.prop("UID")?;
    let organizer = event.prop("ORGANIZER")?;
    let mut out = String::new();
    push_line(&mut out, "BEGIN:VCALENDAR");
    push_line(&mut out, "PRODID:-//LowBloat//LowMail//EN");
    push_line(&mut out, "VERSION:2.0");
    push_line(&mut out, "CALSCALE:GREGORIAN");
    push_line(&mut out, "METHOD:REPLY");
    // Time zones the copied times refer to.
    let times = ["DTSTART", "DTEND", "RECURRENCE-ID"];
    let tzids: Vec<String> = times.iter().filter_map(|n| event.prop(n)?.param("TZID").map(|t| t.trim().to_string())).collect();
    for tz in cal.children_named("VTIMEZONE") {
        if tz.prop("TZID").is_some_and(|p| tzids.iter().any(|t| t == p.value.trim())) {
            tz.write(&mut out);
        }
    }
    push_line(&mut out, "BEGIN:VEVENT");
    push_line(&mut out, &uid.line());
    let sequence = event.prop("SEQUENCE").and_then(|p| p.value.trim().parse::<u32>().ok()).unwrap_or(0);
    push_line(&mut out, &format!("SEQUENCE:{sequence}"));
    for name in ["RECURRENCE-ID", "DTSTART", "DTEND", "DURATION", "SUMMARY"] {
        if let Some(p) = event.prop(name) {
            push_line(&mut out, &p.line());
        }
    }
    push_line(&mut out, &format!("DTSTAMP:{}", now.format("%Y%m%dT%H%M%SZ")));
    push_line(&mut out, &organizer.line());
    // The attendee as the organizer listed them, with the new answer.
    let listed = event.props_named("ATTENDEE").find(|p| mailto(&p.value).is_some_and(|e| e.eq_ignore_ascii_case(&me.email)));
    let mut params: Vec<(String, String)> = listed
        .map(|p| p.params.iter().filter(|(n, _)| matches!(n.as_str(), "CUTYPE" | "ROLE" | "CN")).cloned().collect())
        .unwrap_or_default();
    if !params.iter().any(|(n, _)| n == "CN")
        && let Some(name) = me.name.as_ref().filter(|n| !n.trim().is_empty())
    {
        params.push(("CN".into(), name.trim().to_string()));
    }
    params.push(("PARTSTAT".into(), status.as_ical().into()));
    let value = match listed {
        Some(p) => p.value.trim().to_string(),
        None => format!("mailto:{}", me.email),
    };
    push_line(&mut out, &Property { name: "ATTENDEE".into(), params, value }.line());
    if let Some(c) = comment.map(str::trim).filter(|c| !c.is_empty()) {
        push_line(&mut out, &format!("COMMENT:{}", escape(c)));
    }
    push_line(&mut out, "END:VEVENT");
    push_line(&mut out, "END:VCALENDAR");
    Some(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    const GOOGLE: &str = "BEGIN:VCALENDAR\r\n\
PRODID:-//Google Inc//Google Calendar 70.9054//EN\r\n\
VERSION:2.0\r\n\
CALSCALE:GREGORIAN\r\n\
METHOD:REQUEST\r\n\
BEGIN:VTIMEZONE\r\n\
TZID:America/New_York\r\n\
X-LIC-LOCATION:America/New_York\r\n\
BEGIN:DAYLIGHT\r\n\
TZOFFSETFROM:-0500\r\n\
TZOFFSETTO:-0400\r\n\
TZNAME:EDT\r\n\
DTSTART:19700308T020000\r\n\
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=2SU\r\n\
END:DAYLIGHT\r\n\
BEGIN:STANDARD\r\n\
TZOFFSETFROM:-0400\r\n\
TZOFFSETTO:-0500\r\n\
TZNAME:EST\r\n\
DTSTART:19701101T020000\r\n\
RRULE:FREQ=YEARLY;BYMONTH=11;BYDAY=1SU\r\n\
END:STANDARD\r\n\
END:VTIMEZONE\r\n\
BEGIN:VEVENT\r\n\
DTSTART;TZID=America/New_York:20260715T100000\r\n\
DTEND;TZID=America/New_York:20260715T113000\r\n\
DTSTAMP:20260701T120000Z\r\n\
ORGANIZER;CN=\"Souza, Ana\":mailto:ana@example.com\r\n\
UID:abc123@google.com\r\n\
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=ACCEPTED;CN=Ana:mailto:ana@example.com\r\n\
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=NEEDS-ACTION;RSVP=\r\n\x20TRUE;CN=Alice;X-NUM-GUESTS=0:\r\n\tmailto:alice@lowmail.test\r\n\
ATTENDEE;ROLE=OPT-PARTICIPANT;PARTSTAT=TENTATIVE:mailto:bob@example.com\r\n\
SEQUENCE:2\r\n\
SUMMARY:Planejamento\\, Q3\\; sala 2\r\n\
LOCATION:Sala 2\\, 3º andar\r\n\
DESCRIPTION:Pauta:\\n- metas\\n- prazos\r\n\
STATUS:CONFIRMED\r\n\
RRULE:FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,WE;UNTIL=20261231T235959Z\r\n\
BEGIN:VALARM\r\n\
ACTION:DISPLAY\r\n\
TRIGGER:-PT10M\r\n\
END:VALARM\r\n\
END:VEVENT\r\n\
END:VCALENDAR\r\n";

    fn first(text: &str) -> Invite {
        invite_from(&parse(text)[0], "2").expect("an event")
    }

    fn utc(s: &str) -> i64 {
        ms(NaiveDateTime::parse_from_str(s, "%Y-%m-%dT%H:%M:%S").unwrap())
    }

    #[test]
    fn content_lines() {
        let p = parse_line("ATTENDEE;CN=\"Doe, John\";ROLE=CHAIR;DELEGATED-TO=\"mailto:a@x\",\"mailto:b@x\":mailto:john@x").unwrap();
        assert_eq!(p.name, "ATTENDEE");
        assert_eq!(p.param("cn"), Some("Doe, John"));
        assert_eq!(p.param("ROLE"), Some("CHAIR"));
        assert_eq!(p.param("DELEGATED-TO"), Some("mailto:a@x,mailto:b@x"));
        assert_eq!(p.value, "mailto:john@x");
        // RFC 6868 caret escapes; a colon in the value.
        let p = parse_line("LOCATION;X-ADDR=\"Rua ^'A^', 10^nSão Paulo\":https://maps.example/x").unwrap();
        assert_eq!(p.param("X-ADDR"), Some("Rua \"A\", 10\nSão Paulo"));
        assert_eq!(p.value, "https://maps.example/x");
        assert!(parse_line("no colon here").is_none());
        assert!(parse_line("BAD NAME:x").is_none());
        assert_eq!(unescape("a\\, b\\; c\\nd\\\\e"), "a, b; c\nd\\e");
        assert_eq!(escape("a, b; c\nd\\e"), "a\\, b\\; c\\nd\\\\e");
    }

    #[test]
    fn folding_round_trip() {
        let long = format!("DESCRIPTION:{}", "ção ".repeat(40));
        let mut out = String::new();
        push_line(&mut out, &long);
        for line in out.split("\r\n").filter(|l| !l.is_empty()) {
            assert!(line.len() <= FOLD_AT, "{} octets", line.len());
        }
        assert_eq!(unfold(&out), vec![long]);
        // LF-only input and tab continuations.
        assert_eq!(unfold("SUMMARY:a\n\tb\n c\n\nX:y"), vec!["SUMMARY:abc", "X:y"]);
    }

    #[test]
    fn google_request() {
        let inv = first(GOOGLE);
        assert_eq!(inv.method, Method::Request);
        assert_eq!(inv.uid, "abc123@google.com");
        assert_eq!(inv.sequence, 2);
        assert_eq!(inv.summary, "Planejamento, Q3; sala 2");
        assert_eq!(inv.location.as_deref(), Some("Sala 2, 3º andar"));
        assert_eq!(inv.description.as_deref(), Some("Pauta:\n- metas\n- prazos"));
        assert_eq!(inv.status.as_deref(), Some("confirmed"));
        let org = inv.organizer.as_ref().unwrap();
        assert_eq!((org.name.as_deref(), org.email.as_str()), (Some("Souza, Ana"), "ana@example.com"));
        assert_eq!(inv.attendees.len(), 3);
        let alice = &inv.attendees[1];
        assert_eq!((alice.email.as_str(), alice.status, alice.role), ("alice@lowmail.test", PartStat::NeedsAction, Role::Required));
        assert_eq!(inv.attendees[2].role, Role::Optional);
        assert_eq!(inv.attendees[2].status, PartStat::Tentative);
        // 10:00 EDT is 14:00 UTC.
        let start = inv.start.unwrap();
        assert_eq!(start.utc, Some(utc("2026-07-15T14:00:00")));
        assert_eq!(start.local, "2026-07-15T10:00:00");
        assert_eq!(start.tz.as_deref(), Some("America/New_York"));
        assert_eq!(inv.end.unwrap().utc, Some(utc("2026-07-15T15:30:00")));
        let r = inv.recurrence.unwrap();
        assert_eq!((r.freq.as_str(), r.interval, r.until.as_deref()), ("weekly", 2, Some("2026-12-31")));
        assert_eq!(r.by_day, vec!["MO", "WE"]);
    }

    #[test]
    fn time_zone_rules() {
        let cal = &parse(GOOGLE)[0];
        let zones = Zones::from_calendar(cal);
        let ny = zones.get("America/New_York").unwrap();
        let at = |s: &str| NaiveDateTime::parse_from_str(s, "%Y-%m-%dT%H:%M:%S").unwrap();
        // Winter and summer.
        assert_eq!(Zones::offset_at(ny, at("2026-01-15T12:00:00")), -5 * 3600);
        assert_eq!(Zones::offset_at(ny, at("2026-07-15T12:00:00")), -4 * 3600);
        // 2026: DST from 8 March 07:00 UTC to 1 November 06:00 UTC.
        assert_eq!(Zones::offset_at(ny, at("2026-03-08T06:59:59")), -5 * 3600);
        assert_eq!(Zones::offset_at(ny, at("2026-03-08T07:00:00")), -4 * 3600);
        assert_eq!(Zones::offset_at(ny, at("2026-11-01T05:59:59")), -4 * 3600);
        assert_eq!(Zones::offset_at(ny, at("2026-11-01T06:00:00")), -5 * 3600);
        // The repeated hour: the first one; the skipped hour: the offset before it.
        assert_eq!(Zones::to_utc(ny, at("2026-11-01T01:30:00")), at("2026-11-01T05:30:00"));
        assert_eq!(Zones::to_utc(ny, at("2026-03-08T02:30:00")), at("2026-03-08T07:30:00"));
        // Last-Sunday rules (Europe) and a zone with one fixed offset.
        let eu = parse(
            "BEGIN:VCALENDAR\r\nBEGIN:VTIMEZONE\r\nTZID:W. Europe Standard Time\r\nBEGIN:STANDARD\r\nDTSTART:16010101T030000\r\nTZOFFSETFROM:+0200\r\nTZOFFSETTO:+0100\r\nRRULE:FREQ=YEARLY;INTERVAL=1;BYDAY=-1SU;BYMONTH=10\r\nEND:STANDARD\r\nBEGIN:DAYLIGHT\r\nDTSTART:16010101T020000\r\nTZOFFSETFROM:+0100\r\nTZOFFSETTO:+0200\r\nRRULE:FREQ=YEARLY;INTERVAL=1;BYDAY=-1SU;BYMONTH=3\r\nEND:DAYLIGHT\r\nEND:VTIMEZONE\r\nBEGIN:VTIMEZONE\r\nTZID:Brasilia\r\nBEGIN:STANDARD\r\nDTSTART:19700101T000000\r\nTZOFFSETFROM:-0300\r\nTZOFFSETTO:-0300\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\nEND:VCALENDAR\r\n",
        );
        let zones = Zones::from_calendar(&eu[0]);
        let cet = zones.get("W. Europe Standard Time").unwrap();
        // 2026: 29 March 01:00 UTC to 25 October 01:00 UTC.
        assert_eq!(Zones::offset_at(cet, at("2026-03-29T00:59:00")), 3600);
        assert_eq!(Zones::offset_at(cet, at("2026-03-29T01:00:00")), 7200);
        assert_eq!(Zones::offset_at(cet, at("2026-10-25T01:00:00")), 3600);
        assert_eq!(Zones::to_utc(cet, at("2026-06-01T09:00:00")), at("2026-06-01T07:00:00"));
        let br = zones.get("brasilia").unwrap();
        assert_eq!(Zones::to_utc(br, at("2026-06-01T09:00:00")), at("2026-06-01T12:00:00"));
        assert_eq!(nth_weekday(2026, 2, -1, Weekday::Sat), NaiveDate::from_ymd_opt(2026, 2, 28));
        assert_eq!(nth_weekday(2026, 2, 5, Weekday::Mon), None);
    }

    #[test]
    fn rdate_observances() {
        // Zones written as one observance per change, without RRULE.
        let text = "BEGIN:VCALENDAR\r\nBEGIN:VTIMEZONE\r\nTZID:Custom\r\nBEGIN:DAYLIGHT\r\nTZOFFSETFROM:+0000\r\nTZOFFSETTO:+0100\r\nDTSTART:20260329T010000\r\nRDATE:20270328T010000\r\nEND:DAYLIGHT\r\nBEGIN:STANDARD\r\nTZOFFSETFROM:+0100\r\nTZOFFSETTO:+0000\r\nDTSTART:20261025T020000\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\nEND:VCALENDAR\r\n";
        let zones = Zones::from_calendar(&parse(text)[0]);
        let z = zones.get("Custom").unwrap();
        let at = |s: &str| NaiveDateTime::parse_from_str(s, "%Y-%m-%dT%H:%M:%S").unwrap();
        assert_eq!(Zones::offset_at(z, at("2026-01-01T00:00:00")), 0);
        assert_eq!(Zones::offset_at(z, at("2026-07-01T00:00:00")), 3600);
        assert_eq!(Zones::offset_at(z, at("2026-12-01T00:00:00")), 0);
        assert_eq!(Zones::offset_at(z, at("2027-04-01T00:00:00")), 3600);
    }

    #[test]
    fn dates_durations_and_floating_times() {
        let all_day = first(
            "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:d1\r\nDTSTART;VALUE=DATE:20261224\r\nDTEND;VALUE=DATE:20261226\r\nSUMMARY:Recesso\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
        );
        assert_eq!(all_day.method, Method::Publish);
        let start = all_day.start.unwrap();
        assert!(start.all_day && start.utc.is_none());
        assert_eq!(start.local, "2026-12-24");
        assert_eq!(all_day.end.unwrap().local, "2026-12-26");
        // A date without an end lasts one day.
        let one = first("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:d2\r\nDTSTART;VALUE=DATE:20261224\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n");
        assert_eq!(one.end.unwrap().local, "2026-12-25");
        // UTC with a duration.
        let dur = first(
            "BEGIN:VCALENDAR\r\nMETHOD:CANCEL\r\nBEGIN:VEVENT\r\nUID:d3\r\nDTSTART:20261201T130000Z\r\nDURATION:PT1H30M\r\nSTATUS:CANCELLED\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
        );
        assert_eq!(dur.method, Method::Cancel);
        assert_eq!(dur.start.as_ref().unwrap().tz.as_deref(), Some("UTC"));
        assert_eq!(dur.end.unwrap().utc, Some(utc("2026-12-01T14:30:00")));
        // Floating time; a TZID without VTIMEZONE is left to the interface.
        let floating = first(
            "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:d4\r\nDTSTART:20261201T090000\r\nDTSTART;TZID=Europe/Lisbon:20261201T090000\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
        );
        assert_eq!(floating.start, Some(EventTime { utc: None, local: "2026-12-01T09:00:00".into(), tz: None, all_day: false }));
        let lisbon = first(
            "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:d5\r\nDTSTART;TZID=Europe/Lisbon:20261201T090000\r\nDURATION:P1D\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
        );
        let s = lisbon.start.unwrap();
        assert_eq!((s.utc, s.tz.as_deref()), (None, Some("Europe/Lisbon")));
        assert_eq!(lisbon.end.unwrap().local, "2026-12-02T09:00:00");
        let gmt = first("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:d6\r\nDTSTART;TZID=GMT:20261201T090000\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n");
        assert_eq!(gmt.start.unwrap().utc, Some(utc("2026-12-01T09:00:00")));
        assert_eq!(parse_duration("P1W"), TimeDelta::try_seconds(7 * 86_400));
        assert_eq!(parse_duration("-PT15M"), TimeDelta::try_seconds(-900));
        assert_eq!(parse_duration("P1DT2H"), TimeDelta::try_seconds(86_400 + 7_200));
        assert_eq!(parse_duration("PT"), None);
        assert_eq!(parse_duration("P1H"), None);
        assert_eq!(parse_offset("+0530"), Some(19_800));
        assert_eq!(parse_offset("-033015"), Some(-(3 * 3600 + 30 * 60 + 15)));
        assert_eq!(parse_offset("0530"), None);
    }

    #[test]
    fn occurrences_and_broken_input() {
        // An exception before its master: the master is the card.
        let text = "BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:s1\r\nRECURRENCE-ID:20261208T130000Z\r\nDTSTART:20261208T150000Z\r\nSUMMARY:Moved\r\nEND:VEVENT\r\nBEGIN:VEVENT\r\nUID:s1\r\nDTSTART:20261201T130000Z\r\nRRULE:FREQ=DAILY;COUNT=10\r\nSUMMARY:Daily\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n";
        let inv = first(text);
        assert_eq!(inv.summary, "Daily");
        assert_eq!(inv.recurrence.as_ref().unwrap().count, Some(10));
        assert!(inv.recurrence_id.is_none());
        // A single occurrence.
        let one = first(
            "BEGIN:VCALENDAR\r\nMETHOD:CANCEL\r\nBEGIN:VEVENT\r\nUID:s1\r\nRECURRENCE-ID:20261208T130000Z\r\nDTSTART:20261208T130000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
        );
        assert_eq!(one.recurrence_id.as_ref().unwrap().utc, Some(utc("2026-12-08T13:00:00")));
        assert_ne!(one.response_key(), inv.response_key());
        // Unclosed components, stray ENDs, garbage: no panic.
        assert!(parse("END:VEVENT\r\nBEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:x\r\n").first().is_some_and(|c| c.children.len() == 1));
        assert!(invite_from(&parse("BEGIN:VCALENDAR\r\nBEGIN:VTODO\r\nUID:t\r\nEND:VTODO\r\nEND:VCALENDAR")[0], "1").is_none());
        for junk in
            ["", ":", ";;;:", "BEGIN:", "DTSTART;TZID=\"unterminated:x", "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nDTSTART:2026\r\nEND:VEVENT"]
        {
            for c in parse(junk) {
                let _ = invite_from(&c, "1");
            }
        }
        let deep = "BEGIN:X\r\n".repeat(100);
        assert!(parse(&deep).len() <= 1);
    }

    #[test]
    fn reply() {
        let cal = &parse(GOOGLE)[0];
        let me = Address::new(Some("Alice Lowmail".into()), "Alice@LowMail.test");
        let now = NaiveDateTime::parse_from_str("2026-07-02T08:00:00", "%Y-%m-%dT%H:%M:%S").unwrap();
        let ics = build_reply(cal, &me, PartStat::Accepted, Some("Vou sim, até lá;\nAlice"), now).unwrap();
        for line in ics.split("\r\n").filter(|l| !l.is_empty()) {
            assert!(line.len() <= FOLD_AT, "{line}");
        }
        let back = &parse(&ics)[0];
        assert_eq!(back.prop("METHOD").unwrap().value, "REPLY");
        let event = main_event(back).unwrap();
        assert_eq!(event.text("UID").as_deref(), Some("abc123@google.com"));
        assert_eq!(event.prop("SEQUENCE").unwrap().value, "2");
        assert_eq!(event.prop("DTSTAMP").unwrap().value, "20260702T080000Z");
        assert_eq!(event.text("COMMENT").as_deref(), Some("Vou sim, até lá;\nAlice"));
        assert_eq!(mailto(&event.prop("ORGANIZER").unwrap().value).as_deref(), Some("ana@example.com"));
        let attendees: Vec<&Property> = event.props_named("ATTENDEE").collect();
        assert_eq!(attendees.len(), 1);
        assert_eq!(attendees[0].param("PARTSTAT"), Some("ACCEPTED"));
        assert_eq!(attendees[0].param("CN"), Some("Alice"));
        assert_eq!(attendees[0].value, "mailto:alice@lowmail.test", "the address the organizer invited");
        // The time zone the times use comes along, so the times still read.
        assert_eq!(back.children_named("VTIMEZONE").count(), 1);
        let again = invite_from(back, "1").unwrap();
        assert_eq!(again.method, Method::Reply);
        assert_eq!(again.start.unwrap().utc, Some(utc("2026-07-15T14:00:00")));
        assert_eq!(again.attendees[0].status, PartStat::Accepted);

        // Someone the invitation reached through a list: CN from the identity.
        let other = Address::new(Some("Zé, da Silva".into()), "ze@example.org");
        let ics = build_reply(cal, &other, PartStat::Declined, None, now).unwrap();
        let back = &parse(&ics)[0];
        let event = main_event(back).unwrap();
        let attendee = event.prop("ATTENDEE").unwrap();
        assert_eq!((attendee.param("CN"), attendee.value.as_str()), (Some("Zé, da Silva"), "mailto:ze@example.org"));
        assert!(event.prop("COMMENT").is_none());
        // No organizer: nobody to answer.
        let lone = &parse("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:x\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")[0];
        assert!(build_reply(lone, &me, PartStat::Accepted, None, now).is_none());
    }

    #[test]
    fn invites_in_messages() {
        let ics = GOOGLE.replace("\r\n", "\n");
        let raw = format!(
            "From: Ana <ana@example.com>\r\nTo: alice@lowmail.test\r\nSubject: Convite\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"m\"\r\n\r\n--m\r\nContent-Type: multipart/alternative; boundary=\"a\"\r\n\r\n--a\r\nContent-Type: text/plain\r\n\r\nConvite\r\n--a\r\nContent-Type: text/calendar; charset=UTF-8; method=REQUEST\r\n\r\n{ics}\r\n--a--\r\n--m\r\nContent-Type: application/ics; name=\"invite.ics\"\r\nContent-Disposition: attachment; filename=\"invite.ics\"\r\nContent-Transfer-Encoding: base64\r\n\r\n{}\r\n--m\r\nContent-Type: message/rfc822\r\n\r\nFrom: x@y\r\nSubject: old\r\nContent-Type: text/calendar\r\n\r\nBEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:nested\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n--m--\r\n",
            base64::Engine::encode(&base64::engine::general_purpose::STANDARD, GOOGLE)
        );
        let msg = MessageParser::new().parse(raw.as_bytes()).unwrap();
        let invites = invites_in(&msg);
        assert_eq!(invites.len(), 1, "the same event once, nested messages left out");
        let inv = &invites[0];
        assert_eq!(inv.uid, "abc123@google.com");
        let cal = calendar_in(raw.as_bytes(), &inv.part, &inv.uid).unwrap();
        assert_eq!(main_event(&cal).unwrap().text("SUMMARY").as_deref(), Some("Planejamento, Q3; sala 2"));
        assert!(calendar_in(raw.as_bytes(), &inv.part, "other").is_none());
        assert!(calendar_in(raw.as_bytes(), "1", &inv.uid).is_none());
        let (_, ct, bytes) = crate::mime::extract_part(raw.as_bytes(), &inv.part).unwrap();
        assert_eq!(ct, "text/calendar");
        assert!(String::from_utf8_lossy(&bytes).contains("UID:abc123@google.com"));
    }
}

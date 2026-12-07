//! Calendar objects of a CalDAV calendar: their occurrences in a range
//! (RRULE expanded, with EXDATE, RDATE and changed occurrences), the bounds
//! kept in the store, and the edits LowMail writes back (new and changed
//! events, invitations answered, cancellations).
//!
//! Recurrence rules: FREQ DAILY, WEEKLY, MONTHLY and YEARLY with INTERVAL,
//! COUNT, UNTIL, BYDAY (with ordinals in months and years), BYMONTHDAY and
//! BYMONTH. BYSETPOS, BYWEEKNO, BYYEARDAY and the sub-daily frequencies are
//! not expanded (the first occurrence still shows).

use std::collections::HashSet;

use chrono::{DateTime, Datelike, Duration, NaiveDate, NaiveDateTime, Utc, Weekday};
use serde::{Deserialize, Serialize};

use crate::calendar::{self, Component, DateValue, EventTime, PartStat, Property, Zones};
use crate::error::{Error, Result};
use crate::model::Address;

/// Margin for times whose zone the engine cannot resolve (the interface
/// does, with Intl): the widest offsets in use.
pub const ZONE_MARGIN_MS: i64 = 14 * 3600 * 1000;
/// "Never ends", for the store's bounds.
pub const FAR: i64 = i64::MAX / 4;
/// Occurrences returned by one query.
const MAX_OCCURRENCES: usize = 5000;
/// Periods a rule is followed for (a daily rule for 130 years).
const MAX_PERIODS: i64 = 50_000;
const DAY_MS: i64 = 86_400_000;

/// One occurrence, as the Agenda shows it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Occurrence {
    /// The calendar (filled in by the caller).
    pub calendar: String,
    /// The calendar object (filled in by the caller).
    pub href: String,
    pub uid: String,
    /// The occurrence of a series: its original start as written.
    pub recurrence_id: Option<String>,
    pub summary: String,
    pub location: Option<String>,
    pub description: Option<String>,
    pub start: EventTime,
    pub end: EventTime,
    pub all_day: bool,
    /// Part of a series (edited as a whole: only its title, place and notes).
    pub recurring: bool,
    /// STATUS, lower-cased.
    pub status: Option<String>,
    pub organizer: Option<Address>,
    pub attendees: u32,
}

/// The VCALENDAR of an object.
fn root(data: &str) -> Option<Component> {
    calendar::parse(data).into_iter().find(|c| c.name == "VCALENDAR")
}

fn events(cal: &Component) -> impl Iterator<Item = &Component> {
    cal.children.iter().filter(|c| c.name == "VEVENT")
}

/// A start or end as written, with its zone.
#[derive(Debug, Clone, Copy)]
struct Time<'a> {
    value: DateValue,
    tzid: Option<&'a str>,
}

impl Time<'_> {
    fn wall(&self) -> NaiveDateTime {
        match self.value {
            DateValue::Date(d) => d.and_hms_opt(0, 0, 0).unwrap_or_default(),
            DateValue::Local(dt) | DateValue::Utc(dt) => dt,
        }
    }

    fn with_wall(&self, wall: NaiveDateTime) -> DateValue {
        match self.value {
            DateValue::Date(_) => DateValue::Date(wall.date()),
            DateValue::Local(_) => DateValue::Local(wall),
            DateValue::Utc(_) => DateValue::Utc(wall),
        }
    }
}

fn time_prop<'a>(event: &'a Component, name: &str) -> Option<Time<'a>> {
    let p = event.prop(name)?;
    let mut value = calendar::parse_date_value(&p.value)?;
    if p.param("VALUE").is_some_and(|v| v.eq_ignore_ascii_case("DATE"))
        && let DateValue::Local(dt) | DateValue::Utc(dt) = value
    {
        value = DateValue::Date(dt.date());
    }
    Some(Time { value, tzid: p.param("TZID") })
}

/// Milliseconds of a time and how unsure they are (a day's zones for
/// dates, floating times and zones without a VTIMEZONE).
fn approx_ms(value: DateValue, tzid: Option<&str>, zones: &Zones) -> (i64, i64) {
    let t = calendar::event_time(value, tzid, zones);
    match t.utc {
        Some(ms) => (ms, 0),
        None => {
            let wall = match value {
                DateValue::Date(d) => d.and_hms_opt(0, 0, 0).unwrap_or_default(),
                DateValue::Local(dt) | DateValue::Utc(dt) => dt,
            };
            (calendar::ms(wall), ZONE_MARGIN_MS)
        }
    }
}

/// How an occurrence is recognised (EXDATE, RECURRENCE-ID): its instant
/// when known, else its wall-clock time.
fn key(value: DateValue, tzid: Option<&str>, zones: &Zones) -> i64 {
    approx_ms(value, tzid, zones).0
}

/// The length of an event: DTEND - DTSTART, DURATION, or a day for dates.
fn length(event: &Component, start: &Time<'_>) -> Duration {
    if let Some(end) = time_prop(event, "DTEND") {
        let d = end.wall() - start.wall();
        if d >= Duration::zero() {
            return d;
        }
    }
    if let Some(d) = event.prop("DURATION").and_then(|p| calendar::parse_duration(&p.value)) {
        return d.max(Duration::zero());
    }
    match start.value {
        DateValue::Date(_) => Duration::days(1),
        _ => Duration::zero(),
    }
}

#[derive(Debug, Clone, Default)]
struct Rule {
    freq: String,
    interval: i64,
    count: Option<i64>,
    until: Option<DateValue>,
    by_day: Vec<(i32, Weekday)>,
    by_month_day: Vec<i32>,
    by_month: Vec<u32>,
}

fn rule_of(event: &Component) -> Option<Rule> {
    let p = event.prop("RRULE")?;
    let parts = calendar::rule_parts(&p.value);
    let get = |k: &str| parts.iter().find(|(n, _)| n == k).map(|(_, v)| v.as_str());
    let list = |k: &str| {
        get(k).map(|v| v.split(',').map(|x| x.trim().to_string()).filter(|x| !x.is_empty()).collect::<Vec<_>>()).unwrap_or_default()
    };
    Some(Rule {
        freq: get("FREQ")?.to_ascii_uppercase(),
        interval: get("INTERVAL").and_then(|i| i.parse().ok()).filter(|i: &i64| *i > 0).unwrap_or(1),
        count: get("COUNT").and_then(|c| c.parse().ok()).filter(|c: &i64| *c > 0),
        until: get("UNTIL").and_then(calendar::parse_date_value),
        by_day: list("BYDAY").iter().filter_map(|d| calendar::parse_by_day(d)).collect(),
        by_month_day: list("BYMONTHDAY").iter().filter_map(|d| d.parse().ok()).filter(|d: &i32| *d != 0 && d.abs() <= 31).collect(),
        by_month: list("BYMONTH").iter().filter_map(|d| d.parse().ok()).filter(|m: &u32| (1..=12).contains(m)).collect(),
    })
}

fn days_in_month(year: i32, month: u32) -> u32 {
    let next = if month == 12 { NaiveDate::from_ymd_opt(year + 1, 1, 1) } else { NaiveDate::from_ymd_opt(year, month + 1, 1) };
    next.and_then(|n| n.pred_opt()).map(|d| d.day()).unwrap_or(28)
}

fn month_day(year: i32, month: u32, day: i32) -> Option<NaiveDate> {
    let last = days_in_month(year, month) as i32;
    let d = if day < 0 { last + 1 + day } else { day };
    if d < 1 || d > last {
        return None;
    }
    NaiveDate::from_ymd_opt(year, month, d as u32)
}

/// The days of one month the rule picks.
fn month_days(rule: &Rule, year: i32, month: u32, start: NaiveDate) -> Vec<NaiveDate> {
    let mut days: Vec<NaiveDate> = Vec::new();
    if !rule.by_month_day.is_empty() {
        days.extend(rule.by_month_day.iter().filter_map(|d| month_day(year, month, *d)));
        if !rule.by_day.is_empty() {
            days.retain(|d| rule.by_day.iter().any(|(_, wd)| d.weekday() == *wd));
        }
    } else if !rule.by_day.is_empty() {
        for (n, wd) in &rule.by_day {
            if *n != 0 {
                days.extend(calendar::nth_weekday(year, month, *n, *wd));
            } else {
                let mut d = 1;
                while let Some(date) = NaiveDate::from_ymd_opt(year, month, d) {
                    if date.weekday() == *wd {
                        days.push(date);
                    }
                    d += 1;
                }
            }
        }
    } else {
        days.extend(month_day(year, month, start.day() as i32));
    }
    days
}

/// The candidate starts of period `k` (wall-clock), in order.
fn period(rule: &Rule, start: NaiveDateTime, k: i64) -> Vec<NaiveDateTime> {
    let time = start.time();
    let d0 = start.date();
    let mut days: Vec<NaiveDate> = match rule.freq.as_str() {
        "DAILY" => {
            let day = d0 + Duration::days(k * rule.interval);
            let ok = rule.by_day.is_empty() || rule.by_day.iter().any(|(_, wd)| *wd == day.weekday());
            let ok = ok
                && (rule.by_month_day.is_empty() || rule.by_month_day.iter().any(|d| month_day(day.year(), day.month(), *d) == Some(day)));
            if ok { vec![day] } else { Vec::new() }
        }
        "WEEKLY" => {
            let monday = d0 - Duration::days(d0.weekday().num_days_from_monday() as i64) + Duration::weeks(k * rule.interval);
            let weekdays: Vec<Weekday> =
                if rule.by_day.is_empty() { vec![d0.weekday()] } else { rule.by_day.iter().map(|(_, wd)| *wd).collect() };
            weekdays.iter().map(|wd| monday + Duration::days(wd.num_days_from_monday() as i64)).collect()
        }
        "MONTHLY" => {
            let months = d0.year() as i64 * 12 + d0.month0() as i64 + k * rule.interval;
            let (year, month) = ((months.div_euclid(12)) as i32, (months.rem_euclid(12) + 1) as u32);
            month_days(rule, year, month, d0)
        }
        "YEARLY" => {
            let year = d0.year() + (k * rule.interval) as i32;
            let months: Vec<u32> = if rule.by_month.is_empty() { vec![d0.month()] } else { rule.by_month.clone() };
            months.iter().flat_map(|m| month_days(rule, year, *m, d0)).collect()
        }
        _ => Vec::new(),
    };
    if !rule.by_month.is_empty() && rule.freq != "YEARLY" {
        days.retain(|d| rule.by_month.contains(&d.month()));
    }
    days.sort();
    days.dedup();
    days.into_iter().map(|d| d.and_time(time)).collect()
}

/// The first period worth following for occurrences from `from` (wall
/// clock), for rules without COUNT (which must be counted from the start).
fn first_period(rule: &Rule, start: NaiveDateTime, from: NaiveDateTime) -> i64 {
    if rule.count.is_some() || from <= start {
        return 0;
    }
    let days = (from - start).num_days();
    let k = match rule.freq.as_str() {
        "DAILY" => days / rule.interval,
        "WEEKLY" => days / (7 * rule.interval),
        "MONTHLY" => days / (31 * rule.interval),
        "YEARLY" => days / (366 * rule.interval),
        _ => 0,
    };
    (k - 1).max(0)
}

/// Starts of a recurring master (wall clock in its own zone) up to `to`.
fn expand(
    event: &Component,
    start: &Time<'_>,
    rule: &Rule,
    zones: &Zones,
    from_wall: NaiveDateTime,
    to_wall: NaiveDateTime,
) -> Vec<NaiveDateTime> {
    let wall0 = start.wall();
    let until_key = rule.until.as_ref().map(|v| match v {
        // A date UNTIL includes that whole day.
        DateValue::Date(d) => (calendar::ms(d.and_hms_opt(23, 59, 59).unwrap_or_default()), true),
        DateValue::Utc(dt) => (calendar::ms(*dt), false),
        DateValue::Local(dt) => (calendar::ms(*dt), true),
    });
    let mut out = Vec::new();
    let mut produced = 0i64;
    let mut k = first_period(rule, wall0, from_wall);
    let mut periods = 0;
    'outer: while periods < MAX_PERIODS {
        periods += 1;
        let candidates = period(rule, wall0, k);
        k += 1;
        let mut past_end = false;
        for c in candidates {
            if c < wall0 {
                continue;
            }
            if let Some((until, wall)) = until_key {
                let at = if wall { calendar::ms(c) } else { key(start.with_wall(c), start.tzid, zones) };
                if at > until {
                    break 'outer;
                }
            }
            if rule.count.is_some_and(|n| produced >= n) {
                break 'outer;
            }
            produced += 1;
            if c > to_wall {
                past_end = true;
                break;
            }
            out.push(c);
        }
        if past_end {
            break;
        }
        // Monthly and yearly rules may skip periods (31st, 29 Feb); stop
        // once a whole period lies past the end.
        if !matches!(rule.freq.as_str(), "DAILY" | "WEEKLY" | "MONTHLY" | "YEARLY") {
            break;
        }
        let period_start = match rule.freq.as_str() {
            "DAILY" => wall0 + Duration::days((k - 1) * rule.interval),
            "WEEKLY" => wall0 + Duration::weeks((k - 1) * rule.interval) - Duration::days(7),
            "MONTHLY" => wall0 + Duration::days((k - 1) * rule.interval * 28 - 31),
            _ => wall0 + Duration::days((k - 1) * rule.interval * 365 - 366),
        };
        if period_start > to_wall {
            break;
        }
    }
    // RDATEs add starts of their own.
    for p in event.props_named("RDATE") {
        for v in p.value.split(',') {
            if let Some(value) = calendar::parse_date_value(v) {
                let w = match value {
                    DateValue::Date(d) => d.and_time(wall0.time()),
                    DateValue::Local(dt) | DateValue::Utc(dt) => dt,
                };
                if w <= to_wall && !out.contains(&w) {
                    out.push(w);
                }
            }
        }
    }
    out.sort();
    out
}

fn exdates(event: &Component, zones: &Zones) -> HashSet<i64> {
    let mut out = HashSet::new();
    for p in event.props_named("EXDATE") {
        let date = p.param("VALUE").is_some_and(|v| v.eq_ignore_ascii_case("DATE"));
        for v in p.value.split(',') {
            if let Some(mut value) = calendar::parse_date_value(v) {
                if date && let DateValue::Local(dt) | DateValue::Utc(dt) = value {
                    value = DateValue::Date(dt.date());
                }
                out.insert(key(value, p.param("TZID"), zones));
            }
        }
    }
    out
}

fn organizer(event: &Component) -> Option<Address> {
    let p = event.prop("ORGANIZER")?;
    let email = calendar::mailto(&p.value)?;
    let name = p.param("CN").map(|n| n.trim().trim_matches('"').trim().to_string()).filter(|n| !n.is_empty());
    Some(Address::new(name, email))
}

fn occurrence(event: &Component, start: DateValue, tzid: Option<&str>, len: Duration, zones: &Zones, recurring: bool) -> Occurrence {
    let end = match start {
        DateValue::Date(d) => DateValue::Date(d + Duration::days(len.num_days().max(1))),
        DateValue::Local(dt) => DateValue::Local(dt + len),
        DateValue::Utc(dt) => DateValue::Utc(dt + len),
    };
    let rid = time_prop(event, "RECURRENCE-ID").map(|t| calendar::event_time(t.value, t.tzid, zones).local);
    Occurrence {
        calendar: String::new(),
        href: String::new(),
        uid: event.text("UID").unwrap_or_default(),
        recurrence_id: rid.or_else(|| recurring.then(|| calendar::event_time(start, tzid, zones).local)),
        summary: event.text("SUMMARY").unwrap_or_default(),
        location: event.text("LOCATION"),
        description: event.text("DESCRIPTION"),
        start: calendar::event_time(start, tzid, zones),
        end: calendar::event_time(end, tzid, zones),
        all_day: matches!(start, DateValue::Date(_)),
        recurring,
        status: event.text("STATUS").map(|s| s.to_ascii_lowercase()),
        organizer: organizer(event),
        attendees: event.props_named("ATTENDEE").count() as u32,
    }
}

/// Whether the occurrence `[start, start + len)` may overlap `from..to`.
fn overlaps(start: DateValue, tzid: Option<&str>, len: Duration, zones: &Zones, from: i64, to: i64) -> bool {
    let (s, margin) = approx_ms(start, tzid, zones);
    let e = s + len.num_milliseconds().max(1);
    s - margin < to && e + margin > from
}

/// The occurrences of one calendar object between `from` and `to`
/// (milliseconds); cancelled occurrences are left out.
pub fn occurrences(data: &str, from: i64, to: i64) -> Vec<Occurrence> {
    let Some(cal) = root(data) else { return Vec::new() };
    let zones = Zones::from_calendar(&cal);
    let mut out = Vec::new();
    let overrides: Vec<&Component> = events(&cal).filter(|e| e.prop("RECURRENCE-ID").is_some()).collect();
    let master = events(&cal).find(|e| e.prop("RECURRENCE-ID").is_none());
    let mut replaced: HashSet<i64> = HashSet::new();
    for o in &overrides {
        if let Some(rid) = time_prop(o, "RECURRENCE-ID") {
            replaced.insert(key(rid.value, rid.tzid, &zones));
        }
    }
    if let Some(master) = master
        && let Some(start) = time_prop(master, "DTSTART")
    {
        let len = length(master, &start);
        match rule_of(master) {
            Some(rule) => {
                let margin = Duration::milliseconds(ZONE_MARGIN_MS + len.num_milliseconds().max(0));
                let to_wall = DateTime::<Utc>::from_timestamp_millis(to).map(|d| d.naive_utc()).unwrap_or(NaiveDateTime::MAX) + margin;
                let from_wall = DateTime::<Utc>::from_timestamp_millis(from).map(|d| d.naive_utc()).unwrap_or(NaiveDateTime::MIN) - margin;
                let excluded = exdates(master, &zones);
                for wall in expand(master, &start, &rule, &zones, from_wall, to_wall) {
                    let value = start.with_wall(wall);
                    let k = key(value, start.tzid, &zones);
                    if excluded.contains(&k) || replaced.contains(&k) || !overlaps(value, start.tzid, len, &zones, from, to) {
                        continue;
                    }
                    out.push(occurrence(master, value, start.tzid, len, &zones, true));
                    if out.len() >= MAX_OCCURRENCES {
                        break;
                    }
                }
            }
            None => {
                if overlaps(start.value, start.tzid, len, &zones, from, to) {
                    out.push(occurrence(master, start.value, start.tzid, len, &zones, !overrides.is_empty()));
                }
            }
        }
    }
    for o in overrides {
        if o.text("STATUS").is_some_and(|s| s.eq_ignore_ascii_case("CANCELLED")) {
            continue;
        }
        let Some(start) = time_prop(o, "DTSTART") else { continue };
        let len = length(o, &start);
        if overlaps(start.value, start.tzid, len, &zones, from, to) {
            out.push(occurrence(o, start.value, start.tzid, len, &zones, true));
        }
    }
    out.retain(|o| o.status.as_deref() != Some("cancelled"));
    out
}

/// What the store keeps of an object: its UID and the bounds of all its
/// occurrences (`None` when it has no event).
pub fn bounds(data: &str) -> Option<(String, i64, i64)> {
    let cal = root(data)?;
    let zones = Zones::from_calendar(&cal);
    let mut uid = None;
    let (mut lo, mut hi) = (FAR, -FAR);
    for e in events(&cal) {
        let Some(start) = time_prop(e, "DTSTART") else { continue };
        uid = uid.or_else(|| e.text("UID"));
        let len = length(e, &start);
        let (s, margin) = approx_ms(start.value, start.tzid, &zones);
        lo = lo.min(s - margin);
        let end = match (e.prop("RECURRENCE-ID").is_none(), rule_of(e)) {
            (true, Some(rule)) if rule.count.is_none() && rule.until.is_none() => FAR,
            (true, Some(rule)) => {
                let last = expand(e, &start, &rule, &zones, start.wall(), NaiveDateTime::MAX - Duration::days(400)).last().copied();
                match last {
                    Some(w) => approx_ms(start.with_wall(w), start.tzid, &zones).0 + len.num_milliseconds() + margin,
                    None => s + len.num_milliseconds() + margin,
                }
            }
            _ => s + len.num_milliseconds().max(1) + margin,
        };
        hi = hi.max(end);
        // Extra dates of a series reach further.
        for p in e.props_named("RDATE") {
            for v in p.value.split(',') {
                if let Some(value) = calendar::parse_date_value(v) {
                    let (ms, m) = approx_ms(value, p.param("TZID"), &zones);
                    hi = hi.max(ms + len.num_milliseconds() + m);
                    lo = lo.min(ms - m);
                }
            }
        }
    }
    let uid = uid?;
    Some((uid, lo, hi.max(lo + 1)))
}

/// Whether an object is (or has) a recurring event.
pub fn is_recurring(data: &str) -> bool {
    root(data).is_some_and(|cal| {
        events(&cal).any(|e| e.prop("RRULE").is_some() || e.prop("RDATE").is_some() || e.prop("RECURRENCE-ID").is_some())
    })
}

// ---- writing -----------------------------------------------------------------

/// A simple event from the Agenda's editor.
#[derive(Debug, Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct EventInput {
    pub summary: String,
    #[serde(default)]
    pub location: Option<String>,
    #[serde(default)]
    pub description: Option<String>,
    #[serde(default)]
    pub all_day: bool,
    /// All-day: the first day, `YYYY-MM-DD`; else an instant (RFC 3339).
    pub start: String,
    /// All-day: the last day (included); else an instant.
    pub end: String,
}

fn stamp(now: NaiveDateTime) -> String {
    now.format("%Y%m%dT%H%M%SZ").to_string()
}

fn prop(name: &str, value: String) -> Property {
    Property { name: name.into(), params: Vec::new(), value }
}

fn clean(text: Option<&str>, max: usize) -> Option<String> {
    text.map(|t| t.trim().chars().take(max).collect::<String>()).filter(|t| !t.is_empty())
}

/// DTSTART and DTEND of the input, checked.
fn input_times(input: &EventInput) -> Result<(Property, Property)> {
    let bad = || Error::invalid("Enter a valid start and end.");
    if input.all_day {
        let first = NaiveDate::parse_from_str(input.start.trim(), "%Y-%m-%d").map_err(|_| bad())?;
        let last = NaiveDate::parse_from_str(input.end.trim(), "%Y-%m-%d").map_err(|_| bad())?;
        if last < first {
            return Err(Error::invalid("The event ends before it starts."));
        }
        let date = |d: NaiveDate| Property {
            name: String::new(),
            params: vec![("VALUE".into(), "DATE".into())],
            value: d.format("%Y%m%d").to_string(),
        };
        let mut s = date(first);
        s.name = "DTSTART".into();
        let mut e = date(last + Duration::days(1));
        e.name = "DTEND".into();
        Ok((s, e))
    } else {
        let start = DateTime::parse_from_rfc3339(input.start.trim()).map_err(|_| bad())?.naive_utc();
        let end = DateTime::parse_from_rfc3339(input.end.trim()).map_err(|_| bad())?.naive_utc();
        if end < start {
            return Err(Error::invalid("The event ends before it starts."));
        }
        Ok((prop("DTSTART", stamp(start)), prop("DTEND", stamp(end))))
    }
}

fn text_props(input: &EventInput) -> Result<Vec<Property>> {
    let summary = clean(Some(&input.summary), 500).ok_or_else(|| Error::invalid("Give the event a title."))?;
    let mut out = vec![prop("SUMMARY", calendar::escape(&summary))];
    if let Some(l) = clean(input.location.as_deref(), 500) {
        out.push(prop("LOCATION", calendar::escape(&l)));
    }
    if let Some(d) = clean(input.description.as_deref(), 20_000) {
        out.push(prop("DESCRIPTION", calendar::escape(&d)));
    }
    Ok(out)
}

/// Writes components back as an iCalendar object.
pub fn write(roots: &[Component]) -> String {
    let mut out = String::new();
    for c in roots {
        c.write(&mut out);
    }
    out
}

/// A new event with `uid`.
pub fn new_event(uid: &str, input: &EventInput, now: NaiveDateTime) -> Result<String> {
    let (dtstart, dtend) = input_times(input)?;
    let mut event = Component { name: "VEVENT".into(), ..Default::default() };
    event.props.push(prop("UID", uid.to_string()));
    event.props.push(prop("DTSTAMP", stamp(now)));
    event.props.push(prop("CREATED", stamp(now)));
    event.props.push(prop("LAST-MODIFIED", stamp(now)));
    event.props.push(prop("SEQUENCE", "0".into()));
    event.props.push(dtstart);
    event.props.push(dtend);
    event.props.extend(text_props(input)?);
    let cal = Component {
        name: "VCALENDAR".into(),
        props: vec![prop("VERSION", "2.0".into()), prop("PRODID", "-//LowBloat//LowMail//EN".into()), prop("CALSCALE", "GREGORIAN".into())],
        children: vec![event],
    };
    Ok(write(&[cal]))
}

fn set(event: &mut Component, p: Property) {
    let name = p.name.clone();
    event.props.retain(|x| x.name != name);
    event.props.push(p);
}

/// Changes an event: its title, place and notes, and its times unless it
/// repeats (a series keeps its times; LowMail does not edit rules).
pub fn edit_event(data: &str, input: &EventInput, now: NaiveDateTime) -> Result<String> {
    let mut roots = calendar::parse(data);
    let cal = roots.iter_mut().find(|c| c.name == "VCALENDAR").ok_or_else(|| Error::invalid("This event cannot be read."))?;
    let recurring = cal.children.iter().any(|e| e.name == "VEVENT" && (e.prop("RRULE").is_some() || e.prop("RECURRENCE-ID").is_some()));
    let master = cal
        .children
        .iter_mut()
        .find(|e| e.name == "VEVENT" && e.prop("RECURRENCE-ID").is_none())
        .ok_or_else(|| Error::invalid("This event cannot be read."))?;
    let texts = text_props(input)?;
    master.props.retain(|p| !matches!(p.name.as_str(), "SUMMARY" | "LOCATION" | "DESCRIPTION"));
    master.props.extend(texts);
    if !recurring {
        let (dtstart, dtend) = input_times(input)?;
        master.props.retain(|p| p.name != "DURATION");
        set(master, dtstart);
        set(master, dtend);
    }
    let sequence = master.prop("SEQUENCE").and_then(|p| p.value.trim().parse::<u32>().ok()).unwrap_or(0);
    set(master, prop("SEQUENCE", (sequence + 1).to_string()));
    set(master, prop("DTSTAMP", stamp(now)));
    set(master, prop("LAST-MODIFIED", stamp(now)));
    Ok(write(&roots))
}

/// The invitation `cal` (an iTIP REQUEST or PUBLISH) as the user's own
/// calendar object: no METHOD, and the user's attendee entries with their
/// answer (`status`, when they answered).
pub fn from_invitation(cal: &Component, mine: &HashSet<String>, status: Option<PartStat>) -> String {
    let mut copy = cal.clone();
    copy.props.retain(|p| p.name != "METHOD");
    for event in copy.children.iter_mut().filter(|c| c.name == "VEVENT") {
        let Some(status) = status else { continue };
        for p in event.props.iter_mut().filter(|p| p.name == "ATTENDEE") {
            if calendar::mailto(&p.value).is_some_and(|e| mine.contains(&e.to_lowercase())) {
                p.params.retain(|(n, _)| n != "PARTSTAT" && n != "RSVP");
                p.params.push(("PARTSTAT".into(), status.as_ical().into()));
            }
        }
    }
    // Only what a calendar object holds: time zones and the events.
    copy.children.retain(|c| c.name == "VEVENT" || c.name == "VTIMEZONE");
    write(&[copy])
}

fn rid_key(e: &Component, zones: &Zones) -> Option<i64> {
    time_prop(e, "RECURRENCE-ID").map(|t| key(t.value, t.tzid, zones))
}

/// Puts the changed occurrences of `incoming` (an object with only
/// RECURRENCE-ID events) into the stored object `existing`.
pub fn merge_occurrences(existing: &str, incoming: &str) -> Option<String> {
    let mut roots = calendar::parse(existing);
    let cal = roots.iter_mut().find(|c| c.name == "VCALENDAR")?;
    let new = root(incoming)?;
    let new_zones = Zones::from_calendar(&new);
    let zones = Zones::from_calendar(cal);
    for e in events(&new) {
        let Some(k) = rid_key(e, &new_zones) else { continue };
        cal.children.retain(|c| !(c.name == "VEVENT" && rid_key(c, &zones) == Some(k)));
        cal.children.push(e.clone());
    }
    // Time zones the new occurrences use and the object lacks.
    for tz in new.children.iter().filter(|c| c.name == "VTIMEZONE") {
        let id = tz.prop("TZID").map(|p| p.value.trim().to_string());
        if !cal.children.iter().any(|c| c.name == "VTIMEZONE" && c.prop("TZID").map(|p| p.value.trim().to_string()) == id) {
            cal.children.insert(0, tz.clone());
        }
    }
    Some(write(&roots))
}

/// A cancellation (`cancel`, an iTIP CANCEL) applied to the stored object:
/// `None` when the whole event goes, else the object without the cancelled
/// occurrences (EXDATE on the series, changed occurrences removed).
pub fn apply_cancel(existing: &str, cancel: &Component) -> Option<String> {
    let cancel_zones = Zones::from_calendar(cancel);
    let occurrences: Vec<(i64, &Property)> =
        events(cancel).filter_map(|e| Some((rid_key(e, &cancel_zones)?, e.prop("RECURRENCE-ID")?))).collect();
    if occurrences.is_empty() {
        return None;
    }
    let mut roots = calendar::parse(existing);
    let cal = roots.iter_mut().find(|c| c.name == "VCALENDAR")?;
    let zones = Zones::from_calendar(cal);
    let keys: HashSet<i64> = occurrences.iter().map(|(k, _)| *k).collect();
    cal.children.retain(|c| !(c.name == "VEVENT" && rid_key(c, &zones).is_some_and(|k| keys.contains(&k))));
    let has_events = cal.children.iter().any(|c| c.name == "VEVENT");
    let master = cal.children.iter_mut().find(|e| e.name == "VEVENT" && e.prop("RECURRENCE-ID").is_none());
    match master {
        Some(m) if m.prop("RRULE").is_some() || m.prop("RDATE").is_some() => {
            for (_, rid) in occurrences {
                m.props.push(Property {
                    name: "EXDATE".into(),
                    params: rid.params.iter().filter(|(n, _)| n != "RANGE").cloned().collect(),
                    value: rid.value.clone(),
                });
            }
            Some(write(&roots))
        }
        // Without a series, nothing of it is left.
        _ if !has_events => None,
        _ => Some(write(&roots)),
    }
}

/// The organizer's address of the object's main event, lower-cased.
pub fn organizer_email(data: &str) -> Option<String> {
    let cal = root(data)?;
    calendar::main_event(&cal).and_then(organizer).map(|a| a.email.to_lowercase())
}

/// A name for a new object of `uid`: its letters and digits, else a new id.
pub fn file_name(uid: &str) -> String {
    let clean: String = uid.chars().filter(|c| c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.')).take(100).collect();
    let clean = clean.trim_matches('.').to_string();
    if clean.len() < 8 { uuid::Uuid::new_v4().to_string() } else { clean }
}

/// Today minus 30 days to a year ahead: what the store keeps.
pub fn window(now_ms: i64) -> (i64, i64) {
    (now_ms - 30 * DAY_MS, now_ms + 366 * DAY_MS)
}

#[cfg(test)]
mod tests {
    use super::*;

    const ZONE: &str = "BEGIN:VTIMEZONE\r\nTZID:America/Sao_Paulo\r\nBEGIN:STANDARD\r\nTZOFFSETFROM:-0300\r\nTZOFFSETTO:-0300\r\nDTSTART:19700101T000000\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\n";

    fn ms(s: &str) -> i64 {
        calendar::ms(NaiveDateTime::parse_from_str(s, "%Y-%m-%dT%H:%M:%S").unwrap())
    }

    fn cal(body: &str) -> String {
        format!("BEGIN:VCALENDAR\r\nVERSION:2.0\r\n{body}END:VCALENDAR\r\n")
    }

    fn starts(data: &str, from: &str, to: &str) -> Vec<String> {
        occurrences(data, ms(from), ms(to)).into_iter().map(|o| o.start.local).collect()
    }

    #[test]
    fn single_events_and_all_day() {
        let data = cal("BEGIN:VEVENT\r\nUID:a\r\nDTSTART:20261210T170000Z\r\nDTEND:20261210T180000Z\r\nSUMMARY:Call\r\nEND:VEVENT\r\n");
        let occ = occurrences(&data, ms("2026-12-01T00:00:00"), ms("2026-12-31T00:00:00"));
        assert_eq!(occ.len(), 1);
        assert_eq!(occ[0].start.utc, Some(ms("2026-12-10T17:00:00")));
        assert!(!occ[0].recurring);
        assert!(occurrences(&data, ms("2026-12-11T00:00:00"), ms("2026-12-31T00:00:00")).is_empty());
        let all_day =
            cal("BEGIN:VEVENT\r\nUID:b\r\nDTSTART;VALUE=DATE:20261224\r\nDTEND;VALUE=DATE:20261226\r\nSUMMARY:Feriado\r\nEND:VEVENT\r\n");
        let occ = occurrences(&all_day, ms("2026-12-25T00:00:00"), ms("2026-12-25T01:00:00"));
        assert_eq!((occ[0].all_day, occ[0].start.local.as_str(), occ[0].end.local.as_str()), (true, "2026-12-24", "2026-12-26"));
        let (uid, lo, hi) = bounds(&all_day).unwrap();
        assert_eq!(uid, "b");
        assert!(lo <= ms("2026-12-24T00:00:00") && hi >= ms("2026-12-26T00:00:00"));
    }

    #[test]
    fn weekly_rule_with_exceptions_in_a_zone() {
        let data = cal(&format!(
            "{ZONE}BEGIN:VEVENT\r\nUID:w\r\nDTSTART;TZID=America/Sao_Paulo:20261201T093000\r\nDURATION:PT15M\r\nRRULE:FREQ=WEEKLY;BYDAY=TU,TH;COUNT=6\r\nEXDATE;TZID=America/Sao_Paulo:20261208T093000\r\nSUMMARY:Daily\r\nEND:VEVENT\r\nBEGIN:VEVENT\r\nUID:w\r\nRECURRENCE-ID;TZID=America/Sao_Paulo:20261210T093000\r\nDTSTART;TZID=America/Sao_Paulo:20261210T110000\r\nDTEND;TZID=America/Sao_Paulo:20261210T113000\r\nSUMMARY:Daily (moved)\r\nEND:VEVENT\r\n"
        ));
        let occ = occurrences(&data, ms("2026-11-01T00:00:00"), ms("2027-02-01T00:00:00"));
        let list: Vec<(&str, &str)> = occ.iter().map(|o| (o.start.local.as_str(), o.summary.as_str())).collect();
        // Tue 1, Thu 3, (Tue 8 excluded), Thu 10 moved, Tue 15, Thu 17: six counted.
        assert_eq!(
            list,
            vec![
                ("2026-12-01T09:30:00", "Daily"),
                ("2026-12-03T09:30:00", "Daily"),
                ("2026-12-15T09:30:00", "Daily"),
                ("2026-12-17T09:30:00", "Daily"),
                ("2026-12-10T11:00:00", "Daily (moved)"),
            ]
        );
        assert_eq!(occ[0].start.utc, Some(ms("2026-12-01T12:30:00")), "the zone's offset applies");
        assert_eq!(occ[0].end.local, "2026-12-01T09:45:00");
        assert!(occ.iter().all(|o| o.recurring));
        let (_, _, hi) = bounds(&data).unwrap();
        assert!(hi < ms("2027-01-01T00:00:00") && hi > ms("2026-12-15T00:00:00"));
    }

    #[test]
    fn monthly_yearly_and_open_ended_rules() {
        let monthly =
            cal("BEGIN:VEVENT\r\nUID:m\r\nDTSTART:20260131T100000Z\r\nRRULE:FREQ=MONTHLY\r\nSUMMARY:Fim do mês\r\nEND:VEVENT\r\n");
        // Months without a 31st are skipped (RFC 5545).
        assert_eq!(starts(&monthly, "2026-02-01T00:00:00", "2026-06-01T00:00:00"), vec!["2026-03-31T10:00:00", "2026-05-31T10:00:00"]);
        assert_eq!(bounds(&monthly).unwrap().2, FAR);
        let last_friday = cal(
            "BEGIN:VEVENT\r\nUID:f\r\nDTSTART:20260130T150000Z\r\nRRULE:FREQ=MONTHLY;BYDAY=-1FR;UNTIL=20260430T000000Z\r\nEND:VEVENT\r\n",
        );
        assert_eq!(
            starts(&last_friday, "2026-01-01T00:00:00", "2027-01-01T00:00:00"),
            vec!["2026-01-30T15:00:00", "2026-02-27T15:00:00", "2026-03-27T15:00:00", "2026-04-24T15:00:00"]
        );
        let birthday = cal("BEGIN:VEVENT\r\nUID:y\r\nDTSTART;VALUE=DATE:20000229\r\nRRULE:FREQ=YEARLY\r\nEND:VEVENT\r\n");
        assert_eq!(starts(&birthday, "2026-01-01T00:00:00", "2029-01-01T00:00:00"), vec!["2028-02-29"]);
        let daily = cal("BEGIN:VEVENT\r\nUID:d\r\nDTSTART:20100101T080000Z\r\nRRULE:FREQ=DAILY;INTERVAL=2\r\nEND:VEVENT\r\n");
        let got = starts(&daily, "2026-12-01T00:00:00", "2026-12-07T00:00:00");
        assert_eq!(got.len(), 3, "{got:?}");
    }

    #[test]
    fn writes_and_edits_events() {
        let now = NaiveDateTime::parse_from_str("2026-12-07T12:00:00", "%Y-%m-%dT%H:%M:%S").unwrap();
        let input = EventInput {
            summary: "Café, conversa; ideias".into(),
            location: Some("Sala 2".into()),
            description: None,
            all_day: false,
            start: "2026-12-10T17:00:00.000Z".into(),
            end: "2026-12-10T18:00:00Z".into(),
        };
        let data = new_event("abc-123-xyz", &input, now).unwrap();
        assert!(data.contains("SUMMARY:Café\\, conversa\\; ideias\r\n") && data.contains("DTSTART:20261210T170000Z"));
        let occ = &occurrences(&data, ms("2026-12-01T00:00:00"), ms("2026-12-31T00:00:00"))[0];
        assert_eq!((occ.summary.as_str(), occ.location.as_deref()), ("Café, conversa; ideias", Some("Sala 2")));
        let edited =
            edit_event(&data, &EventInput { all_day: true, start: "2026-12-11".into(), end: "2026-12-12".into(), ..input.clone() }, now)
                .unwrap();
        let occ = &occurrences(&edited, ms("2026-12-01T00:00:00"), ms("2026-12-31T00:00:00"))[0];
        assert_eq!((occ.start.local.as_str(), occ.end.local.as_str()), ("2026-12-11", "2026-12-13"));
        assert!(edited.contains("SEQUENCE:1"));
        let bad = EventInput { end: "2026-12-09T00:00:00Z".into(), ..input.clone() };
        assert!(new_event("x", &bad, now).is_err());
        assert!(new_event("x", &EventInput { summary: " ".into(), ..input }, now).is_err());
    }

    #[test]
    fn invitations_and_cancellations() {
        let invite = calendar::parse(&cal(&format!(
            "METHOD:REQUEST\r\n{ZONE}BEGIN:VEVENT\r\nUID:inv\r\nDTSTART;TZID=America/Sao_Paulo:20261201T100000\r\nRRULE:FREQ=DAILY;COUNT=5\r\nORGANIZER:mailto:boss@example.com\r\nATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:Alice@lowmail.test\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:bob@example.com\r\nEND:VEVENT\r\n"
        )))
        .remove(0);
        let mine: HashSet<String> = ["alice@lowmail.test".to_string()].into();
        let stored = from_invitation(&invite, &mine, Some(PartStat::Accepted));
        assert!(!stored.contains("METHOD") && stored.contains("PARTSTAT=ACCEPTED:mailto:Alice@lowmail.test") && !stored.contains("RSVP"));
        assert_eq!(organizer_email(&stored).as_deref(), Some("boss@example.com"));
        assert_eq!(occurrences(&stored, ms("2026-11-01T00:00:00"), ms("2027-01-01T00:00:00")).len(), 5);

        let cancel_one = calendar::parse(&cal(&format!(
            "METHOD:CANCEL\r\n{ZONE}BEGIN:VEVENT\r\nUID:inv\r\nRECURRENCE-ID;TZID=America/Sao_Paulo:20261203T100000\r\nDTSTART;TZID=America/Sao_Paulo:20261203T100000\r\nSTATUS:CANCELLED\r\nEND:VEVENT\r\n"
        )))
        .remove(0);
        let after = apply_cancel(&stored, &cancel_one).expect("the series stays");
        let left: Vec<String> =
            occurrences(&after, ms("2026-11-01T00:00:00"), ms("2027-01-01T00:00:00")).into_iter().map(|o| o.start.local).collect();
        assert_eq!(left.len(), 4);
        assert!(!left.contains(&"2026-12-03T10:00:00".to_string()));
        let cancel_all = calendar::parse(&cal("METHOD:CANCEL\r\nBEGIN:VEVENT\r\nUID:inv\r\nSTATUS:CANCELLED\r\nEND:VEVENT\r\n")).remove(0);
        assert!(apply_cancel(&stored, &cancel_all).is_none());

        let moved = cal(&format!(
            "{ZONE}BEGIN:VEVENT\r\nUID:inv\r\nRECURRENCE-ID;TZID=America/Sao_Paulo:20261202T100000\r\nDTSTART;TZID=America/Sao_Paulo:20261202T160000\r\nSUMMARY:Later\r\nEND:VEVENT\r\n"
        ));
        let merged = merge_occurrences(&stored, &moved).unwrap();
        let occ = occurrences(&merged, ms("2026-11-01T00:00:00"), ms("2027-01-01T00:00:00"));
        assert_eq!(occ.len(), 5);
        assert!(occ.iter().any(|o| o.start.local == "2026-12-02T16:00:00" && o.summary == "Later"));
        assert_eq!(file_name("inv").len(), 36, "short uids get an id of their own");
        assert_eq!(file_name("roadmap-q1.seed@acme.com.br"), "roadmap-q1.seedacme.com.br");
    }
}

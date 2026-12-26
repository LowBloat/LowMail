package calendar

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// maxYear is the last year a date may have (and, negative, the first one):
// nothing here overflows before it.
const maxYear = 262_142

// DateKind is what a DateValue is.
type DateKind uint8

const (
	// KindDate is a day without a time.
	KindDate DateKind = iota
	// KindLocal is wall-clock time: that of the TZID of its property, or
	// floating without one.
	KindLocal
	// KindUTC is an instant.
	KindUTC
)

// DateValue is a DATE or DATE-TIME value. Only its property says in which
// time zone a KindLocal one is.
type DateValue struct {
	Kind DateKind
	// Time is what was written, always as if it were in UTC: midnight for a
	// KindDate, the wall-clock time for a KindLocal.
	Time time.Time
}

// ParseDateValue reads 20261210, 20261210T100000 or 20261210T100000Z; the
// first one of a list. Property.Dates has all of them.
func ParseDateValue(value string) (DateValue, bool) {
	value, _, _ = strings.Cut(value, ",")
	value = strings.TrimSpace(value)
	kind := KindLocal
	s := scanner{rest: value, ok: true}
	if len(value) == 8 {
		kind = KindDate
	} else if n := len(value) - 1; n >= 0 && value[n]|0x20 == 'z' {
		kind = KindUTC
		s.rest = value[:n]
	}
	year, month, day := s.year(), s.number(2), s.number(2)
	var hour, minute, second int
	if kind != KindDate {
		s.ok = s.ok && strings.HasPrefix(s.rest, "T")
		s.rest = strings.TrimPrefix(s.rest, "T")
		hour, minute = s.number(2), s.number(2)
		// Some programs leave the seconds out.
		if s.rest != "" {
			second = s.number(2)
		}
	}
	date, ok := dateOf(year, month, day)
	if !s.ok || s.rest != "" || !ok || hour > 23 || minute > 59 || second > 60 {
		return DateValue{}, false
	}
	// The second 60 is a leap second: it counts as the one after it.
	return DateValue{Kind: kind, Time: unix(date.Unix() + int64(hour*3600+minute*60+second))}, true
}

// scanner reads the numbers of a date. Programs pad them with spaces and
// leave digits of the last one out.
type scanner struct {
	rest string
	ok   bool
}

// number of 1 to width digits, after any spaces.
func (s *scanner) number(width int) int {
	s.rest = strings.TrimLeftFunc(s.rest, unicode.IsSpace)
	return s.digits(width)
}

func (s *scanner) digits(width int) int {
	n := 0
	for n < len(s.rest) && n < width && s.rest[n] >= '0' && s.rest[n] <= '9' {
		n++
	}
	v, err := strconv.Atoi(s.rest[:n])
	s.ok = s.ok && err == nil
	s.rest = s.rest[n:]
	return v
}

// year has four digits, any number of them after a sign (ISO 8601).
func (s *scanner) year() int {
	s.rest = strings.TrimLeftFunc(s.rest, unicode.IsSpace)
	if rest, ok := strings.CutPrefix(s.rest, "-"); ok {
		s.rest = rest
		return -s.digits(len(rest))
	}
	if rest, ok := strings.CutPrefix(s.rest, "+"); ok {
		s.rest = rest
		return s.digits(len(rest))
	}
	return s.digits(4)
}

// dateOf is midnight of a day, false when there is no such day.
func dateOf(year, month, day int) (time.Time, bool) {
	if year < -maxYear || year > maxYear || month < 1 || month > 12 || day < 1 || day > 31 {
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	// 31 April is 1 May.
	return t, t.Day() == day
}

func unix(seconds int64) time.Time { return time.Unix(seconds, 0).UTC() }

// Add is the value some seconds later (see ParseDuration). A date moves by
// whole days, at least one: this makes the end of an event from its start.
func (v DateValue) Add(seconds int64) DateValue {
	if v.Kind == KindDate {
		seconds = max(seconds/86_400, 1) * 86_400
	}
	first := time.Date(-maxYear, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	last := time.Date(maxYear, 12, 31, 0, 0, 0, 0, time.UTC).Unix()
	return DateValue{Kind: v.Kind, Time: unix(min(max(v.Time.Unix()+seconds, first), last))}
}

// day is the value without its time.
func (v DateValue) day() DateValue {
	year, month, day := v.Time.Date()
	return DateValue{Kind: KindDate, Time: time.Date(year, month, day, 0, 0, 0, 0, time.UTC)}
}

// local is the value as the interface gets it: 2026-12-10 or
// 2026-12-10T10:00:00.
func (v DateValue) local() string {
	year, month, day := v.Time.Date()
	date := fmt.Sprintf("%04d-%02d-%02d", year, month, day)
	if year < 0 || year > 9999 {
		date = fmt.Sprintf("%+05d-%02d-%02d", year, month, day)
	}
	if v.Kind == KindDate {
		return date
	}
	return date + v.Time.Format("T15:04:05")
}

// ParseDuration reads [+-]P[nW][nD][T[nH][nM][nS]] (RFC 5545 section 3.3.6)
// in seconds: a time.Duration ends at 292 years, and calendars have events
// that never do.
func ParseDuration(value string) (seconds int64, ok bool) {
	v := strings.TrimSpace(value)
	negative := strings.HasPrefix(v, "-")
	if negative || strings.HasPrefix(v, "+") {
		v = v[1:]
	}
	if v == "" || v[0]|0x20 != 'p' {
		return 0, false
	}
	// The number before the next unit, -1 when there is none.
	number := int64(-1)
	inTime := false
	for _, c := range []byte(upper(v[1:])) {
		if c >= '0' && c <= '9' {
			if number = max(number, 0)*10 + int64(c-'0'); number > maxDuration {
				return 0, false
			}
			continue
		}
		if c == 'T' {
			inTime = true
			continue
		}
		var unit int64
		switch {
		case c == 'W' && !inTime:
			unit = 7 * 86_400
		case c == 'D' && !inTime:
			unit = 86_400
		case c == 'H' && inTime:
			unit = 3_600
		case c == 'M' && inTime:
			unit = 60
		case c == 'S' && inTime:
			unit = 1
		}
		if unit == 0 || number < 0 || number > maxDuration/unit {
			return 0, false
		}
		if seconds += number * unit; seconds > maxDuration {
			return 0, false
		}
		number, ok = -1, true
	}
	if number >= 0 {
		return 0, false
	}
	if negative {
		seconds = -seconds
	}
	return seconds, ok
}

// maxDuration is as long as time itself here.
const maxDuration = 2 * maxYear * 366 * 86_400

// parseOffset reads +0100, -0330 or +013045 as seconds east of UTC.
func parseOffset(value string) (int64, bool) {
	v := strings.TrimSpace(value)
	if len(v) != 5 && len(v) != 7 || v[0] != '+' && v[0] != '-' {
		return 0, false
	}
	n := 0
	for _, c := range []byte(v[1:]) {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	if len(v) == 5 {
		n *= 100
	}
	seconds := int64(n/10_000*3600 + n/100%100*60 + n%100)
	if v[0] == '-' {
		seconds = -seconds
	}
	return seconds, true
}

// parseUint32 reads a decimal number, with or without a plus sign.
func parseUint32(s string) (uint32, bool) {
	n, err := strconv.ParseUint(strings.TrimPrefix(s, "+"), 10, 32)
	return uint32(n), err == nil
}

// ByDay is a value of BYDAY: SU (every Sunday, N is 0), 2SU (the second one)
// or -1SU (the last one).
type ByDay struct {
	N       int
	Weekday time.Weekday
}

var weekdays = map[string]time.Weekday{
	"SU": time.Sunday, "MO": time.Monday, "TU": time.Tuesday, "WE": time.Wednesday,
	"TH": time.Thursday, "FR": time.Friday, "SA": time.Saturday,
}

// ParseByDay reads one value of BYDAY.
func ParseByDay(code string) (ByDay, bool) {
	code = strings.TrimSpace(code)
	split := len(code) - 2
	if split < 0 {
		return ByDay{}, false
	}
	day, ok := weekdays[upper(code[split:])]
	if !ok || split == 0 {
		return ByDay{Weekday: day}, ok
	}
	n, err := strconv.ParseInt(strings.TrimLeft(code[:split], "+"), 10, 32)
	return ByDay{N: int(n), Weekday: day}, err == nil
}

// NthWeekday is the nth of a weekday in a month, from its end when n is
// negative; false when the month has no such day.
func NthWeekday(year int, month time.Month, n int, weekday time.Weekday) (time.Time, bool) {
	first, ok := dateOf(year, int(month), 1)
	if !ok || n == 0 || n < -5 || n > 5 {
		return time.Time{}, false
	}
	var day time.Time
	if n > 0 {
		shift := (7 + int(weekday) - int(first.Weekday())) % 7
		day = first.AddDate(0, 0, shift+7*(n-1))
	} else {
		last := first.AddDate(0, 1, -1)
		shift := (7 + int(last.Weekday()) - int(weekday)) % 7
		day = last.AddDate(0, 0, -shift+7*(n+1))
	}
	return day, day.Month() == month
}

// Rule has the parts of an RRULE (FREQ=WEEKLY;BYDAY=MO,WE) as written.
type Rule []Param

// ParseRule takes a rule apart.
func ParseRule(value string) Rule {
	var rule Rule
	for part := range strings.SplitSeq(value, ";") {
		if name, value, ok := strings.Cut(part, "="); ok {
			rule = append(rule, Param{Name: upper(strings.TrimSpace(name)), Value: strings.TrimSpace(value)})
		}
	}
	return rule
}

// Get is the value of a part, by its name in upper case.
func (r Rule) Get(name string) (string, bool) {
	for _, part := range r {
		if part.Name == name {
			return part.Value, true
		}
	}
	return "", false
}

// List has the values of a part that is a list, without empty ones.
func (r Rule) List(name string) []string {
	value, _ := r.Get(name)
	var list []string
	for v := range strings.SplitSeq(value, ",") {
		if v = strings.TrimSpace(v); v != "" {
			list = append(list, v)
		}
	}
	return list
}

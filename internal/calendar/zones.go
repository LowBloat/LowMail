package calendar

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/model"
)

// Zones are the VTIMEZONEs of one calendar.
type Zones struct {
	byID map[string]*zone
	// folded has the same zones by their TZID in upper case, for calendars
	// that do not write it the same way everywhere.
	folded map[string]*zone
}

// ZonesOf reads the time zones of a VCALENDAR.
func ZonesOf(cal *Component) *Zones {
	z := &Zones{byID: map[string]*zone{}, folded: map[string]*zone{}}
	for c := range cal.ChildrenNamed("VTIMEZONE") {
		if zone := zoneOf(c); zone != nil {
			tzid := c.value("TZID")
			z.byID[tzid] = zone
			z.folded[upper(tzid)] = zone
		}
	}
	return z
}

func (z *Zones) get(tzid string) *zone {
	if zone := z.byID[tzid]; zone != nil {
		return zone
	}
	return z.folded[upper(tzid)]
}

// EventTime is a value of a property with this TZID ("" for none) as the
// interface gets it. In a repeated hour the first one counts; a time skipped
// by a change is read with the offset before it (RFC 5545 section 3.3.5).
func (z *Zones) EventTime(value DateValue, tzid string) model.EventTime {
	t := model.EventTime{Local: value.local(), AllDay: value.Kind == KindDate}
	tzid = strings.TrimSpace(tzid)
	switch {
	case value.Kind == KindDate:
	case value.Kind == KindUTC:
		t.TZ = model.Ptr("UTC")
		t.UTC = model.Ptr(value.Time.UnixMilli())
	case tzid != "":
		t.TZ = &tzid
		if isUTC(tzid) {
			t.UTC = model.Ptr(value.Time.UnixMilli())
		} else if zone := z.get(tzid); zone != nil {
			t.UTC = model.Ptr(zone.toUTC(value.Time.Unix()) * 1000)
		}
	}
	return t
}

func isUTC(tzid string) bool {
	switch upper(tzid) {
	case "UTC", "GMT", "Z", "ETC/UTC", "ETC/GMT", "UNIVERSAL", "ZULU":
		return true
	}
	return false
}

// observance is a STANDARD or DAYLIGHT part of a VTIMEZONE: from each of its
// onsets the zone has the offset to. Onsets are written in the local time
// before the change, the one of the offset from.
type observance struct {
	// Offsets in seconds east of UTC.
	from, to int64
	// start is the first onset, as if it were in UTC.
	start time.Time
	// dates are the start and the other onsets given one by one, in seconds
	// since the epoch, sorted.
	dates []int64
	rule  *yearlyRule
}

// yearlyRule is what time zones use: FREQ=YEARLY;BYMONTH=3;BYDAY=2SU.
type yearlyRule struct {
	month int
	byDay *ByDay
	// monthDay is the first BYMONTHDAY, or the day of the start.
	monthDay int
	// monthDays are the days a BYDAY without an ordinal is looked for in.
	monthDays []int
	// until in seconds since the epoch.
	until int64
	// lastYear is the last one that may have an onset, from UNTIL and COUNT.
	lastYear int
}

func observanceOf(c *Component) (observance, bool) {
	from, okFrom := parseOffset(c.value("TZOFFSETFROM"))
	to, okTo := parseOffset(c.value("TZOFFSETTO"))
	start, okStart := ParseDateValue(c.value("DTSTART"))
	if !okFrom || !okTo || !okStart {
		return observance{}, false
	}
	o := observance{from: from, to: to, start: start.Time}
	if p := c.Prop("RRULE"); p != nil {
		o.rule = yearlyRuleOf(ParseRule(p.Value), o.start, o.from)
	}
	first := o.start.Unix()
	o.dates = []int64{first - o.from}
	for p := range c.PropsNamed("RDATE") {
		for _, value := range p.Dates() {
			local := value.Time.Unix()
			if value.Kind == KindDate {
				local += secondOfDay(o.start)
			}
			if local > first {
				o.dates = append(o.dates, local-o.from)
			}
		}
	}
	slices.Sort(o.dates)
	return o, true
}

func secondOfDay(t time.Time) int64 {
	return int64(t.Hour()*3600 + t.Minute()*60 + t.Second())
}

// yearlyRuleOf is nil for a rule that is not yearly.
func yearlyRuleOf(parts Rule, start time.Time, from int64) *yearlyRule {
	if freq, ok := parts.Get("FREQ"); ok && upper(freq) != "YEARLY" {
		return nil
	}
	first := func(name string) string {
		value, _ := parts.Get(name)
		value, _, _ = strings.Cut(value, ",")
		return strings.TrimSpace(value)
	}
	r := &yearlyRule{month: int(start.Month()), monthDay: start.Day(), until: math.MaxInt64, lastYear: maxYear}
	if month, ok := parseUint32(first("BYMONTH")); ok {
		// There is no month 13: a rule that is wrong gives no onset.
		r.month = int(min(month, 13))
	}
	if day, ok := ParseByDay(first("BYDAY")); ok {
		r.byDay = &day
	}
	var days []int
	for _, v := range parts.List("BYMONTHDAY") {
		if day, ok := parseUint32(v); ok {
			days = append(days, int(min(day, 32)))
		}
	}
	if len(days) > 0 {
		r.monthDay = days[0]
		slices.Sort(days)
		r.monthDays = slices.Compact(days)
	} else {
		r.monthDays = []int{1, 2, 3, 4, 5, 6, 7}
	}
	if value, ok := parts.Get("UNTIL"); ok {
		if until, ok := ParseDateValue(value); ok {
			r.until = until.Time.Unix()
			switch until.Kind {
			case KindDate:
				r.until += 86_400 - 1
			case KindLocal:
				// In the offset before the change.
				r.until -= from
			}
			// The local year may already be the next one.
			r.lastYear = min(r.lastYear, until.Time.Year()+1)
		}
	}
	if value, ok := parts.Get("COUNT"); ok {
		if count, err := strconv.ParseInt(value, 10, 32); err == nil {
			r.lastYear = int(min(int64(r.lastYear), int64(start.Year())+max(count, 1)-1))
		}
	}
	return r
}

// onsetIn is the onset the rule gives in a year, in seconds since the epoch.
func (o *observance) onsetIn(year int) (int64, bool) {
	r := o.rule
	var day time.Time
	ok := false
	switch {
	case r.byDay == nil:
		day, ok = dateOf(year, r.month, r.monthDay)
	case r.byDay.N != 0:
		day, ok = NthWeekday(year, time.Month(r.month), r.byDay.N, r.byDay.Weekday)
	default:
		for _, d := range r.monthDays {
			if day, ok = dateOf(year, r.month, d); ok && day.Weekday() == r.byDay.Weekday {
				break
			}
			ok = false
		}
	}
	at := day.Unix() + secondOfDay(o.start) - o.from
	return at, ok && at >= o.dates[0] && at <= r.until
}

// onset is a change of a zone to an offset.
type onset struct {
	// at is in seconds since the epoch.
	at     int64
	offset int64
}

// onsets adds those of the observance after begin and before end, with the
// last one until begin, in no order. Both are the start of a year.
func (o *observance) onsets(list []onset, begin, end int64, year int) []onset {
	next, _ := slices.BinarySearch(o.dates, begin+1)
	for i := max(next-1, 0); i < len(o.dates) && o.dates[i] < end; i++ {
		list = append(list, onset{o.dates[i], o.to})
	}
	if o.rule == nil {
		return list
	}
	// An onset may be in another year in local time than in UTC. The last one
	// is years back when the rule has ended, or is for 29 February.
	last := min(year+1, o.rule.lastYear)
	for y := last; y >= o.start.Year() && y > last-10; y-- {
		at, ok := o.onsetIn(y)
		if ok && at < end {
			list = append(list, onset{at, o.to})
			if at <= begin {
				break
			}
		}
	}
	return list
}

// zone is a VTIMEZONE. The changes of the last years asked for are kept: a
// zone may have thousands of observances, and a calendar thousands of times
// to convert.
type zone struct {
	observances []observance
	// before every onset the zone has this offset.
	before int64
	// lowest and highest of its offsets.
	lowest, highest int64

	mu    sync.Mutex
	years [4]struct {
		year    int
		changes []onset
	}
}

func zoneOf(c *Component) *zone {
	z := &zone{lowest: math.MaxInt64, highest: math.MinInt64}
	var first time.Time
	for _, child := range c.Children {
		o, ok := observanceOf(child)
		if !ok {
			continue
		}
		if len(z.observances) == 0 || o.start.Before(first) {
			first = o.start
			z.before = o.from
		}
		z.lowest = min(z.lowest, o.from, o.to)
		z.highest = max(z.highest, o.from, o.to)
		z.observances = append(z.observances, o)
	}
	if len(z.observances) == 0 {
		return nil
	}
	return z
}

// changes of the zone in a year of UTC, in order; the first one is at its
// start or before, with the offset in use there.
func (z *zone) changes(year int) []onset {
	z.mu.Lock()
	defer z.mu.Unlock()
	kept := &z.years[uint(year)%uint(len(z.years))]
	if kept.changes != nil && kept.year == year {
		return kept.changes
	}
	begin, end := startOf(year), startOf(year+1)
	list := []onset{{math.MinInt64, z.before}}
	for i := range z.observances {
		list = z.observances[i].onsets(list, begin, end, year)
	}
	// Of two at the same instant the last observance counts.
	slices.SortStableFunc(list, func(a, b onset) int { return cmp.Compare(a.at, b.at) })
	changes := list[:0]
	for _, o := range list {
		if last := len(changes) - 1; last >= 0 && (o.at <= begin || o.at == changes[last].at) {
			changes[last] = o
		} else {
			changes = append(changes, o)
		}
	}
	kept.year, kept.changes = year, slices.Clip(changes)
	return changes
}

// toUTC is the instant, in seconds since the epoch, of a wall-clock time
// given as if it were in UTC.
func (z *zone) toUTC(local int64) int64 {
	// It is between these two, whichever offset the zone has.
	first, last := local-z.highest, local-z.lowest
	found := int64(math.MaxInt64)
	var before int64
	for year := unix(first).Year(); year <= unix(last).Year(); year++ {
		changes := z.changes(year)
		for i, change := range changes {
			if change.at > last {
				break
			}
			if change.at <= first {
				before = change.offset
			}
			end := startOf(year + 1)
			if i+1 < len(changes) {
				end = changes[i+1].at
			}
			if utc := local - change.offset; utc >= change.at && utc < end {
				found = min(found, utc)
			}
		}
	}
	if found == math.MaxInt64 {
		return local - before
	}
	return found
}

func startOf(year int) int64 { return time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC).Unix() }

package dav

import (
	"cmp"
	"iter"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/calendar"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/store"
)

// Reading the calendar objects of a CalDAV calendar: their occurrences in a
// range (RRULE expanded, with EXDATE, RDATE and changed occurrences) and the
// bounds kept in the store.
//
// Recurrence rules: FREQ DAILY, WEEKLY, MONTHLY and YEARLY with INTERVAL,
// COUNT, UNTIL, BYDAY (with ordinals in months), BYMONTHDAY, BYMONTH and
// BYSETPOS. Rules with BYWEEKNO, BYYEARDAY or a frequency below a day are not
// expanded: only the first occurrence shows.
//
// Events come from whoever may invite the user, so nothing here may take
// long or overflow, whatever a rule says.

const (
	// ZoneMargin, in milliseconds, is how far a time whose zone the engine
	// cannot resolve may be off (the interface does it, with Intl): the
	// widest offsets in use.
	ZoneMargin = 14 * 3600 * 1000
	// far is "never ends" in the store's bounds.
	far = math.MaxInt64 / 4
	// maxOccurrences are returned for one object.
	maxOccurrences = 5000
	// maxPeriods is how far a rule is followed (a daily one for 130 years).
	maxPeriods = 50_000
	// maxText is how many bytes of titles, notes and the like the occurrences
	// of a series may have together: each one repeats them.
	maxText = 16 << 20
	// maxWork is for all the rules of an object, in periods and the days they
	// give, and for its time zones. Objects in use need a few thousand.
	maxWork = 1_000_000
	// changeWork is what a change of a time zone costs of it, for each year
	// that times are converted in.
	changeWork = 10

	secondsPerDay = 86_400
	// maxYear is the last one of a calendar.DateValue (and, negative, the
	// first one).
	maxYear = 262_142
)

// firstTime and lastTime are the first and last second there is. Times are
// seconds since the epoch here: that of a wall-clock time is what it would
// be in UTC.
var (
	firstTime = time.Date(-maxYear, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	lastTime  = time.Date(maxYear, 12, 31, 23, 59, 59, 0, time.UTC).Unix()
)

// Occurrence of an event, as the Agenda shows it.
type Occurrence struct {
	// Calendar and Href (the calendar object) are filled in by the caller.
	Calendar string `json:"calendar"`
	Href     string `json:"href"`
	UID      string `json:"uid"`
	// RecurrenceID is the original start, as written, of an occurrence of a
	// series.
	RecurrenceID *string         `json:"recurrenceId"`
	Summary      string          `json:"summary"`
	Location     *string         `json:"location"`
	Description  *string         `json:"description"`
	Start        model.EventTime `json:"start"`
	End          model.EventTime `json:"end"`
	AllDay       bool            `json:"allDay"`
	// Recurring: part of a series (edited as a whole: only its title, place
	// and notes).
	Recurring bool `json:"recurring"`
	// Status is STATUS, lower-cased.
	Status    *string        `json:"status"`
	Organizer *model.Address `json:"organizer"`
	Attendees int            `json:"attendees"`
}

// object is a VCALENDAR with its time zones.
type object struct {
	*calendar.Component
	zones *calendar.Zones
	// changes is how many STANDARD and DAYLIGHT parts the zones have.
	changes int
	// year is the last one a time was converted in.
	year int
	// work is what is left of maxWork.
	work int
}

func calendarOf(roots []*calendar.Component) *calendar.Component {
	i := slices.IndexFunc(roots, func(c *calendar.Component) bool { return c.Name == "VCALENDAR" })
	if i < 0 {
		return nil
	}
	return roots[i]
}

// parseObject is nil when data has no VCALENDAR.
func parseObject(data string) *object {
	cal := calendarOf(calendar.Parse(data))
	if cal == nil {
		return nil
	}
	return newObject(cal)
}

func newObject(cal *calendar.Component) *object {
	o := &object{Component: cal, zones: calendar.ZonesOf(cal), work: maxWork}
	for zone := range cal.ChildrenNamed("VTIMEZONE") {
		o.changes += len(zone.Children)
	}
	return o
}

// eventTime is a value with this TZID. An object can have thousands of
// changes of its time zones, which are gone through again for every year, and
// times in thousands of years: once that is too much work, its zones count as
// not described, and are left to the interface.
func (o *object) eventTime(value calendar.DateValue, tzid string) model.EventTime {
	if year := value.Time.Year(); value.Kind == calendar.KindLocal && tzid != "" && year != o.year {
		o.year = year
		if o.work -= changeWork * o.changes; o.work <= 0 {
			o.zones = new(calendar.Zones)
		}
	}
	return o.zones.EventTime(value, tzid)
}

// instant is a time in milliseconds, and how unsure that is (the zones of a
// day for dates, floating times and zones without a VTIMEZONE).
func (o *object) instant(value calendar.DateValue, tzid string) (ms, margin int64) {
	if utc := o.eventTime(value, tzid).UTC; utc != nil {
		return *utc, 0
	}
	return value.Time.UnixMilli(), ZoneMargin
}

// occurrenceKey is how an occurrence is recognised (EXDATE, RECURRENCE-ID):
// its instant when known, else its wall-clock time.
func (o *object) occurrenceKey(value calendar.DateValue, tzid string) int64 {
	ms, _ := o.instant(value, tzid)
	return ms
}

// recurrenceKey is the key of the occurrence that a changed one replaces;
// false for other events.
func (o *object) recurrenceKey(event *calendar.Component) (int64, bool) {
	value, tzid, ok := calendar.TimeProp(event, "RECURRENCE-ID")
	if !ok {
		return 0, false
	}
	return o.occurrenceKey(value, tzid), true
}

// isSeries reports the event of an object that is not about one occurrence.
func isSeries(c *calendar.Component) bool {
	return c.Name == "VEVENT" && c.Prop("RECURRENCE-ID") == nil
}

// series is an event with its times: one, or many when it repeats.
type series struct {
	*calendar.Component
	object *object
	start  calendar.DateValue
	tzid   string
	// length in seconds, never negative.
	length int64
	// rule is nil without an RRULE.
	rule *rule
	// extra are the RDATEs, sorted.
	extra []int64
}

// seriesOf is nil for an event without a start.
func (o *object) seriesOf(event *calendar.Component) *series {
	start, tzid, ok := calendar.TimeProp(event, "DTSTART")
	if !ok {
		return nil
	}
	s := &series{Component: event, object: o, start: start, tzid: tzid}
	s.length = s.lengthOf()
	if p := event.Prop("RRULE"); p != nil {
		s.rule = ruleOf(p.Value, start.Time)
	}
	for p := range event.PropsNamed("RDATE") {
		for _, date := range p.Dates() {
			at := date.Time.Unix()
			if date.Kind == calendar.KindDate {
				at += s.first() - midnight(s.first())
			}
			s.extra = append(s.extra, at)
		}
	}
	slices.Sort(s.extra)
	return s
}

// first is the start, as wall-clock time.
func (s *series) first() int64 { return s.start.Time.Unix() }

// at is the start of the occurrence at a wall-clock time.
func (s *series) at(wall int64) calendar.DateValue {
	return calendar.DateValue{Kind: s.start.Kind, Time: time.Unix(wall, 0).UTC()}
}

func (s *series) recurring() bool { return s.rule != nil || len(s.extra) > 0 }

// lengthOf is DTEND - DTSTART, DURATION, or a day for dates.
func (s *series) lengthOf() int64 {
	if end, tzid, ok := calendar.TimeProp(s.Component, "DTEND"); ok {
		length := end.Time.Unix() - s.first()
		if end.Kind != s.start.Kind || tzid != s.tzid {
			// It ends in another time zone, like a flight.
			from, to := s.object.eventTime(s.start, s.tzid).UTC, s.object.eventTime(end, tzid).UTC
			if from != nil && to != nil {
				length = (*to - *from) / 1000
			}
		}
		if length >= 0 {
			return length
		}
	}
	if p := s.Prop("DURATION"); p != nil {
		if length, ok := calendar.ParseDuration(p.Value); ok {
			return max(length, 0)
		}
	}
	if s.start.Kind == calendar.KindDate {
		return secondsPerDay
	}
	return 0
}

// rule is an RRULE. What a period (a day, week, month or year) gives is what
// takes accepts.
type rule struct {
	freq     string
	interval int64
	// count is 0 without a COUNT.
	count int64
	until *calendar.DateValue
	// byDay has, for each weekday, bit 0 for every one, 1 to 5 for the nth of
	// the month and 6 to 10 for the nth from its end; nil without a BYDAY.
	byDay *[7]uint16
	// The bits 1 to 31 are for the days of a month, counted from its start and
	// from its end; 0 without a BYMONTHDAY.
	monthDays, monthDaysFromEnd uint32
	// byMonth has the bits 1 to 12; 0 without a BYMONTH.
	byMonth uint16
	// setPos is BYSETPOS: which of the days of a period, from the first (1) or
	// from the last (-1).
	setPos []int
	// shortest and longest are the days a period may have; 0 for a rule that
	// is not expanded.
	shortest, longest int64
}

// ruleOf is nil for a rule without a FREQ.
func ruleOf(value string, start time.Time) *rule {
	parts := calendar.ParseRule(value)
	freq, ok := parts.Get("FREQ")
	if !ok {
		return nil
	}
	number := func(name string) int64 {
		value, _ := parts.Get(name)
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return 0
		}
		return max(n, 0)
	}
	numbers := func(name string, limit int) []int {
		var out []int
		for _, value := range parts.List(name) {
			if n, err := strconv.Atoi(value); err == nil && n != 0 && n >= -limit && n <= limit {
				out = append(out, n)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	r := &rule{
		freq: strings.ToUpper(freq),
		// All of time has fewer days than this.
		interval: min(max(number("INTERVAL"), 1), 1<<28),
		count:    number("COUNT"),
		setPos:   numbers("BYSETPOS", 366),
	}
	if value, ok := parts.Get("UNTIL"); ok {
		if until, ok := calendar.ParseDateValue(value); ok {
			r.until = &until
		}
	}
	switch r.freq {
	case "DAILY":
		r.shortest, r.longest = 1, 1
	case "WEEKLY":
		r.shortest, r.longest = 7, 7
	case "MONTHLY":
		r.shortest, r.longest = 28, 31
	case "YEARLY":
		r.shortest, r.longest = 365, 366
	}
	for _, name := range []string{"BYWEEKNO", "BYYEARDAY"} {
		if _, ok := parts.Get(name); ok {
			r.longest = 0
		}
	}
	for _, value := range parts.List("BYDAY") {
		day, ok := calendar.ParseByDay(value)
		if !ok {
			continue
		}
		if r.byDay == nil {
			r.byDay = &[7]uint16{}
		}
		switch {
		case day.N < -5 || day.N > 5:
			// The 20th Monday, of a year.
			r.longest = 0
		case day.N >= 0:
			r.byDay[day.Weekday] |= 1 << day.N
		default:
			r.byDay[day.Weekday] |= 1 << (5 - day.N)
		}
	}
	for _, n := range numbers("BYMONTHDAY", 31) {
		if n > 0 {
			r.monthDays |= 1 << n
		} else {
			r.monthDaysFromEnd |= 1 << -n
		}
	}
	for _, n := range numbers("BYMONTH", 12) {
		if n > 0 {
			r.byMonth |= 1 << n
		}
	}
	if r.freq == "YEARLY" && r.byMonth == 0 {
		r.byMonth = 1 << start.Month()
	}
	return r
}

func (r *rule) takesMonth(month time.Month) bool { return r.byMonth == 0 || r.byMonth>>month&1 != 0 }

// takesWeekday ignores the ordinals of BYDAY.
func (r *rule) takesWeekday(day time.Weekday) bool { return r.byDay == nil || r.byDay[day] != 0 }

func (r *rule) hasMonthDays() bool { return r.monthDays|r.monthDaysFromEnd != 0 }

// takesMonthDay reports a day (from 1) of a month with this many days.
func (r *rule) takesMonthDay(day, length int) bool {
	return !r.hasMonthDays() || r.monthDays>>day&1 != 0 || r.monthDaysFromEnd>>(length+1-day)&1 != 0
}

// addDays is a time some days later; false outside of the time there is.
func addDays(at, days int64) (int64, bool) {
	if days > 2*lastTime/secondsPerDay {
		return 0, false
	}
	at += days * secondsPerDay
	return at, at >= firstTime && at <= lastTime
}

// midnight before a time.
func midnight(at int64) int64 { return at - (at%secondsPerDay+secondsPerDay)%secondsPerDay }

// month adds the days of a month that the rule takes, start's without a
// BYDAY or BYMONTHDAY.
func (r *rule) month(days []int64, year int64, month time.Month, start time.Time) []int64 {
	if year < -maxYear || year > maxYear {
		return days
	}
	first := time.Date(int(year), month, 1, 0, 0, 0, 0, time.UTC)
	length := first.AddDate(0, 1, -1).Day()
	for day := 1; day <= length; day++ {
		weekday := (first.Weekday() + time.Weekday(day-1)) % 7
		var takes bool
		switch {
		case r.hasMonthDays():
			takes = r.takesMonthDay(day, length) && r.takesWeekday(weekday)
		case r.byDay != nil:
			nth := uint16(1 | 1<<((day-1)/7+1) | 1<<((length-day)/7+6))
			takes = r.byDay[weekday]&nth != 0
		default:
			takes = day == start.Day()
		}
		if takes {
			days = append(days, first.Unix()+int64(day-1)*secondsPerDay)
		}
	}
	return days
}

// period has the days of the kth period that the rule takes, in order.
func (r *rule) period(start time.Time, k int64) []int64 {
	step := k * r.interval
	first := midnight(start.Unix())
	var days []int64
	switch r.freq {
	case "DAILY":
		if at, ok := addDays(first, step); ok {
			day := time.Unix(at, 0).UTC()
			length := day.AddDate(0, 1, -day.Day()).Day()
			if r.takesMonth(day.Month()) && r.takesWeekday(day.Weekday()) && r.takesMonthDay(day.Day(), length) {
				days = append(days, at)
			}
		}
	case "WEEKLY":
		monday := -int64(start.Weekday()+6) % 7
		for i := range int64(7) {
			weekday := time.Weekday((i + 1) % 7)
			if r.byDay == nil && weekday != start.Weekday() || !r.takesWeekday(weekday) {
				continue
			}
			if at, ok := addDays(first, step*7+monday+i); ok && r.takesMonth(time.Unix(at, 0).UTC().Month()) {
				days = append(days, at)
			}
		}
	case "MONTHLY":
		months := int64(start.Year())*12 + int64(start.Month()-1) + step
		year, month := months/12, months%12
		if month < 0 {
			year, month = year-1, month+12
		}
		if month := time.Month(month + 1); r.takesMonth(month) {
			days = r.month(days, year, month, start)
		}
	case "YEARLY":
		for month := time.January; month <= time.December; month++ {
			if r.takesMonth(month) {
				days = r.month(days, int64(start.Year())+step, month, start)
			}
		}
	}
	return days
}

// pick leaves the days of a period that BYSETPOS names.
func (r *rule) pick(days []int64) []int64 {
	if len(r.setPos) == 0 {
		return days
	}
	var picked []int64
	for _, pos := range r.setPos {
		if pos < 0 {
			pos += len(days) + 1
		}
		if pos >= 1 && pos <= len(days) {
			picked = append(picked, days[pos-1])
		}
	}
	slices.Sort(picked)
	return slices.Compact(picked)
}

// firstPeriod is the first one worth following for occurrences from a time,
// for rules without a COUNT (which must be counted from the start).
func (r *rule) firstPeriod(start, from int64) int64 {
	if r.count > 0 || from <= start {
		return 0
	}
	return max((from-start)/secondsPerDay/(r.longest*r.interval)-1, 0)
}

// ruleStarts are the wall-clock starts the rule gives, in order, until to.
// Those before from may be missing. Without a rule, or with one that is not
// expanded, it is the event's own.
func (s *series) ruleStarts(from, to int64) iter.Seq[int64] {
	return func(yield func(int64) bool) {
		r, first := s.rule, s.first()
		if r == nil || r.longest == 0 {
			if first <= to {
				yield(first)
			}
			return
		}
		produced := int64(0)
		k := r.firstPeriod(first, from)
		for range maxPeriods {
			days := r.period(s.start.Time, k)
			if s.object.work -= 1 + len(days); s.object.work <= 0 {
				return
			}
			for _, day := range r.pick(days) {
				at := day + first - midnight(first)
				if at < first {
					continue
				}
				if s.ended(at) || r.count > 0 && produced >= r.count || at > to {
					return
				}
				produced++
				if !yield(at) {
					return
				}
			}
			k++
			// Months and years may have no occurrence (the 31st, 29 February):
			// it is over once a whole period is past the end.
			begins, ok := addDays(first, k*r.interval*r.shortest-r.longest)
			if !ok || begins > to {
				return
			}
		}
	}
}

// ended reports a time after the rule's UNTIL.
func (s *series) ended(at int64) bool {
	until := s.rule.until
	if until == nil {
		return false
	}
	switch until.Kind {
	case calendar.KindDate:
		// That whole day is in it.
		return at >= until.Time.Unix()+secondsPerDay
	case calendar.KindLocal:
		return at > until.Time.Unix()
	}
	return s.object.occurrenceKey(s.at(at), s.tzid) > until.Time.UnixMilli()
}

// starts are all the wall-clock starts, in order and without repeats, until
// to: those of the rule and the extra ones. Those before from may be missing.
func (s *series) starts(from, to int64) iter.Seq[int64] {
	return func(yield func(int64) bool) {
		extra := s.extra
		last := int64(math.MinInt64)
		add := func(at int64) bool {
			if at == last {
				return true
			}
			last = at
			return yield(at)
		}
		for at := range s.ruleStarts(from, to) {
			for len(extra) > 0 && extra[0] < at {
				if !add(extra[0]) {
					return
				}
				extra = extra[1:]
			}
			if !add(at) {
				return
			}
		}
		for _, at := range extra {
			if at > to || !add(at) {
				return
			}
		}
	}
}

// overlaps reports an occurrence that may be between two instants
// (milliseconds).
func (s *series) overlaps(start calendar.DateValue, from, to int64) bool {
	begin, margin := s.object.instant(start, s.tzid)
	return begin-margin < to && begin+max(s.length*1000, 1)+margin > from
}

// show is what the occurrences of the event have in common: one without its
// times.
func (s *series) show(recurring bool) Occurrence {
	out := Occurrence{
		UID:         s.Text("UID"),
		Summary:     s.Text("SUMMARY"),
		Location:    model.Text(s.Text("LOCATION")),
		Description: model.Text(s.Text("DESCRIPTION")),
		AllDay:      s.start.Kind == calendar.KindDate,
		Recurring:   recurring,
		Status:      model.Text(netx.LowerASCII(s.Text("STATUS"))),
		Organizer:   calendar.Organizer(s.Component),
	}
	if value, tzid, ok := calendar.TimeProp(s.Component, "RECURRENCE-ID"); ok {
		out.RecurrenceID = model.Ptr(s.object.eventTime(value, tzid).Local)
	}
	for range s.PropsNamed("ATTENDEE") {
		out.Attendees++
	}
	return out
}

// textSize is about how many bytes show and the time zone take.
func (s *series) textSize() int {
	size := len(s.tzid)
	for _, name := range []string{"UID", "SUMMARY", "LOCATION", "DESCRIPTION", "STATUS", "ORGANIZER"} {
		if p := s.Prop(name); p != nil {
			person, _ := p.Param("CN")
			size += len(p.Value) + len(person)
		}
	}
	return size
}

// occurrence is the one at start, from what show gave.
func (s *series) occurrence(shown Occurrence, start calendar.DateValue) Occurrence {
	shown.Start = s.object.eventTime(start, s.tzid)
	shown.End = s.object.eventTime(start.Add(s.length), s.tzid)
	if shown.Recurring && shown.RecurrenceID == nil {
		shown.RecurrenceID = model.Ptr(shown.Start.Local)
	}
	return shown
}

func isCancelled(event *calendar.Component) bool {
	return netx.LowerASCII(event.Text("STATUS")) == "cancelled"
}

// Occurrences are those of a calendar object between two instants
// (milliseconds), without the cancelled ones; the caller fills in Calendar
// and Href.
func Occurrences(data string, from, to int64) []Occurrence {
	o := parseObject(data)
	if o == nil {
		return nil
	}
	var master *series
	var changed []*calendar.Component
	// skip has the occurrences of the series that are changed or left out.
	skip := map[int64]bool{}
	found := false
	for event := range o.ChildrenNamed("VEVENT") {
		if isSeries(event) {
			if !found && !isCancelled(event) {
				master = o.seriesOf(event)
			}
			found = true
			continue
		}
		changed = append(changed, event)
		if key, ok := o.recurrenceKey(event); ok {
			skip[key] = true
		}
	}
	var out []Occurrence
	switch {
	case master == nil:
	case master.recurring():
		for p := range master.PropsNamed("EXDATE") {
			tzid, _ := p.Param("TZID")
			for _, date := range p.Dates() {
				skip[o.occurrenceKey(date, tzid)] = true
			}
		}
		// In wall-clock time, whatever the zone.
		margin := ZoneMargin/1000 + master.length + 1
		first := max(from/1000, firstTime) - margin
		last := min(to/1000, lastTime) + margin
		shown := master.show(true)
		limit := min(maxOccurrences, max(maxText/max(master.textSize(), 1), 1))
		for wall := range master.starts(first, last) {
			if wall < first {
				continue
			}
			start := master.at(wall)
			if skip[o.occurrenceKey(start, master.tzid)] || !master.overlaps(start, from, to) {
				continue
			}
			out = append(out, master.occurrence(shown, start))
			if len(out) == limit {
				break
			}
		}
	case master.overlaps(master.start, from, to):
		out = append(out, master.occurrence(master.show(len(changed) > 0), master.start))
	}
	for _, event := range changed {
		if s := o.seriesOf(event); s != nil && !isCancelled(event) && s.overlaps(s.start, from, to) {
			out = append(out, s.occurrence(s.show(true), s.start))
		}
	}
	return out
}

// bounds are the UID of an object and when its first occurrence begins and
// the last one ends, in milliseconds; false when it has no event.
func bounds(data string) (uid string, start, end int64, ok bool) {
	o := parseObject(data)
	if o == nil {
		return "", 0, 0, false
	}
	start, end = far, -far
	for event := range o.ChildrenNamed("VEVENT") {
		s := o.seriesOf(event)
		if s == nil {
			continue
		}
		uid = cmp.Or(uid, event.Text("UID"))
		first, last := s.first(), s.first()
		if s.rule != nil && isSeries(event) {
			if s.rule.count == 0 && s.rule.until == nil {
				last = math.MaxInt64
			} else {
				for last = range s.ruleStarts(first, lastTime) {
				}
				if o.work <= 0 {
					last = math.MaxInt64
				}
			}
		}
		if n := len(s.extra); n > 0 {
			first, last = min(first, s.extra[0]), max(last, s.extra[n-1])
		}
		begins, margin := o.instant(s.at(first), s.tzid)
		start = min(start, begins-margin)
		if last == math.MaxInt64 {
			end = far
			continue
		}
		ends, margin := o.instant(s.at(last), s.tzid)
		end = max(end, ends+max(s.length*1000, 1)+margin)
	}
	return uid, start, max(end, start+1), uid != ""
}

// EventRow is a calendar object as the store keeps it: with its UID and the
// bounds of all its occurrences. It is nil when data has no event.
func EventRow(calendar, href string, etag *string, data string) *store.EventRow {
	uid, start, end, ok := bounds(data)
	if !ok {
		return nil
	}
	return &store.EventRow{Href: href, Calendar: calendar, ETag: etag, UID: uid, Data: data, StartMs: start, EndMs: end}
}

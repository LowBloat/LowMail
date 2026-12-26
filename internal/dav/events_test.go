package dav

import (
	"encoding/json/v2"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/model"
)

const zone = "BEGIN:VTIMEZONE\r\nTZID:America/Sao_Paulo\r\nBEGIN:STANDARD\r\nTZOFFSETFROM:-0300\r\nTZOFFSETTO:-0300\r\nDTSTART:19700101T000000\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\n"

func ms(t *testing.T, text string) int64 {
	t.Helper()
	at, err := time.Parse("2006-01-02T15:04:05", text)
	if err != nil {
		if at, err = time.Parse(time.DateOnly, text); err != nil {
			t.Fatal(err)
		}
	}
	return at.UnixMilli()
}

// ics is a calendar object with these lines (separated by LF).
func ics(body string) string {
	return strings.ReplaceAll("BEGIN:VCALENDAR\nVERSION:2.0\n"+strings.ReplaceAll(body, "\r\n", "\n")+"END:VCALENDAR\n", "\n", "\r\n")
}

// series is an event at 10:00 UTC with these lines.
func seriesFrom(day, lines string) string {
	return ics("BEGIN:VEVENT\nUID:s\nDTSTART:" + day + "T100000Z\n" + lines + "\nEND:VEVENT\n")
}

// days are the occurrences' starts, as 0102 for those at 10:00.
func days(occurrences []Occurrence) string {
	var out []string
	for _, o := range occurrences {
		day, _ := strings.CutSuffix(o.Start.Local, "T10:00:00")
		out = append(out, strings.ReplaceAll(day[5:], "-", ""))
	}
	return strings.Join(out, " ")
}

func TestSingleEvents(t *testing.T) {
	data := ics("BEGIN:VEVENT\nUID:a\nDTSTART:20261210T170000Z\nDTEND:20261210T180000Z\nSUMMARY:Call\nEND:VEVENT\n")
	occ := Occurrences(data, ms(t, "2026-12-01"), ms(t, "2026-12-31"))
	if len(occ) != 1 || *occ[0].Start.UTC != ms(t, "2026-12-10T17:00:00") || occ[0].Recurring || occ[0].RecurrenceID != nil {
		t.Fatalf("%+v", occ)
	}
	if occ := Occurrences(data, ms(t, "2026-12-11"), ms(t, "2026-12-31")); len(occ) != 0 {
		t.Fatalf("%+v", occ)
	}
	allDay := ics("BEGIN:VEVENT\nUID:b\nDTSTART;VALUE=DATE:20261224\nDTEND;VALUE=DATE:20261226\nSUMMARY:Feriado\nEND:VEVENT\n")
	occ = Occurrences(allDay, ms(t, "2026-12-25"), ms(t, "2026-12-25T01:00:00"))
	if len(occ) != 1 || !occ[0].AllDay || occ[0].Start.Local != "2026-12-24" || occ[0].End.Local != "2026-12-26" {
		t.Fatalf("%+v", occ)
	}
	row := EventRow("cal", "href", model.Ptr("1"), allDay)
	if row == nil || row.UID != "b" || row.Href != "href" || row.Calendar != "cal" || row.Data != allDay || *row.ETag != "1" ||
		row.StartMs != ms(t, "2026-12-24")-ZoneMargin || row.EndMs != ms(t, "2026-12-26")+ZoneMargin {
		t.Fatalf("%+v", row)
	}
	for _, data := range []string{"", "junk", ics(""), ics("BEGIN:VTODO\nUID:x\nEND:VTODO\n"), ics("BEGIN:VEVENT\nUID:x\nEND:VEVENT\n"),
		ics("BEGIN:VEVENT\nDTSTART:20261210T170000Z\nEND:VEVENT\n")} {
		if row := EventRow("", "", nil, data); row != nil {
			t.Errorf("%q: %+v", data, row)
		}
	}
	// It ends in another time zone, before it starts by the clock.
	flight := ics(zone + "BEGIN:VEVENT\nUID:f\nDTSTART:20261210T100000Z\nDTEND;TZID=America/Sao_Paulo:20261210T090000\nEND:VEVENT\n")
	if occ := Occurrences(flight, ms(t, "2026-12-10"), ms(t, "2026-12-11")); *occ[0].End.UTC != ms(t, "2026-12-10T12:00:00") {
		t.Fatalf("%+v", occ[0].End)
	}
}

func TestOccurrenceJSON(t *testing.T) {
	data := ics("BEGIN:VEVENT\nUID:a\nDTSTART:20261210T170000Z\nSUMMARY:Call\nSTATUS:TENTATIVE\nORGANIZER;CN=Boss:mailto:boss@example.com\n" +
		"ATTENDEE:mailto:a@b.c\nATTENDEE:mailto:d@e.f\nEND:VEVENT\n")
	got, err := json.Marshal(Occurrences(data, ms(t, "2026-12-01"), ms(t, "2026-12-31"))[0])
	want := `{"calendar":"","href":"","uid":"a","recurrenceId":null,"summary":"Call","location":null,"description":null,` +
		`"start":{"utc":1796922000000,"local":"2026-12-10T17:00:00","tz":"UTC","allDay":false},"end":{"utc":1796922000000,"local":"2026-12-10T17:00:00","tz":"UTC","allDay":false},` +
		`"allDay":false,"recurring":false,"status":"tentative","organizer":{"name":"Boss","email":"boss@example.com"},"attendees":2}`
	if err != nil || string(got) != want {
		t.Fatalf("%v\n got %s\nwant %s", err, got, want)
	}
}

func TestWeeklyRuleWithExceptionsInAZone(t *testing.T) {
	data := ics(zone + `BEGIN:VEVENT
UID:w
DTSTART;TZID=America/Sao_Paulo:20261201T093000
DURATION:PT15M
RRULE:FREQ=WEEKLY;BYDAY=TU,TH;COUNT=6
EXDATE;TZID=America/Sao_Paulo:20261208T093000
SUMMARY:Daily
END:VEVENT
BEGIN:VEVENT
UID:w
RECURRENCE-ID;TZID=America/Sao_Paulo:20261210T093000
DTSTART;TZID=America/Sao_Paulo:20261210T110000
DTEND;TZID=America/Sao_Paulo:20261210T113000
SUMMARY:Daily (moved)
END:VEVENT
`)
	occ := Occurrences(data, ms(t, "2026-11-01"), ms(t, "2027-02-01"))
	var got []string
	for _, o := range occ {
		got = append(got, o.Start.Local+" "+o.Summary)
		if !o.Recurring {
			t.Errorf("%s is not recurring", o.Start.Local)
		}
	}
	// Tue 1, Thu 3, (Tue 8 excluded), Thu 10 moved, Tue 15, Thu 17: six counted.
	equal(t, got, []string{"2026-12-01T09:30:00 Daily", "2026-12-03T09:30:00 Daily", "2026-12-15T09:30:00 Daily", "2026-12-17T09:30:00 Daily",
		"2026-12-10T11:00:00 Daily (moved)"}, "occurrences")
	if *occ[0].Start.UTC != ms(t, "2026-12-01T12:30:00") || occ[0].End.Local != "2026-12-01T09:45:00" {
		t.Fatalf("%+v", occ[0])
	}
	if *occ[1].RecurrenceID != "2026-12-03T09:30:00" || *occ[4].RecurrenceID != "2026-12-10T09:30:00" {
		t.Fatalf("%s, %s", *occ[1].RecurrenceID, *occ[4].RecurrenceID)
	}
	if row := EventRow("", "", nil, data); row.StartMs != ms(t, "2026-12-01T12:30:00") || row.EndMs != ms(t, "2026-12-17T12:45:00") {
		t.Fatalf("%+v", row)
	}
	// The occurrences that stay when the event itself is cancelled.
	cancelled := strings.Replace(data, "SUMMARY:Daily\r\n", "STATUS:CANCELLED\r\n", 1)
	if occ := Occurrences(cancelled, ms(t, "2026-11-01"), ms(t, "2027-02-01")); len(occ) != 1 || occ[0].Summary != "Daily (moved)" {
		t.Fatalf("%+v", occ)
	}
}

func TestRules(t *testing.T) {
	for _, c := range []struct{ start, lines, from, to, want string }{
		// Months without a 31st are skipped (RFC 5545).
		{"20260131", "RRULE:FREQ=MONTHLY", "2026-02-01", "2026-06-01", "0331 0531"},
		{"20260130", "RRULE:FREQ=MONTHLY;BYDAY=-1FR;UNTIL=20260430T000000Z", "2026-01-01", "2027-01-01", "0130 0227 0327 0424"},
		{"20000229", "RRULE:FREQ=YEARLY", "2026-01-01", "2033-01-01", "0229 0229"},
		{"20100101", "RRULE:FREQ=DAILY;INTERVAL=2", "2026-12-01", "2026-12-07", "1201 1203 1205"},
		{"20260105", "RRULE:FREQ=DAILY;UNTIL=20260107", "2026-01-01", "2026-02-01", "0105 0106 0107"},
		{"20260105", "RRULE:FREQ=DAILY;UNTIL=20260107T095959Z", "2026-01-01", "2026-02-01", "0105 0106"},
		{"20260105", "RRULE:FREQ=DAILY;COUNT=2\nRDATE:20260103T100000Z,20260106T100000Z,20260201T100000Z", "2026-01-01", "2026-03-01", "0103 0105 0106 0201"},
		{"20260105", "RDATE:20260107T100000Z", "2026-01-01", "2026-02-01", "0105 0107"},
		{"20260131", "RRULE:FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1;COUNT=3", "2026-01-01", "2027-01-01", "0227 0331 0430"},
		{"20260101", "RRULE:FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=1,2;COUNT=4", "2026-01-01", "2027-01-01", "0101 0102 0202 0203"},
		{"20260101", "RRULE:FREQ=MONTHLY;BYMONTHDAY=-1,15;BYMONTH=1,2", "2026-01-01", "2026-12-31", "0115 0131 0215 0228"},
		{"20261126", "RRULE:FREQ=YEARLY;BYMONTH=11;BYDAY=4TH", "2026-01-01", "2029-01-01", "1126 1125 1123"},
		{"20260105", "RRULE:FREQ=WEEKLY;INTERVAL=2;BYDAY=WE,MO", "2026-01-01", "2026-02-01", "0105 0107 0119 0121"},
		// Not expanded: only the first one.
		{"20260105", "RRULE:FREQ=YEARLY;BYWEEKNO=2;BYDAY=MO", "2026-01-01", "2027-01-01", "0105"},
		{"20260105", "RRULE:FREQ=YEARLY;BYYEARDAY=5,20", "2026-01-01", "2027-01-01", "0105"},
		{"20260518", "RRULE:FREQ=YEARLY;BYDAY=20MO", "2026-01-01", "2027-12-31", "0518"},
		{"20260105", "RRULE:FREQ=HOURLY", "2026-01-01", "2026-02-01", "0105"},
		// Nonsense counts as missing.
		{"20260105", "RRULE:FREQ=DAILY;INTERVAL=-1;COUNT=x;BYDAY=XX;UNTIL=soon", "2026-01-01", "2026-01-08", "0105 0106 0107"},
		{"20260105", "RRULE:INTERVAL=2", "2026-01-01", "2026-02-01", "0105"},
	} {
		if got := days(Occurrences(seriesFrom(c.start, c.lines), ms(t, c.from), ms(t, c.to))); got != c.want {
			t.Errorf("%s %s\n got %s\nwant %s", c.start, c.lines, got, c.want)
		}
	}
	if row := EventRow("", "", nil, seriesFrom("20260131", "RRULE:FREQ=MONTHLY")); row.EndMs != far {
		t.Errorf("an endless series ends: %+v", row)
	}
	if row := EventRow("", "", nil, seriesFrom("20260105", "RRULE:FREQ=DAILY;COUNT=2\nRDATE:20260101T100000Z,20260201T100000Z")); row.StartMs != ms(t, "2026-01-01T10:00:00") || row.EndMs != ms(t, "2026-02-01T10:00:00")+1 {
		t.Errorf("%+v", row)
	}
}

// Rules and dates made to take forever or to overflow.
func TestHostileEvents(t *testing.T) {
	var rules []string
	for _, freq := range []string{"DAILY", "WEEKLY", "MONTHLY", "YEARLY"} {
		for _, more := range []string{
			"INTERVAL=9223372036854775807", "INTERVAL=9000000000000", "INTERVAL=99999999999999999999", "COUNT=9223372036854775807",
			"BYMONTH=2;BYMONTHDAY=30", "BYMONTH=2;BYMONTHDAY=30;COUNT=5", "BYSETPOS=300", "UNTIL=99991231T235959Z", "UNTIL=00010101",
			"COUNT=9999999;BYMONTHDAY=1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21,22,23,24,25,26,27,28,29,30,31;BYMONTH=1,2,3,4,5,6,7,8,9,10,11,12",
		} {
			rules = append(rules, "RRULE:FREQ="+freq+";"+more)
		}
	}
	rules = append(rules, "DURATION:P99999999999W\nRRULE:FREQ=DAILY", "DTEND:99991231T235959Z\nRRULE:FREQ=DAILY",
		"RRULE:FREQ=DAILY\nEXDATE:"+strings.Repeat("20260105T100000Z,", 50_000), "RDATE:"+strings.Repeat("20260105T100000Z,", 50_000))
	begin := time.Now()
	starts := []string{"20260105", "00000101", "99991231"}
	for i, rule := range rules {
		data := seriesFrom(starts[i%3], rule)
		EventRow("", "", nil, data)
		for _, r := range [][2]int64{{math.MinInt64, math.MaxInt64}, {ms(t, "2026-12-01"), ms(t, "2027-01-01")}, {math.MaxInt64, math.MinInt64}} {
			if n := len(Occurrences(data, r[0], r[1])); n > maxOccurrences {
				t.Fatalf("%.80s: %d occurrences", rule, n)
			}
		}
	}
	// Many series in one object share the limit.
	var many strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&many, "BEGIN:VEVENT\nUID:%d\nDTSTART:20260105T100000Z\nRRULE:FREQ=DAILY;COUNT=9999999\nEND:VEVENT\n", i)
	}
	if row := EventRow("", "", nil, ics(many.String())); row.EndMs != far {
		t.Fatalf("%+v", row)
	}
	if spent := time.Since(begin); spent > 20*time.Second {
		t.Fatalf("took %v", spent)
	}
}

// Every year costs a pass over all the changes of a time zone.
func TestHostileZones(t *testing.T) {
	var changes strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&changes, "BEGIN:STANDARD\nDTSTART:%d0101T000000\nTZOFFSETFROM:-0300\nTZOFFSETTO:-0%d00\nRRULE:FREQ=YEARLY\nEND:STANDARD\n", 1600+i%400, i%9)
	}
	hostile := "BEGIN:VTIMEZONE\nTZID:X\n" + changes.String() + "END:VTIMEZONE\n"
	begin := time.Now()
	data := ics(hostile + "BEGIN:VEVENT\nUID:z\nDTSTART;TZID=X:20260101T100000\nRRULE:FREQ=YEARLY;UNTIL=99991231T000000Z\nEND:VEVENT\n")
	if row := EventRow("", "", nil, data); row.StartMs > ms(t, "2026-01-02") || row.EndMs != far {
		t.Fatalf("%+v", row)
	}
	occurrences := Occurrences(data, ms(t, "2026-01-01"), ms(t, "2028-01-01"))
	if len(occurrences) != 2 || occurrences[0].Start.UTC == nil || occurrences[1].Start.Local != "2027-01-01T10:00:00" {
		t.Fatalf("%+v", occurrences)
	}
	Occurrences(data, math.MinInt64, math.MaxInt64)
	var moved strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&moved, "BEGIN:VEVENT\nRECURRENCE-ID;TZID=X:%d0105T100000\nDTSTART;TZID=X:%d0105T100000\nEND:VEVENT\n", 1000+i, 1000+i)
	}
	data = ics("BEGIN:VTIMEZONE\nTZID:X\n" + strings.Join(strings.SplitAfter(changes.String(), "END:STANDARD\n")[:1000], "") + "END:VTIMEZONE\n" + moved.String())
	if merged, ok := MergeOccurrences(data, data); !ok || strings.Count(merged, "BEGIN:VEVENT") != 2000 {
		t.Fatalf("%v, %d events", ok, strings.Count(merged, "BEGIN:VEVENT"))
	}
	if spent := time.Since(begin); spent > 20*time.Second {
		t.Fatalf("took %v", spent)
	}
}

// Each occurrence repeats the texts of its series.
func TestOccurrencesWithLongTexts(t *testing.T) {
	from, to := ms(t, "2026-01-01"), ms(t, "2126-01-01")
	for size, want := range map[int]int{1000: maxOccurrences, 1 << 20: 15, maxText + 1: 1} {
		text := strings.Repeat("x", size)
		occurrences := Occurrences(seriesFrom("20260105", "RRULE:FREQ=DAILY\nDESCRIPTION:"+text), from, to)
		if len(occurrences) != want {
			t.Fatalf("%d bytes: %d occurrences, want %d", size, len(occurrences), want)
		}
		if last := occurrences[len(occurrences)-1]; model.Str(last.Description) != text || !last.Recurring {
			t.Fatalf("%d bytes: not all of the text", size)
		}
	}
}

func FuzzEvents(f *testing.F) {
	f.Add(seriesFrom("20260105", "RRULE:FREQ=MONTHLY;BYDAY=-1FR;BYSETPOS=1;COUNT=9\nEXDATE:20260130T100000Z\nRDATE:20260110T100000Z"), int64(0), int64(1<<41))
	f.Add(ics(zone+"BEGIN:VEVENT\nUID:w\nDTSTART;TZID=America/Sao_Paulo:20261201T093000\nDURATION:PT15M\nRRULE:FREQ=WEEKLY;BYDAY=TU,TH\nEND:VEVENT\n"), int64(-1<<62), int64(1<<62))
	f.Fuzz(func(t *testing.T, data string, from, to int64) {
		occ := Occurrences(data, from, to)
		row := EventRow("", "", nil, data)
		if row == nil {
			return
		}
		if row.StartMs >= row.EndMs {
			t.Fatalf("%+v", row)
		}
		// The store finds every object with occurrences in a range.
		if len(occ) > 0 && (row.StartMs >= to || row.EndMs <= from) {
			t.Fatalf("%+v has %+v", row, occ[0])
		}
		if edited, err := EditEvent(data, EventInput{Summary: "x", AllDay: true, Start: "2026-01-01", End: "2026-01-01"}, time.Now()); err == nil {
			if edited == "" {
				t.Fatal("nothing left")
			}
		}
		MergeOccurrences(data, data)
	})
}

func TestOccurrencesAreInOrder(t *testing.T) {
	occ := Occurrences(seriesFrom("20260105", "RRULE:FREQ=WEEKLY;BYDAY=SU,FR,MO\nRDATE:20260108T120000Z,20260108T120000Z"), ms(t, "2026-01-01"), ms(t, "2026-03-01"))
	starts := func(o Occurrence) int64 { return *o.Start.UTC }
	if !slices.IsSortedFunc(occ, func(a, b Occurrence) int { return int(starts(a) - starts(b)) }) || len(occ) != 24 {
		t.Fatalf("%d: %s", len(occ), days(occ))
	}
}

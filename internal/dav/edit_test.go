package dav

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/calendar"
	"github.com/LowBloat/LowMail/internal/model"
)

var today = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func TestNewAndEditedEvents(t *testing.T) {
	in := EventInput{
		Summary: "Café, conversa; ideias", Location: "Sala 2", Start: "2026-12-10T17:00:00.000Z", End: "2026-12-10T15:00:00-03:00",
	}
	data, err := NewEvent("abc-123-xyz", in, today)
	want := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//LowBloat//LowMail//EN\r\nCALSCALE:GREGORIAN\r\nBEGIN:VEVENT\r\nUID:abc-123-xyz\r\n" +
		"DTSTAMP:20261207T120000Z\r\nCREATED:20261207T120000Z\r\nLAST-MODIFIED:20261207T120000Z\r\nSEQUENCE:0\r\n" +
		"DTSTART:20261210T170000Z\r\nDTEND:20261210T180000Z\r\nSUMMARY:Café\\, conversa\\; ideias\r\nLOCATION:Sala 2\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	if err != nil || data != want {
		t.Fatalf("%v\n got %q\nwant %q", err, data, want)
	}
	allDay := in
	allDay.AllDay, allDay.Start, allDay.End, allDay.Location = true, "2026-12-11", "2026-12-12", " "
	edited, err := EditEvent(strings.Replace(data, "SEQUENCE:0", "X-KEPT:1\r\nSEQUENCE:0\r\nDURATION:PT1H", 1), allDay, today.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"SEQUENCE:1", "DTSTART;VALUE=DATE:20261211", "DTEND;VALUE=DATE:20261213", "X-KEPT:1", "LAST-MODIFIED:20261207T130000Z", "CREATED:20261207T120000Z"} {
		if strings.Count(edited, "\r\n"+line+"\r\n") != 1 {
			t.Errorf("no %s in %s", line, edited)
		}
	}
	if strings.Contains(edited, "LOCATION") || strings.Contains(edited, "DURATION") {
		t.Errorf("left: %s", edited)
	}

	long, err := NewEvent("x", EventInput{Summary: strings.Repeat("é", 600), Description: strings.Repeat("d", 30_000), AllDay: true, Start: "2026-12-11", End: "2026-12-11"}, today)
	if err != nil {
		t.Fatal(err)
	}
	event := calendar.MainEvent(calendar.Parse(long)[0])
	if len(event.Text("SUMMARY")) != 1000 || len(event.Text("DESCRIPTION")) != 20_000 {
		t.Fatalf("%d, %d", len(event.Text("SUMMARY")), len(event.Text("DESCRIPTION")))
	}

	for _, c := range []struct {
		change func(*EventInput)
		text   string
	}{
		{func(in *EventInput) { in.End = "2026-12-09T00:00:00Z" }, "ends before"},
		{func(in *EventInput) { in.End = "2026-12-10" }, "valid start and end"},
		{func(in *EventInput) { in.Start = "" }, "valid start and end"},
		{func(in *EventInput) { in.AllDay = true }, "valid start and end"},
		{func(in *EventInput) { in.Summary = " " }, "title"},
	} {
		in := in
		c.change(&in)
		_, err := NewEvent("x", in, today)
		wantError(t, err, apperr.Invalid, c.text)
		_, err = EditEvent(data, in, today)
		wantError(t, err, apperr.Invalid, c.text)
	}
	for _, data := range []string{"", "junk", ics("BEGIN:VTODO\nEND:VTODO\n")} {
		_, err := EditEvent(data, in, today)
		wantError(t, err, apperr.Invalid, "cannot be read")
	}
}

func TestASeriesKeepsItsTimes(t *testing.T) {
	in := EventInput{Summary: "New", Start: "not", End: "read"}
	for _, line := range []string{"RRULE:FREQ=DAILY", "RDATE:20260107T100000Z"} {
		edited, err := EditEvent(seriesFrom("20260105", line), in, today)
		if err != nil || !strings.Contains(edited, "DTSTART:20260105T100000Z") || !strings.Contains(edited, "SUMMARY:New") || !strings.Contains(edited, line) {
			t.Errorf("%v: %s", err, edited)
		}
	}
}

const invitation = "METHOD:REQUEST\n" + zone + `BEGIN:VEVENT
UID:inv
DTSTART;TZID=America/Sao_Paulo:20261201T100000
RRULE:FREQ=DAILY;COUNT=5
ORGANIZER:mailto:Boss@example.com
ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:Alice@lowmail.test
ATTENDEE;PARTSTAT=ACCEPTED:mailto:bob@example.com
END:VEVENT
BEGIN:X-OTHER
END:X-OTHER
`

func isAlice(email string) bool { return strings.EqualFold(email, "alice@lowmail.test") }

func parseOne(t *testing.T, body string) *calendar.Component {
	t.Helper()
	roots := calendar.Parse(ics(body))
	if len(roots) != 1 {
		t.Fatalf("%d components", len(roots))
	}
	return roots[0]
}

func TestInvitations(t *testing.T) {
	invite := parseOne(t, invitation)
	before := calendar.Write(invite)
	data := FromInvitation(invite, isAlice, model.PartAccepted)
	if strings.Contains(data, "METHOD") || strings.Contains(data, "X-OTHER") || strings.Contains(data, "RSVP") ||
		!strings.Contains(data, "ATTENDEE;PARTSTAT=ACCEPTED:mailto:Alice@lowmail.test") || !strings.Contains(data, "VTIMEZONE") {
		t.Fatal(data)
	}
	if calendar.Write(invite) != before {
		t.Fatal("the invitation itself was changed")
	}
	if n := len(Occurrences(data, ms(t, "2026-11-01"), ms(t, "2027-01-01"))); n != 5 {
		t.Fatalf("%d occurrences", n)
	}
	if data := FromInvitation(invite, isAlice, ""); !strings.Contains(data, "NEEDS-ACTION") || strings.Contains(data, "METHOD") {
		t.Fatal(data)
	}
	for _, c := range []struct {
		data string
		who  *model.Address
		want bool
	}{
		{data, &model.Address{Email: "boss@EXAMPLE.com"}, true},
		{data, &model.Address{Email: "alice@lowmail.test"}, false},
		{data, nil, false},
		{seriesFrom("20260105", "SUMMARY:mine"), &model.Address{}, false},
		{"junk", &model.Address{}, false},
	} {
		if IsOrganizer(c.data, c.who) != c.want {
			t.Errorf("%+v: not %v", c.who, c.want)
		}
	}
}

func TestCancellationsAndMovedOccurrences(t *testing.T) {
	stored := FromInvitation(parseOne(t, invitation), isAlice, model.PartAccepted)
	in := func(data string) []string {
		var out []string
		for _, o := range Occurrences(data, ms(t, "2026-11-01"), ms(t, "2027-01-01")) {
			out = append(out, o.Start.Local)
		}
		return out
	}
	one := parseOne(t, "METHOD:CANCEL\nBEGIN:VEVENT\nUID:inv\nRECURRENCE-ID;RANGE=THISANDFUTURE:20261203T130000Z\nSTATUS:CANCELLED\nEND:VEVENT\n")
	after, ok := ApplyCancel(stored, one)
	if !ok || !strings.Contains(after, "\r\nEXDATE:20261203T130000Z\r\n") {
		t.Fatalf("%v: %s", ok, after)
	}
	equal(t, in(after), []string{"2026-12-01T10:00:00", "2026-12-02T10:00:00", "2026-12-04T10:00:00", "2026-12-05T10:00:00"}, "left")
	if one.Children[0].Prop("EXDATE") != nil || !strings.Contains(calendar.Write(one), "RANGE") {
		t.Fatal("the cancellation itself was changed")
	}
	if _, ok := ApplyCancel(stored, parseOne(t, "METHOD:CANCEL\nBEGIN:VEVENT\nUID:inv\nSTATUS:CANCELLED\nEND:VEVENT\n")); ok {
		t.Fatal("the whole event must go")
	}

	moved := ics(zone + "BEGIN:VEVENT\nUID:inv\nRECURRENCE-ID;TZID=America/Sao_Paulo:20261202T100000\nDTSTART;TZID=America/Sao_Paulo:20261202T160000\nSUMMARY:Later\nEND:VEVENT\n")
	merged, ok := MergeOccurrences(stored, moved)
	if !ok {
		t.Fatal("not merged")
	}
	// Moved once more: it replaces the first one.
	merged, ok = MergeOccurrences(merged, strings.Replace(moved, "T160000", "T170000", 1))
	want := []string{"2026-12-01T10:00:00", "2026-12-03T10:00:00", "2026-12-04T10:00:00", "2026-12-05T10:00:00", "2026-12-02T17:00:00"}
	equal(t, in(merged), want, "merged")
	if !ok || strings.Count(merged, "BEGIN:VTIMEZONE") != 1 {
		t.Fatal(merged)
	}
	// An invitation to one occurrence, without the series.
	alone := parseOne(t, "BEGIN:VEVENT\nUID:inv\nRECURRENCE-ID;TZID=America/Sao_Paulo:20261202T100000\nEND:VEVENT\n"+zone)
	if _, ok := ApplyCancel(moved, alone); ok {
		t.Fatal("nothing of it is left")
	}
	for _, c := range [][2]string{{"junk", moved}, {stored, "junk"}} {
		if _, ok := MergeOccurrences(c[0], c[1]); ok {
			t.Errorf("merged %q into %q", c[1], c[0])
		}
	}
}

// Some senders use time zones they do not describe: the stored object has them.
func TestOccurrencesInAnUndescribedZone(t *testing.T) {
	stored := FromInvitation(parseOne(t, invitation), isAlice, model.PartAccepted)
	const change = "BEGIN:VEVENT\nUID:inv\nRECURRENCE-ID;TZID=America/Sao_Paulo:20261202T100000\nDTSTART;TZID=America/Sao_Paulo:20261202T160000\nSUMMARY:%s\nEND:VEVENT\n"
	first := ics(fmt.Sprintf(change, "First"))
	merged, ok := MergeOccurrences(stored, first)
	if !ok || strings.Count(merged, "SUMMARY:First") != 1 {
		t.Fatalf("%v: %s", ok, merged)
	}
	// Of two for the same occurrence the last one stays, in place of the old.
	merged, ok = MergeOccurrences(merged, ics(fmt.Sprintf(change, "Second")+fmt.Sprintf(change, "Third")))
	if !ok || strings.Contains(merged, "First") || strings.Contains(merged, "Second") || strings.Count(merged, "SUMMARY:Third") != 1 {
		t.Fatalf("%v: %s", ok, merged)
	}
	after, ok := ApplyCancel(merged, parseOne(t, "METHOD:CANCEL\n"+fmt.Sprintf(change, "Off")))
	if !ok || strings.Contains(after, "RECURRENCE-ID") {
		t.Fatalf("%v: %s", ok, after)
	}
	for _, o := range Occurrences(after, ms(t, "2026-11-01"), ms(t, "2027-01-01")) {
		if strings.HasPrefix(o.Start.Local, "2026-12-02") {
			t.Fatalf("still there: %+v", o)
		}
	}
}

func TestFileName(t *testing.T) {
	for uid, want := range map[string]string{
		"roadmap-q1.seed@acme.com.br": "roadmap-q1.seedacme.com.br",
		"../../../etc/passwd":         "etcpasswd",
		strings.Repeat("a", 200):      strings.Repeat("a", 100),
	} {
		if got := FileName(uid); got != want {
			t.Errorf("%s: %s", uid, got)
		}
	}
	for _, uid := range []string{"", "inv", "..........", "çççççççççç"} {
		if got := FileName(uid); len(got) != 36 || got == FileName(uid) {
			t.Errorf("%q: %q is no id of its own", uid, got)
		}
	}
}

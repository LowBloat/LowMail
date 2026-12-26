package calendar

import (
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
)

var google = strings.ReplaceAll(`BEGIN:VCALENDAR
PRODID:-//Google Inc//Google Calendar 70.9054//EN
VERSION:2.0
CALSCALE:GREGORIAN
METHOD:REQUEST
BEGIN:VTIMEZONE
TZID:America/New_York
X-LIC-LOCATION:America/New_York
BEGIN:DAYLIGHT
TZOFFSETFROM:-0500
TZOFFSETTO:-0400
TZNAME:EDT
DTSTART:19700308T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=2SU
END:DAYLIGHT
BEGIN:STANDARD
TZOFFSETFROM:-0400
TZOFFSETTO:-0500
TZNAME:EST
DTSTART:19701101T020000
RRULE:FREQ=YEARLY;BYMONTH=11;BYDAY=1SU
END:STANDARD
END:VTIMEZONE
BEGIN:VEVENT
DTSTART;TZID=America/New_York:20260715T100000
DTEND;TZID=America/New_York:20260715T113000
DTSTAMP:20260701T120000Z
ORGANIZER;CN="Souza, Ana":mailto:ana@example.com
UID:abc123@google.com
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=ACCEPTED;CN=Ana:mailto:ana@example.com
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=NEEDS-ACTION;RSVP=
 TRUE;CN=Alice;X-NUM-GUESTS=0:
	mailto:alice@lowmail.test
ATTENDEE;ROLE=OPT-PARTICIPANT;PARTSTAT=TENTATIVE:mailto:bob@example.com
SEQUENCE:2
SUMMARY:Planejamento\, Q3\; sala 2
LOCATION:Sala 2\, 3º andar
DESCRIPTION:Pauta:\n- metas\n- prazos
STATUS:CONFIRMED
RRULE:FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,WE;UNTIL=20261231T235959Z
BEGIN:VALARM
ACTION:DISPLAY
TRIGGER:-PT10M
END:VALARM
END:VEVENT
END:VCALENDAR
`, "\n", "\r\n")

// event is a VCALENDAR with one event with these lines.
func event(lines ...string) string {
	return "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
}

func first(t *testing.T, text string) *model.Invite {
	t.Helper()
	invite := InviteFrom(Parse(text)[0], "2")
	if invite == nil {
		t.Fatalf("no event in %q", text)
	}
	return invite
}

func ms(s string) *int64 { return model.Ptr(at(s).UnixMilli()) }

func TestInvite(t *testing.T) {
	got := first(t, google)
	want := &model.Invite{
		Part: "2", Method: model.MethodRequest, UID: "abc123@google.com", Sequence: 2,
		Summary:     "Planejamento, Q3; sala 2",
		Location:    model.Ptr("Sala 2, 3º andar"),
		Description: model.Ptr("Pauta:\n- metas\n- prazos"),
		// 10:00 EDT is 14:00 UTC.
		Start:     &model.EventTime{UTC: ms("2026-07-15T14:00:00"), Local: "2026-07-15T10:00:00", TZ: model.Ptr("America/New_York")},
		End:       &model.EventTime{UTC: ms("2026-07-15T15:30:00"), Local: "2026-07-15T11:30:00", TZ: model.Ptr("America/New_York")},
		Status:    model.Ptr("confirmed"),
		Organizer: &model.Address{Name: model.Ptr("Souza, Ana"), Email: "ana@example.com"},
		Attendees: []model.Attendee{
			{Name: model.Ptr("Ana"), Email: "ana@example.com", Status: model.PartAccepted, Role: model.RoleRequired},
			{Name: model.Ptr("Alice"), Email: "alice@lowmail.test", Status: model.PartNeedsAction, Role: model.RoleRequired},
			{Email: "bob@example.com", Status: model.PartTentative, Role: model.RoleOptional},
		},
		Recurrence: &model.Recurrence{
			Freq: "weekly", Interval: 2, Until: model.Ptr("2026-12-31"), ByDay: []string{"MO", "WE"},
			Rule: "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,WE;UNTIL=20261231T235959Z",
		},
	}
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		t.Errorf("\n got %s\nwant %s", g, w)
	}
}

func TestDatesAndFloatingTimes(t *testing.T) {
	date := func(s string) *model.EventTime { return &model.EventTime{Local: s, AllDay: true} }
	utc := func(s string) *model.EventTime {
		return &model.EventTime{UTC: ms(s), Local: s, TZ: model.Ptr("UTC")}
	}
	zoned := func(s, tz string) *model.EventTime { return &model.EventTime{Local: s, TZ: &tz} }
	floating := &model.EventTime{Local: "2026-12-01T09:00:00"}
	for _, c := range []struct {
		lines      []string
		start, end *model.EventTime
	}{
		{[]string{"DTSTART;VALUE=DATE:20261224", "DTEND;VALUE=DATE:20261226"}, date("2026-12-24"), date("2026-12-26")},
		// A date without an end lasts one day.
		{[]string{"DTSTART;VALUE=DATE:20261224"}, date("2026-12-24"), date("2026-12-25")},
		{[]string{"DTSTART:20261224", "DURATION:P3D"}, date("2026-12-24"), date("2026-12-27")},
		{[]string{"DTSTART;VALUE=DATE:20261224T100000Z", "DTEND:x"}, date("2026-12-24"), date("2026-12-25")},
		{[]string{"DTSTART:20261201T130000Z", "DURATION:PT1H30M"}, utc("2026-12-01T13:00:00"), utc("2026-12-01T14:30:00")},
		{[]string{"DTSTART:20261201T130000Z", "DURATION:P99999999999999999D"}, utc("2026-12-01T13:00:00"), nil},
		{[]string{"DTEND:20261201T130000Z"}, nil, utc("2026-12-01T13:00:00")},
		// Floating; a TZID without a VTIMEZONE is left to the interface.
		{[]string{"DTSTART:20261201T090000", "DTSTART;TZID=Europe/Lisbon:20261201T100000"}, floating, nil},
		{[]string{"DTSTART;TZID=:20261201T090000"}, floating, nil},
		{
			[]string{"DTSTART;TZID=Europe/Lisbon:20261201T090000", "DURATION:P1D"},
			zoned("2026-12-01T09:00:00", "Europe/Lisbon"), zoned("2026-12-02T09:00:00", "Europe/Lisbon"),
		},
	} {
		got := first(t, event(c.lines...))
		if !reflect.DeepEqual(got.Start, c.start) || !reflect.DeepEqual(got.End, c.end) {
			t.Errorf("%q: %+v to %+v", c.lines, got.Start, got.End)
		}
	}
}

func TestMethodsAndPeople(t *testing.T) {
	for value, want := range map[string]model.CalMethod{
		"METHOD:REQUEST": model.MethodRequest, "METHOD: cancel ": model.MethodCancel, "METHOD:REPLY": model.MethodReply,
		"METHOD:PUBLISH": model.MethodPublish, "METHOD:": model.MethodPublish, "X-A:1": model.MethodPublish,
		"METHOD:COUNTER": model.MethodOther,
	} {
		text := strings.Replace(event("UID:1"), "\r\n", "\r\n"+value+"\r\n", 1)
		if got := first(t, text); got.Method != want {
			t.Errorf("%q: %s", value, got.Method)
		}
	}
	for value, want := range map[string]model.PartStat{
		"": model.PartNeedsAction, " accepted": model.PartAccepted, "DECLINED": model.PartDeclined,
		"Tentative": model.PartTentative, "DELEGATED": model.PartDelegated, "COMPLETED": model.PartOther,
	} {
		if got := ParsePartStat(value); got != want {
			t.Errorf("%q: %s", value, got)
		}
		if want != model.PartOther && ParsePartStat(FormatPartStat(want)) != want {
			t.Errorf("%s: %s", want, FormatPartStat(want))
		}
	}
	if FormatPartStat(model.PartOther) != "NEEDS-ACTION" {
		t.Error("an unknown answer is none")
	}
	for value, want := range map[string]string{
		"mailto:ana@example.com": "ana@example.com", " MailTo: ana@example.com ": "ana@example.com", "ana@example.com": "ana@example.com",
		"mailto:": "", "": "", "http://a@b": "", "mailto:a b@c": "", "mailto:mailto:a@b": "", "ana": "", "mailtoé@x": "mailtoé@x",
	} {
		if got, ok := Mailto(value); got != want || ok != (want != "") {
			t.Errorf("%q: %q, %v", value, got, ok)
		}
	}
	// CN as some programs quote it, twice; roles; and no more than the card
	// has place for.
	lines := []string{"ATTENDEE;ROLE=chair;CN=\"\":mailto:c@x", "ATTENDEE;ROLE=NON-PARTICIPANT;CN=^'Bob^':mailto:b@x", "ATTENDEE:urn:uuid:1"}
	for i := range maxAttendees + 3 {
		lines = append(lines, fmt.Sprintf("ATTENDEE:mailto:%d@x", i))
	}
	got := first(t, event(lines...))
	if len(got.Attendees) != maxAttendees || got.MoreAttendees != 5 {
		t.Errorf("%d attendees and %d more", len(got.Attendees), got.MoreAttendees)
	}
	if c, b := got.Attendees[0], got.Attendees[1]; c.Role != model.RoleChair || c.Name != nil || b.Role != model.RoleNonParticipant || *b.Name != "Bob" {
		t.Errorf("%+v, %+v", c, b)
	}
}

func TestRecurrenceSummary(t *testing.T) {
	got := recurrenceOf(" freq=MONTHLY;INTERVAL=0;COUNT=10;BYDAY=1mo,x,-1FR;BYMONTHDAY=-1,+15,x;BYMONTH=1,13;UNTIL=20271231 ")
	want := &model.Recurrence{
		Freq: "monthly", Interval: 1, Count: model.Ptr(uint32(10)), Until: model.Ptr("2027-12-31"),
		ByDay: []string{"1MO", "-1FR"}, ByMonthDay: []int32{-1, 15}, ByMonth: []uint32{1, 13},
		Rule: "freq=MONTHLY;INTERVAL=0;COUNT=10;BYDAY=1mo,x,-1FR;BYMONTHDAY=-1,+15,x;BYMONTH=1,13;UNTIL=20271231",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	if got := recurrenceOf("INTERVAL=2"); got != nil {
		t.Errorf("a rule without FREQ: %+v", got)
	}
}

func TestOccurrencesAndBrokenInput(t *testing.T) {
	// An exception before its series: the series is the card.
	series := first(t, "BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:s1\r\nRECURRENCE-ID:20261208T130000Z\r\nDTSTART:20261208T150000Z\r\nSUMMARY:Moved\r\nEND:VEVENT\r\nBEGIN:VEVENT\r\nUID:s1\r\nDTSTART:20261201T130000Z\r\nRRULE:FREQ=DAILY;COUNT=10\r\nSUMMARY:Daily\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	if series.Summary != "Daily" || *series.Recurrence.Count != 10 || series.RecurrenceID != nil {
		t.Errorf("%+v", series)
	}
	one := first(t, event("UID:s1", "RECURRENCE-ID:20261208T130000Z", "DTSTART:20261208T130000Z"))
	if *one.RecurrenceID.UTC != *ms("2026-12-08T13:00:00") || one.ResponseKey() == series.ResponseKey() {
		t.Errorf("%+v", one)
	}
	if InviteFrom(Parse("BEGIN:VCALENDAR\r\nBEGIN:VTODO\r\nUID:t\r\nEND:VTODO\r\nEND:VCALENDAR")[0], "1") != nil {
		t.Error("a task is not an event")
	}
	if InviteFrom(Parse("BEGIN:VEVENT\r\nUID:t\r\nEND:VEVENT")[0], "1") != nil {
		t.Error("an event is in a VCALENDAR")
	}
	for _, junk := range []string{
		"", ":", ";;;:", "BEGIN:", "DTSTART;TZID=\"unterminated:x", "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nDTSTART:2026\r\nEND:VEVENT",
		event("DTSTART:20260101T000000Z", "DURATION:-P9999999W", "RRULE:;;=;FREQ", "ORGANIZER:mailto", "ATTENDEE:mailté:a@b", "SEQUENCE:-1"),
		event("DTSTART;VALUE=DATE:00010101", "DURATION:-P9999W", "RRULE:FREQ=;BYDAY=€,1é,1\u00a0MO"),
	} {
		for _, c := range Parse(junk) {
			InviteFrom(c, "1")
			BuildReply(c, model.Address{}, model.PartAccepted, "", at("2026-07-02T08:00:00"))
		}
	}
}

func TestReply(t *testing.T) {
	cal := Parse(google)[0]
	me := model.NewAddress("Alice Lowmail", "Alice@LowMail.test")
	now := at("2026-07-02T08:00:00")
	ics, ok := BuildReply(cal, me, model.PartAccepted, "Vou sim, até lá;\nAlice", now)
	if !ok {
		t.Fatal("no reply")
	}
	zone := google[strings.Index(google, "BEGIN:VTIMEZONE") : strings.Index(google, "END:VTIMEZONE")+len("END:VTIMEZONE\r\n")]
	want := "BEGIN:VCALENDAR\r\nPRODID:-//LowBloat//LowMail//EN\r\nVERSION:2.0\r\nCALSCALE:GREGORIAN\r\nMETHOD:REPLY\r\n" +
		// The time zone the times use comes along, so the times still read.
		zone + strings.ReplaceAll(`BEGIN:VEVENT
UID:abc123@google.com
SEQUENCE:2
DTSTART;TZID=America/New_York:20260715T100000
DTEND;TZID=America/New_York:20260715T113000
SUMMARY:Planejamento\, Q3\; sala 2
DTSTAMP:20260702T080000Z
ORGANIZER;CN="Souza, Ana":mailto:ana@example.com
ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;CN=Alice;PARTSTAT=ACCEPTED:
 mailto:alice@lowmail.test
COMMENT:Vou sim\, até lá\;\nAlice
END:VEVENT
END:VCALENDAR
`, "\n", "\r\n")
	if ics != want {
		t.Errorf("\n got %q\nwant %q", ics, want)
	}
	again := InviteFrom(Parse(ics)[0], "1")
	if again.Method != model.MethodReply || *again.Start.UTC != *ms("2026-07-15T14:00:00") || again.Attendees[0].Status != model.PartAccepted {
		t.Errorf("%+v", again)
	}
	if Write(cal) != Write(Parse(google)...) {
		t.Error("the reply changed the invitation")
	}

	// Someone the invitation reached through a list: CN from the identity.
	ics, _ = BuildReply(cal, model.NewAddress("Zé, da Silva", "ze@example.org"), model.PartDeclined, " ", now)
	reply := MainEvent(Parse(ics)[0])
	if a := reply.Prop("ATTENDEE"); a.line() != `ATTENDEE;CN="Zé, da Silva";PARTSTAT=DECLINED:mailto:ze@example.org` || reply.Prop("COMMENT") != nil {
		t.Errorf("%q", ics)
	}
	// Zones that are not used stay behind.
	ics, _ = BuildReply(Parse(strings.ReplaceAll(google, "TZID=America/New_York", "TZID=Other"))[0], me, model.PartAccepted, "", now)
	if strings.Contains(ics, "VTIMEZONE") {
		t.Errorf("%q", ics)
	}
	// No organizer: nobody to answer.
	for _, lone := range []string{event("UID:x"), event("ORGANIZER:mailto:a@b"), "BEGIN:VCALENDAR\r\nEND:VCALENDAR"} {
		if ics, ok := BuildReply(Parse(lone)[0], me, model.PartAccepted, "", now); ok {
			t.Errorf("%q", ics)
		}
	}
}

func TestInvitesInMessages(t *testing.T) {
	raw := strings.Join([]string{
		"From: Ana <ana@example.com>", "To: alice@lowmail.test", "Subject: Convite", "MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="m"`, "",
		"--m", `Content-Type: multipart/alternative; boundary="a"`, "",
		"--a", "Content-Type: text/plain", "", "Convite",
		"--a", "Content-Type: text/calendar; charset=UTF-8; method=REQUEST", "", strings.ReplaceAll(google, "\r\n", "\n"),
		"--a--",
		"--m", `Content-Type: application/ics; name="invite.ics"`, `Content-Disposition: attachment; filename="invite.ics"`,
		"Content-Transfer-Encoding: base64", "", base64.StdEncoding.EncodeToString([]byte(google)),
		"--m", "Content-Type: message/rfc822", "", "From: x@y", "Subject: old", "Content-Type: text/calendar", "", event("UID:nested"),
		"--m--", "",
	}, "\r\n")
	msg, _ := mailparse.Parse([]byte(raw))
	invites := InvitesIn(msg)
	if len(invites) != 1 || invites[0].UID != "abc123@google.com" {
		t.Fatalf("the same event once, without those of attached messages: %+v", invites)
	}
	part := invites[0].Part
	if cal := CalendarIn([]byte(raw), part, "abc123@google.com"); cal == nil || MainEvent(cal).Text("SUMMARY") != "Planejamento, Q3; sala 2" {
		t.Errorf("part %s: %+v", part, cal)
	}
	for _, c := range [][2]string{{part, "other"}, {"1", "abc123@google.com"}, {"99", "abc123@google.com"}, {"-1", ""}, {"x", ""}, {"", ""}} {
		if cal := CalendarIn([]byte(raw), c[0], c[1]); cal != nil {
			t.Errorf("%q", c)
		}
	}
	if CalendarIn(nil, "0", "") != nil {
		t.Error("nothing is no message")
	}
}

func TestCalendarParts(t *testing.T) {
	message := func(head, body string) *mailparse.Message {
		msg, _ := mailparse.Parse([]byte("Subject: x\r\n" + head + "\r\n\r\n" + body))
		return msg
	}
	latin := strings.Replace(event("UID:1", "SUMMARY:Ação"), "Ação", "A\xe7\xe3o", 1)
	for head, want := range map[string][]string{
		"Content-Type: text/calendar; charset=iso-8859-1":             {"Ação"},
		"Content-Type: APPLICATION/ICS":                               {"A\uFFFD\uFFFDo"},
		"Content-Type: text/x-vcalendar; charset=windows-1252":        {"Ação"},
		"Content-Type: application/octet-stream; name=A.ICS":          {"A\uFFFD\uFFFDo"},
		"Content-Disposition: attachment; filename=a.ics":             {"A\uFFFD\uFFFDo"},
		"Content-Type: application/octet-stream":                      nil,
		"Content-Type: application/pdf; name=a.ics":                   nil,
		"Content-Type: text/plain":                                    nil,
		"Content-Type: text/calendar\r\nContent-Transfer-Encoding: x": {"A\uFFFD\uFFFDo"},
	} {
		var got []string
		for _, invite := range InvitesIn(message(head, latin)) {
			got = append(got, invite.Summary)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: %q", head, got)
		}
	}
	// Different events, occurrences and methods are cards of their own.
	text := event("UID:1") + event("UID:1") + event("UID:2") + event("UID:1", "RECURRENCE-ID:20260101") +
		event("UID:1", "RECURRENCE-ID:20260101T000000Z") + event("UID:1", "RECURRENCE-ID:20260101T000000Z")
	if got := InvitesIn(message("Content-Type: text/calendar", text)); len(got) != 4 {
		t.Errorf("%d invitations", len(got))
	}
	// Finding those that repeat takes time for each object only once.
	var series strings.Builder
	for i := range int64(5000) {
		series.WriteString("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nRECURRENCE-ID:" + unix(i%4000*86_400).Format("20060102T150405Z") + "\r\nEND:VCALENDAR\r\n")
	}
	if got := InvitesIn(message("Content-Type: text/calendar", series.String())); len(got) != 4000 {
		t.Errorf("%d occurrences", len(got))
	}
	big := event("UID:1", "X:"+strings.Repeat("a", maxObject))
	if got := InvitesIn(message("Content-Type: text/calendar", big)); got != nil {
		t.Errorf("%d invitations in a part that is too big", len(got))
	}
	// Enough is enough.
	var parts strings.Builder
	for i := range 9 {
		fmt.Fprintf(&parts, "--m\r\nContent-Type: text/calendar\r\n\r\n%s\r\n", event(fmt.Sprint("UID:", i)))
	}
	if got := InvitesIn(message("Content-Type: multipart/mixed; boundary=m", parts.String()+"--m--")); len(got) != maxInvites {
		t.Errorf("%d invitations", len(got))
	}
}

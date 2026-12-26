package calendar

import (
	"strconv"
	"strings"
	"time"
	"unicode"

	encoding "golang.org/x/text/encoding/unicode"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
)

const (
	// maxObject is the size in bytes over which calendar parts are not read.
	maxObject = 1024 * 1024
	// maxInvites is how many of a message are enough to stop looking.
	maxInvites = 5
	// maxAttendees is the most attendees listed on a card.
	maxAttendees = 200
)

// ParsePartStat reads a PARTSTAT.
func ParsePartStat(value string) model.PartStat {
	switch upper(strings.TrimSpace(value)) {
	case "", "NEEDS-ACTION":
		return model.PartNeedsAction
	case "ACCEPTED":
		return model.PartAccepted
	case "DECLINED":
		return model.PartDeclined
	case "TENTATIVE":
		return model.PartTentative
	case "DELEGATED":
		return model.PartDelegated
	}
	return model.PartOther
}

// FormatPartStat writes a PARTSTAT.
func FormatPartStat(status model.PartStat) string {
	switch status {
	case model.PartAccepted:
		return "ACCEPTED"
	case model.PartDeclined:
		return "DECLINED"
	case model.PartTentative:
		return "TENTATIVE"
	case model.PartDelegated:
		return "DELEGATED"
	}
	return "NEEDS-ACTION"
}

func methodOf(cal *Component) model.CalMethod {
	switch upper(cal.value("METHOD")) {
	case "REQUEST":
		return model.MethodRequest
	case "CANCEL":
		return model.MethodCancel
	case "REPLY":
		return model.MethodReply
	case "", "PUBLISH":
		return model.MethodPublish
	}
	return model.MethodOther
}

// recurrenceOf describes an RRULE, nil when it has no FREQ.
func recurrenceOf(value string) *model.Recurrence {
	rule := ParseRule(value)
	freq, ok := rule.Get("FREQ")
	if !ok {
		return nil
	}
	r := &model.Recurrence{Freq: lower(freq), Interval: 1, Rule: strings.TrimSpace(value)}
	number := func(name string) (uint32, bool) {
		value, _ := rule.Get(name)
		return parseUint32(value)
	}
	if n, ok := number("INTERVAL"); ok && n > 0 {
		r.Interval = n
	}
	if n, ok := number("COUNT"); ok {
		r.Count = &n
	}
	if value, ok := rule.Get("UNTIL"); ok {
		if until, ok := ParseDateValue(value); ok {
			r.Until = model.Ptr(until.day().local())
		}
	}
	for _, day := range rule.List("BYDAY") {
		if _, ok := ParseByDay(day); ok {
			r.ByDay = append(r.ByDay, upper(day))
		}
	}
	for _, day := range rule.List("BYMONTHDAY") {
		if n, err := strconv.ParseInt(day, 10, 32); err == nil {
			r.ByMonthDay = append(r.ByMonthDay, int32(n))
		}
	}
	for _, month := range rule.List("BYMONTH") {
		if n, ok := parseUint32(month); ok {
			r.ByMonth = append(r.ByMonth, n)
		}
	}
	return r
}

// Mailto is the e-mail address in a calendar address (mailto:ana@example.com,
// or only the address); false when it is something else.
func Mailto(value string) (string, bool) {
	address := strings.TrimSpace(value)
	if scheme := "MAILTO:"; len(address) >= len(scheme) && upper(address[:len(scheme)]) == scheme {
		address = strings.TrimSpace(address[len(scheme):])
	}
	if !strings.Contains(address, "@") || strings.Contains(address, ":") || strings.ContainsFunc(address, unicode.IsSpace) {
		return "", false
	}
	return address, true
}

// commonName is the CN of an attendee or organizer, "" when missing.
func commonName(p *Property) string {
	name, _ := p.Param("CN")
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(name), `"`))
}

// Organizer of an event, nil when it has none with an e-mail address.
func Organizer(event *Component) *model.Address {
	p := event.Prop("ORGANIZER")
	if p == nil {
		return nil
	}
	email, ok := Mailto(p.Value)
	if !ok {
		return nil
	}
	return model.Ptr(model.NewAddress(commonName(p), email))
}

// MainEvent is the event an object is about: the series (no RECURRENCE-ID),
// else the first one; nil when there is none.
func MainEvent(cal *Component) *Component {
	var first *Component
	for event := range cal.ChildrenNamed("VEVENT") {
		if event.Prop("RECURRENCE-ID") == nil {
			return event
		}
		if first == nil {
			first = event
		}
	}
	return first
}

// TimeProp is a time of an event (DTSTART, DTEND, RECURRENCE-ID) with its
// TZID, "" when it has none; false when it is missing or cannot be read.
func TimeProp(event *Component, name string) (value DateValue, tzid string, ok bool) {
	p := event.Prop(name)
	if p == nil {
		return DateValue{}, "", false
	}
	value, ok = p.date(p.Value)
	tzid, _ = p.Param("TZID")
	return value, tzid, ok
}

// InviteFrom reads the invitation in a VCALENDAR, which came in this MIME
// part; nil when it has no event.
func InviteFrom(cal *Component, part string) *model.Invite {
	if cal.Name != "VCALENDAR" {
		return nil
	}
	event := MainEvent(cal)
	if event == nil {
		return nil
	}
	zones := ZonesOf(cal)
	timeOf := func(name string) *model.EventTime {
		value, tzid, ok := TimeProp(event, name)
		if !ok {
			return nil
		}
		return model.Ptr(zones.EventTime(value, tzid))
	}
	invite := &model.Invite{
		Part:         part,
		Method:       methodOf(cal),
		UID:          event.Text("UID"),
		Sequence:     Sequence(event),
		RecurrenceID: timeOf("RECURRENCE-ID"),
		Summary:      event.Text("SUMMARY"),
		Location:     model.Text(event.Text("LOCATION")),
		Description:  model.Text(event.Text("DESCRIPTION")),
		Start:        timeOf("DTSTART"),
		End:          timeOf("DTEND"),
		Status:       model.Text(lower(event.Text("STATUS"))),
		Organizer:    Organizer(event),
	}
	if start, tzid, ok := TimeProp(event, "DTSTART"); ok && invite.End == nil {
		// A date without an end lasts the day; a time, no time at all.
		seconds, ends := int64(86_400), start.Kind == KindDate
		if p := event.Prop("DURATION"); p != nil {
			if d, ok := ParseDuration(p.Value); ok {
				seconds, ends = d, true
			}
		}
		if ends {
			invite.End = model.Ptr(zones.EventTime(start.Add(seconds), tzid))
		}
	}
	if p := event.Prop("RRULE"); p != nil {
		invite.Recurrence = recurrenceOf(p.Value)
	}
	for p := range event.PropsNamed("ATTENDEE") {
		email, ok := Mailto(p.Value)
		if !ok {
			continue
		}
		if len(invite.Attendees) == maxAttendees {
			invite.MoreAttendees++
			continue
		}
		status, _ := p.Param("PARTSTAT")
		invite.Attendees = append(invite.Attendees, model.Attendee{
			Name:   model.Text(commonName(p)),
			Email:  email,
			Status: ParsePartStat(status),
			Role:   roleOf(p),
		})
	}
	return invite
}

// Sequence is the version of an event, 0 when it has none.
func Sequence(event *Component) uint32 {
	n, _ := parseUint32(event.value("SEQUENCE"))
	return n
}

func roleOf(attendee *Property) model.AttendeeRole {
	role, _ := attendee.Param("ROLE")
	switch upper(strings.TrimSpace(role)) {
	case "CHAIR":
		return model.RoleChair
	case "OPT-PARTICIPANT":
		return model.RoleOptional
	case "NON-PARTICIPANT":
		return model.RoleNonParticipant
	}
	return model.RoleRequired
}

func isCalendarPart(part *mailparse.Part) bool {
	switch ct := part.ContentType().String(); ct {
	case "text/calendar", "application/ics", "text/x-vcalendar":
		return true
	case "", "application/octet-stream", "text/plain":
		return strings.HasSuffix(lower(part.FileName()), ".ics")
	}
	return false
}

// partText is the text of a calendar part (any charset, UTF-8 when it names
// none).
func partText(part *mailparse.Part) (string, bool) {
	if part.DecodedLen() > maxObject {
		return "", false
	}
	if text, ok := part.Text(); ok {
		return text, true
	}
	text, err := encoding.UTF8.NewDecoder().String(string(part.Decoded()))
	return text, err == nil
}

// card is what makes two calendar objects of a message the same one: the
// event, the method and the occurrence.
type card struct {
	uid            string
	method         model.CalMethod
	local, tz, utc string
}

func cardOf(invite *model.Invite) card {
	c := card{uid: invite.UID, method: invite.Method}
	if t := invite.RecurrenceID; t != nil {
		c.local, c.tz = t.Local, model.Str(t.TZ)
		if t.UTC != nil {
			c.utc = strconv.FormatInt(*t.UTC, 10)
		}
	}
	return c
}

// InvitesIn are the calendar objects of a message (not of messages attached
// to it), one per event: an invitation sent both in the text and as a file
// shows once.
func InvitesIn(msg *mailparse.Message) []model.Invite {
	var invites []model.Invite
	// A part may have thousands of objects.
	seen := map[card]bool{}
	for _, part := range msg.Parts() {
		if part.Kind() == mailparse.KindMultipart || part.Kind() == mailparse.KindMessage || !isCalendarPart(part) {
			continue
		}
		text, ok := partText(part)
		if !ok {
			continue
		}
		for _, cal := range Parse(text) {
			invite := InviteFrom(cal, strconv.Itoa(part.ID()))
			if invite == nil {
				continue
			}
			if c := cardOf(invite); !seen[c] {
				seen[c] = true
				invites = append(invites, *invite)
			}
		}
		if len(invites) >= maxInvites {
			break
		}
	}
	return invites
}

// CalendarIn finds the VCALENDAR with the event uid in a part of a raw
// message; nil when it is not there.
func CalendarIn(raw []byte, part, uid string) *Component {
	msg, ok := mailparse.Parse(raw)
	if !ok {
		return nil
	}
	id, err := strconv.Atoi(part)
	if err != nil {
		return nil
	}
	p := msg.Part(id)
	if p == nil || !isCalendarPart(p) {
		return nil
	}
	text, _ := partText(p)
	for _, cal := range Parse(text) {
		if cal.Name != "VCALENDAR" {
			continue
		}
		found := ""
		if event := MainEvent(cal); event != nil {
			found = event.Text("UID")
		}
		if found == uid {
			return cal
		}
	}
	return nil
}

// BuildReply is the iTIP REPLY of the attendee me to the main event of cal:
// METHOD:REPLY, the same UID, SEQUENCE and RECURRENCE-ID, the organizer, the
// event's times (with the time zones they use) and summary, and one ATTENDEE
// with the answer. now is the DTSTAMP. False when there is nobody to answer.
func BuildReply(cal *Component, me model.Address, status model.PartStat, comment string, now time.Time) (string, bool) {
	event := MainEvent(cal)
	if event == nil {
		return "", false
	}
	uid, organizer := event.Prop("UID"), event.Prop("ORGANIZER")
	if uid == nil || organizer == nil {
		return "", false
	}
	reply := &Component{Name: "VEVENT", Props: []Property{
		*uid,
		{Name: "SEQUENCE", Value: strconv.FormatUint(uint64(Sequence(event)), 10)},
	}}
	add := func(p Property) { reply.Props = append(reply.Props, p) }
	for _, name := range []string{"RECURRENCE-ID", "DTSTART", "DTEND", "DURATION", "SUMMARY"} {
		if p := event.Prop(name); p != nil {
			add(*p)
		}
	}
	add(Property{Name: "DTSTAMP", Value: now.UTC().Format("20060102T150405Z")})
	add(*organizer)
	// The attendee as the organizer listed them, with the new answer.
	attendee := Property{Name: "ATTENDEE", Value: "mailto:" + me.Email}
	for p := range event.PropsNamed("ATTENDEE") {
		if email, ok := Mailto(p.Value); ok && upper(email) == upper(me.Email) {
			attendee.Value = strings.TrimSpace(p.Value)
			for _, param := range p.Params {
				if param.Name == "CUTYPE" || param.Name == "ROLE" || param.Name == "CN" {
					attendee.Params = append(attendee.Params, param)
				}
			}
			break
		}
	}
	if name := strings.TrimSpace(model.Str(me.Name)); name != "" {
		if _, ok := attendee.Param("CN"); !ok {
			attendee.Params = append(attendee.Params, Param{"CN", name})
		}
	}
	attendee.Params = append(attendee.Params, Param{"PARTSTAT", FormatPartStat(status)})
	add(attendee)
	if comment = strings.TrimSpace(comment); comment != "" {
		add(Property{Name: "COMMENT", Value: Escape(comment)})
	}

	out := &Component{Name: "VCALENDAR", Props: []Property{
		{Name: "PRODID", Value: "-//LowBloat//LowMail//EN"},
		{Name: "VERSION", Value: "2.0"},
		{Name: "CALSCALE", Value: "GREGORIAN"},
		{Name: "METHOD", Value: "REPLY"},
	}}
	// The time zones the copied times refer to.
	used := map[string]bool{}
	for _, name := range []string{"DTSTART", "DTEND", "RECURRENCE-ID"} {
		if p := event.Prop(name); p != nil {
			tzid, _ := p.Param("TZID")
			used[strings.TrimSpace(tzid)] = true
		}
	}
	for tz := range cal.ChildrenNamed("VTIMEZONE") {
		if tzid := tz.value("TZID"); tzid != "" && used[tzid] {
			out.Children = append(out.Children, tz)
		}
	}
	out.Children = append(out.Children, reply)
	return Write(out), true
}

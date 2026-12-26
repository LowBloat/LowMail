package dav

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/calendar"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

// The changes LowMail writes to calendar objects: new and changed events,
// invitations answered, cancellations.

// EventInput is a simple event from the Agenda's editor.
type EventInput struct {
	Summary     string `json:"summary"`
	Location    string `json:"location"`
	Description string `json:"description"`
	AllDay      bool   `json:"allDay"`
	// Start is the first day (2026-12-10) when AllDay, else an instant
	// (RFC 3339).
	Start string `json:"start"`
	// End is the last day (included) when AllDay, else an instant.
	End string `json:"end"`
}

func prop(name, value string) calendar.Property { return calendar.Property{Name: name, Value: value} }

func stamp(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

// times are the DTSTART and DTEND of the input.
func (in *EventInput) times() ([]calendar.Property, error) {
	layout := time.RFC3339
	if in.AllDay {
		layout = time.DateOnly
	}
	start, errStart := time.Parse(layout, strings.TrimSpace(in.Start))
	end, errEnd := time.Parse(layout, strings.TrimSpace(in.End))
	switch {
	case errStart != nil || errEnd != nil:
		return nil, apperr.NewInvalid("Enter a valid start and end.")
	case end.Before(start):
		return nil, apperr.NewInvalid("The event ends before it starts.")
	case !in.AllDay:
		return []calendar.Property{prop("DTSTART", stamp(start)), prop("DTEND", stamp(end))}, nil
	}
	date := func(name string, t time.Time) calendar.Property {
		return calendar.Property{Name: name, Params: []calendar.Param{{Name: "VALUE", Value: "DATE"}}, Value: t.Format("20060102")}
	}
	// DTEND is the day after.
	return []calendar.Property{date("DTSTART", start), date("DTEND", end.AddDate(0, 0, 1))}, nil
}

// texts are the title, place and notes of the input.
func (in *EventInput) texts() ([]calendar.Property, error) {
	var out []calendar.Property
	add := func(name, text string, limit int) {
		if text = truncate(strings.TrimSpace(text), limit); text != "" {
			out = append(out, prop(name, calendar.Escape(text)))
		}
	}
	if add("SUMMARY", in.Summary, 500); out == nil {
		return nil, apperr.NewInvalid("Give the event a title.")
	}
	add("LOCATION", in.Location, 500)
	add("DESCRIPTION", in.Description, 20_000)
	return out, nil
}

// NewEvent is the calendar object of a new event.
func NewEvent(uid string, in EventInput, now time.Time) (string, error) {
	times, err := in.times()
	if err != nil {
		return "", err
	}
	texts, err := in.texts()
	if err != nil {
		return "", err
	}
	event := &calendar.Component{Name: "VEVENT", Props: slices.Concat([]calendar.Property{
		prop("UID", uid), prop("DTSTAMP", stamp(now)), prop("CREATED", stamp(now)), prop("LAST-MODIFIED", stamp(now)), prop("SEQUENCE", "0"),
	}, times, texts)}
	return calendar.Write(&calendar.Component{
		Name:     "VCALENDAR",
		Props:    []calendar.Property{prop("VERSION", "2.0"), prop("PRODID", "-//LowBloat//LowMail//EN"), prop("CALSCALE", "GREGORIAN")},
		Children: []*calendar.Component{event},
	}), nil
}

// remove takes properties out of a component.
func remove(c *calendar.Component, names ...string) {
	c.Props = slices.DeleteFunc(c.Props, func(p calendar.Property) bool { return slices.Contains(names, p.Name) })
}

// EditEvent changes an event: its title, place and notes, and its times
// unless it repeats (a series keeps its times; LowMail does not edit rules).
func EditEvent(data string, in EventInput, now time.Time) (string, error) {
	roots := calendar.Parse(data)
	var event *calendar.Component
	repeats := false
	if cal := calendarOf(roots); cal != nil {
		for e := range cal.ChildrenNamed("VEVENT") {
			repeats = repeats || e.Prop("RRULE") != nil || e.Prop("RDATE") != nil || !isSeries(e)
			if event == nil && isSeries(e) {
				event = e
			}
		}
	}
	if event == nil {
		return "", apperr.NewInvalid("This event cannot be read.")
	}
	changed, err := in.texts()
	if err != nil {
		return "", err
	}
	remove(event, "SUMMARY", "LOCATION", "DESCRIPTION")
	if !repeats {
		times, err := in.times()
		if err != nil {
			return "", err
		}
		remove(event, "DTSTART", "DTEND", "DURATION")
		changed = append(changed, times...)
	}
	sequence := strconv.FormatUint(uint64(calendar.Sequence(event))+1, 10)
	remove(event, "SEQUENCE", "DTSTAMP", "LAST-MODIFIED")
	event.Props = append(event.Props, changed...)
	event.Props = append(event.Props, prop("SEQUENCE", sequence), prop("DTSTAMP", stamp(now)), prop("LAST-MODIFIED", stamp(now)))
	return calendar.Write(roots...), nil
}

// FromInvitation is the invitation cal (an iTIP REQUEST or PUBLISH) as the
// user's own calendar object: without METHOD, and with their answer in the
// attendees that are mine. status is "" when there was nothing to answer.
func FromInvitation(cal *calendar.Component, mine func(email string) bool, status model.PartStat) string {
	own := cal.Clone()
	remove(own, "METHOD")
	// Only what a calendar object holds: time zones and the events.
	own.Children = slices.DeleteFunc(own.Children, func(c *calendar.Component) bool {
		return c.Name != "VEVENT" && c.Name != "VTIMEZONE"
	})
	if status == "" {
		return calendar.Write(own)
	}
	for event := range own.ChildrenNamed("VEVENT") {
		for p := range event.PropsNamed("ATTENDEE") {
			if email, ok := calendar.Mailto(p.Value); !ok || !mine(email) {
				continue
			}
			p.Params = slices.DeleteFunc(p.Params, func(param calendar.Param) bool {
				return param.Name == "PARTSTAT" || param.Name == "RSVP"
			})
			p.Params = append(p.Params, calendar.Param{Name: "PARTSTAT", Value: calendar.FormatPartStat(status)})
		}
	}
	return calendar.Write(own)
}

func tzid(zone *calendar.Component) string {
	p := zone.Prop("TZID")
	if p == nil {
		return ""
	}
	return strings.TrimSpace(p.Value)
}

// removeOccurrences takes the changed occurrences with these keys out of an
// object.
func (o *object) removeOccurrences(keys map[int64]bool) {
	o.Children = slices.DeleteFunc(o.Children, func(c *calendar.Component) bool {
		if c.Name != "VEVENT" {
			return false
		}
		key, ok := o.recurrenceKey(c)
		return ok && keys[key]
	})
}

// MergeOccurrences puts the changed occurrences of incoming (an object with
// only RECURRENCE-ID events) into the stored object existing; false when one
// of them cannot be read.
func MergeOccurrences(existing, incoming string) (string, bool) {
	roots := calendar.Parse(existing)
	cal, from := calendarOf(roots), calendarOf(calendar.Parse(incoming))
	if cal == nil || from == nil {
		return "", false
	}
	// Time zones the new occurrences use and the object lacks.
	for zone := range from.ChildrenNamed("VTIMEZONE") {
		known := slices.ContainsFunc(cal.Children, func(c *calendar.Component) bool {
			return c.Name == "VTIMEZONE" && tzid(c) == tzid(zone)
		})
		if !known {
			cal.Children = slices.Insert(cal.Children, 0, zone)
		}
	}
	into := newObject(cal)
	keys := map[int64]bool{}
	var changed []*calendar.Component
	for _, event := range slices.Backward(from.Children) {
		if event.Name != "VEVENT" {
			continue
		}
		// Of two for the same occurrence the last one counts.
		if key, ok := into.recurrenceKey(event); ok && !keys[key] {
			keys[key] = true
			changed = append(changed, event)
		}
	}
	into.removeOccurrences(keys)
	slices.Reverse(changed)
	cal.Children = append(cal.Children, changed...)
	return calendar.Write(roots...), true
}

// ApplyCancel takes what cancel (an iTIP CANCEL) cancels out of the stored
// object: changed occurrences go, and a series gets an EXDATE for each. It is
// false when the whole event goes.
func ApplyCancel(existing string, cancel *calendar.Component) (string, bool) {
	roots := calendar.Parse(existing)
	cal := calendarOf(roots)
	if cal == nil {
		return "", false
	}
	from, into := newObject(cancel), newObject(cal)
	keys := map[int64]bool{}
	var excluded []calendar.Property
	for event := range from.ChildrenNamed("VEVENT") {
		value, tzid, ok := calendar.TimeProp(event, "RECURRENCE-ID")
		if !ok {
			continue
		}
		key, margin := from.instant(value, tzid)
		if margin != 0 {
			// Some senders leave the time zones out.
			key = into.occurrenceKey(value, tzid)
		}
		keys[key] = true
		p := *event.Prop("RECURRENCE-ID")
		p.Name = "EXDATE"
		p.Params = slices.DeleteFunc(slices.Clone(p.Params), func(param calendar.Param) bool { return param.Name == "RANGE" })
		excluded = append(excluded, p)
	}
	if len(keys) == 0 {
		return "", false
	}
	into.removeOccurrences(keys)
	if i := slices.IndexFunc(cal.Children, isSeries); i >= 0 {
		if event := cal.Children[i]; event.Prop("RRULE") != nil || event.Prop("RDATE") != nil {
			event.Props = append(event.Props, excluded...)
			return calendar.Write(roots...), true
		}
	}
	// Without a series, nothing of it may be left.
	left := slices.ContainsFunc(cal.Children, func(c *calendar.Component) bool { return c.Name == "VEVENT" })
	if !left {
		return "", false
	}
	return calendar.Write(roots...), true
}

// IsOrganizer reports that a calendar object has this organizer: a message
// may only cancel the events of the one it comes from. It is false when who
// is nil or the object has none.
func IsOrganizer(data string, who *model.Address) bool {
	cal := calendarOf(calendar.Parse(data))
	if cal == nil || who == nil {
		return false
	}
	event := calendar.MainEvent(cal)
	if event == nil {
		return false
	}
	organizer := calendar.Organizer(event)
	return organizer != nil && netx.LowerASCII(organizer.Email) == netx.LowerASCII(who.Email)
}

// FileName is a name for the object of uid (without its extension): the
// letters and digits of the uid, or a new id when they are too few.
func FileName(uid string) string {
	name := strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' {
			return c
		}
		return -1
	}, uid)
	name = strings.Trim(name[:min(len(name), 100)], ".")
	if len(name) < 8 {
		return uuid.NewV4().String()
	}
	return name
}

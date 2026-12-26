package model

// EventTime is the start or end of an event.
type EventTime struct {
	// UTC in milliseconds since the epoch, when the zone is known; nil for
	// dates, floating times and zones the calendar does not describe.
	UTC *int64 `json:"utc"`
	// Local, as written: 2026-12-10 for dates, 2026-12-10T10:00:00 for times
	// (the wall-clock time in TZ).
	Local string `json:"local"`
	// TZ is the TZID (UTC for times in UTC); nil for dates and floating times.
	TZ     *string `json:"tz"`
	AllDay bool    `json:"allDay"`
}

// CalMethod is the iTIP method of a calendar object.
type CalMethod string

const (
	// MethodRequest: an invitation, or an update of one.
	MethodRequest CalMethod = "request"
	MethodCancel  CalMethod = "cancel"
	// MethodReply: an attendee's answer.
	MethodReply CalMethod = "reply"
	// MethodPublish: an event to add to a calendar, nothing to answer (also
	// .ics files without a method).
	MethodPublish CalMethod = "publish"
	// MethodOther: anything else (COUNTER, REFRESH, ADD, DECLINECOUNTER);
	// shown, not answered.
	MethodOther CalMethod = "other"
)

// PartStat is an attendee's participation status.
type PartStat string

const (
	PartNeedsAction PartStat = "needsAction"
	PartAccepted    PartStat = "accepted"
	PartDeclined    PartStat = "declined"
	PartTentative   PartStat = "tentative"
	PartDelegated   PartStat = "delegated"
	PartOther       PartStat = "other"
)

func (p *PartStat) UnmarshalText(b []byte) (err error) {
	*p, err = parseName(b, PartNeedsAction, PartAccepted, PartDeclined, PartTentative, PartDelegated, PartOther)
	return err
}

// AttendeeRole is how much an attendee is needed.
type AttendeeRole string

const (
	RoleChair          AttendeeRole = "chair"
	RoleRequired       AttendeeRole = "required"
	RoleOptional       AttendeeRole = "optional"
	RoleNonParticipant AttendeeRole = "nonParticipant"
)

// Attendee of an event.
type Attendee struct {
	Name   *string      `json:"name,omitzero"`
	Email  string       `json:"email"`
	Status PartStat     `json:"status"`
	Role   AttendeeRole `json:"role"`
	// Me: one of the user's addresses (filled in by the engine).
	Me bool `json:"me"`
}

// Recurrence is a rule, for a readable summary (not expanded).
type Recurrence struct {
	// Freq is daily, weekly, monthly, yearly (or another FREQ, lower-cased).
	Freq     string  `json:"freq"`
	Interval uint32  `json:"interval"`
	Count    *uint32 `json:"count"`
	// Until is the last day, YYYY-MM-DD.
	Until *string `json:"until"`
	// ByDay: MO, 1MO, -1FR...
	ByDay      []string `json:"byDay"`
	ByMonthDay []int32  `json:"byMonthDay"`
	ByMonth    []uint32 `json:"byMonth"`
	// Rule as written.
	Rule string `json:"rule"`
}

// MyResponse is the user's answer to an invitation, as the card shows it.
type MyResponse struct {
	Status PartStat `json:"status"`
	// At is when the user answered from LowMail, in milliseconds since the
	// epoch.
	At *int64 `json:"at"`
	// Current is false when the answer was to an earlier version (lower
	// SEQUENCE).
	Current bool `json:"current"`
}

// Invite is a calendar object found in a message, as the reading pane shows
// it.
type Invite struct {
	// Part is the MIME part with the calendar, to download it as an .ics file.
	Part     string    `json:"part"`
	Method   CalMethod `json:"method"`
	UID      string    `json:"uid"`
	Sequence uint32    `json:"sequence"`
	// RecurrenceID is the occurrence this is about, for one of a series.
	RecurrenceID *EventTime `json:"recurrenceId"`
	Summary      string     `json:"summary"`
	Location     *string    `json:"location"`
	Description  *string    `json:"description"`
	Start        *EventTime `json:"start"`
	End          *EventTime `json:"end"`
	// Status is STATUS, lower-cased: confirmed, tentative, cancelled.
	Status    *string    `json:"status"`
	Organizer *Address   `json:"organizer"`
	Attendees []Attendee `json:"attendees"`
	// MoreAttendees counts those the card does not list.
	MoreAttendees uint32      `json:"moreAttendees"`
	Recurrence    *Recurrence `json:"recurrence"`
	// Response is the user's answer (filled in by the engine).
	Response *MyResponse `json:"response"`
	// CanRespond: a REQUEST with an organizer who is not the user (filled in
	// by the engine).
	CanRespond bool `json:"canRespond"`
	// InCalendar: the event is in one of the user's CalDAV calendars (filled
	// in by the engine).
	InCalendar bool `json:"inCalendar"`
}

// ResponseKey is the key the user's answer is remembered under.
func (i *Invite) ResponseKey() string {
	occurrence := ""
	if i.RecurrenceID != nil {
		occurrence = i.RecurrenceID.Local
	}
	return i.UID + "|" + occurrence
}

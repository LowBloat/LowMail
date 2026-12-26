package model

import "github.com/LowBloat/LowMail/internal/apperr"

// MailEvent is something the interface should react to without asking. Each
// event is a struct whose JSON carries its name in "type"; marshalling the
// interface value is enough.
type MailEvent interface {
	// EventType is the "type" of the event in JSON.
	EventType() string
}

// EventNewMail: messages arrived in a folder; Latest are the newest unread
// ones.
type EventNewMail struct {
	Type   tagNewMail       `json:"type"`
	Folder string           `json:"folder"`
	Unread uint32           `json:"unread"`
	Latest []MessageSummary `json:"latest"`
}

// EventFolderChanged: something changed in a folder (flags, removals, other
// clients).
type EventFolderChanged struct {
	Type   tagFolderChanged `json:"type"`
	Folder string           `json:"folder"`
}

// EventCounts: the counters of several folders changed.
type EventCounts struct {
	Type    tagCounts     `json:"type"`
	Folders []FolderCount `json:"folders"`
}

// EventConnection: the connection to the server was lost or came back.
type EventConnection struct {
	Type   tagConnection `json:"type"`
	Online bool          `json:"online"`
}

// EventOutboxSent: a message held in the outbox was sent.
type EventOutboxSent struct {
	Type    tagOutboxSent `json:"type"`
	ID      string        `json:"id"`
	Subject string        `json:"subject"`
	Result  SendResult    `json:"result"`
}

// EventOutboxFailed: a message held in the outbox could not be sent. It
// stays there (messages.cancelSend hands it back) and, when SavedInDrafts, a
// copy waits in Drafts too.
type EventOutboxFailed struct {
	Type          tagOutboxFailed `json:"type"`
	ID            string          `json:"id"`
	Subject       string          `json:"subject"`
	Error         *apperr.Error   `json:"error"`
	SavedInDrafts bool            `json:"savedInDrafts"`
}

// EventScheduledChanged: the scheduled messages changed (added, sent,
// cancelled, failed).
type EventScheduledChanged struct {
	Type tagScheduledChanged `json:"type"`
}

// EventScheduledSent: a scheduled message was sent.
type EventScheduledSent struct {
	Type    tagScheduledSent `json:"type"`
	ID      string           `json:"id"`
	Subject string           `json:"subject"`
	Result  SendResult       `json:"result"`
}

// EventScheduledFailed: a scheduled message could not be sent; it stays in
// the list, failed.
type EventScheduledFailed struct {
	Type    tagScheduledFailed `json:"type"`
	ID      string             `json:"id"`
	Subject string             `json:"subject"`
	Error   *apperr.Error      `json:"error"`
}

// EventSnoozeWoke: snoozed messages came back to Folder.
type EventSnoozeWoke struct {
	Type   tagSnoozeWoke `json:"type"`
	Folder string        `json:"folder"`
	Count  uint32        `json:"count"`
}

// EventFollowUpsChanged: the reminders changed (added, due, dropped, done).
type EventFollowUpsChanged struct {
	Type tagFollowUpsChanged `json:"type"`
}

// EventFollowUpDue: a reminder is due; its message is in the Follow up list.
type EventFollowUpDue struct {
	Type    tagFollowUpDue `json:"type"`
	ID      string         `json:"id"`
	Kind    FollowUpKind   `json:"kind"`
	Subject string         `json:"subject"`
	Folder  string         `json:"folder"`
	UID     uint32         `json:"uid"`
}

// EventDavChanged: a calendar and contacts sync or write finished; the
// fields tell what changed.
type EventDavChanged struct {
	Type     tagDavChanged `json:"type"`
	Contacts bool          `json:"contacts"`
	Calendar bool          `json:"calendar"`
}

// The names, as types that marshal to them, so the events need no
// constructors.
type (
	tagNewMail          struct{}
	tagFolderChanged    struct{}
	tagCounts           struct{}
	tagConnection       struct{}
	tagOutboxSent       struct{}
	tagOutboxFailed     struct{}
	tagScheduledChanged struct{}
	tagScheduledSent    struct{}
	tagScheduledFailed  struct{}
	tagSnoozeWoke       struct{}
	tagFollowUpsChanged struct{}
	tagFollowUpDue      struct{}
	tagDavChanged       struct{}
)

func (EventNewMail) EventType() string          { return "newMail" }
func (EventFolderChanged) EventType() string    { return "folderChanged" }
func (EventCounts) EventType() string           { return "counts" }
func (EventConnection) EventType() string       { return "connection" }
func (EventOutboxSent) EventType() string       { return "outboxSent" }
func (EventOutboxFailed) EventType() string     { return "outboxFailed" }
func (EventScheduledChanged) EventType() string { return "scheduledChanged" }
func (EventScheduledSent) EventType() string    { return "scheduledSent" }
func (EventScheduledFailed) EventType() string  { return "scheduledFailed" }
func (EventSnoozeWoke) EventType() string       { return "snoozeWoke" }
func (EventFollowUpsChanged) EventType() string { return "followUpsChanged" }
func (EventFollowUpDue) EventType() string      { return "followUpDue" }
func (EventDavChanged) EventType() string       { return "davChanged" }

func (tagNewMail) MarshalText() ([]byte, error)       { return name(EventNewMail{}) }
func (tagFolderChanged) MarshalText() ([]byte, error) { return name(EventFolderChanged{}) }
func (tagCounts) MarshalText() ([]byte, error)        { return name(EventCounts{}) }
func (tagConnection) MarshalText() ([]byte, error)    { return name(EventConnection{}) }
func (tagOutboxSent) MarshalText() ([]byte, error)    { return name(EventOutboxSent{}) }
func (tagOutboxFailed) MarshalText() ([]byte, error)  { return name(EventOutboxFailed{}) }
func (tagScheduledChanged) MarshalText() ([]byte, error) {
	return name(EventScheduledChanged{})
}
func (tagScheduledSent) MarshalText() ([]byte, error)    { return name(EventScheduledSent{}) }
func (tagScheduledFailed) MarshalText() ([]byte, error)  { return name(EventScheduledFailed{}) }
func (tagSnoozeWoke) MarshalText() ([]byte, error)       { return name(EventSnoozeWoke{}) }
func (tagFollowUpsChanged) MarshalText() ([]byte, error) { return name(EventFollowUpsChanged{}) }
func (tagFollowUpDue) MarshalText() ([]byte, error)      { return name(EventFollowUpDue{}) }
func (tagDavChanged) MarshalText() ([]byte, error)       { return name(EventDavChanged{}) }

func name(e MailEvent) ([]byte, error) { return []byte(e.EventType()), nil }

package model

import "math"

// FollowUpKind is when a reminder is due.
type FollowUpKind string

const (
	// FollowUpNoReply is on a sent message: due unless somebody replied.
	FollowUpNoReply FollowUpKind = "noReply"
	// FollowUpRemind is on any message: due at its time.
	FollowUpRemind FollowUpKind = "remind"
)

// FollowUpAsk is what the editor asks for with "remind me if nobody
// replies": a time, or how long after the message goes out (so a scheduled
// message counts from when it is sent).
type FollowUpAsk struct {
	// At, in milliseconds since the epoch.
	At      *int64 `json:"at,omitzero"`
	AfterMs *int64 `json:"afterMs,omitzero"`
}

// Due is when it is due for a message sent at sentAt; false when it asks
// for nothing.
func (a FollowUpAsk) Due(sentAt int64) (int64, bool) {
	switch {
	case a.At != nil:
		return *a.At, true
	case a.AfterMs != nil:
		after := max(*a.AfterMs, 0)
		if sentAt > math.MaxInt64-after {
			return math.MaxInt64, true
		}
		return sentAt + after, true
	}
	return 0, false
}

// FollowUpItem is a reminder as the interface lists it.
type FollowUpItem struct {
	ID    string       `json:"id"`
	Kind  FollowUpKind `json:"kind"`
	DueAt int64        `json:"dueAt"`
	// Due: in the Follow up list now (otherwise still waiting for its time).
	Due       bool      `json:"due"`
	Subject   string    `json:"subject"`
	People    []Address `json:"people"`
	Folder    string    `json:"folder"`
	UID       uint32    `json:"uid"`
	MessageID *string   `json:"messageId"`
	SentAt    int64     `json:"sentAt"`
}

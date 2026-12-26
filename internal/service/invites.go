package service

import (
	"context"

	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/model"
)

const (
	// answersKey has the user's answers to invitations in the store, by
	// model.Invite.ResponseKey.
	answersKey = "inviteResponses"
	// maxAnswers is how many are remembered; the oldest go first.
	maxAnswers = 2000
)

// inviteAnswer is the user's answer to an invitation (calendar.respond).
type inviteAnswer struct {
	Folder string `json:"folder"`
	UID    uint32 `json:"uid"`
	// Part and EventUID are those of the model.Invite.
	Part     string         `json:"part"`
	EventUID string         `json:"eventUid"`
	Status   model.PartStat `json:"status"`
	Comment  *string        `json:"comment"`
	// Subject in the interface's language; nil: English.
	Subject  *string `json:"subject"`
	SaveCopy bool    `json:"saveCopy" default:"true"`
}

// inviteAnswered is what answering did, in the calendar too when there is
// one.
type inviteAnswered struct {
	model.MyResponse
	Calendar *dav.CalendarOutcome `json:"calendar,omitzero"`
}

// annotateInvites fills in what the engine knows of the invitations in a
// message: which attendee is the user, their answer, whether they can answer
// and whether the event is in a calendar.
func (c *Client) annotateInvites(message *model.Message) {}

// respondInvite answers an invitation: a reply to the organizer, the answer
// remembered, and the event put in or taken out of the calendar.
func (c *Client) respondInvite(ctx context.Context, answer inviteAnswer) (inviteAnswered, error) {
	return inviteAnswered{}, errMissing
}

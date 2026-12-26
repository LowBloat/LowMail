package service

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/calendar"
	"github.com/LowBloat/LowMail/internal/compose"
	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/message"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

// Calendar invitations in the reading pane, and the user's answers: the
// engine builds the iTIP REPLY (calendar.BuildReply), sends it to the
// organizer from the identity that was invited, keeps a copy in Sent when
// asked, and remembers the answer per event (UID and RECURRENCE-ID) with the
// SEQUENCE it answered, so the card shows it and tells when the organizer
// changed the event since.

const (
	// answersKey has the user's answers to invitations in the store, by
	// model.Invite.ResponseKey.
	answersKey = "inviteResponses"
	// maxAnswers is how many are remembered; the oldest go first.
	maxAnswers = 2000
	// maxComment and maxReplySubject are in characters.
	maxComment      = 4000
	maxReplySubject = 300
)

// savedAnswer is an answer as the store has it.
type savedAnswer struct {
	Sequence uint32         `json:"sequence"`
	Status   model.PartStat `json:"status"`
	// At is when, in milliseconds since the epoch.
	At int64 `json:"at"`
}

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
func (c *Client) annotateInvites(message *model.Message) {
	if len(message.Invites) == 0 {
		return
	}
	mine := c.myAddresses()
	answers, _, _ := c.store.Value[map[string]*savedAnswer](c.owner, answersKey)
	for i := range message.Invites {
		invite := &message.Invites[i]
		c.annotateInvite(invite, mine)
		invite.Response = responseTo(invite, answers[invite.ResponseKey()])
	}
}

func (c *Client) annotateInvite(invite *model.Invite, mine map[string]bool) {
	for i := range invite.Attendees {
		a := &invite.Attendees[i]
		a.Me = mine[netx.LowerASCII(a.Email)]
	}
	invite.InCalendar = c.inCalendar(strings.TrimSpace(invite.UID))
	invite.CanRespond = invite.Method == model.MethodRequest && invite.UID != "" &&
		invite.Organizer != nil && !mine[netx.LowerASCII(invite.Organizer.Email)] &&
		model.Str(invite.Status) != "cancelled"
}

// ownAttendee is the user among the attendees; nil when they are not listed.
func ownAttendee(invite *model.Invite) *model.Attendee {
	if i := slices.IndexFunc(invite.Attendees, func(a model.Attendee) bool { return a.Me }); i >= 0 {
		return &invite.Attendees[i]
	}
	return nil
}

// responseTo is what the card shows as the user's answer: the saved one (nil:
// none) or what the organizer lists.
func responseTo(invite *model.Invite, saved *savedAnswer) *model.MyResponse {
	if saved != nil && saved.Sequence >= invite.Sequence {
		return &model.MyResponse{Status: saved.Status, At: &saved.At, Current: true}
	}
	// The user answered an earlier version, or not from here: what the
	// organizer lists now counts, if anything.
	if a := ownAttendee(invite); a != nil && a.Status != model.PartNeedsAction {
		return &model.MyResponse{Status: a.Status, Current: true}
	}
	if saved != nil {
		return &model.MyResponse{Status: saved.Status, At: &saved.At}
	}
	return nil
}

// respondInvite answers an invitation: a reply to the organizer, the answer
// remembered, and the event put in or taken out of the calendar.
func (c *Client) respondInvite(ctx context.Context, answer inviteAnswer) (inviteAnswered, error) {
	switch answer.Status {
	case model.PartAccepted, model.PartTentative, model.PartDeclined:
	default:
		return inviteAnswered{}, apperr.NewInvalid("Answer with accepted, tentative or declined.")
	}
	raw, err := c.raw(ctx, answer.Folder, answer.UID)
	if err != nil {
		return inviteAnswered{}, err
	}
	gone := apperr.NewNotFound("The invitation is no longer in this message.")
	event := calendar.CalendarIn(raw, answer.Part, answer.EventUID)
	if event == nil {
		return inviteAnswered{}, gone
	}
	invite := calendar.InviteFrom(event, answer.Part)
	if invite == nil {
		return inviteAnswered{}, gone
	}
	c.annotateInvite(invite, c.myAddresses())
	if !invite.CanRespond {
		return inviteAnswered{}, apperr.NewInvalid("This invitation cannot be answered.")
	}
	original, err := message.Parse(raw, answer.Folder, answer.UID, model.Flags{}, message.ReadOptions{})
	if err != nil {
		return inviteAnswered{}, err
	}
	from, attendee, err := c.invited(invite, original)
	if err != nil {
		return inviteAnswered{}, err
	}
	for _, email := range []string{invite.Organizer.Email, from.Email} {
		if err := address.Validate(email); err != nil {
			return inviteAnswered{}, err
		}
	}

	comment := firstChars(strings.TrimSpace(model.Str(answer.Comment)), maxComment)
	itip, ok := calendar.BuildReply(event, attendee, answer.Status, comment, time.Now().UTC())
	if !ok {
		return inviteAnswered{}, gone
	}
	subject := firstChars(oneLine(model.Str(answer.Subject)), maxReplySubject)
	if subject == "" {
		subject = map[model.PartStat]string{
			model.PartAccepted: "Accepted", model.PartTentative: "Tentative", model.PartDeclined: "Declined",
		}[answer.Status] + ": " + invite.Summary
	}
	text := subject + "\n"
	if comment != "" {
		text += "\n" + comment + "\n"
	}
	reply := compose.BuildInviteReply(compose.InviteReply{
		From: from, To: *invite.Organizer, Subject: subject, Text: text, Calendar: itip, InReplyTo: model.Str(original.MessageID),
	})

	if err := c.sendInviteReply(ctx, from, *invite.Organizer, reply, answer.SaveCopy); err != nil {
		return inviteAnswered{}, err
	}
	saved := savedAnswer{Sequence: invite.Sequence, Status: answer.Status, At: nowMS()}
	if err := c.rememberAnswer(invite.ResponseKey(), saved); err != nil {
		return inviteAnswered{}, err
	}
	return inviteAnswered{
		MyResponse: model.MyResponse{Status: saved.Status, At: &saved.At, Current: true},
		Calendar:   c.davFileInvite(ctx, event, answer.Status),
	}, nil
}

// invited is who answers an invitation: from is the identity that was invited,
// and attendee has the address as the organizer listed it.
func (c *Client) invited(invite *model.Invite, original *model.Message) (from, attendee model.Address, err error) {
	identities, err := c.identities()
	if err != nil {
		return from, attendee, err
	}
	listed := ownAttendee(invite)
	var identity *model.Identity
	if listed != nil {
		if i := slices.IndexFunc(identities, func(i model.Identity) bool { return sameAddress(i.Email, listed.Email) }); i >= 0 {
			identity = &identities[i]
		}
	}
	if identity == nil {
		identity = compose.PickIdentity(original, identities)
	}
	from = c.accountAddress()
	if identity != nil {
		from = model.NewAddress(identity.Name, identity.Email)
	}
	attendee = from
	if listed != nil {
		attendee.Email = listed.Email
	}
	return from, attendee, nil
}

// sendInviteReply sends an answer to the organizer. The copy in Sent comes
// after that: without it the answer is given all the same.
func (c *Client) sendInviteReply(ctx context.Context, from, organizer model.Address, reply compose.Built, saveCopy bool) error {
	ctx, done := c.mustFinish(ctx)
	defer done()
	if err := c.handOver(ctx, from.Email, []string{organizer.Email}, reply.Raw); err != nil {
		return err
	}
	if saveCopy {
		c.saveSent(ctx, reply)
	}
	return nil
}

// rememberAnswer keeps an answer by its model.Invite.ResponseKey.
func (c *Client) rememberAnswer(key string, answer savedAnswer) error {
	return c.store.UpdateValue(c.owner, answersKey, func(answers *map[string]savedAnswer) error {
		if *answers == nil {
			*answers = map[string]savedAnswer{}
		}
		all := *answers
		all[key] = answer
		if extra := len(all) - maxAnswers; extra > 0 {
			keys := make([]string, 0, len(all))
			for k := range all {
				keys = append(keys, k)
			}
			slices.SortFunc(keys, func(a, b string) int {
				return cmp.Or(cmp.Compare(all[a].At, all[b].At), strings.Compare(a, b))
			})
			for _, k := range keys[:extra] {
				delete(all, k)
			}
		}
		return nil
	})
}

// oneLine makes text fit in a header field.
func oneLine(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
}

// firstChars is s, or its first n characters.
func firstChars(s string, n int) string {
	for i := range s {
		if n--; n < 0 {
			return s[:i]
		}
	}
	return s
}

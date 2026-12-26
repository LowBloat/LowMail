package service

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/calendar"
	"github.com/LowBloat/LowMail/internal/message"
	"github.com/LowBloat/LowMail/internal/model"
)

// invitationIn is the invitation of a message, by the start of its
// Message-ID, and the UID of the message.
func invitationIn(t *testing.T, c *Client, id string) (model.Invite, uint32) {
	t.Helper()
	page := must(c.list(t.Context(), listQuery{folder: "INBOX", limit: maxPage, sort: model.DefaultSort(), filter: &model.Filter{}}))(t)
	for _, m := range page.Items {
		if model.Str(m.MessageID) == id {
			full := must(c.message(t.Context(), "INBOX", m.UID, reading{}))(t)
			if len(full.Invites) != 1 {
				t.Fatalf("%s has %d invitations", id, len(full.Invites))
			}
			return full.Invites[0], m.UID
		}
	}
	t.Fatalf("no message %s", id)
	return model.Invite{}, 0
}

func respondParams(uid uint32, invite *model.Invite, more string) string {
	return fmt.Sprintf(`{"folder": "INBOX", "uid": %d, "part": %q, "eventUid": %q, %s}`, uid, invite.Part, invite.UID, more)
}

func TestInvitationsAndReplies(t *testing.T) {
	c, server := signIn(t)
	invite, uid := invitationIn(t, c, "invite-request.seed@lowmail.test")
	if invite.Method != model.MethodRequest || invite.Summary != "Revisão do roadmap Q1" || !invite.CanRespond || invite.Response != nil || invite.InCalendar {
		t.Errorf("%+v", invite)
	}
	if a := ownAttendee(&invite); a == nil || a.Email != alice || a.Status != model.PartNeedsAction {
		t.Errorf("the user is %+v", a)
	}
	start := invite.Start
	if start == nil || model.Str(start.TZ) != "America/Sao_Paulo" || !strings.HasSuffix(start.Local, "T14:00:00") || start.UTC == nil {
		t.Fatalf("start %+v", start)
	}
	// São Paulo is UTC-3 all year.
	if wall := must(time.Parse("2006-01-02T15:04:05", start.Local))(t); *start.UTC != wall.Add(3*time.Hour).UnixMilli() {
		t.Errorf("%s is %d", start.Local, *start.UTC)
	}

	wantError(t, rpcError(t, c, "calendar.respond", respondParams(uid, &invite, `"status": "needsAction"`)),
		apperr.Invalid, "Answer with accepted, tentative or declined.")
	other := invite
	other.UID = "another@event"
	wantError(t, rpcError(t, c, "calendar.respond", respondParams(uid, &other, `"status": "accepted"`)),
		apperr.NotFound, "The invitation is no longer in this message.")

	answer := rpc[map[string]any](t, c, "calendar.respond", respondParams(uid, &invite,
		`"status": "accepted", "comment": " Até lá, levo os números. ", "subject": "Aceito: Revisão\r\n do roadmap Q1"`))
	if answer["status"] != "accepted" || answer["current"] != true || answer["at"] == nil {
		t.Errorf("%v", answer)
	}
	if _, there := answer["calendar"]; there {
		t.Errorf("a calendar without one: %v", answer)
	}

	const subject = "Aceito: Revisão   do roadmap Q1"
	out := server.Outbound()
	if len(out) != 1 || out[0].From != alice || !slices.Equal(out[0].Rcpt, []string{"mariana.costa@acme.com.br"}) {
		t.Fatalf("sent %+v", out)
	}
	raw := out[0].Raw
	reply := must(message.Parse(raw, "x", 1, model.Flags{}, message.ReadOptions{}))(t)
	if reply.Subject != subject || model.Str(reply.InReplyTo) != "invite-request.seed@lowmail.test" ||
		len(reply.To) != 1 || reply.To[0].Email != "mariana.costa@acme.com.br" || !slices.Equal(strings.Fields(model.Str(reply.Text)), strings.Fields(subject+" Até lá, levo os números.")) {
		t.Errorf("%+v\n%s", reply, raw)
	}
	card := reply.Invites[0]
	if card.Method != model.MethodReply || card.UID != invite.UID || card.Sequence != 0 || len(card.Attendees) != 1 ||
		card.Attendees[0].Email != alice || card.Attendees[0].Status != model.PartAccepted ||
		card.Organizer.Email != "mariana.costa@acme.com.br" || *card.Start.UTC != *start.UTC {
		t.Errorf("%+v", card)
	}
	part := must(message.ExtractPart(raw, card.Part))(t)
	if part.ContentType != "text/calendar" {
		t.Errorf("the calendar is %s", part.ContentType)
	}
	cal := calendar.Parse(string(part.Data))[0]
	event := calendar.MainEvent(cal)
	if cal.Prop("METHOD").Value != "REPLY" || event.Text("COMMENT") != "Até lá, levo os números." || !strings.HasSuffix(event.Prop("DTSTAMP").Value, "Z") {
		t.Errorf("%s", part.Data)
	}

	// A copy in Sent, and the card remembers the answer.
	if !slices.Contains(subjectsIn(t, c, "Sent"), subject) {
		t.Error("no copy in Sent")
	}
	again, _ := invitationIn(t, c, "invite-request.seed@lowmail.test")
	if r := again.Response; r == nil || r.Status != model.PartAccepted || !r.Current || r.At == nil {
		t.Errorf("%+v", r)
	}

	// Without a copy, a comment or a subject.
	rpc[any](t, c, "calendar.respond", respondParams(uid, &invite, `"status": "declined", "saveCopy": false`))
	out = server.Outbound()
	if reply := must(message.Parse(out[len(out)-1].Raw, "x", 1, model.Flags{}, message.ReadOptions{}))(t); reply.Subject != "Declined: Revisão do roadmap Q1" ||
		strings.TrimSpace(model.Str(reply.Text)) != reply.Subject {
		t.Errorf("%q: %q", reply.Subject, model.Str(reply.Text))
	}
	if slices.Contains(subjectsIn(t, c, "Sent"), "Declined: Revisão do roadmap Q1") {
		t.Error("a copy that nobody wanted")
	}
}

// Once the reply is on its way, a page that closes changes nothing.
func TestAnswerOutlivesItsPage(t *testing.T) {
	server := startServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	at := editingProxy(t, server.SMTPAddr(), func(line string) string {
		if line == "DATA\r\n" {
			cancel()
		}
		return line
	}, func(line string) string { return line })
	c := open(t, options(t, server, alice, func(o *Options) { o.Account.SMTP = at }))
	invite, uid := invitationIn(t, c, "invite-request.seed@lowmail.test")
	c.Dispatch(ctx, "calendar.respond", jsontext.Value(respondParams(uid, &invite, `"status": "accepted"`)))
	if ctx.Err() == nil || len(server.Outbound()) != 1 {
		t.Fatalf("sent %d messages", len(server.Outbound()))
	}
	if !slices.Contains(subjectsIn(t, c, "Sent"), "Accepted: "+invite.Summary) {
		t.Error("no copy in Sent")
	}
	if again, _ := invitationIn(t, c, "invite-request.seed@lowmail.test"); again.Response == nil || again.Response.Status != model.PartAccepted {
		t.Errorf("the answer is not remembered: %+v", again.Response)
	}
}

func TestInvitationsThatCannotBeAnswered(t *testing.T) {
	c, server := signIn(t)
	cancel, uid := invitationIn(t, c, "invite-cancel.seed@lowmail.test")
	if cancel.Method != model.MethodCancel || model.Str(cancel.Status) != "cancelled" || cancel.CanRespond {
		t.Errorf("%+v", cancel)
	}
	wantError(t, rpcError(t, c, "calendar.respond", respondParams(uid, &cancel, `"status": "accepted"`)),
		apperr.Invalid, "This invitation cannot be answered.")
	// The user organized it.
	answered, _ := invitationIn(t, c, "invite-reply.seed@lowmail.test")
	if a := answered.Attendees[0]; answered.Method != model.MethodReply || answered.CanRespond ||
		model.Str(a.Name) != "Sarah Johnson" || a.Status != model.PartAccepted {
		t.Errorf("%+v", answered)
	}
	allDay, _ := invitationIn(t, c, "invite-allday.seed@lowmail.test")
	if allDay.Method != model.MethodPublish || !allDay.Start.AllDay || allDay.CanRespond {
		t.Errorf("%+v", allDay)
	}
	recurring, _ := invitationIn(t, c, "invite-recurring.seed@lowmail.test")
	if r := recurring.Recurrence; r == nil || r.Freq != "weekly" || r.Count == nil || *r.Count != 24 ||
		!slices.Equal(r.ByDay, []string{"MO", "WE", "FR"}) || recurring.End == nil {
		t.Errorf("%+v", recurring)
	}
	// Inline and attached: one card.
	zone, _ := invitationIn(t, c, "invite-timezone.seed@lowmail.test")
	if model.Str(zone.Start.TZ) != "America/New_York" || zone.Start.UTC == nil {
		t.Errorf("%+v", zone.Start)
	}
	if out := server.Outbound(); len(out) != 0 {
		t.Errorf("sent %d messages", len(out))
	}
}

func TestInvitationToAnotherAddress(t *testing.T) {
	c, server := signIn(t)
	const alias = "vendas@lowmail.test"
	identities := must(c.identities())(t)
	second := identities[0]
	second.ID, second.Name, second.Email, second.IsDefault = "", "Vendas", alias, false
	must(c.store.SaveIdentity(c.owner, second))(t)

	uid := server.Deliver(alice, "INBOX", bytes.ReplaceAll([]byte(`From: Ana <ana@example.com>
To: Vendas@LowMail.test
Subject: Convite
Message-ID: <alias@example.com>
Content-Type: text/calendar; method=REQUEST; charset=utf-8

BEGIN:VCALENDAR
METHOD:REQUEST
BEGIN:VEVENT
UID:alias@example.com
DTSTART:20270110T120000Z
SUMMARY:Reunião
ORGANIZER:mailto:ana@example.com
ATTENDEE:mailto:Vendas@LowMail.test
END:VEVENT
END:VCALENDAR
`), []byte("\n"), []byte("\r\n")))
	invite, _ := invitationIn(t, c, "alias@example.com")
	rpc[any](t, c, "calendar.respond", respondParams(uid, &invite, `"status": "tentative"`))
	out := server.Outbound()
	reply := must(message.Parse(out[0].Raw, "x", 1, model.Flags{}, message.ReadOptions{}))(t)
	if out[0].From != alias || reply.From[0].Email != alias || model.Str(reply.From[0].Name) != "Vendas" ||
		reply.Invites[0].Attendees[0].Email != "Vendas@LowMail.test" || reply.Subject != "Tentative: Reunião" {
		t.Errorf("from %s: %+v, %+v", out[0].From, reply.From, reply.Invites[0].Attendees)
	}
}

func TestAnswerShownOnTheCard(t *testing.T) {
	saved := func(sequence uint32) *savedAnswer {
		return &savedAnswer{Sequence: sequence, Status: model.PartAccepted, At: 1000}
	}
	for _, test := range []struct {
		name   string
		listed model.PartStat
		saved  *savedAnswer
		want   *model.MyResponse
	}{
		{"nothing", model.PartNeedsAction, nil, nil},
		{"only the organizer knows", model.PartDeclined, nil, &model.MyResponse{Status: model.PartDeclined, Current: true}},
		{"answered from here", model.PartNeedsAction, saved(2), &model.MyResponse{Status: model.PartAccepted, At: new(int64(1000)), Current: true}},
		{"answered a later version", model.PartDeclined, saved(3), &model.MyResponse{Status: model.PartAccepted, At: new(int64(1000)), Current: true}},
		{"changed since", model.PartNeedsAction, saved(1), &model.MyResponse{Status: model.PartAccepted, At: new(int64(1000))}},
		{"changed since, and the organizer knows", model.PartTentative, saved(1), &model.MyResponse{Status: model.PartTentative, Current: true}},
	} {
		invite := model.Invite{Sequence: 2, Attendees: []model.Attendee{
			{Email: bob, Status: model.PartAccepted}, {Email: alice, Me: true, Status: test.listed},
		}}
		got, _ := json.Marshal(responseTo(&invite, test.saved))
		want, _ := json.Marshal(test.want)
		if string(got) != string(want) {
			t.Errorf("%s: %s, want %s", test.name, got, want)
		}
	}
}

func TestOldestAnswersAreForgotten(t *testing.T) {
	c, _ := signIn(t)
	answers := map[string]savedAnswer{}
	for i := range maxAnswers {
		answers[fmt.Sprintf("event-%d|", i)] = savedAnswer{Status: model.PartAccepted, At: int64(i)}
	}
	if err := c.store.SetValue(c.owner, answersKey, answers); err != nil {
		t.Fatal(err)
	}
	if err := c.rememberAnswer("new|", savedAnswer{Status: model.PartDeclined, At: maxAnswers}); err != nil {
		t.Fatal(err)
	}
	now, _, err := c.store.Value[map[string]savedAnswer](c.owner, answersKey)
	if err != nil {
		t.Fatal(err)
	}
	delete(answers, "event-0|")
	answers["new|"] = savedAnswer{Status: model.PartDeclined, At: maxAnswers}
	if !maps.Equal(now, answers) {
		t.Errorf("%d answers kept", len(now))
	}
}

func TestTextOfAnswers(t *testing.T) {
	if s := oneLine(" a\r\nb\tc\u0085"); s != "a  b c" {
		t.Errorf("%q", s)
	}
	for _, test := range []struct {
		s    string
		n    int
		want string
	}{{"olá você", 3, "olá"}, {"olá", 3, "olá"}, {"olá", 2, "ol"}, {"", 2, ""}, {"abc", 0, ""}} {
		if got := firstChars(test.s, test.n); got != test.want {
			t.Errorf("%q", got)
		}
	}
}

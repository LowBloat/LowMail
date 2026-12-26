package service

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/followup"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/store"
)

const dayMS = int64(24 * time.Hour / time.Millisecond)

// askingDraft is a message to Bob with a reminder after some days without a
// reply.
func askingDraft(subject string, days int64) model.Draft {
	return model.Draft{
		Mode: model.ComposeNew, To: []model.Address{model.NewAddress("Bob", bob)},
		Subject: subject, Text: "Pode confirmar?", FollowUp: &model.FollowUpAsk{AfterMs: new(days * dayMS)},
	}
}

func followUpRecords(t *testing.T, c *Client) []store.FollowUpRecord {
	t.Helper()
	return must(c.store.FollowUps(c.owner))(t)
}

// makeDue moves the time of a reminder to ago before now.
func makeDue(t *testing.T, c *Client, id string, ago time.Duration) {
	t.Helper()
	if !must(c.store.RescheduleFollowUp(c.owner, id, nowMS()-ago.Milliseconds()))(t) {
		t.Fatalf("no reminder %s", id)
	}
}

func TestRepliesDropRemindersAndTheRestComeDue(t *testing.T) {
	c, server := signIn(t)
	for subject, days := range map[string]int64{"Proposta A": 3, "Contrato B": 3, "Orçamento C": 7} {
		must(c.send(t.Context(), askingDraft(subject, days), true))(t)
	}
	plain := askingDraft("Sem lembrete", 1)
	plain.FollowUp = nil
	must(c.send(t.Context(), plain, true))(t)

	records := followUpRecords(t, c)
	if len(records) != 3 {
		t.Fatalf("%d reminders, want those of the messages that asked", len(records))
	}
	reminder := map[string]store.FollowUpRecord{}
	for _, r := range records {
		reminder[r.Subject] = r
		if r.Kind != model.FollowUpNoReply || r.Folder != "Sent" || r.UID == 0 || r.MessageID == nil {
			t.Errorf("%+v", r)
		}
		if len(r.People) != 1 || model.Str(r.People[0].Name) != "Bob" || r.People[0].Email != bob {
			t.Errorf("people %+v", r.People)
		}
	}
	a, b, loose := reminder["Proposta A"], reminder["Contrato B"], reminder["Orçamento C"]
	if a.DueAt-a.SentAt != 3*dayMS || loose.DueAt-loose.SentAt != 7*dayMS {
		t.Errorf("due after %d and %d ms", a.DueAt-a.SentAt, loose.DueAt-loose.SentAt)
	}
	sent := must(c.summaries(t.Context(), "Sent", []uint32{a.UID}))(t)
	if len(sent) != 1 || model.Str(sent[0].MessageID) != *a.MessageID {
		t.Errorf("the reminder points at %+v", sent)
	}

	// Bob answers A (In-Reply-To) and C (a reply without links); nobody
	// answers B, which Alice writes about again herself.
	soon := time.Now().Add(5 * time.Minute).Format(time.RFC1123Z)
	for _, m := range []struct{ from, subject, id, extra string }{
		{"Bob <" + bob + ">", "Re: Proposta A", "reply-a", "In-Reply-To: <" + *a.MessageID + ">\r\n"},
		{bob, "RE: Orçamento C", "reply-c", ""},
		{alice, "Re: Contrato B", "nudge-b", "In-Reply-To: <" + *b.MessageID + ">\r\n"},
	} {
		server.Deliver(alice, "INBOX", fmt.Appendf(nil, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@lowmail.test>\r\n%s\r\nOk.\r\n",
			m.from, alice, m.subject, soon, m.id, m.extra))
	}

	events, cancel := c.Subscribe()
	defer cancel()
	makeDue(t, c, a.ID, 3*time.Second)
	makeDue(t, c, loose.ID, 2*time.Second)
	makeDue(t, c, b.ID, time.Second)
	c.RunDue(t.Context(), nowMS())
	due := waitEvent[model.EventFollowUpDue](t, events, nil)
	if due.ID != b.ID || due.Kind != model.FollowUpNoReply || due.Subject != "Contrato B" {
		t.Errorf("%+v came due", due)
	}
	left := followUpRecords(t, c)
	if len(left) != 1 || left[0].ID != b.ID || left[0].State != store.FollowUpDue {
		t.Fatalf("left %+v, want only the one without an answer", left)
	}

	// Listed as due; found again after it moved; put off; done.
	list := rpc[[]model.FollowUpItem](t, c, "followups.list", `{}`)
	if len(list) != 1 || !list[0].Due || list[0].Kind != model.FollowUpNoReply {
		t.Errorf("%+v", list)
	}
	archived := must(c.archive(t.Context(), "Sent", []uint32{b.UID}))(t)
	id := fmt.Sprintf(`{"id": %q}`, b.ID)
	found := rpc[*model.MessageRef](t, c, "followups.locate", id)
	if found == nil || found.Folder != archived.Folder {
		t.Fatalf("found at %+v, archived in %s", found, archived.Folder)
	}
	if r := followUpRecords(t, c)[0]; r.Folder != found.Folder || r.UID != found.UID {
		t.Errorf("the new place was not kept: %+v", r)
	}
	again := rpc[model.FollowUpItem](t, c, "followups.reschedule", fmt.Sprintf(`{"id": %q, "dueAt": %d}`, b.ID, nowMS()+dayMS))
	if again.Due {
		t.Errorf("%+v", again)
	}
	// Deleted for good, it is nowhere.
	must(c.deleteMessages(t.Context(), found.Folder, []uint32{found.UID}, true))(t)
	if found := rpc[*model.MessageRef](t, c, "followups.locate", id); found != nil {
		t.Errorf("found at %+v", found)
	}
	rpc[any](t, c, "followups.delete", id)
	if left := followUpRecords(t, c); len(left) != 0 {
		t.Errorf("left %+v", left)
	}
	if err := rpcError(t, c, "followups.locate", id); err.Kind != apperr.NotFound {
		t.Error(describe(err))
	}
}

func TestReplyInAnotherFolder(t *testing.T) {
	c, server := signIn(t)
	must(c.send(t.Context(), askingDraft("Proposta", 3), true))(t)
	r := followUpRecords(t, c)[0]
	if must(c.hasReply(t.Context(), &r))(t) {
		t.Error("an answer before anyone wrote")
	}
	archive := must(c.ensureRole(t.Context(), model.RoleArchive))(t)
	server.Deliver(alice, archive, fmt.Appendf(nil, "From: %s\r\nSubject: Fechado\r\nDate: %s\r\nReferences: <other@x> <%s>\r\n\r\nOk.\r\n",
		bob, time.Now().Format(time.RFC1123Z), *r.MessageID))
	if !must(c.hasReply(t.Context(), &r))(t) {
		t.Error("the answer in the archive was not found")
	}
	// Nothing to look for.
	if r.MessageID = nil; must(c.hasReply(t.Context(), &store.FollowUpRecord{Kind: model.FollowUpNoReply}))(t) {
		t.Error("an answer to nothing")
	}

	// Without the server nobody knows: the reminder must not come due as if
	// there were no answer.
	r = followUpRecords(t, c)[0]
	server.Shutdown()
	if found, err := c.hasReply(t.Context(), &r); !apperr.IsConnection(err) || found {
		t.Errorf("%v, %v", found, err)
	}
}

func TestReminderTimesOfSentMail(t *testing.T) {
	c, _ := signIn(t)
	for _, test := range []struct {
		name  string
		ask   *model.FollowUpAsk
		sent  *model.MessageRef
		after time.Duration
	}{
		{"none", nil, nil, 0},
		{"asks for nothing", &model.FollowUpAsk{}, nil, 0},
		{"already past", &model.FollowUpAsk{At: new(int64(1000))}, nil, followup.MinAhead},
		{"too far", &model.FollowUpAsk{AfterMs: new(100 * 365 * dayMS)}, &model.MessageRef{Folder: "Sent", UID: 7}, scheduled.MaxAhead},
	} {
		draft := askingDraft(test.name, 1)
		draft.FollowUp, draft.Bcc = test.ask, []model.Address{model.NewAddress("", "c@x.com")}
		c.recordSentFollowUp(&draft, "<id@x>", test.sent)
		records := followUpRecords(t, c)
		i := slices.IndexFunc(records, func(r store.FollowUpRecord) bool { return r.Subject == test.name })
		if test.after == 0 {
			if i >= 0 {
				t.Errorf("%s: %+v", test.name, records[i])
			}
			continue
		}
		if i < 0 {
			t.Errorf("%s: no reminder", test.name)
			continue
		}
		r := records[i]
		if r.DueAt-r.SentAt != test.after.Milliseconds() || model.Str(r.MessageID) != "id@x" || len(r.People) != 2 {
			t.Errorf("%s: %+v", test.name, r)
		}
		if test.sent != nil && (r.Folder != test.sent.Folder || r.UID != test.sent.UID) {
			t.Errorf("%s: at %s %d", test.name, r.Folder, r.UID)
		}
	}
}

func TestRemindAboutAnyMessage(t *testing.T) {
	c, _ := signIn(t)
	m := newestIn(t, c, "INBOX")
	remind := func(uid uint32, dueAt int64) string {
		return fmt.Sprintf(`{"folder": "INBOX", "uid": %d, "dueAt": %d}`, uid, dueAt)
	}
	wantError(t, rpcError(t, c, "followups.remind", remind(m.UID, nowMS()+1000)), apperr.Invalid, "Pick a time in the future.")
	wantError(t, rpcError(t, c, "followups.remind", remind(999_999, nowMS()+3_600_000)), apperr.NotFound, "The message no longer exists.")
	item := rpc[model.FollowUpItem](t, c, "followups.remind", remind(m.UID, nowMS()+3_600_000))
	if item.Kind != model.FollowUpRemind || item.Subject != m.Subject || item.Due || item.SentAt != m.Date ||
		len(item.People) != 1 || item.People[0].Email != m.From[0].Email {
		t.Errorf("%+v", item)
	}
	if now := newestIn(t, c, "INBOX"); now.UID != m.UID {
		t.Error("the message moved")
	}
	if owners := must(c.store.OwnersWithTimers())(t); !slices.Equal(owners, []string{alice}) {
		t.Errorf("owners %q", owners)
	}

	events, cancel := c.Subscribe()
	defer cancel()
	makeDue(t, c, item.ID, time.Millisecond)
	c.RunDue(t.Context(), nowMS())
	if due := waitEvent[model.EventFollowUpDue](t, events, nil); due.ID != item.ID || due.Kind != model.FollowUpRemind {
		t.Errorf("%+v", due)
	}
	found := rpc[*model.MessageRef](t, c, "followups.locate", fmt.Sprintf(`{"id": %q}`, item.ID))
	if found == nil || *found != (model.MessageRef{Folder: "INBOX", UID: m.UID}) {
		t.Errorf("found at %+v", found)
	}
	wantError(t, rpcError(t, c, "followups.nope", `{}`), apperr.NotFound, "Unknown method: followups.nope")
}

func TestSavedDraftKeepsItsReminder(t *testing.T) {
	c, _ := signIn(t)
	saved := must(c.saveDraft(t.Context(), askingDraft("Rascunho com lembrete", 3)))(t)
	if saved.DraftRef == nil {
		t.Fatal("the draft has no place")
	}
	again := rpc[model.Draft](t, c, "compose.prepare", fmt.Sprintf(`{"mode": "draft", "source": {"folder": %q, "uid": %d}, "html": true}`,
		saved.DraftRef.Folder, saved.DraftRef.UID))
	if again.FollowUp == nil || again.FollowUp.At != nil || again.FollowUp.AfterMs == nil || *again.FollowUp.AfterMs != 3*dayMS {
		t.Errorf("%+v", again.FollowUp)
	}
}

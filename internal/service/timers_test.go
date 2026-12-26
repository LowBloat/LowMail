package service

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/store"
)

func fromNow(d time.Duration) int64 { return nowMS() + d.Milliseconds() }

// inboxRows are the messages of the inbox, as the interface lists them.
func inboxRows(t *testing.T, c *Client) []model.MessageSummary {
	t.Helper()
	return listOf(t, c, inbox, maxPage).Items
}

// withID finds a message by its Message-ID, which stays when it moves.
func withID(items []model.MessageSummary, id *string) *model.MessageSummary {
	if i := slices.IndexFunc(items, func(m model.MessageSummary) bool { return model.Str(m.MessageID) == model.Str(id) }); i >= 0 {
		return &items[i]
	}
	return nil
}

// snoozedNow are the records of alice's snoozed messages.
func snoozedNow(t *testing.T, db *store.Store) []store.SnoozeRecord {
	t.Helper()
	return must(db.Snoozes(alice))(t)
}

// snoozesPass lets the time of every snoozed message pass.
func snoozesPass(t *testing.T, db *store.Store) {
	t.Helper()
	for _, r := range snoozedNow(t, db) {
		if r.State == store.Snoozed {
			r.WakeAt = nowMS() - 1000
			if err := db.AddSnooze(alice, &r); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestSnoozeWakesAtSignIn(t *testing.T) {
	ctx := t.Context()
	c, server := signIn(t)
	db := c.Store()
	page := inboxRows(t, c)
	oldest := page[len(page)-1]
	if oldest.MessageID == nil {
		t.Fatal("no Message-ID")
	}
	if err := c.setFlags(ctx, inbox, []uint32{oldest.UID}, flagChange{Seen: model.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	call := func(until int64) string {
		return fmt.Sprintf(`{"folder": "INBOX", "uids": [%d], "until": %d}`, oldest.UID, until)
	}
	for until, text := range map[int64]string{
		fromNow(time.Second):                      "Pick a time in the future.",
		fromNow(scheduled.MaxAhead + time.Minute): "Pick a date within the next five years.",
	} {
		if err := rpcError(t, c, "messages.snooze", call(until)); err.Kind != apperr.Invalid || err.Message != text {
			t.Errorf("until %d: %v", until, describe(err))
		}
	}

	there := rpc[moved](t, c, "messages.snooze", call(fromNow(time.Hour)))
	folders := must(c.listFolders(ctx, false))(t)
	if !slices.ContainsFunc(folders, func(f model.Folder) bool {
		return f.Path == there.Folder && f.Role == model.RoleSnoozed
	}) {
		t.Errorf("no folder for snoozed messages in %+v", folders)
	}
	if withID(inboxRows(t, c), oldest.MessageID) != nil {
		t.Error("still in the inbox")
	}
	if m := withID(listOf(t, c, there.Folder, 50).Items, oldest.MessageID); m == nil || m.Snooze == nil || m.Snooze.Back || !slices.Equal(there.UIDs, []uint32{m.UID}) {
		t.Errorf("in %+v: %+v", there, m)
	}

	// Its time passes with nobody signed in: the next sign-in wakes it.
	c.Close()
	snoozesPass(t, db)
	c = open(t, options(t, server, alice, func(o *Options) { o.Store = db }))
	waitFor(t, "the message on top of the inbox", func() bool {
		return model.Str(inboxRows(t, c)[0].MessageID) == *oldest.MessageID
	})
	waitFor(t, "its mark", func() bool {
		m := inboxRows(t, c)[0]
		return !m.Flags.Seen && m.Snooze != nil && m.Snooze.Back
	})
	if withID(listOf(t, c, there.Folder, 50).Items, oldest.MessageID) != nil {
		t.Error("still in Snoozed")
	}
	// Only where the newest are first there is a top.
	woke := inboxRows(t, c)[0]
	for order, top := range map[model.Sort]bool{
		{Field: model.SortDate, Descending: true}:    true,
		{Field: model.SortArrival, Descending: true}: true,
		{Field: model.SortDate}:                      false,
		{Field: model.SortSubject, Descending: true}: false,
	} {
		if back := c.backFromSnooze(inbox, order); back[woke.UID] != top || len(back) > 1 {
			t.Errorf("%+v: back %v", order, back)
		}
	}
	// Once read it is a message like the others, in its place.
	if err := c.setFlags(ctx, inbox, []uint32{woke.UID}, flagChange{Seen: model.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	page = inboxRows(t, c)
	if last := page[len(page)-1]; model.Str(last.MessageID) != *oldest.MessageID {
		t.Errorf("the last one is %q", last.Subject)
	}
}

func TestSnoozeAgainUnsnoozeAndWakeSignedIn(t *testing.T) {
	ctx := t.Context()
	c, _ := signIn(t, withCopy(""))
	db := c.Store()
	page := inboxRows(t, c)
	a, b := page[0], page[1]
	there := must(c.snooze(ctx, inbox, []uint32{b.UID, a.UID, b.UID}, fromNow(time.Hour)))(t)
	records := snoozedNow(t, db)
	if len(records) != 2 || len(there.UIDs) != 2 {
		t.Fatalf("%d records, moved %+v", len(records), there)
	}
	for _, r := range records {
		if r.Origin != inbox || r.Folder != there.Folder || r.State != store.Snoozed {
			t.Errorf("%+v", r)
		}
	}

	// Snoozed again where it is: only the time changes.
	rows := listOf(t, c, there.Folder, 50).Items
	aThere, bThere := withID(rows, a.MessageID), withID(rows, b.MessageID)
	later := fromNow(2 * time.Hour)
	again := must(c.snooze(ctx, there.Folder, []uint32{bThere.UID}, later))(t)
	if again.Folder != there.Folder || len(again.UIDs) != 0 {
		t.Errorf("%+v", again)
	}
	if m := must(c.summaries(ctx, there.Folder, []uint32{bThere.UID}))(t); len(m) != 1 || m[0].Snooze == nil || m[0].Snooze.Until != later {
		t.Errorf("%+v", m)
	}
	if records := snoozedNow(t, db); len(records) != 2 || records[1].WakeAt != later || records[1].Origin != inbox {
		t.Errorf("%+v", records)
	}

	// Back in the inbox now, without a record.
	rpc[any](t, c, "messages.unsnooze", fmt.Sprintf(`{"folder": %q, "uids": [%d]}`, there.Folder, bThere.UID))
	if m := withID(inboxRows(t, c), b.MessageID); m == nil || m.Snooze != nil {
		t.Errorf("unsnoozed: %+v", m)
	}
	if records := snoozedNow(t, db); len(records) != 1 || model.Str(records[0].MessageID) != model.Str(a.MessageID) {
		t.Errorf("%+v", records)
	}

	events, cancel := c.Subscribe()
	defer cancel()
	snoozesPass(t, db)
	c.wake.Notify()
	if e := waitEvent[model.EventSnoozeWoke](t, events, nil); e != (model.EventSnoozeWoke{Folder: inbox, Count: 1}) {
		t.Errorf("%+v", e)
	}
	if top := inboxRows(t, c)[0]; model.Str(top.MessageID) != model.Str(aThere.MessageID) || top.Snooze == nil || !top.Snooze.Back || top.Flags.Seen {
		t.Errorf("on top: %+v", top)
	}
	// Snoozed once more, it has one record, not two.
	must(c.snooze(ctx, inbox, []uint32{inboxRows(t, c)[0].UID}, fromNow(time.Hour)))(t)
	if records := snoozedNow(t, db); len(records) != 1 || records[0].State != store.Snoozed || records[0].Folder != there.Folder {
		t.Errorf("%+v", records)
	}
	// None: the folder is known, that is all.
	if none := must(c.snooze(ctx, inbox, nil, fromNow(time.Hour)))(t); none.Folder != there.Folder || len(none.UIDs) != 0 {
		t.Errorf("%+v", none)
	}
}

// Messages wake in the folder they came from, together, or in the inbox when
// that folder is gone. What the user moved out of Snoozed is forgotten.
func TestSnoozeWakesWhereItCanGo(t *testing.T) {
	ctx := t.Context()
	c, _ := signIn(t)
	db := c.Store()
	must(c.listFolders(ctx, false))(t)
	must(c.createFolder(ctx, nil, "Viagem"))(t)
	must(c.listFolders(ctx, false))(t)
	page := inboxRows(t, c)
	must(c.moveMessages(ctx, inbox, []uint32{page[0].UID, page[1].UID}, "Viagem"))(t)
	must(c.moveMessages(ctx, inbox, []uint32{page[2].UID}, "Projetos"))(t)
	projects := listOf(t, c, "Projetos", 10).Items
	until := fromNow(time.Hour)
	must(c.snooze(ctx, "Projetos", []uint32{projects[0].UID, projects[1].UID}, until))(t)
	trip := listOf(t, c, "Viagem", 10).Items
	there := must(c.snooze(ctx, "Viagem", uidsOfRows(trip), until))(t)
	if len(there.UIDs) != 2 || len(snoozedNow(t, db)) != 4 {
		t.Fatalf("%+v, %d records", there, len(snoozedNow(t, db)))
	}
	if err := c.deleteFolder(ctx, "Viagem"); err != nil {
		t.Fatal(err)
	}
	must(c.listFolders(ctx, false))(t)

	// One was archived from Snoozed, and one was moved out and back: it has
	// another UID now.
	snoozed := listOf(t, c, there.Folder, 10).Items
	must(c.archive(ctx, there.Folder, []uint32{withID(snoozed, projects[1].MessageID).UID}))(t)
	must(c.moveMessages(ctx, there.Folder, []uint32{withID(snoozed, trip[0].MessageID).UID}, "Projetos"))(t)
	back := withID(listOf(t, c, "Projetos", maxPage).Items, trip[0].MessageID)
	must(c.moveMessages(ctx, "Projetos", []uint32{back.UID}, there.Folder))(t)

	events, cancel := c.Subscribe()
	defer cancel()
	now := until + 1
	if next := c.wakeSnoozed(ctx, now); next != scheduled.Never {
		t.Errorf("next at %d", next)
	}
	counts := map[string]uint32{}
	for range 2 {
		e := waitEvent[model.EventSnoozeWoke](t, events, nil)
		counts[e.Folder] = e.Count
	}
	if counts[inbox] != 2 || counts["Projetos"] != 1 {
		t.Errorf("woke %v", counts)
	}
	rows := listOf(t, c, "Projetos", maxPage).Items
	if m := withID(rows, projects[0].MessageID); m == nil || m.Flags.Seen || m.Snooze == nil || !m.Snooze.Back {
		t.Errorf("%+v", m)
	}
	for _, m := range trip {
		if m := withID(inboxRows(t, c), m.MessageID); m == nil || m.Flags.Seen || m.Snooze == nil || !m.Snooze.Back {
			t.Errorf("%+v", m)
		}
	}
	if records := snoozedNow(t, db); len(records) != 3 {
		t.Errorf("%+v", records)
	}
	// After some days the marks go.
	c.wakeSnoozed(ctx, until+backFor.Milliseconds()+1)
	if records := snoozedNow(t, db); len(records) != 0 {
		t.Errorf("%+v", records)
	}
}

// Without UIDPLUS the server does not tell the new UIDs: the Message-ID finds
// them, and a message that has none cannot wake by itself.
func TestSnoozeWithoutNewUIDs(t *testing.T) {
	ctx := t.Context()
	server := startServer(t)
	copied := regexp.MustCompile(`\[COPYUID [^\]]*\] `)
	at := editingProxy(t, server.IMAPAddr(), func(line string) string { return line },
		func(line string) string { return copied.ReplaceAllString(line, "") })
	c := open(t, options(t, server, alice, func(o *Options) { o.Account.IMAP = at }))
	nameless := server.Deliver(alice, inbox, []byte("From: x@example.org\r\nSubject: Sem identidade\r\n\r\nOi\r\n"))
	named := server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", "Com identidade", "s1@example.org"), `\Seen`)
	until := fromNow(time.Hour)
	there := must(c.snooze(ctx, inbox, []uint32{nameless, named}, until))(t)
	if len(there.UIDs) != 0 {
		t.Errorf("%+v", there)
	}
	if records := snoozedNow(t, c.Store()); len(records) != 1 || model.Str(records[0].MessageID) != "s1@example.org" {
		t.Errorf("%+v", records)
	}
	if next := c.wakeSnoozed(ctx, until); next != scheduled.Never {
		t.Errorf("next at %d", next)
	}
	if m := inboxRows(t, c)[0]; m.Subject != "Com identidade" || m.Flags.Seen || m.Snooze == nil || !m.Snooze.Back {
		t.Errorf("%+v", m)
	}
	if rows := listOf(t, c, there.Folder, 10).Items; len(rows) != 1 || rows[0].Subject != "Sem identidade" {
		t.Errorf("%+v", rows)
	}
}

// Unsnoozed messages go to their folders; those without a record, or whose
// folder is gone, to the inbox.
func TestUnsnoozeGoesHome(t *testing.T) {
	ctx := t.Context()
	c, _ := signIn(t)
	folder := must(c.ensureRole(ctx, model.RoleSnoozed))(t)
	page := inboxRows(t, c)
	project := listOf(t, c, "Projetos", 10).Items[0]
	must(c.moveMessages(ctx, inbox, []uint32{page[0].UID}, folder))(t)
	must(c.snooze(ctx, inbox, []uint32{page[1].UID}, fromNow(time.Hour)))(t)
	must(c.snooze(ctx, "Projetos", []uint32{project.UID}, fromNow(time.Hour)))(t)
	for _, r := range snoozedNow(t, c.Store()) {
		if r.Origin == inbox {
			r.Origin = "Gone"
			if err := c.Store().AddSnooze(alice, &r); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Put there by another mail app and snoozed by the user: that one has a
	// record from then on, with the inbox as its folder.
	first := withID(listOf(t, c, folder, 10).Items, page[0].MessageID)
	if first.Snooze != nil {
		t.Errorf("%+v", first)
	}
	if err := c.unsnooze(ctx, folder, uidsOfRows(listOf(t, c, folder, 10).Items)); err != nil {
		t.Fatal(err)
	}
	rows := inboxRows(t, c)
	if withID(rows, page[0].MessageID) == nil || withID(rows, page[1].MessageID) == nil || withID(rows, project.MessageID) != nil {
		t.Error("not all where they belong")
	}
	if withID(listOf(t, c, "Projetos", maxPage).Items, project.MessageID) == nil || len(listOf(t, c, folder, 10).Items) != 0 {
		t.Error("not back in its folder")
	}
	if records := snoozedNow(t, c.Store()); len(records) != 0 {
		t.Errorf("%+v", records)
	}
	must(c.moveMessages(ctx, inbox, []uint32{withID(rows, page[0].MessageID).UID}, folder))(t)
	there := listOf(t, c, folder, 10).Items[0]
	must(c.snooze(ctx, folder, []uint32{there.UID}, fromNow(time.Hour)))(t)
	if records := snoozedNow(t, c.Store()); len(records) != 1 || records[0].Origin != inbox || records[0].UID != there.UID {
		t.Errorf("%+v", records)
	}
}

func TestSnoozeRetriesWhenTheServerIsAway(t *testing.T) {
	ctx := t.Context()
	c, server := signIn(t, withCopy(""))
	until := fromNow(time.Hour)
	must(c.snooze(ctx, inbox, []uint32{inboxRows(t, c)[0].UID}, until))(t)

	// Nobody is waiting: nothing is claimed.
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if next := c.wakeSnoozed(ended, until); next != until {
		t.Errorf("next at %d, want %d", next, until)
	}

	server.Shutdown()
	if next := c.wakeSnoozed(ctx, until); next != until+wakeRetry.Milliseconds() {
		t.Errorf("next at %d, want %d", next, until+wakeRetry.Milliseconds())
	}
	if records := snoozedNow(t, c.Store()); len(records) != 1 || records[0].State != store.Snoozed || records[0].WakeAt != until {
		t.Errorf("%+v", records)
	}
	_, err := c.snooze(ctx, inbox, []uint32{listOffline(t, c)[0].UID}, until)
	wantError(t, err, apperr.Network, "")
}

// listOffline is the inbox from the copy.
func listOffline(t *testing.T, c *Client) []model.MessageSummary {
	t.Helper()
	page := must(c.list(t.Context(), newestFirst(inbox, 10)))(t)
	if !page.Offline || len(page.Items) == 0 {
		t.Fatalf("%d rows, offline %v", len(page.Items), page.Offline)
	}
	return page.Items
}

// A message that cannot go back is not lost: its folder is looked up again
// the next time.
func TestSnoozeFindsOutThatTheFolderIsGone(t *testing.T) {
	ctx := t.Context()
	c, server := signIn(t)
	must(c.listFolders(ctx, false))(t)
	must(c.createFolder(ctx, nil, "Viagem"))(t)
	must(c.listFolders(ctx, false))(t)
	page := inboxRows(t, c)
	must(c.moveMessages(ctx, inbox, []uint32{page[0].UID}, "Viagem"))(t)
	until := fromNow(time.Hour)
	must(c.snooze(ctx, "Viagem", uidsOfRows(listOf(t, c, "Viagem", 5).Items), until))(t)
	must(c.folderList(ctx))(t)
	if err := otherDevice(t, server).deleteFolder(ctx, "Viagem"); err != nil {
		t.Fatal(err)
	}
	next := c.wakeSnoozed(ctx, until)
	if next != until+wakeRetry.Milliseconds() {
		t.Fatalf("next at %d", next)
	}
	if next = c.wakeSnoozed(ctx, next); next != scheduled.Never {
		t.Errorf("next at %d", next)
	}
	if m := inboxRows(t, c)[0]; model.Str(m.MessageID) != model.Str(page[0].MessageID) || m.Snooze == nil || !m.Snooze.Back {
		t.Errorf("%+v", m)
	}
}

func TestMarkSnoozed(t *testing.T) {
	c, _ := signIn(t)
	for i, r := range []store.SnoozeRecord{
		{ID: "a", Folder: "Snoozed", UID: 1, MessageID: model.Ptr("x"), WakeAt: 10, State: store.Snoozed},
		{ID: "b", Folder: "Snoozed", UID: 2, WakeAt: 20, State: store.SnoozeBack},
	} {
		r.WakeAt += fromNow(time.Hour)
		if err := c.Store().AddSnooze(alice, &r); err != nil {
			t.Fatal(i, err)
		}
	}
	items := []model.MessageSummary{
		{Folder: "Snoozed", UID: 1, MessageID: model.Ptr("x")},
		{Folder: "Snoozed", UID: 1}, // The server does not say: the same.
		{Folder: "Snoozed", UID: 1, MessageID: model.Ptr("y")},
		{Folder: "Snoozed", UID: 2, MessageID: model.Ptr("y")},
		{Folder: "INBOX", UID: 1, MessageID: model.Ptr("x")},
	}
	c.markSnoozed(items)
	var marks []string
	for _, m := range items {
		if m.Snooze == nil {
			marks = append(marks, "none")
		} else {
			marks = append(marks, fmt.Sprintf("back %v", m.Snooze.Back))
		}
	}
	if want := []string{"back false", "back false", "none", "back true", "none"}; !slices.Equal(marks, want) {
		t.Errorf("%q, want %q", marks, want)
	}
}

func scheduledDraft(t *testing.T, c *Client, subject string) model.Draft {
	t.Helper()
	up := must(c.AddUpload("plano.txt", "text/plain", []byte("passo 1")))(t)
	return model.Draft{
		To: []model.Address{{Email: "someone@example.com"}}, Subject: subject, HTML: model.Ptr("<p>Na hora certa</p>"),
		Attachments: []model.DraftAttachment{{
			AttachmentSource: model.AttachmentSource{Source: model.SourceUpload, ID: up.ID},
			Filename:         up.Filename, ContentType: up.ContentType, Size: up.Size,
		}},
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	return string(must(json.Marshal(v))(t))
}

func TestScheduledGoesOutAtItsTime(t *testing.T) {
	ctx := t.Context()
	c, server := signIn(t)
	written := scheduledDraft(t, c, "Agendada")
	upload := written.Attachments[0].ID
	draft := must(c.saveDraft(ctx, written))(t)
	if draft.DraftRef == nil {
		t.Fatal("the draft was not saved")
	}
	before := len(server.Outbound())
	events, cancel := c.Subscribe()
	defer cancel()
	item := rpc[model.ScheduledItem](t, c, "scheduled.create",
		fmt.Sprintf(`{"draft": %s, "saveCopy": true, "sendAt": %d}`, asJSON(t, draft), fromNow(time.Hour)))
	if item.Files != 1 || item.Subject != "Agendada" || item.Status != model.OutboxWaiting {
		t.Errorf("%+v", item)
	}
	// The list of scheduled messages has it now, and nothing else does.
	waitEvent(t, events, func(e model.EventFolderChanged) bool { return e.Folder == draft.DraftRef.Folder })
	if left := must(c.summaries(ctx, draft.DraftRef.Folder, []uint32{draft.DraftRef.UID}))(t); len(left) != 0 {
		t.Errorf("still a draft: %+v", left)
	}
	if _, _, there := c.uploads.get(upload); there {
		t.Error("the upload is still there")
	}
	if list := rpc[[]model.ScheduledItem](t, c, "scheduled.list", "{}"); len(list) != 1 || len(server.Outbound()) != before {
		t.Errorf("%d scheduled, %d sent", len(list), len(server.Outbound())-before)
	}

	at := fromNow(150 * time.Millisecond)
	rpc[model.ScheduledItem](t, c, "scheduled.reschedule", fmt.Sprintf(`{"id": %q, "sendAt": %d}`, item.ID, at))
	sent := waitEvent[model.EventScheduledSent](t, events, nil)
	if sent.ID != item.ID || !sent.Result.Saved || nowMS() < at {
		t.Errorf("%+v, %d ms after its time", sent, nowMS()-at)
	}
	if left := must(c.scheduled.List())(t); len(left) != 0 {
		t.Errorf("%+v", left)
	}
	out := server.Outbound()
	if len(out) != before+1 || !strings.Contains(string(out[before].Raw), "plano.txt") {
		t.Errorf("%d messages sent, or without the file", len(out)-before)
	}
	copies := 0
	for _, m := range listOf(t, c, "Sent", 50).Items {
		if m.Subject == "Agendada" {
			copies++
		}
	}
	if copies != 1 {
		t.Errorf("%d copies in Sent", copies)
	}
}

func TestScheduledSurvivesARestart(t *testing.T) {
	ctx := t.Context()
	c, server := signIn(t)
	db := c.Store()
	again := func() *Client {
		t.Helper()
		c.Close()
		return open(t, options(t, server, alice, func(o *Options) { o.Store = db }))
	}
	item := must(c.scheduleSend(ctx, scheduledDraft(t, c, "Depois do reinício"), true, fromNow(time.Hour)))(t)
	kept := must(c.scheduleSend(ctx, scheduledDraft(t, c, "Fica para depois"), true, fromNow(time.Hour)))(t)
	before := len(server.Outbound())
	c = again()
	if list := must(c.scheduled.List())(t); len(list) != 2 {
		t.Errorf("%+v", list)
	}
	at := fromNow(50 * time.Minute)
	if changed := rpc[model.ScheduledItem](t, c, "scheduled.reschedule", fmt.Sprintf(`{"id": %q, "sendAt": %d}`, item.ID, at)); changed.SendAt != at {
		t.Errorf("%+v", changed)
	}
	c.Close()
	if len(server.Outbound()) != before {
		t.Error("signing out sent a scheduled message")
	}

	// Its time passes with nobody signed in.
	if _, err := db.Reschedule(alice, item.ID, fromNow(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	c = again()
	waitFor(t, "the message to go out", func() bool { return len(must(c.scheduled.List())(t)) == 1 })
	if left := must(c.scheduled.List())(t); left[0].ID != kept.ID || len(server.Outbound()) != before+1 {
		t.Errorf("%+v left, %d sent", left, len(server.Outbound())-before)
	}

	// Taken back for the editor, with its file.
	cancel := fmt.Sprintf(`{"id": %q}`, kept.ID)
	back := rpc[model.Draft](t, c, "scheduled.cancel", cancel)
	if back.Subject != "Fica para depois" || len(back.To) != 1 || back.To[0].Email != "someone@example.com" || len(back.Attachments) != 1 {
		t.Fatalf("%+v", back)
	}
	a := back.Attachments[0]
	if _, data, _ := c.uploads.get(a.ID); a.Source != model.SourceUpload || a.Filename != "plano.txt" || a.Size != 7 || string(data) != "passo 1" {
		t.Errorf("%+v, %q", a, data)
	}
	if left := must(c.scheduled.List())(t); len(left) != 0 {
		t.Errorf("%+v", left)
	}
	if err := rpcError(t, c, "scheduled.cancel", cancel); err.Kind != apperr.NotFound {
		t.Error(describe(err))
	}
}

// What cannot be sent is said now, not when its time comes, and leaves
// everything as it was.
func TestScheduledIsCheckedFirst(t *testing.T) {
	ctx := t.Context()
	c, _ := signIn(t)
	written := scheduledDraft(t, c, "Sem destino")
	upload := written.Attachments[0].ID
	draft := must(c.saveDraft(ctx, written))(t)
	nobody := draft
	nobody.To = nil
	_, err := c.scheduleSend(ctx, nobody, true, fromNow(time.Hour))
	wantError(t, err, apperr.Invalid, "")
	lost := draft
	lost.Attachments = slices.Clone(draft.Attachments)
	lost.Attachments[0].AttachmentSource = model.AttachmentSource{Source: model.SourceUpload, ID: "gone"}
	if _, err := c.scheduleSend(ctx, lost, true, fromNow(time.Hour)); err == nil {
		t.Error("scheduled without its file")
	}
	_, err = c.scheduleSend(ctx, draft, true, fromNow(scheduled.MaxAhead+time.Hour))
	wantError(t, err, apperr.Invalid, "Pick a date within the next five years.")
	if list := must(c.scheduled.List())(t); len(list) != 0 {
		t.Errorf("%+v", list)
	}
	if left := must(c.summaries(ctx, draft.DraftRef.Folder, []uint32{draft.DraftRef.UID}))(t); len(left) != 1 {
		t.Error("the draft is gone")
	}
	if _, _, there := c.uploads.get(upload); !there {
		t.Error("the file is gone")
	}
}

// Without room for its files, a scheduled message stays scheduled.
func TestScheduledStaysWhenItCannotComeBack(t *testing.T) {
	c, _ := signIn(t)
	draft := scheduledDraft(t, c, "Dois arquivos")
	draft.Attachments = append(draft.Attachments, scheduledDraft(t, c, "").Attachments...)
	item := must(c.scheduleSend(t.Context(), draft, true, fromNow(time.Hour)))(t)
	if _, err := c.cancelScheduled("nothing"); !apperr.Is(err, apperr.NotFound) {
		t.Error(err)
	}
	// Room for one of the files.
	big := make([]byte, MaxUpload)
	var others []string
	for _, data := range [][]byte{big, big, big, big[:MaxUpload-len("passo 1")]} {
		others = append(others, must(c.uploads.add("x", "text/plain", data))(t).ID)
	}
	if _, err := c.cancelScheduled(item.ID); !apperr.Is(err, apperr.TooLarge) {
		t.Errorf("cancelled: %v", err)
	}
	if list := must(c.scheduled.List())(t); len(list) != 1 {
		t.Errorf("%+v", list)
	}
	// The file that did fit does not stay.
	fits := must(c.uploads.add("x", "text/plain", []byte("passo 1")))(t)
	c.uploads.remove(append(others, fits.ID)...)
	if back := must(c.cancelScheduled(item.ID))(t); len(back.Attachments) != 2 {
		t.Errorf("%+v", back.Attachments)
	}
}

// When the server goes away after a move, it is not looked for once more for
// every message of it.
func TestSnoozeStopsLookingWhenTheServerIsGone(t *testing.T) {
	ctx := t.Context()
	server := startServer(t)
	copied := regexp.MustCompile(`\[COPYUID [^\]]*\] `)
	var gone atomic.Bool
	var lookups atomic.Int32
	at := editingProxy(t, server.IMAPAddr(), func(line string) string {
		if gone.Load() && strings.Contains(line, "HEADER Message-ID") {
			lookups.Add(1)
			server.DropConnections()
		}
		return line
	}, func(line string) string { return copied.ReplaceAllString(line, "") })
	c := open(t, options(t, server, alice, func(o *Options) { o.Account.IMAP = at }))
	db := c.Store()
	page := inboxRows(t, c)
	until := fromNow(time.Hour)
	there := must(c.snooze(ctx, inbox, uidsOfRows(page[:3]), until))(t)

	// The next ones are moved, and nobody says where to.
	gone.Store(true)
	events, cancel := c.Subscribe()
	defer cancel()
	_, err := c.snooze(ctx, inbox, uidsOfRows(page[3:6]), until)
	wantError(t, err, apperr.Network, "")
	waitEvent(t, events, func(e model.EventFolderChanged) bool { return e.Folder == inbox })
	if n := lookups.Swap(0); n != int32(twice) || len(snoozedNow(t, db)) != 3 {
		t.Errorf("looked %d times, %d records", n, len(snoozedNow(t, db)))
	}

	// Back in their folder is what counts.
	if next := c.wakeSnoozed(ctx, until); next != scheduled.Never {
		t.Errorf("next at %d", next)
	}
	if e := waitEvent[model.EventSnoozeWoke](t, events, nil); e.Count != 3 {
		t.Errorf("%+v", e)
	}
	if n := lookups.Load(); n != int32(twice) || len(snoozedNow(t, db)) != 0 {
		t.Errorf("looked %d times, %d records", n, len(snoozedNow(t, db)))
	}
	rows := inboxRows(t, c)
	for i, m := range page[:6] {
		if back := withID(rows, m.MessageID) != nil; back != (i < 3) {
			t.Errorf("message %d in the inbox: %v", i, back)
		}
	}
	if left := listOf(t, c, there.Folder, 10).Items; len(left) != 3 {
		t.Errorf("%d in Snoozed", len(left))
	}
}

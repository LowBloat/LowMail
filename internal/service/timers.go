package service

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/store"
)

// Timed work of a signed-in account: scheduled sending (package scheduled)
// and snooze, both done by RunDue.
//
// Snoozing moves messages to the Snoozed folder (found by name, created on
// first use) and records in the store where they came from and when they
// wake. RunDue moves them back at that time, marked unread, and the list
// shows them on top until they are read. The wake time is kept by this
// LowMail, not by the IMAP server: other mail apps see the message in
// Snoozed until LowMail wakes it.

const (
	// backFor is how long messages back from snooze keep their mark.
	backFor = 3 * 24 * time.Hour
	// wakeRetry after a wake that failed (server away) comes the next try.
	wakeRetry = 2 * time.Minute
	// minSnooze is the earliest a message can be snoozed until, from now.
	minSnooze = 30 * time.Second
)

// scheduleSend checks draft, gets its files (uploads do not last) and keeps
// it all in the store until sendAt. Its copy in Drafts goes: the list of
// scheduled messages holds it from here on.
func (c *Client) scheduleSend(ctx context.Context, draft model.Draft, saveCopy bool, sendAt int64) (model.ScheduledItem, error) {
	checked := draft
	if _, _, err := c.envelope(&checked); err != nil {
		return model.ScheduledItem{}, err
	}
	files, err := c.resolveAttachments(ctx, draft.Attachments)
	if err != nil {
		return model.ScheduledItem{}, err
	}
	item, err := c.scheduled.Create(draft, files, saveCopy, sendAt, nowMS())
	if err != nil {
		return model.ScheduledItem{}, err
	}
	c.forgetUploads(&draft)
	if old := draft.DraftRef; old != nil {
		// Even for a page that was closed meanwhile: a draft left behind
		// looks like a message that still has to be sent.
		ctx, done := c.mustFinish(ctx)
		defer done()
		if _, err := c.deleteMessages(ctx, old.Folder, []uint32{old.UID}, true); err != nil {
			slog.Warn("draft of a scheduled message not removed", "error", reason(err))
		}
		c.emit(model.EventFolderChanged{Folder: old.Folder})
	}
	return item, nil
}

// cancelScheduled takes a scheduled message back for the editor, its files
// uploaded again.
func (c *Client) cancelScheduled(id string) (_ model.Draft, err error) {
	draft, files, err := c.scheduled.Peek(id)
	if err != nil {
		return model.Draft{}, err
	}
	var added []string
	defer func() {
		if err != nil {
			c.uploads.remove(added...)
		}
	}()
	for i, file := range files {
		up, err := c.uploads.add(file.Filename, file.ContentType, file.Bytes)
		if err != nil {
			return model.Draft{}, err
		}
		added = append(added, up.ID)
		a := &draft.Attachments[i]
		a.AttachmentSource = model.AttachmentSource{Source: model.SourceUpload, ID: up.ID}
		a.Size = up.Size
	}
	// Only now: a file that finds no room loses nothing.
	if _, _, err := c.scheduled.Take(id); err != nil {
		return model.Draft{}, err
	}
	return draft, nil
}

// snooze moves messages to the Snoozed folder until a time; messages snoozed
// already get the new time.
func (c *Client) snooze(ctx context.Context, folder string, uids []uint32, until int64) (moved, error) {
	now := nowMS()
	if until < now+minSnooze.Milliseconds() {
		return moved{}, apperr.NewInvalid("Pick a time in the future.")
	}
	if until > now+scheduled.MaxAhead.Milliseconds() {
		return moved{}, apperr.NewInvalid("Pick a date within the next five years.")
	}
	snoozed, err := c.ensureRole(ctx, model.RoleSnoozed)
	if err != nil {
		return moved{}, err
	}
	if len(uids) == 0 {
		return moved{Folder: snoozed}, nil
	}
	uids = sortedUIDs(uids)
	messages, err := c.summaries(ctx, folder, uids)
	if err != nil {
		return moved{}, err
	}
	if folder == snoozed {
		if err := c.snoozeAgain(snoozed, messages, until); err != nil {
			return moved{}, err
		}
		c.wake.Notify()
		c.emit(model.EventFolderChanged{Folder: snoozed})
		return moved{Folder: snoozed}, nil
	}

	// Moved, but not recorded, they would never come back.
	ctx, done := c.mustFinish(ctx)
	defer done()
	result, err := c.moveMessages(ctx, folder, uids, snoozed)
	if err != nil {
		return moved{}, err
	}
	there := newUIDs(uids, result.UIDs)
	var failed error
	for i := range messages {
		m := &messages[i]
		uid, err := c.whereabouts(ctx, snoozed, there[m.UID], m.MessageID)
		if err == nil && uid == 0 {
			// Without UIDPLUS and a Message-ID nobody can tell which it is.
			slog.Warn("snoozed message cannot be tracked; it stays in the Snoozed folder")
			continue
		}
		if err == nil {
			err = errors.Join(
				c.store.ForgetSnoozesAt(c.owner, folder, []uint32{m.UID}),
				c.store.AddSnooze(c.owner, snoozeRecord(m, snoozed, uid, folder, until)),
			)
		}
		if failed == nil {
			// The others are snoozed all the same.
			failed = err
		}
		if apperr.IsConnection(err) {
			// Nobody is there to ask about the others.
			break
		}
	}
	c.wake.Notify()
	c.emit(model.EventFolderChanged{Folder: folder})
	if failed != nil {
		return moved{}, failed
	}
	return result, nil
}

// snoozeAgain gives messages of the Snoozed folder a new time and the same
// way back.
func (c *Client) snoozeAgain(snoozed string, messages []model.MessageSummary, until int64) error {
	records, err := c.store.SnoozesIn(c.owner, snoozed)
	if err != nil {
		return err
	}
	for i := range messages {
		m := &messages[i]
		record := snoozeRecord(m, snoozed, m.UID, inbox, until)
		for j := range records {
			if records[j].UID == m.UID {
				record = &records[j]
				record.WakeAt, record.State = until, store.Snoozed
			}
		}
		if err := c.store.AddSnooze(c.owner, record); err != nil {
			return err
		}
	}
	return nil
}

func snoozeRecord(m *model.MessageSummary, folder string, uid uint32, origin string, until int64) *store.SnoozeRecord {
	return &store.SnoozeRecord{
		ID: uuid.NewString(), MessageID: m.MessageID, Folder: folder, UID: uid, Origin: origin, WakeAt: until, State: store.Snoozed,
	}
}

func sortedUIDs(uids []uint32) []uint32 { return slices.Compact(slices.Sorted(slices.Values(uids))) }

// newUIDs maps the UIDs of moved messages, sorted, to those they got: a
// server that tells them (COPYUID) does it in the order of the old ones.
func newUIDs(old, now []uint32) map[uint32]uint32 {
	out := make(map[uint32]uint32, len(old))
	if len(old) == len(now) {
		for i, uid := range old {
			out[uid] = now[i]
		}
	}
	return out
}

// whereabouts is the UID of a message that was moved to folder: uid when the
// server told it, else what its Message-ID finds; 0: not found.
func (c *Client) whereabouts(ctx context.Context, folder string, uid uint32, messageID *string) (uint32, error) {
	if uid != 0 || messageID == nil {
		return uid, nil
	}
	err := c.inFolder(ctx, twice, folder, func(ctx context.Context, conn *imap.Conn) (err error) {
		uid, _, err = conn.FindByMessageID(ctx, *messageID)
		return err
	})
	return uid, err
}

// unsnooze moves snoozed messages back to their folders now.
func (c *Client) unsnooze(ctx context.Context, folder string, uids []uint32) error {
	records, err := c.store.SnoozesIn(c.owner, folder)
	if err != nil {
		return err
	}
	snoozed := map[uint32]store.SnoozeRecord{}
	for _, r := range records {
		if r.State == store.Snoozed {
			snoozed[r.UID] = r
		}
	}
	list, err := c.folderList(ctx)
	if err != nil {
		return err
	}
	byOrigin := map[string][]uint32{}
	for _, uid := range uids {
		origin := homeOf(snoozed[uid].Origin, list)
		byOrigin[origin] = append(byOrigin[origin], uid)
	}
	for _, origin := range slices.Sorted(maps.Keys(byOrigin)) {
		if _, err := c.moveMessages(ctx, folder, byOrigin[origin], origin); err != nil {
			return err
		}
		for _, uid := range byOrigin[origin] {
			if r, ok := snoozed[uid]; ok {
				if err := c.store.DeleteSnooze(c.owner, r.ID); err != nil {
					return err
				}
			}
		}
	}
	c.emit(model.EventFolderChanged{Folder: folder})
	return nil
}

// homeOf is where a message from origin goes back to: the inbox when the
// folder is no more, or not known.
func homeOf(origin string, list *imap.FolderList) string {
	if _, ok := list.Get(origin); !ok {
		return inbox
	}
	return origin
}

// wakeSnoozed moves the messages due at now back to their folders, unread,
// and returns when the next one is due (scheduled.Never: none).
func (c *Client) wakeSnoozed(ctx context.Context, now int64) (next int64) {
	keepRecord(c.store.TidySnoozes(c.owner, now, backFor.Milliseconds()))
	if ctx.Err() == nil {
		c.wakeDue(ctx, now)
	}
	next, ok, err := c.store.NextSnooze(c.owner)
	keepRecord(err)
	if err != nil || !ok {
		return scheduled.Never
	}
	return next
}

// keepRecord logs that the store did not take, or give, a record of a snoozed
// message.
func keepRecord(err error) {
	if err != nil {
		slog.Warn("snoozed messages", "error", reason(err))
	}
}

func (c *Client) wakeDue(ctx context.Context, now int64) {
	// Once claimed, nobody else looks at the messages: they have to be moved,
	// or given back, whoever closes meanwhile.
	ctx, done := c.mustFinish(ctx)
	defer done()
	due, err := c.store.ClaimDueSnoozes(c.owner, now)
	keepRecord(err)
	if len(due) == 0 {
		return
	}
	type move struct{ folder, origin string }
	var moves []move
	groups := map[move][]store.SnoozeRecord{}
	list, _ := c.folderList(ctx)
	for _, r := range due {
		m := move{r.Folder, r.Origin}
		if list != nil {
			m.origin = homeOf(r.Origin, list)
		}
		if groups[m] == nil {
			moves = append(moves, m)
		}
		groups[m] = append(groups[m], r)
	}
	for _, m := range moves {
		count, err := c.wakeGroup(ctx, m.folder, m.origin, groups[m])
		if err != nil {
			slog.Warn("snoozed messages not woken", "error", reason(err))
			if !apperr.IsConnection(err) {
				// A folder may have gone: look again next time.
				c.folders.Store(nil)
			}
			for _, r := range groups[m] {
				keepRecord(c.store.SnoozeRetry(c.owner, r.ID, now+wakeRetry.Milliseconds()))
			}
			continue
		}
		if count > 0 {
			c.emit(model.EventFolderChanged{Folder: m.folder})
			c.emit(model.EventSnoozeWoke{Folder: m.origin, Count: count})
		}
	}
}

// wakeGroup moves the due messages of one folder back to origin, unread, and
// records where they are now. Messages no longer in the Snoozed folder (moved
// or deleted by the user) are forgotten. It returns how many came back.
func (c *Client) wakeGroup(ctx context.Context, folder, origin string, records []store.SnoozeRecord) (uint32, error) {
	var asked []uint32
	for _, r := range records {
		asked = append(asked, r.UID)
	}
	// From the server and not from the local copy, which may not have them.
	messages, err := c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) ([]model.MessageSummary, error) {
		if _, err := conn.Select(ctx, folder); err != nil {
			return nil, err
		}
		return conn.FetchSummaries(ctx, folder, asked)
	})
	if err != nil {
		return 0, err
	}
	type waking struct {
		store.SnoozeRecord
		uid uint32
	}
	var found []waking
	for _, r := range records {
		uid := uint32(0)
		for i := range messages {
			if m := &messages[i]; m.UID == r.UID && (r.MessageID == nil || model.Str(m.MessageID) == *r.MessageID) {
				uid = m.UID
			}
		}
		// Another client may have moved it and back: it has another UID then.
		if uid, err = c.whereabouts(ctx, folder, uid, r.MessageID); err != nil {
			return 0, err
		}
		if uid != 0 {
			found = append(found, waking{r, uid})
		} else if err := c.store.DeleteSnooze(c.owner, r.ID); err != nil {
			return 0, err
		}
	}
	if len(found) == 0 {
		return 0, nil
	}
	var sources []uint32
	for _, w := range found {
		sources = append(sources, w.uid)
	}
	sources = sortedUIDs(sources)
	result, err := c.moveMessages(ctx, folder, sources, origin)
	if err != nil {
		return 0, err
	}

	// They are back: nothing below makes it a failure.
	now := newUIDs(sources, result.UIDs)
	var unread []uint32
	away := false
	for i := range found {
		w := &found[i]
		w.uid = now[w.uid]
		if !away {
			w.uid, err = c.whereabouts(ctx, origin, w.uid, w.MessageID)
			away = apperr.IsConnection(err)
		}
		if w.uid != 0 {
			unread = append(unread, w.uid)
		}
	}
	if len(unread) > 0 {
		err := c.inFolder(ctx, twice, origin, func(ctx context.Context, conn *imap.Conn) error {
			return conn.StoreFlags(ctx, unread, nil, []string{`\Seen`})
		})
		if err != nil {
			slog.Warn("messages back from snooze not marked unread", "error", reason(err))
		}
	}
	for _, w := range found {
		if w.uid != 0 {
			keepRecord(c.store.SnoozeBack(c.owner, w.ID, origin, w.uid))
		} else {
			keepRecord(c.store.DeleteSnooze(c.owner, w.ID))
		}
	}
	return uint32(len(found)), nil
}

// backFromSnooze are the UIDs of messages back from snooze in folder, when
// order shows the newest first (the only one where "on top" means
// something).
func (c *Client) backFromSnooze(folder string, order model.Sort) map[uint32]bool {
	if !order.Descending || order.Field != model.SortDate && order.Field != model.SortArrival {
		return nil
	}
	records, err := c.store.SnoozesIn(c.owner, folder)
	keepRecord(err)
	back := map[uint32]bool{}
	for _, r := range records {
		if r.State == store.SnoozeBack {
			back[r.UID] = true
		}
	}
	return back
}

// markSnoozed fills in Snooze of the messages LowMail snoozed or woke. It is
// for summaries on their way out: the local copy does not keep it.
func (c *Client) markSnoozed(items []model.MessageSummary) {
	byFolder := map[string][]store.SnoozeRecord{}
	for i := range items {
		m := &items[i]
		records, known := byFolder[m.Folder]
		if !known {
			var err error
			records, err = c.store.SnoozesIn(c.owner, m.Folder)
			keepRecord(err)
			byFolder[m.Folder] = records
		}
		for _, r := range records {
			if r.UID == m.UID && (r.MessageID == nil || m.MessageID == nil || *r.MessageID == *m.MessageID) {
				m.Snooze = &model.SnoozeMark{Until: r.WakeAt, Back: r.State == store.SnoozeBack}
				break
			}
		}
	}
}

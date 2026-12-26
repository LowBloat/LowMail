package service

import (
	"context"
	"time"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/scheduled"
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
// it all in the store until sendAt. Its copy in Drafts goes.
func (c *Client) scheduleSend(ctx context.Context, draft model.Draft, saveCopy bool, sendAt int64) (model.ScheduledItem, error) {
	return model.ScheduledItem{}, errMissing
}

// cancelScheduled takes a scheduled message back for the editor, its files
// uploaded again.
func (c *Client) cancelScheduled(id string) (model.Draft, error) { return model.Draft{}, errMissing }

// snooze moves messages to the Snoozed folder until a time; messages snoozed
// already get the new time.
func (c *Client) snooze(ctx context.Context, folder string, uids []uint32, until int64) (moved, error) {
	return moved{}, errMissing
}

// unsnooze moves snoozed messages back to their folders now.
func (c *Client) unsnooze(ctx context.Context, folder string, uids []uint32) error { return errMissing }

// wakeSnoozed moves the messages due at now back to their folders, unread,
// and returns when the next one is due (scheduled.Never: none).
func (c *Client) wakeSnoozed(ctx context.Context, now int64) (next int64) { return scheduled.Never }

// backFromSnooze are the UIDs of messages back from snooze in folder, when
// order shows the newest first (the only one where "on top" means
// something).
func (c *Client) backFromSnooze(folder string, order model.Sort) map[uint32]bool { return nil }

// markSnoozed fills in Snooze of the messages LowMail snoozed or woke. It is
// for summaries on their way out: the local copy does not keep it.
func (c *Client) markSnoozed(items []model.MessageSummary) {}

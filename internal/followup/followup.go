// Package followup keeps follow-up reminders: "remind me if nobody replies"
// on a message being sent, and "remind me about this" on any message, at a
// date and time, without moving it (unlike snooze).
//
// Reminders are kept per owner in the store: the Message-ID, where the
// message is (the copy in Sent for a sent one), its subject and people, and
// the due time. The timer loop of a signed-in client (scheduled.Start, the
// one of scheduled sending and snooze) runs FollowUps.RunDue: each due
// reminder is claimed in the store first, so two sessions of one owner never
// handle it twice. A "no reply" reminder first looks for a reply (Checker):
// a message in the inbox, Archive or Snoozed that Search recognises; if one
// exists the reminder is dropped silently. Otherwise, and always for "remind
// me about this", the reminder becomes due: it is listed in the Follow up
// list until the user is done with it, and an event tells the interface (and
// the web server's push).
//
// The same rule as scheduled sending applies: the desktop checks while it
// runs (and signs in the accounts with reminders at startup); the web server
// only while the user has a session, otherwise at the next sign-in.
package followup

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/events"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/store"
)

const (
	// MaxFollowUps is the most reminders per account.
	MaxFollowUps = 500
	// CheckRetry after a check that could not reach the server comes the
	// next one.
	CheckRetry = 2 * time.Minute
	// MinAhead is the earliest a reminder can be set for, from now.
	MinAhead = time.Minute
)

// Checker looks for replies in the mailboxes of an account.
type Checker interface {
	// HasReply reports whether somebody replied to the message of a "no
	// reply" reminder (see Search). After a connection error it is asked
	// again later; after any other the reminder is shown. ctx ends when the
	// account closes, and the next sign-in asks again.
	HasReply(ctx context.Context, r *store.FollowUpRecord) (bool, error)
}

// FollowUps is the reminders of one owner.
type FollowUps struct {
	store   *store.Store
	owner   string
	checker Checker
	events  *events.Bus[model.MailEvent]
	wake    scheduled.Wake
}

// New gives access to the reminders of owner. wake is that of the loop that
// runs them, shared with scheduled sending and snooze.
func New(db *store.Store, owner string, checker Checker, bus *events.Bus[model.MailEvent], wake scheduled.Wake) *FollowUps {
	return &FollowUps{store: db, owner: owner, checker: checker, events: bus, wake: wake}
}

func item(r *store.FollowUpRecord) model.FollowUpItem {
	return model.FollowUpItem{
		ID: r.ID, Kind: r.Kind, DueAt: r.DueAt, Due: r.State == store.FollowUpDue, Subject: r.Subject, People: r.People,
		Folder: r.Folder, UID: r.UID, MessageID: r.MessageID, SentAt: r.SentAt,
	}
}

func (f *FollowUps) changed() {
	f.events.Emit(model.EventFollowUpsChanged{})
	f.wake.Notify()
}

// CheckDue refuses times a reminder cannot be set for; both are in
// milliseconds since the epoch.
func CheckDue(dueAt, now int64) error {
	if dueAt < now+MinAhead.Milliseconds() {
		return apperr.NewInvalid("Pick a time in the future.")
	}
	if dueAt > now+scheduled.MaxAhead.Milliseconds() {
		return apperr.NewInvalid("Pick a date within the next five years.")
	}
	return nil
}

// sameMessage reports reminders of the same kind for the same message.
func sameMessage(a, b *store.FollowUpRecord) bool {
	switch {
	case a.Kind != b.Kind:
		return false
	case a.MessageID != nil && b.MessageID != nil:
		return *a.MessageID == *b.MessageID
	}
	return a.MessageID == b.MessageID && a.Folder == b.Folder && a.UID == b.UID
}

// Add keeps a reminder, replacing one of the same kind for the same message.
// It sets ID, State and CreatedAt of r itself.
func (f *FollowUps) Add(r store.FollowUpRecord, now int64) (model.FollowUpItem, error) {
	if err := CheckDue(r.DueAt, now); err != nil {
		return model.FollowUpItem{}, err
	}
	existing, err := f.store.FollowUps(f.owner)
	if err != nil {
		return model.FollowUpItem{}, err
	}
	var replaced []string
	for _, e := range existing {
		if sameMessage(&e, &r) {
			replaced = append(replaced, e.ID)
		}
	}
	if len(replaced) == 0 && len(existing) >= MaxFollowUps {
		return model.FollowUpItem{}, apperr.New(apperr.TooLarge, fmt.Sprintf("At most %d reminders can wait.", MaxFollowUps))
	}
	r.ID, r.State, r.CreatedAt = uuid.NewString(), store.FollowUpWaiting, now
	if err := f.store.AddFollowUp(f.owner, &r, replaced); err != nil {
		return model.FollowUpItem{}, err
	}
	f.changed()
	return item(&r), nil
}

// List is every reminder: the due ones first, then by time.
func (f *FollowUps) List() ([]model.FollowUpItem, error) {
	records, err := f.store.FollowUps(f.owner)
	if err != nil {
		return nil, err
	}
	items := make([]model.FollowUpItem, len(records))
	for i := range records {
		items[i] = item(&records[i])
	}
	return items, nil
}

// Get is a reminder by id.
func (f *FollowUps) Get(id string) (*store.FollowUpRecord, error) {
	r, err := f.store.FollowUp(f.owner, id)
	if err == nil && r == nil {
		return nil, apperr.NewNotFound("The reminder no longer exists.")
	}
	return r, err
}

// Delete is for a reminder the user is done with (or cancelled before its
// time); one already gone is fine.
func (f *FollowUps) Delete(id string) error {
	if _, err := f.store.DeleteFollowUp(f.owner, id); err != nil {
		return err
	}
	f.changed()
	return nil
}

// Reschedule gives a reminder a new time; one that is due waits again
// ("remind me again later").
func (f *FollowUps) Reschedule(id string, dueAt, now int64) (model.FollowUpItem, error) {
	if err := CheckDue(dueAt, now); err != nil {
		return model.FollowUpItem{}, err
	}
	found, err := f.store.RescheduleFollowUp(f.owner, id, dueAt)
	if err != nil {
		return model.FollowUpItem{}, err
	}
	if !found {
		return model.FollowUpItem{}, apperr.NewNotFound("The reminder no longer exists.")
	}
	f.changed()
	r, err := f.Get(id)
	if err != nil {
		return model.FollowUpItem{}, err
	}
	return item(r), nil
}

// RunDue handles every reminder due at now and returns when the next one is
// (see scheduled.Timers).
func (f *FollowUps) RunDue(ctx context.Context, now int64) (next int64) {
	f.store.RecoverFollowUps(f.owner, now)
	due, _ := f.store.ClaimDueFollowUps(f.owner, now)
	for i := range due {
		f.handle(ctx, &due[i], now)
	}
	next, ok, err := f.store.NextFollowUp(f.owner)
	if err != nil || !ok {
		return scheduled.Never
	}
	return next
}

// handle shows a claimed reminder, or drops it when somebody replied.
func (f *FollowUps) handle(ctx context.Context, r *store.FollowUpRecord, now int64) {
	var replied bool
	var err error
	if r.Kind == model.FollowUpNoReply && ctx.Err() == nil {
		replied, err = f.checker.HasReply(ctx, r)
	}
	switch {
	case err == nil && replied:
		// Somebody answered: nothing to remind of.
		f.store.DeleteFollowUp(f.owner, r.ID)
		f.events.Emit(model.EventFollowUpsChanged{})
		return
	case ctx.Err() != nil:
		// The account closed: nobody would hear of it now, and a check cut
		// short says nothing. The next sign-in handles it.
		f.store.FollowUpRetry(f.owner, r.ID, now)
		return
	case apperr.IsConnection(err):
		f.store.FollowUpRetry(f.owner, r.ID, now+CheckRetry.Milliseconds())
		return
	case err != nil:
		// Better a reminder too many than one lost.
		e := apperr.From(err)
		slog.Warn("follow-up not checked for replies", "err", cmp.Or(e.Detail, e.Message))
	}
	// This check, and those of the reminders before it, take a while: the
	// user may have cancelled this one, or given it another time, meanwhile.
	current, err := f.store.FollowUp(f.owner, r.ID)
	if err != nil || current != nil && current.State == store.FollowUpChecking {
		f.surface(r)
	}
}

func (f *FollowUps) surface(r *store.FollowUpRecord) {
	if err := f.store.FollowUpDue(f.owner, r.ID); err != nil {
		slog.Warn("follow-up not marked due", "err", err)
		return
	}
	f.events.Emit(model.EventFollowUpDue{ID: r.ID, Kind: r.Kind, Subject: r.Subject, Folder: r.Folder, UID: r.UID})
	f.events.Emit(model.EventFollowUpsChanged{})
}

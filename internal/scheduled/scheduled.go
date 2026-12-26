// Package scheduled sends messages at a date and time ("schedule send"), and
// runs the timers of a signed-in account.
//
// It extends the outbox for long waits: where the outbox holds a message in
// memory for the seconds of "undo send", a scheduled message is written to
// the store with everything needed to send it without the page (the draft
// and the bytes of its files, resolved when it was scheduled, since uploads
// only live 24 hours in memory) and survives restarts. Closing the account
// (sign-out, expired session) does not send it early: it stays in the store.
//
// Every signed-in client runs one timer loop (Start), which sends what is
// due through Scheduled.RunDue. Each message is claimed in the store before
// it goes out, so several clients of the same owner (two browser sessions)
// never send it twice. The web server only has the password while a session
// exists, so a message whose time passed with nobody signed in goes out at
// the next sign-in; the desktop keeps its accounts signed in and signs in
// those with scheduled messages at startup.
package scheduled

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/events"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store"
)

const (
	// MaxScheduled messages waiting per account.
	MaxScheduled = 200
	// MaxAhead is how far ahead a message can be scheduled.
	MaxAhead = 5 * 366 * 24 * time.Hour
	// RetryAfter a failure that may pass (the server could not be reached)
	// comes the next try...
	RetryAfter = 5 * time.Minute
	// MaxAttempts ...at most this many times in all.
	MaxAttempts = 4
)

// ErrInDoubt marks the error of a send that may have reached the server (the
// connection was lost after the message was handed over). Sending it again
// could deliver it twice, so it is not retried: the user decides. Wrap the
// cause with it: fmt.Errorf("%w: %w", ErrInDoubt, err).
var ErrInDoubt = errors.New("the message may have been sent")

// errInterrupted is what the user reads about a send in doubt.
var errInterrupted = apperr.New(apperr.Network,
	"Sending was interrupted. The message may have been sent; check Sent before sending it again.")

// Sender sends the scheduled messages of an account.
type Sender interface {
	// SendResolved sends draft with its files, given in the order of its
	// attachments. ctx does not end with the account, so a message on its way
	// is not cut short. An error of a connection that may pass (see
	// apperr.IsConnection) is tried again later, unless it is ErrInDoubt.
	SendResolved(ctx context.Context, draft model.Draft, files []model.ResolvedAttachment, saveCopy bool) (model.SendResult, error)
}

// Scheduled is the scheduled messages of one owner.
type Scheduled struct {
	store  *store.Store
	owner  string
	sender Sender
	events *events.Bus[model.MailEvent]
	wake   Wake
}

// New gives access to the scheduled messages of owner. wake is that of the
// loop that runs them.
func New(db *store.Store, owner string, sender Sender, bus *events.Bus[model.MailEvent], wake Wake) *Scheduled {
	return &Scheduled{store: db, owner: owner, sender: sender, events: bus, wake: wake}
}

func item(r *store.ScheduledRecord) model.ScheduledItem {
	return model.ScheduledItem{
		ID: r.ID, SendAt: r.SendAt, Status: model.OutboxStatus(r.State), Subject: r.Draft.Subject,
		Recipients: slices.Concat(r.Draft.To, r.Draft.Cc, r.Draft.Bcc), Files: uint32(len(r.Draft.Attachments)),
		// A retry still waiting shows why the last try failed.
		Error: r.Error,
	}
}

func (s *Scheduled) changed() {
	s.events.Emit(model.EventScheduledChanged{})
	s.wake.Notify()
}

func checkTime(sendAt, now int64) error {
	if sendAt > now+MaxAhead.Milliseconds() {
		return apperr.NewInvalid("Pick a date within the next five years.")
	}
	return nil
}

// Create keeps draft with its resolved files (in the order of its
// attachments) to be sent at sendAt, in milliseconds since the epoch; a time
// already past sends at the next look. The caller has checked the message.
func (s *Scheduled) Create(draft model.Draft, files []model.ResolvedAttachment, saveCopy bool, sendAt, now int64) (model.ScheduledItem, error) {
	if err := checkTime(sendAt, now); err != nil {
		return model.ScheduledItem{}, err
	}
	// The key may be locked when the time comes, and the message would wait
	// unencrypted in the store: OpenPGP messages are sent now.
	if !draft.PGP.IsOff() {
		return model.ScheduledItem{}, apperr.NewInvalid("Signed or encrypted messages cannot be scheduled. Send them now.").WithDetail("pgp-scheduled")
	}
	records, err := s.store.Scheduled(s.owner)
	if err != nil {
		return model.ScheduledItem{}, err
	}
	waiting := 0
	for _, r := range records {
		if r.State != store.ScheduledFailed {
			waiting++
		}
	}
	if waiting >= MaxScheduled {
		return model.ScheduledItem{}, apperr.New(apperr.TooLarge, fmt.Sprintf("At most %d messages can wait to be sent.", MaxScheduled))
	}
	// The files travel as bytes; the draft keeps what describes them.
	draft.Attachments = make([]model.DraftAttachment, len(files))
	data := make([][]byte, len(files))
	for i, f := range files {
		draft.Attachments[i] = model.DraftAttachment{
			// The id names no upload, but earlier versions do not read a
			// record without one.
			AttachmentSource: model.AttachmentSource{Source: model.SourceUpload, ID: "scheduled"},
			Filename:         f.Filename, ContentType: f.ContentType, Size: uint64(len(f.Bytes)), Inline: f.Inline, ContentID: f.ContentID,
		}
		data[i] = f.Bytes
	}
	// The copy in Drafts goes away when the message is scheduled.
	draft.DraftRef = nil
	record := &store.ScheduledRecord{ID: uuid.NewString(), SendAt: sendAt, State: store.ScheduledWaiting, SaveCopy: saveCopy, Draft: draft}
	if err := s.store.AddScheduled(s.owner, record, data); err != nil {
		return model.ScheduledItem{}, err
	}
	s.changed()
	return item(record), nil
}

// List is the scheduled messages, the next to go first.
func (s *Scheduled) List() ([]model.ScheduledItem, error) {
	records, err := s.store.Scheduled(s.owner)
	if err != nil {
		return nil, err
	}
	items := make([]model.ScheduledItem, len(records))
	for i := range records {
		items[i] = item(&records[i])
	}
	return items, nil
}

func (s *Scheduled) find(id string) (*store.ScheduledRecord, error) {
	records, err := s.store.Scheduled(s.owner)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(records, func(r store.ScheduledRecord) bool { return r.ID == id })
	if i < 0 {
		return nil, apperr.NewNotFound("The message was already sent.")
	}
	return &records[i], nil
}

// Take takes a message back before it goes out (or after it failed): the
// draft as it was scheduled and its files, in the order of its attachments.
func (s *Scheduled) Take(id string) (model.Draft, []model.ResolvedAttachment, error) {
	record, data, err := s.store.TakeScheduled(s.owner, id)
	if err != nil {
		return model.Draft{}, nil, err
	}
	s.changed()
	return record.Draft, resolved(record.Draft, data), nil
}

// Peek is what Take would return, left in place (so a cancel that fails
// half-way loses nothing).
func (s *Scheduled) Peek(id string) (model.Draft, []model.ResolvedAttachment, error) {
	record, err := s.find(id)
	if err != nil {
		return model.Draft{}, nil, err
	}
	if record.State == store.ScheduledSending {
		return model.Draft{}, nil, apperr.NewInvalid("The message is being sent.")
	}
	data, err := s.store.ScheduledFiles(s.owner, id)
	if err != nil {
		return model.Draft{}, nil, err
	}
	return record.Draft, resolved(record.Draft, data), nil
}

// resolved puts the bytes of the files together with what describes them.
func resolved(draft model.Draft, data [][]byte) []model.ResolvedAttachment {
	files := make([]model.ResolvedAttachment, min(len(draft.Attachments), len(data)))
	for i := range files {
		a := draft.Attachments[i]
		files[i] = model.ResolvedAttachment{
			Filename: a.Filename, ContentType: a.ContentType, Bytes: data[i], Inline: a.Inline, ContentID: a.ContentID,
		}
	}
	return files
}

// Reschedule changes when a message goes out; a failed one waits again.
func (s *Scheduled) Reschedule(id string, sendAt, now int64) (model.ScheduledItem, error) {
	if err := checkTime(sendAt, now); err != nil {
		return model.ScheduledItem{}, err
	}
	if err := s.store.Reschedule(s.owner, id, sendAt); err != nil {
		return model.ScheduledItem{}, err
	}
	s.changed()
	record, err := s.find(id)
	if err != nil {
		return model.ScheduledItem{}, err
	}
	return item(record), nil
}

// RunDue sends every message due at now, one after the other, and returns
// when the next one is due (see Timers). When ctx ends, the message on its
// way still goes and the others stay.
func (s *Scheduled) RunDue(ctx context.Context, now int64) (next int64) {
	began := time.Now()
	if n, err := s.store.RecoverScheduled(s.owner, now, errInterrupted); err == nil && n > 0 {
		s.events.Emit(model.EventScheduledChanged{})
	}
	due, _ := s.store.DueScheduled(s.owner, now)
	for _, id := range due {
		if ctx.Err() != nil {
			break
		}
		// The time of this claim, not of the first one: one that is minutes
		// old already would soon pass for that of a client that stopped.
		at := now + time.Since(began).Milliseconds()
		if record, err := s.store.ClaimScheduled(s.owner, id, at); err == nil && record != nil {
			s.deliver(context.WithoutCancel(ctx), record, at)
		}
	}
	next, ok, err := s.store.NextScheduled(s.owner)
	if err != nil || !ok {
		return Never
	}
	return next
}

// deliver sends a message claimed at now and reports the outcome.
func (s *Scheduled) deliver(ctx context.Context, r *store.ScheduledRecord, now int64) {
	result, err := s.send(ctx, r)
	if err != nil {
		s.failed(r, now, err)
	} else {
		// Left behind, it counts as interrupted later on: it is never sent
		// again by itself.
		if err := s.store.DeleteScheduled(s.owner, r.ID); err != nil {
			slog.Warn("sent scheduled message not removed", "err", err)
		}
		s.events.Emit(model.EventScheduledSent{ID: r.ID, Subject: r.Draft.Subject, Result: result})
	}
	s.events.Emit(model.EventScheduledChanged{})
}

func (s *Scheduled) send(ctx context.Context, r *store.ScheduledRecord) (model.SendResult, error) {
	data, err := s.store.ScheduledFiles(s.owner, r.ID)
	if err != nil {
		return model.SendResult{}, err
	}
	return s.sender.SendResolved(ctx, r.Draft, resolved(r.Draft, data), r.SaveCopy)
}

func (s *Scheduled) failed(r *store.ScheduledRecord, now int64, err error) {
	cause := apperr.From(err)
	retry := cause.IsConnection() && r.Attempts+1 < MaxAttempts
	reason := cmp.Or(cause.Detail, cause.Message)
	if errors.Is(err, ErrInDoubt) {
		cause, retry = errInterrupted.WithDetail(reason), false
	}
	slog.Warn("scheduled message not sent", "retry", retry, "err", reason)
	var retryAt *int64
	if retry {
		retryAt = model.Ptr(now + RetryAfter.Milliseconds())
	}
	if err := s.store.FailScheduled(s.owner, r.ID, cause, retryAt); err != nil {
		slog.Warn("failure of a scheduled message not recorded", "err", err)
	}
	if !retry {
		s.events.Emit(model.EventScheduledFailed{ID: r.ID, Subject: r.Draft.Subject, Error: cause})
	}
}

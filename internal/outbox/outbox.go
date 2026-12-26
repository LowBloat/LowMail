// Package outbox holds messages before they go out ("undo send").
//
// Every held message has a timer. When it fires, the message goes to the
// Sender (SMTP, copy in Sent, draft removed, original flagged) and the
// outcome reaches the interface as an event. Until then Cancel hands the
// message back untouched, and Flush (run when the account closes) sends
// whatever still waits.
//
// The outbox lives in the engine, not in the page, so closing a browser tab
// or the desktop window neither loses a held message nor sends it early. It
// is kept in memory only: waiting for a date and time is package scheduled.
package outbox

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/events"
	"github.com/LowBloat/LowMail/internal/model"
)

const (
	// MaxHold is the longest a message is held.
	MaxHold = 5 * time.Minute
	// MaxItems waiting or on their way at once.
	MaxItems = 50
	// maxFailed messages are kept; past this the oldest is forgotten.
	maxFailed = 50
	// failedTTL is when failed messages nobody reopened or dismissed are
	// forgotten (their copy in Drafts, when there is one, stays).
	failedTTL = 24 * time.Hour
	// FlushTimeout is the longest Flush waits for its sends, all of them
	// together.
	FlushTimeout = 2 * time.Minute
)

// Sender sends the held messages of an account.
type Sender interface {
	// DeliverHeld sends draft. When that fails, it saves the message in
	// Drafts, so it is not lost even if nobody reopens it, and returns it as
	// saved (with its DraftRef) with the error; rescued is nil when saving
	// failed too. ctx does not end with the account. The slices of draft
	// belong to the outbox: they are not to be changed in place.
	DeliverHeld(ctx context.Context, draft model.Draft, saveCopy bool) (result model.SendResult, rescued *model.Draft, err error)
}

type entry struct {
	draft    model.Draft
	saveCopy bool
	sendAt   int64
	status   model.OutboxStatus
	timer    *time.Timer

	// Of a failed message:
	err           *apperr.Error
	savedInDrafts bool
	failedAt      time.Time
}

func (e *entry) item(id string) model.OutboxItem {
	item := model.OutboxItem{
		ID: id, SendAt: e.sendAt, Status: e.status, Subject: e.draft.Subject,
		Recipients: slices.Concat(e.draft.To, e.draft.Cc, e.draft.Bcc),
		Error:      e.err, SavedInDrafts: e.savedInDrafts,
	}
	if e.status == model.OutboxWaiting {
		item.WaitMs = uint64(max(e.sendAt-time.Now().UnixMilli(), 0))
	}
	return item
}

// Outbox is the held messages of one account. While none waits or is on its
// way, nothing here keeps the outbox and its Sender in memory.
type Outbox struct {
	sender Sender
	events *events.Bus[model.MailEvent]

	mu      sync.Mutex
	entries map[string]*entry
	closed  bool
	// sending counts the deliveries in flight; idle closes when the last one
	// ends.
	sending int
	idle    chan struct{}
}

// New makes an empty outbox.
func New(sender Sender, bus *events.Bus[model.MailEvent]) *Outbox {
	return &Outbox{sender: sender, events: bus, entries: map[string]*entry{}}
}

// Hold keeps draft until sendAt (milliseconds since the epoch; a time in the
// past sends at once). The caller has checked the message.
func (o *Outbox) Hold(draft model.Draft, saveCopy bool, sendAt int64) (model.OutboxItem, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return model.OutboxItem{}, apperr.NewInvalid("The account is closing. Send the message again.")
	}
	now := time.Now().UnixMilli()
	sendAt = max(sendAt, now)
	if sendAt-now > MaxHold.Milliseconds() {
		return model.OutboxItem{}, apperr.NewInvalid(fmt.Sprintf("A message can be held for at most %d minutes.", MaxHold/time.Minute))
	}
	maps.DeleteFunc(o.entries, func(_ string, e *entry) bool {
		return e.status == model.OutboxFailed && time.Since(e.failedAt) > failedTTL
	})
	if o.pending() >= MaxItems {
		return model.OutboxItem{}, apperr.New(apperr.TooLarge, "Too many messages are waiting to be sent. Try again in a moment.")
	}
	id := uuid.NewString()
	e := &entry{draft: draft, saveCopy: saveCopy, sendAt: sendAt, status: model.OutboxWaiting}
	e.timer = time.AfterFunc(time.Duration(sendAt-now)*time.Millisecond, func() { o.fire(id) })
	o.entries[id] = e
	return e.item(id), nil
}

// Cancel takes a message back before it goes out, or after it failed.
func (o *Outbox) Cancel(id string) (model.Draft, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	e := o.entries[id]
	switch {
	case e == nil:
		return model.Draft{}, apperr.NewNotFound("The message was already sent.")
	case e.status == model.OutboxSending:
		return model.Draft{}, apperr.NewInvalid("The message is already being sent.")
	}
	e.timer.Stop()
	delete(o.entries, id)
	return e.draft, nil
}

// Dismiss forgets a failed message the user has seen (its copy in Drafts,
// when there is one, stays). A message not sent yet is not touched.
func (o *Outbox) Dismiss(id string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if e := o.entries[id]; e != nil && e.status != model.OutboxFailed {
		return apperr.NewInvalid("The message has not been sent yet.")
	}
	delete(o.entries, id)
	return nil
}

// List is the held messages, the next to go first.
func (o *Outbox) List() []model.OutboxItem {
	o.mu.Lock()
	defer o.mu.Unlock()
	items := make([]model.OutboxItem, 0, len(o.entries))
	for id, e := range o.entries {
		items = append(items, e.item(id))
	}
	slices.SortFunc(items, func(a, b model.OutboxItem) int {
		return cmp.Or(cmp.Compare(a.SendAt, b.SendAt), cmp.Compare(a.ID, b.ID))
	})
	return items
}

// Pending is how many messages are still to be sent (waiting or on their
// way). Failed ones wait for the user, not for the server.
func (o *Outbox) Pending() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.pending()
}

func (o *Outbox) pending() (n int) {
	for _, e := range o.entries {
		if e.status != model.OutboxFailed {
			n++
		}
	}
	return n
}

// fire sends the message whose time came, if it still waits.
func (o *Outbox) fire(id string) {
	o.mu.Lock()
	e := o.entries[id]
	mine := e != nil && e.status == model.OutboxWaiting
	if mine {
		o.claim(e)
	}
	o.mu.Unlock()
	if mine {
		o.deliver(id, e.draft, e.saveCopy)
	}
}

// claim marks a waiting message as on its way and counts it as in flight, in
// one step under the lock: it goes out once, and a Flush that follows waits
// for it.
func (o *Outbox) claim(e *entry) {
	e.timer.Stop()
	e.status = model.OutboxSending
	if o.sending == 0 {
		o.idle = make(chan struct{})
	}
	o.sending++
}

// deliver sends a claimed message and reports the outcome.
func (o *Outbox) deliver(id string, draft model.Draft, saveCopy bool) {
	result, rescued, err := o.sender.DeliverHeld(context.Background(), draft, saveCopy)
	if err == nil {
		o.mu.Lock()
		delete(o.entries, id)
		o.mu.Unlock()
		o.events.Emit(model.EventOutboxSent{ID: id, Subject: draft.Subject, Result: result})
	} else {
		cause := apperr.From(err)
		slog.Warn("held message not sent", "savedInDrafts", rescued != nil, "err", cmp.Or(cause.Detail, cause.Message))
		o.fail(id, rescued, cause)
		o.events.Emit(model.EventOutboxFailed{ID: id, Subject: draft.Subject, Error: cause, SavedInDrafts: rescued != nil})
	}

	o.mu.Lock()
	defer o.mu.Unlock()
	if o.sending--; o.sending == 0 {
		close(o.idle)
	}
}

// fail keeps a message that could not be sent for the user to reopen.
func (o *Outbox) fail(id string, rescued *model.Draft, cause *apperr.Error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	e := o.entries[id]
	if rescued != nil {
		e.draft = *rescued
	}
	e.status, e.err, e.savedInDrafts, e.failedAt = model.OutboxFailed, cause, rescued != nil, time.Now()

	failed, oldest := 0, id
	for other, f := range o.entries {
		if f.status != model.OutboxFailed {
			continue
		}
		failed++
		if f.failedAt.Before(o.entries[oldest].failedAt) {
			oldest = other
		}
	}
	if failed > maxFailed {
		delete(o.entries, oldest)
	}
}

// Close sends every waiting message now and refuses new ones: the account is
// closing (sign-out, expired session, quitting). It waits as Flush does.
func (o *Outbox) Close(ctx context.Context) {
	o.SetOpen(false)
	o.Flush(ctx)
}

// SetOpen says whether new messages are taken. Closed, they are refused, as
// after Close, but nothing is sent early: the desktop stops holding messages
// while an update installs and starts again if the install fails.
func (o *Outbox) SetOpen(open bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = !open
}

// Flush sends every waiting message now, all at once, and waits for them and
// for the sends already on their way, until ctx ends and at most
// FlushTimeout. That ends the wait only: a send that outlasts it still
// finishes and reports.
func (o *Outbox) Flush(ctx context.Context) {
	o.mu.Lock()
	for id, e := range o.entries {
		if e.status == model.OutboxWaiting {
			o.claim(e)
			go o.deliver(id, e.draft, e.saveCopy)
		}
	}
	sending, idle := o.sending, o.idle
	o.mu.Unlock()
	if sending == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, FlushTimeout)
	defer cancel()
	select {
	case <-idle:
	case <-ctx.Done():
		slog.Warn("held messages still sending", "messages", sending)
	}
}

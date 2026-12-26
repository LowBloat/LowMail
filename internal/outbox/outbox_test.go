package outbox

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/events"
	"github.com/LowBloat/LowMail/internal/model"
)

// sender is a Sender that notes the subjects it gets and answers with send,
// or that all is well.
type sender struct {
	send func(d model.Draft) (rescued *model.Draft, err error)

	mu  sync.Mutex
	log []string
}

func (s *sender) DeliverHeld(_ context.Context, d model.Draft, saveCopy bool) (model.SendResult, *model.Draft, error) {
	s.mu.Lock()
	s.log = append(s.log, d.Subject)
	s.mu.Unlock()
	if s.send != nil {
		if rescued, err := s.send(d); err != nil {
			return model.SendResult{}, rescued, err
		}
	}
	return model.SendResult{MessageID: d.Subject + "@test", Saved: saveCopy}, nil, nil
}

// sent is the subjects so far, sorted: messages sent together go in any
// order.
func (s *sender) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(slices.Values(s.log))
}

type test struct {
	*testing.T
	*Outbox
	sender *sender
	events <-chan model.MailEvent
}

// run is a test of an outbox under a clock that jumps to the next timer.
func run(t *testing.T, s *sender, f func(t *test)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		bus := events.NewBus[model.MailEvent](256)
		received, _ := bus.Subscribe()
		f(&test{t, New(s, bus), s, received})
	})
}

func draft(subject string) model.Draft {
	return model.Draft{Subject: subject, To: []model.Address{model.NewAddress("", "bob@example.com")}}
}

func in(d time.Duration) int64 { return time.Now().Add(d).UnixMilli() }

func (t *test) hold(subject string, d time.Duration) model.OutboxItem {
	t.Helper()
	item, err := t.Hold(draft(subject), true, in(d))
	if err != nil {
		t.Fatal(err)
	}
	return item
}

// sleep lets d pass, and what is due then happen.
func sleep(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func (t *test) event() model.MailEvent {
	select {
	case e := <-t.events:
		return e
	default:
		return nil
	}
}

func (t *test) wantSent(subjects ...string) {
	t.Helper()
	if got := t.sender.sent(); !slices.Equal(got, subjects) {
		t.Errorf("sent %q, want %q", got, subjects)
	}
}

func (t *test) wantCounts(listed, pending int) {
	t.Helper()
	if l, p := len(t.List()), t.Pending(); l != listed || p != pending {
		t.Errorf("%d listed, %d pending; want %d and %d", l, p, listed, pending)
	}
}

func (t *test) wantError(err error, kind apperr.Kind, message string) {
	t.Helper()
	if !apperr.Is(err, kind) || err.Error() != message {
		t.Errorf("got %v, want %s: %s", err, kind, message)
	}
}

func TestSentAfterTheDelay(t *testing.T) {
	run(t, &sender{}, func(t *test) {
		item := t.hold("Oi", 10*time.Second)
		want := model.OutboxItem{
			ID: item.ID, SendAt: in(10 * time.Second), WaitMs: 10_000, Status: model.OutboxWaiting, Subject: "Oi",
			Recipients: []model.Address{{Email: "bob@example.com"}},
		}
		if item.ID == "" || !reflect.DeepEqual(item, want) {
			t.Errorf("got %+v, want %+v", item, want)
		}
		sleep(9 * time.Second)
		t.wantSent()
		t.wantCounts(1, 1)
		if wait := t.List()[0].WaitMs; wait != 1000 {
			t.Errorf("%d ms left", wait)
		}

		sleep(2 * time.Second)
		t.wantSent("Oi")
		t.wantCounts(0, 0)
		sent := model.EventOutboxSent{ID: item.ID, Subject: "Oi", Result: model.SendResult{MessageID: "Oi@test", Saved: true}}
		if e := t.event(); !reflect.DeepEqual(e, sent) {
			t.Errorf("event %+v", e)
		}
		_, err := t.Cancel(item.ID)
		t.wantError(err, apperr.NotFound, "The message was already sent.")
	})
}

func TestCancelReturnsTheMessageAndNothingIsSent(t *testing.T) {
	run(t, &sender{}, func(t *test) {
		d := draft("Desfeito")
		d.Cc = []model.Address{model.NewAddress("Carol", "carol@example.com")}
		d.RequestReceipt = true
		d.DraftRef = &model.MessageRef{Folder: "Drafts", UID: 7}
		item, err := t.Hold(d, true, in(10*time.Second))
		if err != nil || len(item.Recipients) != 2 {
			t.Fatal(item, err)
		}
		sleep(3 * time.Second)
		if back, err := t.Cancel(item.ID); err != nil || !reflect.DeepEqual(back, d) {
			t.Errorf("%+v, %v", back, err)
		}
		sleep(time.Minute)
		t.wantSent()
		t.wantCounts(0, 0)
		if e := t.event(); e != nil {
			t.Errorf("no event for a cancelled message: %+v", e)
		}
		_, err = t.Cancel(item.ID)
		t.wantError(err, apperr.NotFound, "The message was already sent.")
	})
}

func TestFlushSendsEverythingAtOnce(t *testing.T) {
	run(t, &sender{}, func(t *test) {
		t.hold("Segundo", 30*time.Second)
		t.hold("Primeiro", 20*time.Second)
		if l := t.List(); l[0].Subject != "Primeiro" || l[1].Subject != "Segundo" {
			t.Errorf("the next to go first: %+v", l)
		}
		started := time.Now()
		t.Flush(t.Context())
		if d := time.Since(started); d != 0 {
			t.Errorf("flushed after %v", d)
		}
		t.wantSent("Primeiro", "Segundo")
		t.wantCounts(0, 0)
		// The timers that were cut short send nothing twice.
		sleep(time.Minute)
		t.wantSent("Primeiro", "Segundo")

		// Closing (shutdown, sign-out) sends too, and then holds nothing more.
		t.hold("Último", 30*time.Second)
		t.Close(t.Context())
		t.wantSent("Primeiro", "Segundo", "Último")
		if d := time.Since(started); d != time.Minute {
			t.Errorf("closed after %v", d)
		}
		_, err := t.Hold(draft("Tarde"), true, in(5*time.Second))
		t.wantError(err, apperr.Invalid, "The account is closing. Send the message again.")
		t.Close(t.Context())
	})
}

func TestFailureIsReportedAndTheMessageKept(t *testing.T) {
	refused := apperr.New(apperr.Network, "The server cannot be reached.")
	s := &sender{send: func(d model.Draft) (*model.Draft, error) {
		d.DraftRef = &model.MessageRef{Folder: "Drafts", UID: 42}
		return &d, fmt.Errorf("sending: %w", refused)
	}}
	run(t, s, func(t *test) {
		item := t.hold("Falhou", 5*time.Second)
		sleep(6 * time.Second)
		want := model.EventOutboxFailed{ID: item.ID, Subject: "Falhou", Error: refused, SavedInDrafts: true}
		if e := t.event(); !reflect.DeepEqual(e, want) {
			t.Errorf("event %+v", e)
		}
		l := t.List()[0]
		if l.Status != model.OutboxFailed || l.Error != refused || !l.SavedInDrafts || l.WaitMs != 0 {
			t.Errorf("%+v", l)
		}
		t.wantCounts(1, 0)
		// Flushing does not try it again; reopening it continues the copy
		// saved in Drafts.
		t.Flush(t.Context())
		t.wantSent("Falhou")
		back, err := t.Cancel(item.ID)
		if err != nil || back.DraftRef == nil || back.DraftRef.UID != 42 {
			t.Errorf("%+v, %v", back, err)
		}
		t.wantCounts(0, 0)
	})
}

func TestAFailureNotSavedKeepsTheMessageAsItWas(t *testing.T) {
	s := &sender{send: func(model.Draft) (*model.Draft, error) { return nil, errors.New("boom") }}
	run(t, s, func(t *test) {
		item := t.hold("Falhou", 0)
		sleep(0)
		e, ok := t.event().(model.EventOutboxFailed)
		if !ok || e.SavedInDrafts || e.Error.Kind != apperr.Internal || e.Error.Detail != "boom" {
			t.Errorf("event %+v", e)
		}
		if back, err := t.Cancel(item.ID); err != nil || !reflect.DeepEqual(back, draft("Falhou")) {
			t.Errorf("%+v, %v", back, err)
		}
	})
}

func TestAMessageOnItsWayCannotBeCancelledAndFlushWaitsForIt(t *testing.T) {
	var gate chan struct{}
	s := &sender{send: func(model.Draft) (*model.Draft, error) { <-gate; return nil, nil }}
	run(t, s, func(t *test) {
		gate = make(chan struct{})
		item := t.hold("Lento", time.Second)
		sleep(2 * time.Second)
		if l := t.List()[0]; l.Status != model.OutboxSending || l.WaitMs != 0 {
			t.Errorf("%+v", l)
		}
		_, err := t.Cancel(item.ID)
		t.wantError(err, apperr.Invalid, "The message is already being sent.")
		t.wantError(t.Dismiss(item.ID), apperr.Invalid, "The message has not been sent yet.")
		t.wantCounts(1, 1)

		flushed := make(chan struct{})
		go func() {
			t.Flush(t.Context())
			close(flushed)
		}()
		sleep(time.Second)
		select {
		case <-flushed:
			t.Error("flush did not wait for the send in flight")
		default:
		}
		close(gate)
		<-flushed
		t.wantCounts(0, 0)
		t.wantSent("Lento")
	})
}

func TestHoldsAreLimited(t *testing.T) {
	run(t, &sender{}, func(t *test) {
		const tooLong = "A message can be held for at most 5 minutes."
		for _, at := range []int64{in(MaxHold + time.Millisecond), math.MaxInt64} {
			_, err := t.Hold(draft("Longe"), true, at)
			t.wantError(err, apperr.Invalid, tooLong)
		}
		t.hold("Limite", MaxHold)
		// A time in the past sends at once.
		for _, at := range []int64{in(-5 * time.Second), math.MinInt64} {
			item, err := t.Hold(draft("Já"), true, at)
			if err != nil || item.SendAt != in(0) || item.WaitMs != 0 {
				t.Errorf("%+v, %v", item, err)
			}
		}
		sleep(0)
		t.wantSent("Já", "Já")
		sleep(MaxHold)
		t.wantSent("Já", "Já", "Limite")
	})
}

func failing() *sender {
	return &sender{send: func(model.Draft) (*model.Draft, error) {
		return nil, apperr.New(apperr.Network, "The server cannot be reached.")
	}}
}

func TestFailedMessagesCanBeDismissedAndDoNotBlockNewOnes(t *testing.T) {
	run(t, failing(), func(t *test) {
		var ids []string
		for i := range MaxItems {
			ids = append(ids, t.hold(fmt.Sprint("F", i), time.Second).ID)
		}
		// Full while they wait.
		_, err := t.Hold(draft("Cheio"), true, in(time.Second))
		t.wantError(err, apperr.TooLarge, "Too many messages are waiting to be sent. Try again in a moment.")
		sleep(2 * time.Second)
		t.wantCounts(MaxItems, 0)
		// Failed ones do not count: new messages are still accepted.
		next := t.hold("Novo", 30*time.Second)
		// Dismissing forgets a failure, once seen; a waiting message stays.
		for range 2 {
			if err := t.Dismiss(ids[0]); err != nil {
				t.Error(err)
			}
		}
		t.wantError(t.Dismiss(next.ID), apperr.Invalid, "The message has not been sent yet.")
		t.wantCounts(MaxItems, 1)
		if slices.ContainsFunc(t.List(), func(i model.OutboxItem) bool { return i.ID == ids[0] }) {
			t.Error("still listed")
		}
		// Past maxFailed, the oldest failure goes.
		if _, err := t.Cancel(next.ID); err != nil {
			t.Error(err)
		}
		for i := range 3 {
			t.hold(fmt.Sprint("G", i), time.Second)
		}
		sleep(2 * time.Second)
		t.wantCounts(maxFailed, 0)
		var recent int
		for _, i := range t.List() {
			if i.Subject[0] == 'G' {
				recent++
			}
		}
		if recent != 3 {
			t.Errorf("%d of the last 3 failures kept", recent)
		}
	})
}

func TestOldFailuresAreForgotten(t *testing.T) {
	run(t, failing(), func(t *test) {
		t.hold("Velha", 0)
		sleep(failedTTL)
		t.hold("Nova", 0)
		sleep(time.Second)
		t.wantCounts(2, 0)
		t.hold("Outra", 0)
		sleep(0)
		if l := t.List(); len(l) != 2 || l[0].Subject != "Nova" || l[1].Subject != "Outra" {
			t.Errorf("%+v", l)
		}
	})
}

func TestFlushSendsTogetherWithinOneDeadline(t *testing.T) {
	// A server that does not answer: every send hangs.
	var gate chan struct{}
	s := &sender{send: func(model.Draft) (*model.Draft, error) { <-gate; return nil, nil }}
	run(t, s, func(t *test) {
		gate = make(chan struct{})
		for i := range 3 {
			t.hold(fmt.Sprint("M", i), 30*time.Second)
		}
		// The caller may give up earlier.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		begun := time.Now()
		t.Flush(ctx)
		if d := time.Since(begun); d != time.Second {
			t.Errorf("waited %v", d)
		}
		t.wantSent("M0", "M1", "M2")
		// One deadline for all of them, not three.
		begun = time.Now()
		t.Close(t.Context())
		if d := time.Since(begun); d != FlushTimeout {
			t.Errorf("waited %v", d)
		}
		t.wantCounts(3, 3)
		// A send that outlasts the wait still finishes and reports.
		close(gate)
		sleep(0)
		t.wantCounts(0, 0)
		for range 3 {
			if e, ok := t.event().(model.EventOutboxSent); !ok {
				t.Errorf("event %+v", e)
			}
		}
		t.wantSent("M0", "M1", "M2")
	})
}

func TestAPausedOutboxRefusesNewMessagesUntilReopened(t *testing.T) {
	run(t, &sender{}, func(t *test) {
		t.hold("Antes", 30*time.Second)
		t.SetOpen(false)
		if _, err := t.Hold(draft("Durante"), true, in(5*time.Second)); err == nil {
			t.Error("held while closed")
		}
		t.wantSent()
		t.Flush(t.Context())
		t.wantSent("Antes")
		t.SetOpen(true)
		t.hold("Depois", 5*time.Second)
		sleep(5 * time.Second)
		t.wantSent("Antes", "Depois")
	})
}

// Whatever comes first, a message goes out once or comes back, never both.
func TestSentOnceWhoeverComesFirst(t *testing.T) {
	for range 200 {
		run(t, &sender{}, func(t *test) {
			item := t.hold("Uma vez", time.Second)
			var cancelled bool
			var wg sync.WaitGroup
			wg.Go(func() { time.Sleep(time.Second); _, err := t.Cancel(item.ID); cancelled = err == nil })
			wg.Go(func() { time.Sleep(time.Second); t.Flush(t.Context()) })
			wg.Go(func() { time.Sleep(time.Second); t.Close(t.Context()) })
			wg.Wait()
			sleep(time.Second)
			want := 1
			if cancelled {
				want = 0
			}
			if n := len(t.sender.sent()); n != want {
				t.Errorf("sent %d times, cancelled: %v", n, cancelled)
			}
			t.wantCounts(0, 0)
		})
	}
}

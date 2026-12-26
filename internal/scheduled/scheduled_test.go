package scheduled

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/events"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store"
)

type sent struct {
	subject  string
	bytes    int
	saveCopy bool
}

// sender is a Sender that notes what it gets and answers with send, or that
// all is well.
type sender struct {
	send func(ctx context.Context) error

	mu  sync.Mutex
	log []sent
}

func (s *sender) SendResolved(ctx context.Context, d model.Draft, files []model.ResolvedAttachment, saveCopy bool) (model.SendResult, error) {
	size := 0
	for _, f := range files {
		size += len(f.Bytes)
	}
	s.mu.Lock()
	s.log = append(s.log, sent{d.Subject, size, saveCopy})
	s.mu.Unlock()
	if s.send != nil {
		if err := s.send(ctx); err != nil {
			return model.SendResult{}, err
		}
	}
	return model.SendResult{MessageID: d.Subject + "@test", Saved: true}, nil
}

func (s *sender) sent() []sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.log)
}

func (s *sender) want(t *testing.T, want ...sent) {
	t.Helper()
	if got := s.sent(); !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
}

// client is the scheduled messages of one signed-in client and its loop.
type client struct {
	*Scheduled
	*Loop
	events <-chan model.MailEvent
}

func signIn(t *testing.T, db *store.Store, s *sender) *client {
	bus := events.NewBus[model.MailEvent](64)
	received, _ := bus.Subscribe()
	wake := NewWake()
	scheduled := New(db, "me", s, bus, wake)
	c := &client{scheduled, Start(scheduled, wake), received}
	t.Cleanup(c.Stop)
	return c
}

// received is the events so far of type E.
func received[E model.MailEvent](events <-chan model.MailEvent) (out []E) {
	for {
		select {
		case e := <-events:
			if e, ok := e.(E); ok {
				out = append(out, e)
			}
		default:
			return out
		}
	}
}

func memory(t *testing.T) *store.Store {
	t.Helper()
	db := must(store.Memory())
	t.Cleanup(func() { db.Close() })
	return db
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantError(t *testing.T, err error, kind apperr.Kind, message string) {
	t.Helper()
	if !apperr.Is(err, kind) || err.Error() != message {
		t.Errorf("got %v, want %s: %s", err, kind, message)
	}
}

func draft(subject string) model.Draft {
	return model.Draft{Subject: subject, To: []model.Address{model.NewAddress("", "bob@example.com")}}
}

func file(name, content string) model.ResolvedAttachment {
	return model.ResolvedAttachment{Filename: name, ContentType: "application/pdf", Bytes: []byte(content)}
}

func now() int64 { return time.Now().UnixMilli() }

func in(d time.Duration) int64 { return time.Now().Add(d).UnixMilli() }

func (c *client) schedule(t *testing.T, subject string, d time.Duration) model.ScheduledItem {
	t.Helper()
	item, err := c.Create(draft(subject), nil, true, in(d), now())
	check(t, err)
	return item
}

// sleep lets d pass, and what is due then happen.
func sleep(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func TestSendsAtTheTimeWithItsFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, s := memory(t), &sender{}
		c := signIn(t, db, s)
		d := draft("Amanhã")
		d.DraftRef = &model.MessageRef{Folder: "Drafts", UID: 3}
		item := must(c.Create(d, []model.ResolvedAttachment{file("a.pdf", "%PDF-1"), file("b.pdf", "%PDF-22")}, false, in(time.Hour), now()))
		want := model.ScheduledItem{
			ID: item.ID, SendAt: in(time.Hour), Status: model.OutboxWaiting, Subject: "Amanhã",
			Recipients: []model.Address{{Email: "bob@example.com"}}, Files: 2,
		}
		if item.ID == "" || !reflect.DeepEqual(item, want) {
			t.Errorf("got %+v, want %+v", item, want)
		}
		if list := must(c.List()); !reflect.DeepEqual(list, []model.ScheduledItem{want}) {
			t.Errorf("%+v", list)
		}

		sleep(3599 * time.Second)
		s.want(t)
		sleep(time.Second)
		s.want(t, sent{"Amanhã", 13, false})
		if list := must(c.List()); list == nil || len(list) != 0 {
			t.Errorf("%+v", list)
		}
		if files := must(db.ScheduledFiles("me", item.ID)); len(files) != 0 {
			t.Error("files not forgotten after sending")
		}
		result := model.SendResult{MessageID: "Amanhã@test", Saved: true}
		if e := received[model.EventScheduledSent](c.events); !reflect.DeepEqual(e, []model.EventScheduledSent{{ID: item.ID, Subject: "Amanhã", Result: result}}) {
			t.Errorf("%+v", e)
		}
	})
}

func TestSurvivesARestartAndOverdueOnesGoAtStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, s := memory(t), &sender{}
		// Scheduled, then the client closes (sign-out): nothing is sent early.
		first := signIn(t, db, s)
		must(first.Create(draft("Depois"), []model.ResolvedAttachment{file("x.bin", string(make([]byte, 100)))}, true, in(10*time.Minute), now()))
		first.schedule(t, "Atrasada", time.Minute)
		first.Stop()
		<-first.Done()
		sleep(2 * time.Minute)
		s.want(t)
		if n := len(must(db.Scheduled("me"))); n != 2 {
			t.Errorf("%d kept", n)
		}

		// Signing in again: the overdue one goes at once, the other at its time.
		second := signIn(t, db, s)
		sleep(0)
		s.want(t, sent{"Atrasada", 0, true})
		sleep(8*time.Minute - time.Second)
		s.want(t, sent{"Atrasada", 0, true})
		sleep(time.Second)
		s.want(t, sent{"Atrasada", 0, true}, sent{"Depois", 100, true})
		if n := len(must(second.List())); n != 0 {
			t.Errorf("%d left", n)
		}
	})
}

func TestTwoClientsOfOneOwnerSendOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, s := memory(t), &sender{}
		a, b := signIn(t, db, s), signIn(t, db, s)
		a.schedule(t, "Uma vez", 30*time.Second)
		sleep(200 * time.Second)
		s.want(t, sent{"Uma vez", 0, true})
		// One scheduled by a client that left goes out within MaxNap.
		a.schedule(t, "Do outro", 10*time.Second)
		a.Stop()
		sleep(MaxNap)
		s.want(t, sent{"Uma vez", 0, true}, sent{"Do outro", 0, true})
		b.Stop()
	})
}

func TestCancelAndReschedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, s := memory(t), &sender{}
		c := signIn(t, db, s)
		d := draft("Cancelada")
		d.Cc = []model.Address{model.NewAddress("Carol", "carol@example.com")}
		d.HTML = model.Ptr("<p>Oi</p>")
		d.DraftRef = &model.MessageRef{Folder: "Drafts", UID: 3}
		d.Attachments = []model.DraftAttachment{{Filename: "before.pdf"}}
		files := []model.ResolvedAttachment{
			file("a.pdf", "%PDF"),
			{Filename: "logo.png", ContentType: "image/png", Bytes: []byte{}, Inline: true, ContentID: model.Ptr("logo@x")},
		}
		item := must(c.Create(d, files, true, in(time.Minute), now()))
		other := c.schedule(t, "Remarcada", time.Minute)

		_, peeked, err := c.Peek(item.ID)
		check(t, err)
		back, taken, err := c.Take(item.ID)
		check(t, err)
		if !reflect.DeepEqual(peeked, files) || !reflect.DeepEqual(taken, files) {
			t.Errorf("files %+v, %+v", peeked, taken)
		}
		if back.Subject != "Cancelada" || back.Cc[0].Email != "carol@example.com" || *back.HTML != "<p>Oi</p>" || back.DraftRef != nil {
			t.Errorf("%+v", back)
		}
		upload := model.AttachmentSource{Source: model.SourceUpload, ID: "scheduled"}
		if want := []model.DraftAttachment{
			{AttachmentSource: upload, Filename: "a.pdf", ContentType: "application/pdf", Size: 4},
			{AttachmentSource: upload, Filename: "logo.png", ContentType: "image/png", Inline: true, ContentID: model.Ptr("logo@x")},
		}; !reflect.DeepEqual(back.Attachments, want) {
			t.Errorf("attachments %+v", back.Attachments)
		}
		_, _, err = c.Take(item.ID)
		wantError(t, err, apperr.NotFound, "The message was already sent.")
		_, _, err = c.Peek(item.ID)
		wantError(t, err, apperr.NotFound, "The message was already sent.")
		_, err = c.Reschedule(item.ID, in(time.Hour), now())
		wantError(t, err, apperr.NotFound, "The message was already sent.")

		moved := must(c.Reschedule(other.ID, in(time.Hour), now()))
		if moved.ID != other.ID || moved.SendAt != in(time.Hour) {
			t.Errorf("%+v", moved)
		}
		sleep(2 * time.Minute)
		s.want(t)
		// Brought forward, it goes at once.
		must(c.Reschedule(other.ID, now(), now()))
		sleep(0)
		s.want(t, sent{"Remarcada", 0, true})
	})
}

func TestWhatCannotBeScheduled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := memory(t)
		c := signIn(t, db, &sender{})
		for d, ok := range map[time.Duration]bool{MaxAhead: true, MaxAhead + time.Millisecond: false} {
			item, err := c.Create(draft("Longe"), nil, true, in(d), now())
			if !ok {
				wantError(t, err, apperr.Invalid, "Pick a date within the next five years.")
				continue
			}
			check(t, err)
			_, err = c.Reschedule(item.ID, in(d+time.Second), now())
			wantError(t, err, apperr.Invalid, "Pick a date within the next five years.")
			_, _, err = c.Take(item.ID)
			check(t, err)
		}
		for _, pgp := range []model.DraftPGP{{Sign: true}, {Encrypt: true}} {
			d := draft("Secreta")
			d.PGP = pgp
			_, err := c.Create(d, nil, true, in(time.Hour), now())
			wantError(t, err, apperr.Invalid, "Signed or encrypted messages cannot be scheduled. Send them now.")
			if apperr.From(err).Detail != "pgp-scheduled" {
				t.Errorf("%+v", err)
			}
		}
		// A failed message does not take the place of a new one.
		failed := &store.ScheduledRecord{ID: "failed", State: store.ScheduledFailed, Draft: draft("Falhou")}
		check(t, db.AddScheduled("me", failed, nil))
		for i := range MaxScheduled {
			c.schedule(t, fmt.Sprint(i), time.Hour)
		}
		_, err := c.Create(draft("Demais"), nil, true, in(time.Hour), now())
		wantError(t, err, apperr.TooLarge, "At most 200 messages can wait to be sent.")
	})
}

func TestFailuresRetryWhenTheServerIsAwayThenStay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		away := apperr.New(apperr.Network, "The server cannot be reached.")
		s := &sender{send: func(context.Context) error { return away }}
		c := signIn(t, memory(t), s)
		item := c.schedule(t, "Sem rede", 10*time.Second)
		sleep(10 * time.Second)
		for try := 1; try < MaxAttempts; try++ {
			if n := len(s.sent()); n != try {
				t.Fatalf("tried %d times, want %d", n, try)
			}
			// It waits, and shows why.
			if l := must(c.List())[0]; l.Status != model.OutboxWaiting || !reflect.DeepEqual(l.Error, away) {
				t.Errorf("%+v", l)
			}
			if e := received[model.EventScheduledFailed](c.events); e != nil {
				t.Errorf("%+v", e)
			}
			sleep(RetryAfter - time.Millisecond)
			if n := len(s.sent()); n != try {
				t.Fatal("tried again too early")
			}
			sleep(time.Millisecond)
		}
		sleep(time.Hour)
		if n := len(s.sent()); n != MaxAttempts {
			t.Errorf("tried %d times", n)
		}
		if l := must(c.List())[0]; l.Status != model.OutboxFailed || !reflect.DeepEqual(l.Error, away) {
			t.Errorf("%+v", l)
		}
		if e := received[model.EventScheduledFailed](c.events); !reflect.DeepEqual(e, []model.EventScheduledFailed{{ID: item.ID, Subject: "Sem rede", Error: away}}) {
			t.Errorf("%+v", e)
		}
		// A failed message can be reopened, or given a new time.
		must(c.Reschedule(item.ID, in(time.Minute), now()))
		if l := must(c.List())[0]; l.Status != model.OutboxWaiting || l.Error != nil {
			t.Errorf("%+v", l)
		}
		_, _, err := c.Take(item.ID)
		check(t, err)
	})
}

func TestOtherFailuresAreNotRetried(t *testing.T) {
	const interrupted = "Sending was interrupted. The message may have been sent; check Sent before sending it again."
	for name, test := range map[string]struct {
		err  error
		want *apperr.Error
	}{
		"refused":  {apperr.NewServer("The outgoing server refused the message."), apperr.NewServer("The outgoing server refused the message.")},
		"in doubt": {fmt.Errorf("%w: %w", ErrInDoubt, io.ErrUnexpectedEOF), apperr.New(apperr.Network, interrupted).WithDetail("the message may have been sent: unexpected EOF")},
		"in doubt, explained": {
			fmt.Errorf("%w: %w", ErrInDoubt, apperr.New(apperr.Network, "Connection lost.")),
			apperr.New(apperr.Network, interrupted).WithDetail("Connection lost."),
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &sender{send: func(context.Context) error { return test.err }}
				c := signIn(t, memory(t), s)
				c.schedule(t, "Uma vez", time.Second)
				sleep(time.Hour)
				s.want(t, sent{"Uma vez", 0, true})
				if l := must(c.List())[0]; l.Status != model.OutboxFailed || !reflect.DeepEqual(l.Error, test.want) {
					t.Errorf("%+v", l.Error)
				}
				if e := received[model.EventScheduledFailed](c.events); len(e) != 1 || !reflect.DeepEqual(e[0].Error, test.want) {
					t.Errorf("%+v", e)
				}
			})
		})
	}
}

// A client that stopped half-way (a crash) leaves a message that may have
// gone out: the user decides, it is never sent again by itself.
func TestASendCutShortBecomesAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, s := memory(t), &sender{}
		check(t, db.AddScheduled("me", &store.ScheduledRecord{ID: "x", SendAt: now(), State: store.ScheduledWaiting, Draft: draft("Cortada")}, nil))
		if r := must(db.ClaimScheduled("me", "x", now()-1)); r != nil {
			t.Error("not due yet")
		}
		if r := must(db.ClaimScheduled("me", "x", now())); r == nil {
			t.Error("not claimed")
		}
		if r := must(db.ClaimScheduled("me", "x", now())); r != nil {
			t.Error("claimed twice")
		}
		c := signIn(t, db, s)
		_, _, err := c.Take("x")
		wantError(t, err, apperr.Invalid, "The message is being sent.")
		_, _, err = c.Peek("x")
		wantError(t, err, apperr.Invalid, "The message is being sent.")
		_, err = c.Reschedule("x", in(time.Hour), now())
		wantError(t, err, apperr.Invalid, "The message is being sent.")

		sleep(time.Duration(store.StaleClaimMs) * time.Millisecond)
		if l := must(c.List())[0]; l.Status != model.OutboxSending {
			t.Errorf("a recent claim stays: %+v", l)
		}
		received[model.MailEvent](c.events)
		sleep(MaxNap)
		if l := must(c.List())[0]; l.Status != model.OutboxFailed || l.Error.Message != errInterrupted.Message {
			t.Errorf("%+v", l)
		}
		if e := received[model.EventScheduledChanged](c.events); len(e) != 1 {
			t.Errorf("%d events", len(e))
		}
		if owners := must(db.OwnersWithTimers()); len(owners) != 0 {
			t.Error(owners)
		}
		sleep(time.Hour)
		s.want(t)
	})
}

// A message that went out, but could not be removed from the store, is not
// sent again after a restart either.
func TestASentMessageLeftBehindIsNotSentAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "store.db")
		db := must(store.Open(path))
		s := &sender{send: func(context.Context) error { return db.Close() }}
		c := signIn(t, db, s)
		c.schedule(t, "Uma vez", 0)
		sleep(time.Second)
		s.want(t, sent{"Uma vez", 0, true})
		if e := received[model.EventScheduledSent](c.events); len(e) != 1 {
			t.Errorf("%+v", e)
		}
		c.Stop()
		<-c.Done()

		again := must(store.Open(path))
		defer again.Close()
		s.send = nil
		c = signIn(t, again, s)
		sleep(time.Hour)
		c.Stop()
		<-c.Done()
		s.want(t, sent{"Uma vez", 0, true})
		if l := must(c.List()); len(l) != 1 || l[0].Status != model.OutboxFailed || l[0].Error.Message != errInterrupted.Message {
			t.Errorf("%+v", l)
		}
	})
}

// Closing the account neither cuts a message on its way short nor starts
// another one.
func TestStopLetsTheMessageOnItsWayFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := memory(t)
		s := &sender{send: func(ctx context.Context) error {
			time.Sleep(time.Minute)
			return ctx.Err()
		}}
		c := signIn(t, db, s)
		c.schedule(t, "A caminho", time.Second)
		c.schedule(t, "Depois", 2*time.Second)
		sleep(time.Second)
		s.want(t, sent{"A caminho", 0, true})
		c.schedule(t, "Também", 0)
		sleep(time.Minute)
		s.want(t, sent{"A caminho", 0, true}, sent{"Também", 0, true})

		c.Stop()
		select {
		case <-c.Done():
			t.Error("done while a message is being sent")
		default:
		}
		<-c.Done()
		s.want(t, sent{"A caminho", 0, true}, sent{"Também", 0, true})
		if l := must(c.List()); len(l) != 1 || l[0].Subject != "Depois" || l[0].Status != model.OutboxWaiting {
			t.Errorf("%+v", l)
		}
		if e := received[model.EventScheduledSent](c.events); len(e) != 2 {
			t.Errorf("%+v", e)
		}
	})
}

// A claim made after others were sent, which took long, is a new one: another
// client must not take it for one left behind by a crash.
func TestClaimsAreAsOldAsTheirSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := memory(t)
		s := &sender{send: func(context.Context) error { time.Sleep(14 * time.Minute); return nil }}
		a := signIn(t, db, s)
		b := signIn(t, db, s)
		for _, subject := range []string{"1", "2", "3"} {
			check(t, db.AddScheduled("me", &store.ScheduledRecord{ID: subject, SendAt: now(), State: store.ScheduledWaiting, Draft: draft(subject)}, nil))
		}
		sleep(time.Hour)
		if n := len(s.sent()); n != 3 {
			t.Errorf("sent %d times", n)
		}
		for _, c := range []*client{a, b} {
			if e := received[model.EventScheduledFailed](c.events); e != nil {
				t.Errorf("%+v", e)
			}
		}
		if l := must(a.List()); len(l) != 0 {
			t.Errorf("%+v", l)
		}
	})
}

func TestAnErrorOfTheStoreIsReturned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, s := memory(t), &sender{}
		c := signIn(t, db, s)
		c.schedule(t, "x", time.Hour)
		check(t, db.Close())
		_, create := c.Create(draft("x"), nil, true, now(), now())
		_, list := c.List()
		_, _, peek := c.Peek("x")
		_, _, take := c.Take("x")
		_, reschedule := c.Reschedule("x", now(), now())
		if err := errors.Join(create, list, peek, take, reschedule); len(err.(interface{ Unwrap() []error }).Unwrap()) != 5 {
			t.Error(err)
		}
		if next := c.RunDue(t.Context(), now()); next != Never {
			t.Error(next)
		}
		s.want(t)
	})
}

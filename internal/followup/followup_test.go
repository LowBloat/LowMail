package followup

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/events"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/store"
)

// checker is a Checker with one answer for every message, which counts how
// often it is asked.
type checker struct {
	replied bool
	during  func(ctx context.Context) error

	mu     sync.Mutex
	err    error
	checks int
}

func (c *checker) HasReply(ctx context.Context, _ *store.FollowUpRecord) (bool, error) {
	c.mu.Lock()
	c.checks++
	c.mu.Unlock()
	if c.during != nil {
		if err := c.during(ctx); err != nil {
			return false, err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.replied, c.err
}

func (c *checker) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = err
}

func (c *checker) want(t *testing.T, checks int) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.checks != checks {
		t.Errorf("checked %d times, want %d", c.checks, checks)
	}
}

// client is the reminders of one signed-in client and their loop.
type client struct {
	*FollowUps
	*scheduled.Loop
	events <-chan model.MailEvent
}

func signIn(t *testing.T, db *store.Store, c *checker) *client {
	bus := events.NewBus[model.MailEvent](64)
	received, _ := bus.Subscribe()
	wake := scheduled.NewWake()
	followUps := New(db, "me", c, bus, wake)
	out := &client{followUps, scheduled.Start(followUps, wake), received}
	t.Cleanup(out.Stop)
	return out
}

func (c *client) wantDue(t *testing.T, want ...string) {
	t.Helper()
	var got []string
	for {
		select {
		case e := <-c.events:
			if e, ok := e.(model.EventFollowUpDue); ok {
				got = append(got, e.ID)
			}
			continue
		default:
		}
		break
	}
	if !slices.Equal(got, want) {
		t.Errorf("due %q, want %q", got, want)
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

func now() int64 { return time.Now().UnixMilli() }

func in(d time.Duration) int64 { return time.Now().Add(d).UnixMilli() }

func record(kind model.FollowUpKind, messageID string, dueAt int64) store.FollowUpRecord {
	return store.FollowUpRecord{
		Kind: kind, MessageID: model.Text(messageID), Folder: "Sent", UID: 7, Subject: "Proposta",
		People: []model.Address{model.NewAddress("Bob", "bob@example.com")}, SentAt: now(), DueAt: dueAt,
	}
}

func (c *client) add(t *testing.T, kind model.FollowUpKind, messageID string, d time.Duration) model.FollowUpItem {
	t.Helper()
	item, err := c.Add(record(kind, messageID, in(d)), now())
	check(t, err)
	return item
}

// sleep lets d pass, and what is due then happen.
func sleep(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

const day = 24 * time.Hour

func TestAReplyDropsTheReminderSilently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := &checker{replied: true}
		c := signIn(t, memory(t), asked)
		added := c.add(t, model.FollowUpNoReply, "a@x", 3*day)
		want := model.FollowUpItem{
			ID: added.ID, Kind: model.FollowUpNoReply, DueAt: in(3 * day), Subject: "Proposta",
			People: []model.Address{model.NewAddress("Bob", "bob@example.com")}, Folder: "Sent", UID: 7, MessageID: model.Ptr("a@x"), SentAt: now(),
		}
		if added.ID == "" || !reflect.DeepEqual(added, want) {
			t.Errorf("got %+v, want %+v", added, want)
		}
		if l := must(c.List()); !reflect.DeepEqual(l, []model.FollowUpItem{want}) {
			t.Errorf("%+v", l)
		}
		sleep(3*day - time.Second)
		asked.want(t, 0)
		sleep(time.Second)
		asked.want(t, 1)
		if l := must(c.List()); len(l) != 0 {
			t.Errorf("not dropped: %+v", l)
		}
		c.wantDue(t)
	})
}

func TestNoReplySurfacesAndStaysUntilDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := &checker{}
		c := signIn(t, memory(t), asked)
		added := c.add(t, model.FollowUpNoReply, "b@x", day)
		sleep(day)
		c.wantDue(t, added.ID)
		if l := must(c.List()); len(l) != 1 || !l[0].Due {
			t.Errorf("%+v", l)
		}
		// Due once: later looks leave it be.
		sleep(10 * time.Minute)
		asked.want(t, 1)
		c.wantDue(t)
		// "Remind me again later" waits again; done removes it.
		if again := must(c.Reschedule(added.ID, in(2*time.Hour), now())); again.Due || again.DueAt != in(2*time.Hour) {
			t.Errorf("%+v", again)
		}
		sleep(2 * time.Hour)
		c.wantDue(t, added.ID)
		check(t, c.Delete(added.ID))
		check(t, c.Delete(added.ID))
		if l := must(c.List()); l == nil || len(l) != 0 {
			t.Errorf("%+v", l)
		}
	})
}

func TestPlainRemindersSurfaceWithoutACheckAndSurviveARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, asked := memory(t), &checker{replied: true}
		first := signIn(t, db, asked)
		added := first.add(t, model.FollowUpRemind, "c@x", time.Hour)
		// The same message again: one reminder, the new time.
		again := first.add(t, model.FollowUpRemind, "c@x", 2*time.Hour)
		if l := must(first.List()); len(l) != 1 || l[0].ID != again.ID || added.ID == again.ID {
			t.Errorf("%+v", l)
		}
		first.Stop()
		<-first.Done()
		sleep(3 * time.Hour)
		if r := must(db.FollowUps("me"))[0]; r.State != store.FollowUpWaiting {
			t.Errorf("nobody signed in: still waiting, not %s", r.State)
		}
		if owners := must(db.OwnersWithTimers()); !slices.Equal(owners, []string{"me"}) {
			t.Error(owners)
		}

		second := signIn(t, db, asked)
		sleep(0)
		second.wantDue(t, again.ID)
		asked.want(t, 0)
	})
}

func TestAnUnreachableServerTriesAgainLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := &checker{err: apperr.New(apperr.Network, "The server cannot be reached.")}
		c := signIn(t, memory(t), asked)
		added := c.add(t, model.FollowUpNoReply, "d@x", time.Hour)
		sleep(time.Hour)
		asked.want(t, 1)
		if must(c.List())[0].Due {
			t.Error("shown, but unknown yet")
		}
		asked.fail(nil)
		sleep(CheckRetry - time.Millisecond)
		asked.want(t, 1)
		sleep(time.Millisecond)
		asked.want(t, 2)
		c.wantDue(t, added.ID)
	})
}

func TestAReminderThatCannotBeCheckedIsShown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := &checker{err: apperr.NewServer("The server refused the search.")}
		c := signIn(t, memory(t), asked)
		added := c.add(t, model.FollowUpNoReply, "d@x", time.Hour)
		sleep(time.Hour)
		c.wantDue(t, added.ID)
	})
}

// Signing out in the middle of a check says nothing about replies, and
// nobody would hear of the reminders that were to come after it: the next
// sign-in shows them all.
func TestWhatWasNotDoneAtSignOutIsDoneAtTheNextSignIn(t *testing.T) {
	for name, answer := range map[string]error{"cut short": apperr.NewInternal("Something went wrong."), "finished": nil} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := memory(t)
				asked := &checker{during: func(ctx context.Context) error { <-ctx.Done(); return answer }}
				c := signIn(t, db, asked)
				checked := c.add(t, model.FollowUpNoReply, "d@x", time.Hour)
				plain := c.add(t, model.FollowUpRemind, "e@x", time.Hour+time.Millisecond)
				after := c.add(t, model.FollowUpNoReply, "f@x", time.Hour+2*time.Millisecond)
				c.Stop()
				<-c.Done()

				sleep(2 * time.Hour)
				c = signIn(t, db, asked)
				sleep(time.Second)
				c.Stop()
				<-c.Done()
				asked.want(t, 1)
				c.wantDue(t)

				next := signIn(t, db, &checker{})
				sleep(0)
				next.wantDue(t, checked.ID, plain.ID, after.ID)
			})
		})
	}
}

// The user can cancel or move a reminder while its message is looked for,
// or that of another one before it.
func TestAReminderChangedDuringACheckIsNotShown(t *testing.T) {
	for name, change := range map[string]func(c *client, id string) error{
		"done":  func(c *client, id string) error { return c.Delete(id) },
		"moved": func(c *client, id string) error { _, err := c.Reschedule(id, in(day), now()); return err },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := memory(t)
				asked := &checker{during: func(context.Context) error { time.Sleep(20 * time.Second); return nil }}
				c := signIn(t, db, asked)
				checked := c.add(t, model.FollowUpNoReply, "d@x", time.Hour)
				plain := c.add(t, model.FollowUpRemind, "e@x", time.Hour+time.Millisecond)
				c.Stop()
				sleep(2 * time.Hour)
				c = signIn(t, db, asked) // both are due
				sleep(time.Second)
				asked.want(t, 1)
				check(t, change(c, checked.ID))
				check(t, change(c, plain.ID))
				sleep(time.Hour)
				c.wantDue(t)
				for _, i := range must(c.List()) {
					if i.Due || i.DueAt <= now() {
						t.Errorf("%+v", i)
					}
				}
			})
		})
	}
}

func TestTimesAndLimits(t *testing.T) {
	db := memory(t)
	f := New(db, "me", &checker{}, events.NewBus[model.MailEvent](4), scheduled.NewWake())
	const now, hour = int64(1_000_000_000_000), int64(3600 * 1000)
	add := func(kind model.FollowUpKind, messageID string, uid uint32, dueAt int64) (model.FollowUpItem, error) {
		r := record(kind, messageID, dueAt)
		r.UID = uid
		return f.Add(r, now)
	}
	for _, c := range []struct {
		dueAt   int64
		message string
	}{
		{now + MinAhead.Milliseconds() - 1, "Pick a time in the future."},
		{now + MinAhead.Milliseconds(), ""},
		{now + scheduled.MaxAhead.Milliseconds(), ""},
		{now + scheduled.MaxAhead.Milliseconds() + 1, "Pick a date within the next five years."},
	} {
		item, err := add(model.FollowUpRemind, "e@x", 7, c.dueAt)
		if c.message == "" {
			check(t, err)
			_, err = f.Reschedule(item.ID, c.dueAt, now)
			check(t, err)
			continue
		}
		wantError(t, err, apperr.Invalid, c.message)
		_, err = f.Reschedule("nope", c.dueAt, now)
		wantError(t, err, apperr.Invalid, c.message)
	}
	remind := must(add(model.FollowUpRemind, "e@x", 7, now+hour))
	// Both kinds for one message are kept apart, and so are messages without
	// a Message-ID in different places.
	must(add(model.FollowUpNoReply, "e@x", 7, now+hour))
	must(add(model.FollowUpRemind, "", 7, now+4*hour))
	must(add(model.FollowUpRemind, "", 7, now+5*hour))
	must(add(model.FollowUpRemind, "", 8, now+5*hour))
	if l := must(f.List()); len(l) != 4 {
		t.Errorf("%+v", l)
	}
	_, err := f.Reschedule("nope", now+hour, now)
	wantError(t, err, apperr.NotFound, "The reminder no longer exists.")
	_, err = f.Get("nope")
	wantError(t, err, apperr.NotFound, "The reminder no longer exists.")
	if r := must(f.Get(remind.ID)); r.People[0].Email != "bob@example.com" || r.CreatedAt != now || r.State != store.FollowUpWaiting {
		t.Errorf("%+v", r)
	}

	// Claimed by a client that stopped: tried again later.
	if n := len(must(db.ClaimDueFollowUps("me", now+2*hour))); n != 2 {
		t.Errorf("claimed %d", n)
	}
	if n := len(must(db.ClaimDueFollowUps("me", now+2*hour))); n != 0 {
		t.Errorf("claimed %d again", n)
	}
	if next := f.RunDue(t.Context(), now+2*hour+store.StaleClaimMs+1); next != now+5*hour {
		t.Errorf("next at %d", next)
	}
	if l := must(f.List()); !l[0].Due || !l[1].Due || l[2].Due {
		t.Errorf("%+v", l)
	}

	for i := range MaxFollowUps - 4 {
		must(add(model.FollowUpRemind, fmt.Sprint(i, "@x"), 7, now+hour))
	}
	_, err = add(model.FollowUpRemind, "f@x", 7, now+hour)
	wantError(t, err, apperr.TooLarge, "At most 500 reminders can wait.")
	// Replacing one is fine.
	must(add(model.FollowUpRemind, "e@x", 7, now+hour))
}

func TestRepliesAreToldApart(t *testing.T) {
	const now = int64(1_700_000_000_000)
	r := record(model.FollowUpNoReply, " <sent@x> ", now+3600*1000)
	r.SentAt = now
	search, ok := NewSearch(&r, []string{"Me@example.com", "alias@example.com"})
	if !ok || search.ID != "sent@x" || search.Subject != "proposta" || search.Since != "2023-11-13" {
		t.Fatalf("%+v", search)
	}
	for _, c := range []struct {
		name          string
		want          bool
		from, subject string
		inReplyTo     string
		references    []string
		date          int64
	}{
		{"names it", true, "carol@example.com", "Re: Proposta", "<sent@x>", nil, now + 1},
		{"in References", true, "carol@example.com", "whatever", "", []string{"first@x", "sent@x"}, now + 1},
		{"names it, whatever its date", true, "carol@example.com", "Re: Proposta", "sent@x", nil, now - 1},
		{"my own follow-up", false, "me@example.com", "Re: Proposta", "sent@x", nil, now + 1},
		{"from another identity", false, "ALIAS@example.com", "Re: Proposta", "sent@x", nil, now + 1},
		{"from nobody", false, "", "Re: Proposta", "sent@x", nil, now + 1},
		{"a reply without links", true, "Bob@example.com", "RE: Proposta", "", nil, now + 1},
		{"a new message with the subject", true, "bob@example.com", "proposta", "", nil, now + 1},
		{"older", false, "bob@example.com", "RE: Proposta", "", nil, now - 1},
		{"not a recipient", false, "dave@example.com", "RE: Proposta", "", nil, now + 1},
		{"another subject", false, "bob@example.com", "Re: Outra coisa", "", nil, now + 1},
		{"a later reply in the conversation", true, "bob@example.com", "Re: Proposta", "elsewhere@x", nil, now + 1},
		{"linked elsewhere, not a reply", false, "bob@example.com", "Proposta", "elsewhere@x", nil, now + 1},
	} {
		m := model.MessageSummary{
			MessageID: model.Ptr("other@x"), Subject: c.subject, From: []model.Address{{Email: c.from}},
			Date: c.date, InReplyTo: model.Text(c.inReplyTo), References: c.references,
		}
		if got := search.Answers(&m); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	same := model.MessageSummary{MessageID: model.Ptr("<sent@x>"), From: []model.Address{{Email: "bob@example.com"}}, References: []string{"sent@x"}}
	if search.Answers(&same) || search.Answers(&model.MessageSummary{InReplyTo: model.Ptr("sent@x")}) {
		t.Error("the message itself, or one without a sender")
	}

	// Without a subject only the links count.
	r.Subject = "Re:"
	search, _ = NewSearch(&r, nil)
	unlinked := model.MessageSummary{Subject: "Re:", From: []model.Address{{Email: "bob@example.com"}}, Date: now + 1}
	if search.Subject != "" || search.Answers(&unlinked) {
		t.Errorf("%+v", search)
	}
}

func TestMessageIDs(t *testing.T) {
	for id, want := range map[string]string{"<a@x>": "a@x", " <a@x> ": "a@x", "<< a@x >>": "a@x", "a@x": "a@x", "<>": "", "": ""} {
		if got := BareID(id); got != want {
			t.Errorf("BareID(%q) = %q, want %q", id, got, want)
		}
	}
	long := string(slices.Repeat([]byte("a"), 900))
	for id, want := range map[string]bool{
		"abc.123@host": true, "a\"b@x": false, "": false, "a b@x": false, "a\\b@x": false, "a\r\nb@x": false,
		"é@x": false, "a\xff@x": false, "a\x7f@x": false, long: true, long + "a": false,
	} {
		if _, ok := NewSearch(&store.FollowUpRecord{MessageID: &id}, nil); ok != want {
			t.Errorf("%q: %v", id, ok)
		}
	}
	if _, ok := NewSearch(&store.FollowUpRecord{}, nil); ok {
		t.Error("no Message-ID")
	}
}

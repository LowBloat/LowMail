package store

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

func memory(t *testing.T) *Store {
	t.Helper()
	s, err := Memory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// must unwraps a result that cannot fail in the test.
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
		t.Errorf("got %v, want %q", err, message)
	}
}

func equal[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %+v, want %+v", what, got, want)
	}
}

func TestValues(t *testing.T) {
	s := memory(t)
	type settings struct {
		Density string `json:"density"`
		Page    int    `json:"page"`
	}
	if _, ok, err := s.Value[settings]("me", "settings"); ok || err != nil {
		t.Error("nothing yet", ok, err)
	}
	check(t, s.SetValue("me", "settings", settings{Density: "compact", Page: 5}))
	v, ok, err := s.Value[settings]("me", "settings")
	if err != nil || !ok || v != (settings{"compact", 5}) {
		t.Error(v, ok, err)
	}
	raw, ok, err := s.Value[jsontext.Value]("me", "settings")
	if err != nil || !ok || string(raw) != `{"density":"compact","page":5}` {
		t.Error(string(raw), ok, err)
	}
	if _, ok, _ := s.Value[settings]("other", "settings"); ok {
		t.Error("another owner's value")
	}
	if v, ok, err := s.Value[[]string]("me", "settings"); v != nil || ok || err != nil {
		t.Error("a value of another shape counts as none", v, ok, err)
	}
	check(t, s.SetValue("me", "null", nil))
	if _, ok, err := s.Value[settings]("me", "null"); ok || err != nil {
		t.Error("null counts as none", ok, err)
	}

	stop := errors.New("stop")
	if err := s.UpdateValue("me", "settings", func(v *settings) error { v.Page = 9; return apperr.From(stop) }); err == nil {
		t.Error("the change failed")
	}
	if v, _, _ := s.Value[settings]("me", "settings"); v.Page != 5 {
		t.Error("a change that failed was written", v)
	}
	// Invalid text from a server does not make the write fail.
	check(t, s.SetValue("me", "bad", "a\xffb"))
	if v, _, _ := s.Value[string]("me", "bad"); v != "a\uFFFDb" {
		t.Errorf("%q", v)
	}
}

func TestUpdatesAtTheSameTimeAreNotLost(t *testing.T) {
	s := must(Open(filepath.Join(t.TempDir(), "lowmail.db")))
	defer s.Close()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				if err := s.UpdateValue("me", "n", func(n *int) error { *n++; return nil }); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if n, _, _ := s.Value[int]("me", "n"); n != 80 {
		t.Error(n)
	}
}

func TestContactsAndSuggestions(t *testing.T) {
	s := memory(t)
	check(t, s.Collect("me", []model.Address{model.NewAddress("Ana", "ana@example.com"), model.NewAddress("", "bob@example.com")}))
	check(t, s.Collect("me", []model.Address{model.NewAddress("", "ana@example.com"), model.NewAddress("", " ")}))
	saved := must(s.SaveContact("me", model.Contact{
		Name: " Ana Souza", Emails: []string{" ana@example.com", ""}, Groups: []string{"Trabalho"},
	}))
	if saved.ID == "" || saved.UpdatedAt == 0 || saved.Name != "Ana Souza" || !slices.Equal(saved.Emails, []string{"ana@example.com"}) {
		t.Errorf("%+v", saved)
	}
	if all := must(s.Contacts("me", "", true, 100)); len(all) != 2 || all[0].Name != "Ana Souza" || !all[1].Collected {
		t.Errorf("collected Ana is replaced by the saved contact: %+v", all)
	}
	equal(t, "not the collected", len(must(s.Contacts("me", "", false, 100))), 1)
	equal(t, "limit", len(must(s.Contacts("me", "", true, 1))), 1)
	equal(t, "by address", len(must(s.Contacts("me", " BOB@", true, 100))), 1)
	equal(t, "wildcards are text", len(must(s.Contacts("me", "%", true, 100))), 0)
	suggested := must(s.Suggest("me", "an", 10))
	equal(t, "suggested", suggested, []model.Address{model.NewAddress("Ana Souza", "ana@example.com")})
	equal(t, "nothing typed", len(must(s.Suggest("me", " ", 10))), 0)
	equal(t, "another owner", len(must(s.Suggest("other", "an", 10))), 0)
	equal(t, "groups", must(s.ContactGroups("me")), []string{"Trabalho"})
	check(t, s.Collect("me", []model.Address{model.NewAddress("", "Carla@Mail.Example.org")}))
	equal(t, "domains", must(s.ContactDomains("me")), []string{"example.com", "mail.example.org"})
	equal(t, "domains of another owner", len(must(s.ContactDomains("other"))), 0)

	// Only the matching addresses of a contact, unless its name matches; each
	// address once, the ones used most first.
	must(s.SaveContact("me", model.Contact{Name: "Dora", Emails: []string{"dora@work.example", "d@home.example"}}))
	equal(t, "one address", must(s.Suggest("me", "home", 10)), []model.Address{model.NewAddress("Dora", "d@home.example")})
	equal(t, "both addresses", len(must(s.Suggest("me", "DORA", 10))), 2)
	equal(t, "limit of the suggestions", len(must(s.Suggest("me", "dora", 1))), 1)
	for range 3 {
		check(t, s.Collect("me", []model.Address{model.NewAddress("", "zoe@example.net")}))
	}
	check(t, s.Collect("me", []model.Address{model.NewAddress("", "abel@example.net")}))
	equal(t, "most used first", must(s.Suggest("me", "example.net", 10))[0].Email, "zoe@example.net")

	got := must(s.Contact("me", saved.ID))
	equal(t, "by id", *got, saved)
	_, err := s.Contact("me", "nope")
	wantError(t, err, apperr.NotFound, "Not found.")
	_, err = s.SaveContact("me", model.Contact{Name: " "})
	wantError(t, err, apperr.Invalid, "Enter a name or an e-mail address.")
	if _, err = s.SaveContact("me", model.Contact{Emails: []string{"nobody"}}); !apperr.Is(err, apperr.Invalid) {
		t.Error("an address that is none:", err)
	}
	saved.Name = "Ana S."
	must(s.SaveContact("me", saved))
	equal(t, "renamed", must(s.Contact("me", saved.ID)).Name, "Ana S.")
	check(t, s.DeleteContacts("me", []string{saved.ID, "nope"}))
	_, err = s.Contact("me", saved.ID)
	wantError(t, err, apperr.NotFound, "Not found.")
}

func TestUnsubscribedLists(t *testing.T) {
	s := memory(t)
	const list = "list:news.example"
	equal(t, "not yet", must(s.UnsubscribedAt("me", list)), nil)
	at := must(s.MarkUnsubscribed("me", list, model.UnsubscribeOneClick))
	equal(t, "when", must(s.UnsubscribedAt("me", list)), &at)
	equal(t, "another owner", must(s.UnsubscribedAt("other", list)), nil)
	if again := must(s.MarkUnsubscribed("me", list, model.UnsubscribeMail)); again < at {
		t.Error(again, at)
	}
	check(t, s.DeleteAccount("me"))
	equal(t, "account deleted", must(s.UnsubscribedAt("me", list)), nil)
}

func TestSavedSearches(t *testing.T) {
	s := memory(t)
	equal(t, "none yet", len(must(s.SavedSearches("me"))), 0)
	search := func(name, query string) model.SavedSearch { return model.SavedSearch{Name: name, Query: query} }
	a := must(s.SaveSearch("me", search(" Clientes ", "from:cliente is:unread")))
	if a.ID == "" || a.Name != "Clientes" {
		t.Errorf("%+v", a)
	}
	b := must(s.SaveSearch("me", search("Grandes", "larger:5M")))
	equal(t, "two", len(must(s.SavedSearches("me"))), 2)
	equal(t, "another owner", len(must(s.SavedSearches("other"))), 0)
	// Names are unique, ignoring case; renaming keeps the id and position.
	_, err := s.SaveSearch("me", search("clientes", "x"))
	wantError(t, err, apperr.Invalid, "A saved search with this name already exists.")
	renamed := a
	renamed.Name = "Clientes VIP"
	equal(t, "renamed", must(s.SaveSearch("me", renamed)), renamed)
	equal(t, "in its place", must(s.SavedSearches("me"))[0], renamed)
	for message, bad := range map[string]model.SavedSearch{
		"Give the search a name.": search("", "x"),
		"The search is empty.":    search("Vazia", "   "),
		"The name is too long.":   search(strings.Repeat("é", 101), "x"),
		"The search is too long.": search("Longa", strings.Repeat("x", 2001)),
	} {
		_, err := s.SaveSearch("me", bad)
		wantError(t, err, apperr.Invalid, message)
	}
	check(t, s.DeleteSearch("me", b.ID))
	equal(t, "deleted", must(s.SavedSearches("me")), []model.SavedSearch{renamed})
	// The settings next to them are untouched.
	check(t, s.SetValue("me", "settings", map[string]string{"density": "compact"}))
	check(t, s.DeleteSearch("me", "missing"))
	settings, _, _ := s.Value[map[string]string]("me", "settings")
	equal(t, "settings", settings["density"], "compact")
	for i := 1; i < maxSavedSearches; i++ {
		must(s.SaveSearch("me", search(fmt.Sprint("s", i), "x")))
	}
	_, err = s.SaveSearch("me", search("One more", "x"))
	wantError(t, err, apperr.Invalid, "Keep at most 100 saved searches.")
}

func TestLabels(t *testing.T) {
	s := memory(t)
	work := must(s.SaveLabel("me", model.Label{Name: "Work", Color: "ocean"}))
	home := must(s.SaveLabel("me", model.Label{Name: "Home"}))
	job := must(s.SaveLabel("me", model.Label{ID: work.ID, Name: "Job", Color: "rose"}))
	equal(t, "the keyword stays", job.Keyword, "$label_work")
	equal(t, "labels", must(s.Labels("me")), []model.Label{job, home})
	_, err := s.SaveLabel("me", model.Label{Name: "job"})
	wantError(t, err, apperr.Invalid, "A label with this name already exists.")
	equal(t, "deleted", must(s.DeleteLabel("me", work.ID)), &job)
	equal(t, "already gone", must(s.DeleteLabel("me", work.ID)), nil)
	equal(t, "left", must(s.Labels("me")), []model.Label{home})
}

func TestIdentitiesDefault(t *testing.T) {
	s := memory(t)
	list := must(s.IdentitiesOrDefault("me", "me@example.com", "Me"))
	if len(list) != 1 || !list[0].IsDefault || list[0].Name != "Me" {
		t.Fatalf("%+v", list)
	}
	equal(t, "created once", must(s.IdentitiesOrDefault("me", "me@example.com", "Me")), list)
	wantError(t, s.DeleteIdentity("me", list[0].ID), apperr.Invalid, "Keep at least one identity.")
	second := must(s.SaveIdentity("me", model.Identity{Name: "Sales", Email: " sales@example.com ", IsDefault: true}))
	equal(t, "trimmed", second.Email, "sales@example.com")
	list = must(s.Identities("me"))
	if len(list) != 2 || list[0].IsDefault || !list[1].IsDefault || list[1].ID != second.ID {
		t.Errorf("one default: %+v", list)
	}
	check(t, s.DeleteIdentity("me", "nope"))
	check(t, s.DeleteIdentity("me", second.ID))
	if list = must(s.Identities("me")); len(list) != 1 || !list[0].IsDefault {
		t.Errorf("the one left is the default: %+v", list)
	}
	if _, err := s.SaveIdentity("me", model.Identity{Email: "nobody"}); !apperr.Is(err, apperr.Invalid) {
		t.Error("an address that is none:", err)
	}
}

func record(id string, sendAt int64) *ScheduledRecord {
	return &ScheduledRecord{
		ID: id, SendAt: sendAt, State: ScheduledWaiting, SaveCopy: true,
		Draft: model.Draft{Subject: "Later", To: []model.Address{model.NewAddress("Bob", "bob@example.com")}},
	}
}

func TestScheduled(t *testing.T) {
	s := memory(t)
	if _, ok, err := s.NextScheduled("me"); ok || err != nil {
		t.Error("nothing waits", ok, err)
	}
	files := [][]byte{[]byte("one"), {}, []byte("\x00two")}
	check(t, s.AddScheduled("me", record("b", 2000), nil))
	check(t, s.AddScheduled("me", record("a", 1000), files))
	if err := s.AddScheduled("me", record("a", 1000), nil); !apperr.Is(err, apperr.Internal) {
		t.Error("the same id twice:", err)
	}
	list := must(s.Scheduled("me"))
	if len(list) != 2 || list[0].ID != "a" || list[0].Draft.Subject != "Later" || !list[0].SaveCopy || list[0].State != ScheduledWaiting {
		t.Errorf("%+v", list)
	}
	equal(t, "files", must(s.ScheduledFiles("me", "a")), files)
	at, ok, err := s.NextScheduled("me")
	if at != 1000 || !ok || err != nil {
		t.Error(at, ok, err)
	}
	equal(t, "due", must(s.DueScheduled("me", 1500)), []string{"a"})
	equal(t, "owners", must(s.OwnersWithTimers()), []string{"me"})

	// One caller gets it.
	equal(t, "not due", must(s.ClaimScheduled("me", "b", 1500)), nil)
	claimed := must(s.ClaimScheduled("me", "a", 1500))
	if claimed == nil || claimed.State != ScheduledSending {
		t.Fatalf("%+v", claimed)
	}
	equal(t, "claimed once", must(s.ClaimScheduled("me", "a", 1500)), nil)
	_, _, err = s.TakeScheduled("me", "a")
	wantError(t, err, apperr.Invalid, "The message is being sent.")
	_, err = s.Reschedule("me", "a", 9000)
	wantError(t, err, apperr.Invalid, "The message is being sent.")

	// A failure that may pass, then one that does not.
	cause := apperr.New(apperr.Network, "No connection.").WithDetail("refused")
	check(t, s.FailScheduled("me", "a", cause, model.Ptr[int64](5000)))
	a := must(s.Scheduled("me"))[0]
	if a.State != ScheduledWaiting || a.RetryAt != 5000 || a.Attempts != 1 || !reflect.DeepEqual(a.Error, cause) {
		t.Errorf("%+v", a)
	}
	equal(t, "not before the retry", must(s.ClaimScheduled("me", "a", 4999)), nil)
	must(s.ClaimScheduled("me", "a", 5000))
	check(t, s.FailScheduled("me", "a", errors.New("refused"), nil))
	if a = must(s.Scheduled("me"))[0]; a.State != ScheduledFailed || a.Attempts != 2 || a.Error == nil || a.Error.Kind != apperr.Internal {
		t.Errorf("%+v", a)
	}
	moved := must(s.Reschedule("me", "a", 7000))
	i := slices.IndexFunc(must(s.Scheduled("me")), func(r ScheduledRecord) bool { return r.ID == "a" })
	if a = must(s.Scheduled("me"))[i]; a.State != ScheduledWaiting || a.SendAt != 7000 || a.RetryAt != 0 || a.Attempts != 0 || a.Error != nil {
		t.Errorf("waits again: %+v", a)
	}
	equal(t, "returned as it waits", *moved, a)

	// A client that stopped half-way.
	must(s.ClaimScheduled("me", "a", 7000))
	interrupted := apperr.NewInternal("Interrupted.")
	equal(t, "still fresh", must(s.RecoverScheduled("me", 7000+StaleClaimMs, interrupted)), 0)
	equal(t, "stale", must(s.RecoverScheduled("me", 7001+StaleClaimMs, interrupted)), 1)

	taken, back, err := s.TakeScheduled("me", "a")
	if err != nil || taken.State != ScheduledFailed || taken.Error.Message != "Interrupted." || !reflect.DeepEqual(back, files) {
		t.Errorf("%+v, %q, %v", taken, back, err)
	}
	_, _, err = s.TakeScheduled("me", "a")
	wantError(t, err, apperr.NotFound, "The message was already sent.")
	_, err = s.Reschedule("me", "a", 1)
	wantError(t, err, apperr.NotFound, "The message was already sent.")
	equal(t, "files gone", len(must(s.ScheduledFiles("me", "a"))), 0)
	check(t, s.DeleteScheduled("me", "b"))
	equal(t, "all gone", len(must(s.Scheduled("me"))), 0)
	equal(t, "no timers", len(must(s.OwnersWithTimers())), 0)
}

func TestOnlyOneClientClaims(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lowmail.db")
	stores := []*Store{must(Open(path)), must(Open(path))}
	check(t, stores[0].AddScheduled("me", record("a", 1), nil))
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := range 10 {
		wg.Go(func() {
			r, err := stores[i%2].ClaimScheduled("me", "a", 5)
			if err != nil {
				t.Error(err)
			}
			if r != nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	equal(t, "claims", won, 1)
	for _, s := range stores {
		check(t, s.Close())
	}
}

func TestSnoozes(t *testing.T) {
	s := memory(t)
	snooze := func(id string, uid uint32, wakeAt int64) *SnoozeRecord {
		return &SnoozeRecord{ID: id, MessageID: model.Ptr(id + "@x"), Folder: "Snoozed", UID: uid, Origin: "INBOX", WakeAt: wakeAt, State: Snoozed}
	}
	check(t, s.AddSnooze("me", snooze("a", 1, 1000)))
	check(t, s.AddSnooze("me", snooze("b", 2, 500)))
	// The same message again: its earlier record goes.
	check(t, s.AddSnooze("me", snooze("c", 1, 2000)))
	equal(t, "by wake time", must(s.Snoozes("me")), []SnoozeRecord{*snooze("b", 2, 500), *snooze("c", 1, 2000)})
	equal(t, "in the folder", len(must(s.SnoozesIn("me", "Snoozed"))), 2)
	at, ok, _ := s.NextSnooze("me")
	if at != 500 || !ok {
		t.Error(at, ok)
	}
	due := must(s.ClaimDueSnoozes("me", 700))
	if len(due) != 1 || due[0].ID != "b" {
		t.Errorf("%+v", due)
	}
	equal(t, "claimed once", len(must(s.ClaimDueSnoozes("me", 700))), 0)
	check(t, s.SnoozeRetry("me", "b", 900))
	equal(t, "before the retry", len(must(s.ClaimDueSnoozes("me", 899))), 0)
	equal(t, "at the retry", len(must(s.ClaimDueSnoozes("me", 900))), 1)
	check(t, s.TidySnoozes("me", 900+StaleClaimMs, 1<<40))
	equal(t, "still claimed", must(s.SnoozesIn("me", "Snoozed"))[0].State == SnoozeWaking || must(s.SnoozesIn("me", "Snoozed"))[1].State == SnoozeWaking, true)
	check(t, s.TidySnoozes("me", 901+StaleClaimMs, 1<<40))
	equal(t, "tried again", len(must(s.ClaimDueSnoozes("me", 1000))), 1)
	check(t, s.SnoozeBack("me", "b", "INBOX", 77))
	back := must(s.SnoozesIn("me", "INBOX"))
	if len(back) != 1 || back[0].State != SnoozeBack || back[0].UID != 77 {
		t.Errorf("%+v", back)
	}
	check(t, s.TidySnoozes("me", 10_500, 10_000))
	equal(t, "kept for a while", len(must(s.SnoozesIn("me", "INBOX"))), 1)
	check(t, s.TidySnoozes("me", 10_501, 10_000))
	equal(t, "no longer marked", len(must(s.SnoozesIn("me", "INBOX"))), 0)
	check(t, s.ForgetSnoozesAt("me", "Snoozed", []uint32{1, 5}))
	equal(t, "forgotten", len(must(s.Snoozes("me"))), 0)
	check(t, s.AddSnooze("me", &SnoozeRecord{ID: "d", Folder: "Snoozed", UID: 3, Origin: "INBOX", WakeAt: 1, State: Snoozed}))
	equal(t, "without a Message-ID", must(s.Snoozes("me"))[0].MessageID, nil)
	check(t, s.DeleteSnooze("me", "d"))
	equal(t, "deleted", len(must(s.Snoozes("me"))), 0)
}

func TestFollowUps(t *testing.T) {
	s := memory(t)
	const now, hour = int64(1_000_000_000_000), int64(3600_000)
	reminder := func(id string, kind model.FollowUpKind, dueAt int64) *FollowUpRecord {
		return &FollowUpRecord{
			ID: id, Kind: kind, MessageID: model.Ptr("e@x"), Folder: "Sent", UID: 4, Subject: "Proposta",
			People: []model.Address{model.NewAddress("Bob", "bob@example.com")}, SentAt: now, DueAt: dueAt, State: FollowUpWaiting, CreatedAt: now,
		}
	}
	check(t, s.AddFollowUp("me", reminder("a", model.FollowUpRemind, now+2*hour), nil))
	check(t, s.AddFollowUp("me", reminder("b", model.FollowUpNoReply, now+hour), nil))
	check(t, s.AddFollowUp("me", reminder("c", model.FollowUpRemind, now+hour), []string{"a"}))
	equal(t, "by time", must(s.FollowUps("me")), []FollowUpRecord{
		*reminder("b", model.FollowUpNoReply, now+hour), *reminder("c", model.FollowUpRemind, now+hour),
	})
	equal(t, "by id", must(s.FollowUp("me", "b")), reminder("b", model.FollowUpNoReply, now+hour))
	equal(t, "replaced", must(s.FollowUp("me", "a")), nil)
	at, ok, _ := s.NextFollowUp("me")
	if at != now+hour || !ok {
		t.Error(at, ok)
	}
	equal(t, "owners", must(s.OwnersWithTimers()), []string{"me"})

	equal(t, "due", len(must(s.ClaimDueFollowUps("me", now+2*hour))), 2)
	equal(t, "claimed once", len(must(s.ClaimDueFollowUps("me", now+2*hour))), 0)
	// Claimed by a client that stopped: tried again later.
	equal(t, "fresh claims", must(s.RecoverFollowUps("me", now+2*hour+StaleClaimMs)), 0)
	equal(t, "stale claims", must(s.RecoverFollowUps("me", now+2*hour+StaleClaimMs+1)), 2)
	equal(t, "due again", len(must(s.ClaimDueFollowUps("me", now+3*hour))), 2)

	check(t, s.FollowUpDue("me", "c"))
	check(t, s.FollowUpRetry("me", "b", now+4*hour))
	list := must(s.FollowUps("me"))
	if list[0].ID != "c" || list[0].State != FollowUpDue || list[1].State != FollowUpWaiting {
		t.Errorf("the due ones first: %+v", list)
	}
	equal(t, "before the retry", len(must(s.ClaimDueFollowUps("me", now+4*hour-1))), 0)
	check(t, s.MoveFollowUp("me", "b", "Archive", 9))
	if b := must(s.FollowUp("me", "b")); b.Folder != "Archive" || b.UID != 9 {
		t.Errorf("%+v", b)
	}
	equal(t, "rescheduled", must(s.RescheduleFollowUp("me", "c", now+9*hour)), true)
	equal(t, "waits again", must(s.FollowUp("me", "c")).State, FollowUpWaiting)
	equal(t, "gone", must(s.RescheduleFollowUp("me", "nope", 1)), false)
	equal(t, "deleted", must(s.DeleteFollowUp("me", "c")), true)
	equal(t, "deleted twice", must(s.DeleteFollowUp("me", "c")), false)
}

func TestDAV(t *testing.T) {
	s := memory(t)
	tag := model.Ptr[string]
	home := CollectionRow{Href: "/cal/home/", Kind: DAVCalendar, Name: "Home", Color: tag("#fff"), ReadOnly: true}
	work := CollectionRow{Href: "/cal/work/", Kind: DAVCalendar, Name: "Work"}
	book := CollectionRow{Href: "/card/", Kind: DAVAddressBook, Name: "Contacts"}
	equal(t, "nothing gone", len(must(s.SetDAVCollections("me", DAVCalendar, []CollectionRow{work, home}))), 0)
	must(s.SetDAVCollections("me", DAVAddressBook, []CollectionRow{book}))
	equal(t, "listed", must(s.DAVCollections("me")), []CollectionRow{book, work, home})
	check(t, s.SetDAVMarks("me", work.Href, tag("token"), tag("ctag"), model.Ptr[int64](50)))
	check(t, s.SetDAVMarks("me", work.Href, tag("token2"), nil, nil))
	// Listed again: the marks stay, what is not listed any more goes.
	work.Name = "Job"
	equal(t, "gone", must(s.SetDAVCollections("me", DAVCalendar, []CollectionRow{work})), []string{home.Href})
	marked := work
	marked.SyncToken, marked.FullAt = tag("token2"), 50
	equal(t, "marks kept", must(s.DAVCollections("me")), []CollectionRow{book, marked})
	check(t, s.ResetDAVMarks("me", work.Href))
	equal(t, "marks reset", must(s.DAVCollections("me")), []CollectionRow{book, work})

	card := CardRow{ContactID: "1", Href: "/card/1.vcf", ETag: tag("e1"), Raw: "BEGIN:VCARD", Snapshot: "{}"}
	check(t, s.PutDAVCard("me", &card))
	card.ETag = nil
	check(t, s.PutDAVCard("me", &card))
	moved := CardRow{ContactID: "2", Href: card.Href, Raw: "x", Snapshot: "y"}
	equal(t, "card", must(s.DAVCardByHref("me", card.Href)), &card)
	check(t, s.PutDAVCard("me", &moved))
	equal(t, "one card per address", must(s.DAVCards("me")), []CardRow{moved})
	check(t, s.DeleteDAVCard("me", "2"))
	equal(t, "no card", must(s.DAVCardByHref("me", card.Href)), nil)
	check(t, s.PutDAVCard("me", &card))
	check(t, s.ClearDAVCards("me"))
	equal(t, "no cards", len(must(s.DAVCards("me"))), 0)

	event := func(name, calendar string, start, end int64) *EventRow {
		return &EventRow{Href: calendar + name, Calendar: calendar, ETag: tag(name), UID: "uid-" + name, Data: "BEGIN:VCALENDAR", StartMs: start, EndMs: end}
	}
	a, b := event("a", work.Href, 100, 200), event("b", home.Href, 50, 100)
	b.ETag = nil
	check(t, s.PutDAVEvent("me", a))
	check(t, s.PutDAVEvent("me", b))
	a.Data = "changed"
	check(t, s.PutDAVEvent("me", a))
	equal(t, "event", must(s.DAVEvent("me", a.Href)), a)
	equal(t, "no event", must(s.DAVEvent("me", "nope")), nil)
	equal(t, "by uid", must(s.DAVEventsByUID("me", "uid-b")), []EventRow{*b})
	equal(t, "by start", must(s.DAVEventsBetween("me", 0, 1000)), []EventRow{*b, *a})
	equal(t, "the ends are outside", must(s.DAVEventsBetween("me", 100, 1000)), []EventRow{*a})
	equal(t, "tags", must(s.DAVEventTags("me", home.Href)), map[string]*string{b.Href: nil})
	equal(t, "tag", must(s.DAVEventTags("me", work.Href)), map[string]*string{a.Href: tag("a")})
	check(t, s.DeleteDAVEventsOf("me", home.Href))
	check(t, s.DeleteDAVEvent("me", a.Href))
	equal(t, "no events", len(must(s.DAVEventsBetween("me", 0, 1000))), 0)
	check(t, s.PutDAVEvent("me", a))
	check(t, s.ClearDAVEvents("me"))
	equal(t, "events cleared", must(s.DAVEvent("me", a.Href)), nil)
	check(t, s.PutDAVEvent("me", a))
	check(t, s.PutDAVCard("me", &card))
	check(t, s.ClearDAV("me"))
	equal(t, "all cleared", len(must(s.DAVCollections("me")))+len(must(s.DAVCards("me")))+len(must(s.DAVEventsBetween("me", 0, 1000))), 0)
}

func TestPGPKeys(t *testing.T) {
	s := memory(t)
	secret := SecretKeyRecord{Fingerprint: "AB12", Email: "me@example.com", UserID: "Me", AddedAt: 5, Armored: "-----BEGIN secret"}
	check(t, s.SavePGPSecret("me", &secret))
	again := secret
	again.AddedAt, again.UserID = 9, "Me again"
	check(t, s.SavePGPSecret("me", &again))
	again.AddedAt = 5
	equal(t, "secrets", must(s.PGPSecrets("me")), []SecretKeyRecord{again})
	for _, text := range []string{fmt.Sprint(secret), fmt.Sprintf("%+v %#v %s", secret, &secret, []SecretKeyRecord{secret})} {
		if strings.Contains(text, "BEGIN") {
			t.Error("the key was printed:", text)
		}
	}
	equal(t, "deleted", must(s.DeletePGPSecret("me", "AB12")), true)
	equal(t, "deleted twice", must(s.DeletePGPSecret("me", "AB12")), false)

	public := PublicKeyRecord{
		Email: "Bob@Example.com", Fingerprint: "CD34", KeyIDs: []string{"11", "22"}, UserID: "Bob", Source: "wkd", PreferEncrypt: true, SeenAt: 7, Armored: "x",
	}
	check(t, s.SavePGPPublic("me", &public))
	public.Email = "bob@example.com"
	equal(t, "public", must(s.PGPPublic("me", " BOB@example.com ")), &public)
	public.KeyIDs, public.Source = nil, "import"
	check(t, s.SavePGPPublic("me", &public))
	list := must(s.PGPPublics("me"))
	if len(list) != 1 || list[0].Source != "import" || len(list[0].KeyIDs) != 0 {
		t.Errorf("%+v", list)
	}
	equal(t, "unknown", must(s.PGPPublic("me", "carol@example.com")), nil)
	equal(t, "deleted", must(s.DeletePGPPublic("me", "BOB@example.com")), true)
	equal(t, "deleted twice", must(s.DeletePGPPublic("me", "BOB@example.com")), false)
}

func TestAccounts(t *testing.T) {
	s := memory(t)
	a := model.AccountConfig{ID: "a", Email: "a@example.com", SMTPAuth: true}
	b := model.AccountConfig{ID: "b", Email: "b@example.com"}
	check(t, s.SaveAccount(&a))
	check(t, s.SaveAccount(&b))
	a.Label = "Work"
	check(t, s.SaveAccount(&a))
	equal(t, "accounts", must(s.Accounts()), []model.AccountConfig{a, b})
	check(t, s.ReorderAccounts([]string{"b", "a"}))
	equal(t, "reordered", must(s.Accounts()), []model.AccountConfig{b, a})

	// Everything of the account goes with it, and nothing of the others.
	for _, owner := range []string{"a", "b"} {
		fill(t, s, owner)
	}
	check(t, s.DeleteAccount("a"))
	equal(t, "deleted", must(s.Accounts()), []model.AccountConfig{b})
	check(t, s.do(func(c *sqlite.Conn) error {
		tables, err := c.All(sqlite.Text, "SELECT name FROM sqlite_schema WHERE type = 'table' AND sql LIKE '%owner%'")
		equal(t, "tables with an owner", len(tables), len(ownerTables))
		for _, table := range tables {
			owners, err := c.All(sqlite.Text, "SELECT DISTINCT owner FROM "+table)
			if err != nil || !slices.Equal(owners, []string{"b"}) {
				t.Errorf("%s has rows of %v, %v", table, owners, err)
			}
		}
		return err
	}))
}

// fill puts something of owner in every table.
func fill(t *testing.T, s *Store, owner string) {
	t.Helper()
	check(t, s.SetValue(owner, "settings", 1))
	must(s.IdentitiesOrDefault(owner, "me@example.com", ""))
	check(t, s.Collect(owner, []model.Address{model.NewAddress("", "bob@example.com")}))
	must(s.MarkUnsubscribed(owner, "list", model.UnsubscribeMail))
	check(t, s.AddScheduled(owner, record("x", 1), [][]byte{[]byte("file")}))
	check(t, s.AddSnooze(owner, &SnoozeRecord{ID: "x", State: Snoozed}))
	check(t, s.AddFollowUp(owner, &FollowUpRecord{ID: "x", Kind: model.FollowUpRemind, State: FollowUpWaiting}, nil))
	check(t, s.SavePGPSecret(owner, &SecretKeyRecord{Fingerprint: "x"}))
	check(t, s.SavePGPPublic(owner, &PublicKeyRecord{Email: "x"}))
	must(s.SetDAVCollections(owner, DAVCalendar, []CollectionRow{{Href: "x"}}))
	check(t, s.PutDAVCard(owner, &CardRow{ContactID: "x"}))
	check(t, s.PutDAVEvent(owner, &EventRow{Href: "x"}))
}

func TestRowsThatCannotBeReadAreSkipped(t *testing.T) {
	s := memory(t)
	fill(t, s, "me")
	check(t, s.SaveAccount(&model.AccountConfig{ID: "a"}))
	check(t, s.do(func(c *sqlite.Conn) error {
		return c.Script(`UPDATE identities SET data = 'x'; UPDATE contacts SET data = '[]'; UPDATE scheduled SET draft = '{';
			UPDATE accounts SET data = ''; UPDATE kv SET value = '{'; UPDATE followups SET people = 'x', kind = 'x', state = 'x';
			UPDATE snoozed SET state = 'x', uid = -1;`)
	}))
	equal(t, "identities", len(must(s.Identities("me"))), 0)
	equal(t, "contacts", len(must(s.Contacts("me", "", true, 10))), 0)
	equal(t, "scheduled", len(must(s.Scheduled("me"))), 0)
	equal(t, "accounts", len(must(s.Accounts())), 0)
	if _, ok, err := s.Value[int]("me", "settings"); ok || err != nil {
		t.Error(ok, err)
	}
	if f := must(s.FollowUp("me", "x")); f.Kind != model.FollowUpRemind || f.State != FollowUpWaiting || len(f.People) != 0 {
		t.Errorf("%+v", f)
	}
	if z := must(s.Snoozes("me"))[0]; z.State != Snoozed || z.UID != 0 {
		t.Errorf("%+v", z)
	}
	// The default identity is made again.
	equal(t, "identity", len(must(s.IdentitiesOrDefault("me", "me@example.com", ""))), 1)
}

func TestOpenAndClose(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "folder")
	path := filepath.Join(dir, "lowmail.db")
	s := must(Open(path))
	check(t, s.SetValue("me", "k", "v"))
	check(t, s.Close())
	_, _, err := s.Value[string]("me", "k")
	wantError(t, err, apperr.Internal, "Local database error.")
	files, _ := os.ReadDir(dir)
	equal(t, "one file once closed", len(files), 1)
	s = must(Open(path))
	v, _, _ := s.Value[string]("me", "k")
	equal(t, "kept", v, "v")
	check(t, s.Close())
	check(t, os.RemoveAll(dir))

	check(t, os.WriteFile(dir, nil, 0o600))
	_, err = Open(path)
	wantError(t, err, apperr.Internal, "Could not create the data folder.")
	damaged := filepath.Join(t.TempDir(), "x.db")
	check(t, os.WriteFile(damaged, []byte(strings.Repeat("not a database", 100)), 0o600))
	_, err = Open(damaged)
	wantError(t, err, apperr.Internal, "Local database error.")
	check(t, os.Remove(damaged))
}

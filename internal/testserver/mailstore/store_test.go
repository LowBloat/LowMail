package mailstore

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestNormalizeMailbox(t *testing.T) {
	for name, want := range map[string]string{
		"inbox": "INBOX", "Inbox/Sub": "INBOX/Sub", "Projetos/": "Projetos", "INBOXES": "INBOXES", "inbox//": "INBOX", "/": "", "a/inbox": "a/inbox",
	} {
		if got := NormalizeMailbox(name); got != want {
			t.Errorf("NormalizeMailbox(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestFlags(t *testing.T) {
	for flag, want := range map[string]string{`\seen`: `\Seen`, `\RECENT`: `\Recent`, "$Forwarded": "$Forwarded", `\Other`: `\Other`} {
		if got := CanonicalFlag(flag); got != want {
			t.Errorf("CanonicalFlag(%q) = %q", flag, got)
		}
	}
	flags, added := AddFlag(nil, `\Seen`)
	if !added {
		t.Error("the first flag")
	}
	if _, added := AddFlag(flags, `\SEEN`); added {
		t.Error("the same flag again")
	}
	flags, removed := RemoveFlag(flags, `\seen`)
	if !removed || len(flags) != 0 {
		t.Error("the flag is gone")
	}
	if _, removed := RemoveFlag(flags, `\Seen`); removed {
		t.Error("it was gone already")
	}
}

// Lists of flags are shared between copies of a message, so none may change.
func TestFlagListsDoNotChange(t *testing.T) {
	flags := make([]string, 2, 8)
	flags[0], flags[1] = `\Seen`, "$a"
	with1, _ := AddFlag(flags, "$b")
	with2, _ := AddFlag(flags, "$c")
	without, _ := RemoveFlag(flags, `\Seen`)
	if !slices.Equal(flags, []string{`\Seen`, "$a"}) || !slices.Equal(with1, []string{`\Seen`, "$a", "$b"}) ||
		!slices.Equal(with2, []string{`\Seen`, "$a", "$c"}) || !slices.Equal(without, []string{"$a"}) {
		t.Errorf("%q %q %q %q", flags, with1, with2, without)
	}
}

func TestCreateMailbox(t *testing.T) {
	store := New([]User{{"A@x", "p"}})
	state := store.Lock()
	defer store.Unlock()
	if err := state.CreateMailbox("a@x", "A/B/C", Archive); err != nil {
		t.Fatal(err)
	}
	a, b, c := state.Mailbox("a@x", "A"), state.Mailbox("a@X", "A/B"), state.Mailbox("a@x", "A/B/C")
	if a == nil || b == nil || c == nil {
		t.Fatal("the mailbox and those above it")
	}
	if a.SpecialUse != "" || c.SpecialUse != Archive || c.Name != "A/B/C" || !a.Subscribed {
		t.Errorf("%+v %+v", a, c)
	}
	if a.UIDValidity >= b.UIDValidity || b.UIDValidity >= c.UIDValidity {
		t.Error("every mailbox has its own UIDVALIDITY")
	}
	if account := state.Account("a@x"); !account.HasChildren("A") || account.HasChildren("A/B/C") || account.HasChildren("Archiv") {
		t.Error("HasChildren")
	}
	for _, tt := range []struct {
		user, name string
		want       error
	}{
		{"a@x", "A/B", ErrExists}, {"a@x", "A//B", ErrInvalid}, {"a@x", "", ErrInvalid}, {"b@x", "A", ErrMissing},
	} {
		if err := state.CreateMailbox(tt.user, tt.name, ""); !errors.Is(err, tt.want) {
			t.Errorf("%s %q: %v", tt.user, tt.name, err)
		}
	}
	for name, use := range map[string]SpecialUse{"INBOX": "", "Sent": `\Sent`, "Drafts": `\Drafts`, "Trash": `\Trash`, "Junk": `\Junk`, "Archive": `\Archive`} {
		if m := state.Mailbox("a@x", name); m == nil || m.SpecialUse != use {
			t.Errorf("%s: %+v", name, m)
		}
	}
}

func uids(m *Mailbox) []uint32 {
	var out []uint32
	for _, msg := range m.Messages {
		out = append(out, msg.UID)
	}
	return out
}

func TestMailbox(t *testing.T) {
	store := New([]User{{"a@x", "p"}})
	state := store.Lock()
	defer store.Unlock()
	inbox := state.Mailbox("a@x", "INBOX")
	data := NewMessageData([]byte("Subject: x\r\n\r\n12345\r\n"))
	now := time.Now()
	inbox.Append(data, []string{`\seen`, `\Recent`, "$Junk", "$junk"}, now)
	inbox.Append(data, nil, now)
	if uid := inbox.Append(data, nil, now); uid != 3 || inbox.UIDNext != 4 {
		t.Errorf("UID %d, next %d", uid, inbox.UIDNext)
	}
	first, ok := inbox.Find(1)
	if !ok || !slices.Equal(first.Flags, []string{`\Seen`, "$Junk"}) || !first.Recent || first.ModSeq != 2 {
		t.Errorf("%+v", first)
	}
	if inbox.Unseen() != 2 || inbox.Recent() != 3 || inbox.Size() != 3*len(data.Raw) || state.Usage("A@x") != inbox.Size() || state.Usage("b@x") != 0 {
		t.Errorf("unseen %d, recent %d, size %d", inbox.Unseen(), inbox.Recent(), inbox.Size())
	}

	// A copy is a snapshot.
	i, _ := inbox.Position(1)
	inbox.Messages[i].Flags, _ = AddFlag(inbox.Messages[i].Flags, `\Flagged`)
	inbox.Touch(i)
	if first.HasFlag(`\Flagged`) || !inbox.Messages[i].HasFlag(`\flagged`) || inbox.Messages[i].ModSeq != 5 || inbox.HighestModSeq != 5 {
		t.Errorf("%+v, %+v", first, inbox.Messages[i])
	}

	before := inbox.Messages
	if inbox.RemoveWhere(func(Message) bool { return false }) || inbox.HighestModSeq != 5 {
		t.Error("nothing to remove is no change")
	}
	if !inbox.RemoveWhere(func(m Message) bool { return m.UID != 2 }) {
		t.Error("two messages go")
	}
	if !slices.Equal(uids(inbox), []uint32{2}) || !slices.Equal(inbox.Expunged, []Expunged{{1, 6}, {3, 6}}) {
		t.Errorf("%v, %v", uids(inbox), inbox.Expunged)
	}
	if before[0].UID != 1 || before[2].UID != 3 {
		t.Error("the messages from before are still there for who has them")
	}
	if _, ok := inbox.Find(1); ok {
		t.Error("message 1 is gone")
	}
	inbox.Append(data, nil, now)
	inbox.Renumber(77)
	if inbox.UIDValidity != 77 || !slices.Equal(uids(inbox), []uint32{1, 2}) || inbox.UIDNext != 3 || inbox.Expunged != nil {
		t.Errorf("%+v", inbox)
	}
}

func TestAuthenticate(t *testing.T) {
	store := New([]User{{"Alice@x", "secret"}, {"bob@x", ""}})
	if login, ok := store.Authenticate("ALICE@x", "secret"); !ok || login != "alice@x" {
		t.Errorf("got %q, %t", login, ok)
	}
	if _, ok := store.Authenticate("alice@x", "Secret"); ok {
		t.Error("a wrong password")
	}
	if _, ok := store.Authenticate("nobody@x", ""); ok {
		t.Error("no account")
	}

	state := store.Lock()
	later := time.Now().Add(time.Hour)
	state.Bearers["good"] = Bearer{"alice@x", later, true}
	state.Bearers["other"] = Bearer{"nobody@x", later, true}
	state.Bearers["old"] = Bearer{"alice@x", time.Now(), true}
	state.Bearers["no mail"] = Bearer{"alice@x", later, false}
	store.Unlock()
	if login, refusal := store.AuthenticateBearer("Alice@X", "good"); login != "alice@x" || refusal != "" {
		t.Errorf("got %q, %q", login, refusal)
	}
	for _, tt := range []struct {
		user, token string
		want        BearerRefusal
	}{
		{"bob@x", "good", InvalidToken}, {"alice@x", "unknown", InvalidToken}, {"nobody@x", "other", InvalidToken},
		{"alice@x", "old", InvalidToken}, {"alice@x", "no mail", InsufficientScope},
	} {
		if login, refusal := store.AuthenticateBearer(tt.user, tt.token); login != "" || refusal != tt.want {
			t.Errorf("%s %s: got %q, %q", tt.user, tt.token, login, refusal)
		}
	}
	if got := InvalidToken.Challenge(); got != `{"status":"invalid_token","schemes":"bearer","scope":"mail"}` {
		t.Error(got)
	}
}

func TestChanges(t *testing.T) {
	store := New(nil)
	a, b := store.Changed(), store.Changed()
	select {
	case <-a:
		t.Fatal("nothing has changed")
	default:
	}
	store.Lock()
	store.Notify() // with the lock, too
	store.Unlock()
	<-a
	<-b
	select {
	case <-store.Changed():
		t.Error("a new channel waits for the next change")
	default:
	}
}

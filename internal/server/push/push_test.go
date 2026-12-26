package push

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/events"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/server/push/pushtest"
	"github.com/LowBloat/LowMail/internal/store"
)

func summary(uid uint32, name, subject string) model.MessageSummary {
	return model.MessageSummary{UID: uid, Folder: "INBOX", Subject: subject, From: []model.Address{{Name: &name, Email: "ana@example.com"}}, Size: 1}
}

func TestPreviewDecidesWhatLeaves(t *testing.T) {
	one, two := summary(7, "Ana", "Relatório"), summary(9, "", "")
	words := Strings{One: "Nova mensagem", Many: "{n} novas mensagens", NoSubject: "(sem assunto)"}
	for _, c := range []struct {
		name    string
		fresh   []model.MessageSummary
		preview bool
		title   string
		body    string
		uid     uint32
	}{
		{"one", []model.MessageSummary{one}, true, "Ana", "Relatório", 7},
		{"one, no preview", []model.MessageSummary{one}, false, "Nova mensagem", "", 7},
		{"two, no preview: opens the newest", []model.MessageSummary{one, two}, false, "2 novas mensagens", "", 9},
		{"two", []model.MessageSummary{one, two}, true, "2 novas mensagens", "Ana: Relatório\nana@example.com:", 9},
		{"no name, no subject", []model.MessageSummary{two}, true, "ana@example.com", "(sem assunto)", 9},
		{"no sender", []model.MessageSummary{{UID: 3, Subject: "x"}}, true, "Nova mensagem", "x", 3},
	} {
		n := mailNotification("a@x", "INBOX", c.fresh, c.preview, words)
		if n.Title != c.title || n.Body != c.body || *n.UID != c.uid || n.Tag != "lowmail-new" || n.Count != len(c.fresh) {
			t.Errorf("%s: %+v (uid %d)", c.name, n, *n.UID)
		}
	}
	b, err := json.Marshal(mailNotification("a@x", "INBOX", []model.MessageSummary{one}, false, words))
	if want := `{"title":"Nova mensagem","body":"","tag":"lowmail-new","account":"a@x","folder":"INBOX","uid":7,"count":1}`; err != nil || string(b) != want {
		t.Errorf("%s, %v", b, err)
	}
}

func TestLongSubjectsKeepThePayloadSmall(t *testing.T) {
	long := summary(1, strings.Repeat("N", 5000), strings.Repeat("S", 5000))
	for _, n := range []int{1, 5} {
		for _, preview := range []bool{true, false} {
			fresh := make([]model.MessageSummary, n)
			for i := range fresh {
				fresh[i] = long
			}
			b, err := json.Marshal(mailNotification("a@x", "INBOX", fresh, preview, defaultStrings()))
			if err != nil || len(b) >= maxPlaintext {
				t.Errorf("%d messages: %d bytes, %v", n, len(b), err)
			}
		}
	}
}

func TestFollowUpReminders(t *testing.T) {
	// Subscriptions from before reminders existed get the default title.
	var old Strings
	if err := json.Unmarshal([]byte(`{"one":"Nova","many":"{n} novas","noSubject":"-"}`), &old); err != nil || old.FollowUp != "Follow up" || old.One != "Nova" {
		t.Fatalf("%+v, %v", old, err)
	}
	words := defaultStrings()
	words.FollowUp = "Acompanhar"
	due := model.EventFollowUpDue{ID: "f1", Subject: "Proposta", Folder: "Sent", UID: 4}
	encode := func(n notification) string {
		b, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got, want := encode(followUpNotification("a@x", due, true, words)),
		`{"title":"Acompanhar","body":"Proposta","tag":"lowmail-followup-f1","followUp":"f1","account":"a@x","folder":"Sent","uid":4,"count":1}`; got != want {
		t.Error(got)
	}
	if got := encode(followUpNotification("a@x", due, false, words)); strings.Contains(got, "Proposta") {
		t.Errorf("the subject without preview: %s", got)
	}
	due.UID, due.Subject = 0, " "
	if got := encode(followUpNotification("a@x", due, true, words)); !strings.Contains(got, `"uid":null`) || !strings.Contains(got, "(no subject)") {
		t.Error(got)
	}
}

func TestSubscriptionJSON(t *testing.T) {
	var s Subscription
	// What a browser's toJSON() has besides is ignored.
	err := json.Unmarshal([]byte(`{"endpoint":"https://p/1","expirationTime":null,"keys":{"p256dh":"a","auth":"b"},"replaces":null}`), &s)
	if err != nil || s != (Subscription{Endpoint: "https://p/1", P256DH: "a", Auth: "b"}) {
		t.Errorf("%+v, %v", s, err)
	}
	for _, bad := range []string{
		`{}`, `{"endpoint":"x"}`, `{"endpoint":"x","keys":{"auth":"b"}}`, `{"endpoint":"x","keys":{"p256dh":"b"}}`, `{"endpoint":1}`, `[]`,
		`{"endpoint":"x","keys":{"p256dh":"a","auth":"b"},"strings":{"one":"a","many":"b"}}`,
	} {
		if err := json.Unmarshal([]byte(bad), &s); err == nil {
			t.Errorf("took %s", bad)
		}
	}
}

func open(t *testing.T, guard netx.Guard) *Sender {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "lowmail.db"), "mailto:postmaster@example.com", guard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func subscription(endpoint string) Subscription {
	b := pushtest.NewBrowser()
	return Subscription{Endpoint: endpoint, P256DH: b.P256DH(), Auth: b.AuthKey()}
}

func subscribe(t *testing.T, s *Sender, owner string, sub Subscription) {
	t.Helper()
	if err := s.Subscribe(owner, sub); err != nil {
		t.Fatal(err)
	}
}

func subscribed(t *testing.T, s *Sender, owner, endpoint string) bool {
	t.Helper()
	ok, err := s.Subscribed(owner, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestKeyIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lowmail.db")
	var keys []string
	for range 2 {
		s, err := Open(path, "", netx.Strict)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, s.PublicKey())
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if keys[0] != keys[1] {
		t.Errorf("keys %v", keys)
	}
}

// The store has the file open too.
func TestNextToTheStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lowmail.db")
	data, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	s, err := Open(path, "", netx.Strict)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	subscribe(t, s, "alice@x", subscription("https://push.example.net/a"))
	if err := data.SetValue("alice@x", "settings", map[string]bool{"pushPreview": false}); err != nil {
		t.Fatal(err)
	}
	if s.Count("alice@x") != 1 {
		t.Error("the subscription is not there")
	}
}

func TestSubscriptionsMoveAndAreCapped(t *testing.T) {
	s := open(t, netx.Strict)
	const a = "https://push.example.net/a"
	subscribe(t, s, "alice@x", subscription(a))
	if !subscribed(t, s, "alice@x", a) {
		t.Error("not subscribed")
	}
	// Bob signs in on the same browser and turns notifications on.
	subscribe(t, s, "bob@x", subscription(a))
	if subscribed(t, s, "alice@x", a) || !subscribed(t, s, "bob@x", a) || s.Count("alice@x") != 0 {
		t.Error("the browser is not Bob's")
	}
	for i := range maxPerUser + 3 {
		subscribe(t, s, "carol@x", subscription(fmt.Sprintf("https://push.example.net/c%d", i)))
	}
	if n := s.Count("carol@x"); n != maxPerUser {
		t.Errorf("%d browsers", n)
	}
	if !subscribed(t, s, "carol@x", fmt.Sprintf("https://push.example.net/c%d", maxPerUser+2)) || subscribed(t, s, "carol@x", "https://push.example.net/c0") {
		t.Error("the newest ones should stay")
	}
	if err := s.Unsubscribe(a); err != nil || s.Count("bob@x") != 0 {
		t.Errorf("%v, %d left", err, s.Count("bob@x"))
	}
	if err := s.Unsubscribe("unknown"); err != nil {
		t.Error(err)
	}
}

func TestRenewedSubscriptionKeepsItsWords(t *testing.T) {
	s := open(t, netx.Strict)
	first := subscription("https://push.example.net/old")
	first.Strings = &Strings{One: strings.Repeat("N", 200), Many: "{n} novas", NoSubject: "-", FollowUp: "Acompanhar"}
	subscribe(t, s, "alice@x", first)

	// Someone else's subscription is neither replaced nor read.
	stranger := subscription("https://push.example.net/stranger")
	stranger.Replaces = first.Endpoint
	subscribe(t, s, "bob@x", stranger)
	if got := s.browsers("bob@x"); len(got) != 1 || got[0].strings != defaultStrings() || !subscribed(t, s, "alice@x", first.Endpoint) {
		t.Errorf("%+v", got)
	}

	renewed := subscription("https://push.example.net/new")
	renewed.Replaces = first.Endpoint
	subscribe(t, s, "alice@x", renewed)
	if subscribed(t, s, "alice@x", first.Endpoint) {
		t.Error("the old one stayed")
	}
	got := s.browsers("alice@x")
	if len(got) != 1 || got[0].strings.Many != "{n} novas" || got[0].strings.FollowUp != "Acompanhar" || got[0].strings.One != strings.Repeat("N", 119)+"…" {
		t.Errorf("%+v", got)
	}
}

func TestBadSubscriptions(t *testing.T) {
	s := open(t, netx.Strict)
	for _, endpoint := range []string{
		"http://push.example.net/a", "https://127.0.0.1/a", "https://[::1]/a", "https://2130706433/a", "https://10.0.0.8/x", "https://u:p@push.example.net/",
		"https://push.example.net:22/a", "https://push.example.net/a#b", "nonsense", "", "https://push.example.net/" + strings.Repeat("a", 2048),
	} {
		if err := s.Subscribe("alice@x", subscription(endpoint)); !apperr.Is(err, apperr.Invalid) || err.Error() != "This browser's push address is not valid." {
			t.Errorf("%q: %v", endpoint, err)
		}
	}
	// The usual port, spelled out, and padded keys are fine.
	good := subscription("https://push.example.net:443/a")
	good.Auth = " " + good.Auth + "== "
	good.P256DH += "="
	subscribe(t, s, "bob@x", good)

	for _, spoil := range []func(*Subscription){
		func(s *Subscription) { s.Auth = b64.EncodeToString(make([]byte, 8)) },
		func(s *Subscription) { s.Auth = "%%%" },
		func(s *Subscription) { s.P256DH = b64.EncodeToString(bytes.Repeat([]byte{4}, 65)) },
		func(s *Subscription) { s.P256DH = "" },
	} {
		bad := subscription("https://push.example.net/a")
		spoil(&bad)
		if err := s.Subscribe("alice@x", bad); !apperr.Is(err, apperr.Invalid) || err.Error() != "This browser's push keys are not valid." {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if s.Count("alice@x") != 0 {
		t.Error("a bad subscription was kept")
	}
}

func TestAMessageIsPushedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Sender{recent: map[string][]pushed{}}
		a, b := summary(1, "Ana", "Oi"), summary(2, "Bia", "Olá")
		unseen := func(owner, folder string, latest ...model.MessageSummary) string {
			var uids []uint32
			for _, m := range s.unseen(owner, folder, latest) {
				uids = append(uids, m.UID)
			}
			return fmt.Sprint(uids)
		}
		for _, c := range []struct{ got, want string }{
			{unseen("alice@x", "INBOX", a), "[1]"},
			// A second session of the same user reports the same message, and
			// one more.
			{unseen("alice@x", "INBOX", a, b), "[2]"},
			{unseen("alice@x", "INBOX", a, b), "[]"},
			{unseen("alice@x", "Other", a), "[1]"},
			{unseen("bob@x", "INBOX", a), "[1]"},
		} {
			if c.got != c.want {
				t.Errorf("%s, not %s", c.got, c.want)
			}
		}
		time.Sleep(dedupeFor)
		if got := unseen("alice@x", "INBOX", a); got != "[1]" {
			t.Errorf("after a while: %s", got)
		}
		if len(s.recent) != 1 {
			t.Errorf("old entries stay: %v", s.recent)
		}
	})
}

// session is a signed-in client that says what it is told to.
type session struct {
	owner    string
	data     *store.Store
	bus      *events.Bus[model.MailEvent]
	watching atomic.Bool
}

func newSession(t *testing.T, owner string) *session {
	data, err := store.Memory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.Close() })
	return &session{owner: owner, data: data, bus: events.NewBus[model.MailEvent](16)}
}

func (c *session) Owner() string                               { return c.owner }
func (c *session) Store() *store.Store                         { return c.data }
func (c *session) Subscribe() (<-chan model.MailEvent, func()) { return c.bus.Subscribe() }
func (c *session) StartWatching()                              { c.watching.Store(true) }

type delivery struct {
	header http.Header
	path   string
	body   []byte
}

// pushService is a push service on this machine that hands over what it
// receives.
func pushService(t *testing.T, status int) (string, <-chan delivery) {
	received := make(chan delivery, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(status)
		received <- delivery{r.Header, r.URL.EscapedPath(), body}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, received
}

func wait[T any](t *testing.T, ch <-chan T, what string) (v T) {
	t.Helper()
	select {
	case v = <-ch:
	case <-time.After(20 * time.Second):
		t.Fatalf("no %s", what)
	}
	return v
}

func TestFollowPushesEncrypted(t *testing.T) {
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))

	s := open(t, netx.LocalTest)
	service, received := pushService(t, http.StatusCreated)
	alice := newSession(t, "alice@x")
	browser := pushtest.NewBrowser()
	subscribe(t, s, "alice@x", Subscription{
		Endpoint: service + "/push/alice%2Fphone", P256DH: browser.P256DH(), Auth: browser.AuthKey(),
		Strings: &Strings{One: "Nova mensagem", Many: "{n} mensagens novas", NoSubject: "(sem assunto)", FollowUp: "Acompanhar"},
	})
	s.Follow(alice)
	if !alice.watching.Load() {
		t.Error("the inbox of a user with subscriptions is watched from sign-in")
	}
	read := func(d delivery) (n notification) {
		t.Helper()
		plain, err := browser.Decrypt(d.body)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(plain, &n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	event := model.EventNewMail{Folder: "INBOX", Unread: 1, Latest: []model.MessageSummary{summary(5, "Carol", "Proposta")}}
	alice.bus.Emit(event)
	d := wait(t, received, "push")
	if d.path != "/push/alice%2Fphone" {
		t.Errorf("path %s", d.path)
	}
	for name, want := range map[string]string{
		"Content-Encoding": "aes128gcm", "Content-Type": "application/octet-stream", "Topic": "newmail", "TTL": "43200", "Urgency": "normal",
		"User-Agent": netx.UserAgent,
	} {
		if got := d.header.Get(name); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}
	// The JWT is for this push service's origin.
	authorization := d.header.Get("Authorization")
	token, key, _ := strings.Cut(strings.TrimPrefix(authorization, "vapid t="), ", k=")
	var claims struct {
		Aud, Sub string
		Exp      int64
	}
	if err := json.Unmarshal(decode(t, strings.Split(token, ".")[1]), &claims, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}
	if key != s.PublicKey() || claims.Aud != service || claims.Sub != "mailto:postmaster@example.com" || claims.Exp <= time.Now().Unix() {
		t.Errorf("%s: %+v", authorization, claims)
	}
	if bytes.Contains(d.body, []byte("Proposta")) {
		t.Error("the body is not encrypted")
	}
	if n := read(d); n.Title != "Carol" || n.Body != "Proposta" || n.Folder != "INBOX" || n.Account != "alice@x" || *n.UID != 5 {
		t.Errorf("%+v", n)
	}

	// With previews off, only "New message" leaves the server. The message
	// already pushed is not pushed again.
	if err := alice.data.SetValue("alice@x", "settings", map[string]any{"pushPreview": false, "theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	event.Latest = append(event.Latest, summary(6, "Dora", "Segredo"))
	alice.bus.Emit(event)
	if n := read(wait(t, received, "second push")); n.Title != "Nova mensagem" || n.Body != "" || n.Count != 1 || *n.UID != 6 {
		t.Errorf("%+v", n)
	}
	alice.bus.Emit(model.EventFollowUpDue{ID: "f1", Subject: "Contrato", Folder: "Sent", UID: 4})
	if n := read(wait(t, received, "reminder")); n.Title != "Acompanhar" || n.Body != "" || n.FollowUp != "f1" {
		t.Errorf("%+v", n)
	}

	// The end of the session ends the pushes.
	alice.bus.Close()
	s.followers.Wait()
	for _, secret := range []string{"/push/", token, browser.AuthKey(), "Proposta"} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("%q is in the log: %s", secret, log.String())
		}
	}
}

func TestEndedSubscriptionsAreForgotten(t *testing.T) {
	s := open(t, netx.LocalTest)
	gone, goneReceived := pushService(t, http.StatusGone)
	busy, busyReceived := pushService(t, http.StatusTooManyRequests)
	subscribe(t, s, "alice@x", subscription(gone+"/push/old"))
	subscribe(t, s, "alice@x", subscription(busy+"/push/new"))
	alice := newSession(t, "alice@x")
	s.Follow(alice)
	alice.bus.Emit(model.EventNewMail{Folder: "INBOX", Latest: []model.MessageSummary{summary(1, "Carol", "Oi")}})
	wait(t, goneReceived, "push")
	wait(t, busyReceived, "push")
	alice.bus.Close()
	s.followers.Wait()
	if subscribed(t, s, "alice@x", gone+"/push/old") || !subscribed(t, s, "alice@x", busy+"/push/new") {
		t.Errorf("%d subscriptions left", s.Count("alice@x"))
	}
}

// A folder with a very long name must not cost the user the subscription.
func TestTooLongForAPush(t *testing.T) {
	s := open(t, netx.LocalTest)
	service, received := pushService(t, http.StatusCreated)
	subscribe(t, s, "alice@x", subscription(service+"/push/1"))
	s.newMail(newSession(t, "alice@x").data, "alice@x",
		model.EventNewMail{Folder: strings.Repeat("a", maxPlaintext), Latest: []model.MessageSummary{summary(1, "Carol", "Oi")}})
	if s.Count("alice@x") != 1 || len(received) != 0 {
		t.Errorf("%d subscriptions, %d pushes", s.Count("alice@x"), len(received))
	}
}

func TestCloseEndsWhatIsOnItsWay(t *testing.T) {
	s := open(t, netx.LocalTest)
	reached, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(reached)
		<-release
	}))
	defer srv.Close()
	defer close(release)
	subscribe(t, s, "alice@x", subscription(srv.URL+"/push/slow"))
	alice := newSession(t, "alice@x")
	s.Follow(alice)
	alice.bus.Emit(model.EventNewMail{Folder: "INBOX", Latest: []model.MessageSummary{summary(1, "Carol", "Oi")}})
	wait(t, reached, "push")
	started := time.Now()
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("closing took %v", took)
	}
	if n := alice.bus.Subscribers(); n != 0 {
		t.Errorf("%d followers left", n)
	}
	// Following after that does nothing.
	s.Follow(alice)
	if n := alice.bus.Subscribers(); n != 0 {
		t.Errorf("%d followers left", n)
	}
}

package desktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/secrets"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/store"
)

func TestSaveAccount(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount(" ana@example.com ")
	account, err := a.account(id)
	if err != nil || account.Email != "ana@example.com" || account.Username != "ana@example.com" {
		t.Fatalf("saved %+v, %v", account, err)
	}
	if password, _ := a.keyring.Get(secrets.PasswordID(id)); password != "secret" {
		t.Errorf("password %q", password)
	}
	if identities, err := a.store.Identities(id); err != nil || len(identities) != 1 || identities[0].Name != "Ana" {
		t.Errorf("identities %+v, %v", identities, err)
	}
	if _, err := a.call("account_save", `{"account":{"email":"ana"}}`); err == nil || err.Kind != apperr.Invalid {
		t.Errorf("a bad address: %v", err)
	}

	// Saving again signs in again on the next use.
	a.mustCall("account_connect", `{"id":"`+id+`"}`)
	a.mustCall("account_save", `{"account":{"id":"`+id+`","email":"ana@example.com","username":"ana","name":"Other"}}`)
	if _, closed, _, _ := a.signedIn()[0].state(); !closed {
		t.Error("the client with the old settings is still open")
	}
	if account, _ := a.account(id); account.Username != "ana" {
		t.Errorf("username %q", account.Username)
	}
	if identities, _ := a.store.Identities(id); identities[0].Name != "Ana" {
		t.Errorf("the identity was renamed: %+v", identities)
	}
	if !strings.Contains(a.mustCall("accounts_list", ""), `"username":"ana"`) {
		t.Error("not in the list")
	}

	a.mustCall("account_delete", `{"id":"`+id+`"}`)
	if got := a.mustCall("accounts_list", ""); got != "[]" {
		t.Errorf("after deleting: %s", got)
	}
	if a.keyring.Has(secrets.PasswordID(id)) {
		t.Error("the password is still there")
	}
}

func TestClientSignsInOnce(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	var calls sync.WaitGroup
	for range 20 {
		calls.Go(func() { a.mustCall("rpc", `{"accountId":"`+id+`","method":"list"}`) })
	}
	calls.Wait()
	signedIn := a.signedIn()
	if len(signedIn) != 1 {
		t.Fatalf("signed in %d times", len(signedIn))
	}
	o := signedIn[0].options
	if o.Owner != id || o.PoolSize != 3 || o.Cache == nil || !o.Cache.DefaultOn || !o.Cache.OfflineStart || o.Cache.WipeOnClose {
		t.Errorf("options %+v, cache %+v", o, o.Cache)
	}

	// A typed password signs in again, is remembered, and says nothing about
	// opening without a connection.
	a.mustCall("account_connect", `{"id":"`+id+`","password":"new"}`)
	signedIn = a.signedIn()
	if len(signedIn) != 2 || signedIn[1].options.Cache.OfflineStart {
		t.Fatalf("clients %d", len(signedIn))
	}
	if password, _ := a.keyring.Get(secrets.PasswordID(id)); password != "new" {
		t.Errorf("password %q", password)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, closed, _, _ := signedIn[0].state(); closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the replaced client was not closed")
		}
	}
}

func TestClientErrors(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	a.keyring.Forget(secrets.PasswordID(id))
	for args, want := range map[string]apperr.Error{
		`{"method":"x"}`:                          {Kind: apperr.Invalid, Message: "No account selected."},
		`{"accountId":null,"method":"x"}`:         {Kind: apperr.Invalid, Message: "No account selected."},
		`{"accountId":"nobody","method":"x"}`:     {Kind: apperr.NotFound, Message: "Account not found."},
		`{"accountId":"` + id + `","method":"x"}`: {Kind: apperr.Auth, Message: "password-required"},
	} {
		if _, err := a.call("rpc", args); err == nil || *err != want {
			t.Errorf("%s: %+v", args, err)
		}
	}
	if got := a.mustCall("account_has_password", `{"id":"`+id+`"}`); got != "false" {
		t.Errorf("has password: %s", got)
	}
	if _, err := a.call("account_test", `{"account":{"email":"a@b.example"}}`); err == nil || err.Message != "Enter the password." {
		t.Errorf("test without a password: %+v", err)
	}
	a.App.testAccount = func(context.Context, model.AccountConfig, oauth.Credentials) error { return errors.New("refused") }
	if _, err := a.call("account_test", `{"account":{"email":"a@b.example"},"password":"x"}`); err == nil || err.Detail != "refused" {
		t.Errorf("a failed test: %+v", err)
	}
}

// A change while the account signs in: the client with the old settings must
// not stay.
func TestAccountChangedWhileSigningIn(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	signIn := a.App.signIn
	var changed sync.Once
	a.App.signIn = func(ctx context.Context, o service.Options) (client, error) {
		c, err := signIn(ctx, o)
		changed.Do(func() {
			a.mustCall("account_save", `{"account":{"id":"`+id+`","email":"new@example.com"}}`)
		})
		return c, err
	}
	if got := a.mustCall("account_connect", `{"id":"`+id+`"}`); !strings.Contains(got, "new@example.com") {
		t.Errorf("connected as %s", got)
	}
	if n := len(a.signedIn()); n != 2 {
		t.Errorf("signed in %d times", n)
	}
}

func TestWaitingForASignInEndsWithTheCall(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	release, started := make(chan struct{}), make(chan struct{})
	a.App.signIn = func(context.Context, service.Options) (client, error) {
		close(started)
		<-release
		return nil, errors.New("offline")
	}
	first := make(chan struct{})
	go func() {
		defer close(first)
		a.App.client(context.Background(), id, "")
	}()
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.App.client(ctx, id, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
	close(release)
	<-first
}

func TestWatch(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	for range 2 {
		a.mustCall("watch", `{"accountId":"`+id+`"}`)
	}
	c := a.signedIn()[0]
	if _, _, watching, _ := c.state(); watching != 1 {
		t.Fatalf("watching %d times", watching)
	}
	c.events <- testEvent{Type: "newMail", Text: "<b>"}
	if got, want := <-a.native.events, `mail-event {"accountId":"`+id+`","event":{"type":"newMail","text":"<b>"}}`; got != want {
		t.Errorf("event %s", got)
	}
	// The account signs in again: the new client is watched when the page asks.
	a.mustCall("account_connect", `{"id":"`+id+`","password":"new"}`)
	a.mustCall("watch", `{"accountId":"`+id+`"}`)
	if _, _, watching, _ := a.signedIn()[1].state(); watching != 1 {
		t.Errorf("the new client: watching %d times", watching)
	}
}

type testEvent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (testEvent) EventType() string { return "newMail" }

func TestOutboxes(t *testing.T) {
	a := newTestApp(t)
	first, second := a.addAccount("ana@example.com"), a.addAccount("bia@example.com")
	a.mustCall("account_connect", `{"id":"`+first+`"}`)
	a.mustCall("outbox_close", "")
	if open, _, _, flushes := a.signedIn()[0].state(); open || flushes != 1 {
		t.Errorf("after closing: open %v, flushed %d times", open, flushes)
	}
	// An account that signs in meanwhile holds nothing either.
	a.mustCall("account_connect", `{"id":"`+second+`"}`)
	if open, _, _, _ := a.signedIn()[1].state(); open {
		t.Error("the outbox of the new client is open")
	}
	a.mustCall("outbox_open", "")
	for i, c := range a.signedIn() {
		if open, _, _, _ := c.state(); !open {
			t.Errorf("outbox %d is closed", i)
		}
	}
}

func TestQuitFlushesOnce(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	a.mustCall("account_connect", `{"id":"`+id+`"}`)
	c := a.signedIn()[0]
	release := make(chan struct{})
	c.flush = func(context.Context) { <-release }
	var quits sync.WaitGroup
	for range 5 {
		quits.Go(a.Quit)
	}
	for !slices.Contains(a.native.recorded(), "hide") {
		time.Sleep(time.Millisecond)
	}
	if a.mayQuit() {
		t.Error("the app may quit with messages to send")
	}
	if slices.Contains(a.native.recorded(), "quit") {
		t.Error("quit with messages to send")
	}
	close(release)
	quits.Wait()
	if _, _, _, flushes := c.state(); flushes != 1 {
		t.Errorf("flushed %d times", flushes)
	}
	if !a.mayQuit() {
		t.Error("the app may not quit")
	}
	if !slices.Contains(a.native.recorded(), "quit") {
		t.Error("did not quit")
	}
	// Nothing opens the outboxes or the window again.
	a.mustCall("outbox_open", "")
	if open, _, _, _ := c.state(); open {
		t.Error("the outbox opened again")
	}
	shows := func() (n int) {
		for _, call := range a.native.recorded() {
			if call == "show" {
				n++
			}
		}
		return n
	}
	a.showFirst()
	a.show()
	if shows() != 0 {
		t.Error("the window came back")
	}
}

func TestQuitDoesNotWaitForever(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	a.mustCall("account_connect", `{"id":"`+id+`"}`)
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		a.signedIn()[0].flush = func(context.Context) { <-release } // deaf to its context
		a.flushed = make(chan struct{})
		start := time.Now()
		a.Quit()
		if took := time.Since(start); took != flushLimit {
			t.Errorf("waited %v", took)
		}
		close(release)
	})
}

func TestCloseButton(t *testing.T) {
	a := newTestApp(t)
	a.windowClosing()
	if got := a.native.recorded(); !slices.Equal(got, []string{"hide"}) {
		t.Fatalf("with close to tray: %v", got)
	}
	a.mustCall("set_close_to_tray", `{"on":false}`)
	if got := a.mustCall("desktop_settings", ""); got != `{"closeToTray":false,"autostart":true}` {
		t.Errorf("settings %s", got)
	}
	a.windowClosing()
	if got := a.native.recorded(); !slices.Contains(got, "quit") {
		t.Errorf("without close to tray: %v", got)
	}
	if a.loadPreferences().CloseToTray {
		t.Error("not saved")
	}
}

func TestStartsInTray(t *testing.T) {
	a := newTestApp(t)
	if a.startsInTray(nil) || !a.startsInTray([]string{"--autostart"}) {
		t.Error("with close to tray")
	}
	a.mustCall("set_close_to_tray", `{"on":false}`)
	if a.startsInTray([]string{"--autostart"}) {
		t.Error("hidden without a tray to come back from")
	}
}

func TestWindowShows(t *testing.T) {
	a := newTestApp(t)
	for range 2 {
		a.mustCall("window_painted", `{"background":"#171A17"}`)
	}
	want := []string{"background #171A17", "show", "background #171A17"}
	if got := a.native.recorded(); !slices.Equal(got, want) {
		t.Errorf("painted twice: %v", got)
	}
	if _, err := a.call("window_painted", `{"background":"red"}`); err == nil || err.Kind != apperr.Invalid {
		t.Errorf("red: %+v", err)
	}

	// Started at log-in: hidden, page and all, until someone asks, even before
	// the page is there.
	a = newTestApp(t)
	a.startsHidden = true
	if !a.waitsForPage() {
		t.Error("does not wait for the page")
	}
	for range 2 {
		a.showFirst()
	}
	if a.waitsForPage() {
		t.Error("still waits for the page, which would draw in the tray")
	}
	if got := a.native.recorded(); !slices.Equal(got, []string{"hide"}) {
		t.Errorf("at log-in: %v", got)
	}
	a.show()
	a.showFirst()
	if got := a.native.recorded(); !slices.Equal(got, []string{"hide", "show"}) {
		t.Errorf("asked for: %v", got)
	}
	a = newTestApp(t)
	a.startsHidden = true
	a.show()
	if got := a.native.recorded(); len(got) != 0 {
		t.Errorf("shown before the page: %v", got)
	}
	a.showFirst()
	if got := a.native.recorded(); !slices.Equal(got, []string{"show"}) {
		t.Errorf("asked for before the page: %v", got)
	}
}

func TestLinksFromOutside(t *testing.T) {
	a := newTestApp(t)
	a.openLinks(mailtoLinks([]string{"lowmail.exe", "MAILTO:ana@example.com", "--autostart", "https://example.com", "mail"}))
	a.secondLaunch([]string{"lowmail.exe", "mailto:bia@example.com"})
	if got := a.mustCall("startup_urls", ""); got != `["MAILTO:ana@example.com","mailto:bia@example.com"]` {
		t.Errorf("startup %s", got)
	}
	if got := a.mustCall("startup_urls", ""); got != "[]" {
		t.Errorf("asked again %s", got)
	}
	a.secondLaunch([]string{"lowmail.exe", "mailto:caio@example.com"})
	if got := <-a.native.events; got != `open-url "mailto:caio@example.com"` {
		t.Errorf("event %s", got)
	}
}

func TestTimedAccountsSignIn(t *testing.T) {
	a := newTestApp(t)
	timed, forgotten := a.addAccount("ana@example.com"), a.addAccount("bia@example.com")
	a.addAccount("caio@example.com")
	a.keyring.Forget(secrets.PasswordID(forgotten))
	for _, id := range []string{timed, forgotten} {
		snoozed := store.SnoozeRecord{ID: id, Folder: "Snoozed", Origin: "INBOX", WakeAt: 1, State: store.Snoozed}
		if err := a.store.AddSnooze(id, &snoozed); err != nil {
			t.Fatal(err)
		}
	}
	a.signInTimed()
	if got := a.signedIn(); len(got) != 1 || got[0].options.Owner != timed {
		t.Errorf("signed in: %d", len(got))
	}
}

func TestTray(t *testing.T) {
	a := newTestApp(t)
	a.mustCall("set_tray_language", `{"language":"pt-BR"}`)
	a.mustCall("set_tray_language", `{"language":"en"}`)
	a.mustCall("set_tray_language", `{"language":"vi"}`)
	a.mustCall("set_tray_unread", `{"count":3,"text":"3 não lidas"}`)
	a.mustCall("set_tray_unread", `{"count":0,"text":"3"}`)
	a.mustCall("set_tray_unread", `{"count":2,"text":" "}`)
	a.mustCall("set_tray_unread", `{"count":1,"text":"`+strings.Repeat("é", 130)+`"}`)
	want := []string{
		"labels Abrir o LowMail/Sair do LowMail", "labels Open LowMail/Quit LowMail", "labels Mở LowMail/Thoát LowMail",
		"tooltip 3 não lidas", "tooltip LowMail", "tooltip LowMail", "tooltip " + strings.Repeat("é", 120),
	}
	if got := a.native.recorded(); !slices.Equal(got, want) {
		t.Errorf("calls %q", got)
	}
	if _, err := a.call("set_autostart", `{"on":true}`); err == nil ||
		err.Message != "Could not change whether LowMail starts with the system." || !strings.Contains(err.Detail, "no registry") {
		t.Errorf("autostart: %+v", err)
	}
}

func TestInstanceID(t *testing.T) {
	if id := instanceID(folders{data: `C:\Users\ana`}); id != "dev.lowbloat.lowmail" {
		t.Errorf("the app: %s", id)
	}
	one, same := instanceID(folders{data: `C:\tmp`, test: true}), instanceID(folders{data: `c:\TMP`, test: true})
	if one != same || one == appID {
		t.Errorf("a copy with its own data: %s, %s", one, same)
	}
}

func TestAccountDeletedWhileSigningIn(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	signIn := a.App.signIn
	a.App.signIn = func(ctx context.Context, o service.Options) (client, error) {
		c, err := signIn(ctx, o)
		a.mustCall("account_delete", `{"id":"`+id+`"}`)
		return c, err
	}
	if _, err := a.call("account_connect", `{"id":"`+id+`","password":"typed"}`); err == nil || err.Kind != apperr.NotFound {
		t.Errorf("connected to an account that is gone: %+v", err)
	}
	if len(a.App.clients) != 0 {
		t.Error("the client stayed")
	}
	if a.keyring.Has(secrets.PasswordID(id)) {
		t.Error("the password came back")
	}
}

package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/outbox"
	"github.com/LowBloat/LowMail/internal/scheduled"
)

func listFoldersOn(ctx context.Context, conn *imap.Conn) (*imap.FolderList, error) {
	return conn.ListFolders(ctx, false)
}

func TestSignIn(t *testing.T) {
	c, _ := signIn(t)
	info := c.Info()
	if info.ID != alice || info.Email != alice || info.Name != "Alice" || !info.Filters {
		t.Errorf("info %+v", info)
	}
	if !slices.Contains(info.Capabilities, "IDLE") {
		t.Errorf("capabilities %v", info.Capabilities)
	}
	if c.Owner() != alice || c.Account().Email != alice || c.Credentials().Password() != "alice" || c.Store() == nil {
		t.Error("the accessors do not tell what the client was opened with")
	}
	if names := folderNames(t, c); !slices.Contains(names, "INBOX") || !slices.Contains(names, "Projetos/Relatórios") {
		t.Errorf("folders %q", names)
	}
	if c.local() != nil || c.isOffline() {
		t.Error("a local copy that nobody asked for")
	}
}

func TestWrongPassword(t *testing.T) {
	server := startServer(t)
	dir := t.TempDir()
	o := options(t, server, alice, withCopy(dir))
	o.Credentials = oauth.WithPassword("nope")
	c, err := SignIn(t.Context(), o)
	if c != nil {
		t.Error("a client without a password")
	}
	wantError(t, err, apperr.Auth, "")
	if files, _ := os.ReadDir(dir); len(files) > 0 {
		t.Errorf("a failed sign-in left %v", files)
	}
	noGoroutines(t)
}

func TestSignInEndsWithItsContext(t *testing.T) {
	server := startServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	c, err := SignIn(ctx, options(t, server, alice))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// The context was for the sign-in alone.
	cancel()
	folderNames(t, c)

	if _, err := SignIn(ctx, options(t, server, alice, withCopy(t.TempDir()))); err == nil {
		t.Error("signed in with a context that had ended")
	}
}

func TestTestAccount(t *testing.T) {
	server := startServer(t)
	o := options(t, server, bob)
	if err := TestAccount(t.Context(), o.Account, o.Credentials); err != nil {
		t.Error(describe(err))
	}
	wantError(t, TestAccount(t.Context(), o.Account, oauth.WithPassword("wrong")), apperr.Auth, "")
	o.Account.SMTP = unreachable(t)
	wantError(t, TestAccount(t.Context(), o.Account, o.Credentials), apperr.Network, "Incoming mail works, but the outgoing server failed: ")
}

func TestClose(t *testing.T) {
	server := startServer(t)
	c, err := SignIn(t.Context(), options(t, server, alice, withCopy(t.TempDir()), func(o *Options) { o.DAV.Off = false }))
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := c.Subscribe()
	defer cancel()
	c.StartWatching()
	c.StartWatching()
	stopped := false
	c.spawn(func(ctx context.Context) {
		<-ctx.Done()
		stopped = true
	})
	folderNames(t, c)

	// Every call returns when the client is closed, not before.
	second := make(chan bool)
	go func() {
		c.Close()
		second <- stopped
	}()
	c.Close()
	if !stopped || !<-second {
		t.Error("Close did not wait for the client's goroutines")
	}
	for range events {
	}
	late, _ := c.Subscribe()
	if _, open := <-late; open {
		t.Error("events after Close")
	}
	if c.spawn(func(context.Context) {}) {
		t.Error("a goroutine after Close")
	}
	if _, err := c.Dispatch(t.Context(), "account.info", nil); err != errClosed {
		t.Errorf("a call after Close: %v", err)
	}
	if _, err := c.outbox.Hold(model.Draft{}, false, nowMS()); err == nil {
		t.Error("the outbox still holds messages after Close")
	}
	if _, err := c.configureCache(model.Ptr(true), nil); err != errClosed {
		t.Errorf("the copy opened after Close: %v", err)
	}
	if c.local() != nil {
		t.Error("the copy is still open")
	}
	noGoroutines(t)
}

// Work that must not stop halfway keeps Close waiting, and its context.
func TestCloseWaitsForMessagesOnTheirWay(t *testing.T) {
	c, _ := signIn(t)
	caller, cancel := context.WithCancel(t.Context())
	ctx, done := c.mustFinish(caller)
	cancel()
	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Error("closed with a message on its way")
	case <-time.After(50 * time.Millisecond):
	}
	if ctx.Err() != nil {
		t.Error("a message on its way was cut short")
	}
	done()
	done()
	<-closed
}

func TestCallsEndWithTheClientAndTheCaller(t *testing.T) {
	c, _ := signIn(t)
	wait := func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 1, apperr.From(ctx.Err())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if v, err := c.call(ctx, wait); v != 0 || !apperr.Is(err, apperr.Network) {
		t.Errorf("a call given up: %v, %v", v, err)
	}
	// An answer of its own stays as it is.
	refused := errors.New("no")
	if _, err := c.call(t.Context(), func(context.Context) (int, error) { return 0, refused }); err != refused {
		t.Errorf("a refusal became %v", err)
	}
	time.AfterFunc(10*time.Millisecond, func() { c.cancel(errClosed) })
	if _, err := c.call(t.Context(), wait); err != errClosed {
		t.Errorf("a call of a client that closed: %v", err)
	}
}

func TestWithConn(t *testing.T) {
	c, server := signIn(t)
	tried := 0
	noop := func(ctx context.Context, conn *imap.Conn) error {
		tried++
		return conn.Noop(ctx)
	}
	check := func(what string, err error, wantTried int, ok bool) {
		t.Helper()
		if tried != wantTried || (err == nil) != ok {
			t.Errorf("%s: tried %d times, %v", what, tried, err)
		}
		tried = 0
	}
	check("a good connection", c.doConn(t.Context(), once, noop), 1, true)
	// Used a moment ago, so nobody checks it before.
	server.DropConnections()
	check("a lost one, twice", c.doConn(t.Context(), twice, noop), 2, true)
	server.DropConnections()
	check("a lost one, once", c.doConn(t.Context(), once, noop), 1, false)
	check("the next one", c.doConn(t.Context(), once, noop), 1, true)

	refuse := func(ctx context.Context, conn *imap.Conn) error {
		tried++
		_, err := conn.Select(ctx, "Nowhere")
		return err
	}
	check("a refusal", c.doConn(t.Context(), twice, refuse), 1, false)
	ctx, cancel := context.WithCancel(t.Context())
	giveUp := func(ctx context.Context, conn *imap.Conn) error {
		cancel()
		return noop(ctx, conn)
	}
	check("a caller that gave up", c.doConn(ctx, twice, giveUp), 1, false)
	check("and before it began", c.doConn(ctx, twice, noop), 0, false)
	check("after all that", c.doConn(t.Context(), once, noop), 1, true)
}

func TestOfflineStart(t *testing.T) {
	server := startServer(t)
	dir := t.TempDir()
	o := options(t, server, alice, withCopy(dir))
	first := open(t, o)
	first.Close()
	away := o
	away.Account.IMAP = unreachable(t)
	_, err := SignIn(t.Context(), away)
	wantError(t, err, apperr.Network, "")

	// Without the folder list there is nothing to show; now there is one.
	again := open(t, o)
	list := must(again.withConn(t.Context(), twice, listFoldersOn))(t)
	again.saveFolders(list)
	again.Close()
	c := open(t, away)
	if !c.isOffline() || !c.offlineNow() || !c.cacheStatus().Offline {
		t.Error("the client does not know that it is offline")
	}
	saved, ok := c.savedFolders()
	if !ok || len(saved.Folders) != len(list.Folders) || saved.Delimiter != list.Delimiter || saved.Prefix != list.Prefix {
		t.Errorf("saved folders %+v, %v", saved, ok)
	}
	if info := c.Info(); info.Email != alice || info.Capabilities != nil {
		t.Errorf("info %+v", info)
	}

	// The copy answers without asking the server, until it is back.
	asked := false
	ask := func() (string, error) {
		asked = true
		return "server", nil
	}
	copied := func() (string, bool) { return "copy", true }
	if got, err := c.orCopy(t.Context(), ask, copied); got != "copy" || err != nil || asked {
		t.Errorf("offline: %q, %v, asked %v", got, err, asked)
	}
	events, cancel := c.Subscribe()
	defer cancel()
	c.setReachable(true)
	c.setReachable(true)
	if got, _ := c.orCopy(t.Context(), ask, copied); got != "server" {
		t.Errorf("back online: %q", got)
	}
	// A server that cannot be reached; anything else is not hidden.
	for _, x := range []struct {
		err  error
		want string
	}{{apperr.New(apperr.Network, "gone"), "copy"}, {apperr.New(apperr.TLS, "bad"), ""}, {apperr.NewServer("no"), ""}} {
		c.setReachable(true)
		got, err := c.orCopy(t.Context(), func() (string, error) { return "half", x.err }, copied)
		if got != x.want || (err == nil) != (x.want != "") {
			t.Errorf("%v: %q, %v", x.err, got, err)
		}
	}
	c.setReachable(false)
	for _, want := range []bool{true, false, true, false} {
		if e := waitEvent[model.EventConnection](t, events, nil); e.Online != want {
			t.Errorf("online %v, want %v", e.Online, want)
		}
	}
	// A caller that went away says nothing about the server.
	c.setReachable(true)
	gone, stop := context.WithCancel(t.Context())
	stop()
	if c.fallsBack(gone, apperr.From(gone.Err())) || c.isOffline() {
		t.Error("offline because a caller gave up")
	}
	c.Close()

	web := away
	web.Cache = &cache.Policy{Dir: dir, DefaultOn: true}
	_, err = SignIn(t.Context(), web)
	wantError(t, err, apperr.Network, "")
}

// A call that Close gives some time to end begins to send in that time.
func TestCloseWaitsForALateSend(t *testing.T) {
	c, _ := signIn(t)
	began, sent := make(chan struct{}), false
	go c.call(t.Context(), func(ctx context.Context) (int, error) {
		close(began)
		<-c.timers.Done()
		// By now Close has seen that nothing is being sent.
		time.Sleep(100 * time.Millisecond)
		_, done := c.mustFinish(ctx)
		time.AfterFunc(100*time.Millisecond, func() {
			sent = true
			done()
		})
		return 0, nil
	})
	<-began
	c.Close()
	if !sent {
		t.Error("Close did not wait")
	}
}

func TestCopySettings(t *testing.T) {
	server := startServer(t)
	dir := t.TempDir()
	o := options(t, server, alice, withCopy(dir))
	o.Cache.WipeOnClose = true
	c := open(t, o)
	file := cache.FileFor(dir, alice)
	exists := func() bool {
		_, err := os.Stat(file)
		return err == nil
	}
	if s := c.cacheStatus(); !s.Available || !s.Enabled || s.MaxMB != cache.DefaultMaxMB || !s.WipedOnClose || s.UsedBytes == 0 || !exists() {
		t.Errorf("status %+v", s)
	}
	c.saveFolders(&imap.FolderList{Prefix: "x"})
	must(c.clearCache())(t)
	if _, ok := c.savedFolders(); ok {
		t.Error("cleared, but the folder list is still there")
	}
	if s := must(c.configureCache(model.Ptr(false), model.Ptr(uint32(1))))(t); s.Enabled || s.MaxMB != cache.MinMaxMB || exists() {
		t.Errorf("turned off: %+v, file %v", s, exists())
	}
	// Off stays off for the next session, and the policy does not matter.
	c.Close()
	c = open(t, o)
	if c.local() != nil {
		t.Error("the copy came back")
	}
	if s := must(c.configureCache(model.Ptr(true), nil))(t); !s.Enabled || s.MaxMB != cache.MinMaxMB || !exists() {
		t.Errorf("turned on: %+v", s)
	}
	c.Close()
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) > 0 {
		t.Errorf("a closed web session left %v", left)
	}

	none := open(t, options(t, server, bob))
	if s := none.cacheStatus(); s.Available || s.Enabled {
		t.Errorf("a copy where none is allowed: %+v", s)
	}
	_, err := none.configureCache(model.Ptr(true), nil)
	wantError(t, err, apperr.Unsupported, "")
}

// The timers run as soon as the client is there, for as long as it is.
func TestTimersRun(t *testing.T) {
	c, _ := signIn(t)
	draft := model.Draft{Subject: "Depois", To: []model.Address{{Email: bob}}}
	// Long before the loop would look again by itself.
	item := must(c.scheduled.Create(draft, nil, false, nowMS()+300, nowMS()))(t)
	waitFor(t, "the scheduled message", func() bool {
		list, err := c.scheduled.List()
		return err == nil && (len(list) == 0 || list[0].ID == item.ID && list[0].Status != model.OutboxWaiting)
	})
}

func TestEMLName(t *testing.T) {
	for raw, want := range map[string]string{
		"Subject: Oi\r\n\r\n": "Oi.eml",
		"Subject: =?utf-8?q?Relat=C3=B3rio_1/2:_=22x=22?=\r\n\r\n": "Relatório 1_2_ _x_.eml",
		"Subject:  \r\n\r\n": "message.eml",
		"X: y\r\n\r\n":       "message.eml",
		"":                   "message.eml",
	} {
		if got := EMLName([]byte(raw)); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}

func TestUploads(t *testing.T) {
	var u uploads
	add := func(name, contentType string, size int) model.Upload {
		t.Helper()
		return must(u.add(name, contentType, make([]byte, size)))(t)
	}
	a := add(`c:\x/Nota.PDF`, "", 3)
	if a.Filename != "c:_x_Nota.PDF" || a.ContentType != "application/pdf" || a.Size != 3 || a.ID == "" {
		t.Errorf("upload %+v", a)
	}
	for _, x := range [][3]string{
		{"a.bin", "Text/HTML; charset=X", "text/html; charset=x"}, {"a.jpeg", "jpeg", "image/jpeg"}, {"a", " ", "application/octet-stream"},
	} {
		if got := add(x[0], x[1], 0).ContentType; got != x[2] {
			t.Errorf("%q: %s", x, got)
		}
	}
	if info, data, ok := u.get(a.ID); !ok || info != a || len(data) != 3 {
		t.Errorf("got %+v, %v", info, ok)
	}
	u.remove(a.ID, "unknown")
	if _, _, ok := u.get(a.ID); ok {
		t.Error("removed, but still there")
	}

	_, err := u.add("x", "", make([]byte, MaxUpload+1))
	wantError(t, err, apperr.TooLarge, "50 MB")
	big := make([]byte, MaxUpload)
	var ids []string
	for range maxUploads / MaxUpload {
		ids = append(ids, must(u.add("x", "", big))(t).ID)
	}
	_, err = u.add("x", "", big[:1])
	wantError(t, err, apperr.TooLarge, "Too many")
	// Old ones make room.
	old := u.byID[ids[0]]
	old.at = old.at.Add(-uploadTTL)
	u.byID[ids[0]] = old
	add("x", "", 1)
	if _, _, ok := u.get(ids[0]); ok {
		t.Error("a file older than a day is still there")
	}
}

func TestRawCache(t *testing.T) {
	var r rawCache
	key := func(folder string, uid uint32) rawKey { return rawKey{folder, 1, uid} }
	r.put(key("a", 1), make([]byte, 10))
	r.put(key("a", 1), make([]byte, 20))
	r.put(key("b", 1), make([]byte, maxRaws/4+1))
	if raw, ok := r.get(key("a", 1)); !ok || len(raw) != 10 || r.bytes != 10 {
		t.Errorf("%d bytes, %v; %d in all", len(raw), ok, r.bytes)
	}
	if _, ok := r.get(key("b", 1)); ok {
		t.Error("kept a message that is too large")
	}
	quarter := make([]byte, maxRaws/4)
	for uid := range uint32(4) {
		r.put(key("b", uid), quarter)
	}
	if _, ok := r.get(key("a", 1)); ok || r.bytes != maxRaws || len(r.order) != 4 {
		t.Errorf("the oldest is still there; %d bytes in %d", r.bytes, len(r.order))
	}
	r.put(key("a", 2), quarter[:5])
	r.forgetFolder("b")
	if _, ok := r.get(key("a", 2)); !ok || r.bytes != 5 || len(r.byKey) != 1 || len(r.order) != 1 {
		t.Errorf("%d bytes in %d (%d)", r.bytes, len(r.byKey), len(r.order))
	}
}

// Whoever the outbox and the timers call back has to be the client itself.
var (
	_ outbox.Sender    = callbacks{}
	_ scheduled.Sender = callbacks{}
	_ scheduled.Timers = (*Client)(nil)
)

func TestMyAddresses(t *testing.T) {
	c, _ := signIn(t)
	must(c.store.SaveIdentity(alice, model.Identity{Name: "Vendas", Email: "Vendas@LowMail.test"}))(t)
	mine := c.myAddresses()
	if len(mine) != 2 || !mine[alice] || !mine[strings.ToLower("Vendas@LowMail.test")] {
		t.Errorf("addresses %v", mine)
	}
}

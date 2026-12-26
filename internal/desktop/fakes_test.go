package desktop

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/menubar"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/updater"
)

// fakeHost records what the app does with the native side.
type fakeHost struct {
	mu    sync.Mutex
	calls []string
	// events are those sent to the page, as "name json".
	events chan string
	// picked is what the open dialog answers, saveTo the save dialog.
	picked []string
	saveTo string
	saved  chan string
}

func (h *fakeHost) record(call string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call)
}

func (h *fakeHost) recorded() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

func (h *fakeHost) emit(event string, data jsontext.Value) { h.events <- event + " " + string(data) }
func (h *fakeHost) showWindow()                            { h.record("show") }
func (h *fakeHost) hideWindow()                            { h.record("hide") }
func (h *fakeHost) setBackground(color string)             { h.record("background " + color) }
func (h *fakeHost) setTrayTooltip(text string)             { h.record("tooltip " + text) }
func (h *fakeHost) setTrayLabels(open, quit string)        { h.record("labels " + open + "/" + quit) }
func (h *fakeHost) setMenuBar(d menubar.Description)       { h.record("menu bar " + d.About.Label) }
func (h *fakeHost) pickFiles() ([]string, error)           { return h.picked, nil }
func (h *fakeHost) saveFile(name string, data []byte) (bool, error) {
	h.record("save " + name + ": " + string(data))
	if h.saveTo == "" {
		return false, nil
	}
	return true, writeDownload(filepath.Join(h.saveTo, name), data)
}
func (h *fakeHost) notify(title, body, tag string) error {
	h.record("notify " + title + "/" + body + "/" + tag)
	return nil
}
func (h *fakeHost) notificationsAllowed() (bool, error) { return true, nil }
func (h *fakeHost) quit()                               { h.record("quit") }

// fakeClient is a signed-in account without servers.
type fakeClient struct {
	options service.Options
	events  chan model.MailEvent
	// flush runs when the outbox is flushed.
	flush func(ctx context.Context)

	mu       sync.Mutex
	open     bool
	closed   bool
	watching int
	flushes  int
	uploads  []string
	file     service.File
}

func (c *fakeClient) Dispatch(_ context.Context, method string, params jsontext.Value) (any, error) {
	switch method {
	case "panic":
		panic("broken message")
	case "refuse":
		return nil, apperr.New(apperr.Auth, "Revoked.").WithDetail("why").WithCode(oauth.CodeRevoked)
	case "fail":
		return nil, errors.New("plain")
	}
	return map[string]any{"method": method, "params": params, "none": []string(nil)}, nil
}

func (c *fakeClient) Info() service.AccountInfo {
	return service.AccountInfo{ID: c.options.Owner, Email: c.options.Account.Email}
}

func (c *fakeClient) Subscribe() (<-chan model.MailEvent, func()) { return c.events, func() {} }

func (c *fakeClient) locked(change func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change()
}

func (c *fakeClient) StartWatching()          { c.locked(func() { c.watching++ }) }
func (c *fakeClient) SetOutboxOpen(open bool) { c.locked(func() { c.open = open }) }

func (c *fakeClient) FlushOutbox(ctx context.Context) {
	c.locked(func() { c.flushes++ })
	if c.flush != nil {
		c.flush(ctx)
	}
}

func (c *fakeClient) AddUpload(name, contentType string, data []byte) (model.Upload, error) {
	c.locked(func() { c.uploads = append(c.uploads, name+" "+contentType+" "+string(data)) })
	return model.Upload{ID: "u", Filename: name, ContentType: contentType, Size: uint64(len(data))}, nil
}

func (c *fakeClient) Attachment(context.Context, string, uint32, string) (service.File, error) {
	return c.file, nil
}

func (c *fakeClient) Raw(context.Context, string, uint32) ([]byte, error) {
	return []byte("Subject: Oi\r\n\r\n"), nil
}

func (c *fakeClient) Close() {
	c.locked(func() {
		if !c.closed {
			c.closed = true
			close(c.events)
		}
	})
}

func (c *fakeClient) state() (open, closed bool, watching, flushes int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.open, c.closed, c.watching, c.flushes
}

// fakeSecrets is a credential store in memory.
type fakeSecrets struct {
	mu      sync.Mutex
	secrets map[string]string
}

func (s *fakeSecrets) Get(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	secret, ok := s.secrets[id]
	return secret, ok
}

func (s *fakeSecrets) Has(id string) bool { _, ok := s.Get(id); return ok }

func (s *fakeSecrets) Set(id, secret string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secrets[id] = secret
	return nil
}

func (s *fakeSecrets) Forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.secrets, id)
}

type fakeUpdates struct{ installed, closed bool }

func (u *fakeUpdates) Policy() updater.Policy { return updater.Policy{Channel: "portable"} }
func (u *fakeUpdates) Check(context.Context) (*updater.Release, error) {
	return nil, nil
}
func (u *fakeUpdates) Download(_ context.Context, version string) (*updater.Release, error) {
	return &updater.Release{Version: version}, nil
}
func (u *fakeUpdates) Install(context.Context) error { u.installed = true; return nil }
func (u *fakeUpdates) Cancel()                       {}
func (u *fakeUpdates) Close()                        { u.closed = true }

// testApp is an app with everything around it faked but the database.
type testApp struct {
	*App
	t       *testing.T
	native  *fakeHost
	keyring *fakeSecrets
	service *Service

	mu      sync.Mutex
	clients []*fakeClient
}

func newTestApp(t *testing.T) *testApp {
	t.Helper()
	dir := t.TempDir()
	a := &testApp{
		App:     newApp("1.2.3", folders{data: dir, attachments: filepath.Join(dir, "attachments"), test: true}),
		t:       t,
		native:  &fakeHost{events: make(chan string, 100), saveTo: dir},
		keyring: &fakeSecrets{secrets: map[string]string{}},
	}
	a.host = a.native
	a.secrets = a.keyring
	a.App.updates = &fakeUpdates{}
	a.App.signIn = func(_ context.Context, o service.Options) (client, error) {
		c := a.newClient(o)
		a.mu.Lock()
		defer a.mu.Unlock()
		a.clients = append(a.clients, c)
		return c, nil
	}
	a.App.testAccount = func(context.Context, model.AccountConfig, oauth.Credentials) error { return nil }
	a.App.openURL = func(address string) error { a.native.record("open " + address); return nil }
	a.App.openFile = func(path string) error { a.native.record("open file " + path); return nil }
	a.App.autostartOn = func() bool { return true }
	a.App.setAutostart = func(on bool) error { return errors.New("no registry") }
	a.App.discoverAccount = func(_ context.Context, email string) (model.AccountConfig, error) {
		return model.AccountConfig{Email: email}, nil
	}
	a.App.oauthProvider = func(context.Context, string) (oauth.Kind, bool) { return oauth.Google, true }
	if err := a.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.store.Close() })
	a.service = NewService(a.App)
	return a
}

func (a *testApp) newClient(o service.Options) *fakeClient {
	return &fakeClient{options: o, open: true, events: make(chan model.MailEvent, 10)}
}

// signedIn are the clients made so far.
func (a *testApp) signedIn() []*fakeClient {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.clients)
}

// call runs a command as the interface does and returns its JSON.
func (a *testApp) call(command, args string) (string, *apperr.Error) {
	a.t.Helper()
	result, err := a.service.Invoke(a.t.Context(), command, jsontext.Value(args))
	if err == nil {
		return string(result), nil
	}
	var e apperr.Error
	if jsonErr := json.Unmarshal([]byte(err.Error()), &e); jsonErr != nil {
		a.t.Fatalf("%s: the error %q is not the engine's: %v", command, err, jsonErr)
	}
	return "", &e
}

func (a *testApp) mustCall(command, args string) string {
	a.t.Helper()
	result, err := a.call(command, args)
	if err != nil {
		a.t.Fatalf("%s %s: %s (%s)", command, args, err.Message, err.Detail)
	}
	return result
}

// addAccount saves an account with a password and returns its id.
func (a *testApp) addAccount(email string) string {
	a.t.Helper()
	var saved model.AccountConfig
	result := a.mustCall("account_save", `{"account":{"email":"`+email+`","name":"Ana"},"password":"secret"}`)
	if err := json.Unmarshal([]byte(result), &saved); err != nil {
		a.t.Fatal(err)
	}
	return saved.ID
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// Package desktop is the LowMail app for computers and Android: the engine
// behind the one method the interface calls (Service.Invoke), and the native
// parts around it, on Wails.
//
// Accounts live in the local database, passwords in the system's credential
// store (package secrets), and accounts can sign in with Google, Microsoft or
// an OpenID provider instead (oauth.go). What the app does is in App, which
// knows the native side only as a host, so it is tested without a window;
// run.go is that native side.
package desktop

import (
	"context"
	"encoding/json/jsontext"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/autostart"
	"github.com/LowBloat/LowMail/internal/legacystore"
	"github.com/LowBloat/LowMail/internal/menubar"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/openurl"
	"github.com/LowBloat/LowMail/internal/secrets"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/updater"
)

// host is the native side of the app: the window, the tray, the dialogs.
// Its methods may wait for the user, so they are not for the main thread, but
// for hideWindow.
type host interface {
	// emit sends an event to the page.
	emit(event string, data jsontext.Value)
	// showWindow brings the window back from the tray, the taskbar or behind
	// others.
	showWindow()
	hideWindow()
	// setBackground gives the native window the page's background, "#rrggbb",
	// so that resizing never uncovers another color.
	setBackground(color string)
	setTrayTooltip(text string)
	setTrayLabels(open, quit string)
	setMenuBar(menubar.Description)
	// pickFiles asks for files to read; none when the user cancels.
	pickFiles() ([]string, error)
	// saveFile asks where to save data; false when the user cancels.
	saveFile(name string, data []byte) (bool, error)
	notify(title, body, tag string) error
	notificationsAllowed() (bool, error)
	// quit ends the process. The held messages must be out by then.
	quit()
}

// client is what the app needs of a signed-in account (*service.Client).
type client interface {
	Dispatch(ctx context.Context, method string, params jsontext.Value) (any, error)
	Info() service.AccountInfo
	Subscribe() (events <-chan model.MailEvent, cancel func())
	StartWatching()
	SetOutboxOpen(open bool)
	FlushOutbox(ctx context.Context)
	AddUpload(filename, contentType string, data []byte) (model.Upload, error)
	Attachment(ctx context.Context, folder string, uid uint32, part string) (service.File, error)
	Raw(ctx context.Context, folder string, uid uint32) ([]byte, error)
	Close()
}

// secretStore is the system's credential store (*secrets.Store).
type secretStore interface {
	Get(id string) (secret string, ok bool)
	Has(id string) bool
	Set(id, secret string) error
	Forget(id string)
}

// updates is the self-update (*updater.Updater).
type updates interface {
	Policy() updater.Policy
	Check(ctx context.Context) (*updater.Release, error)
	Download(ctx context.Context, version string) (*updater.Release, error)
	Install(ctx context.Context) error
	Cancel()
	Close()
}

// App is the state of the app behind the commands of the interface.
type App struct {
	version string
	// mobile: Android, without tray, window frame, update or autostart.
	mobile  bool
	folders folders
	host    host
	store   *store.Store
	secrets secretStore
	updates updates
	signIns signIns
	pieces  transfers

	// What reaches beyond this process. Tests replace them.
	signIn          func(ctx context.Context, o service.Options) (client, error)
	testAccount     func(ctx context.Context, account model.AccountConfig, credentials oauth.Credentials) error
	openURL         func(address string) error
	openFile        func(path string) error
	autostartOn     func() bool
	setAutostart    func(on bool) error
	discoverAccount func(ctx context.Context, email string) (model.AccountConfig, error)
	oauthProvider   func(ctx context.Context, email string) (oauth.Kind, bool)
	legacyStorage   func() map[string]string

	// mu guards the fields below. It is held only briefly, never across a
	// sign-in, so quitting does not wait for a connection that hangs.
	mu      sync.Mutex
	clients map[string]client
	// gates let one sign-in at a time happen per account.
	gates map[string]chan struct{}
	// changes counts how often an account was changed or removed: a sign-in
	// that began before is worth nothing.
	changes map[string]int
	// watching is the client whose events reach the page, by account.
	watching map[string]client
	// outboxClosed: no new message is held for "undo send" (an update is
	// installing, or the app is quitting); accounts signed in meanwhile start
	// that way.
	outboxClosed bool
	// exiting: the app is quitting, and the outboxes never open again.
	exiting bool
	// closeToTray: closing the window only hides it.
	closeToTray bool
	// startsHidden: launched by the system at log-in, the app begins in the tray.
	startsHidden bool
	// shown: the first show of the window is over, or was skipped for that.
	shown bool
	// links are the mailto: addresses that came before the page asked for
	// them; linksAsked is set once it has.
	links      []string
	linksAsked bool

	flushOnce sync.Once
	// flushed closes when the held messages were sent on the way out.
	flushed chan struct{}
}

// newApp is the app before its data is opened.
func newApp(version string, where folders) *App {
	a := &App{
		version:         version,
		mobile:          OnAndroid,
		folders:         where,
		testAccount:     service.TestAccount,
		openURL:         openurl.Open,
		openFile:        openurl.OpenFile,
		autostartOn:     autostart.Enabled,
		setAutostart:    autostart.Set,
		discoverAccount: discoverServers,
		oauthProvider:   discoverProvider,
		legacyStorage:   func() map[string]string { return legacystore.Read(where.data) },
		clients:         map[string]client{},
		gates:           map[string]chan struct{}{},
		changes:         map[string]int{},
		watching:        map[string]client{},
		closeToTray:     true,
		flushed:         make(chan struct{}),
	}
	a.signIn = func(ctx context.Context, o service.Options) (client, error) {
		c, err := service.SignIn(ctx, o)
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	if where.test {
		// A copy that runs beside the one in use leaves that one's settings
		// alone, those of the Tauri builds included.
		a.legacyStorage = func() map[string]string { return map[string]string{} }
	}
	return a
}

// open opens the data folder. Only the running copy may do it: a second one
// has handed over to the first by then.
func (a *App) open() error {
	if err := os.MkdirAll(a.folders.data, 0o700); err != nil {
		return apperr.NewInternal("The data folder could not be created.").WithDetail(err.Error())
	}
	s, err := store.Open(filepath.Join(a.folders.data, "lowmail.db"))
	if err != nil {
		return err
	}
	a.store = s
	if a.secrets == nil {
		a.secrets = secrets.Open(a.folders.data)
	}
	a.closeToTray = !a.mobile && a.loadPreferences().CloseToTray
	return nil
}

// start does what does not wait for the page.
func (a *App) start() {
	go a.signInTimed()
	go cleanAttachments(a.folders.attachments, time.Now())
	if !a.mobile && !a.folders.test {
		go autostart.Refresh()
	}
}

// signInTimed signs in the accounts with scheduled or snoozed messages (with
// their saved password), so that overdue ones go at once and the rest on time
// while the app runs, even before the window asks.
func (a *App) signInTimed() {
	owners, err := a.store.OwnersWithTimers()
	if err != nil {
		slog.Warn("scheduled messages could not be read", "error", err)
		return
	}
	for _, id := range owners {
		if a.secrets.Has(secrets.PasswordID(id)) || a.secrets.Has(secrets.TokenID(id)) {
			// A failure (offline) is retried when the window signs in.
			if _, err := a.client(context.Background(), id, ""); err != nil {
				slog.Info("account with scheduled messages not signed in yet", "error", err)
			}
		}
	}
}

// send sends an event to the page, encoded as the engine's types ask.
func (a *App) send(event string, data any) {
	encoded, err := encode(data)
	if err != nil {
		slog.Error("event could not be encoded", "event", event, "error", err)
		return
	}
	a.host.emit(event, encoded)
}

// close releases what the app holds on its way out, for a short time at most:
// the process ends anyway, and the database survives that.
func (a *App) close() {
	if a.updates != nil {
		a.updates.Close()
	}
	if a.store == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := a.store.Close(); err != nil {
			slog.Warn("the database did not close", "error", err)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

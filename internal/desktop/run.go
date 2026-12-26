package desktop

import (
	"encoding/json/jsontext"
	"fmt"
	"hash/fnv"
	"image/color"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/LowBloat/LowMail/internal/android"
	"github.com/LowBloat/LowMail/internal/menubar"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/openurl"
	"github.com/LowBloat/LowMail/internal/updater"
	"github.com/LowBloat/LowMail/internal/webui"
)

// firstShowLimit is how long the window waits for the page before it is shown
// anyway, so a page that fails to load never leaves an invisible app.
const firstShowLimit = 5 * time.Second

// The page's own backgrounds (src/theme.ts), for the time before it draws.
const (
	lightBackground = "#f1f3ee"
	darkBackground  = "#171a17"
)

// Run is the app, from its launch until it quits. icon is the tray's, as PNG.
// A second launch hands over to the copy that runs and never returns.
func Run(icon []byte) error {
	setUpLog()
	version := webui.Version()
	netx.UserAgent = "LowMail/" + version
	where, err := findFolders()
	if err != nil {
		return fmt.Errorf("where the data goes: %w", err)
	}
	a := newApp(version, where)
	a.openLinks(mailtoLinks(os.Args[1:]))
	if path := os.Getenv("LOWMAIL_LINKS_FILE"); path != "" {
		// For tests: what would open in the user's other apps goes to this file.
		a.openURL = func(address string) error { return recordLink(path, address) }
		a.openFile = func(file string) error { return appendLine(path, file) }
	}

	policy := pagePolicy(webui.Files())
	options := application.Options{
		Name:        appName,
		Description: "An e-mail client",
		Icon:        icon,
		Logger:      wailsLogger(),
		// Wails asks the service for this, not the app.
		Services: []application.Service{
			application.NewServiceWithOptions(NewService(a), application.ServiceOptions{MarshalError: MarshalError}),
		},
		Assets:     application.AssetOptions{Handler: assets(policy)},
		ShouldQuit: a.mayQuit,
		OnShutdown: a.close,
		Windows: application.WindowsOptions{
			WebviewUserDataPath: where.webview,
			// The switches of the versions before: no menu of Edge pops up over
			// selected text, and a pinch on the touchpad does not magnify the
			// window, title bar and all.
			DisabledFeatures: []string{"msWebOOUI", "msPdfOOUI"},
			// Extra arguments for tests: --remote-debugging-port=9333 lets
			// them drive the window over CDP. Wails blanks WebView2's own
			// WEBVIEW2_* variables, hence a variable of ours.
			AdditionalBrowserArgs: append([]string{"--disable-pinch"}, strings.Fields(os.Getenv("LOWMAIL_WEBVIEW_ARGS"))...),
			WndProcInterceptor:    sessionEnd(a),
		},
	}
	if OnAndroid {
		// Headers of the asset server do not reach the WebView there.
		if err := android.SetContentSecurityPolicy(policy); err != nil {
			slog.Error("the page has no content security policy", "error", err)
		}
	} else {
		options.SingleInstance = &application.SingleInstanceOptions{
			UniqueID: instanceID(where),
			OnSecondInstanceLaunch: func(second application.SecondInstanceData) {
				go a.secondLaunch(second.Args)
			},
		}
	}
	// A second launch ends in here. The window of the copy that runs comes to
	// the front only with the right this one has.
	giveForeground()
	app := application.New(options)

	// From here on this is the only copy that runs.
	h := &nativeHost{app: app}
	a.host = h
	if err := a.open(); err != nil {
		h.failToStart(err)
		return app.Run()
	}
	a.updates = updater.New(version, func(p updater.Progress) { a.send(updater.ProgressEvent, p) }, a.Quit)
	h.build(a, icon)
	return app.Run()
}

// instanceID names the app among those that run. A copy with data of its own
// is another app: it must not hand over to the one in use.
func instanceID(where folders) string {
	if !where.test {
		return appID
	}
	hash := fnv.New64a()
	hash.Write([]byte(strings.ToLower(where.data)))
	return fmt.Sprintf("%s.t%x", appID, hash.Sum64())
}

// nativeHost is the host on Wails.
type nativeHost struct {
	app       *application.App
	win       *application.WebviewWindow
	tray      *application.SystemTray
	trayMenu  func(open, quit string) *application.Menu
	menuBar   *menubar.Bar
	notifier  notifier
	maximised sync.Once
	// painted: the page has set the background.
	painted atomic.Bool
}

// notifier shows notifications of the system. A click on one shows the window.
type notifier interface {
	notify(title, body, tag string) error
	allowed() (bool, error)
}

// failToStart says why the app cannot run, and quits. A copy without its
// database would look like one that lost everything.
func (h *nativeHost) failToStart(err error) {
	slog.Error("the data could not be opened", "error", errorText(err))
	if OnAndroid {
		return
	}
	h.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go func() {
			quit := sync.OnceFunc(func() { go h.app.Quit() })
			dialog := h.app.Dialog.Error().SetTitle(appName).SetMessage("LowMail could not open its data.\n\n" + errorText(err))
			dialog.AddButton("OK").OnClick(quit)
			dialog.Show()
			if runtime.GOOS == "windows" {
				// Shown until closed by any means; the others return at once.
				quit()
			}
		}()
	})
}

// build makes the window and what is around it, before the app runs.
func (h *nativeHost) build(a *App, icon []byte) {
	h.win = h.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:      "main",
		Title:     appName,
		Width:     1320,
		Height:    840,
		MinWidth:  720,
		MinHeight: 480,
		Frameless: true,
		// Until the page has drawn itself, so it never flashes a blank one.
		Hidden: true,
		URL:    "/",
		Mac: application.MacWindow{
			TitleBar:                application.MacTitleBarHiddenInset,
			InvisibleTitleBarHeight: 40,
		},
		Linux: application.LinuxWindow{Icon: icon},
		// Nothing here needs them, and mail is written by strangers.
		Permissions: map[application.PermissionType]application.Permission{
			application.PermissionMicrophone:    application.PermissionDeny,
			application.PermissionCamera:        application.PermissionDeny,
			application.PermissionGeolocation:   application.PermissionDeny,
			application.PermissionNotifications: application.PermissionDeny,
		},
	})
	h.notifier = newNotifier(a.folders.test, func() { go a.show() })
	if OnAndroid {
		h.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) { a.start() })
		return
	}
	guardNavigation(h.win, a.followLink)
	tuneWebview(h.win, a.waitsForPage)
	h.win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		// The window only goes with the process.
		e.Cancel()
		go a.windowClosing()
	})
	h.buildTray(a, icon)
	if runtime.GOOS == "darwin" {
		// macOS has a global menu bar: the page describes its menus. Until it
		// does, the bar holds only the standard ones.
		h.menuBar = menubar.New(appName, h.app.Menu.SetApplicationMenu, func(id string) {
			a.send(menubar.Event, menubar.Click{ID: id})
		})
		h.menuBar.Set(menubar.Description{})
		// So do mailto: addresses come, at the first start too. Elsewhere they
		// are arguments.
		h.app.Event.OnApplicationEvent(events.Common.ApplicationLaunchedWithUrl, func(e *application.ApplicationEvent) {
			go a.secondLaunch([]string{e.Context().URL()})
		})
	}
	a.startsHidden = a.startsInTray(os.Args[1:])

	h.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		if !h.painted.Load() {
			background := lightBackground
			if h.app.Env.IsDarkMode() {
				background = darkBackground
			}
			h.win.SetBackgroundColour(rgb(background))
		}
		a.start()
		time.AfterFunc(firstShowLimit, a.showFirst)
	})
}

func (h *nativeHost) buildTray(a *App, icon []byte) {
	h.tray = h.app.SystemTray.New()
	h.tray.SetIcon(icon)
	h.tray.SetTooltip(appName)
	h.tray.OnClick(func() { go a.show() })
	h.trayMenu = func(open, quit string) *application.Menu {
		menu := h.app.NewMenu()
		menu.Add(open).OnClick(func(*application.Context) { go a.show() })
		menu.Add(quit).OnClick(func(*application.Context) { go a.Quit() })
		return menu
	}
	h.tray.SetMenu(h.trayMenu(trayLabels("en")))
}

func (h *nativeHost) emit(event string, data jsontext.Value) { h.app.Event.Emit(event, data) }

func (h *nativeHost) showWindow() {
	if OnAndroid {
		return
	}
	// It opens maximised. Not with StartState, which would show it at once.
	h.maximised.Do(func() { h.win.Maximise() })
	h.win.UnMinimise()
	h.win.Show()
	h.win.Focus()
}

func (h *nativeHost) hideWindow() {
	if !OnAndroid && h.win != nil { // There is none when the app could not start.
		h.win.Hide()
	}
}

func (h *nativeHost) setBackground(background string) {
	h.painted.Store(true)
	if OnAndroid {
		if err := android.SetBackground(background); err != nil {
			slog.Warn("the background of the window could not be set", "error", err)
		}
		return
	}
	h.win.SetBackgroundColour(rgb(background))
}

// rgb reads "#rrggbb".
func rgb(hex string) application.RGBA {
	var c color.RGBA
	_, _ = fmt.Sscanf(hex, "#%02x%02x%02x", &c.R, &c.G, &c.B)
	return application.NewRGB(c.R, c.G, c.B)
}

func (h *nativeHost) setTrayTooltip(text string) { h.tray.SetTooltip(text) }

func (h *nativeHost) setTrayLabels(open, quit string) { h.tray.SetMenu(h.trayMenu(open, quit)) }

func (h *nativeHost) setMenuBar(d menubar.Description) {
	if h.menuBar != nil {
		h.menuBar.Set(d)
	}
}

func (h *nativeHost) pickFiles() ([]string, error) {
	dialog := h.app.Dialog.OpenFile().CanChooseFiles(true)
	if !OnAndroid {
		dialog.AttachToWindow(h.win)
	}
	paths, err := dialog.PromptForMultipleSelection()
	if cancelled(err) {
		return nil, nil
	}
	return paths, err
}

func (h *nativeHost) saveFile(name string, data []byte) (bool, error) {
	if OnAndroid {
		return android.SaveFile(name, mimeType(name), data)
	}
	path, err := h.app.Dialog.SaveFile().SetFilename(name).CanCreateDirectories(true).AttachToWindow(h.win).PromptForSingleSelection()
	if path == "" && (err == nil || cancelled(err)) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, writeDownload(path, data)
}

// cancelled tells the user's "no" from a failure of a dialog: on Windows it is
// an error too, of a package Wails keeps to itself.
func cancelled(err error) bool {
	return err != nil && strings.Contains(err.Error(), "cancelled by user")
}

func (h *nativeHost) notify(title, body, tag string) error {
	return h.notifier.notify(title, body, tag)
}

func (h *nativeHost) notificationsAllowed() (bool, error) { return h.notifier.allowed() }

func (h *nativeHost) quit() { h.app.Quit() }

// recordLink writes down the address a test opened, so that a run of the real
// app never opens the browser of who is at the computer.
func recordLink(path, address string) error {
	address, err := openurl.Clean(address)
	if err != nil {
		return err
	}
	return appendLine(path, address)
}

func appendLine(path, line string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = fmt.Fprintln(file, line)
	return err
}

// logLevel is LOWMAIL_LOG: error, warn, info, debug or trace.
func logLevel() slog.Level {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LOWMAIL_LOG"))) {
	case "error":
		return slog.LevelError
	case "info":
		return slog.LevelInfo
	case "debug", "trace":
		return slog.LevelDebug
	}
	return slog.LevelWarn
}

func setUpLog() {
	if !OnAndroid { // There android.Start sent it to logcat.
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel()})))
	}
}

// wailsLogger never goes below warnings: at the debug level Wails writes the
// arguments of every call, passwords included.
func wailsLogger() *slog.Logger {
	if OnAndroid {
		return slog.Default() // Info and above.
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: max(logLevel(), slog.LevelWarn)}))
}

// mimeType goes by the name alone: Android adds an extension to a file whose
// name does not match its type.
func mimeType(name string) string {
	if t, _, err := mime.ParseMediaType(mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))); err == nil {
		return t
	}
	return "application/octet-stream"
}

package desktop

import (
	"context"
	"log/slog"
	"runtime"
	"sync"
	"time"
)

// flushLimit is the longest that quitting waits for the held messages. The
// outboxes give up by themselves a little earlier (120 s); this is for one
// that does not.
const flushLimit = 125 * time.Second

// closeOutboxes sends the messages every account still holds for "undo send",
// all together, and holds no new ones until openOutboxes.
func (a *App) closeOutboxes(ctx context.Context) {
	a.mu.Lock()
	a.outboxClosed = true
	clients := make([]client, 0, len(a.clients))
	for _, c := range a.clients {
		c.SetOutboxOpen(false)
		clients = append(clients, c)
	}
	a.mu.Unlock()
	var sending sync.WaitGroup
	for _, c := range clients {
		sending.Go(func() { c.FlushOutbox(ctx) })
	}
	sent := make(chan struct{})
	go func() {
		sending.Wait()
		close(sent)
	}()
	select {
	case <-sent:
	case <-ctx.Done():
	}
}

// openOutboxes holds messages again (the update did not install).
func (a *App) openOutboxes() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.exiting {
		return
	}
	a.outboxClosed = false
	for _, c := range a.clients {
		c.SetOutboxOpen(true)
	}
}

// flushBeforeExit sends the held messages, once: every call waits for the
// same sending, however many ask to quit meanwhile. It needs nothing from the
// main thread, which may be the one waiting.
func (a *App) flushBeforeExit() {
	a.flushOnce.Do(func() {
		a.mu.Lock()
		a.exiting = true
		a.mu.Unlock()
		go func() {
			defer close(a.flushed)
			ctx, cancel := context.WithTimeout(context.Background(), flushLimit)
			defer cancel()
			a.closeOutboxes(ctx)
			if ctx.Err() != nil {
				slog.Warn("quitting before every held message was sent")
			}
		}()
	})
	<-a.flushed
}

// Quit ends the app: the window goes at once, the messages held for "undo
// send" go out, and then the process ends. It waits, so it is not for the
// main thread.
func (a *App) Quit() {
	a.host.hideWindow()
	a.flushBeforeExit()
	a.host.quit()
}

// mayQuit answers the system's question, on the main thread, when anything
// asked the app to quit. The held messages go first: where the answer can be
// "not yet", the app quits again by itself once they are out. macOS would
// cancel the user's log-off then, so there it waits, as the Tauri builds did.
func (a *App) mayQuit() bool {
	select {
	case <-a.flushed:
		return true
	default:
	}
	if runtime.GOOS == "darwin" {
		a.host.hideWindow()
		a.flushBeforeExit()
		return true
	}
	go a.Quit()
	return false
}

// windowClosing decides what the close button does.
func (a *App) windowClosing() {
	a.mu.Lock()
	hide := a.closeToTray && !a.exiting
	a.mu.Unlock()
	if hide {
		a.host.hideWindow()
	} else {
		a.Quit()
	}
}

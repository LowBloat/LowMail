package service

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// startWatcher watches the inbox of c until the test ends (or stop), with
// more haste than the real thing, and returns when it does.
func startWatcher(t *testing.T, c *Client, change func(w *watcher)) (events <-chan model.MailEvent, stop func()) {
	t.Helper()
	// The watcher reads the counters of these after it selected the inbox.
	must(c.listFolders(t.Context(), false))(t)
	events, unsubscribe := c.Subscribe()
	w := &watcher{
		c: c, idleFor: patience, pollEvery: 5 * time.Millisecond, countsEvery: time.Hour, retry: 10 * time.Millisecond, retryMax: 50 * time.Millisecond,
		counts: map[string]model.FolderCount{},
	}
	if change != nil {
		change(w)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var running sync.WaitGroup
	running.Go(func() { w.run(ctx) })
	stop = sync.OnceFunc(func() {
		cancel()
		running.Wait()
		unsubscribe()
	})
	t.Cleanup(stop)
	waitEvent[model.EventCounts](t, events, nil)
	return events, stop
}

func newMailEvent(t *testing.T, events <-chan model.MailEvent) (e model.EventNewMail, subjects []string) {
	t.Helper()
	e = waitEvent[model.EventNewMail](t, events, nil)
	if e.Folder != inbox {
		t.Errorf("new mail in %q", e.Folder)
	}
	for _, m := range e.Latest {
		subjects = append(subjects, m.Subject)
	}
	return e, subjects
}

func unreadInInbox(t *testing.T, c *Client) uint32 {
	t.Helper()
	q := newestFirst(inbox, 1)
	q.filter = &model.Filter{Unread: true}
	return must(c.list(t.Context(), q))(t).Total
}

func TestWatchAnnouncesNewMail(t *testing.T) {
	c, server := signIn(t)
	before := unreadInInbox(t, c)
	events, _ := startWatcher(t, c, nil)
	server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", "Chegou agora", "w1@example.org"))
	e, subjects := newMailEvent(t, events)
	if !slices.Equal(subjects, []string{"Chegou agora"}) || e.Unread != before+1 {
		t.Errorf("%q, %d unread, were %d", subjects, e.Unread, before)
	}
	// Read already, by a rule of the server or another device.
	server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", "Lida", "w2@example.org"), `\Seen`)
	if e, subjects := newMailEvent(t, events); len(subjects) != 0 || e.Unread != before+1 {
		t.Errorf("%q, %d unread", subjects, e.Unread)
	}
	// Something else changes there.
	if err := otherDevice(t, server).setFlags(t.Context(), inbox, []uint32{listOf(t, c, inbox, 1).Items[0].UID}, flagChange{Flagged: model.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, events, func(e model.EventFolderChanged) bool { return e.Folder == inbox })
}

func TestWatchDescribesTheNewestOnly(t *testing.T) {
	c, server := signIn(t)
	// Between two looks, as after a night without a connection.
	events, _ := startWatcher(t, c, func(w *watcher) { w.polling, w.pollEvery = true, 300*time.Millisecond })
	for _, id := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", "Mensagem "+id, "w"+id+"@example.org"))
	}
	var seen []string
	for !slices.Contains(seen, "Mensagem 7") {
		_, subjects := newMailEvent(t, events)
		if len(subjects) > maxAnnounced || !slices.IsSortedFunc(subjects, func(a, b string) int { return strings.Compare(b, a) }) {
			t.Errorf("announced %q", subjects)
		}
		seen = append(seen, subjects...)
	}
}

func TestWatchCounts(t *testing.T) {
	c, server := signIn(t)
	if err := c.subscribeFolder(t.Context(), "Archive", false); err != nil {
		t.Fatal(err)
	}
	events, _ := startWatcher(t, c, func(w *watcher) { w.idleFor, w.countsEvery = 5*time.Millisecond, 5*time.Millisecond })
	server.Deliver(alice, "Archive", strangerMail("Rui <rui@example.org>", "Arquivada", "w1@example.org"))
	uid := server.Deliver(alice, "Projetos", strangerMail("Rui <rui@example.org>", "Projeto", "w2@example.org"))
	first := waitEvent[model.EventCounts](t, events, nil).Folders
	if len(first) != 1 || first[0].Path != "Projetos" {
		t.Fatalf("%+v", first)
	}
	if err := otherDevice(t, server).setFlags(t.Context(), "Projetos", []uint32{uid}, flagChange{Seen: model.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	want := first[0]
	want.Unread--
	if now := waitEvent[model.EventCounts](t, events, nil).Folders; !slices.Equal(now, []model.FolderCount{want}) {
		t.Errorf("%+v, want %+v", now, want)
	}
}

// A connection lost is replaced, and what arrived in between is announced.
func TestWatchReconnects(t *testing.T) {
	c, server := signIn(t)
	events, _ := startWatcher(t, c, nil)
	for _, subject := range []string{"Primeira", "Segunda", "Terceira"} {
		server.DropConnections()
		server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", subject, subject+"@example.org"))
		if _, subjects := newMailEvent(t, events); !slices.Equal(subjects, []string{subject}) {
			t.Errorf("announced %q, want %q", subjects, subject)
		}
	}
	// With other UIDs nothing is known to be new.
	server.ResetUIDValidity(alice, inbox)
	server.DropConnections()
	waitFor(t, "news after the UIDs changed", func() bool {
		server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", "Quarta", "4@example.org"))
		select {
		case event := <-events:
			e, ok := event.(model.EventNewMail)
			for _, m := range e.Latest {
				if m.Subject != "Quarta" {
					t.Errorf("announced %q", m.Subject)
				}
			}
			return ok
		case <-time.After(20 * time.Millisecond):
			return false
		}
	})
}

func TestWatchTellsWhetherTheServerIsThere(t *testing.T) {
	c, server := signIn(t, withCopy(""))
	events, _ := startWatcher(t, c, nil)
	port := server.IMAPAddr().Port()
	server.Shutdown()
	if e := waitEvent[model.EventConnection](t, events, nil); e.Online || !c.isOffline() {
		t.Error("online without a server")
	}
	startServer(t, func(config *testserver.Config) { config.IMAPPort = port })
	if e := waitEvent[model.EventConnection](t, events, nil); !e.Online || c.isOffline() {
		t.Error("offline with a server")
	}
}

// Nobody hears of a message that the screener took out of the inbox.
func TestWatchScreensFirst(t *testing.T) {
	c, server := signIn(t)
	known := listOf(t, c, inbox, 1).Items[0].From[0].Email
	rpc[screenerSettings](t, c, "screener.setEnabled", `{"enabled": true}`)
	events, _ := startWatcher(t, c, nil)
	server.Deliver(alice, inbox, strangerMail("Outro <outro@example.org>", "De um estranho", "s1@example.org"))
	waitEvent(t, events, func(e model.EventFolderChanged) bool { return e.Folder == "Screener" })
	server.Deliver(alice, inbox, strangerMail("<"+known+">", "De quem escreve sempre", "s2@example.org"))
	if _, subjects := newMailEvent(t, events); !slices.Equal(subjects, []string{"De quem escreve sempre"}) {
		t.Errorf("announced %q", subjects)
	}
}

// Another client of the account screens too, and only that one hears of what
// it moved.
func TestWatchHearsOfMailScreenedElsewhere(t *testing.T) {
	c, server := signIn(t)
	known := listOf(t, c, inbox, 1).Items[0].From[0].Email
	rpc[screenerSettings](t, c, "screener.setEnabled", `{"enabled": true}`)
	events, _ := startWatcher(t, c, nil)
	// One that this client leaves in the inbox, so that the other moves it.
	uid := server.Deliver(alice, inbox, strangerMail("<"+known+">", "Para a outra sessão", "e1@example.org"))
	newMailEvent(t, events)
	must(otherDevice(t, server).moveMessages(t.Context(), inbox, []uint32{uid}, "Screener"))(t)
	// What the interface does when it hears of the folder.
	waitEvent(t, events, func(e model.EventFolderChanged) bool {
		return e.Folder == "Screener" && must(c.folderCounts(t.Context(), []string{e.Folder}))(t)[0].Total == 1
	})
}

// editingProxy stands in front of a server and changes the lines between it
// and its clients.
func editingProxy(t *testing.T, server netip.AddrPort, toServer, toClient func(line string) string) model.Endpoint {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var running sync.WaitGroup
	pass := func(from, to net.Conn, edit func(string) string) {
		defer from.Close()
		defer to.Close()
		lines := bufio.NewReader(from)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			if _, err := to.Write([]byte(edit(line))); err != nil {
				return
			}
		}
	}
	running.Go(func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			conn, err := net.Dial("tcp", server.String())
			if err != nil {
				client.Close()
				continue
			}
			running.Go(func() { pass(client, conn, toServer) })
			running.Go(func() { pass(conn, client, toClient) })
		}
	})
	t.Cleanup(func() {
		l.Close()
		running.Wait()
	})
	return endpoint(l.Addr().(*net.TCPAddr).AddrPort())
}

// A server tells of new mail once, in the answer to whatever it is asked
// next, and IDLE does not say it again. Nor is it forgotten when the
// connection is lost before it was announced.
func TestWatchHearsNewsBetweenIdles(t *testing.T) {
	server := startServer(t)
	deliver := sync.OnceFunc(func() {
		server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", "Entre comandos", "w1@example.org"))
	})
	drop := sync.OnceFunc(server.DropConnections)
	at := editingProxy(t, server.IMAPAddr(), func(line string) string {
		switch {
		case strings.Contains(line, " STATUS "):
			// The counters of the watcher: folders are listed without.
			deliver()
		case strings.Contains(line, "UNSEEN UNDELETED"):
			// It knows of the message, but has not told anybody.
			drop()
		}
		return line
	}, func(line string) string { return line })
	c := open(t, options(t, server, alice, func(o *Options) { o.Account.IMAP = at }))
	events, _ := startWatcher(t, c, nil)
	if _, subjects := newMailEvent(t, events); !slices.Equal(subjects, []string{"Entre comandos"}) {
		t.Errorf("announced %q", subjects)
	}
}

// Some servers announce IDLE and refuse it, or keep UIDNEXT to themselves.
func TestWatchPollsWhenIdleIsRefused(t *testing.T) {
	server := startServer(t)
	refused := make(chan struct{}, 100)
	at := editingProxy(t, server.IMAPAddr(),
		func(line string) string {
			if tag, ok := strings.CutSuffix(line, " IDLE\r\n"); ok {
				refused <- struct{}{}
				return tag + " UNKNOWN\r\n"
			}
			return line
		},
		func(line string) string {
			if strings.HasPrefix(line, "* OK [UIDNEXT ") {
				return ""
			}
			return line
		})
	c := open(t, options(t, server, alice, func(o *Options) { o.Account.IMAP = at }))
	events, stop := startWatcher(t, c, nil)
	for _, subject := range []string{"Primeira", "Segunda"} {
		server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", subject, subject+"@example.org"))
		if _, subjects := newMailEvent(t, events); !slices.Equal(subjects, []string{subject}) {
			t.Errorf("announced %q, want %q", subjects, subject)
		}
	}
	// Whoever polls does not know whether something else changed.
	waitEvent(t, events, func(e model.EventFolderChanged) bool { return e.Folder == inbox })
	stop()
	if len(refused) != 1 {
		t.Errorf("tried IDLE %d times", len(refused))
	}
}

func TestWatchEndsWithTheClient(t *testing.T) {
	c, server := signIn(t)
	must(c.listFolders(t.Context(), false))(t)
	events, cancel := c.Subscribe()
	defer cancel()
	c.StartWatching()
	c.StartWatching()
	waitEvent[model.EventCounts](t, events, nil)
	server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", "Uma vez", "w1@example.org"))
	newMailEvent(t, events)
	c.Close()
	for event := range events {
		if e, ok := event.(model.EventNewMail); ok {
			t.Errorf("announced twice: %+v", e)
		}
	}
	server.Shutdown()
	noGoroutines(t)
}

// A message that the server cannot describe is tried once more, and then no
// longer stands in the way of those after it.
func TestWatchGoesOnAfterAMessageItCannotRead(t *testing.T) {
	server := startServer(t)
	broken := server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", "Antes", "w0@example.org")) + 1
	var tried atomic.Int32
	at := editingProxy(t, server.IMAPAddr(), func(line string) string {
		tag, fetch, _ := strings.Cut(line, " ")
		if strings.HasPrefix(fetch, fmt.Sprintf("UID FETCH %d", broken)) {
			tried.Add(1)
			return tag + " UNKNOWN\r\n"
		}
		return line
	}, func(line string) string { return line })
	c := open(t, options(t, server, alice, func(o *Options) { o.Account.IMAP = at }))
	events, _ := startWatcher(t, c, nil)
	if uid := server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", "Quebrada", "w1@example.org")); uid != broken {
		t.Fatalf("UID %d, want %d", uid, broken)
	}
	// Its list changed, that much is known.
	waitEvent(t, events, func(e model.EventFolderChanged) bool { return e.Folder == inbox })
	server.Deliver(alice, inbox, strangerMail("Rui <rui@example.org>", "Depois", "w2@example.org"))
	if _, subjects := newMailEvent(t, events); !slices.Equal(subjects, []string{"Depois"}) || tried.Load() != 2 {
		t.Errorf("announced %q after %d tries", subjects, tried.Load())
	}
}

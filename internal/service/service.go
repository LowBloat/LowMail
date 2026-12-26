// Package service is the mail client of one signed-in account: everything the
// interface can ask, over the protocol packages, the store and the local copy
// of the mail. The web server and the desktop app both run on it.
//
// The shells use the exported methods, and the interface everything else
// through Dispatch. This file has the client itself: how it opens and closes,
// what it holds and how work is run on a connection. Each area of the
// interface has a file of its own.
package service

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/LowBloat/LowMail/internal/ai"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/envelope"
	"github.com/LowBloat/LowMail/internal/events"
	"github.com/LowBloat/LowMail/internal/followup"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/outbox"
	"github.com/LowBloat/LowMail/internal/pgp"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/smtp"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/threads"
)

const (
	// eventBacklog is how many events a subscriber can fall behind.
	eventBacklog = 64
	// closeLimit is the longest Close waits for messages being sent, held
	// and scheduled ones together.
	closeLimit = outbox.FlushTimeout
	// closeGrace is how long the calls under way may still take when the
	// client closes.
	closeGrace = 3 * time.Second
)

// errClosed is what calls to a client that was closed meanwhile get.
var errClosed = apperr.New(apperr.SessionExpired, "The account was closed.")

// Options say which account to open and what the shell allows.
type Options struct {
	Account     model.AccountConfig
	Credentials oauth.Credentials
	Store       *store.Store
	// Owner is the key of the account's data in the store: the account id on
	// the desktop, the e-mail address on a web server.
	Owner    string
	PoolSize int
	// Cache allows a local copy of the mail; nil: none.
	Cache *cache.Policy
	// AI and DAV are what the shell allows of the assistant, and of calendars
	// and contacts.
	AI  ai.Policy
	DAV dav.Policy
}

// AccountInfo is what the interface shows of the signed-in account.
type AccountInfo struct {
	ID           string   `json:"id"`
	Email        string   `json:"email"`
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
	Filters      bool     `json:"filters"`
}

// File is an attachment ready to be saved or sent to a browser.
type File struct {
	Name        string
	ContentType string
	Data        []byte
}

// Client is a signed-in account. Its methods may be called from any goroutine.
//
// Every part of the state guards itself, and no lock is held while a server
// is asked, but the turn to write the local copy (localCopy.turn).
type Client struct {
	owner string
	store *store.Store
	pool  *imap.Pool
	bus   *events.Bus[model.MailEvent]

	// folders is the folder list as last seen; nil: not known. A list is
	// never changed once it is here, only replaced.
	folders atomic.Pointer[imap.FolderList]
	// threads are the conversations of the folders listed grouped.
	threads threads.Cache
	// noServerThreads: group conversations here even when the server offers
	// THREAD. Only tests set it, right after SignIn.
	noServerThreads bool
	raws            rawCache
	uploads         uploads
	copy            localCopy

	// outbox holds messages before they go out ("undo send"), in memory.
	outbox *outbox.Outbox
	// scheduled and followUps are in the store; wake makes the timer loop
	// look at them, and at the snoozed messages, now.
	scheduled *scheduled.Scheduled
	followUps *followup.FollowUps
	wake      scheduled.Wake
	timers    *scheduled.Loop

	// keyring has the unlocked OpenPGP keys, in memory only.
	keyring   pgp.Keyring
	assistant assistant
	dav       davState
	// guard is what addresses from messages may be reached (one-click
	// unsubscribe). Only tests loosen it, right after SignIn.
	guard netx.Guard

	// ctx ends when the client closes, after the held messages went out.
	ctx    context.Context
	cancel context.CancelCauseFunc
	// running are the goroutines started with spawn.
	running sync.WaitGroup
	// calls are those of the shells under way, and sending the work that
	// Close lets finish (mustFinish).
	calls, sending work
	closeOnce      sync.Once

	mu       sync.Mutex
	closing  bool // no spawn any more
	watching bool
}

// SignIn opens the account (the first connection checks the credentials). ctx
// limits the sign-in only; the client lives until Close.
//
// When the server cannot be reached and the shell allows it, an account that
// has a local copy opens from that.
func SignIn(ctx context.Context, o Options) (*Client, error) {
	pool := imap.NewPool(o.Account, o.Credentials, o.PoolSize)
	// Connections enable mod-sequences from the first one on; the copy itself
	// is only opened once the password was accepted (or, offline, for an
	// account allowed to open without it), so no file is made for a name
	// typed at a failed sign-in.
	wanted := o.Cache != nil && cacheWanted(o.Store, o.Owner, *o.Cache)
	pool.SetModSeq(wanted)
	var local *cache.Cache
	conn, err := pool.Get(ctx, false)
	offline := err != nil
	switch {
	case !offline:
		conn.Release()
		if wanted {
			local = openCache(o.Store, o.Owner, *o.Cache)
		}
	case wanted && apperr.Is(err, apperr.Network) && !errors.Is(ctx.Err(), context.Canceled):
		local = openOffline(o.Store, o.Owner, *o.Cache)
	}
	if offline && local == nil {
		pool.Close()
		return nil, err
	}
	pool.SetModSeq(local != nil)

	c := &Client{
		owner:     o.Owner,
		store:     o.Store,
		pool:      pool,
		bus:       events.NewBus[model.MailEvent](eventBacklog),
		wake:      scheduled.NewWake(),
		assistant: assistant{policy: o.AI},
		dav:       davState{policy: o.DAV, wake: scheduled.NewWake()},
	}
	c.copy.open(o.Cache, local, offline)
	c.ctx, c.cancel = context.WithCancelCause(context.Background())
	back := callbacks{c}
	c.outbox = outbox.New(back, c.bus)
	c.scheduled = scheduled.New(o.Store, o.Owner, back, c.bus, c.wake)
	c.followUps = followup.New(o.Store, o.Owner, back, c.bus, c.wake)
	c.startDAV()
	// Last: overdue work runs at once, and needs all of the client.
	c.timers = scheduled.Start(c, c.wake)
	return c, nil
}

// openOffline opens the copy of an account whose server cannot be reached;
// nil when it may not, or has nothing to show.
func openOffline(db *store.Store, owner string, policy cache.Policy) *cache.Cache {
	if !policy.OfflineStart || policy.Dir == "" {
		return nil
	}
	if _, err := os.Stat(cache.FileFor(policy.Dir, owner)); err != nil {
		return nil
	}
	local := openCache(db, owner, policy)
	if local != nil && !hasFolders(local) {
		local.Close()
		return nil
	}
	return local
}

// TestAccount signs in to the account's servers and out again.
func TestAccount(ctx context.Context, account model.AccountConfig, credentials oauth.Credentials) error {
	conn, err := imap.Open(ctx, account, credentials)
	if err != nil {
		return err
	}
	conn.Logout()
	if err := smtp.Test(ctx, &account, credentials); err != nil {
		e := *apperr.From(err)
		e.Message = "Incoming mail works, but the outgoing server failed: " + e.Message
		return &e
	}
	return nil
}

// Close signs out: held messages go out first, then the connections close.
// Scheduled messages and snoozed ones stay in the store for the next sign-in.
// Calling it again waits for the first call.
func (c *Client) Close() { c.closeOnce.Do(c.close) }

func (c *Client) close() {
	c.mu.Lock()
	c.closing = true
	c.mu.Unlock()

	c.timers.Stop()
	c.assistant.close()
	c.dav.close()
	limit, cancel := context.WithTimeout(context.Background(), closeLimit)
	defer cancel()
	c.outbox.Close(limit)
	select {
	case <-c.timers.Done():
	case <-limit.Done():
	}
	c.sending.wait(limit)
	// Those messages were signed with the keys still unlocked.
	c.keyring.LockAll()

	grace, cancel := context.WithTimeout(context.Background(), closeGrace)
	defer cancel()
	c.calls.wait(grace)
	c.cancel(errClosed)
	c.running.Wait()
	c.pool.Close()
	c.closeCopy()
	c.bus.Close()
}

// Dispatch answers one request of the interface: the RPC method and its
// parameters as JSON. The result is ready to be encoded as JSON.
func (c *Client) Dispatch(ctx context.Context, method string, params jsontext.Value) (any, error) {
	return c.call(ctx, func(ctx context.Context) (any, error) { return c.dispatch(ctx, method, params) })
}

// Account is the account as it signed in.
func (c *Client) Account() model.AccountConfig { return c.pool.Account() }

// Owner is the key of the account's data in the store.
func (c *Client) Owner() string { return c.owner }

// Store is where the account's data is.
func (c *Client) Store() *store.Store { return c.store }

// Credentials are how the account signs in.
func (c *Client) Credentials() oauth.Credentials { return c.pool.Credentials() }

// Info is what the interface shows of the account.
func (c *Client) Info() AccountInfo {
	a := c.Account()
	info := AccountInfo{ID: a.ID, Email: a.Email, Name: a.Name, Filters: a.Sieve != nil}
	if caps, known := c.pool.Caps(); known {
		info.Capabilities = caps.List()
	}
	return info
}

// Subscribe returns the account's events from now on; the channel closes when
// cancel is called or the client closes.
func (c *Client) Subscribe() (events <-chan model.MailEvent, cancel func()) { return c.bus.Subscribe() }

// StartWatching watches the inbox for new mail; later calls do nothing.
func (c *Client) StartWatching() {
	c.mu.Lock()
	first := !c.watching
	c.watching = true
	c.mu.Unlock()
	if first {
		c.spawn(c.watch)
	}
}

// SetOutboxOpen says whether messages may be held for "undo send". While it
// is closed new ones are refused, so that nothing waits when the app quits or
// installs an update; those held already are not touched.
func (c *Client) SetOutboxOpen(open bool) { c.outbox.SetOpen(open) }

// FlushOutbox sends the held messages now and waits for them.
func (c *Client) FlushOutbox(ctx context.Context) { c.outbox.Flush(ctx) }

// AddUpload keeps a file for a message being written. The client keeps data,
// which must not change any more.
func (c *Client) AddUpload(filename, contentType string, data []byte) (model.Upload, error) {
	return c.uploads.add(filename, contentType, data)
}

// Attachment is one part of a message, decoded.
func (c *Client) Attachment(ctx context.Context, folder string, uid uint32, part string) (File, error) {
	return c.call(ctx, func(ctx context.Context) (File, error) { return c.attachment(ctx, folder, uid, part) })
}

// Raw is the source of a message. It is shared: it must not be changed.
func (c *Client) Raw(ctx context.Context, folder string, uid uint32) ([]byte, error) {
	return c.call(ctx, func(ctx context.Context) ([]byte, error) { return c.raw(ctx, folder, uid) })
}

// EMLName is the name to save a message's source under.
func EMLName(raw []byte) string {
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) || unicode.IsControl(r) {
			return '_'
		}
		return r
	}, envelope.Subject(raw)))
	if name == "" {
		name = "message"
	}
	return name + ".eml"
}

// emit tells everyone listening.
func (c *Client) emit(event model.MailEvent) { c.bus.Emit(event) }

// RunDue does the timed work due at now: scheduled messages, snoozed ones and
// follow-up reminders (see scheduled.Timers).
func (c *Client) RunDue(ctx context.Context, now int64) (next int64) {
	next = c.scheduled.RunDue(ctx, now)
	next = min(next, c.wakeSnoozed(ctx, now))
	return min(next, c.followUps.RunDue(ctx, now))
}

// callbacks is what the outbox, the scheduled messages and the reminders ask
// of the client.
type callbacks struct{ c *Client }

func (b callbacks) DeliverHeld(ctx context.Context, draft model.Draft, saveCopy bool) (model.SendResult, *model.Draft, error) {
	return b.c.deliverHeld(ctx, draft, saveCopy)
}

func (b callbacks) SendResolved(ctx context.Context, draft model.Draft, files []model.ResolvedAttachment, saveCopy bool) (model.SendResult, error) {
	return b.c.sendResolved(ctx, draft, files, saveCopy)
}

func (b callbacks) HasReply(ctx context.Context, r *store.FollowUpRecord) (bool, error) {
	return b.c.hasReply(ctx, r)
}

// attempts says how often work on a connection may be tried.
type attempts int

const (
	// once is for what must not be done twice (moving, storing a message): a
	// connection that lay idle is checked before, and a failure is final.
	once attempts = 1
	// twice is for what can be repeated (reading, setting flags): when the
	// connection turns out to be lost, it runs again on another one.
	twice attempts = 2
)

// withConn runs work on a connection of the pool, for at most
// imap.CommandTimeout. The connection is work's alone until it returns: it
// must not keep it, nor call anything that takes another one (with a pool of
// one that would wait for ever). Nor may it take the turn of the local copy;
// see lockCopy.
//
// Work tried twice starts from the beginning, so it must not add to
// variables of its caller.
func (c *Client) withConn[T any](ctx context.Context, times attempts, work func(ctx context.Context, conn *imap.Conn) (T, error)) (T, error) {
	for attempt := attempts(1); ; attempt++ {
		result, connected, err := c.onConn(ctx, times == once || attempt > 1, work)
		if err == nil {
			return result, nil
		}
		if connected && attempt < times && apperr.IsConnection(err) && ctx.Err() == nil {
			continue
		}
		return *new(T), err
	}
}

// doConn is withConn for work without a result.
func (c *Client) doConn(ctx context.Context, times attempts, work func(ctx context.Context, conn *imap.Conn) error) error {
	_, err := c.withConn(ctx, times, func(ctx context.Context, conn *imap.Conn) (struct{}, error) {
		return struct{}{}, work(ctx, conn)
	})
	return err
}

// onConn is one attempt of withConn; connected is false when there was no
// connection to try it on.
func (c *Client) onConn[T any](ctx context.Context, careful bool, work func(context.Context, *imap.Conn) (T, error)) (result T, connected bool, err error) {
	lent, err := c.pool.Get(ctx, careful)
	if err != nil {
		return result, false, err
	}
	defer lent.Release()
	ctx, cancel := context.WithTimeout(ctx, imap.CommandTimeout)
	defer cancel()
	result, err = work(ctx, lent.Conn)
	if apperr.IsConnection(err) {
		lent.Close()
	}
	return result, true, err
}

// call runs a call of a shell: it ends with the caller's context, and when
// the client closes.
func (c *Client) call[T any](ctx context.Context, run func(ctx context.Context) (T, error)) (T, error) {
	defer c.calls.begin()()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(c.ctx, func() { cancel(errClosed) })()
	if c.ctx.Err() != nil {
		return *new(T), errClosed
	}
	result, err := run(ctx)
	if err != nil {
		if context.Cause(ctx) == errClosed && apperr.IsConnection(err) {
			err = errClosed
		}
		return *new(T), err
	}
	return result, nil
}

// spawn runs work in a goroutine of the client. Its context ends when the
// client closes, and Close waits for it. False: the client is closing.
func (c *Client) spawn(work func(ctx context.Context)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return false
	}
	c.running.Go(func() { work(c.ctx) })
	return true
}

// mustFinish is for work that must not stop halfway, such as a message on its
// way to the server: the context it returns ends neither with ctx nor with
// the client, and Close waits for done, for some time.
func (c *Client) mustFinish(ctx context.Context) (_ context.Context, done func()) {
	return context.WithoutCancel(ctx), c.sending.begin()
}

// work counts work under way. Unlike with a sync.WaitGroup, waiting has a
// limit and more may begin meanwhile. The zero value is ready to use.
type work struct {
	mu   sync.Mutex
	n    int
	idle chan struct{} // closes when n is 0 again
}

func (w *work) begin() (end func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.n == 0 {
		w.idle = make(chan struct{})
	}
	w.n++
	return sync.OnceFunc(func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.n--; w.n == 0 {
			close(w.idle)
		}
	})
}

// wait until nothing is under way or ctx ends.
func (w *work) wait(ctx context.Context) {
	w.mu.Lock()
	n, idle := w.n, w.idle
	w.mu.Unlock()
	if n == 0 {
		return
	}
	select {
	case <-idle:
	case <-ctx.Done():
	}
}

// errMissing is for what is not written yet.
var errMissing = apperr.NewInternal("Not implemented.")

// nowMS is the time as the store and the interface have it: milliseconds
// since the epoch.
func nowMS() int64 { return time.Now().UnixMilli() }

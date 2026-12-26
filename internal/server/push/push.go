// Package push is Web Push (RFC 8030, 8291, 8292): new-mail notifications
// for browsers whose tab is closed.
//
// Browsers subscribe through /api/push/*; the subscriptions (one per
// browser, several per user) and the server's VAPID key are kept in the data
// folder's database. When the new-mail watcher of a signed-in session sees
// new unread mail, every browser the user subscribed gets an encrypted push.
// The server only watches while it holds the password, inside a session, so
// pushes stop when the session ends (sign-out, or LOWMAIL_SESSION_MINUTES
// after the last open tab went away).
//
// Endpoints and keys are capabilities: they are never logged (only the push
// service's host is).
package push

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

const (
	// maxPerUser browsers; subscribing one more drops the oldest.
	maxPerUser  = 20
	maxEndpoint = 2048
	maxString   = 120
	// ttl is how long the push service keeps a push for a browser that is
	// offline.
	ttl            = 12 * time.Hour
	timeout        = 15 * time.Second
	connectTimeout = 8 * time.Second
	// dedupeFor: several sessions of one user watch the same inbox, and a
	// message is pushed once within this time.
	dedupeFor = 10 * time.Minute
	// tag of the notification, so a push replaces the page's own
	// notification of the same mail instead of showing twice.
	tag = "lowmail-new"
	// followUpTag is the tag of follow-up reminders, followed by the
	// reminder's id.
	followUpTag = "lowmail-followup"
)

const schema = `
CREATE TABLE IF NOT EXISTS push_subscriptions (
    endpoint TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    p256dh TEXT NOT NULL,
    auth TEXT NOT NULL,
    strings TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS push_subscriptions_owner ON push_subscriptions (owner);
CREATE TABLE IF NOT EXISTS push_vapid (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    pkcs8 BLOB NOT NULL,
    created_at INTEGER NOT NULL
);
`

// Strings are the words of a notification, in the language of the page that
// subscribed (the server has no translations of its own).
type Strings struct {
	// One is the title of one new message without its sender.
	One string `json:"one"`
	// Many is the title of several new messages; {n} is the count.
	Many      string `json:"many"`
	NoSubject string `json:"noSubject"`
	// FollowUp is the title of a follow-up reminder that came due;
	// subscriptions from before reminders existed get the default.
	FollowUp string `json:"followUp"`
}

func defaultStrings() Strings {
	return Strings{One: "New message", Many: "{n} new messages", NoSubject: "(no subject)", FollowUp: "Follow up"}
}

func (s *Strings) UnmarshalJSON(b []byte) error {
	var in struct {
		One       *string `json:"one"`
		Many      *string `json:"many"`
		NoSubject *string `json:"noSubject"`
		FollowUp  *string `json:"followUp"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	out := defaultStrings()
	for _, f := range []struct {
		name string
		from *string
		to   *string
	}{{"one", in.One, &out.One}, {"many", in.Many, &out.Many}, {"noSubject", in.NoSubject, &out.NoSubject}} {
		if f.from == nil {
			return missingField(f.name)
		}
		*f.to = *f.from
	}
	if in.FollowUp != nil {
		out.FollowUp = *in.FollowUp
	}
	*s = out
	return nil
}

func missingField(name string) error { return fmt.Errorf("missing field `%s`", name) }

// Subscription is a browser's PushSubscription.toJSON(), plus the words to
// use.
type Subscription struct {
	Endpoint string
	P256DH   string
	Auth     string
	// Strings is nil when the browser renewed its subscription without the
	// page: the words of the one it replaces stay.
	Strings *Strings
	// Replaces is the subscription this one replaces (the browser renewed
	// it), empty for none.
	Replaces string
}

func (s *Subscription) UnmarshalJSON(b []byte) error {
	var in struct {
		Endpoint *string `json:"endpoint"`
		Keys     *struct {
			P256DH *string `json:"p256dh"`
			Auth   *string `json:"auth"`
		} `json:"keys"`
		Strings  *Strings `json:"strings"`
		Replaces *string  `json:"replaces"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	switch {
	case in.Endpoint == nil:
		return missingField("endpoint")
	case in.Keys == nil:
		return missingField("keys")
	case in.Keys.P256DH == nil:
		return missingField("p256dh")
	case in.Keys.Auth == nil:
		return missingField("auth")
	}
	*s = Subscription{*in.Endpoint, *in.Keys.P256DH, *in.Keys.Auth, in.Strings, model.Str(in.Replaces)}
	return nil
}

// Client is what following a signed-in session takes; *service.Client is
// one.
type Client interface {
	Owner() string
	Store() *store.Store
	Subscribe() (events <-chan model.MailEvent, cancel func())
	StartWatching()
}

// browser is a stored subscription.
type browser struct {
	endpoint     string
	p256dh, auth []byte
	strings      Strings
}

// pushed is a message pushed lately.
type pushed struct {
	folder string
	uid    uint32
	at     time.Time
}

// Sender keeps the subscriptions and sends the pushes. Its methods may be
// called from any goroutine.
type Sender struct {
	db    *sqlite.DB
	vapid *vapid
	// contact is the "sub" claim: who push services can contact about this
	// server.
	contact string
	guard   netx.Guard
	http    *http.Client

	// ctx ends at Close, with the pushes on their way.
	ctx       context.Context
	stop      context.CancelFunc
	mu        sync.Mutex
	closed    bool
	followers sync.WaitGroup
	// recent are the messages pushed lately, per user.
	recent map[string][]pushed
}

// Open opens the push tables in the database at path (the store's own file)
// and loads the VAPID key, creating it on first use. guard says where
// subscriptions may point: netx.Strict, public HTTPS servers, for real ones.
func Open(path, contact string, guard netx.Guard) (*Sender, error) {
	db, err := sqlite.Open(path, sqlite.Options{})
	if err != nil {
		return nil, fmt.Errorf("opening the database for push: %w", err)
	}
	key, err := loadKey(db)
	if err != nil {
		db.Close()
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	return &Sender{
		db:      db,
		vapid:   key,
		contact: contact,
		guard:   guard,
		http: netx.NewHTTPClient(netx.HTTPOptions{
			Timeout:            timeout,
			ConnectTimeout:     connectTimeout,
			UserAgent:          netx.UserAgent,
			AllowPrivate:       guard.AllowPrivate,
			AcceptInvalidCerts: guard.AcceptInvalidCerts,
		}),
		ctx:    ctx,
		stop:   stop,
		recent: map[string][]pushed{},
	}, nil
}

func loadKey(db *sqlite.DB) (key *vapid, err error) {
	const stored = "SELECT pkcs8 FROM push_vapid WHERE id = 1"
	blob := func(r sqlite.Row) []byte { return r.Blob(0) }
	err = db.Do(func(c *sqlite.Conn) error {
		if err := c.Script(schema); err != nil {
			return fmt.Errorf("creating the push tables: %w", err)
		}
		pkcs8, ok, err := c.First(blob, stored)
		if err != nil {
			return err
		}
		if !ok {
			fresh, err := newVapid()
			if err != nil {
				return err
			}
			// Another process may have made one meanwhile: the stored one wins.
			_, err = c.Exec("INSERT OR IGNORE INTO push_vapid (id, pkcs8, created_at) VALUES (1, ?1, ?2)", fresh.pkcs8, time.Now().Unix())
			if err != nil {
				return err
			}
			if pkcs8, _, err = c.First(blob, stored); err != nil {
				return err
			}
		}
		key, err = parseVapid(pkcs8)
		return err
	})
	return key, err
}

// Close drops the pushes on their way, waits for the followers to end and
// closes the database.
func (s *Sender) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop()
	s.followers.Wait()
	s.http.CloseIdleConnections()
	return s.db.Close()
}

// PublicKey is the applicationServerKey browsers subscribe with.
func (s *Sender) PublicKey() string { return s.vapid.public }

func (s *Sender) checkEndpoint(endpoint string) (*url.URL, error) {
	bad := apperr.NewInvalid("This browser's push address is not valid.")
	if len(endpoint) > maxEndpoint || strings.Contains(endpoint, "#") {
		return nil, bad
	}
	u, err := netx.ParseURL(endpoint)
	if err != nil || s.guard.CheckURL(u) != nil {
		return nil, bad
	}
	// Push services listen on the HTTPS port; other ports are refused so a
	// subscription cannot aim the server at other services.
	if u.Port() != "" && !s.guard.AllowPrivate {
		return nil, bad
	}
	return u, nil
}

// decodeKey reads a key of a subscription, padded or not; nil when it is not
// base64url.
func decodeKey(value string) []byte {
	key, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimRight(strings.TrimSpace(value), "="))
	if err != nil {
		return nil
	}
	return key
}

func clip(text string, limit int) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit-1]) + "…"
}

// Subscribe adds or renews a browser's subscription for owner. A browser has
// one subscription per site, so one that belonged to someone else who signed
// in on it before now belongs to owner.
func (s *Sender) Subscribe(owner string, sub Subscription) error {
	if _, err := s.checkEndpoint(sub.Endpoint); err != nil {
		return err
	}
	p256dh, auth := decodeKey(sub.P256DH), decodeKey(sub.Auth)
	if !validPublicKey(p256dh) || len(auth) != authSecretLen {
		return apperr.NewInvalid("This browser's push keys are not valid.")
	}
	return storeError(s.db.Tx(func(c *sqlite.Conn) error {
		words := defaultStrings()
		if sub.Replaces != "" && sub.Replaces != sub.Endpoint {
			old, ok, err := c.First(sqlite.Text, "SELECT strings FROM push_subscriptions WHERE endpoint = ?1 AND owner = ?2", sub.Replaces, owner)
			if err != nil {
				return err
			}
			if ok {
				if kept, ok := sqlite.Decode[Strings](old); ok {
					words = kept
				}
				if _, err := c.Exec("DELETE FROM push_subscriptions WHERE endpoint = ?1", sub.Replaces); err != nil {
					return err
				}
			}
		}
		if w := sub.Strings; w != nil {
			words = Strings{clip(w.One, maxString), clip(w.Many, maxString), clip(w.NoSubject, maxString), clip(w.FollowUp, maxString)}
		}
		text, err := sqlite.Encode(words)
		if err != nil {
			return err
		}
		_, err = c.Exec(`INSERT INTO push_subscriptions (endpoint, owner, p256dh, auth, strings, created_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6)
			ON CONFLICT (endpoint) DO UPDATE SET owner = excluded.owner, p256dh = excluded.p256dh, auth = excluded.auth,
			strings = excluded.strings, created_at = excluded.created_at`,
			sub.Endpoint, owner, b64.EncodeToString(p256dh), b64.EncodeToString(auth), text, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		// Keep the newest ones.
		_, err = c.Exec(`DELETE FROM push_subscriptions WHERE owner = ?1 AND endpoint NOT IN
			(SELECT endpoint FROM push_subscriptions WHERE owner = ?1 ORDER BY created_at DESC, rowid DESC LIMIT ?2)`, owner, maxPerUser)
		return err
	}))
}

// Unsubscribe forgets a browser's subscription, whoever it belonged to:
// knowing the endpoint means holding that browser.
func (s *Sender) Unsubscribe(endpoint string) error {
	return storeError(s.db.Do(func(c *sqlite.Conn) error {
		_, err := c.Exec("DELETE FROM push_subscriptions WHERE endpoint = ?1", endpoint)
		return err
	}))
}

// Subscribed reports whether this browser's subscription is owner's.
func (s *Sender) Subscribed(owner, endpoint string) (found bool, err error) {
	err = s.db.Do(func(c *sqlite.Conn) error {
		_, found, err = c.First(sqlite.Int64, "SELECT 1 FROM push_subscriptions WHERE endpoint = ?1 AND owner = ?2", endpoint, owner)
		return err
	})
	return found, storeError(err)
}

// Count is how many browsers owner subscribed.
func (s *Sender) Count(owner string) int {
	var n int64
	s.db.Do(func(c *sqlite.Conn) (err error) {
		n, _, err = c.First(sqlite.Int64, "SELECT COUNT(*) FROM push_subscriptions WHERE owner = ?1", owner)
		return err
	})
	return int(n)
}

func (s *Sender) browsers(owner string) []browser {
	var out []browser
	err := s.db.Do(func(c *sqlite.Conn) error {
		rows, err := c.All(func(r sqlite.Row) browser {
			words, ok := sqlite.Decode[Strings](r.Text(3))
			if !ok {
				words = defaultStrings()
			}
			return browser{r.Text(0), decodeKey(r.Text(1)), decodeKey(r.Text(2)), words}
		}, "SELECT endpoint, p256dh, auth, strings FROM push_subscriptions WHERE owner = ?1", owner)
		out = rows
		return err
	})
	if err != nil && s.ctx.Err() == nil {
		slog.Warn("could not read the push subscriptions", "error", err)
	}
	return out
}

func storeError(err error) error {
	return sqlite.AppError(err, "Could not save the notification settings.")
}

// Follow pushes the new mail of a signed-in session, until its events end. A
// user with subscriptions gets the inbox watched from sign-in, without a
// tab.
func (s *Sender) Follow(client Client) {
	owner, data := client.Owner(), client.Store()
	events, cancel := client.Subscribe()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		return
	}
	s.followers.Go(func() {
		defer cancel()
		for {
			select {
			case event, ok := <-events:
				if !ok {
					return
				}
				s.handle(data, owner, event)
			case <-s.ctx.Done():
				return
			}
		}
	})
	s.mu.Unlock()
	if s.Count(owner) > 0 {
		client.StartWatching()
	}
}

func (s *Sender) handle(data *store.Store, owner string, event model.MailEvent) {
	defer func() {
		// One bad event must not end the server, nor the pushes of this
		// session.
		if r := recover(); r != nil {
			slog.Error("panic while sending pushes", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	switch e := event.(type) {
	case model.EventNewMail:
		s.newMail(data, owner, e)
	case model.EventFollowUpDue:
		// The engine claims each reminder before it says so: it is pushed
		// once.
		if browsers := s.browsers(owner); len(browsers) > 0 {
			preview := previews(data, owner)
			s.deliverAll(browsers, func(words Strings) notification { return followUpNotification(owner, e, preview, words) })
		}
	}
}

func (s *Sender) newMail(data *store.Store, owner string, e model.EventNewMail) {
	if len(e.Latest) == 0 {
		return
	}
	browsers := s.browsers(owner)
	if len(browsers) == 0 {
		return
	}
	fresh := s.unseen(owner, e.Folder, e.Latest)
	if len(fresh) == 0 {
		return
	}
	preview := previews(data, owner)
	s.deliverAll(browsers, func(words Strings) notification { return mailNotification(owner, e.Folder, fresh, preview, words) })
}

// previews reports whether the user's settings let the sender and the
// subject leave the server (they do unless turned off).
func previews(data *store.Store, owner string) bool {
	settings, _, err := data.Value[struct {
		PushPreview jsontext.Value `json:"pushPreview"`
	}](owner, "settings")
	return err == nil && string(settings.PushPreview) != "false"
}

// unseen are the messages of latest not pushed yet (another session of the
// same user may have seen them first).
func (s *Sender) unseen(owner, folder string, latest []model.MessageSummary) (fresh []model.MessageSummary) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for user, list := range s.recent {
		list = slices.DeleteFunc(list, func(p pushed) bool { return now.Sub(p.at) >= dedupeFor })
		if len(list) == 0 {
			delete(s.recent, user)
		} else {
			s.recent[user] = list
		}
	}
	list := s.recent[owner]
	for _, m := range latest {
		if !slices.ContainsFunc(list, func(p pushed) bool { return p.folder == folder && p.uid == m.UID }) {
			fresh = append(fresh, m)
		}
	}
	for _, m := range fresh {
		list = append(list, pushed{folder, m.UID, now})
	}
	if len(list) > 0 {
		s.recent[owner] = list
	}
	return fresh
}

// deliverAll sends a notification, in each browser's words, forgetting the
// browsers the push service says are gone.
func (s *Sender) deliverAll(browsers []browser, compose func(Strings) notification) {
	var sending sync.WaitGroup
	for _, b := range browsers {
		body, err := json.Marshal(compose(b.strings), jsontext.AllowInvalidUTF8(true))
		if err != nil {
			slog.Warn("could not write a push", "error", err)
			continue
		}
		sending.Go(func() {
			if s.deliver(b, body) {
				s.Unsubscribe(b.endpoint)
			}
		})
	}
	sending.Wait()
}

// deliver sends one push; gone when the subscription is of no more use.
func (s *Sender) deliver(b browser, payload []byte) (gone bool) {
	u, err := s.checkEndpoint(b.endpoint)
	if err != nil {
		return true
	}
	host := u.Hostname()
	body, err := encrypt(payload, b.p256dh, b.auth)
	if err != nil {
		slog.Warn("could not encrypt a push", "push_host", host, "error", err)
		return errors.Is(err, errBadKey)
	}
	authorization, err := s.vapid.authorization(u.Scheme+"://"+u.Host, s.contact, time.Now())
	if err != nil {
		slog.Warn("could not sign a push", "error", err)
		return false
	}
	req := (&http.Request{Method: http.MethodPost, URL: u, Host: u.Host, Header: http.Header{
		"TTL":     {strconv.Itoa(int(ttl.Seconds()))},
		"Urgency": {"normal"},
		// Pushes waiting for an offline browser collapse into the last one.
		"Topic":            {"newmail"},
		"Content-Encoding": {"aes128gcm"},
		"Content-Type":     {"application/octet-stream"},
		"Authorization":    {authorization},
	}, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}).WithContext(s.ctx)
	resp, err := s.http.Do(req)
	if err != nil {
		if s.ctx.Err() == nil {
			// Without the error's text: it has the subscription's secret path.
			slog.Warn("could not reach the push service", "push_host", host, "timeout", netx.IsTimeout(err),
				"private", errors.Is(err, netx.PrivateAddress), "certificate", netx.IsCertificateError(err))
		}
		return false
	}
	defer resp.Body.Close()
	// The connection serves the next push once the answer was read.
	io.CopyN(io.Discard, resp.Body, 16<<10)
	switch {
	case resp.StatusCode/100 == 2:
		return false
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		slog.Info("a browser's push subscription ended; forgetting it", "push_host", host)
		return true
	default:
		slog.Warn("the push service refused a push", "push_host", host, "status", netx.HTTPStatus(resp.StatusCode))
		return false
	}
}

// notification is what the service worker shows
// (src/sw/service-worker.ts).
type notification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Tag   string `json:"tag"`
	// FollowUp is the id of the reminder that came due.
	FollowUp string `json:"followUp,omitzero"`
	Account  string `json:"account"`
	Folder   string `json:"folder"`
	// UID of the message to open; null when it is not known.
	UID   *uint32 `json:"uid"`
	Count int     `json:"count"`
}

func senderOf(m model.MessageSummary) string {
	if len(m.From) == 0 {
		return ""
	}
	if name := strings.TrimSpace(model.Str(m.From[0].Name)); name != "" {
		return name
	}
	return m.From[0].Email
}

// mailNotification is the one for new messages, at least one. Without
// preview nothing of them leaves the server but how many they are.
func mailNotification(owner, folder string, fresh []model.MessageSummary, preview bool, words Strings) notification {
	newest := slices.MaxFunc(fresh, func(a, b model.MessageSummary) int { return int(int64(a.UID) - int64(b.UID)) })
	n := notification{Title: words.One, Tag: tag, Account: owner, Folder: folder, UID: &newest.UID, Count: len(fresh)}
	if len(fresh) > 1 {
		n.Title = strings.ReplaceAll(words.Many, "{n}", strconv.Itoa(len(fresh)))
	}
	switch {
	case !preview:
	case len(fresh) == 1:
		if from := senderOf(newest); from != "" {
			n.Title = clip(from, 100)
		}
		n.Body = subjectOr(newest.Subject, words)
	default:
		var lines []string
		for _, m := range fresh[:min(len(fresh), 3)] {
			lines = append(lines, clip(senderOf(m)+": "+m.Subject, 120))
		}
		n.Body = strings.Join(lines, "\n")
	}
	return n
}

func subjectOr(subject string, words Strings) string {
	if strings.TrimSpace(subject) == "" {
		return words.NoSubject
	}
	return clip(subject, 200)
}

// followUpNotification is the one of a follow-up reminder: it opens the
// message it is about. Each reminder has its own tag, the same as the page's
// notification of it.
func followUpNotification(owner string, due model.EventFollowUpDue, preview bool, words Strings) notification {
	id := clip(due.ID, 64)
	n := notification{Title: words.FollowUp, Tag: followUpTag + "-" + id, FollowUp: id, Account: owner, Folder: due.Folder, Count: 1}
	if preview {
		n.Body = subjectOr(due.Subject, words)
	}
	if due.UID > 0 {
		n.UID = &due.UID
	}
	return n
}

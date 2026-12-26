package service

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/calendar"
	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/store"
)

// Calendars and contacts on a CalDAV and CardDAV server (package dav): when
// they sync, the Agenda, and the invitations filed in a calendar.
//
// A sync runs a second after signing in, every five minutes, shortly after
// the contacts change, and when asked (dav.sync). What the Agenda writes goes
// to the server at once, so it needs it.

const (
	// davKey has the user's settings in the store, and davStateKey what is
	// remembered between syncs.
	davKey      = "dav"
	davStateKey = "davState"

	// davFirst is when the first sync starts after signing in, davEvery how
	// often the others, and davDebounce how long after a change here one
	// starts, for more often follow.
	davFirst    = time.Second
	davEvery    = 5 * time.Minute
	davDebounce = 2 * time.Second

	// maxAgenda is the longest time agenda.events lists, in milliseconds.
	maxAgenda = 400 * 24 * 3600 * 1000
	// maxHidden calendars and maxDAVUser characters are kept of the settings.
	maxHidden  = 200
	maxDAVUser = 320
)

var (
	errNoDAV       = apperr.NewUnsupported("Calendars and contacts are not available on this server.")
	errDAVOff      = apperr.NewUnsupported("Calendars and contacts are turned off. Turn them on in Settings.")
	errNoDAVServer = apperr.NewNotFound("No calendar and contacts server was found. Enter its address in Settings.")
)

// davState is the sync of the calendars and contacts with a CalDAV and
// CardDAV server.
type davState struct {
	policy  dav.Policy
	wake    scheduled.Wake
	syncing atomic.Bool
	// stop ends the loop; nil when there is none. Set in SignIn only.
	stop context.CancelFunc
}

func (d *davState) close() {
	if d.stop != nil {
		d.stop()
	}
}

// startDAV starts the sync in the background, when the shell allows it.
func (c *Client) startDAV() {
	if c.dav.policy.Off {
		return
	}
	ctx, stop := context.WithCancel(c.ctx)
	c.dav.stop = stop
	c.spawn(func(context.Context) {
		wait := davFirst
		for c.davWait(ctx, wait) {
			if c.davEnabled() {
				c.davSync(ctx)
			}
			wait = davEvery
		}
	})
}

// davWait waits for the next sync; false when the client closes.
func (c *Client) davWait(ctx context.Context, wait time.Duration) bool {
	select {
	case <-time.After(wait):
	case <-c.dav.wake:
		select {
		case <-time.After(davDebounce):
		case <-ctx.Done():
		}
	case <-ctx.Done():
	}
	return ctx.Err() == nil
}

func (c *Client) davSettings() dav.Settings {
	settings, _, _ := c.store.Value[dav.Settings](c.owner, davKey)
	return settings
}

// davMemory is what the syncs before left.
func (c *Client) davMemory() dav.State {
	state, _, _ := c.store.Value[dav.State](c.owner, davStateKey)
	return state
}

// davEnabled reports whether calendars and contacts are on.
func (c *Client) davEnabled() bool { return c.dav.policy.Enabled(c.davSettings()) }

// davTouch says that the contacts changed here: they go to the server
// shortly.
func (c *Client) davTouch() {
	if c.dav.stop != nil && c.davEnabled() {
		c.dav.wake.Notify()
	}
}

// dispatchDAV answers the dav.* and agenda.* methods.
func (c *Client) dispatchDAV(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	if c.dav.policy.Off && method != "dav.status" {
		return nil, errNoDAV
	}
	switch method {
	case "dav.status":
		return result(c.davStatus())
	case "dav.configure":
		return answer(raw, func(p struct {
			Settings dav.Settings `json:"settings"`
		}) (dav.Status, error) {
			return c.davConfigure(ctx, p.Settings)
		})
	case "dav.sync":
		if !c.davEnabled() {
			return nil, errDAVOff
		}
		return result(c.davSync(ctx))

	case "agenda.events":
		type agenda struct {
			Events []dav.Occurrence `json:"events"`
			Status dav.Status       `json:"status"`
		}
		return answer(raw, func(p struct {
			From int64 `json:"from"`
			To   int64 `json:"to"`
		}) (agenda, error) {
			events, err := c.agendaEvents(p.From, p.To)
			if err != nil {
				return agenda{}, err
			}
			status, err := c.davStatus()
			return agenda{events, status}, err
		})
	case "agenda.save":
		type saved struct {
			Href string `json:"href"`
		}
		return answer(raw, func(p struct {
			Calendar *string        `json:"calendar"`
			Href     *string        `json:"href"`
			Event    dav.EventInput `json:"event"`
		}) (saved, error) {
			href, err := c.agendaSave(ctx, p.Calendar, p.Href, p.Event)
			return saved{href}, err
		})
	case "agenda.delete":
		return perform(raw, func(p struct {
			Href string `json:"href"`
		}) error {
			return c.agendaDelete(ctx, p.Href)
		})
	}
	return nil, unknownMethod(method)
}

func (c *Client) davStatus() (dav.Status, error) {
	policy, settings, state := c.dav.policy, c.davSettings(), c.davMemory()
	status := dav.Status{
		Available:       !policy.Off,
		Enabled:         policy.Enabled(settings),
		Settings:        settings,
		DefaultUsername: c.Account().Username,
		ServerURL:       model.Text(policy.ServerURL),
		AllowPrivate:    policy.AllowPrivate,
		Connected:       state.Base != nil,
		LinkedBook:      state.Book,
		LastSync:        state.LastSync,
		Syncing:         c.dav.syncing.Load(),
		Error:           state.Error,
		Conflicts:       state.Conflicts,
	}
	collections, err := c.store.DAVCollections(c.owner)
	if err != nil {
		return dav.Status{}, err
	}
	for _, row := range collections {
		list := &status.AddressBooks
		if row.Kind == store.DAVCalendar {
			list = &status.Calendars
		}
		*list = append(*list, dav.CollectionView{
			Href: row.Href, Name: row.Name, Color: row.Color, ReadOnly: row.ReadOnly,
			Shown: !slices.Contains(settings.HiddenCalendars, row.Href),
		})
	}
	cards, err := c.store.DAVCards(c.owner)
	status.Cards = len(cards)
	return status, err
}

// davConfigure saves the settings. Turning calendars and contacts off forgets
// what was kept of the server; the contacts stay.
func (c *Client) davConfigure(ctx context.Context, settings dav.Settings) (dav.Status, error) {
	policy := c.dav.policy
	settings.URL = strings.TrimSpace(settings.URL)
	if settings.URL != "" {
		u, err := dav.ParseURL(settings.URL, policy.AllowPrivate)
		if err != nil {
			return dav.Status{}, err
		}
		settings.URL = u.String()
	}
	user := []rune(strings.TrimSpace(settings.Username))
	settings.Username = string(user[:min(len(user), maxDAVUser)])
	settings.HiddenCalendars = settings.HiddenCalendars[:min(len(settings.HiddenCalendars), maxHidden)]
	if err := c.store.SetValue(c.owner, davKey, settings); err != nil {
		return dav.Status{}, err
	}
	if policy.Enabled(settings) {
		c.dav.wake.Notify()
		return c.davStatus()
	}
	// It is off now: what was kept goes, even if the caller leaves meanwhile.
	ctx, finished := c.mustFinish(ctx)
	defer finished()
	// A sync that went on without the links between contacts and cards would
	// upload every contact once more.
	c.davShared().stopSync()
	done, err := c.davTurn(ctx)
	if err != nil {
		return dav.Status{}, err
	}
	defer done()
	if err := c.davForget(); err != nil {
		return dav.Status{}, err
	}
	return c.davStatus()
}

// davForget drops what was kept of the server, contacts aside.
func (c *Client) davForget() error {
	if err := c.store.ClearDAV(c.owner); err != nil {
		return err
	}
	if err := c.store.SetValue(c.owner, davStateKey, dav.State{}); err != nil {
		return err
	}
	c.emit(model.EventDavChanged{Calendar: true})
	return nil
}

// ---- one at a time ---------------------------------------------------------

// davShared is what the clients of one account have in common: a web server
// has one for every session, all with the same rows in the store.
type davShared struct {
	// turn has a value in it while one of them syncs or writes.
	turn chan struct{}

	mu sync.Mutex
	// stop ends the sync under way; nil when there is none.
	stop context.CancelFunc
}

type davAccount struct {
	store *store.Store
	owner string
}

// davAccounts are the *davShared by davAccount.
var davAccounts sync.Map

func (c *Client) davShared() *davShared {
	shared, _ := davAccounts.LoadOrStore(davAccount{c.store, c.owner}, &davShared{turn: make(chan struct{}, 1)})
	return shared.(*davShared)
}

// stopSync ends the sync under way, if there is one.
func (s *davShared) stopSync() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		s.stop()
	}
}

func (s *davShared) setStop(stop context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop = stop
}

// davTurn waits until no client of the account syncs or writes, and keeps the
// others waiting until done.
func (c *Client) davTurn(ctx context.Context) (done func(), err error) {
	turn := c.davShared().turn
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ---- the server ------------------------------------------------------------

// davServer is the account's server, with the settings it was found with.
type davServer struct {
	*dav.Client
	homes    dav.Homes
	settings dav.Settings
}

// davConnect finds the server, or takes the one that was found with the same
// settings. It is for who has the turn.
func (c *Client) davConnect(ctx context.Context) (*davServer, error) {
	policy, settings, account := c.dav.policy, c.davSettings(), c.Account()
	if !policy.Enabled(settings) {
		return nil, errDAVOff
	}
	settings.URL, settings.Username = strings.TrimSpace(settings.URL), strings.TrimSpace(settings.Username)
	if settings.URL == "" && policy.ServerURL == "" && c.Credentials().TokenSource() != nil {
		// A token opens the whole mailbox, and what the domain leads to may be
		// anybody's web server: only a server that somebody named gets one. One
		// found before, with a password, is no better.
		return nil, errNoDAVServer
	}
	connect := func(base *url.URL) (*dav.Client, error) {
		return dav.NewClient(dav.Options{
			Base:        base,
			User:        cmp.Or(settings.Username, account.Username),
			Credentials: c.Credentials(),
			// The admin may name a private address where the users may not.
			AllowPrivate: policy.AllowPrivate || settings.URL == "" && policy.ServerURL != "",
			AcceptInvalidCerts: account.IMAP.AcceptInvalidCerts &&
				netx.LowerASCII(base.Hostname()) == netx.LowerASCII(account.IMAP.Host),
		})
	}

	key := settings.URL + "|" + settings.Username + "|" + policy.ServerURL
	state := c.davMemory()
	if base := storedURL(state.Base); base != nil && state.Key == key {
		client, err := connect(base)
		if err != nil {
			return nil, err
		}
		return &davServer{client, dav.Homes{Calendar: storedURL(state.CalendarHome), AddressBook: storedURL(state.AddressBookHome)}, settings}, nil
	}
	if state.Key != "" || state.Base != nil {
		// What was kept belongs to another server.
		if err := c.davForget(); err != nil {
			return nil, err
		}
	}

	starts, err := c.davStarts(ctx, settings)
	if err != nil {
		return nil, err
	}
	var last error = errNoDAVServer
	for _, start := range starts {
		client, err := connect(start)
		if err != nil {
			last = err
			continue
		}
		homes, err := client.Find(ctx)
		if err != nil {
			client.Close()
			last = err
			if apperr.Is(err, apperr.Invalid) || ctx.Err() != nil {
				// The password was refused: no point in asking elsewhere.
				break
			}
			continue
		}
		err = c.changeDAVMemory(func(s *dav.State) {
			s.Key, s.Base, s.Book = key, model.Ptr(start.String()), nil
			s.CalendarHome, s.AddressBookHome = urlText(homes.Calendar), urlText(homes.AddressBook)
		})
		if err != nil {
			client.Close()
			return nil, err
		}
		return &davServer{client, homes, settings}, nil
	}
	return nil, last
}

// davStarts are the addresses where to look for the server.
func (c *Client) davStarts(ctx context.Context, settings dav.Settings) ([]*url.URL, error) {
	policy, account := c.dav.policy, c.Account()
	named, allowPrivate := settings.URL, policy.AllowPrivate
	if named == "" {
		named, allowPrivate = policy.ServerURL, true
	}
	if named != "" {
		u, err := dav.ParseURL(named, allowPrivate)
		return []*url.URL{u}, err
	}
	domain, _ := address.DomainOf(account.Email)
	return dav.Candidates(ctx, domain, strings.TrimSpace(account.IMAP.Host)), nil
}

func (c *Client) changeDAVMemory(change func(s *dav.State)) error {
	return c.store.UpdateValue(c.owner, davStateKey, func(s *dav.State) error {
		change(s)
		return nil
	})
}

func storedURL(text *string) *url.URL {
	if text == nil {
		return nil
	}
	u, err := netx.ParseURL(*text)
	if err != nil {
		return nil
	}
	return u
}

func urlText(u *url.URL) *string {
	if u == nil {
		return nil
	}
	return model.Ptr(u.String())
}

// davList lists the calendars and address books of the server, and keeps the
// list. fewer: a calendar is gone, with its events.
func (c *Client) davList(ctx context.Context, server *davServer) (listed []dav.Listed, fewer bool, err error) {
	var asked []string
	for _, home := range []*url.URL{server.homes.Calendar, server.homes.AddressBook} {
		if home == nil || slices.Contains(asked, home.String()) {
			continue
		}
		asked = append(asked, home.String())
		list, err := server.List(ctx, home)
		if err != nil {
			return nil, false, err
		}
		listed = append(listed, list...)
	}
	for _, kind := range []string{store.DAVCalendar, store.DAVAddressBook} {
		var rows []store.CollectionRow
		for _, l := range listed {
			if l.Calendar == (kind == store.DAVCalendar) {
				rows = append(rows, store.CollectionRow{Href: l.URL.String(), Kind: kind, Name: l.Name, Color: l.Color, ReadOnly: l.ReadOnly})
			}
		}
		gone, err := c.store.SetDAVCollections(c.owner, kind, rows)
		if err != nil {
			return nil, false, err
		}
		if kind != store.DAVCalendar {
			continue
		}
		for _, href := range gone {
			if err := c.store.DeleteDAVEventsOf(c.owner, href); err != nil {
				return nil, false, err
			}
			fewer = true
		}
	}
	return listed, fewer, nil
}

// ---- the sync --------------------------------------------------------------

// davSync brings calendars and contacts up to date, after the sync or the
// write under way. What came of it is in the status; the error is for a call
// that ended before its turn, or a store that cannot be read.
func (c *Client) davSync(ctx context.Context) (dav.Status, error) {
	done, err := c.davTurn(ctx)
	if err != nil {
		return dav.Status{}, err
	}
	defer done()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	// Before the settings are read, so that turning it off either stops this
	// sync or is seen by it.
	shared := c.davShared()
	shared.setStop(stop)
	defer shared.setStop(nil)
	if !c.davEnabled() {
		// Turned off while this one waited.
		return c.davStatus()
	}

	c.dav.syncing.Store(true)
	changed, err := c.davSyncAll(ctx)
	c.dav.syncing.Store(false)
	// One that was stopped did not fail: the next goes on where it was.
	if ctx.Err() == nil {
		saved := c.changeDAVMemory(func(s *dav.State) {
			if s.Error = apperr.From(err); err == nil {
				s.LastSync = model.Ptr(nowMS())
			}
		})
		if err != nil {
			slog.Info("calendar and contacts sync", "err", cmp.Or(apperr.From(err).Detail, err.Error()))
		}
		if saved != nil {
			slog.Warn("state of the calendar and contacts sync not saved", "err", saved)
		}
	}
	c.emit(changed)
	return c.davStatus()
}

// davSyncAll syncs one collection after the other. One that fails does not
// keep the others from it; the first error is returned.
func (c *Client) davSyncAll(ctx context.Context) (changed model.EventDavChanged, err error) {
	server, err := c.davConnect(ctx)
	if err != nil {
		return changed, err
	}
	defer server.Close()
	listed, fewer, err := c.davList(ctx, server)
	if err != nil {
		return changed, err
	}
	changed.Calendar = fewer
	syncing := dav.Sync{Client: server.Client, Store: c.store, Owner: c.owner}
	var first error

	// The address book the user chose, else the first.
	var book *dav.Listed
	for i, l := range listed {
		if !l.Calendar && (book == nil || l.URL.String() == model.Str(server.settings.AddressBook)) {
			book = &listed[i]
		}
	}
	if err := c.linkBook(book); err != nil {
		return changed, err
	}
	var report dav.CardReport
	if book != nil {
		report, first = syncing.Cards(ctx, *book)
		changed.Contacts = report.Changed
	}
	if err := c.changeDAVMemory(func(s *dav.State) { s.Conflicts = report.Conflicts }); err != nil {
		return changed, err
	}

	now := time.Now()
	for _, l := range listed {
		if !l.Calendar {
			continue
		}
		var different bool
		if slices.Contains(server.settings.HiddenCalendars, l.URL.String()) {
			different, err = c.dropEvents(l.URL.String())
			if err != nil {
				return changed, err
			}
		} else {
			different, err = syncing.Calendar(ctx, l, now)
			first = cmp.Or(first, err)
		}
		changed.Calendar = changed.Calendar || different
	}
	return changed, first
}

// linkBook notes which address book the contacts sync with (nil: none). With
// another one than before the contacts stay, and their links go.
func (c *Client) linkBook(book *dav.Listed) error {
	var href *string
	if book != nil {
		href = urlText(book.URL)
	}
	if model.Str(c.davMemory().Book) == model.Str(href) {
		return nil
	}
	if err := c.store.ClearDAVCards(c.owner); err != nil {
		return err
	}
	if href != nil {
		if err := c.store.ResetDAVMarks(c.owner, *href); err != nil {
			return err
		}
	}
	return c.changeDAVMemory(func(s *dav.State) { s.Book = href })
}

// dropEvents forgets the events of a calendar the user hides; false when
// there were none.
func (c *Client) dropEvents(calendar string) (bool, error) {
	tags, err := c.store.DAVEventTags(c.owner, calendar)
	if err != nil {
		return false, err
	}
	if len(tags) > 0 {
		if err := c.store.DeleteDAVEventsOf(c.owner, calendar); err != nil {
			return false, err
		}
	}
	return len(tags) > 0, c.store.ResetDAVMarks(c.owner, calendar)
}

// ---- the agenda ------------------------------------------------------------

// agendaEvents are the occurrences between from and to (milliseconds) in the
// calendars shown, by start.
func (c *Client) agendaEvents(from, to int64) ([]dav.Occurrence, error) {
	// As unsigned numbers, or the difference could overflow.
	if to <= from || uint64(to)-uint64(from) > maxAgenda {
		return nil, apperr.NewInvalid("Ask for at most 400 days of events.")
	}
	settings := c.davSettings()
	if !c.dav.policy.Enabled(settings) {
		return nil, nil
	}
	rows, err := c.store.DAVEventsBetween(c.owner, from-dav.ZoneMargin, to+dav.ZoneMargin)
	if err != nil {
		return nil, err
	}
	var events []dav.Occurrence
	for _, row := range rows {
		if slices.Contains(settings.HiddenCalendars, row.Calendar) {
			continue
		}
		for _, o := range dav.Occurrences(row.Data, from, to) {
			o.Calendar, o.Href = row.Calendar, row.Href
			events = append(events, o)
		}
	}
	slices.SortStableFunc(events, func(a, b dav.Occurrence) int {
		return cmp.Or(strings.Compare(a.Start.Local, b.Start.Local), strings.Compare(a.Summary, b.Summary))
	})
	return events, nil
}

// writeDAV runs work that writes to the calendars on the server.
func (c *Client) writeDAV[T any](ctx context.Context, write func(server *davServer) (T, error)) (T, error) {
	done, err := c.davTurn(ctx)
	if err != nil {
		return *new(T), err
	}
	defer done()
	server, err := c.davConnect(ctx)
	if err != nil {
		return *new(T), err
	}
	defer server.Close()
	return write(server)
}

// agendaSave creates an event, in calendar or else the usual one, or changes
// the one at href, and returns its address.
func (c *Client) agendaSave(ctx context.Context, calendar, href *string, input dav.EventInput) (string, error) {
	return c.writeDAV(ctx, func(server *davServer) (string, error) {
		saved, err := c.saveEvent(ctx, server, calendar, href, input)
		if err != nil {
			return "", err
		}
		c.emit(model.EventDavChanged{Calendar: true})
		return saved, nil
	})
}

func (c *Client) saveEvent(ctx context.Context, server *davServer, calendar, href *string, input dav.EventInput) (string, error) {
	if href == nil {
		into, err := c.writableCalendar(server, calendar)
		if err != nil {
			return "", err
		}
		uid := uuid.NewString() + "@lowmail"
		data, err := dav.NewEvent(uid, input, time.Now())
		if err != nil {
			return "", err
		}
		return c.createEvent(ctx, server, into, uid, data)
	}
	row, err := c.store.DAVEvent(c.owner, *href)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", apperr.NewNotFound("This event is no longer in the calendar.")
	}
	if err := c.checkWritable(row.Calendar); err != nil {
		return "", err
	}
	data, err := dav.EditEvent(row.Data, input, time.Now())
	if err != nil {
		return "", err
	}
	return c.replaceEvent(ctx, server, row, data)
}

func (c *Client) agendaDelete(ctx context.Context, href string) error {
	_, err := c.writeDAV(ctx, func(server *davServer) (struct{}, error) {
		row, err := c.store.DAVEvent(c.owner, href)
		if err != nil || row == nil {
			return struct{}{}, err
		}
		if err := c.checkWritable(row.Calendar); err != nil {
			return struct{}{}, err
		}
		if err := c.removeEvent(ctx, server, row); err != nil {
			return struct{}{}, err
		}
		c.emit(model.EventDavChanged{Calendar: true})
		return struct{}{}, nil
	})
	return err
}

// writableCalendar is where a new event goes: the calendar wanted, else the
// user's default one, else the first that is shown.
func (c *Client) writableCalendar(server *davServer, wanted *string) (*store.CollectionRow, error) {
	collections, err := c.store.DAVCollections(c.owner)
	if err != nil {
		return nil, err
	}
	settings := &server.settings
	var found *store.CollectionRow
	for i, row := range collections {
		if row.Kind != store.DAVCalendar || row.ReadOnly {
			continue
		}
		if wanted != nil {
			if row.Href == *wanted {
				return &collections[i], nil
			}
			continue
		}
		if slices.Contains(settings.HiddenCalendars, row.Href) {
			continue
		}
		if found == nil || row.Href == model.Str(settings.DefaultCalendar) {
			found = &collections[i]
		}
	}
	switch {
	case wanted != nil:
		return nil, apperr.NewInvalid("This calendar cannot be written to. Choose another one.")
	case found == nil:
		return nil, apperr.NewNotFound("There is no calendar to add events to.")
	}
	return found, nil
}

// calendarRow is nil for a calendar that is not listed any more.
func (c *Client) calendarRow(href string) (*store.CollectionRow, error) {
	collections, err := c.store.DAVCollections(c.owner)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(collections, func(row store.CollectionRow) bool { return row.Href == href })
	if i < 0 {
		return nil, nil
	}
	return &collections[i], nil
}

func (c *Client) checkWritable(calendar string) error {
	row, err := c.calendarRow(calendar)
	if err == nil && row != nil && row.ReadOnly {
		err = apperr.NewInvalid("This calendar is read-only.")
	}
	return err
}

// createEvent writes a new object into a calendar, under another name when
// the first one is taken, and returns its address.
func (c *Client) createEvent(ctx context.Context, server *davServer, into *store.CollectionRow, uid, data string) (string, error) {
	base, err := netx.ParseURL(into.Href)
	if err != nil {
		return "", apperr.NewInternal("Invalid calendar address.")
	}
	name := dav.FileName(uid)
	for retry := false; ; retry = true {
		to, err := netx.JoinURL(base, name+".ics")
		if err != nil {
			return "", apperr.NewInternal("Invalid event address.")
		}
		reply, err := server.Put(ctx, to, data, nil, true)
		switch {
		case err != nil:
			return "", err
		case reply.OK():
			return c.keepEvent(ctx, server, into.Href, to, reply, data)
		case reply.Status != http.StatusPreconditionFailed || retry:
			return "", c.refusedEvent(reply)
		}
		name = uuid.NewString()
	}
}

// replaceEvent writes a new version of an object over the one that is known.
func (c *Client) replaceEvent(ctx context.Context, server *davServer, row *store.EventRow, data string) (string, error) {
	to, err := server.Resolve(server.Base(), row.Href)
	if err != nil {
		return "", err
	}
	reply, err := server.Put(ctx, to, data, row.ETag, false)
	if err != nil {
		return "", err
	}
	if !reply.OK() {
		return "", c.refusedEvent(reply)
	}
	return c.keepEvent(ctx, server, row.Calendar, to, reply, data)
}

func (c *Client) removeEvent(ctx context.Context, server *davServer, row *store.EventRow) error {
	to, err := server.Resolve(server.Base(), row.Href)
	if err != nil {
		return err
	}
	reply, err := server.Delete(ctx, to, row.ETag)
	if err != nil {
		return err
	}
	if !reply.OK() && reply.Status != http.StatusNotFound && reply.Status != http.StatusGone {
		return c.refusedEvent(reply)
	}
	return c.store.DeleteDAVEvent(c.owner, row.Href)
}

// keepEvent stores what a write left on the server, and returns its address.
func (c *Client) keepEvent(ctx context.Context, server *davServer, calendar string, at *url.URL, reply *dav.Reply, data string) (string, error) {
	href := at.String()
	if row := dav.EventRow(calendar, href, server.WrittenETag(ctx, at, reply), data); row != nil {
		if err := c.store.PutDAVEvent(c.owner, row); err != nil {
			return "", err
		}
	}
	return href, nil
}

// refusedEvent is the error of a write that the server refused. When the
// event changed there meanwhile, a sync brings the change.
func (c *Client) refusedEvent(reply *dav.Reply) error {
	if reply.Status == http.StatusPreconditionFailed {
		c.dav.wake.Notify()
	}
	return reply.StatusError("the event")
}

// ---- invitations -----------------------------------------------------------

// davFileInvite puts an event the user answered into the calendar (the one
// that has it, else the usual one), or takes it out when they declined; nil
// when calendars are off.
func (c *Client) davFileInvite(ctx context.Context, cal *calendar.Component, status model.PartStat) *dav.CalendarOutcome {
	if !c.davEnabled() {
		return nil
	}
	outcome, err := c.fileInvite(ctx, cal, status, nil)
	if err != nil {
		outcome = dav.Failed(apperr.From(err).Message)
	}
	return &outcome
}

// fileInvite brings the calendars in line with an invitation. status is "" for
// an event that expects no answer, and into the calendar for a new one, nil
// for the usual.
func (c *Client) fileInvite(ctx context.Context, cal *calendar.Component, status model.PartStat, into *string) (dav.CalendarOutcome, error) {
	var uid string
	if event := calendar.MainEvent(cal); event != nil {
		uid = event.Text("UID")
	}
	if uid == "" {
		return dav.CalendarOutcome{}, apperr.NewInvalid("This event has no identifier.")
	}
	return c.writeDAV(ctx, func(server *davServer) (dav.CalendarOutcome, error) {
		collections, err := c.store.DAVCollections(c.owner)
		if err == nil && len(collections) == 0 {
			// Nothing was synced yet.
			_, _, err = c.davList(ctx, server)
		}
		if err != nil {
			return dav.CalendarOutcome{}, err
		}
		existing, err := c.store.DAVEventsByUID(c.owner, uid)
		if err != nil {
			return dav.CalendarOutcome{}, err
		}
		var outcome dav.CalendarOutcome
		switch {
		case status == model.PartDeclined && len(existing) == 0:
			return dav.Unchanged, nil
		case status == model.PartDeclined:
			outcome, err = c.takeOut(ctx, server, existing, cal, onlyOccurrences(cal))
		case len(existing) > 0:
			outcome, err = c.updateInvited(ctx, server, &existing[0], cal, status)
		default:
			var target *store.CollectionRow
			if target, err = c.writableCalendar(server, into); err != nil {
				break
			}
			outcome = dav.Saved(target.Name)
			_, err = c.createEvent(ctx, server, target, uid, dav.FromInvitation(cal, c.isMine(), status))
		}
		if err != nil {
			return dav.CalendarOutcome{}, err
		}
		c.emit(model.EventDavChanged{Calendar: true})
		return outcome, nil
	})
}

// isMine tells the user's addresses.
func (c *Client) isMine() func(email string) bool {
	mine := c.myAddresses()
	return func(email string) bool { return mine[netx.LowerASCII(email)] }
}

// onlyOccurrences reports an object about single occurrences of a series, and
// not the series itself.
func onlyOccurrences(cal *calendar.Component) bool {
	for event := range cal.ChildrenNamed("VEVENT") {
		if event.Prop("RECURRENCE-ID") == nil {
			return false
		}
	}
	return true
}

// updateInvited writes the invitation over the event that is in a calendar
// already.
func (c *Client) updateInvited(ctx context.Context, server *davServer, row *store.EventRow, cal *calendar.Component, status model.PartStat) (dav.CalendarOutcome, error) {
	if err := c.checkWritable(row.Calendar); err != nil {
		return dav.CalendarOutcome{}, err
	}
	data := dav.FromInvitation(cal, c.isMine(), status)
	if onlyOccurrences(cal) {
		var ok bool
		if data, ok = dav.MergeOccurrences(row.Data, data); !ok {
			return dav.CalendarOutcome{}, apperr.NewInvalid("This event cannot be read.")
		}
	}
	if _, err := c.replaceEvent(ctx, server, row, data); err != nil {
		return dav.CalendarOutcome{}, err
	}
	in, err := c.calendarRow(row.Calendar)
	if err != nil || in == nil {
		return dav.Saved(""), err
	}
	return dav.Saved(in.Name), nil
}

// takeOut removes an event from the calendars that have it; with occurrences,
// only those that cal is about.
func (c *Client) takeOut(ctx context.Context, server *davServer, rows []store.EventRow, cal *calendar.Component, occurrences bool) (dav.CalendarOutcome, error) {
	for i := range rows {
		row := &rows[i]
		if err := c.checkWritable(row.Calendar); err != nil {
			return dav.CalendarOutcome{}, err
		}
		var err error
		if left, some := dav.ApplyCancel(row.Data, cal); some && occurrences {
			_, err = c.replaceEvent(ctx, server, row, left)
		} else {
			err = c.removeEvent(ctx, server, row)
		}
		if err != nil {
			return dav.CalendarOutcome{}, err
		}
	}
	return dav.Removed, nil
}

// inCalendar reports whether an event is in one of the user's calendars.
func (c *Client) inCalendar(eventUID string) bool {
	if eventUID == "" {
		return false
	}
	rows, _ := c.store.DAVEventsByUID(c.owner, eventUID)
	return len(rows) > 0
}

// inviteRef names an event in a message.
type inviteRef struct {
	Folder   string `json:"folder"`
	UID      uint32 `json:"uid"`
	Part     string `json:"part"`
	EventUID string `json:"eventUid"`
}

// referred is the calendar object an inviteRef names, also as its card shows
// it.
func (c *Client) referred(ctx context.Context, event inviteRef) (*calendar.Component, *model.Invite, error) {
	raw, err := c.raw(ctx, event.Folder, event.UID)
	if err != nil {
		return nil, nil, err
	}
	if cal := calendar.CalendarIn(raw, event.Part, event.EventUID); cal != nil {
		if invite := calendar.InviteFrom(cal, event.Part); invite != nil {
			return cal, invite, nil
		}
	}
	return nil, nil, apperr.NewNotFound("The invitation is no longer in this message.")
}

// addToCalendar puts an event that expects no answer in a calendar, by its
// address; nil: the usual one.
func (c *Client) addToCalendar(ctx context.Context, event inviteRef, calendar *string) (dav.CalendarOutcome, error) {
	cal, invite, err := c.referred(ctx, event)
	if err != nil {
		return dav.CalendarOutcome{}, err
	}
	if invite.Method != model.MethodPublish {
		return dav.CalendarOutcome{}, apperr.NewInvalid("Answer this invitation to add it to your calendar.")
	}
	return c.fileInvite(ctx, cal, "", calendar)
}

// removeFromCalendar takes a cancelled event, or its cancelled occurrences,
// out of the calendars, if who cancelled it is the organizer that the
// calendar has: a message cannot remove the events of others.
func (c *Client) removeFromCalendar(ctx context.Context, event inviteRef) (dav.CalendarOutcome, error) {
	cal, invite, err := c.referred(ctx, event)
	if err != nil {
		return dav.CalendarOutcome{}, err
	}
	if invite.Method != model.MethodCancel {
		return dav.CalendarOutcome{}, apperr.NewInvalid("Only cancelled events are removed from here.")
	}
	return c.writeDAV(ctx, func(server *davServer) (dav.CalendarOutcome, error) {
		existing, err := c.store.DAVEventsByUID(c.owner, strings.TrimSpace(invite.UID))
		if err != nil {
			return dav.CalendarOutcome{}, err
		}
		if len(existing) == 0 {
			return dav.Unchanged, nil
		}
		for _, row := range existing {
			if !dav.IsOrganizer(row.Data, invite.Organizer) {
				return dav.CalendarOutcome{}, apperr.NewInvalid("This cancellation is not from the event's organizer.")
			}
		}
		outcome, err := c.takeOut(ctx, server, existing, cal, true)
		if err == nil {
			c.emit(model.EventDavChanged{Calendar: true})
		}
		return outcome, err
	})
}

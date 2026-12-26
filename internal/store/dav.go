package store

import (
	"slices"

	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

const davSchema = `
CREATE TABLE IF NOT EXISTS dav_collections (
    owner TEXT NOT NULL,
    href TEXT NOT NULL,
    kind TEXT NOT NULL,
    name TEXT NOT NULL,
    color TEXT,
    readonly INTEGER NOT NULL DEFAULT 0,
    position INTEGER NOT NULL DEFAULT 0,
    sync_token TEXT,
    ctag TEXT,
    full_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (owner, href)
);
CREATE TABLE IF NOT EXISTS dav_cards (
    owner TEXT NOT NULL,
    contact_id TEXT NOT NULL,
    href TEXT NOT NULL,
    etag TEXT,
    raw TEXT NOT NULL,
    snapshot TEXT NOT NULL,
    PRIMARY KEY (owner, contact_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS dav_cards_href ON dav_cards (owner, href);
CREATE TABLE IF NOT EXISTS dav_events (
    owner TEXT NOT NULL,
    href TEXT NOT NULL,
    calendar TEXT NOT NULL,
    etag TEXT,
    uid TEXT NOT NULL,
    data TEXT NOT NULL,
    start_ms INTEGER NOT NULL,
    end_ms INTEGER NOT NULL,
    PRIMARY KEY (owner, href)
);
CREATE INDEX IF NOT EXISTS dav_events_uid ON dav_events (owner, uid);
CREATE INDEX IF NOT EXISTS dav_events_calendar ON dav_events (owner, calendar);
`

// Kinds of a CollectionRow.
const (
	DAVCalendar    = "calendar"
	DAVAddressBook = "addressbook"
)

// CollectionRow is a calendar or address book on the server, as last listed.
type CollectionRow struct {
	Href string
	// Kind is DAVCalendar or DAVAddressBook.
	Kind      string
	Name      string
	Color     *string
	ReadOnly  bool
	SyncToken *string
	CTag      *string
	// FullAt is when the calendar's window was last compared whole.
	FullAt int64
}

// CardRow is a contact that is a card of the address book.
type CardRow struct {
	ContactID string
	Href      string
	// ETag is nil when not known (the server gave none after a write).
	ETag *string
	// Raw is the card as the server last had it (properties LowMail does not
	// show are kept from it when the contact is written back).
	Raw string
	// Snapshot is the contact's synced fields when they last matched the card.
	Snapshot string
}

// EventRow is a calendar object (one event with its exceptions).
type EventRow struct {
	Href     string
	Calendar string
	ETag     *string
	UID      string
	Data     string
	// StartMs and EndMs are the bounds of every occurrence, in milliseconds
	// (a day of margin for times whose zone the engine cannot resolve).
	StartMs int64
	EndMs   int64
}

// ---- collections -----------------------------------------------------------

// DAVCollections of an owner, by kind and in the server's order.
func (s *Store) DAVCollections(owner string) ([]CollectionRow, error) {
	return s.all(func(r sqlite.Row) CollectionRow {
		return CollectionRow{
			Href: r.Text(0), Kind: r.Text(1), Name: r.Text(2), Color: r.TextPtr(3), ReadOnly: r.Bool(4),
			SyncToken: r.TextPtr(5), CTag: r.TextPtr(6), FullAt: r.Int64(7),
		}
	}, `SELECT href, kind, name, color, readonly, sync_token, ctag, full_at FROM dav_collections
		WHERE owner = ?1 ORDER BY kind, position, lower(name)`, owner)
}

// SetDAVCollections replaces the listed collections of kind, keeping the
// sync marks of the ones still there, and returns the hrefs that are gone.
func (s *Store) SetDAVCollections(owner, kind string, list []CollectionRow) (gone []string, err error) {
	err = s.tx(func(c *sqlite.Conn) error {
		gone, err = c.All(sqlite.Text, "SELECT href FROM dav_collections WHERE owner = ?1 AND kind = ?2", owner, kind)
		if err != nil {
			return err
		}
		gone = slices.DeleteFunc(gone, func(href string) bool {
			return slices.ContainsFunc(list, func(c CollectionRow) bool { return c.Href == href })
		})
		for _, href := range gone {
			if _, err := c.Exec("DELETE FROM dav_collections WHERE owner = ?1 AND href = ?2", owner, href); err != nil {
				return err
			}
		}
		for i, l := range list {
			if _, err := c.Exec(`INSERT INTO dav_collections (owner, href, kind, name, color, readonly, position) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7)
				ON CONFLICT (owner, href) DO UPDATE SET kind = excluded.kind, name = excluded.name, color = excluded.color,
				  readonly = excluded.readonly, position = excluded.position`,
				owner, l.Href, kind, l.Name, l.Color, l.ReadOnly, i); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return gone, nil
}

// SetDAVMarks records how far a collection is in sync; a nil fullAt keeps
// the one it has.
func (s *Store) SetDAVMarks(owner, href string, syncToken, ctag *string, fullAt *int64) error {
	_, err := s.exec("UPDATE dav_collections SET sync_token = ?3, ctag = ?4, full_at = COALESCE(?5, full_at) WHERE owner = ?1 AND href = ?2",
		owner, href, syncToken, ctag, fullAt)
	return err
}

// ResetDAVMarks forgets the sync marks of a collection (the next sync
// compares it whole).
func (s *Store) ResetDAVMarks(owner, href string) error {
	_, err := s.exec("UPDATE dav_collections SET sync_token = NULL, ctag = NULL, full_at = 0 WHERE owner = ?1 AND href = ?2", owner, href)
	return err
}

// ---- cards -----------------------------------------------------------------

const cardColumns = "contact_id, href, etag, raw, snapshot"

func readCard(r sqlite.Row) CardRow {
	return CardRow{ContactID: r.Text(0), Href: r.Text(1), ETag: r.TextPtr(2), Raw: r.Text(3), Snapshot: r.Text(4)}
}

// DAVCards of an owner.
func (s *Store) DAVCards(owner string) ([]CardRow, error) {
	return s.all(readCard, "SELECT "+cardColumns+" FROM dav_cards WHERE owner = ?1", owner)
}

// DAVCardByHref is a card by its address; nil when there is none.
func (s *Store) DAVCardByHref(owner, href string) (*CardRow, error) {
	card, ok, err := s.first(readCard, "SELECT "+cardColumns+" FROM dav_cards WHERE owner = ?1 AND href = ?2", owner, href)
	if err != nil || !ok {
		return nil, err
	}
	return &card, nil
}

// PutDAVCard records a contact as a card (replacing what either had).
func (s *Store) PutDAVCard(owner string, card *CardRow) error {
	return s.tx(func(c *sqlite.Conn) error {
		if _, err := c.Exec("DELETE FROM dav_cards WHERE owner = ?1 AND (contact_id = ?2 OR href = ?3)", owner, card.ContactID, card.Href); err != nil {
			return err
		}
		_, err := c.Exec("INSERT INTO dav_cards (owner, contact_id, href, etag, raw, snapshot) VALUES (?1, ?2, ?3, ?4, ?5, ?6)",
			owner, card.ContactID, card.Href, card.ETag, card.Raw, card.Snapshot)
		return err
	})
}

// DeleteDAVCard forgets that a contact is a card.
func (s *Store) DeleteDAVCard(owner, contactID string) error {
	_, err := s.exec("DELETE FROM dav_cards WHERE owner = ?1 AND contact_id = ?2", owner, contactID)
	return err
}

// ClearDAVCards forgets which contacts are cards (another address book, or
// sync off). The contacts themselves stay.
func (s *Store) ClearDAVCards(owner string) error {
	_, err := s.exec("DELETE FROM dav_cards WHERE owner = ?1", owner)
	return err
}

// ---- events ----------------------------------------------------------------

const eventColumns = "href, calendar, etag, uid, data, start_ms, end_ms"

func readEvent(r sqlite.Row) EventRow {
	return EventRow{
		Href: r.Text(0), Calendar: r.Text(1), ETag: r.TextPtr(2), UID: r.Text(3), Data: r.Text(4), StartMs: r.Int64(5), EndMs: r.Int64(6),
	}
}

// DAVEventTags gives the ETag (nil when not known) of the stored events of a
// calendar, by href.
func (s *Store) DAVEventTags(owner, calendar string) (map[string]*string, error) {
	tags := map[string]*string{}
	_, err := s.all(func(r sqlite.Row) struct{} {
		tags[r.Text(0)] = r.TextPtr(1)
		return struct{}{}
	}, "SELECT href, etag FROM dav_events WHERE owner = ?1 AND calendar = ?2", owner, calendar)
	return tags, err
}

// DAVEvent is an event by its address; nil when there is none.
func (s *Store) DAVEvent(owner, href string) (*EventRow, error) {
	event, ok, err := s.first(readEvent, "SELECT "+eventColumns+" FROM dav_events WHERE owner = ?1 AND href = ?2", owner, href)
	if err != nil || !ok {
		return nil, err
	}
	return &event, nil
}

// DAVEventsByUID are the events with an iCalendar UID, in any calendar.
func (s *Store) DAVEventsByUID(owner, uid string) ([]EventRow, error) {
	return s.all(readEvent, "SELECT "+eventColumns+" FROM dav_events WHERE owner = ?1 AND uid = ?2", owner, uid)
}

// DAVEventsBetween are the events whose occurrences may fall between from
// and to (milliseconds), by start.
func (s *Store) DAVEventsBetween(owner string, from, to int64) ([]EventRow, error) {
	return s.all(readEvent, "SELECT "+eventColumns+` FROM dav_events
		WHERE owner = ?1 AND start_ms < ?3 AND end_ms > ?2 ORDER BY start_ms`, owner, from, to)
}

// PutDAVEvent keeps an event, replacing the one at the same address.
func (s *Store) PutDAVEvent(owner string, e *EventRow) error {
	_, err := s.exec(`INSERT INTO dav_events (owner, href, calendar, etag, uid, data, start_ms, end_ms) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)
		ON CONFLICT (owner, href) DO UPDATE SET calendar = excluded.calendar, etag = excluded.etag, uid = excluded.uid,
		  data = excluded.data, start_ms = excluded.start_ms, end_ms = excluded.end_ms`,
		owner, e.Href, e.Calendar, e.ETag, e.UID, e.Data, e.StartMs, e.EndMs)
	return err
}

// DeleteDAVEvent removes an event.
func (s *Store) DeleteDAVEvent(owner, href string) error {
	_, err := s.exec("DELETE FROM dav_events WHERE owner = ?1 AND href = ?2", owner, href)
	return err
}

// DeleteDAVEventsOf forgets the events of a calendar no longer kept.
func (s *Store) DeleteDAVEventsOf(owner, calendar string) error {
	_, err := s.exec("DELETE FROM dav_events WHERE owner = ?1 AND calendar = ?2", owner, calendar)
	return err
}

// ClearDAVEvents forgets the events of every calendar.
func (s *Store) ClearDAVEvents(owner string) error {
	_, err := s.exec("DELETE FROM dav_events WHERE owner = ?1", owner)
	return err
}

// ClearDAV forgets everything CalDAV and CardDAV kept for an owner, contacts
// aside.
func (s *Store) ClearDAV(owner string) error {
	return s.tx(func(c *sqlite.Conn) error {
		for _, table := range []string{"dav_collections", "dav_cards", "dav_events"} {
			if _, err := c.Exec("DELETE FROM "+table+" WHERE owner = ?1", owner); err != nil {
				return err
			}
		}
		return nil
	})
}

// Package dav is calendars and contacts on a CalDAV/CardDAV server (RFC 4791,
// 6352): finding the server and its collections, the two-way sync of the
// contacts with one address book, the sync of the calendars' events into the
// store (from 30 days ago to a year ahead), and reading and changing the
// events themselves.
//
// The server is found from the address in Settings, the address the web
// server's admin offers (LOWMAIL_DAV_URL), or the e-mail domain (DNS SRV
// _caldavs/_carddavs, then /.well-known/caldav on the domain and on the mail
// server), with the mail account's credentials. Requests stay on that
// server's site; plain http and private addresses only where the shell allows
// them (the desktop, or a web server with LOWMAIL_DAV_PRIVATE_URLS), like the
// AI assistant.
//
// When a sync runs and what the interface asks for is up to the account's
// client, one sync or write at a time per account.
package dav

import "github.com/LowBloat/LowMail/internal/apperr"

// Policy is what the shell allows. The zero value is the web server's
// default: public HTTPS servers only, none offered.
type Policy struct {
	// Off: there are no calendars and contact sync here (LOWMAIL_DAV=off).
	Off bool
	// AllowPrivate lets users name private and loopback addresses and plain
	// http.
	AllowPrivate bool
	// ServerURL is the server the web server's admin offers
	// (LOWMAIL_DAV_URL), "" for none; it may be private. With one, sync is on
	// unless the user turns it off.
	ServerURL string
}

// Enabled reports whether calendars and contacts are on with these settings.
func (p Policy) Enabled(s Settings) bool {
	if s.Enabled != nil {
		return !p.Off && *s.Enabled
	}
	return !p.Off && p.ServerURL != ""
}

// Settings are the user's choices, as the store keeps them.
type Settings struct {
	// Enabled nil: on when the admin offers a server.
	Enabled *bool `json:"enabled"`
	// URL may be empty: the admin's server, else the one found from the
	// e-mail domain.
	URL string `json:"url"`
	// Username may be empty: the mail account's.
	Username string `json:"username"`
	// AddressBook the contacts sync with; nil: the first.
	AddressBook *string `json:"addressBook"`
	// HiddenCalendars are left out of the Agenda (and not kept).
	HiddenCalendars []string `json:"hiddenCalendars"`
	// DefaultCalendar is where new events and accepted invitations go; nil:
	// the first writable calendar shown.
	DefaultCalendar *string `json:"defaultCalendar"`
}

// State is what the engine remembers between syncs, as the store keeps it.
type State struct {
	// Key has the settings that the addresses below were found with.
	Key             string  `json:"key"`
	Base            *string `json:"base"`
	CalendarHome    *string `json:"calendarHome"`
	AddressBookHome *string `json:"addressbookHome"`
	// Book is the address book the cards in the store belong to.
	Book *string `json:"book"`
	// LastSync in milliseconds since the epoch.
	LastSync *int64        `json:"lastSync"`
	Error    *apperr.Error `json:"error"`
	// Conflicts are the contacts changed on both sides in the last sync (kept
	// as copies).
	Conflicts int `json:"conflicts"`
}

// CollectionView is a calendar or address book, as Settings and the Agenda
// show it.
type CollectionView struct {
	Href     string  `json:"href"`
	Name     string  `json:"name"`
	Color    *string `json:"color"`
	ReadOnly bool    `json:"readonly"`
	// Shown: a calendar that is in the Agenda.
	Shown bool `json:"shown"`
}

// Status is what dav.status answers.
type Status struct {
	Available bool     `json:"available"`
	Enabled   bool     `json:"enabled"`
	Settings  Settings `json:"settings"`
	// DefaultUsername is the account's user name, used when Username is
	// empty.
	DefaultUsername string  `json:"defaultUsername"`
	ServerURL       *string `json:"serverUrl"`
	AllowPrivate    bool    `json:"allowPrivate"`
	// Connected: a server was found with the current settings.
	Connected    bool             `json:"connected"`
	AddressBooks []CollectionView `json:"addressBooks"`
	Calendars    []CollectionView `json:"calendars"`
	// LinkedBook is the address book the contacts sync with.
	LinkedBook *string       `json:"linkedBook"`
	LastSync   *int64        `json:"lastSync"`
	Syncing    bool          `json:"syncing"`
	Error      *apperr.Error `json:"error"`
	Conflicts  int           `json:"conflicts"`
	// Cards counts the contacts linked to cards.
	Cards int `json:"cards"`
}

// CalendarOutcome is what became of an invitation in the calendar: Saved,
// Removed, Unchanged or Failed.
type CalendarOutcome struct {
	Type string `json:"type"`
	// Calendar is the name of the one it was saved in.
	Calendar *string `json:"calendar,omitzero"`
	// Message says why it failed.
	Message *string `json:"message,omitzero"`
}

var (
	Removed = CalendarOutcome{Type: "removed"}
	// Unchanged: there was nothing to change (declining an event that is not
	// in a calendar).
	Unchanged = CalendarOutcome{Type: "unchanged"}
)

// Saved in the calendar with this name.
func Saved(calendar string) CalendarOutcome {
	return CalendarOutcome{Type: "saved", Calendar: &calendar}
}

// Failed for the reason in message.
func Failed(message string) CalendarOutcome {
	return CalendarOutcome{Type: "failed", Message: &message}
}

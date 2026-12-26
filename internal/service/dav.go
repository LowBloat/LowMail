package service

import (
	"context"
	"encoding/json/jsontext"
	"sync/atomic"
	"time"

	"github.com/LowBloat/LowMail/internal/calendar"
	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/scheduled"
)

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
	return nil, errMissing
}

// davSync brings calendars and contacts up to date and tells what came of it.
func (c *Client) davSync(ctx context.Context) dav.Status { return dav.Status{} }

// davFileInvite puts an event the user answered into the calendar, or takes
// it out when they declined; nil when calendars are off.
func (c *Client) davFileInvite(ctx context.Context, cal *calendar.Component, status model.PartStat) *dav.CalendarOutcome {
	return nil
}

// inCalendar reports whether an event is in one of the user's calendars.
func (c *Client) inCalendar(eventUID string) bool { return false }

// inviteRef names an event in a message.
type inviteRef struct {
	Folder   string `json:"folder"`
	UID      uint32 `json:"uid"`
	Part     string `json:"part"`
	EventUID string `json:"eventUid"`
}

// addToCalendar puts the event of a message in a calendar, by its address;
// nil: the usual one.
func (c *Client) addToCalendar(ctx context.Context, event inviteRef, calendar *string) (dav.CalendarOutcome, error) {
	return dav.CalendarOutcome{}, errMissing
}

func (c *Client) removeFromCalendar(ctx context.Context, event inviteRef) (dav.CalendarOutcome, error) {
	return dav.CalendarOutcome{}, errMissing
}

package service

import (
	"context"
	"encoding/json/jsontext"

	"github.com/LowBloat/LowMail/internal/model"
)

// The keys of the screener in the store: its settings and lists, and the
// senders known when it was turned on.
const (
	screenerKey      = "screener"
	screenerKnownKey = "screenerKnown"
)

// screenedSender is an allowed or blocked sender.
type screenedSender struct {
	Email string  `json:"email"`
	Name  *string `json:"name,omitzero"`
	// At is when, in milliseconds since the epoch.
	At int64 `json:"at"`
}

// screenerSettings is what the interface shows of the screener.
type screenerSettings struct {
	Enabled bool `json:"enabled"`
	// Folder is the Screener folder, once created.
	Folder  *string          `json:"folder"`
	Allowed []screenedSender `json:"allowed"`
	Blocked []screenedSender `json:"blocked"`
}

// senderGroup is the messages of one sender that wait in the Screener folder.
type senderGroup struct {
	Sender model.Address `json:"sender"`
	Count  uint32        `json:"count"`
	Unread uint32        `json:"unread"`
	// Latest is the date of the newest message.
	Latest int64 `json:"latest"`
	// Messages are the newest ones.
	Messages []model.MessageSummary `json:"messages"`
}

// screenerDecision is what allowing or blocking a sender did: where their
// messages went, for undo.
type screenerDecision struct {
	Email string `json:"email"`
	Moved *moved `json:"moved"`
}

// dispatchScreener answers the screener.* methods.
func (c *Client) dispatchScreener(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	return nil, errMissing
}

// screenArrived screens messages that the watcher saw arrive in the inbox and
// returns those it moved out. After an error they stay where they are, and
// screenSinceMark takes them the next time.
func (c *Client) screenArrived(ctx context.Context, validity uint32, uids []uint32) (gone []uint32) {
	return nil
}

// screenSinceMark screens what arrived in the inbox since the last message
// screened, when the watcher (re)connects.
func (c *Client) screenSinceMark(ctx context.Context, validity, uidNext uint32) {}

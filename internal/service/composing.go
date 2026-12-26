package service

import (
	"context"

	"github.com/LowBloat/LowMail/internal/compose"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/sieve"
)

// identities are the senders the user writes as: at least one, made from the
// account the first time.
func (c *Client) identities() ([]model.Identity, error) {
	a := c.Account()
	return c.store.IdentitiesOrDefault(c.owner, a.Email, a.Name)
}

// myAddresses are the account's address and those of its identities, in lower
// case.
func (c *Client) myAddresses() map[string]bool {
	mine := map[string]bool{netx.LowerASCII(c.Account().Email): true}
	// Without the identities the account's own address still counts.
	list, _ := c.identities()
	for _, i := range list {
		mine[netx.LowerASCII(i.Email)] = true
	}
	return mine
}

// prepare is a new message, or an answer to, a copy of or the draft in
// source. Files that go along are uploads by then.
func (c *Client) prepare(ctx context.Context, mode model.ComposeMode, source *model.MessageRef, html bool, style compose.QuoteStyle) (model.Draft, error) {
	return model.Draft{}, errMissing
}

// sender is who draft goes out as, and the identity, if it is one.
func (c *Client) sender(draft *model.Draft) (from model.Address, identity *model.Identity, err error) {
	return from, nil, errMissing
}

// envelope adds the automatic Bcc and Reply-To of the identity to draft,
// checks every address and returns the sender and the recipients. It changes
// draft only by replacing its slices, so a copy of a draft can be given to
// it just to check.
func (c *Client) envelope(draft *model.Draft) (from model.Address, recipients []string, err error) {
	return from, nil, errMissing
}

// appendUnique stores a message in folder and returns its UID there, 0 when
// it is not known. After a lost connection it looks for messageID before it
// tries again, so the message is never stored twice.
func (c *Client) appendUnique(ctx context.Context, folder string, flags []string, raw []byte, messageID string) (uid uint32, err error) {
	return 0, errMissing
}

// saveDraft saves draft in Drafts, in place of its last save, and returns it
// with its new DraftRef.
func (c *Client) saveDraft(ctx context.Context, draft model.Draft) (model.Draft, error) {
	return model.Draft{}, errMissing
}

func (c *Client) discardDraft(ctx context.Context, ref model.MessageRef) error { return errMissing }

// send sends draft now: SMTP, copy in Sent (saveCopy), flags of the message
// it answers, the draft removed, reminder, addresses collected.
func (c *Client) send(ctx context.Context, draft model.Draft, saveCopy bool) (model.SendResult, error) {
	return model.SendResult{}, errMissing
}

// sendResolved is send with the files at hand, in the order of the draft's
// attachments. From SMTP on it goes on even when ctx ends (mustFinish), and
// what fails after that is a warning, not an error: the message is out.
func (c *Client) sendResolved(ctx context.Context, draft model.Draft, files []model.ResolvedAttachment, saveCopy bool) (model.SendResult, error) {
	return model.SendResult{}, errMissing
}

// sendLater checks draft and holds it in the outbox until sendAt.
func (c *Client) sendLater(draft model.Draft, saveCopy bool, sendAt int64) (model.OutboxItem, error) {
	return model.OutboxItem{}, errMissing
}

// deliverHeld sends a message from the outbox; see outbox.Sender.
func (c *Client) deliverHeld(ctx context.Context, draft model.Draft, saveCopy bool) (_ model.SendResult, rescued *model.Draft, _ error) {
	return model.SendResult{}, nil, errMissing
}

// sendReceipt sends the read receipt a message asked for and flags it.
func (c *Client) sendReceipt(ctx context.Context, folder string, uid uint32) error { return errMissing }

// unsubscribe leaves the mailing list of a message: in the best way it
// offers, or by method after that failed.
func (c *Client) unsubscribe(ctx context.Context, folder string, uid uint32, method *model.UnsubscribeMethod, saveCopy bool) (model.UnsubscribeResult, error) {
	return model.UnsubscribeResult{}, errMissing
}

// filters are the rules and the vacation reply on the ManageSieve server.
func (c *Client) filters(ctx context.Context) (*sieve.State, error) { return nil, errMissing }

func (c *Client) saveFilters(ctx context.Context, filters *sieve.Filters) error { return errMissing }

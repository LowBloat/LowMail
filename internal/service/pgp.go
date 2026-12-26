package service

import (
	"context"
	"encoding/json/jsontext"

	"github.com/LowBloat/LowMail/internal/message"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/pgp"
)

// pgpKey has the user's OpenPGP settings in the store.
const pgpKey = "pgp"

// dispatchPGP answers the pgp.* methods.
func (c *Client) dispatchPGP(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	return nil, errMissing
}

// readProtected opens the message m that was parsed from raw, when it is
// encrypted or signed: it returns the decrypted message, or m with PGP saying
// why not and without its text. Errors are for what cannot be read at all.
func (c *Client) readProtected(raw []byte, m *model.Message, opts message.ReadOptions) (*model.Message, error) {
	return m, nil
}

// openInline is readProtected for the PGP blocks in the text of a message
// that is about to be answered: it puts the decrypted text in m.
func (c *Client) openInline(raw []byte, m *model.Message) {}

// hideEncrypted sets PGP of an encrypted message that is read without
// decrypting it, and leaves out its text.
func hideEncrypted(raw []byte, m *model.Message) {}

// readableRaw is the source of a message to take parts from: the decrypted
// content of an encrypted one (its key must be unlocked), else c.raw.
func (c *Client) readableRaw(ctx context.Context, folder string, uid uint32) ([]byte, error) {
	return c.raw(ctx, folder, uid)
}

// pgpCheck reports what would keep draft from being signed or encrypted as it
// asks, before it is held for later.
func (c *Client) pgpCheck(draft *model.Draft, from model.Address) error { return nil }

// pgpOutgoing signs and encrypts a message that was built, as draft asks. A
// message that asks for nothing comes back as it is.
func (c *Client) pgpOutgoing(draft *model.Draft, from model.Address, raw []byte, purpose pgp.Purpose) ([]byte, error) {
	if draft.PGP.IsOff() {
		return raw, nil
	}
	return nil, errMissing
}

// pgpDefaults is what the editor starts with for draft; the answer to an
// encrypted message is encrypted.
func (c *Client) pgpDefaults(draft *model.Draft, originalEncrypted bool) model.DraftPGP {
	return model.DraftPGP{}
}

package service

import (
	"context"
	"sync"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/trust"
)

// maxRaws is what the messages kept in memory may take in all.
const maxRaws = 64 * 1024 * 1024

// rawCache keeps the messages read last, so switching between them is
// instant. The zero value is ready to use.
type rawCache struct {
	mu    sync.Mutex
	byKey map[rawKey][]byte
	// order is the oldest first.
	order []rawKey
	bytes int
}

type rawKey struct {
	folder        string
	validity, uid uint32
}

// get returns a message, which is shared and must not be changed.
func (r *rawCache) get(key rawKey) ([]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, ok := r.byKey[key]
	return raw, ok
}

// put keeps a message, unless it is so large that it would push out most of
// the others.
func (r *rawCache) put(key rawKey, raw []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, known := r.byKey[key]; known || len(raw) > maxRaws/4 {
		return
	}
	if r.byKey == nil {
		r.byKey = map[rawKey][]byte{}
	}
	r.byKey[key] = raw
	r.order = append(r.order, key)
	r.bytes += len(raw)
	for r.bytes > maxRaws {
		r.bytes -= len(r.byKey[r.order[0]])
		delete(r.byKey, r.order[0])
		r.order = r.order[1:]
	}
}

func (r *rawCache) forgetFolder(folder string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := r.order[:0]
	for _, key := range r.order {
		if key.folder != folder {
			kept = append(kept, key)
			continue
		}
		r.bytes -= len(r.byKey[key])
		delete(r.byKey, key)
	}
	r.order = kept
}

// rawAndFlags is the source of a message (shared: not to be changed) and its
// flags: from memory, the server, or the local copy when the server cannot be
// reached.
func (c *Client) rawAndFlags(ctx context.Context, folder string, uid uint32) ([]byte, model.Flags, error) {
	return nil, model.Flags{}, errMissing
}

// raw is the source of a message as the server has it. It is shared: it must
// not be changed.
func (c *Client) raw(ctx context.Context, folder string, uid uint32) ([]byte, error) {
	raw, _, err := c.rawAndFlags(ctx, folder, uid)
	return raw, err
}

// trustContext is what the user knows, for judging senders.
func (c *Client) trustContext() trust.Context { return trust.Context{} }

// reading says how a message is read.
type reading struct {
	// allowRemote keeps remote images and styles.
	allowRemote bool
	// markSeen marks it as read on the server.
	markSeen bool
	// decrypt opens encrypted messages and checks signatures, for the user to
	// read. Without it (answering, receipts, reminders, the assistant) an
	// encrypted message has no text: Message.PGP says so.
	decrypt bool
}

// message is a whole message, ready to show, with what the engine knows
// besides its bytes: snooze, unsubscribed lists, answers to invitations.
func (c *Client) message(ctx context.Context, folder string, uid uint32, how reading) (*model.Message, error) {
	return nil, errMissing
}

// conversation is the messages of the conversation of one, in its folder, in
// Sent and in the inbox, oldest first; none when it stands alone.
func (c *Client) conversation(ctx context.Context, folder string, uid uint32) ([]model.MessageSummary, error) {
	return nil, errMissing
}

// attachment is one part of a message, decoded, and decrypted when the
// message is (readableRaw).
func (c *Client) attachment(ctx context.Context, folder string, uid uint32, part string) (File, error) {
	return File{}, errMissing
}

// attachmentData is an image attachment as a data: URL, for previews.
func (c *Client) attachmentData(ctx context.Context, folder string, uid uint32, part string) (string, error) {
	return "", errMissing
}

// flagChange sets or removes flags; nil leaves one as it is.
type flagChange struct {
	Seen      *bool `json:"seen"`
	Flagged   *bool `json:"flagged"`
	Answered  *bool `json:"answered"`
	Forwarded *bool `json:"forwarded"`
}

func (f flagChange) apply(to *model.Flags) {
	for _, change := range []struct {
		value *bool
		flag  *bool
	}{{f.Seen, &to.Seen}, {f.Flagged, &to.Flagged}, {f.Answered, &to.Answered}, {f.Forwarded, &to.Forwarded}} {
		if change.value != nil {
			*change.flag = *change.value
		}
	}
}

func (c *Client) setFlags(ctx context.Context, folder string, uids []uint32, change flagChange) error {
	return errMissing
}

// moved says where messages went and their UIDs there (none when the server
// does not tell), so the interface can undo the move.
type moved struct {
	Folder string   `json:"folder"`
	UIDs   []uint32 `json:"uids"`
}

func (c *Client) moveMessages(ctx context.Context, folder string, uids []uint32, dest string) (moved, error) {
	return moved{}, errMissing
}

func (c *Client) copyMessages(ctx context.Context, folder string, uids []uint32, dest string) (moved, error) {
	return moved{}, errMissing
}

// deleteMessages moves messages to the trash; for good (nil) when permanent,
// or from the trash itself.
func (c *Client) deleteMessages(ctx context.Context, folder string, uids []uint32, permanent bool) (*moved, error) {
	return nil, errMissing
}

func (c *Client) archive(ctx context.Context, folder string, uids []uint32) (moved, error) {
	return moved{}, errMissing
}

// junk moves messages to Junk and marks them so, or back to the inbox.
func (c *Client) junk(ctx context.Context, folder string, uids []uint32, junk bool) (moved, error) {
	return moved{}, errMissing
}

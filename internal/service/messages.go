package service

import (
	"cmp"
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"sync"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/envelope"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/message"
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

// rawMessage is a message as rawAndFlags finds it.
type rawMessage struct {
	raw   []byte
	flags model.Flags
}

// rawAndFlags is the source of a message (shared: not to be changed) and its
// flags: from memory, the server, or the local copy when the server cannot be
// reached.
func (c *Client) rawAndFlags(ctx context.Context, folder string, uid uint32) ([]byte, model.Flags, error) {
	local := c.local()
	found, err := c.orCopy(ctx, func() (rawMessage, error) {
		return c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) (rawMessage, error) {
			sel, err := conn.Select(ctx, folder)
			if err != nil {
				return rawMessage{}, err
			}
			key := rawKey{folder, sel.UIDValidity, uid}
			raw, known := c.raws.get(key)
			if !known && local != nil {
				// An error is the copy's trouble: the server has the message.
				if raw, known, _ = local.Body(folder, sel.UIDValidity, uid); known {
					c.raws.put(key, raw)
				}
			}
			if known {
				flags, err := conn.FetchFlags(ctx, []uint32{uid})
				if err != nil {
					return rawMessage{}, err
				}
				if now, there := flags[uid]; there {
					return rawMessage{raw, now}, nil
				}
				c.copyRemoved(folder, []uint32{uid})
				return rawMessage{}, apperr.NewNotFound("The message no longer exists. It may have been moved or deleted.")
			}
			raw, flags, err := conn.FetchRaw(ctx, uid)
			if err != nil {
				return rawMessage{}, err
			}
			c.keepBody(folder, sel.UIDValidity, uid, raw)
			c.raws.put(key, raw)
			return rawMessage{raw, flags}, nil
		})
	}, func() (rawMessage, bool) {
		raw, flags, ok := c.rawFromCopy(folder, uid)
		return rawMessage{raw, flags}, ok
	})
	return found.raw, found.flags, err
}

// raw is the source of a message as the server has it. It is shared: it must
// not be changed.
func (c *Client) raw(ctx context.Context, folder string, uid uint32) ([]byte, error) {
	raw, _, err := c.rawAndFlags(ctx, folder, uid)
	return raw, err
}

// trustContext is what the user knows, for judging senders: the domains of
// the account, and those of the user's own addresses, contacts and people
// written to.
func (c *Client) trustContext() trust.Context {
	a := c.Account()
	var known trust.Context
	// Without the contacts and identities the account's own domain still
	// counts.
	known.KnownDomains, _ = c.store.ContactDomains(c.owner)
	identities, _ := c.identities()
	if own, ok := address.DomainOf(a.Email); ok {
		known.AccountDomains = append(known.AccountDomains, own)
		known.KnownDomains = append(known.KnownDomains, own)
	}
	known.AccountDomains = append(known.AccountDomains, strings.ToLower(strings.TrimSpace(a.IMAP.Host)))
	for _, i := range identities {
		if domain, ok := address.DomainOf(i.Email); ok {
			known.KnownDomains = append(known.KnownDomains, domain)
		}
	}
	slices.Sort(known.KnownDomains)
	known.KnownDomains = slices.Compact(known.KnownDomains)
	return known
}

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
// besides its bytes: unsubscribed lists and answers to invitations.
func (c *Client) message(ctx context.Context, folder string, uid uint32, how reading) (*model.Message, error) {
	raw, flags, err := c.rawAndFlags(ctx, folder, uid)
	if err != nil {
		return nil, err
	}
	opts := message.ReadOptions{AllowRemote: how.allowRemote, Trust: c.trustContext()}
	m, err := message.Parse(raw, folder, uid, flags, opts)
	if err != nil {
		return nil, err
	}
	if how.decrypt {
		if m, err = c.readProtected(raw, m, opts); err != nil {
			return nil, err
		}
	} else {
		hideEncrypted(raw, m)
	}
	if info := m.UnsubscribeInfo; info != nil {
		if info.UnsubscribedAt, err = c.store.UnsubscribedAt(c.owner, info.List); err != nil {
			return nil, err
		}
	}
	c.annotateInvites(m)
	c.keepText(m)
	// Offline the message stays unread: changes need the server.
	if how.markSeen && !m.Flags.Seen && !c.offlineNow() {
		err := c.setFlags(ctx, folder, []uint32{uid}, flagChange{Seen: model.Ptr(true)})
		if err == nil {
			m.Flags.Seen = true
		} else if !apperr.Is(err, apperr.Network) || c.local() == nil {
			return nil, err
		}
	}
	return m, nil
}

// conversation is the messages of the conversation of one, in its folder, in
// Sent and in the inbox, oldest first; none when it stands alone.
func (c *Client) conversation(ctx context.Context, folder string, uid uint32) ([]model.MessageSummary, error) {
	raw, err := c.raw(ctx, folder, uid)
	if err != nil {
		return nil, err
	}
	head := envelope.SummaryFromHeaders(raw, envelope.Fetched{Folder: folder, UID: uid})
	ids := slices.Clone(head.References)
	for _, id := range []*string{head.InReplyTo, head.MessageID} {
		if id != nil {
			ids = append(ids, *id)
		}
	}
	ids = slices.Compact(ids)
	// Offline the message is shown alone.
	if len(ids) == 0 || c.offlineNow() {
		return nil, nil
	}
	folders := []string{folder}
	sent, ok, err := c.rolePath(ctx, model.RoleSent)
	if err != nil {
		return nil, err
	}
	if ok && sent != folder {
		folders = append(folders, sent)
	}
	if !slices.Contains(folders, inbox) {
		folders = append(folders, inbox)
	}
	var found []model.MessageSummary
	for _, folder := range folders {
		// What one folder does not tell is missing from the answer.
		items, _ := c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) ([]model.MessageSummary, error) {
			sel, err := conn.Select(ctx, folder)
			if err != nil || sel.Exists == 0 {
				return nil, err
			}
			uids, err := conn.RelatedUIDs(ctx, ids)
			if err != nil {
				return nil, err
			}
			return conn.FetchSummaries(ctx, folder, uids)
		})
		found = append(found, items...)
	}
	// The same message can be in two folders, as one sent to oneself is.
	seen := map[string]bool{}
	found = slices.DeleteFunc(found, func(m model.MessageSummary) bool {
		if m.MessageID == nil {
			return false
		}
		again := seen[*m.MessageID]
		seen[*m.MessageID] = true
		return again
	})
	slices.SortStableFunc(found, func(a, b model.MessageSummary) int { return cmp.Compare(a.Date, b.Date) })
	if len(found) < 2 {
		return nil, nil
	}
	return found, nil
}

// attachment is one part of a message, decoded, and decrypted when the
// message is (readableRaw).
func (c *Client) attachment(ctx context.Context, folder string, uid uint32, part string) (File, error) {
	raw, err := c.readableRaw(ctx, folder, uid)
	if err != nil {
		return File{}, err
	}
	file, err := message.ExtractPart(raw, part)
	if err != nil {
		return File{}, err
	}
	return File(*file), nil
}

// maxPreview is the largest image that gets a preview, in bytes.
const maxPreview = 8 * 1024 * 1024

// attachmentData is an image attachment as a data: URL, for previews.
func (c *Client) attachmentData(ctx context.Context, folder string, uid uint32, part string) (string, error) {
	file, err := c.attachment(ctx, folder, uid, part)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(file.ContentType, "image/") || file.ContentType == "image/svg+xml" {
		return "", apperr.NewInvalid("Only images have a preview.")
	}
	if len(file.Data) > maxPreview {
		return "", apperr.New(apperr.TooLarge, "The image is too large for a preview.")
	}
	return "data:" + file.ContentType + ";base64," + base64.StdEncoding.EncodeToString(file.Data), nil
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

// names are the flags to add and to remove, as the server names them.
func (f flagChange) names() (add, remove []string) {
	for _, change := range []struct {
		value *bool
		name  string
	}{{f.Seen, `\Seen`}, {f.Flagged, `\Flagged`}, {f.Answered, `\Answered`}, {f.Forwarded, "$Forwarded"}} {
		switch {
		case change.value == nil:
		case *change.value:
			add = append(add, change.name)
		default:
			remove = append(remove, change.name)
		}
	}
	return add, remove
}

func (c *Client) setFlags(ctx context.Context, folder string, uids []uint32, change flagChange) error {
	add, remove := change.names()
	if len(uids) == 0 || len(add)+len(remove) == 0 {
		return nil
	}
	err := c.inFolder(ctx, twice, folder, func(ctx context.Context, conn *imap.Conn) error {
		return conn.StoreFlags(ctx, uids, add, remove)
	})
	if err == nil {
		c.copyFlagsChanged(folder, uids, change)
	}
	return err
}

// moved says where messages went and their UIDs there (none when the server
// does not tell), so the interface can undo the move.
type moved struct {
	Folder string   `json:"folder"`
	UIDs   []uint32 `json:"uids"`
}

func (c *Client) moveMessages(ctx context.Context, folder string, uids []uint32, dest string) (moved, error) {
	if folder == dest || len(uids) == 0 {
		return moved{Folder: dest}, nil
	}
	created, err := c.transfer(ctx, folder, uids, dest, (*imap.Conn).MoveUIDs)
	if err != nil {
		return moved{}, err
	}
	c.copyRemoved(folder, uids)
	c.emit(model.EventFolderChanged{Folder: dest})
	return moved{Folder: dest, UIDs: created}, nil
}

func (c *Client) copyMessages(ctx context.Context, folder string, uids []uint32, dest string) (moved, error) {
	created, err := c.transfer(ctx, folder, uids, dest, (*imap.Conn).CopyUIDs)
	if err != nil {
		return moved{}, err
	}
	c.emit(model.EventFolderChanged{Folder: dest})
	return moved{Folder: dest, UIDs: created}, nil
}

// transfer moves or copies messages, once (a second try could make another
// copy of them), and returns their new UIDs.
func (c *Client) transfer(ctx context.Context, folder string, uids []uint32, dest string,
	how func(conn *imap.Conn, ctx context.Context, uids []uint32, dest string) ([]uint32, error),
) (created []uint32, err error) {
	return c.withConn(ctx, once, func(ctx context.Context, conn *imap.Conn) ([]uint32, error) {
		if _, err := conn.Select(ctx, folder); err != nil {
			return nil, err
		}
		return how(conn, ctx, uids, dest)
	})
}

// deleteMessages moves messages to the trash; for good (nil) when permanent,
// from the trash itself, or when there is no trash.
func (c *Client) deleteMessages(ctx context.Context, folder string, uids []uint32, permanent bool) (*moved, error) {
	if !permanent {
		trash, ok, err := c.rolePath(ctx, model.RoleTrash)
		if err != nil {
			return nil, err
		}
		if ok && trash != folder {
			done, err := c.moveMessages(ctx, folder, uids, trash)
			return &done, err
		}
	}
	// Twice does no harm, for a UID never becomes another message's, and a
	// draft left behind looks like one that still has to be sent.
	err := c.inFolder(ctx, twice, folder, func(ctx context.Context, conn *imap.Conn) error { return conn.DeleteUIDs(ctx, uids) })
	if err == nil {
		c.copyRemoved(folder, uids)
	}
	return nil, err
}

func (c *Client) archive(ctx context.Context, folder string, uids []uint32) (moved, error) {
	dest, err := c.ensureRole(ctx, model.RoleArchive)
	if err != nil {
		return moved{}, err
	}
	return c.moveMessages(ctx, folder, uids, dest)
}

// junk moves messages to Junk and marks them so, or back to the inbox.
func (c *Client) junk(ctx context.Context, folder string, uids []uint32, junk bool) (moved, error) {
	dest, add, remove := inbox, "$NotJunk", "$Junk"
	if junk {
		var err error
		if dest, err = c.ensureRole(ctx, model.RoleJunk); err != nil {
			return moved{}, err
		}
		add, remove = remove, add
	}
	err := c.inFolder(ctx, twice, folder, func(ctx context.Context, conn *imap.Conn) error {
		// A server without keywords refuses; the move still matters.
		if err := conn.StoreFlags(ctx, uids, []string{add}, []string{remove}); apperr.IsConnection(err) {
			return err
		}
		return nil
	})
	if err != nil {
		return moved{}, err
	}
	return c.moveMessages(ctx, folder, uids, dest)
}

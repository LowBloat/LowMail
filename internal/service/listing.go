package service

import (
	"cmp"
	"context"
	"slices"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
)

const (
	// maxPage is the most messages in a page of a list.
	maxPage = 500
	// maxFound is the most results of a search in every folder.
	maxFound = 300
	// linksBatch is how many messages one command fetches the conversation
	// links of.
	linksBatch = 2000
)

// listQuery is what a page of the message list shows.
type listQuery struct {
	folder        string
	offset, limit uint32
	sort          model.Sort
	filter        *model.Filter
}

// bounded is q with a page of a sensible size.
func (q listQuery) bounded() listQuery {
	q.limit = min(max(q.limit, 1), maxPage)
	return q
}

// list is a page of a folder, with messages back from snooze on top.
func (c *Client) list(ctx context.Context, q listQuery) (*model.MessagePage, error) {
	return c.page(ctx, q.bounded(), false)
}

// listConversations is list grouped by conversation (the page has Threads):
// each one in the place of its first message in list order, followed by its
// other messages.
func (c *Client) listConversations(ctx context.Context, q listQuery) (*model.MessagePage, error) {
	return c.page(ctx, q.bounded(), true)
}

// listCached is the page as the local copy has it, at once, to show while the
// server's answer comes; nil when it does not have the folder.
func (c *Client) listCached(q listQuery, grouped bool) *model.MessagePage {
	if q.filter.Query != nil && imap.ValidateQuery(q.filter.Query) != nil {
		return nil
	}
	page, _ := c.pageFromCopy(q.bounded(), grouped, c.offlineNow())
	return page
}

func (c *Client) page(ctx context.Context, q listQuery, grouped bool) (*model.MessagePage, error) {
	back := c.backFromSnooze(q.folder, q.sort)
	local := c.local()
	page, err := c.orCopy(ctx, func() (*model.MessagePage, error) {
		unlock, err := c.lockCopy(ctx, local)
		if err != nil {
			return nil, err
		}
		defer unlock()
		return c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) (*model.MessagePage, error) {
			sel, current, err := c.openFolder(ctx, conn, local, q.folder)
			if err != nil {
				return nil, err
			}
			uids, err := conn.SortedUIDs(ctx, q.sort, q.filter)
			if err != nil {
				return nil, err
			}
			if local != nil && q.filter.IsEmpty() {
				// Every message of the folder: the copy forgets the others.
				keep(local.Retain(q.folder, sel.UIDValidity, uids))
			}
			page := &model.MessagePage{Folder: q.folder, UIDValidity: sel.UIDValidity, Offset: q.offset}
			top, err := unreadOf(ctx, conn, q.folder, uids, back)
			if err != nil {
				return nil, err
			}
			if grouped {
				conversations, err := c.conversationsOf(ctx, conn, q.folder, sel.UIDValidity, uids)
				if err != nil {
					return nil, err
				}
				if len(top) > 0 {
					conversations = first(conversations, func(messages []uint32) bool {
						return slices.ContainsFunc(messages, func(uid uint32) bool { return top[uid] })
					})
				}
				page.Threads = &conversations
				uids = slices.Concat(conversations...)
			} else if len(top) > 0 {
				uids = first(uids, func(uid uint32) bool { return top[uid] })
			}
			page.UIDs, page.Total = uids, uint32(len(uids))
			page.Items, err = c.rows(ctx, conn, local, q.folder, sel, current, shown(uids, q))
			return page, err
		})
	}, func() (*model.MessagePage, bool) { return c.pageFromCopy(q, grouped, true) })
	if err != nil {
		return nil, err
	}
	if !page.Offline {
		c.markSnoozed(page.Items)
	}
	return page, nil
}

// shown is the page of uids that q asks for.
func shown(uids []uint32, q listQuery) []uint32 {
	start := min(uint64(q.offset), uint64(len(uids)))
	end := min(start+uint64(q.limit), uint64(len(uids)))
	return uids[start:end]
}

// unreadOf are the unread messages among those of uids that are back from
// snooze: they go on top of the list until they are read.
func unreadOf(ctx context.Context, conn *imap.Conn, folder string, uids []uint32, back map[uint32]bool) (map[uint32]bool, error) {
	if len(back) == 0 {
		return nil, nil
	}
	present := slices.DeleteFunc(slices.Clone(uids), func(uid uint32) bool { return !back[uid] })
	if len(present) == 0 {
		return nil, nil
	}
	flags, err := conn.FetchFlags(ctx, present)
	if err != nil {
		return nil, err
	}
	unread := map[uint32]bool{}
	for uid, f := range flags {
		if !f.Seen {
			unread[uid] = true
		}
	}
	return unread, nil
}

// first is list with the items that are wanted first, and otherwise in the
// same order.
func first[T any](list []T, wanted func(T) bool) []T {
	out := make([]T, 0, len(list))
	for _, x := range list {
		if wanted(x) {
			out = append(out, x)
		}
	}
	for _, x := range list {
		if !wanted(x) {
			out = append(out, x)
		}
	}
	return out
}

// conversationsOf groups the messages of order, in the folder that conn has
// selected, by conversation: from what c.threads knows, the server's THREAD,
// or the links of every message, which are fetched once per UIDVALIDITY and
// then only for new messages.
func (c *Client) conversationsOf(ctx context.Context, conn *imap.Conn, folder string, validity uint32, order []uint32) ([][]uint32, error) {
	if known, ok := c.threads.Ready(folder, validity, order); ok {
		return known, nil
	}
	if conn.Caps().Has("THREAD=REFERENCES") && !c.noServerThreads && c.threads.TryServer(folder, validity) {
		answer, err := conn.ThreadReferences(ctx)
		if err == nil {
			return c.threads.SetServer(folder, validity, answer, order), nil
		}
		if !apperr.Is(err, apperr.Server) {
			return nil, err
		}
		c.threads.ServerRefused(folder, validity)
	}
	all, err := conn.AllUIDs(ctx)
	if err != nil {
		return nil, err
	}
	// Messages kept in the local copy need no trip to the server.
	missing := c.linksFromCopy(folder, validity, c.threads.Missing(folder, validity, all))
	// In batches, kept as they come: a retry after a timeout goes on where
	// this one stopped.
	for batch := range slices.Chunk(missing, linksBatch) {
		links, err := conn.ThreadLinks(ctx, batch)
		if err != nil {
			return nil, err
		}
		c.threads.AddLinks(folder, validity, links)
	}
	return c.threads.Regroup(folder, validity, all, order), nil
}

// summaries of some messages of a folder, in the order of uids; those gone
// are left out.
func (c *Client) summaries(ctx context.Context, folder string, uids []uint32) ([]model.MessageSummary, error) {
	local := c.local()
	return c.orCopy(ctx, func() ([]model.MessageSummary, error) {
		items, err := c.rowsOf(ctx, local, folder, func(ctx context.Context, _ *imap.Conn, _ imap.Selected) ([]uint32, error) { return uids, nil })
		if err == nil {
			c.markSnoozed(items)
		}
		return items, err
	}, func() ([]model.MessageSummary, bool) { return c.summariesFromCopy(folder, uids) })
}

// rowsOf are the summaries of the messages that pick chooses, in a folder it
// finds selected and local up to date with.
func (c *Client) rowsOf(ctx context.Context, local *cache.Cache, folder string, pick func(context.Context, *imap.Conn, imap.Selected) ([]uint32, error)) ([]model.MessageSummary, error) {
	unlock, err := c.lockCopy(ctx, local)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) ([]model.MessageSummary, error) {
		sel, current, err := c.openFolder(ctx, conn, local, folder)
		if err != nil {
			return nil, err
		}
		uids, err := pick(ctx, conn, sel)
		if err != nil || len(uids) == 0 {
			return nil, err
		}
		return c.rows(ctx, conn, local, folder, sel, current, uids)
	})
}

// searchAll searches every folder, newest first, at most maxFound.
func (c *Client) searchAll(ctx context.Context, filter *model.Filter) ([]model.MessageSummary, error) {
	// A mistake in the query is told here, not lost in every folder below.
	if filter.Query != nil {
		if err := imap.ValidateQuery(filter.Query); err != nil {
			return nil, err
		}
	}
	return c.orCopy(ctx, func() ([]model.MessageSummary, error) {
		folders, err := c.listFolders(ctx, false)
		if err != nil {
			return nil, err
		}
		local := c.local()
		if local != nil && c.isOffline() {
			// The folder list came from the copy.
			return nil, apperr.New(apperr.Network, "The server cannot be reached.")
		}
		var found []model.MessageSummary
		for i := range folders {
			if !folders[i].Selectable {
				continue
			}
			items, err := c.rowsOf(ctx, local, folders[i].Path, func(ctx context.Context, conn *imap.Conn, sel imap.Selected) ([]uint32, error) {
				if sel.Exists == 0 {
					return nil, nil
				}
				return conn.NewestUIDs(ctx, filter, maxFound)
			})
			if apperr.IsConnection(err) {
				return nil, err
			}
			// A folder that cannot be searched does not spoil the others.
			found = append(found, items...)
		}
		slices.SortStableFunc(found, func(a, b model.MessageSummary) int { return cmp.Compare(b.Date, a.Date) })
		found = found[:min(len(found), maxFound)]
		c.markSnoozed(found)
		return found, nil
	}, func() ([]model.MessageSummary, bool) { return c.searchCopy(filter, maxFound) })
}

package service

import (
	"context"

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

// list is a page of a folder, with messages back from snooze on top.
func (c *Client) list(ctx context.Context, q listQuery) (*model.MessagePage, error) {
	return nil, errMissing
}

// listCached is the page as the local copy has it, at once; nil when it does
// not have the folder.
func (c *Client) listCached(q listQuery, grouped bool) *model.MessagePage {
	page, _ := c.pageFromCopy(q, grouped, false)
	return page
}

// listConversations is list grouped by conversation (the page has Threads).
func (c *Client) listConversations(ctx context.Context, q listQuery) (*model.MessagePage, error) {
	return nil, errMissing
}

// conversationsOf groups the messages of order, in the folder that conn has
// selected, by conversation: from what c.threads knows, the server's THREAD,
// or the links of every message.
func (c *Client) conversationsOf(ctx context.Context, conn *imap.Conn, folder string, validity uint32, order []uint32) ([][]uint32, error) {
	return nil, errMissing
}

// summaries of some messages of a folder, in the order of uids; those gone
// are left out.
func (c *Client) summaries(ctx context.Context, folder string, uids []uint32) ([]model.MessageSummary, error) {
	return nil, errMissing
}

// searchAll searches every folder, newest first, at most maxFound.
func (c *Client) searchAll(ctx context.Context, filter *model.Filter) ([]model.MessageSummary, error) {
	return nil, errMissing
}

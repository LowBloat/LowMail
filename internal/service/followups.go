package service

import (
	"context"
	"encoding/json/jsontext"
	"log/slog"
	"maps"
	"slices"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/followup"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/store"
)

// The part of the follow-up reminders (package followup) that needs the
// mailbox: looking for replies, and for the message of a reminder.

// foldersWith are first and the folders with roles, without repeats; roles
// that no folder has are left out.
func (c *Client) foldersWith(ctx context.Context, first string, roles ...model.FolderRole) ([]string, error) {
	var paths []string
	if first != "" {
		paths = append(paths, first)
	}
	for _, role := range roles {
		path, ok, err := c.rolePath(ctx, role)
		if err != nil {
			return nil, err
		}
		if ok && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

// hasReply looks for an answer to a reminder's message; see followup.Checker.
func (c *Client) hasReply(ctx context.Context, r *store.FollowUpRecord) (bool, error) {
	search, ok := followup.NewSearch(r, slices.Collect(maps.Keys(c.myAddresses())))
	if !ok {
		return false, nil
	}
	folders, err := c.foldersWith(ctx, inbox, model.RoleArchive, model.RoleSnoozed)
	if err != nil {
		return false, err
	}
	for _, folder := range folders {
		found, err := c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) ([]model.MessageSummary, error) {
			return repliesIn(ctx, conn, folder, search)
		})
		if apperr.IsConnection(err) {
			return false, err
		}
		if err != nil {
			// A folder that went away, or refused the search: the others decide.
			slog.Debug("follow-up check skipped a folder", "error", err)
		}
		for i := range found {
			if search.Answers(&found[i]) {
				return true, nil
			}
		}
	}
	return false, nil
}

// repliesIn are the messages of folder that may be a reply (see
// followup.Search).
func repliesIn(ctx context.Context, conn *imap.Conn, folder string, search *followup.Search) ([]model.MessageSummary, error) {
	sel, err := conn.Select(ctx, folder)
	if err != nil || sel.Exists == 0 {
		return nil, err
	}
	id := `"<` + search.ID + `>"`
	uids, err := conn.Search(ctx, "UNDELETED OR HEADER In-Reply-To "+id+" HEADER References "+id)
	if err != nil {
		return nil, err
	}
	if search.Subject != "" {
		similar, err := conn.NewestUIDs(ctx, &model.Filter{Query: &model.Query{Kind: model.QueryAnd, Terms: []model.Query{
			{Kind: model.QuerySubject, Value: search.Subject},
			{Kind: model.QueryAfter, Date: search.Since},
		}}}, followup.SubjectMatches)
		if err != nil {
			return nil, err
		}
		uids = append(uids, similar...)
	}
	slices.Sort(uids)
	return conn.FetchSummaries(ctx, folder, slices.Compact(uids))
}

// recordSentFollowUp keeps the "remind me if nobody replies" of a message
// just sent; sent is its copy in Sent, nil when there is none. The message
// is out, so a failure is only logged.
func (c *Client) recordSentFollowUp(draft *model.Draft, messageID string, sent *model.MessageRef) {
	if draft.FollowUp == nil {
		return
	}
	now := nowMS()
	due, ok := draft.FollowUp.Due(now)
	if !ok {
		return
	}
	record := store.FollowUpRecord{
		Kind:      model.FollowUpNoReply,
		MessageID: model.Text(followup.BareID(messageID)),
		Subject:   draft.Subject,
		People:    slices.Concat(draft.To, draft.Cc, draft.Bcc),
		SentAt:    now,
		DueAt:     min(max(due, now+followup.MinAhead.Milliseconds()), now+scheduled.MaxAhead.Milliseconds()),
	}
	if sent != nil {
		record.Folder, record.UID = sent.Folder, sent.UID
	}
	if _, err := c.followUps.Add(record, now); err != nil {
		slog.Warn("follow-up reminder not kept", "error", err)
	}
}

// remindAbout is "remind me about this": the message comes up in the Follow
// up list at dueAt, in milliseconds since the epoch, and stays where it is.
func (c *Client) remindAbout(ctx context.Context, folder string, uid uint32, dueAt int64) (model.FollowUpItem, error) {
	now := nowMS()
	if err := followup.CheckDue(dueAt, now); err != nil {
		return model.FollowUpItem{}, err
	}
	found, err := c.summaries(ctx, folder, []uint32{uid})
	if err != nil {
		return model.FollowUpItem{}, err
	}
	if len(found) == 0 {
		return model.FollowUpItem{}, apperr.NewNotFound("The message no longer exists. It may have been moved or deleted.")
	}
	m := &found[0]
	return c.followUps.Add(store.FollowUpRecord{
		Kind:      model.FollowUpRemind,
		MessageID: model.Text(followup.BareID(model.Str(m.MessageID))),
		Folder:    folder,
		UID:       uid,
		Subject:   m.Subject,
		People:    m.From,
		SentAt:    m.Date,
		DueAt:     dueAt,
	}, now)
}

// locateFollowUp is where the message of a reminder is now: where it was
// recorded, else found by its Message-ID there, in Sent, the inbox or Archive;
// nil when it is gone.
func (c *Client) locateFollowUp(ctx context.Context, id string) (*model.MessageRef, error) {
	r, err := c.followUps.Get(id)
	if err != nil {
		return nil, err
	}
	messageID := model.Str(r.MessageID)
	if r.UID != 0 && r.Folder != "" {
		here, _ := c.summaries(ctx, r.Folder, []uint32{r.UID})
		if len(here) > 0 && (messageID == "" || followup.BareID(model.Str(here[0].MessageID)) == messageID) {
			return &model.MessageRef{Folder: r.Folder, UID: r.UID}, nil
		}
	}
	if messageID == "" {
		return nil, nil
	}
	folders, err := c.foldersWith(ctx, r.Folder, model.RoleSent, model.RoleInbox, model.RoleArchive)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(folders, inbox) {
		folders = append(folders, inbox)
	}
	for _, folder := range folders {
		uid, err := c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) (uint32, error) {
			sel, err := conn.Select(ctx, folder)
			if err != nil || sel.Exists == 0 {
				return 0, err
			}
			uid, _, err := conn.FindByMessageID(ctx, messageID)
			return uid, err
		})
		if apperr.IsConnection(err) {
			return nil, err
		}
		if err == nil && uid != 0 {
			if err := c.store.MoveFollowUp(c.owner, r.ID, folder, uid); err != nil {
				slog.Warn("the new place of a follow-up was not kept", "error", err)
			}
			return &model.MessageRef{Folder: folder, UID: uid}, nil
		}
	}
	return nil, nil
}

// dispatchFollowUps answers the followups.* methods.
func (c *Client) dispatchFollowUps(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	switch method {
	case "followups.list":
		return result(c.followUps.List())
	case "followups.remind":
		return answer(raw, func(p struct {
			messageParams
			DueAt int64 `json:"dueAt"`
		}) (model.FollowUpItem, error) {
			return c.remindAbout(ctx, p.Folder, p.UID, p.DueAt)
		})
	case "followups.reschedule":
		return answer(raw, func(p struct {
			idParams
			DueAt int64 `json:"dueAt"`
		}) (model.FollowUpItem, error) {
			return c.followUps.Reschedule(p.ID, p.DueAt, nowMS())
		})
	case "followups.delete":
		return perform(raw, func(p idParams) error { return c.followUps.Delete(p.ID) })
	case "followups.locate":
		return answer(raw, func(p idParams) (*model.MessageRef, error) { return c.locateFollowUp(ctx, p.ID) })
	}
	return nil, unknownMethod(method)
}

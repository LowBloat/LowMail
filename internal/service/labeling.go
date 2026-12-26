package service

import (
	"context"
	"log/slog"
	"slices"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/labels"
	"github.com/LowBloat/LowMail/internal/model"
)

// Labels are IMAP keywords on the messages ($label_work); their names and
// colours are kept with the settings (packages labels and store).

// labels are the user's labels, and whether the server takes new ones.
func (c *Client) labels(ctx context.Context) (model.LabelState, error) {
	defined, err := c.store.Labels(c.owner)
	if err != nil {
		return model.LabelState{}, err
	}
	canCreate, err := c.keywordsAllowed(ctx)
	if err != nil {
		return model.LabelState{}, err
	}
	return model.LabelState{Labels: defined, CanCreate: canCreate}, nil
}

// keywordsAllowed reports whether the server keeps new keywords, as it says
// of the inbox.
func (c *Client) keywordsAllowed(ctx context.Context) (bool, error) {
	return c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) (bool, error) {
		sel, err := conn.Select(ctx, inbox)
		return sel.NewKeywords, err
	})
}

// saveLabel creates a label, or renames or recolours one: its keyword stays,
// so no message changes.
func (c *Client) saveLabel(ctx context.Context, label model.Label) (model.Label, error) {
	defined, err := c.store.Labels(c.owner)
	if err != nil {
		return model.Label{}, err
	}
	known := label.ID != "" && slices.ContainsFunc(defined, func(l model.Label) bool { return l.ID == label.ID })
	if !known {
		allowed, err := c.keywordsAllowed(ctx)
		if err != nil {
			return model.Label{}, err
		}
		if !allowed {
			return model.Label{}, apperr.NewUnsupported("This server does not keep new keywords on messages, so labels cannot be created.")
		}
	}
	return c.store.SaveLabel(c.owner, label)
}

// deleteLabel deletes a label and takes its keyword off the messages of every
// folder, as far as the server allows: the definition goes anyway.
func (c *Client) deleteLabel(ctx context.Context, id string) error {
	label, err := c.store.DeleteLabel(c.owner, id)
	if err != nil || label == nil || !labels.ValidKeyword(label.Keyword) {
		return err
	}
	folders, err := c.listFolders(ctx, false)
	if err != nil {
		return err
	}
	labelled := &model.Filter{Query: &model.Query{Kind: model.QueryKeyword, Value: label.Keyword}}
	for i := range folders {
		if !folders[i].Selectable {
			continue
		}
		path := folders[i].Path
		purged, err := c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) (bool, error) {
			sel, err := conn.Select(ctx, path)
			if err != nil || sel.Exists == 0 {
				return false, err
			}
			uids, err := conn.SortedUIDs(ctx, model.DefaultSort(), labelled)
			if err != nil || len(uids) == 0 {
				return false, err
			}
			return true, conn.StoreFlags(ctx, uids, nil, []string{label.Keyword})
		})
		switch {
		case apperr.IsConnection(err):
			return err
		case err != nil:
			slog.Warn("label not removed", "folder", path, "error", err)
		case purged:
			c.emit(model.EventFolderChanged{Folder: path})
		}
	}
	return nil
}

// setLabels adds and removes labels, by keyword. Only those of labels that
// exist are added; any well-formed one can go.
func (c *Client) setLabels(ctx context.Context, folder string, uids []uint32, add, remove []string) error {
	defined, err := c.store.Labels(c.owner)
	if err != nil {
		return err
	}
	for _, keyword := range add {
		if !slices.ContainsFunc(defined, func(l model.Label) bool { return l.Keyword == keyword }) {
			return apperr.NewInvalid("Unknown label: " + keyword)
		}
	}
	for _, keyword := range remove {
		if !labels.ValidKeyword(keyword) {
			return apperr.NewInvalid("Not a keyword: " + keyword)
		}
	}
	if len(uids) == 0 || len(add)+len(remove) == 0 {
		return nil
	}
	// A server that takes no new keywords may still take those it has, and
	// refuses otherwise.
	return c.inFolder(ctx, twice, folder, func(ctx context.Context, conn *imap.Conn) error {
		return conn.StoreFlags(ctx, uids, add, remove)
	})
}

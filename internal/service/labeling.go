package service

import (
	"context"

	"github.com/LowBloat/LowMail/internal/model"
)

// labels are the user's labels, and whether the server takes new ones.
func (c *Client) labels(ctx context.Context) (model.LabelState, error) {
	return model.LabelState{}, errMissing
}

// saveLabel creates a label, or renames or recolours one: its keyword stays,
// so no message changes.
func (c *Client) saveLabel(ctx context.Context, label model.Label) (model.Label, error) {
	return model.Label{}, errMissing
}

// deleteLabel deletes a label and takes its keyword off the messages of every
// folder, as far as the server allows.
func (c *Client) deleteLabel(ctx context.Context, id string) error { return errMissing }

// setLabels adds and removes labels, by keyword.
func (c *Client) setLabels(ctx context.Context, folder string, uids []uint32, add, remove []string) error {
	return errMissing
}

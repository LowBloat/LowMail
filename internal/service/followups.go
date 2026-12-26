package service

import (
	"context"
	"encoding/json/jsontext"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store"
)

// dispatchFollowUps answers the followups.* methods.
func (c *Client) dispatchFollowUps(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	return nil, errMissing
}

// hasReply looks for an answer to a reminder's message; see followup.Checker.
func (c *Client) hasReply(ctx context.Context, r *store.FollowUpRecord) (bool, error) {
	return false, errMissing
}

// recordSentFollowUp keeps the "remind me if nobody replies" of a message
// just sent; sent is its copy in Sent, nil when there is none. The message
// is out, so a failure is only logged.
func (c *Client) recordSentFollowUp(draft *model.Draft, messageID string, sent *model.MessageRef) {}

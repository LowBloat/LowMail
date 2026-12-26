package service

import (
	"context"
	"time"
)

const (
	// idleFor is how long one IDLE lasts, and pollEvery how often the server
	// is asked when it has none.
	idleFor   = 4 * time.Minute
	pollEvery = time.Minute
	// countsEvery is how often the counters of the other folders are read.
	countsEvery = 4 * time.Minute
	// watchRetry after a failed connection comes the next one, then twice as
	// long up to watchRetryMax.
	watchRetry    = 5 * time.Second
	watchRetryMax = 2 * time.Minute
)

// watch tells the interface about new mail until ctx ends. It has a
// connection of its own (imap.Open, not the pool), with IDLE or polling, and
// is what notices that the server is back (setReachable). New mail goes
// through screenArrived before it is announced.
func (c *Client) watch(ctx context.Context) {}

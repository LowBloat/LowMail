package imap

import (
	"context"
	"errors"
	"net"
	"time"
)

// Idle waits up to limit for the server to report a change in the selected
// folder: new mail, a removal, flags. When ctx ends while it waits, it
// returns the error of ctx and the connection is still good, to log out. The
// server must have IDLE.
func (c *Conn) Idle(ctx context.Context, limit time.Duration) (changed bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	tag, early, err := c.startIdle(ctx)
	if err != nil {
		return false, err
	}
	news := early
	if !early {
		if news, err = c.awaitNews(ctx, limit); err != nil {
			return false, err
		}
	}
	stopped := ctx.Err()
	if deadline, ok := ctx.Deadline(); ok && stopped == nil && !time.Now().Before(deadline) {
		// The wait and ctx end at the same time, in any order.
		stopped = context.DeadlineExceeded
	}
	if stopped != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), logoutTimeout)
		defer cancel()
	}
	late, err := c.endIdle(ctx, tag)
	switch {
	case err != nil:
		return false, err
	case stopped != nil:
		return false, stopped
	}
	return news || late, nil
}

// startIdle reads up to the server's "+". News before it is not left for
// the next time: the server will not repeat it.
func (c *Conn) startIdle(ctx context.Context) (tag string, news bool, err error) {
	defer c.limit(ctx)()
	if tag, err = c.send(ctx, "IDLE"); err != nil {
		return "", false, err
	}
	for {
		r, err := c.next(ctx)
		if err != nil {
			return "", false, err
		}
		switch d := r.(type) {
		case goAhead:
			return tag, news, nil
		case *statusData:
			if d.tag == tag {
				return "", false, refused(d)
			}
		}
		news = news || isNews(r)
	}
}

// awaitNews reads what the idle server sends until it is news, the time is
// up or ctx ends; those two are no errors.
func (c *Conn) awaitNews(ctx context.Context, limit time.Duration) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	defer c.limit(ctx)()
	for {
		r, err := c.receive()
		var netErr net.Error
		switch {
		case errors.As(err, &netErr) && netErr.Timeout():
			return false, nil
		case err != nil:
			return false, c.fail(ctx, err)
		case isNews(r):
			return true, nil
		}
	}
}

// endIdle does not wait for long: a connection that died without a sign, as
// after sleep, shows here, and new mail is told only on the next one.
func (c *Conn) endIdle(ctx context.Context, tag string) (news bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	defer c.limit(ctx)()
	if err := c.write(ctx, []byte("DONE\r\n")); err != nil {
		return false, err
	}
	done, err := c.finish(ctx, tag, func(r response) { news = news || isNews(r) })
	if err != nil {
		return false, err
	}
	if done.word != "ok" {
		return false, refused(done)
	}
	return news, nil
}

// isNews tells a change from the lines that only keep the connection open
// ("* OK Still here").
func isNews(r response) bool {
	switch r.(type) {
	case nil, *statusData, goAhead:
		return false
	}
	return true
}

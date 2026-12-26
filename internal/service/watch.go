package service

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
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
	// maxAnnounced is how many new messages an event describes.
	maxAnnounced = 5
)

// watch tells the interface about new mail until ctx ends. It watches the
// inbox with IDLE, or by asking now and then when the server has none, on a
// connection of its own, and reads the counters of the other folders every
// few minutes. It is also what notices that the server is back
// (setReachable).
func (c *Client) watch(ctx context.Context) {
	w := &watcher{
		c: c, idleFor: idleFor, pollEvery: pollEvery, countsEvery: countsEvery, retry: watchRetry, retryMax: watchRetryMax,
		counts: map[string]model.FolderCount{},
	}
	w.run(ctx)
}

type watcher struct {
	c *Client
	// How patient it is; see the constants.
	idleFor, pollEvery, countsEvery, retry, retryMax time.Duration

	// polling: the server has no IDLE, or refused it.
	polling bool
	// validity is the UIDVALIDITY of the inbox, and next the first UID that
	// is new there (one more than the highest there can be, at the end).
	validity uint32
	next     uint64
	// failed is what next was when the news could not be announced.
	failed uint64
	// counts are the counters last announced, by folder.
	counts map[string]model.FolderCount
}

func (w *watcher) run(ctx context.Context) {
	wait := time.Duration(0)
	for {
		conn, err := imap.Open(ctx, w.c.Account(), w.c.Credentials())
		if ctx.Err() == nil {
			w.c.setReachable(err == nil)
		}
		opened := time.Now()
		if err == nil {
			err = w.follow(ctx, conn)
			conn.Logout()
		} else {
			wait = max(wait, w.retry)
		}
		if ctx.Err() != nil {
			return
		}
		slog.Debug("inbox watch interrupted", "error", err)
		// A connection lost is replaced at once, but a server that ends every
		// one of them right away is not called again and again.
		if time.Since(opened) > w.retry {
			wait = 0
		}
		if sleep(ctx, wait) != nil {
			return
		}
		wait = min(max(2*wait, w.retry), w.retryMax)
	}
}

// sleep waits for some time; the error is that of ctx when it ends before.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// follow announces what happens in the inbox until ctx ends or the connection
// has to be replaced; the error says why.
func (w *watcher) follow(ctx context.Context, conn *imap.Conn) error {
	w.polling = w.polling || !conn.Caps().Has("IDLE")
	sel, err := conn.Select(ctx, inbox)
	if err != nil {
		return err
	}
	news := conn.News()
	if sel.UIDNext == 0 {
		// Some servers do not tell.
		all, err := conn.AllUIDs(ctx)
		if err != nil {
			return err
		}
		sel.UIDNext = slices.Max(append(all, 0)) + 1
	}
	// Mail that arrived while nobody watched.
	w.c.screenSinceMark(ctx, sel.UIDValidity, sel.UIDNext)
	// look: do not wait before looking for new mail. At first that is what
	// comes from now on, and later also what came between two connections.
	look := w.next != 0 && w.validity == sel.UIDValidity
	if !look {
		w.validity, w.next = sel.UIDValidity, uint64(sel.UIDNext)
	}
	var counted time.Time
	for {
		if time.Since(counted) >= w.countsEvery {
			if err := w.readCounts(ctx, conn); err != nil {
				return err
			}
			counted = time.Now()
		}
		// Told in the answer to another command: IDLE would not say it again.
		changed := conn.News() != news
		looked := look || changed
		switch {
		case look || changed:
			err = conn.Noop(ctx)
		case w.polling:
			if err = sleep(ctx, w.pollEvery); err == nil {
				changed, err = true, conn.Noop(ctx)
			}
		default:
			changed, err = conn.Idle(ctx, w.idleFor)
			if apperr.Is(err, apperr.Server) {
				slog.Debug("IDLE refused", "error", err)
				w.polling = true
				continue
			}
		}
		if err != nil {
			return err
		}
		news = conn.News()
		known := w.next
		arrived, err := w.arrivals(ctx, conn)
		if err != nil {
			return err
		}
		// More may come while these are handled.
		look = len(arrived) > 0
		if look {
			// Screened messages left the inbox: nobody hears of them.
			arrived = without(arrived, w.c.screenArrived(ctx, sel.UIDValidity, arrived))
		}
		if len(arrived) > 0 {
			if err := w.announce(ctx, conn, arrived); err != nil {
				// Nobody heard of them yet: the next connection finds them
				// again, but once only. A message that cannot be read must
				// not keep the news of all that come after it.
				if w.failed != known {
					w.failed, w.next = known, known
				} else {
					w.c.emit(model.EventFolderChanged{Folder: inbox})
				}
				return err
			}
		} else if changed {
			w.c.emit(model.EventFolderChanged{Folder: inbox})
		}
		if looked || look || changed {
			w.screenedElsewhere()
		}
	}
}

// screenedElsewhere has the interface count the messages in the Screener
// folder again, after a change in the inbox. Every client of an account
// screens its mail (another browser session, the desktop app), and only the
// one that moves a message knows: to the others it just left the inbox.
func (w *watcher) screenedElsewhere() {
	if s := w.c.screenerState(); s.Enabled && model.Str(s.Folder) != "" {
		w.c.emit(model.EventFolderChanged{Folder: *s.Folder})
	}
}

// arrivals are the UIDs new in the inbox since the last time.
func (w *watcher) arrivals(ctx context.Context, conn *imap.Conn) ([]uint32, error) {
	if w.next > math.MaxUint32 {
		return nil, nil
	}
	found, err := conn.Search(ctx, fmt.Sprintf("UID %d:*", w.next))
	if err != nil {
		return nil, err
	}
	// The star is the newest message, even when that one is known.
	found = slices.DeleteFunc(found, func(uid uint32) bool { return uint64(uid) < w.next })
	if len(found) > 0 {
		w.next = uint64(slices.Max(found)) + 1
	}
	return found, nil
}

// announce tells of new mail: how much there is to read, and the newest of
// the messages that arrived.
func (w *watcher) announce(ctx context.Context, conn *imap.Conn, arrived []uint32) error {
	unread, err := conn.Search(ctx, "UNSEEN UNDELETED")
	if err != nil {
		return err
	}
	slices.Sort(unread)
	slices.Sort(arrived)
	var fresh []uint32
	for _, uid := range slices.Backward(arrived) {
		if _, ok := slices.BinarySearch(unread, uid); ok && len(fresh) < maxAnnounced {
			fresh = append(fresh, uid)
		}
	}
	latest, err := conn.FetchSummaries(ctx, inbox, fresh)
	if err != nil {
		return err
	}
	w.c.emit(model.EventNewMail{Folder: inbox, Unread: uint32(len(unread)), Latest: latest})
	return nil
}

// without takes the UIDs of others out of uids, which it changes.
func without(uids, others []uint32) []uint32 {
	drop := make(map[uint32]bool, len(others))
	for _, uid := range others {
		drop[uid] = true
	}
	return slices.DeleteFunc(uids, func(uid uint32) bool { return drop[uid] })
}

// readCounts reads the counters of the other folders of the list last seen
// and tells those that changed.
func (w *watcher) readCounts(ctx context.Context, conn *imap.Conn) error {
	list := w.c.folders.Load()
	if list == nil {
		return nil
	}
	var changed []model.FolderCount
	var lost error
	for i := range list.Folders {
		f := &list.Folders[i]
		if !f.Selectable || !f.Subscribed || f.Path == inbox {
			continue
		}
		count, err := conn.StatusCounts(ctx, f.Path)
		if apperr.IsConnection(err) {
			lost = err
			break
		}
		if known, ok := w.counts[f.Path]; err == nil && (!ok || known != count) {
			w.counts[f.Path] = count
			changed = append(changed, count)
		}
	}
	if len(changed) > 0 {
		w.c.emit(model.EventCounts{Folders: changed})
	}
	return lost
}

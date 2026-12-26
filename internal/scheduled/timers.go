package scheduled

import (
	"context"
	"math"
	"time"
	"weak"
)

const (
	// MaxNap is the longest a timer loop waits before it looks at the store
	// again, so messages scheduled by another session of the same owner, a
	// clock that was changed and a machine that slept are noticed.
	MaxNap = time.Minute
	minNap = 250 * time.Millisecond
)

// Never is what RunDue returns when nothing waits.
const Never int64 = math.MaxInt64

// Timers is something with timed work.
type Timers interface {
	// RunDue does what is due at now and returns when to look again, both in
	// milliseconds since the epoch; Never when nothing waits. ctx ends when
	// the loop is stopped: what was not started then stays for the next
	// sign-in, and what must not be done twice finishes all the same.
	RunDue(ctx context.Context, now int64) (next int64)
}

// Wake makes a timer loop look for due work now rather than at the next
// planned time.
type Wake chan struct{}

// NewWake makes the wake of one loop.
func NewWake() Wake { return make(Wake, 1) }

// Notify wakes the loop, or makes it look once more when it is busy.
func (w Wake) Notify() {
	select {
	case w <- struct{}{}:
	default:
	}
}

// Loop runs the timers of one owner until it is stopped.
type Loop struct {
	stop context.CancelFunc
	done chan struct{}
}

// Stop ends the loop. It does not wait: a message being sent now goes on,
// and nothing else is started.
func (l *Loop) Stop() { l.stop() }

// Done closes when the loop has ended and nothing it started is running.
func (l *Loop) Done() <-chan struct{} { return l.done }

// Start runs owner's timers in a goroutine: right away (overdue work at
// sign-in), then at the next due time, on wake, and at least every MaxNap.
//
// The loop does not keep owner in memory, and ends when it is gone. So owner
// has to be the value its users hold (the client of an account), never a
// wrapper made for this call: that would be collected, and its work never
// done.
func Start[T any, P interface {
	*T
	Timers
}](owner P, wake Wake) *Loop {
	return start(owner, wake, newClock())
}

func start[T any, P interface {
	*T
	Timers
}](owner P, wake Wake, clock clock) *Loop {
	ctx, stop := context.WithCancel(context.Background())
	l := &Loop{stop: stop, done: make(chan struct{})}
	ref := weak.Make((*T)(owner))
	// A function of its own, so nothing refers to the owner during the nap.
	look := func() (wait time.Duration, ok bool) {
		owner := ref.Value()
		if owner == nil {
			return 0, false
		}
		next := P(owner).RunDue(ctx, clock.now())
		return nap(next, clock.now()), true
	}
	go func() {
		defer close(l.done)
		defer stop()
		for ctx.Err() == nil {
			wait, ok := look()
			if !ok {
				return
			}
			select {
			case <-time.After(wait):
			case <-wake:
			case <-ctx.Done():
			}
		}
	}()
	return l
}

// nap is how long to wait at now for something due at next.
func nap(next, now int64) time.Duration {
	wait := max(next, now) - now
	return time.Duration(min(max(wait, minNap.Milliseconds()), MaxNap.Milliseconds())) * time.Millisecond
}

// clock tells the time for a loop: the system's, or the one the loop started
// at plus the time that passed since, whichever is later. A system clock set
// back therefore does not delay what waits; after the machine slept, when
// the time that passed may not count the sleep, the system's is right.
type clock struct {
	start time.Time
	wall  func() time.Time
}

func newClock() clock { return clock{start: time.Now(), wall: time.Now} }

// now is in milliseconds since the epoch.
func (c clock) now() int64 {
	return max(c.wall().UnixMilli(), c.start.Add(time.Since(c.start)).UnixMilli())
}

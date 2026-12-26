package scheduled

import (
	"context"
	"math"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// ticker notes when it is asked to work, and answers with next.
type ticker struct {
	looks []int64
	next  func(now int64) int64
}

func (c *ticker) RunDue(_ context.Context, now int64) int64 {
	c.looks = append(c.looks, now)
	return c.next(now)
}

func TestTheLoopLooksWhenDueWhenWokenAndEveryMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		begin := now()
		c := &ticker{next: func(now int64) int64 {
			switch now - begin {
			case 0:
				return begin + 10_000
			case 10_000:
				return begin + 10_001 // no sooner than minNap
			case 10_250:
				return math.MinInt64
			}
			return Never
		}}
		wake := NewWake()
		loop := Start(c, wake)
		time.Sleep(15 * time.Second)
		wake.Notify()
		sleep(2 * time.Minute)
		loop.Stop()
		<-loop.Done()
		var looks []int64
		for _, at := range c.looks {
			looks = append(looks, at-begin)
		}
		if want := []int64{0, 10_000, 10_250, 10_500, 15_000, 75_000, 135_000}; !slices.Equal(looks, want) {
			t.Errorf("looked at %v, want %v", looks, want)
		}
		loop.Stop()
	})
}

// A client dropped without being closed takes its loop with it.
func TestTheLoopDoesNotKeepItsOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &ticker{next: func(int64) int64 { return Never }}
		loop := Start(c, NewWake())
		defer loop.Stop()
		synctest.Wait()
		runtime.GC()
		time.Sleep(MaxNap)
		synctest.Wait()
		if len(c.looks) != 2 {
			t.Errorf("%d looks while the owner is in use", len(c.looks))
		}
		runtime.GC()
		time.Sleep(MaxNap)
		synctest.Wait()
		select {
		case <-loop.Done():
		default:
			t.Error("still running")
		}
	})
}

func TestTheClockIsTheLaterOfTwo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var offset atomic.Int64
		c := newClock()
		c.wall = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
		begin := now()
		want := func(d time.Duration) {
			t.Helper()
			if got := time.Duration(c.now()-begin) * time.Millisecond; got != d {
				t.Errorf("%v after the start, want %v", got, d)
			}
		}
		want(0)
		time.Sleep(time.Minute)
		want(time.Minute)
		offset.Store(int64(-time.Hour)) // set back
		want(time.Minute)
		time.Sleep(time.Minute)
		want(2 * time.Minute)
		offset.Store(int64(time.Hour)) // the machine slept, or the clock was set ahead
		want(62 * time.Minute)
	})
}

// After the machine slept, or its clock was changed, what is due goes within
// a minute; a clock set back does not hold messages.
func TestTheLoopFollowsTheSystemClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var offset atomic.Int64
		clock := newClock()
		clock.wall = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
		begin := now()
		var done []time.Duration // when each was done, by the time that really passed
		due := []time.Duration{8 * time.Hour, 9 * time.Hour}
		c := &ticker{next: func(now int64) int64 {
			for len(due) > 0 {
				if at := begin + due[0].Milliseconds(); now < at {
					return at
				}
				done, due = append(done, time.Since(clock.start)), due[1:]
			}
			return Never
		}}
		loop := start(c, NewWake(), clock)
		time.Sleep(90 * time.Second)
		offset.Store(int64(8 * time.Hour)) // asleep for the night
		time.Sleep(time.Minute)
		offset.Store(int64(-24 * time.Hour))
		time.Sleep(9 * time.Hour)
		loop.Stop()
		<-loop.Done()
		if want := []time.Duration{2 * time.Minute, 9 * time.Hour}; !slices.Equal(done, want) {
			t.Errorf("done after %v, want %v", done, want)
		}
	})
}

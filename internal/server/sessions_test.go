package server

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

func TestSessionsKeepTheRecentOnes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &webmail{t: t}
		s := newSessions()
		var ids []string
		for range maxSessionsPerUser {
			id, ok := s.create(e.openFor("alice"), "alice")
			if !ok {
				t.Fatal("refused")
			}
			ids = append(ids, id)
			time.Sleep(time.Second)
		}
		// The first one is used, so the second is the one that goes.
		if s.get(ids[0], time.Hour) == nil {
			t.Fatal("no session")
		}
		time.Sleep(time.Second)
		if _, ok := s.create(e.openFor("alice"), "alice"); !ok {
			t.Fatal("refused")
		}
		synctest.Wait()
		if s.get(ids[0], time.Hour) == nil || s.get(ids[1], time.Hour) != nil || !e.clients[1].closed.Load() {
			t.Error("another one went")
		}

		// Idle ones do not work even before they are reaped, and end all at
		// once however long one takes.
		for _, c := range e.clients {
			c.onClose = func() { time.Sleep(10 * time.Second) }
		}
		time.Sleep(time.Hour)
		s.touch(ids[2])
		s.touch("unknown")
		if s.get(ids[0], time.Minute) != nil {
			t.Error("an idle session works")
		}
		started := time.Now()
		s.reap(time.Minute)
		if took := time.Since(started); took != 10*time.Second {
			t.Errorf("reaping took %v", took)
		}
		if s.count() != 1 || s.get(ids[2], time.Minute) == nil {
			t.Errorf("%d sessions", s.count())
		}

		// One that ends during the shutdown is waited for too.
		go s.remove(ids[2])
		synctest.Wait()
		started = time.Now()
		s.closeAll()
		if took := time.Since(started); took != 10*time.Second || s.count() != 0 {
			t.Errorf("closing took %v, %d left", took, s.count())
		}
		if _, ok := s.create(e.openFor("alice"), "alice"); ok {
			t.Error("a session after the end")
		}
		s.remove(ids[2])
	})
}

// The clock moves in steps (it stands still here), so sessions can be seen
// at the same time: the least recently used one goes all the same.
func TestSessionsSeenAtTheSameTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &webmail{t: t}
		s := newSessions()
		var ids []string
		for range maxSessionsPerUser {
			id, _ := s.create(e.openFor("alice"), "alice")
			ids = append(ids, id)
		}
		// The first two are used again, so they go last.
		s.get(ids[0], time.Hour)
		s.touch(ids[1])
		for i, next := range append(ids[2:], ids[:2]...) {
			s.create(e.openFor("alice"), "alice")
			if s.byID[next] != nil {
				t.Fatalf("sign-in %d: another session went", i+1)
			}
		}
		if n := s.count(); n != maxSessionsPerUser {
			t.Errorf("%d sessions", n)
		}
		s.closeAll()
	})
}

func TestLimiterForgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLoginLimiter()
		wrong := apperr.New(apperr.Auth, "no")
		try := func(ip netip.Addr, user string, err error) bool {
			if !l.begin(t.Context(), ip, user) {
				return false
			}
			l.end(ip, user, err)
			return true
		}
		ip, other := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
		for range maxFailsPerUser {
			if l.blocked(ip, "alice") {
				t.Fatal("too early")
			}
			try(ip, "alice", wrong)
			time.Sleep(time.Minute)
		}
		if !l.blocked(other, "alice") || l.blocked(ip, "bob") {
			t.Error("the user is blocked, not the address")
		}
		// The first failure is old enough after a while.
		time.Sleep(limiterWindow - maxFailsPerUser*time.Minute)
		if l.blocked(other, "alice") {
			t.Error("still blocked")
		}
		// A mail server that is down says nothing about the password.
		if !try(ip, "alice", apperr.New(apperr.Network, "down")) || !try(ip, "alice", wrong) {
			t.Error("still blocked")
		}
		if !l.blocked(ip, "alice") || try(ip, "alice", nil) {
			t.Error("not blocked")
		}
		time.Sleep(time.Minute)
		if !try(ip, "alice", nil) || len(l.failures) != 1 {
			t.Error("a sign-in clears the user, not the address")
		}
		// Many different names do not fill the memory for good.
		for i := range limiterSize / 2 {
			from := i / maxFailsPerIP
			try(netip.AddrFrom4([4]byte{10, 0, byte(from >> 8), byte(from)}), strings.Repeat("a", i%200)+string(rune('A'+i/200)), wrong)
		}
		time.Sleep(limiterWindow)
		try(other, "zed", wrong)
		l.failures[limiterKey{user: "extra"}] = nil
		for i := range limiterSize {
			l.failures[limiterKey{user: string(rune(i + 0x10000))}] = nil
		}
		try(other, "zed", wrong)
		if n := len(l.failures); n != 2 {
			t.Errorf("%d entries", n)
		}
	})
}

func TestSignInsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ip := netip.MustParseAddr("192.0.2.1")
		// tries is how many of n the mail server gets, a second for each.
		tries := func(l *loginLimiter, n int, user func(i int) string, answer error) int {
			var tried atomic.Int32
			var all sync.WaitGroup
			for i := range n {
				all.Go(func() {
					if l.begin(t.Context(), ip, user(i)) {
						tried.Add(1)
						time.Sleep(time.Second)
						l.end(ip, user(i), answer)
					}
				})
			}
			all.Wait()
			return int(tried.Load())
		}
		bob := func(int) string { return "bob" }
		wrong := apperr.New(apperr.Auth, "no")
		if n := tries(newLoginLimiter(), 100, bob, wrong); n != maxFailsPerUser {
			t.Errorf("%d passwords guessed for one user", n)
		}
		if n := tries(newLoginLimiter(), 100, strconv.Itoa, wrong); n != maxFailsPerIP {
			t.Errorf("%d passwords guessed from one address", n)
		}
		// Those who know theirs all get in, if not all at the same time.
		l := newLoginLimiter()
		if n := tries(l, 100, bob, nil); n != 100 || len(l.trying)+len(l.failures) != 0 {
			t.Errorf("%d signed in; left: %v, %v", n, l.trying, l.failures)
		}
		// Who hangs up does not wait on.
		for range maxFailsPerUser {
			l.begin(t.Context(), ip, "bob")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if l.begin(ctx, ip, "bob") {
			t.Error("did not wait")
		}
	})
}

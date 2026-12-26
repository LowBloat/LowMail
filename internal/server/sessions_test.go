package server

import (
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"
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

func TestLimiterForgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLoginLimiter()
		ip, other := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
		for range maxFailsPerUser {
			if l.blocked(ip, "alice") {
				t.Fatal("too early")
			}
			l.failed(ip, "alice")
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
		l.failed(ip, "alice")
		if !l.blocked(ip, "alice") {
			t.Error("not blocked")
		}
		l.succeeded("alice")
		if l.blocked(ip, "alice") {
			t.Error("a sign-in clears the user")
		}
		// Many different names do not fill the memory for good.
		for i := range limiterSize {
			l.failed(ip, strings.Repeat("a", i%200)+string(rune('A'+i/200)))
		}
		time.Sleep(limiterWindow)
		l.failed(other, "zed")
		l.failures[limiterKey{user: "extra"}] = nil
		for i := range limiterSize {
			l.failures[limiterKey{user: string(rune(i + 0x10000))}] = nil
		}
		l.failed(other, "zed")
		if n := len(l.failures); n != 2 {
			t.Errorf("%d entries", n)
		}
	})
}

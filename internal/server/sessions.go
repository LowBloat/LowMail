package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// session is a signed-in browser. The password lives only in memory, inside
// its mail client; a restart signs everybody out.
type session struct {
	client mailClient
	email  string
	// lastSeen and lastUse are guarded by sessions.mu. lastUse orders the
	// sessions by use: a clock moves in steps, so several can have the same
	// lastSeen.
	lastSeen time.Time
	lastUse  uint64
}

// maxSessionsPerUser signed-in browsers; one more signs the least recently
// used out.
const maxSessionsPerUser = 10

type sessions struct {
	mu     sync.Mutex
	byID   map[string]*session
	uses   uint64
	closed bool
	// closing are the mail clients being closed, which may take a while:
	// each first sends the messages it holds for "undo send".
	closing sync.WaitGroup
}

func newSessions() *sessions { return &sessions{byID: map[string]*session{}} }

// create keeps a signed-in client and returns the id for its cookie; false
// when the server is stopping.
func (s *sessions) create(client mailClient, email string) (id string, ok bool) {
	secret := make([]byte, 32)
	rand.Read(secret)
	id = base64.RawURLEncoding.EncodeToString(secret)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", false
	}
	var mine []string
	for id, other := range s.byID {
		if other.email == email {
			mine = append(mine, id)
		}
	}
	slices.SortFunc(mine, func(a, b string) int { return cmp.Compare(s.byID[a].lastUse, s.byID[b].lastUse) })
	for len(mine) >= maxSessionsPerUser {
		s.end(mine[0])
		mine = mine[1:]
	}
	s.byID[id] = &session{client: client, email: email}
	s.used(s.byID[id])
	return id, true
}

// used notes that a session is in use now. Called with s.mu held.
func (s *sessions) used(one *session) {
	s.uses++
	one.lastSeen, one.lastUse = time.Now(), s.uses
}

// end takes a session out and closes its client; done closes after that.
// Called with s.mu held.
func (s *sessions) end(id string) (done <-chan struct{}) {
	closed := make(chan struct{})
	old := s.byID[id]
	delete(s.byID, id)
	s.closing.Go(func() {
		defer close(closed)
		defer recovered("closing a session")
		old.client.Close()
	})
	return closed
}

func (s *sessions) get(id string, idle time.Duration) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := s.byID[id]
	if found == nil || time.Since(found.lastSeen) > idle {
		return nil
	}
	s.used(found)
	return found
}

// touch keeps a session alive without a request (an open event stream).
func (s *sessions) touch(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if found := s.byID[id]; found != nil {
		s.used(found)
	}
}

// remove ends a session and waits until its held messages went out.
func (s *sessions) remove(id string) {
	s.mu.Lock()
	if s.byID[id] == nil {
		s.mu.Unlock()
		return
	}
	done := s.end(id)
	s.mu.Unlock()
	<-done
}

// reap ends idle sessions. They close together, so one slow flush of held
// messages does not hold the others back.
func (s *sessions) reap(idle time.Duration) {
	var done []<-chan struct{}
	s.mu.Lock()
	for id, old := range s.byID {
		if time.Since(old.lastSeen) > idle {
			slog.Info("session expired", "user", old.email)
			done = append(done, s.end(id))
		}
	}
	s.mu.Unlock()
	for _, d := range done {
		<-d
	}
}

// closeAll ends every session (the server is stopping), and waits for those
// already ending too. Closing a mail client sends the messages it still
// holds, so none is lost.
func (s *sessions) closeAll() {
	s.mu.Lock()
	s.closed = true
	for id := range s.byID {
		s.end(id)
	}
	s.mu.Unlock()
	s.closing.Wait()
}

func (s *sessions) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byID)
}

// loginLimiter counts failed sign-ins per address and per user, to slow down
// password guessing.
type loginLimiter struct {
	mu       sync.Mutex
	failures map[limiterKey][]time.Time
	// trying are the sign-ins the mail server has not answered yet.
	trying map[limiterKey]int
	// answered is closed, and made anew, when it answers one.
	answered chan struct{}
}

// limiterKey is an address or a user; the other field is empty.
type limiterKey struct {
	ip   netip.Addr
	user string
}

const (
	limiterWindow   = 15 * time.Minute
	maxFailsPerIP   = 20
	maxFailsPerUser = 8
	// limiterSize is from how many entries old ones are looked for.
	limiterSize = 50_000
)

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{failures: map[limiterKey][]time.Time{}, trying: map[limiterKey]int{}, answered: make(chan struct{})}
}

// recent is how many failures of a key count. Called with l.mu held.
func (l *loginLimiter) recent(key limiterKey) int {
	list := l.failures[key]
	list = slices.DeleteFunc(list, func(t time.Time) bool { return time.Since(t) >= limiterWindow })
	if len(list) == 0 {
		delete(l.failures, key)
	} else {
		l.failures[key] = list
	}
	return len(list)
}

func (l *loginLimiter) blocked(ip netip.Addr, user string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.recent(limiterKey{ip: ip}) >= maxFailsPerIP || l.recent(limiterKey{user: user}) >= maxFailsPerUser
}

// begin lets a sign-in be tried, false when too many failed. While those
// being tried could be the last ones allowed it waits for their answers, so
// that passwords guessed all at once are limited too. Every begin that says
// yes needs an end.
func (l *loginLimiter) begin(ctx context.Context, ip netip.Addr, user string) bool {
	byIP, byUser := limiterKey{ip: ip}, limiterKey{user: user}
	for {
		l.mu.Lock()
		fromIP, ofUser := l.recent(byIP), l.recent(byUser)
		if fromIP >= maxFailsPerIP || ofUser >= maxFailsPerUser {
			l.mu.Unlock()
			return false
		}
		if fromIP+l.trying[byIP] < maxFailsPerIP && ofUser+l.trying[byUser] < maxFailsPerUser {
			l.trying[byIP]++
			l.trying[byUser]++
			l.mu.Unlock()
			return true
		}
		answered := l.answered
		l.mu.Unlock()
		select {
		case <-answered:
		case <-ctx.Done():
			return false
		}
	}
}

// end notes how a sign-in went. Only a refused password counts; one that
// was accepted clears the user.
func (l *loginLimiter) end(ip netip.Addr, user string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, key := range []limiterKey{{ip: ip}, {user: user}} {
		if l.trying[key]--; l.trying[key] == 0 {
			delete(l.trying, key)
		}
		if err != nil && apperr.From(err).Kind == apperr.Auth {
			l.failures[key] = append(l.failures[key], time.Now())
		}
	}
	if err == nil {
		delete(l.failures, limiterKey{user: user})
	}
	if len(l.failures) > limiterSize {
		for key := range l.failures {
			l.recent(key)
		}
	}
	close(l.answered)
	l.answered = make(chan struct{})
}

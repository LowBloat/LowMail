package pgp

import (
	"fmt"
	"sync"
	"time"
)

// Keyring has the unlocked secret keys of an account, in memory only. The
// zero value is an empty one. Its owner calls LockAll when the account
// closes.
type Keyring struct {
	mu   sync.Mutex
	held map[string]*heldKey
}

type heldKey struct {
	key *SecretKey
	// idle is how long the key stays without use, 0 for ever.
	idle time.Duration
	used time.Time
	// timer drops the key when nobody asks for it any more.
	timer *time.Timer
}

// expired also looks at the wall clock: the other one stands still while the
// computer sleeps, and a key must not survive the night that way.
func (h *heldKey) expired(now time.Time) bool {
	return h.idle > 0 && (now.Sub(h.used) >= h.idle || now.Round(0).Sub(h.used.Round(0)) >= h.idle)
}

// Get is the unlocked key, if it is; using it restarts its idle time.
func (r *Keyring) Get(fingerprint string) (*SecretKey, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, now := r.held[fingerprint], time.Now()
	if h == nil {
		return nil, false
	}
	if h.expired(now) {
		r.drop(fingerprint)
		return nil, false
	}
	h.used = now
	if h.timer != nil {
		h.timer.Reset(h.idle)
	}
	return h.key, true
}

// IsUnlocked says whether Get has the key, and leaves its idle time alone.
func (r *Keyring) IsUnlocked(fingerprint string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.held[fingerprint]
	return h != nil && !h.expired(time.Now())
}

// Insert keeps an unlocked key for idle without use, for ever when idle is 0.
func (r *Keyring) Insert(fingerprint string, key *SecretKey, idle time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drop(fingerprint)
	if r.held == nil {
		r.held = map[string]*heldKey{}
	}
	h := &heldKey{key: key, idle: idle, used: time.Now()}
	r.held[fingerprint] = h
	if idle > 0 {
		h.timer = time.AfterFunc(idle, func() { r.expire(fingerprint, h) })
	}
}

// expire drops h when its time is up. A key used just as its timer went off
// stays: its timer runs again.
func (r *Keyring) expire(fingerprint string, h *heldKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held[fingerprint] == h && h.expired(time.Now()) {
		r.drop(fingerprint)
	}
}

// Lock forgets one unlocked key.
func (r *Keyring) Lock(fingerprint string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drop(fingerprint)
}

// LockAll forgets every unlocked key.
func (r *Keyring) LockAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for fingerprint := range r.held {
		r.drop(fingerprint)
	}
}

func (r *Keyring) drop(fingerprint string) {
	if h := r.held[fingerprint]; h != nil && h.timer != nil {
		h.timer.Stop()
	}
	delete(r.held, fingerprint)
}

// String shows no key material.
func (r *Keyring) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprintf("Keyring{unlocked: %d}", len(r.held))
}

// GoString is String, for %#v.
func (r *Keyring) GoString() string { return r.String() }

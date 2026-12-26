// Package events hands the events of an account to everyone listening: the
// web server's event streams, the desktop window, push notifications.
package events

import "sync"

// Bus broadcasts values to its subscribers. A subscriber that falls behind
// loses the oldest values instead of blocking the sender. The zero value is
// not usable; call NewBus.
type Bus[T any] struct {
	mu     sync.Mutex
	size   int
	subs   map[chan T]struct{}
	closed bool
}

// NewBus makes a bus whose subscribers each hold up to size waiting values.
func NewBus[T any](size int) *Bus[T] {
	return &Bus[T]{size: max(size, 1), subs: map[chan T]struct{}{}}
}

// Emit sends v to every subscriber, never blocking.
func (b *Bus[T]) Emit(v T) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		for {
			select {
			case ch <- v:
			default:
				// Full: drop the oldest and try again. Only Emit sends, and
				// it holds the lock, so this ends.
				select {
				case <-ch:
				default:
				}
				continue
			}
			break
		}
	}
}

// Subscribe returns the values emitted from now on. The channel closes when
// cancel is called or the bus closes; cancel may be called more than once.
func (b *Bus[T]) Subscribe() (values <-chan T, cancel func()) {
	ch := make(chan T, b.size)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		close(ch)
		return ch, func() {}
	}
	b.subs[ch] = struct{}{}
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
	}
}

// Subscribers is how many are listening.
func (b *Bus[T]) Subscribers() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// Close ends every subscription; later ones end at once.
func (b *Bus[T]) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for ch := range b.subs {
		delete(b.subs, ch)
		close(ch)
	}
}

package imap

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
)

const (
	// staleAfter is how long a connection may lie idle before it is checked
	// with a NOOP when it is taken.
	staleAfter = 60 * time.Second
	// staleAfterCareful is the same for operations that must not run twice,
	// so a connection the server dropped is found before the command
	// instead of in the middle.
	staleAfterCareful = 5 * time.Second
	// checkTimeout is how long that NOOP may take.
	checkTimeout = 10 * time.Second
	// maxIdle is how long connections are kept without use.
	maxIdle = 15 * time.Minute
)

// Pool keeps a few signed-in connections for one account. Use it from any
// number of goroutines; Close it when done.
type Pool struct {
	account     model.AccountConfig
	credentials oauth.Credentials
	open        func(context.Context, model.AccountConfig, oauth.Credentials) (*Conn, error)
	// permits holds one value per connection in use.
	permits  chan struct{}
	verdicts *verdicts
	modSeq   atomic.Bool
	caps     atomic.Pointer[Caps]

	mu     sync.Mutex
	idle   []*Conn
	closed bool
	// goodbyes are the logouts under way.
	goodbyes sync.WaitGroup
}

// NewPool makes a pool of at most size connections, which it opens when they
// are needed.
func NewPool(account model.AccountConfig, credentials oauth.Credentials, size int) *Pool {
	return &Pool{
		account:     account,
		credentials: credentials,
		open:        Open,
		permits:     make(chan struct{}, max(size, 1)),
		verdicts:    &verdicts{},
	}
}

// SetModSeq says whether connections opened from now on enable QRESYNC or
// CONDSTORE. Without a local copy of the mail they bring nothing.
func (p *Pool) SetModSeq(on bool) { p.modSeq.Store(on) }

// Account is the account the pool connects to.
func (p *Pool) Account() model.AccountConfig { return p.account }

// Credentials are those the pool signs in with.
func (p *Pool) Credentials() oauth.Credentials { return p.credentials }

// Caps are the server's capabilities, known after the first connection.
func (p *Pool) Caps() (caps Caps, known bool) {
	if c := p.caps.Load(); c != nil {
		return *c, true
	}
	return Caps{}, false
}

// Pooled is a connection on loan from a pool.
type Pooled struct {
	*Conn
	pool *Pool
}

// Get waits for its turn and lends a connection: the one used last, or a new
// one. careful checks it sooner, for operations that cannot simply be
// repeated on another connection. Release it after use.
func (p *Pool) Get(ctx context.Context, careful bool) (*Pooled, error) {
	select {
	case p.permits <- struct{}{}:
	case <-ctx.Done():
		return nil, apperr.From(ctx.Err())
	}
	c, err := p.take(ctx, careful)
	if err != nil {
		<-p.permits
		return nil, err
	}
	return &Pooled{c, p}, nil
}

func (p *Pool) take(ctx context.Context, careful bool) (*Conn, error) {
	limit := staleAfter
	if careful {
		limit = staleAfterCareful
	}
	for c := p.pop(); c != nil; c = p.pop() {
		// By the wall clock, which goes on while the computer sleeps and
		// connections die; set back, it tells nothing.
		age := time.Now().Round(0).Sub(c.lastUsed)
		if age >= 0 && age <= limit || c.answers(ctx) {
			return c, nil
		}
		c.Close()
		if ctx.Err() != nil {
			return nil, apperr.From(ctx.Err())
		}
	}
	c, err := p.open(ctx, p.account, p.credentials)
	if err != nil {
		return nil, err
	}
	c.verdicts = p.verdicts
	if p.modSeq.Load() {
		if err := c.enableModSeq(ctx); err != nil {
			c.Close()
			return nil, err
		}
	}
	caps := c.caps
	p.caps.Store(&caps)
	return c, nil
}

// pop takes the idle connection used last, and says goodbye to those nobody
// used for long.
func (p *Pool) pop() *Conn {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.idle) > 0 {
		c := p.idle[len(p.idle)-1]
		p.idle = p.idle[:len(p.idle)-1]
		if time.Now().Round(0).Sub(c.lastUsed) <= maxIdle {
			return c
		}
		p.goodbyes.Go(c.Logout)
	}
	return nil
}

// answers checks a connection with a NOOP.
func (c *Conn) answers(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	return c.run(ctx, "NOOP", nil) == nil
}

// Release gives the connection back; one that failed or was closed is
// dropped. It does nothing the second time.
func (l *Pooled) Release() {
	c := l.Conn
	if c == nil {
		return
	}
	l.Conn = nil
	if !l.pool.keep(c) {
		c.Close()
	}
	<-l.pool.permits
}

func (p *Pool) keep(c *Conn) bool {
	c.lastUsed = time.Now().Round(0)
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.closed || p.closed {
		return false
	}
	p.idle = append(p.idle, c)
	return true
}

// Close says goodbye on every idle connection. Those on loan close when they
// are released, and so do any lent after it.
func (p *Pool) Close() {
	p.mu.Lock()
	p.closed = true
	for _, c := range p.idle {
		p.goodbyes.Go(c.Logout)
	}
	p.idle = nil
	p.mu.Unlock()
	p.goodbyes.Wait()
}

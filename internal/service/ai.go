package service

import (
	"context"
	"encoding/json/jsontext"
	"sync"

	"github.com/LowBloat/LowMail/internal/ai"
)

// assistant is the AI assistant's requests under way. The interface starts
// one (ai.start), then asks for what it wrote so far (ai.poll).
type assistant struct {
	policy ai.Policy

	mu     sync.Mutex
	jobs   map[string]*aiJob
	closed bool // no new jobs
}

// aiJob is one request. It runs in a goroutine of the client (spawn).
type aiJob struct {
	stop context.CancelFunc
}

// close stops every request and refuses new ones.
func (a *assistant) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	for _, job := range a.jobs {
		job.stop()
	}
	clear(a.jobs)
}

// dispatchAI answers the ai.* methods.
func (c *Client) dispatchAI(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	return nil, errMissing
}

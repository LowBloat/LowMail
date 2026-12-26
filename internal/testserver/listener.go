package testserver

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"
)

// handler serves one connection and returns when it is over. When the server
// hangs up it closes the connection and ends ctx.
type handler func(ctx context.Context, conn net.Conn)

// listener accepts the connections of one protocol.
type listener struct {
	net.Listener
	handle handler
	// running has the accept loop and every connection.
	running sync.WaitGroup

	mu     sync.Mutex
	open   map[net.Conn]context.CancelFunc
	closed bool
}

func listen(l net.Listener, handle handler) *listener {
	s := &listener{Listener: l, handle: handle, open: map[net.Conn]context.CancelFunc{}}
	s.running.Go(s.accept)
	return s
}

func (l *listener) accept() {
	for {
		conn, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// Out of file descriptors, or a client that was gone already.
			slog.Warn("accept failed", "err", err)
			time.Sleep(50 * time.Millisecond)
			continue
		}
		slog.Debug("connection accepted", "peer", conn.RemoteAddr())
		l.serve(conn)
	}
}

// serve starts the handler for a connection, unless the listener has closed in
// the meantime.
func (l *listener) serve(conn net.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		_ = conn.Close()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.open[conn] = cancel
	l.running.Go(func() {
		defer func() {
			cancel()
			_ = conn.Close()
			l.mu.Lock()
			defer l.mu.Unlock()
			delete(l.open, conn)
		}()
		l.handle(ctx, conn)
	})
}

// hangUp closes the open connections without a goodbye.
func (l *listener) hangUp() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for conn, cancel := range l.open {
		cancel()
		_ = conn.Close()
	}
}

// stop closes the listener and its connections, and waits until every handler
// has returned.
func (l *listener) stop() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	_ = l.Close()
	l.hangUp()
	l.running.Wait()
}

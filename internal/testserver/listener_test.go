package testserver

import (
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// echo listens with a handler that sends everything back.
func echo(t *testing.T) (*listener, *atomic.Int32) {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	running := new(atomic.Int32)
	l := listen(inner, func(ctx context.Context, conn net.Conn) {
		running.Add(1)
		defer running.Add(-1)
		_, _ = io.Copy(conn, conn)
		if ctx.Err() == nil {
			// The client has closed its side.
			_, _ = io.WriteString(conn, "bye")
		}
	})
	t.Cleanup(l.stop)
	return l, running
}

func dialEcho(t *testing.T, l *listener) *net.TCPConn {
	t.Helper()
	conn, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	got := make([]byte, 5)
	if _, err := io.WriteString(conn, "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "hello" {
		t.Fatalf("got %q, %v", got, err)
	}
	return conn.(*net.TCPConn)
}

func TestListener(t *testing.T) {
	l, running := echo(t)
	first, second := dialEcho(t, l), dialEcho(t, l)

	// A handler that returns ends its connection and no other.
	_ = first.CloseWrite()
	if rest, err := io.ReadAll(first); err != nil || string(rest) != "bye" {
		t.Errorf("got %q, %v", rest, err)
	}

	l.hangUp()
	if rest, _ := io.ReadAll(second); len(rest) != 0 {
		t.Errorf("a hang-up has no goodbye: %q", rest)
	}
	third := dialEcho(t, l)

	l.stop()
	if n := running.Load(); n != 0 {
		t.Errorf("%d handlers still run", n)
	}
	if rest, _ := io.ReadAll(third); len(rest) != 0 {
		t.Errorf("no goodbye here either: %q", rest)
	}
	if conn, err := net.Dial("tcp", l.Addr().String()); err == nil {
		_ = conn.Close()
		t.Error("the listener is closed")
	}
	if len(l.open) != 0 {
		t.Errorf("%d connections are left", len(l.open))
	}
}

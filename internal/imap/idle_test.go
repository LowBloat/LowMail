package imap

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

func TestIdleReportsNews(t *testing.T) {
	for name, news := range map[string]string{
		"new mail": "* 4 EXISTS", "removal": "* 2 EXPUNGE", "removal with QRESYNC": "* VANISHED 7", "flags": `* 2 FETCH (UID 5 FLAGS (\Seen))`,
	} {
		t.Run(name, func(t *testing.T) {
			c := script(t, "IDLE", `
				C: A0001 IDLE
				S: + idling
				S: * OK Still here
				S: `+news+`
				C: DONE
				S: A0001 OK Idle completed
				C: A0002 NOOP
				S: A0002 OK
			`).inbox(3)
			if changed, err := c.Idle(t.Context(), time.Minute); err != nil || !changed {
				t.Error(changed, err)
			}
			if err := c.Noop(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
}

// News that comes before the server is idle, or while IDLE ends, is not
// repeated by the server.
func TestIdleKeepsNewsAtItsEdges(t *testing.T) {
	c := script(t, "IDLE", `
		C: A0001 IDLE
		S: * 4 EXISTS
		S: +
		C: DONE
		S: A0001 OK Idle completed
	`).inbox(3)
	if changed, err := c.Idle(t.Context(), time.Minute); err != nil || !changed || c.selected.Exists != 4 {
		t.Error(changed, err, c.selected)
	}
	c = script(t, "IDLE", `
		C: A0001 IDLE
		S: + idling
		C: DONE
		S: * 4 EXISTS
		S: A0001 OK Idle completed
	`).inbox(3)
	if changed, err := c.Idle(t.Context(), 10*time.Millisecond); err != nil || !changed || c.selected.Exists != 4 {
		t.Error(changed, err, c.selected)
	}
}

// What the server tells during another command is not repeated either.
func TestNews(t *testing.T) {
	c := script(t, "", `
		C: A0001 UID SEARCH ALL
		S: * SEARCH 5 6 7
		S: * 3 EXISTS
		S: * 1 FETCH (UID 5 FLAGS (\Seen))
		S: A0001 OK
		C: A0002 UID SEARCH ALL
		S: * SEARCH 5 6 7
		S: * 4 EXISTS
		S: A0002 OK
		C: A0003 NOOP
		S: * 1 EXPUNGE
		S: * 4 EXISTS
		S: A0003 OK
		C: A0004 NOOP
		S: * VANISHED 8
		S: A0004 OK
	`)
	last := c.inbox(3).News()
	for i, want := range []bool{false, true, true, true} {
		var err error
		if i < 2 {
			_, err = c.AllUIDs(t.Context())
		} else {
			err = c.Noop(t.Context())
		}
		if news := c.News(); err != nil || (news != last) != want {
			t.Errorf("command %d: %d, was %d, %v", i+1, news, last, err)
		}
		last = c.News()
	}
}

// The wait has an end even when the server says every two minutes that it is
// still there, as Dovecot does.
func TestIdleEndsInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := pipe(t)
		c := newConn(client)
		c.inbox(3)
		go func() {
			readLine(t, server, "A0001 IDLE\r\n")
			io.WriteString(server, "+ idling\r\n")
			time.Sleep(2 * time.Minute)
			// In pieces, over the end of the wait.
			io.WriteString(server, "* OK Still here\r\n* OK Sti")
			readLine(t, server, "DONE\r\n")
			io.WriteString(server, "ll here\r\nA0001 OK done\r\n")
			readLine(t, server, "A0002 NOOP\r\n")
			io.WriteString(server, "A0002 OK done\r\n")
		}()
		start := time.Now()
		changed, err := c.Idle(t.Context(), 4*time.Minute)
		if took := time.Since(start); err != nil || changed || took != 4*time.Minute {
			t.Errorf("%v, %v after %s", changed, err, took)
		}
		if err := c.Noop(t.Context()); err != nil {
			t.Error(err)
		}
	})
}

// A deadline of the caller is no different from being told to stop.
func TestIdleDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for range 20 {
			c := script(t, "IDLE", `
				C: A0001 IDLE
				S: + idling
				C: DONE
				S: A0001 OK Idle completed
			`)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			if changed, err := c.Idle(ctx, 4*time.Minute); !errors.Is(err, context.DeadlineExceeded) || changed || c.closed {
				t.Fatal(changed, err)
			}
		}
	})
}

// Told to stop, it leaves the connection good enough to say goodbye.
func TestIdleStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := script(t, "IDLE", `
			C: A0001 IDLE
			S: + idling
			C: DONE
			S: A0001 OK Idle completed
			C: A0002 LOGOUT
			S: * BYE
			S: A0002 OK
		`)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Minute, cancel)
		start := time.Now()
		if changed, err := c.Idle(ctx, 4*time.Minute); !errors.Is(err, context.Canceled) || changed || c.closed {
			t.Error(changed, err)
		}
		if took := time.Since(start); took != time.Minute {
			t.Errorf("after %s", took)
		}
		if _, err := c.Idle(ctx, time.Minute); !errors.Is(err, context.Canceled) || c.closed {
			t.Error("stopped before it starts:", err)
		}
		c.Logout()

		// A server that is gone does not hold it up.
		c = script(t, "IDLE", `
			C: A0001 IDLE
			S: + idling
			C: DONE
		`)
		ctx, cancel = context.WithCancel(t.Context())
		time.AfterFunc(time.Minute, cancel)
		start = time.Now()
		if _, err := c.Idle(ctx, 4*time.Minute); err == nil || !c.closed {
			t.Error("dead server:", err)
		}
		if took := time.Since(start); took != time.Minute+logoutTimeout {
			t.Errorf("dead server: after %s", took)
		}
	})
}

// A connection that died without a sign is noticed soon after the wait.
func TestIdleOnADeadConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := script(t, "IDLE", `
			C: A0001 IDLE
			S: + idling
			C: DONE
		`)
		start := time.Now()
		if _, err := c.Idle(t.Context(), 4*time.Minute); err == nil || !c.closed {
			t.Error(err)
		}
		if took := time.Since(start); took != 4*time.Minute+checkTimeout {
			t.Errorf("after %s", took)
		}
	})
}

func TestIdleErrors(t *testing.T) {
	c := script(t, "IDLE", `
		C: A0001 IDLE
		S: A0001 BAD Unknown command
		C: A0002 IDLE
		S: + idling
		S: * BYE Autologout
		close
	`)
	_, err := c.Idle(t.Context(), time.Minute)
	wantError(t, err, apperr.Server, "The server refused the operation.", "Unknown command")
	_, err = c.Idle(t.Context(), time.Minute)
	wantError(t, err, apperr.Network, "The server closed the connection.", "Autologout")
	if !c.closed {
		t.Error("still open")
	}
}

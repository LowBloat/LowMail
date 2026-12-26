package imap

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
)

// testPool is a pool whose connections follow a transcript each. It counts
// those opened.
func testPool(t *testing.T, size int, caps string, transcripts ...string) (*Pool, *int) {
	p := NewPool(model.AccountConfig{ID: "a"}, oauth.WithPassword("secret"), size)
	opened := new(int)
	p.open = func(ctx context.Context, account model.AccountConfig, _ oauth.Credentials) (*Conn, error) {
		if account.ID != "a" {
			t.Error("another account")
		}
		if err := ctx.Err(); err != nil {
			return nil, apperr.From(err)
		}
		if *opened == len(transcripts) {
			return nil, errors.New("no more connections")
		}
		*opened++
		return script(t, caps, transcripts[*opened-1]), nil
	}
	return p, opened
}

func noops(tags ...string) string {
	var out strings.Builder
	for _, tag := range tags {
		out.WriteString("C: " + tag + " NOOP\nS: " + tag + " OK\n")
	}
	return out.String()
}

const goodbye = "C: A0001 LOGOUT\nS: A0001 OK"

func get(t *testing.T, p *Pool, careful bool) *Pooled {
	t.Helper()
	c, err := p.Get(t.Context(), careful)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPoolReuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, opened := testPool(t, 2, "", noops("A0001", "A0002")+strings.ReplaceAll(goodbye, "A0001", "A0003"), goodbye)
		if _, known := p.Caps(); known {
			t.Error("capabilities of a server nobody asked")
		}
		first, second := get(t, p, false), get(t, p, false)
		if _, known := p.Caps(); !known || *opened != 2 || first.Conn.verdicts != second.Conn.verdicts {
			t.Error("two connections")
		}
		used := first.Conn
		second.Release()
		first.Release()
		first.Release()
		// The one used last, without a check for a minute, or five seconds
		// when it matters.
		time.Sleep(time.Minute)
		c := get(t, p, false)
		if c.Conn != used || used.tags != 0 {
			t.Error("not the one used last, or checked")
		}
		c.Release()
		time.Sleep(5 * time.Second)
		get(t, p, true).Release()
		if used.tags != 0 {
			t.Error("checked too soon")
		}
		time.Sleep(6 * time.Second)
		get(t, p, true).Release()
		if used.tags != 1 {
			t.Error("not checked before a careful operation")
		}
		time.Sleep(61 * time.Second)
		get(t, p, false).Release()
		if used.tags != 2 || *opened != 2 {
			t.Error("not checked after a minute")
		}
		p.Close()
		if !used.closed || len(p.idle) != 0 {
			t.Error("still open")
		}
	})
}

func TestPoolLimitsConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, opened := testPool(t, 0, "", goodbye)
		c := get(t, p, false)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, err := p.Get(ctx, false); !apperr.Is(err, apperr.Network) {
			t.Error("a second connection:", err)
		}
		time.AfterFunc(time.Second, c.Release)
		start := time.Now()
		get(t, p, false).Release()
		if time.Since(start) != time.Second || *opened != 1 {
			t.Error("did not wait for its turn")
		}
		p.Close()
	})
}

func TestPoolDropsBadConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, opened := testPool(t, 1, "",
			"C: A0001 NOOP\nclose",             // fails in use
			"C: A0001 NOOP\nS: A0001 BAD what", // no longer any use
			"C: A0001 NOOP",                    // does not answer the check
			goodbye,                            // too old
			"", goodbye)
		c := get(t, p, false)
		if err := c.Noop(t.Context()); err == nil {
			t.Error("no error")
		}
		c.Release()
		get(t, p, false).Release()
		if *opened != 2 {
			t.Error("kept after an error:", *opened)
		}
		time.Sleep(2 * time.Minute)
		get(t, p, false).Release()
		if *opened != 3 {
			t.Error("kept after a refused check:", *opened)
		}
		time.Sleep(2 * time.Minute)
		start := time.Now()
		get(t, p, false).Release()
		if *opened != 4 || time.Since(start) != checkTimeout {
			t.Error("kept without an answer:", *opened, time.Since(start))
		}
		time.Sleep(16 * time.Minute)
		c = get(t, p, false)
		if *opened != 5 {
			t.Error("kept too long:", *opened)
		}
		// The caller says so.
		c.Close()
		c.Release()
		get(t, p, false).Release()
		if *opened != 6 {
			t.Error("kept after Close:", *opened)
		}
		p.Close()
	})
}

func TestPoolErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _ := testPool(t, 1, "")
		for range 3 {
			// Each gives its turn back.
			if _, err := p.Get(t.Context(), false); err == nil || err.Error() != "no more connections" {
				t.Fatal(err)
			}
		}
		// Told to stop during the check, it does not try the next one.
		p, opened := testPool(t, 1, "", "C: A0001 NOOP", "")
		get(t, p, false).Release()
		time.Sleep(2 * time.Minute)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		if _, err := p.Get(ctx, false); !apperr.Is(err, apperr.Network) || *opened != 1 {
			t.Error(err, *opened)
		}
		p.Close()
	})
}

// A connection on loan when the pool closes is closed when it comes back.
func TestPoolClosesLoans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _ := testPool(t, 2, "", "", "")
		c := get(t, p, false)
		conn := c.Conn
		p.Close()
		c.Release()
		if !conn.closed {
			t.Error("still open")
		}
		c = get(t, p, false)
		conn = c.Conn
		c.Release()
		if !conn.closed {
			t.Error("still open")
		}
	})
}

func TestPoolEnablesModSeq(t *testing.T) {
	p, _ := testPool(t, 2, "ENABLE CONDSTORE", "C: A0001 ENABLE CONDSTORE\nS: * ENABLED CONDSTORE\nS: A0001 OK\nC: A0002 LOGOUT\nS: A0002 OK",
		"C: A0001 ENABLE CONDSTORE\nclose")
	p.SetModSeq(true)
	c := get(t, p, false)
	if !c.CondStore() || c.QResync() {
		t.Error("not enabled")
	}
	if _, err := p.Get(t.Context(), false); !apperr.Is(err, apperr.Network) {
		t.Error(err)
	}
	c.Release()
	p.Close()
	if caps, known := p.Caps(); !known || !caps.Has("ENABLE") {
		t.Error("capabilities")
	}
	if p.Account().ID != "a" || p.Credentials().Password() != "secret" {
		t.Error("account")
	}
}

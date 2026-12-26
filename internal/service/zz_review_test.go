package service

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

// zzCut is a way to the server that does something at the nth line.
type zzCut struct {
	to      model.Endpoint
	hide    []string
	left    atomic.Int64 // lines left; <0 off
	client  atomic.Bool  // count the client's lines
	action  atomic.Pointer[func()]
	fired   atomic.Bool
	lastLog atomic.Pointer[string]
}

func (z *zzCut) hit(line string) bool {
	if z.left.Load() < 0 {
		return false
	}
	if z.left.Add(-1) == 0 {
		z.left.Store(-1)
		z.fired.Store(true)
		z.lastLog.Store(&line)
		if f := z.action.Load(); f != nil {
			(*f)()
			return false
		}
		return true
	}
	return false
}

func (z *zzCut) serve(t *testing.T) model.Endpoint {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	z.left.Store(-1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				s, err := net.Dial("tcp", net.JoinHostPort(z.to.Host, fmt.Sprint(z.to.Port)))
				if err != nil {
					c.Close()
					return
				}
				pipe := func(from, to net.Conn, client bool) {
					defer from.Close()
					defer to.Close()
					r := bufio.NewReaderSize(from, 1<<20)
					for {
						line, err := r.ReadString('\n')
						if line != "" {
							if z.client.Load() == client && z.hit(line) {
								return
							}
							if !client {
								for _, h := range z.hide {
									if strings.Contains(line, "CAPABILITY") {
										line = strings.ReplaceAll(line, " "+h, " X"+h[1:])
									}
								}
							}
							if _, err := to.Write([]byte(line)); err != nil {
								return
							}
						}
						if err != nil {
							return
						}
					}
				}
				go pipe(c, s, true)
				pipe(s, c, false)
			}()
		}
	}()
	return endpoint(l.Addr().(*net.TCPAddr).AddrPort())
}

func zzEach(t *testing.T, hide []string, copied bool, op func(t *testing.T, c *Client, direct *Client, z *zzCut, arm func() context.Context, what string)) {
	for _, client := range []bool{false, true} {
		for _, cancelIt := range []bool{false, true} {
			server := startServer(t)
			z := &zzCut{to: endpoint(server.IMAPAddr()), hide: hide}
			at := z.serve(t)
			o := options(t, server, alice, func(o *Options) { o.Account.IMAP = at })
			if copied {
				withCopy("")(&o)
			}
			c := open(t, o)
			direct := open(t, options(t, server, alice))
			z.client.Store(client)
			for n := int64(1); n < 80; n++ {
				z.fired.Store(false)
				what := fmt.Sprintf("client %v cancel %v n %d", client, cancelIt, n)
				var cancel context.CancelFunc
				arm := func() context.Context {
					ctx := t.Context()
					if cancelIt {
						ctx, cancel = context.WithCancel(ctx)
						f := func() { cancel(); time.Sleep(time.Millisecond) }
						z.action.Store(&f)
					}
					z.left.Store(n)
					return ctx
				}
				op(t, c, direct, z, arm, what)
				z.left.Store(-1)
				z.action.Store(nil)
				if !z.fired.Load() {
					t.Logf("%s: done after %d", what, n)
					break
				}
			}
		}
	}
}

func zzOutcome(z *zzCut, err error) string {
	at := ""
	if p := z.lastLog.Load(); p != nil {
		at = strings.TrimSpace(*p)
		at = at[:min(len(at), 60)]
	}
	if err != nil {
		return fmt.Sprintf("at %q: %s", at, describe(err))
	}
	return fmt.Sprintf("at %q: ok", at)
}

func TestZZSaveDraft(t *testing.T) {
	for _, hide := range [][]string{nil, {"UIDPLUS", "MOVE"}} {
		i := 0
		zzEach(t, hide, true, func(t *testing.T, c, direct *Client, z *zzCut, arm func() context.Context, what string) {
			i++
			subject := fmt.Sprintf("Draft %d", i)
			draft := letter(t, c, subject)
			first := must(c.saveDraft(t.Context(), draft))(t)
			first.HTML = new("<p>second text</p>")
			ctx := arm()
			second, err := c.saveDraft(ctx, first)
			z.left.Store(-1)
			got := withSubject(t, direct, "Drafts", subject)
			t.Logf("%s %s: %d drafts", what, zzOutcome(z, err), len(got))
			if len(got) == 0 {
				t.Errorf("%s LOST", what)
			}
			if err == nil {
				newest := got[0]
				for _, g := range got {
					if g.UID > newest.UID {
						newest = g
					}
				}
				if second.DraftRef == nil || second.DraftRef.UID != newest.UID {
					t.Errorf("%s ref %+v newest %d", what, second.DraftRef, newest.UID)
				}
				m := must(direct.message(t.Context(), "Drafts", newest.UID, reading{}))(t)
				if !strings.Contains(model.Str(m.HTML), "second text") {
					t.Errorf("%s OLD TEXT", what)
				}
			} else if len(got) > 2 {
				t.Errorf("%s too many", what)
			}
		})
	}
}

func TestZZSend(t *testing.T) {
	i := 0
	zzEach(t, nil, true, func(t *testing.T, c, direct *Client, z *zzCut, arm func() context.Context, what string) {
		i++
		subject := fmt.Sprintf("Send %d", i)
		draft := letter(t, c, subject)
		first := must(c.saveDraft(t.Context(), draft))(t)
		ctx := arm()
		result, err := c.send(ctx, first, true)
		z.left.Store(-1)
		sent := withSubject(t, direct, "Sent", subject)
		drafts := withSubject(t, direct, "Drafts", subject)
		t.Logf("%s %s: %+v, %d copies, %d drafts", what, zzOutcome(z, err), result, len(sent), len(drafts))
		if len(sent) > 1 || result.Saved != (len(sent) == 1) {
			t.Errorf("%s copies %d", what, len(sent))
		}
	})
}

func TestZZMove(t *testing.T) {
	for _, hide := range [][]string{nil, {"MOVE"}, {"MOVE", "UIDPLUS"}} {
		i := 0
		var server interface{}
		_ = server
		zzEach(t, hide, true, func(t *testing.T, c, direct *Client, z *zzCut, arm func() context.Context, what string) {
			i++
			subject := fmt.Sprintf("Move %d", i)
			uid := must(direct.appendUnique(t.Context(), "INBOX", nil, []byte("From: a@example.com\r\nSubject: "+subject+"\r\nMessage-ID: <"+fmt.Sprint(i, "mv@x")+">\r\n\r\nx\r\n"), fmt.Sprint(i, "mv@x")))(t)
			mailPage(t, c, "INBOX", 10)
			ctx := arm()
			_, err := c.moveMessages(ctx, "INBOX", []uint32{uid}, "Archive")
			z.left.Store(-1)
			in, there := withSubject(t, direct, "INBOX", subject), withSubject(t, direct, "Archive", subject)
			t.Logf("%s hide %v %s: %d in, %d there", what, hide, zzOutcome(z, err), len(in), len(there))
			if len(in)+len(there) == 0 || len(there) > 1 || err == nil && (len(in) != 0 || len(there) != 1) {
				t.Errorf("%s WRONG %d %d", what, len(in), len(there))
			}
			// and the copy follows
			mine := withSubject(t, c, "INBOX", subject)
			if len(mine) != len(in) {
				t.Errorf("%s copy has %d, server %d", what, len(mine), len(in))
			}
		})
	}
}

func TestZZRead(t *testing.T) {
	zzEach(t, nil, true, func(t *testing.T, c, direct *Client, z *zzCut, arm func() context.Context, what string) {
		if err := direct.setFlags(t.Context(), "INBOX", mailPage(t, direct, "INBOX", 1).UIDs[:3], flagChange{Flagged: new(strings.Contains(what, "1"))}); err != nil {
			t.Fatal(err)
		}
		c.setReachable(true)
		ctx := arm()
		q := mailQuery("INBOX", 500)
		page, err := c.listConversations(ctx, q)
		off := err == nil && page.Offline
		var m *model.Message
		var err2 error
		if err == nil {
			m, err2 = c.message(ctx, "INBOX", page.UIDs[int(z.left.Load()+80)%len(page.UIDs)], reading{markSeen: true})
		}
		z.left.Store(-1)
		t.Logf("%s %s: offline %v; %v %v", what, zzOutcome(z, err), off, m != nil, err2)
		c.setReachable(true)
		a, b := must(c.listConversations(t.Context(), q))(t), must(direct.listConversations(t.Context(), q))(t)
		if jsonText(t, a) != jsonText(t, b) {
			t.Errorf("%s differ", what)
		}
		if err != nil && !apperr.IsConnection(err) {
			t.Errorf("%s: %s", what, describe(err))
		}
	})
}

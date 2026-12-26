package testserver_test

import (
	"net"
	"net/netip"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver"
)

func withoutSeed(config *testserver.Config) { config.SeedDemoData = false }

func TestDeliver(t *testing.T) {
	server := start(t, withoutSeed)
	raw := []byte(sampleMessage("one"))
	if uid := server.Deliver("ALICE@lowmail.test", "inbox", raw, `\seen`); uid != 1 {
		t.Errorf("UID %d", uid)
	}
	raw[0] = 'X' // the server has its own copy
	if uid := server.Deliver(alice, "INBOX", raw); uid != 2 {
		t.Errorf("UID %d", uid)
	}
	if uid := server.Deliver(alice, "New/Folder/", raw); uid != 1 {
		t.Errorf("UID %d", uid)
	}
	for mailbox, want := range map[string]uint64{"Inbox": 3, "New/Folder": 2, "New": 1} {
		if got, ok := server.HighestModSeq(alice, mailbox); !ok || got != want {
			t.Errorf("%s: %d, %t, want %d", mailbox, got, ok, want)
		}
	}
	if _, ok := server.HighestModSeq(bob, "New"); ok {
		t.Error("Bob has no such mailbox")
	}
	first := server.ResetUIDValidity(alice, "inbox")
	if second := server.ResetUIDValidity(alice, "INBOX"); second <= first {
		t.Errorf("UIDVALIDITY %d after %d", second, first)
	}
	if uid := server.Deliver(alice, "INBOX", raw); uid != 3 {
		t.Errorf("UID %d after counting again", uid)
	}
	if len(server.Outbound()) != 0 || len(server.SieveScripts(alice)) != 0 || server.SieveScripts("nobody@x") != nil {
		t.Error("nothing was sent and there are no scripts")
	}
	mustPanic(t, "an unknown user", func() { server.Deliver("nobody@x", "INBOX", raw) })
	mustPanic(t, "an unknown mailbox", func() { server.ResetUIDValidity(alice, "Missing") })
	mustPanic(t, "no OAuth server", func() { server.TokenRequests() })
	if server.OAuthIssuer() != "" {
		t.Error("there is no OAuth server")
	}
	// The panics have left the store unlocked.
	server.LockKeywords(true)
	server.SetCondstore(false)
}

func mustPanic(t *testing.T, why string, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s has to panic", why)
		}
	}()
	f()
}

func TestAddresses(t *testing.T) {
	server := start(t, withoutSeed, func(c *testserver.Config) {
		c.Bind = netip.Addr{}
		oauth := testserver.DefaultOAuthConfig()
		c.OAuth = &oauth
	})
	seen := map[uint16]bool{}
	for _, addr := range []netip.AddrPort{server.IMAPAddr(), server.SMTPAddr(), server.SieveAddr(), server.DAVAddr()} {
		if addr.Addr().String() != "127.0.0.1" || addr.Port() == 0 || seen[addr.Port()] {
			t.Errorf("address %s", addr)
		}
		seen[addr.Port()] = true
	}
	issuer, ok := strings.CutPrefix(server.OAuthIssuer(), "http://")
	if addr, err := netip.ParseAddrPort(issuer); !ok || err != nil || addr.Addr().String() != "127.0.0.1" || seen[addr.Port()] {
		t.Errorf("issuer %q", server.OAuthIssuer())
	}
}

func TestStartFailsAsAWhole(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	config := testserver.DefaultConfig()
	config.IMAPPort, config.SMTPPort, config.SeedDemoData = 0, 0, false
	config.SievePort = uint16(taken.Addr().(*net.TCPAddr).Port)
	server, err := testserver.Start(config)
	if server != nil || err == nil || !strings.HasPrefix(err.Error(), "cannot bind ManageSieve listener on 127.0.0.1:") {
		t.Errorf("got %v, %v", server, err)
	}
}

func TestShutdown(t *testing.T) {
	server := start(t, withoutSeed)
	addrs := []netip.AddrPort{server.IMAPAddr(), server.SMTPAddr(), server.SieveAddr(), server.DAVAddr()}
	server.Shutdown()
	server.Shutdown()
	for _, addr := range addrs {
		if conn, err := net.DialTimeout("tcp", addr.String(), time.Second); err == nil {
			_ = conn.Close()
			t.Errorf("%s still answers", addr)
		}
	}
}

// A test may start hundreds of servers: whatever the clients of one were
// doing, nothing of it may stay behind.
func TestShutdownLeavesNothingRunning(t *testing.T) {
	before := runtime.NumGoroutine()
	for range 20 {
		server := start(t, func(c *testserver.Config) {
			oauth := testserver.DefaultOAuthConfig()
			c.OAuth = &oauth
		})
		oauth := netip.MustParseAddrPort(strings.TrimPrefix(server.OAuthIssuer(), "http://"))
		const login = "a LOGIN alice@lowmail.test alice\r\nb SELECT INBOX\r\n"
		clients := []*rawClient{connect(t, server.IMAPAddr()), connect(t, server.SMTPAddr()), connect(t, server.SieveAddr()), connect(t, server.DAVAddr()), connect(t, oauth)}
		clients[0].send(login + "c IDLE\r\n")
		clients[1].send("AUTH LOGIN\r\n")
		clients[2].send("PUTSCRIPT \"a\" {100+}\r\nx")
		clients[3].send("PUT /dav/x HTTP/1.1\r\nContent-Length: 100\r\n\r\nx")
		clients[4].send("POST /token HTTP/1.1\r\nContent-Le")
		// This one never reads, until the server cannot write any more.
		deaf := connect(t, server.IMAPAddr())
		deaf.send(login + strings.Repeat("c FETCH 1:* BODY[]\r\n", 200))
		for !strings.HasPrefix(clients[0].line(), "+ ") {
		}
		begin := time.Now()
		server.Shutdown()
		if took := time.Since(begin); took > 2*time.Second {
			t.Errorf("Shutdown took %s", took)
		}
	}
	// The clients are still there.
	for range 200 {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("%d goroutines, %d before", runtime.NumGoroutine(), before)
}

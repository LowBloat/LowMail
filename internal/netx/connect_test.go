package netx

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

func addrs(texts ...string) (out []netip.Addr) {
	for _, s := range texts {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func TestInterleave(t *testing.T) {
	got := interleave(addrs("1.0.0.1", "1.0.0.2", "1.0.0.3", "2001::1", "2001::2"), 25)
	want := []string{"[2001::1]:25", "1.0.0.1:25", "[2001::2]:25", "1.0.0.2:25", "1.0.0.3:25"}
	if !slices.EqualFunc(got, want, func(a netip.AddrPort, b string) bool { return a.String() == b }) {
		t.Errorf("got %v", got)
	}
}

// closeSpy is a connection that notes it was closed.
type closeSpy struct {
	net.Conn
	closed bool
}

func (c *closeSpy) Close() error { c.closed = true; return nil }

func TestRace(t *testing.T) {
	refused := errors.New("refused")
	type answer struct {
		after time.Duration
		err   error
		// stubborn connections are made even when no longer wanted.
		stubborn bool
	}
	run := func(answers ...answer) (index int, took time.Duration, started []time.Duration, conns []*closeSpy, err error) {
		begin := time.Now()
		var list []netip.AddrPort
		for i := range answers {
			list = append(list, netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 0, byte(i)}), 1))
			conns = append(conns, &closeSpy{})
		}
		started = make([]time.Duration, len(answers))
		conn, err := race(context.Background(), list, func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			i := int(addr.Addr().As4()[3])
			started[i] = time.Since(begin)
			select {
			case <-time.After(answers[i].after):
			case <-ctx.Done():
				if !answers[i].stubborn {
					return nil, ctx.Err()
				}
			}
			if answers[i].err != nil {
				return nil, answers[i].err
			}
			return conns[i], nil
		})
		index = -1
		for i, c := range conns {
			if conn == net.Conn(c) {
				index = i
			}
		}
		return index, time.Since(begin), started, conns, err
	}
	synctest.Test(t, func(t *testing.T) {
		// A silent first address costs the head start of the second only.
		i, took, _, _, err := run(answer{after: time.Hour}, answer{after: time.Millisecond}, answer{})
		if i != 1 || took != 251*time.Millisecond || err != nil {
			t.Errorf("silent first: %d after %v, %v", i, took, err)
		}
		// One that fails at once costs nothing.
		i, took, _, _, err = run(answer{err: refused}, answer{after: time.Millisecond})
		if i != 1 || took != time.Millisecond || err != nil {
			t.Errorf("refused first: %d after %v, %v", i, took, err)
		}
		// After a failure the next head start begins anew.
		_, _, started, _, _ := run(answer{after: 100 * time.Millisecond, err: refused}, answer{after: time.Hour}, answer{})
		if want := []time.Duration{0, 100 * time.Millisecond, 350 * time.Millisecond}; !slices.Equal(started, want) {
			t.Errorf("started at %v, want %v", started, want)
		}
		// The slower connection is closed, not leaked.
		i, _, _, conns, _ := run(answer{after: 300 * time.Millisecond, stubborn: true}, answer{after: time.Millisecond})
		if i != 1 || !conns[0].closed || conns[1].closed {
			t.Errorf("late connection: %d, closed %v %v", i, conns[0].closed, conns[1].closed)
		}
		last := errors.New("last")
		if _, _, _, _, err = run(answer{err: refused}, answer{after: time.Second, err: last}); err != last {
			t.Errorf("all fail: %v", err)
		}
	})
}

// listen accepts connections and hands them to serve, one at a time.
func listen(t *testing.T, serve func(net.Conn)) (host string, port uint16) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			serve(c)
			c.Close()
		}
	}()
	t.Cleanup(func() { l.Close(); <-done })
	return "127.0.0.1", uint16(l.Addr().(*net.TCPAddr).Port)
}

func wantError(t *testing.T, err error, kind apperr.Kind, message string) *apperr.Error {
	t.Helper()
	e, ok := err.(*apperr.Error)
	if !ok || e.Kind != kind || !strings.HasPrefix(e.Message, message) {
		t.Fatalf("got %#v, want %s %q", err, kind, message)
	}
	return e
}

func TestConnectTCP(t *testing.T) {
	host, port := listen(t, func(c net.Conn) { io.WriteString(c, "hi") })
	for _, name := range []string{host, "localhost"} {
		conn, err := ConnectTCP(t.Context(), name, port)
		if err != nil {
			t.Fatal(name, err)
		}
		if b, _ := io.ReadAll(conn); string(b) != "hi" {
			t.Errorf("%s: read %q", name, b)
		}
		conn.Close()
	}

	_, err := ConnectTCP(t.Context(), "", 25)
	if e := wantError(t, err, apperr.Network, "The server name  was not found."); e.Detail == "" {
		t.Error("no detail")
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := uint16(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	_, err = ConnectTCP(t.Context(), "127.0.0.1", closed)
	wantError(t, err, apperr.Network, "Could not connect to 127.0.0.1:")

	late, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	_, err = ConnectTCP(late, host, port)
	wantError(t, err, apperr.Network, "127.0.0.1:")
	if !strings.HasSuffix(err.Error(), "did not answer in time.") {
		t.Error(err)
	}
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = ConnectTCP(stopped, host, port)
	wantError(t, err, apperr.Network, "Connection to the server failed.")
}

func TestUpgrade(t *testing.T) {
	quiet := httptest.NewUnstartedServer(nil)
	quiet.Config.ErrorLog = log.New(io.Discard, "", 0)
	quiet.StartTLS()
	defer quiet.Close()
	var sni string
	serverConfig := quiet.TLS.Clone()
	serverConfig.NextProtos = nil
	serverConfig.GetConfigForClient = func(h *tls.ClientHelloInfo) (*tls.Config, error) { sni = h.ServerName; return nil, nil }
	host, port := listen(t, func(c net.Conn) {
		s := tls.Server(c, serverConfig)
		if s.Handshake() == nil {
			io.WriteString(s, "hi")
			s.Close()
		}
	})
	connect := func() net.Conn {
		t.Helper()
		c, err := ConnectTCP(t.Context(), host, port)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	trusting := func() *tls.Config {
		pool := x509.NewCertPool()
		pool.AddCert(quiet.Certificate())
		return &tls.Config{RootCAs: pool}
	}
	const untrusted = "The server certificate is not trusted. If this is your own server with a self-signed certificate, allow invalid certificates in the account settings."

	// The test certificate is for example.com and 127.0.0.1.
	for name, wantSNI := range map[string]string{"example.com": "example.com", "127.0.0.1": ""} {
		c, err := upgrade(t.Context(), connect(), name, trusting())
		if err != nil {
			t.Fatal(name, err)
		}
		if b, err := io.ReadAll(c); string(b) != "hi" || err != nil {
			t.Errorf("%s: read %q, %v", name, b, err)
		}
		c.Close()
		if sni != wantSNI {
			t.Errorf("%s: SNI %q", name, sni)
		}
	}
	_, err := upgrade(t.Context(), connect(), "mail.example.org", trusting())
	wantError(t, err, apperr.TLS, untrusted)
	_, err = Upgrade(t.Context(), connect(), "example.com", false)
	if e := wantError(t, err, apperr.TLS, untrusted); !strings.Contains(e.Detail, "certificate") {
		t.Error(e.Detail)
	}
	for _, name := range []string{"example.com", "mail.example.org", "127.0.0.1", "::1"} {
		c, err := Upgrade(t.Context(), connect(), name, true)
		if err != nil {
			t.Fatal("lenient", name, err)
		}
		c.Close()
	}

	c := connect()
	_, err = Upgrade(t.Context(), c, "not a name", true)
	wantError(t, err, apperr.Invalid, "Invalid server name: not a name")
	if _, err := c.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Error("the socket stays open after a failure:", err)
	}
}

func TestUpgradeWithoutTLSServer(t *testing.T) {
	block := make(chan struct{})
	host, port := listen(t, func(c net.Conn) { io.WriteString(c, "* OK ready\r\n"); io.Copy(io.Discard, c) })
	silentHost, silentPort := listen(t, func(net.Conn) { <-block })
	defer close(block)
	c, err := ConnectTCP(t.Context(), host, port)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Upgrade(t.Context(), c, host, true)
	wantError(t, err, apperr.TLS, "The secure connection to the server failed.")

	if c, err = ConnectTCP(t.Context(), silentHost, silentPort); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, err = Upgrade(ctx, c, host, true)
	wantError(t, err, apperr.TLS, "The secure connection timed out.")
}

func TestServerNames(t *testing.T) {
	long := strings.Repeat("a", 63)
	for name, want := range map[string]bool{
		"mail.example.com": true, "mail.example.com.": true, "localhost": true, "a_b.example": true, "1.example": true,
		"xn--bcher-kva.example": true, "192.0.2.1": true, "::1": true, "3com.com": true, long + ".example": true,
		"": false, ".": false, "a..b": false, "a.b..": false, "-a.example": false, "a-.example": false, "a b": false,
		"bücher.example": false, "[::1]": false, "fe80::1%eth0": false, "1.2.3": false, "example.0x1f": false,
		long + "a.example": false, strings.Repeat("a.", 127): false,
	} {
		if validServerName(name) != want {
			t.Errorf("%q: want %v", name, want)
		}
	}
}

func TestTLSConfigs(t *testing.T) {
	strict, lenient := TLSConfig(false), TLSConfig(true)
	if strict.InsecureSkipVerify || strict.RootCAs == nil || strict.MinVersion != tls.VersionTLS12 {
		t.Error("strict configuration")
	}
	if !lenient.InsecureSkipVerify || lenient.MinVersion != tls.VersionTLS12 {
		t.Error("lenient configuration")
	}
	strict.ServerName = "x"
	if TLSConfig(false).ServerName != "" {
		t.Error("callers share a configuration")
	}
	if strict.ClientSessionCache == lenient.ClientSessionCache {
		t.Error("a session made without checks must not be resumed with them")
	}
	if IsCertificateError(errors.New("remote error: tls: certificate required")) || IsCertificateError(nil) {
		t.Error("not about the server's certificate")
	}
}

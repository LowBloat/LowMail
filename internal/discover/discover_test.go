package discover

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/oauth"
)

func TestKnownProviders(t *testing.T) {
	for domain, want := range map[string]oauth.Kind{
		"gmail.com": oauth.Google, "GoogleMail.com.": oauth.Google, "Hotmail.co.uk": oauth.Microsoft, "outlook.com": oauth.Microsoft,
		"outlook.com.br": oauth.Microsoft, "live.fr": oauth.Microsoft, "msn.com": oauth.Microsoft,
		"outlook.example-company.com": "", "live.example": "", "outlook": "", "example.com": "", "mygmail.com": "",
	} {
		if got, ok := providerForDomain(domain); got != want || ok != (want != "") {
			t.Errorf("%s: %q %v", domain, got, ok)
		}
	}
	for host, want := range map[string]oauth.Kind{
		"aspmx.l.google.com": oauth.Google, "smtp.google.com.": oauth.Google, "ASPMX2.GoogleMail.com": oauth.Google,
		"contoso-com.mail.protection.outlook.com": oauth.Microsoft, "mx1.mxroute.com": "", "notgoogle.com": "",
	} {
		if got, ok := providerForMX([]string{host, "other.example.net"}); got != want || ok != (want != "") {
			t.Errorf("%s: %q %v", host, got, ok)
		}
	}
	if _, ok := providerForMX(nil); ok {
		t.Error("no MX host")
	}
}

func TestKnownProvidersGetTheirServersWithoutProbing(t *testing.T) {
	useDNS(t, map[string]string{
		"company.example.": "company.example. 60 IN MX 1 aspmx.l.google.com.",
		"contoso.example.": "contoso.example. 60 IN MX 0 contoso-example.mail.protection.outlook.com.",
	})
	for email, hosts := range map[string][2]string{
		" Ana@Gmail.com":      {"imap.gmail.com", "smtp.gmail.com"},
		"É\u212AA@gmail.com":  {"imap.gmail.com", "smtp.gmail.com"},
		"bo@outlook.com":      {"outlook.office365.com", "smtp.office365.com"},
		"ana@company.example": {"imap.gmail.com", "smtp.gmail.com"},
		"bo@contoso.example":  {"outlook.office365.com", "smtp.office365.com"},
	} {
		account, err := Servers(t.Context(), email)
		want := netx.LowerASCII(strings.TrimSpace(email))
		if err != nil || account.IMAP.Host != hosts[0] || account.SMTP.Host != hosts[1] || account.Email != want || account.Username != want || account.Sieve != nil {
			t.Errorf("%s: %+v %v", email, account, err)
		}
		if kind, ok := OAuthProvider(t.Context(), email); !ok || kind == oauth.Generic {
			t.Errorf("%s: %q", email, kind)
		}
	}
	for _, email := range []string{"no-domain", "ana@localhost", "", "example.com"} {
		_, err := Servers(t.Context(), email)
		if !apperr.Is(err, apperr.Invalid) || err.Error() != "Enter a valid e-mail address." {
			t.Errorf("%q: %v", email, err)
		}
		if _, ok := OAuthProvider(t.Context(), email); ok {
			t.Errorf("%q has a provider", email)
		}
	}
	// A domain without anything.
	_, err := Servers(t.Context(), "ana@nothing.example")
	if !apperr.Is(err, apperr.NotFound) || err.Error() != "No mail server found for nothing.example. Fill in the server settings." {
		t.Error(err)
	}
	if _, ok := OAuthProvider(t.Context(), "ana@nothing.example"); ok {
		t.Error("unknown provider")
	}
}

// useDNS makes a server on this machine the resolver of a test; names that
// are not in the zone do not exist.
func useDNS(t *testing.T, zone map[string]string) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &dns.Server{PacketConn: conn, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		answer := new(dns.Msg).SetReply(q)
		if line, ok := zone[strings.ToLower(q.Question[0].Name)]; !ok {
			answer.Rcode = dns.RcodeNameError
		} else if r, _ := dns.NewRR(line); r.Header().Rrtype == q.Question[0].Qtype {
			answer.Answer = append(answer.Answer, r)
		}
		w.WriteMsg(answer)
	})}
	done := make(chan struct{})
	go func() { defer close(done); server.ActivateAndServe() }()
	system := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "udp", conn.LocalAddr().String())
	}}
	t.Cleanup(func() {
		net.DefaultResolver = system
		conn.Close()
		<-done
	})
}

// listen starts a server that sends greeting and then answers each line with
// the next of replies.
func listen(t *testing.T, greeting string, replies ...string) uint16 {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.WriteString(c, greeting)
				r := bufio.NewReader(c)
				for _, reply := range replies {
					if _, err := r.ReadString('\n'); err != nil {
						return
					}
					io.WriteString(c, reply)
				}
				io.Copy(io.Discard, r)
			}()
		}
	}()
	return uint16(l.Addr().(*net.TCPAddr).Port)
}

// trust makes the certificates of these ports valid; the servers of the
// tests have none.
func trust(t *testing.T, ports ...uint16) {
	real := upgrade
	upgrade = func(_ context.Context, conn net.Conn, _ string, _ bool) (net.Conn, error) {
		if slices.Contains(ports, uint16(conn.RemoteAddr().(*net.TCPAddr).Port)) {
			return conn, nil
		}
		return nil, apperr.New(apperr.TLS, "not trusted")
	}
	t.Cleanup(func() { upgrade = real })
}

func TestBest(t *testing.T) {
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	shut := uint16(gone.Addr().(*net.TCPAddr).Port)
	gone.Close()
	untrusted := listen(t, "")
	imaps := listen(t, "")
	imap := listen(t, "* OK ready\r\n", "* CAPABILITY X\r\na OK go\r\n")
	noSTARTTLS := listen(t, "* OK ready\r\n", "a BAD what?\r\n")
	trust(t, imaps, imap, noSTARTTLS)
	direct := func(port uint16) server { return server{"127.0.0.1", port, model.SecurityTLS} }
	startTLS := func(port uint16) server { return server{"127.0.0.1", port, model.SecurityStartTLS} }
	for name, c := range map[string]struct {
		candidates []server
		want       int
	}{
		"the first valid certificate":            {[]server{direct(shut), direct(untrusted), direct(imaps), startTLS(imap)}, 2},
		"STARTTLS counts as much":                {[]server{direct(untrusted), startTLS(imap), direct(imaps)}, 1},
		"STARTTLS refused is not secure":         {[]server{startTLS(noSTARTTLS), direct(imaps)}, 1},
		"else the first that answers":            {[]server{direct(shut), startTLS(noSTARTTLS), direct(untrusted)}, 1},
		"nobody":                                 {[]server{direct(shut)}, -1},
		"a host that cannot be in a certificate": {[]server{{"", 1, model.SecurityTLS}}, -1},
	} {
		got, ok := best(t.Context(), c.candidates, imapStartTLS)
		if ok != (c.want >= 0) || ok && got != c.candidates[c.want] {
			t.Errorf("%s: %+v %v", name, got, ok)
		}
	}
	if !answers(t.Context(), direct(untrusted)) || answers(t.Context(), direct(shut)) {
		t.Error("answers")
	}
}

func TestBestDoesNotWaitForTheRest(t *testing.T) {
	silent := listen(t, "") // never greets
	imaps := listen(t, "")
	trust(t, imaps)
	begin := time.Now()
	got, ok := best(t.Context(), []server{{"127.0.0.1", imaps, model.SecurityTLS}, {"127.0.0.1", silent, model.SecurityStartTLS}}, imapStartTLS)
	if !ok || got.port != imaps || time.Since(begin) > probeTimeout/2 {
		t.Errorf("%+v %v after %v", got, ok, time.Since(begin))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if got := probe(ctx, server{"127.0.0.1", silent, model.SecurityStartTLS}, imapStartTLS); got != closed {
		t.Errorf("one that never greets: %v", got)
	}
}

// talk is a connection whose other side is already written.
type talk struct {
	io.Reader
	sent strings.Builder
}

func (c *talk) Write(b []byte) (int, error) { return c.sent.Write(b) }

func TestStartTLS(t *testing.T) {
	for _, c := range []struct {
		name  string
		start startTLSFunc
		input string
		ok    bool
		sent  string
	}{
		{"imap", imapStartTLS, "* OK [CAPABILITY] hi\r\n* note\r\na ok Begin\r\n", true, "a STARTTLS\r\n"},
		{"imap", imapStartTLS, "* OK hi\r\na NO never\r\n", false, "a STARTTLS\r\n"},
		{"imap", imapStartTLS, "* BYE full\r\n", false, ""},
		{"imap", imapStartTLS, "220 I am SMTP\r\n", false, ""},
		{"imap", imapStartTLS, "* OK hi\r\n", false, "a STARTTLS\r\n"},
		{"imap", imapStartTLS, "* OK " + strings.Repeat("x", 100_000), false, ""},
		{"smtp", smtpStartTLS, "220-hello\r\n220 there\r\n250-a\r\n250-STARTTLS\r\n250 c\r\n220 go\r\n", true, "EHLO lowmail\r\nSTARTTLS\r\n"},
		{"smtp", smtpStartTLS, "220 hi\r\n250 a\r\n502 no\r\n", false, "EHLO lowmail\r\nSTARTTLS\r\n"},
		{"smtp", smtpStartTLS, "554 go away\r\n", false, ""},
		{"smtp", smtpStartTLS, "\r\n", false, ""},
		{"smtp", smtpStartTLS, "", false, ""},
	} {
		conn := &talk{Reader: strings.NewReader(c.input)}
		if err := c.start(conn); (err == nil) != c.ok || conn.sent.String() != c.sent {
			t.Errorf("%s %.40q: %v, sent %q", c.name, c.input, err, conn.sent.String())
		}
	}
}

// Against a real domain; needs the internet and a domain to try, so it runs
// only when asked:
//
//	LOWMAIL_DISCOVER_EMAIL=user@example.com \
//	LOWMAIL_DISCOVER_HOSTS=mail.example.com,mx.provider.net \
//	go test ./internal/discover -run CertificateForAnotherName
//
// LOWMAIL_DISCOVER_HOSTS lists the acceptable IMAP and SMTP hosts. Pick a
// domain whose imap. host answers with a certificate for another name: the
// test checks that discovery skips it.
func TestSkipsHostsWithACertificateForAnotherName(t *testing.T) {
	email, hosts := os.Getenv("LOWMAIL_DISCOVER_EMAIL"), os.Getenv("LOWMAIL_DISCOVER_HOSTS")
	if email == "" || hosts == "" {
		t.Skip("set LOWMAIL_DISCOVER_EMAIL and LOWMAIL_DISCOVER_HOSTS")
	}
	good := strings.Split(strings.ReplaceAll(hosts, " ", ""), ",")
	domain, _ := domainOf(email)
	if len(MXHosts(t.Context(), domain)) == 0 {
		t.Error("no MX hosts for", domain)
	}
	account, err := Servers(t.Context(), email)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(good, account.IMAP.Host) || account.IMAP.Port != 993 || account.IMAP.Security != model.SecurityTLS ||
		!slices.Contains(good, account.SMTP.Host) || account.Sieve == nil {
		t.Errorf("%+v", account)
	}
}

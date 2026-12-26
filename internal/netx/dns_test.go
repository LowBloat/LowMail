package netx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func itoa(port uint16) string { return strconv.Itoa(int(port)) }

// answerTo makes the DNS answer to a question from zone lines by name.
func answerTo(question *dns.Msg, zone map[string][]string) *dns.Msg {
	answer := new(dns.Msg).SetReply(question)
	q := question.Question[0]
	lines, ok := zone[strings.ToLower(q.Name)]
	if !ok {
		answer.Rcode = dns.RcodeNameError
	}
	for _, line := range lines {
		r, err := dns.NewRR(line)
		if err != nil {
			panic(err)
		}
		if r.Header().Rrtype == q.Qtype {
			answer.Answer = append(answer.Answer, r)
		}
	}
	return answer
}

// useDNS makes a server on this machine the resolver of a test.
func useDNS(t *testing.T, zone map[string][]string) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &dns.Server{PacketConn: conn, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		w.WriteMsg(answerTo(q, zone))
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

func TestLookups(t *testing.T) {
	zone := map[string][]string{
		"example.com.": {
			"example.com. 60 IN MX 20 b.example.com.", "example.com. 60 IN MX 10 Z.example.com.", "example.com. 60 IN MX 20 A.example.com.",
			"example.com. 60 IN TXT \"path=/dav\" \"/x\"", "example.com. 60 IN TXT \"v=spf1 -all\"",
		},
		"nomail.example.":        {"nomail.example. 60 IN MX 0 ."},
		"xn--bcher-kva.example.": {"xn--bcher-kva.example. 60 IN MX 1 mx.example."},
		"_caldavs._tcp.example.com.": {
			"_caldavs._tcp.example.com. 60 IN SRV 10 0 443 b.example.com.", "_caldavs._tcp.example.com. 60 IN SRV 0 5 8443 DAV.example.com.",
			"_caldavs._tcp.example.com. 60 IN SRV 0 0 0 zero.example.com.",
		},
		"_caldavs._tcp.xn--bcher-kva.example.": {"_caldavs._tcp.xn--bcher-kva.example. 60 IN SRV 0 0 443 dav.example."},
		"_carddavs._tcp.example.com.":          {"_carddavs._tcp.example.com. 60 IN SRV 0 0 0 ."},
	}
	check := func(t *testing.T) {
		mx := func(domain string) (out []string) {
			found, err := LookupMX(t.Context(), domain)
			if err != nil {
				t.Error(domain, err)
			}
			for _, m := range found {
				out = append(out, fmt.Sprint(m.Pref, " ", m.Host))
			}
			return out
		}
		if got := mx("example.com"); !slices.Equal(got, []string{"10 z.example.com", "20 a.example.com", "20 b.example.com"}) {
			t.Errorf("MX %q", got)
		}
		if got := mx("nomail.example."); len(got) != 0 {
			t.Errorf("null MX %q", got)
		}
		if got := mx("bücher.example"); !slices.Equal(got, []string{"1 mx.example"}) {
			t.Errorf("international MX %q", got)
		}
		if found, err := LookupMX(t.Context(), "missing.example"); err == nil || len(found) != 0 {
			t.Errorf("missing domain: %v %v", found, err)
		}
		srv, err := LookupSRV(t.Context(), "_caldavs._tcp.example.com")
		if err != nil || len(srv) != 2 || *srv[0] != (net.SRV{Target: "dav.example.com", Port: 8443, Weight: 5}) || srv[1].Target != "b.example.com" {
			t.Errorf("SRV %v %v", srv, err)
		}
		if srv, err := LookupSRV(t.Context(), "_caldavs._tcp.Bücher.example"); err != nil || len(srv) != 1 || srv[0].Target != "dav.example" {
			t.Errorf("international SRV %v %v", srv, err)
		}
		if srv, _ := LookupSRV(t.Context(), "_carddavs._tcp.example.com"); len(srv) != 0 {
			t.Errorf("service not there: %v", srv)
		}
		if txt, err := LookupTXT(t.Context(), "example.com"); err != nil || !slices.Equal(txt, []string{"path=/dav/x", "v=spf1 -all"}) {
			t.Errorf("TXT %q %v", txt, err)
		}
	}
	t.Run("package net", func(t *testing.T) {
		useDNS(t, zone)
		check(t)
	})
	t.Run("system query", func(t *testing.T) {
		systemQuery = func(_ context.Context, name string, recordType uint16) ([]byte, error) {
			return answerTo(new(dns.Msg).SetQuestion(name, recordType), zone).Pack()
		}
		defer func() { systemQuery = nil }()
		check(t)
	})
}

func TestLookupFailures(t *testing.T) {
	defer func() { systemQuery = nil }()
	broken := errors.New("no network")
	systemQuery = func(context.Context, string, uint16) ([]byte, error) { return nil, broken }
	if _, err := LookupMX(t.Context(), "example.com"); err != broken {
		t.Error(err)
	}
	systemQuery = func(context.Context, string, uint16) ([]byte, error) { return []byte("garbage"), nil }
	if _, err := LookupSRV(t.Context(), "example.com"); err == nil {
		t.Error("garbage accepted")
	}
	// A resolver that does not come back does not hold the caller.
	started, stop := make(chan struct{}, 1), make(chan struct{})
	defer close(stop)
	systemQuery = func(context.Context, string, uint16) ([]byte, error) {
		started <- struct{}{}
		<-stop
		return nil, broken
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := LookupTXT(ctx, "example.com"); err != context.DeadlineExceeded {
		t.Error(err)
	}
	// The lookup is past reading systemQuery, which is put back now.
	<-started
}

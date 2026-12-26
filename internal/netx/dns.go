package netx

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/miekg/dns"
)

// systemQuery asks the system's resolver for the records of a type and
// returns its answer, a DNS message. It is set where package net cannot read
// the system's configuration (Android has no /etc/resolv.conf) and nil
// elsewhere: package net then does the lookup.
var systemQuery func(ctx context.Context, name string, recordType uint16) ([]byte, error)

// LookupMX finds the mail exchangers of a domain, the most preferred first
// and those alike by name; host names are in lower case without the final
// dot. The caller sets the time limit through ctx.
func LookupMX(ctx context.Context, domain string) ([]*net.MX, error) {
	found, err := records(ctx, domain, dns.TypeMX, net.DefaultResolver.LookupMX, func(r *dns.MX) *net.MX {
		return &net.MX{Host: r.Mx, Pref: r.Preference}
	})
	for _, mx := range found {
		mx.Host = hostName(mx.Host)
	}
	found = slices.DeleteFunc(found, func(mx *net.MX) bool { return mx.Host == "" })
	slices.SortFunc(found, func(a, b *net.MX) int { return cmp.Or(cmp.Compare(a.Pref, b.Pref), cmp.Compare(a.Host, b.Host)) })
	return found, err
}

// LookupSRV finds the servers of a service by its whole name
// (_caldavs._tcp.example.com), the most preferred first; host names are in
// lower case without the final dot. Records that say the service is not
// there (target "." or port 0) are left out.
func LookupSRV(ctx context.Context, name string) ([]*net.SRV, error) {
	ask := func(ctx context.Context, name string) ([]*net.SRV, error) {
		_, found, err := net.DefaultResolver.LookupSRV(ctx, "", "", name)
		return found, err
	}
	found, err := records(ctx, name, dns.TypeSRV, ask, func(r *dns.SRV) *net.SRV {
		return &net.SRV{Target: r.Target, Port: r.Port, Priority: r.Priority, Weight: r.Weight}
	})
	for _, srv := range found {
		srv.Target = hostName(srv.Target)
	}
	found = slices.DeleteFunc(found, func(srv *net.SRV) bool { return srv.Target == "" || srv.Port == 0 })
	slices.SortFunc(found, func(a, b *net.SRV) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.Target, b.Target), cmp.Compare(a.Port, b.Port))
	})
	return found, err
}

// LookupTXT finds the texts of a name, the strings of each record joined.
func LookupTXT(ctx context.Context, name string) ([]string, error) {
	return records(ctx, name, dns.TypeTXT, net.DefaultResolver.LookupTXT, func(r *dns.TXT) string { return strings.Join(r.Txt, "") })
}

// records does one lookup, through systemQuery or else package net. An error
// about some of the records is dropped when others are usable.
func records[T any, R dns.RR](
	ctx context.Context, name string, recordType uint16,
	ask func(ctx context.Context, name string) ([]T, error), convert func(R) T,
) ([]T, error) {
	type result struct {
		found []T
		err   error
	}
	name = rooted(name)
	done := make(chan result, 1)
	// Apart, since on Windows package net does not stop when ctx ends.
	go func() {
		var r result
		if systemQuery == nil {
			r.found, r.err = ask(ctx, name)
		} else {
			r.err = eachRecord(ctx, name, recordType, func(rr dns.RR) {
				if record, ok := rr.(R); ok {
					r.found = append(r.found, convert(record))
				}
			})
		}
		done <- r
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-done:
		if len(r.found) > 0 {
			r.err = nil
		}
		return r.found, r.err
	}
}

// rooted is the name in ASCII with a final dot, so no search domain is
// tried.
func rooted(name string) string {
	name = strings.TrimSuffix(strings.TrimSpace(name), ".")
	if !ascii(name) {
		if a, err := hostNames.ToASCII(name); err == nil {
			name = a
		}
	}
	return name + "."
}

func hostName(name string) string { return strings.ToLower(strings.TrimSuffix(name, ".")) }

// eachRecord goes through the answer to a systemQuery.
func eachRecord(ctx context.Context, name string, recordType uint16, each func(dns.RR)) error {
	raw, err := systemQuery(ctx, name, recordType)
	if err != nil {
		return err
	}
	var answer dns.Msg
	if err := answer.Unpack(raw); err != nil {
		return fmt.Errorf("DNS answer for %s: %w", name, err)
	}
	if answer.Rcode != dns.RcodeSuccess {
		return fmt.Errorf("DNS answer for %s: %s", name, dns.RcodeToString[answer.Rcode])
	}
	for _, r := range answer.Answer {
		each(r)
	}
	return nil
}

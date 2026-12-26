// Package netx is LowMail's way onto the network: TCP and TLS connections
// to mail servers, HTTP clients that share the same certificate rules, the
// guard that keeps requests chosen by messages away from private networks,
// and DNS lookups.
package netx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// ConnectTimeout is how long reaching a mail server may take; its TLS
// handshake gets as long again.
const ConnectTimeout = 20 * time.Second

// attemptDelay is how long an address may keep the next one waiting.
const attemptDelay = 250 * time.Millisecond

// ConnectTCP connects to the first address of host that answers. Addresses
// are tried in parallel, each started 250 ms after the previous one or as
// soon as one fails (a simple form of Happy Eyeballs, RFC 8305), so a broken
// IPv6 route does not delay IPv4.
func ConnectTCP(ctx context.Context, host string, port uint16) (net.Conn, error) {
	attempt, cancel := context.WithTimeout(ctx, ConnectTimeout)
	defer cancel()
	conn, err := connectHost(attempt, host, port)
	switch {
	case err == nil:
		return conn, nil
	case errors.Is(ctx.Err(), context.Canceled):
		return nil, apperr.From(ctx.Err())
	case attempt.Err() != nil:
		return nil, apperr.New(apperr.Network, fmt.Sprintf("%s:%d did not answer in time.", host, port))
	}
	return nil, err
}

func connectHost(ctx context.Context, host string, port uint16) (net.Conn, error) {
	addrs, err := lookup(ctx, host)
	if err != nil {
		return nil, apperr.New(apperr.Network, fmt.Sprintf("The server name %s was not found.", host)).WithDetail(err.Error())
	}
	conn, err := race(ctx, interleave(addrs, port), dialMail)
	if err != nil {
		return nil, apperr.New(apperr.Network, fmt.Sprintf("Could not connect to %s:%d.", host, port)).WithDetail(err.Error())
	}
	return conn, nil
}

// lookup finds the addresses of a host name or IP literal: at least one, or
// an error.
func lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%s has no address", host)
	}
	for i, addr := range addrs {
		addrs[i] = addr.Unmap()
	}
	return addrs, nil
}

// interleave orders addresses by alternate families: v6, v4, v6, v4...
func interleave(addrs []netip.Addr, port uint16) []netip.AddrPort {
	var v6, v4 []netip.Addr
	for _, addr := range addrs {
		if addr.Is4() {
			v4 = append(v4, addr)
		} else {
			v6 = append(v6, addr)
		}
	}
	out := make([]netip.AddrPort, 0, len(addrs))
	for i := range max(len(v6), len(v4)) {
		if i < len(v6) {
			out = append(out, netip.AddrPortFrom(v6[i], port))
		}
		if i < len(v4) {
			out = append(out, netip.AddrPortFrom(v4[i], port))
		}
	}
	return out
}

// dialMail connects to one address, without keep-alive probes: a mail
// connection may idle for half an hour and must not wake a phone's radio
// every few seconds.
func dialMail(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	d := net.Dialer{KeepAlive: -1}
	return d.DialContext(ctx, "tcp", addr.String())
}

type dialFunc func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)

// race returns the first connection made to one of addrs (at least one).
func race(ctx context.Context, addrs []netip.AddrPort, dial dialFunc) (net.Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		conn net.Conn
		err  error
	}
	results := make(chan result, len(addrs))
	next, pending := 0, 0
	start := func() {
		addr := addrs[next]
		next++
		pending++
		go func() {
			conn, err := dial(ctx, addr)
			results <- result{conn, err}
		}()
	}
	start()
	delay := time.NewTicker(attemptDelay)
	defer delay.Stop()
	for {
		select {
		case <-delay.C:
			if next < len(addrs) {
				start()
			}
		case r := <-results:
			pending--
			if r.err == nil {
				cancel()
				// One that connected in the same moment is not needed.
				for ; pending > 0; pending-- {
					if late := <-results; late.err == nil {
						late.conn.Close()
					}
				}
				return r.conn, nil
			}
			if next < len(addrs) {
				start()
				delay.Reset(attemptDelay)
			} else if pending == 0 {
				return nil, r.err
			}
		}
	}
}

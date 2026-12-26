package netx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"
)

// UserAgent is what LowMail calls itself in HTTP requests, IMAP and mail. Each
// program puts its version there before the first request.
var UserAgent = "LowMail/0"

// HTTPOptions describes the HTTP client of one kind of server.
type HTTPOptions struct {
	// Timeout of a whole request, the body of the answer included; 0 for
	// none.
	Timeout time.Duration
	// ConnectTimeout covers the name lookup, TCP and TLS; 0 for none.
	ConnectTimeout time.Duration
	// UserAgent to send; empty sends none.
	UserAgent string
	// AllowPrivate lets the client connect to private, loopback and
	// link-local addresses.
	AllowPrivate       bool
	AcceptInvalidCerts bool
	// CheckRedirect decides about each redirect like http.Client's; nil
	// follows none and hands the 3xx answer back.
	CheckRedirect func(req *http.Request, via []*http.Request) error
}

// NewHTTPClient makes a client with LowMail's rules: HTTP/1.1 over TLS 1.2
// or later with LowMail's roots, no proxy, no cookies, no Referer, no
// compression. Unless AllowPrivate, it only connects to public addresses:
// the ones it checks are the ones it dials, for every request and redirect,
// so DNS answers that change between checks cannot lead it to a private one.
// Such a request fails with an error that wraps PrivateAddress. A client
// that is not kept should be closed with CloseIdleConnections.
func NewHTTPClient(o HTTPOptions) *http.Client {
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	check := o.CheckRedirect
	if check == nil {
		check = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return &http.Client{
		Timeout: o.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			req.Header.Del("Referer")
			return check(req, via)
		},
		Transport: transport{userAgent: o.UserAgent, Transport: &http.Transport{
			DialContext:            func(ctx context.Context, _, addr string) (net.Conn, error) { return o.dial(ctx, addr, false) },
			DialTLSContext:         func(ctx context.Context, _, addr string) (net.Conn, error) { return o.dial(ctx, addr, true) },
			Protocols:              &protocols,
			DisableCompression:     true,
			IdleConnTimeout:        90 * time.Second,
			MaxResponseHeaderBytes: 256 << 10,
		}},
	}
}

// transport adds the headers every request has.
type transport struct {
	*http.Transport
	userAgent string
}

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if req.Header.Get("User-Agent") == "" {
		// An empty value keeps net/http from sending its own.
		req.Header["User-Agent"] = []string{t.userAgent}
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "*/*")
	}
	return t.Transport.RoundTrip(req)
}

// connectError is a request that failed before it was sent: name lookup,
// connection or TLS.
type connectError struct{ err error }

func (e *connectError) Error() string { return e.err.Error() }
func (e *connectError) Unwrap() error { return e.err }

// lookupError is a host name without an address.
type lookupError struct {
	host string
	err  error
}

func (e *lookupError) Error() string { return e.err.Error() }
func (e *lookupError) Unwrap() error { return e.err }

func (o HTTPOptions) dial(ctx context.Context, addr string, secure bool) (net.Conn, error) {
	if o.ConnectTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.ConnectTimeout)
		defer cancel()
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, &connectError{err}
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return nil, &connectError{fmt.Errorf("invalid port %s", portText)}
	}
	ips, err := allowedAddresses(ctx, host, o.AllowPrivate)
	if err != nil {
		return nil, &connectError{err}
	}
	conn, err := race(ctx, interleave(ips, uint16(port)), dialHTTP)
	if err != nil {
		return nil, &connectError{err}
	}
	if !secure {
		return conn, nil
	}
	tlsConn, err := handshake(ctx, conn, host, TLSConfig(o.AcceptInvalidCerts))
	if err != nil {
		return nil, &connectError{err}
	}
	return tlsConn, nil
}

func dialHTTP(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr.String())
}

// allowedAddresses are the host's addresses a request may connect to.
func allowedAddresses(ctx context.Context, host string, allowPrivate bool) ([]netip.Addr, error) {
	found, err := lookup(ctx, host)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("looking up %s took too long: %w", host, context.DeadlineExceeded)
		}
		return nil, &lookupError{host, err}
	}
	if allowPrivate {
		return found, nil
	}
	allowed := found[:0]
	for _, ip := range found {
		if IsPublicIP(ip) {
			allowed = append(allowed, ip)
		}
	}
	if len(allowed) == 0 {
		return nil, PrivateAddress
	}
	return allowed, nil
}

// IsTimeout reports that a request took longer than it may.
func IsTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	netErr, ok := errors.AsType[net.Error](err)
	return ok && netErr.Timeout()
}

// HTTPStatus is a status for the detail of an error: "HTTP 404 Not Found".
func HTTPStatus(code int) string {
	text := http.StatusText(code)
	switch code {
	case http.StatusRequestEntityTooLarge:
		text = "Payload Too Large"
	case http.StatusRequestURITooLong:
		text = "URI Too Long"
	case http.StatusRequestedRangeNotSatisfiable:
		text = "Range Not Satisfiable"
	}
	if text == "" {
		text = "<unknown status code>"
	}
	return fmt.Sprintf("HTTP %d %s", code, text)
}

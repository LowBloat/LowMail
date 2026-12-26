package dav

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/oauth"
)

const (
	// requestTimeout is for one request, its answer read whole.
	requestTimeout = 60 * time.Second
	// maxBody is the largest answer read (the cards of a big address book
	// come in batches).
	maxBody = 32 << 20
	// maxRedirects are followed while looking for the server (.well-known).
	maxRedirects = 5
)

var (
	errAddress   = apperr.NewInvalid("Enter the calendar and contacts server's address, like https://mail.example.com/dav/.")
	errNotPublic = apperr.NewInvalid("This server only reaches calendar and contacts servers at public addresses.")
	errPassword  = apperr.NewInvalid("The calendar and contacts server did not accept your user name and password.")
	errToken     = apperr.NewInvalid("The calendar and contacts server did not accept your sign-in.")
)

// checkURL refuses a server address that is not https (or http where private
// addresses are allowed), has credentials in it, or is a private IP address
// where those are not allowed. Host names are checked when connecting.
func checkURL(u *url.URL, allowPrivate bool) error {
	host := u.Hostname()
	switch {
	case u.Scheme == "http" && !allowPrivate:
		return apperr.NewInvalid("The calendar and contacts server's address must start with https://.")
	case u.Scheme != "http" && u.Scheme != "https":
		return errAddress
	case u.User != nil:
		return apperr.NewInvalid("Put no user name or password in the server's address.")
	case host == "":
		return errAddress
	}
	if ip, err := netip.ParseAddr(host); err == nil && !allowPrivate && !netx.IsPublicIP(ip) {
		return errNotPublic
	}
	return nil
}

// ParseURL reads a server address typed in the settings (a missing scheme
// means https), without its query.
func ParseURL(text string, allowPrivate bool) (*url.URL, error) {
	text = strings.TrimSpace(text)
	if !strings.Contains(text, "://") {
		text = "https://" + text
	}
	u, err := netx.ParseURL(text)
	if err != nil {
		return nil, errAddress
	}
	if err := checkURL(u, allowPrivate); err != nil {
		return nil, err
	}
	u.Fragment, u.RawFragment = "", ""
	u.RawQuery, u.ForceQuery = "", false
	return u, nil
}

// sameSite reports an address on the site of base: the same host, or (for
// names) the same registrable domain, and never from https down to http.
func sameSite(u, base *url.URL) bool {
	if base.Scheme == "https" && u.Scheme != "https" {
		return false
	}
	a, b := netx.LowerASCII(u.Hostname()), netx.LowerASCII(base.Hostname())
	if a == b {
		return true
	}
	return !isIP(a) && !isIP(b) && address.RegistrableDomain(a) == address.RegistrableDomain(b)
}

func isIP(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil
}

// normalizePath decodes %XX where that does not change the meaning (letters,
// digits and the signs that are safe in a path), so two spellings of one
// address compare equal.
func normalizePath(path string) string {
	var out strings.Builder
	for i := 0; i < len(path); i++ {
		if path[i] != '%' || i+2 >= len(path) {
			out.WriteByte(path[i])
			continue
		}
		escape := path[i : i+3]
		i += 2
		v, err := strconv.ParseUint(escape[1:], 16, 8)
		c := byte(v)
		if err == nil && (c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' || strings.IndexByte("-._~!$&'()*+,;=:@", c) >= 0) {
			out.WriteByte(c)
		} else {
			out.WriteString(strings.ToUpper(escape))
		}
	}
	return out.String()
}

// Options say which server a Client talks to, and as whom.
type Options struct {
	// Base is the server's address, from ParseURL or Candidates: requests
	// stay on its site.
	Base *url.URL
	User string
	// Credentials go to Base from the first request on: a password with User
	// (Basic), an access token alone (Bearer). A token opens the whole
	// mailbox, so give one only for a server that the user or the admin
	// named: what Candidates finds may be anybody's web server.
	Credentials oauth.Credentials
	// AllowPrivate lets the server have a private or loopback address and
	// speak plain http.
	AllowPrivate       bool
	AcceptInvalidCerts bool
}

// Client is the connection to one server with the account's credentials. Its
// methods may be called from any goroutine.
type Client struct {
	http        *http.Client
	base        *url.URL
	user        string
	credentials oauth.Credentials

	allowPrivate bool
}

// NewClient checks the address; nothing is sent yet.
func NewClient(o Options) (*Client, error) {
	if err := checkURL(o.Base, o.AllowPrivate); err != nil {
		return nil, err
	}
	return &Client{
		http: netx.NewHTTPClient(netx.HTTPOptions{
			ConnectTimeout:     netx.ConnectTimeout,
			UserAgent:          netx.UserAgent,
			AllowPrivate:       o.AllowPrivate,
			AcceptInvalidCerts: o.AcceptInvalidCerts,
		}),
		base: o.Base, user: o.User, credentials: o.Credentials, allowPrivate: o.AllowPrivate,
	}, nil
}

// String leaves the credentials out.
func (c *Client) String() string { return fmt.Sprintf("Client{%s %q}", c.base, c.user) }

func (c *Client) GoString() string { return c.String() }

// Close drops the open connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// Base is the server's address.
func (c *Client) Base() *url.URL { return c.base }

// Resolve reads an address that the server named (an href) in an answer from
// this address, or that the store has. It must be on the server's site.
func (c *Client) Resolve(from *url.URL, href string) (*url.URL, error) {
	u, err := netx.JoinURL(from, strings.TrimSpace(href))
	if err != nil {
		return nil, apperr.NewServer("The calendar and contacts server named an invalid address.")
	}
	u.Fragment, u.RawFragment = "", ""
	u.RawPath = normalizePath(u.EscapedPath())
	u.Path, _ = url.PathUnescape(u.RawPath)
	if err := c.allowed(u); err != nil {
		return nil, err
	}
	return u, nil
}

// allowed checks an address before the credentials go there. The site comes
// first: an address elsewhere is the server's mistake (a Server error, for
// which the search goes on), whatever else is wrong with it.
func (c *Client) allowed(u *url.URL) error {
	if !sameSite(u, c.base) {
		return apperr.NewServer("The calendar and contacts server pointed to another site; LowMail does not send your password there.").
			WithDetail(fmt.Sprintf("%s is not on the site of %s", u.Hostname(), c.base.Hostname()))
	}
	return checkURL(u, c.allowPrivate)
}

// Reply is an answer other than 401.
type Reply struct {
	Status int
	// ETag is "" when there is none.
	ETag string
	Body string
	// URL is where the request finally went (after redirects).
	URL *url.URL

	location string
}

// OK reports a 2xx status.
func (r *Reply) OK() bool { return r.Status/100 == 2 }

// StatusError is the error for an unexpected status; what was asked for goes
// into its detail ("the event").
func (r *Reply) StatusError(what string) error {
	kind, message := apperr.Network, "The calendar and contacts server is unavailable. Try again later."
	switch r.Status {
	case http.StatusForbidden:
		kind, message = apperr.Invalid, "The calendar and contacts server does not allow this."
	case http.StatusNotFound, http.StatusGone:
		kind, message = apperr.NotFound, "The calendar or address book was not found on the server."
	case http.StatusPreconditionFailed:
		kind, message = apperr.Invalid, "It changed on the server in the meantime. Sync and try again."
	case http.StatusRequestEntityTooLarge:
		kind, message = apperr.TooLarge, "The calendar and contacts server refused it as too large."
	default:
		if r.Status/100 == 4 {
			kind, message = apperr.Server, "The calendar and contacts server refused the request."
		}
	}
	return apperr.New(kind, message).WithDetail(fmt.Sprintf("HTTP %d for %s at %s", r.Status, what, r.URL.EscapedPath()))
}

// send does one request; no redirects are followed. An empty body is none.
func (c *Client) send(ctx context.Context, method string, to *url.URL, header http.Header, body string) (*Reply, error) {
	if err := c.allowed(to); err != nil {
		return nil, err
	}
	reply, err := oauth.SignIn(ctx, c.credentials, func(ctx context.Context, secret oauth.Secret) (*Reply, error) {
		reply, err := c.attempt(ctx, secret, method, to, header, body)
		switch {
		case err != nil:
			return nil, err
		case reply.Status != http.StatusUnauthorized:
			return reply, nil
		case secret.Bearer:
			return nil, errToken.WithCode(oauth.CodeRejected)
		}
		return nil, errPassword
	})
	if err != nil && apperr.From(err).Code == oauth.CodeRejected {
		// That code is about the mail server in the interface.
		err = errToken
	}
	return reply, err
}

func (c *Client) attempt(ctx context.Context, secret oauth.Secret, method string, to *url.URL, header http.Header, body string) (*Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, to.String(), strings.NewReader(body))
	if err != nil {
		return nil, httpError(err)
	}
	for name, values := range header {
		req.Header[name] = values
	}
	if body != "" {
		req.Header.Set("Content-Type", contentType(body))
	}
	if secret.Bearer {
		req.Header.Set("Authorization", "Bearer "+secret.Value)
	} else {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.user+":"+secret.Value)))
	}
	// Not Client.Do, which fails on a Location that net/url cannot read, even
	// when it follows none.
	resp, err := c.http.Transport.RoundTrip(req)
	if err != nil {
		return nil, httpError(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, httpError(err)
	}
	if len(data) > maxBody {
		return nil, apperr.New(apperr.TooLarge, "The calendar and contacts server sent too much at once.")
	}
	return &Reply{
		Status:   resp.StatusCode,
		ETag:     plain(resp.Header.Get("ETag")),
		Body:     strings.ToValidUTF8(string(data), "\uFFFD"),
		URL:      to,
		location: plain(resp.Header.Get("Location")),
	}, nil
}

func contentType(body string) string {
	switch {
	case strings.HasPrefix(body, "BEGIN:VCARD"):
		return "text/vcard; charset=utf-8"
	case strings.HasPrefix(body, "BEGIN:VCALENDAR"):
		return "text/calendar; charset=utf-8"
	}
	return "application/xml; charset=utf-8"
}

// plain is a header value if it is only visible ASCII, else "".
func plain(value string) string {
	if strings.ContainsFunc(value, func(r rune) bool { return (r < ' ' || r > '~') && r != '\t' }) {
		return ""
	}
	return value
}

// sendFollowing is send for looking for the server: it follows redirects on
// the same site, with the same method and body again.
func (c *Client) sendFollowing(ctx context.Context, method string, to *url.URL, header http.Header, body string) (*Reply, error) {
	for range maxRedirects + 1 {
		reply, err := c.send(ctx, method, to, header, body)
		if err != nil {
			return nil, err
		}
		switch reply.Status {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			if reply.location == "" {
				return reply, nil
			}
		default:
			return reply, nil
		}
		if to, err = c.Resolve(to, reply.location); err != nil {
			return nil, err
		}
	}
	return nil, apperr.NewServer("The calendar and contacts server redirected too many times.")
}

func httpError(err error) error {
	kind, message := apperr.Network, "Could not reach the calendar and contacts server."
	switch {
	case errors.Is(err, netx.PrivateAddress):
		return errNotPublic.WithDetail(err.Error())
	case netx.IsCertificateError(err):
		kind, message = apperr.TLS, "The calendar and contacts server's certificate is not trusted."
	case netx.IsTimeout(err):
		message = "The calendar and contacts server did not answer in time."
	}
	return apperr.New(kind, message).WithDetail(err.Error())
}

func depth(d string) http.Header { return http.Header{"Depth": {d}} }

// Put writes an object: over the version etag, or, with create, only as a new
// one. Without either it replaces whatever is there.
func (c *Client) Put(ctx context.Context, to *url.URL, body string, etag *string, create bool) (*Reply, error) {
	header := http.Header{}
	if create {
		header.Set("If-None-Match", "*")
	} else if etag != nil {
		header.Set("If-Match", *etag)
	}
	return c.send(ctx, http.MethodPut, to, header, body)
}

// Delete removes an object, only if it still is the version etag when that is
// known.
func (c *Client) Delete(ctx context.Context, to *url.URL, etag *string) (*Reply, error) {
	header := http.Header{}
	if etag != nil {
		header.Set("If-Match", *etag)
	}
	return c.send(ctx, http.MethodDelete, to, header, "")
}

// WrittenETag is the ETag of what a Put left on the server: the one in its
// answer (when strong), else the server is asked; nil when it cannot be told.
func (c *Client) WrittenETag(ctx context.Context, to *url.URL, reply *Reply) *string {
	if reply.ETag != "" && !strings.HasPrefix(reply.ETag, "W/") {
		return &reply.ETag
	}
	r, err := c.send(ctx, "PROPFIND", to, depth("0"), propfind("d:getetag"))
	if err != nil || r.Status != http.StatusMultiStatus {
		return nil
	}
	answer, err := parseMultistatus(r.Body)
	if err != nil || len(answer.responses) == 0 {
		return nil
	}
	return model.Text(answer.responses[0].etag())
}

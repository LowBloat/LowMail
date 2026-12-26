package netx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

const (
	// requestTimeout is for everything about a guarded request: name
	// lookups, redirects and the answer.
	requestTimeout        = 15 * time.Second
	requestConnectTimeout = 8 * time.Second
	maxRedirects          = 3
)

// OneClick is the value of List-Unsubscribe-Post and the body of the POST
// (RFC 8058).
const OneClick = "List-Unsubscribe=One-Click"

// do sends one request under the guard and gives the answer to read; ctx
// already has the time limit. Redirects are checked again, by their address
// here and by where they really connect in the client.
func (g Guard) do(ctx context.Context, method, address, body string, read func(*http.Response) error) error {
	u, err := ParseURL(address)
	if err != nil {
		return NotHTTPS
	}
	client := NewHTTPClient(HTTPOptions{
		ConnectTimeout:     requestConnectTimeout,
		UserAgent:          UserAgent,
		AllowPrivate:       g.AllowPrivate,
		AcceptInvalidCerts: g.AcceptInvalidCerts,
	})
	defer client.CloseIdleConnections()
	for redirects := 0; ; redirects++ {
		if redirects > maxRedirects {
			return TooManyRedirects
		}
		if err := g.CheckURL(u); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), strings.NewReader(body))
		if err != nil {
			return err
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		// Not client.Do: it fails on a Location that net/url cannot read (one
		// with a lone "%") and sends some others wrong (a space in a query).
		resp, err := client.Transport.RoundTrip(req)
		if err != nil {
			return err
		}
		next, again := redirectOf(resp, u)
		if !again {
			defer resp.Body.Close()
			return read(resp)
		}
		resp.Body.Close()
		if resp.StatusCode < http.StatusTemporaryRedirect {
			method, body = http.MethodGet, ""
		}
		u = next
	}
}

// redirectOf is where an answer from an address sends the request to; false
// when it does not.
func redirectOf(resp *http.Response, from *url.URL) (*url.URL, bool) {
	location := resp.Header.Get("Location")
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		if location != "" {
			to, err := JoinURL(from, location)
			return to, err == nil
		}
	}
	return nil, false
}

// PostOneClick sends the one-click unsubscribe POST (RFC 8058) and checks
// the answer, all of it (the name lookups included) within 15 seconds. It
// carries no cookies or credentials, goes through no proxy, follows at most
// three redirects and only reaches addresses the guard allows, so a message
// cannot turn the web server into a door to its own network.
func PostOneClick(ctx context.Context, address string, guard Guard) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	err := guard.do(ctx, http.MethodPost, address, OneClick, func(resp *http.Response) error {
		if resp.StatusCode/100 != 2 {
			return apperr.NewServer("The sender did not accept the unsubscribe request.").WithDetail(HTTPStatus(resp.StatusCode))
		}
		return nil
	})
	if err == nil {
		return nil
	}
	if answered, ok := errors.AsType[*apperr.Error](err); ok {
		return answered
	}
	if r, ok := refusalOf(err); ok {
		if r == TooManyRedirects {
			return apperr.NewServer("The sender's page redirected too many times.").WithDetail(r.Error())
		}
		return apperr.NewInvalid("LowMail only sends unsubscribe requests to public HTTPS addresses.").WithDetail(r.Error())
	}
	message, detail := "The unsubscribe request failed.", err.Error()
	if ctx.Err() == context.DeadlineExceeded {
		message, detail = "The sender's server did not answer in time.", tooSlow
	} else if noName, ok := errors.AsType[*lookupError](err); ok && strings.EqualFold(noName.host, hostOf(address)) {
		message = fmt.Sprintf("The server name %s could not be looked up.", noName.host)
	} else if IsTimeout(err) {
		message = "The sender's server did not answer in time."
	} else if _, ok := errors.AsType[*connectError](err); ok {
		message = "Could not reach the sender's server."
	}
	return apperr.New(apperr.Network, message).WithDetail(detail)
}

var tooSlow = fmt.Sprintf("no answer within %d s", int(requestTimeout.Seconds()))

func hostOf(address string) string {
	u, err := ParseURL(address)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// GetPublic is a GET under the same guard (OpenPGP Web Key Directory
// lookups): at most limit bytes, everything within 15 seconds. found is
// false for 404 and 410.
func GetPublic(ctx context.Context, address string, guard Guard, limit int) (body []byte, found bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	err = guard.do(ctx, http.MethodGet, address, "", func(resp *http.Response) error {
		switch {
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			return nil
		case resp.StatusCode/100 != 2:
			return apperr.NewServer("The key directory refused the request.").WithDetail(HTTPStatus(resp.StatusCode))
		}
		found = true
		var err error
		if body, err = io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1)); err != nil {
			return err
		}
		if len(body) > limit {
			return apperr.New(apperr.TooLarge, "The key directory sent too much data.")
		}
		return nil
	})
	if err == nil {
		return body, found, nil
	}
	if answered, ok := errors.AsType[*apperr.Error](err); ok {
		return nil, false, answered
	}
	if r, ok := refusalOf(err); ok {
		return nil, false, apperr.NewInvalid("Keys are only looked up at public HTTPS addresses.").WithDetail(r.Error())
	}
	detail := err.Error()
	if ctx.Err() == context.DeadlineExceeded {
		detail = tooSlow
	}
	return nil, false, apperr.New(apperr.Network, "The key directory could not be reached.").WithDetail(detail)
}

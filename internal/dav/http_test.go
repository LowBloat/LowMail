package dav

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/oauth"
)

func TestServerAddresses(t *testing.T) {
	for _, c := range []struct {
		text         string
		allowPrivate bool
		// want is an address or, with a space in it, an error.
		want string
	}{
		{"https://dav.example.com/", false, "https://dav.example.com/"},
		{" mail.example.com/dav ", false, "https://mail.example.com/dav"},
		{"MAIL.example.com:443/dav?x=1#y", false, "https://mail.example.com/dav"},
		{"http://dav.example.com/", false, "must start with https://"},
		{"http://127.0.0.1:5232", true, "http://127.0.0.1:5232/"},
		{"https://10.0.0.5/", false, "only reaches calendar and contacts servers at public addresses"},
		{"https://[::1]/", false, "only reaches calendar and contacts servers at public addresses"},
		{"https://2130706433/", false, "only reaches calendar and contacts servers at public addresses"},
		{"https://user:pw@dav.example.com/", false, "Put no user name"},
		{"ftp://dav.example.com/", true, "Enter the calendar"},
		{"", true, "Enter the calendar"},
		{"https://", true, "Enter the calendar"},
	} {
		u, err := ParseURL(c.text, c.allowPrivate)
		if strings.Contains(c.want, " ") {
			wantError(t, err, apperr.Invalid, c.want)
		} else if err != nil || u.String() != c.want {
			t.Errorf("%q: %v, %v", c.text, u, err)
		}
	}
	if _, err := NewClient(Options{Base: mustURL(t, "http://127.0.0.1/")}); err == nil {
		t.Error("a client for an address that is not allowed")
	}
}

func TestRequestsStayOnTheSite(t *testing.T) {
	base := mustURL(t, "https://mail.example.com/dav/")
	for address, want := range map[string]bool{
		"https://mail.example.com/other": true,
		"https://dav.example.com/x":      true,
		"https://evil.example.org/x":     false,
		"http://mail.example.com/x":      false, // no downgrade
	} {
		if sameSite(mustURL(t, address), base) != want {
			t.Errorf("%s: not %v", address, want)
		}
	}
	if sameSite(mustURL(t, "http://127.0.0.2/"), mustURL(t, "http://127.0.0.1/")) {
		t.Error("another IP address")
	}
	c, err := NewClient(Options{Base: base, User: "me", Credentials: oauth.WithPassword(password)})
	if err != nil {
		t.Fatal(err)
	}
	for href, want := range map[string]string{
		"/dav/principals/a%40b/":            "https://mail.example.com/dav/principals/a@b/",
		"x.ics#here":                        "https://mail.example.com/dav/x.ics",
		" https://dav.example.com/a%2fb%7e": "https://dav.example.com/a%2Fb~",
		"https://evil.example.org/dav/":     "",
		"//evil.example.org/dav/":           "",
		`\\evil.example.org\dav`:            "",
		"http://mail.example.com/dav/":      "",
		"https://u:p@mail.example.com/":     "",
		"mailto:x@example.com":              "",
	} {
		u, err := c.Resolve(base, href)
		if want == "" {
			if err == nil || u != nil {
				t.Errorf("%q: went to %v", href, u)
			}
		} else if err != nil || u.String() != want {
			t.Errorf("%q: %v, %v", href, u, err)
		}
	}
	_, err = c.Resolve(base, "https://evil.example.org/dav/")
	wantError(t, err, apperr.Server, "evil.example.org is not on the site of mail.example.com")
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if text := fmt.Sprintf(format, c); strings.Contains(text, password) {
			t.Errorf("%s shows the password", format)
		}
	}
}

func TestPathsCompareAfterDecodingSafeSigns(t *testing.T) {
	for path, want := range map[string]string{
		"/dav/a%40b.com/c%2fd%7e": "/dav/a@b.com/c%2Fd~",
		"/plain/%":                "/plain/%",
		"/%zz%4":                  "/%ZZ%4",
	} {
		if got := normalizePath(path); got != want {
			t.Errorf("%s: %s", path, got)
		}
	}
}

func TestPasswords(t *testing.T) {
	s := newServer(t)
	c := newClient(t, s.URL, oauth.WithPassword("wrong"))
	_, err := c.Find(t.Context())
	wantError(t, err, apperr.Invalid, "did not accept your user name and password")
	if n := s.count("PROPFIND"); n != 1 {
		t.Fatalf("a refused password was sent %d times", n)
	}
	if code := apperr.From(err).Code; code != "" {
		t.Fatalf("code %s", code)
	}
}

func TestTokens(t *testing.T) {
	var refreshes atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"token-%d","token_type":"Bearer","expires_in":3600}`, refreshes.Add(1))
	}))
	defer provider.Close()
	source := oauth.NewTokenSource(oauth.Provider{Kind: oauth.Generic, ClientID: "id", AuthURL: provider.URL, TokenURL: provider.URL}, "refresh",
		&oauth.Grant{AccessToken: "old", ExpiresIn: time.Hour}, nil)
	s := newServer(t)
	s.authorization = "Bearer token-1"
	c := newClient(t, s.URL, oauth.WithTokens(source))

	// The old token is refused: one new one, and it is kept.
	for range 2 {
		if _, err := c.Find(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := refreshes.Load(); n != 1 {
		t.Fatalf("%d refreshes", n)
	}
	// A server that takes none is asked twice, not for ever.
	s.set(func() { s.authorization = "none" })
	before := s.count("PROPFIND")
	_, err := c.Find(t.Context())
	wantError(t, err, apperr.Invalid, "did not accept your sign-in")
	if code := apperr.From(err).Code; code != "" {
		t.Fatalf("code %s", code)
	}
	if n := s.count("PROPFIND") - before; n != 2 {
		t.Fatalf("%d requests", n)
	}
}

func TestWrites(t *testing.T) {
	s := newServer(t)
	c := newClient(t, s.URL, oauth.WithPassword(password))
	to := mustURL(t, s.URL+calendarPath+"x.ics")
	put := func(body string, etag *string, create bool) *Reply {
		t.Helper()
		reply, err := c.Put(t.Context(), to, body, etag, create)
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	first := put("BEGIN:VCALENDAR 1", nil, true)
	if !first.OK() || first.ETag != `"1"` {
		t.Fatalf("%+v", first)
	}
	refused := put("BEGIN:VCALENDAR 2", nil, true)
	if refused.OK() {
		t.Fatal("written over an object that exists")
	}
	wantError(t, refused.StatusError("the event"), apperr.Invalid, "HTTP 412 for the event at "+calendarPath+"x.ics")
	if put("BEGIN:VCALENDAR 3", model.Ptr(`"7"`), false).OK() {
		t.Fatal("written over another version")
	}
	second := put("BEGIN:VCALENDAR 4", &first.ETag, false)
	if etag := c.WrittenETag(t.Context(), to, second); model.Str(etag) != `"2"` {
		t.Fatalf("ETag %v", model.Str(etag))
	}
	// Without an ETag in the answer, or with a weak one, the server is asked.
	for _, etag := range []string{"", `W/"2"`} {
		if got := c.WrittenETag(t.Context(), to, &Reply{ETag: etag}); model.Str(got) != `"2"` {
			t.Fatalf("ETag %v", model.Str(got))
		}
	}
	if reply, err := c.Delete(t.Context(), to, &first.ETag); err != nil || reply.OK() {
		t.Fatalf("deleted another version: %v", err)
	}
	if reply, err := c.Delete(t.Context(), to, nil); err != nil || !reply.OK() {
		t.Fatalf("not deleted: %v", err)
	}
	if etag := c.WrittenETag(t.Context(), to, &Reply{}); etag != nil {
		t.Fatalf("ETag %v of nothing", *etag)
	}
}

func TestRequestHeaders(t *testing.T) {
	var got *http.Request
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Set-Cookie", "session=1; Path=/")
	}))
	defer s.Close()
	c := newClient(t, s.URL, oauth.WithPassword(password))
	for body, want := range map[string]string{
		"BEGIN:VCARD\r\n":     "text/vcard; charset=utf-8",
		"BEGIN:VCALENDAR\r\n": "text/calendar; charset=utf-8",
		"<x/>":                "application/xml; charset=utf-8",
		"":                    "",
	} {
		if _, err := c.send(t.Context(), "PUT", c.Base(), depth("1"), body); err != nil {
			t.Fatal(err)
		}
		if got.Header.Get("Content-Type") != want || got.Header.Get("Depth") != "1" || got.Header.Get("Cookie") != "" ||
			got.UserAgent() != netx.UserAgent || got.Header.Get("Authorization") != basic(owner, password) {
			t.Errorf("%q: %v", body, got.Header)
		}
	}
}

func TestAnswersAndLimits(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			for range maxBody>>20 + 1 {
				if _, err := w.Write(make([]byte, 1<<20)); err != nil {
					return
				}
			}
		case "/bytes":
			w.Header().Set("ETag", "\"\xe9\"")
			io.WriteString(w, "caf\xe9")
		}
	}))
	defer s.Close()
	c := newClient(t, s.URL, oauth.WithPassword(password))
	_, err := c.send(t.Context(), "GET", mustURL(t, s.URL+"/big"), nil, "")
	wantError(t, err, apperr.TooLarge, "too much at once")
	reply, err := c.send(t.Context(), "GET", mustURL(t, s.URL+"/bytes"), nil, "")
	if err != nil || reply.Body != "caf\uFFFD" || reply.ETag != "" {
		t.Fatalf("%+v, %v", reply, err)
	}
	address := s.URL
	s.Close()
	_, err = c.send(t.Context(), "GET", mustURL(t, address), nil, "")
	wantError(t, err, apperr.Network, "Could not reach")

	secure := httptest.NewUnstartedServer(http.NotFoundHandler())
	secure.Config.ErrorLog = log.New(io.Discard, "", 0)
	secure.StartTLS()
	defer secure.Close()
	_, err = newClient(t, secure.URL, oauth.WithPassword(password)).Find(t.Context())
	wantError(t, err, apperr.TLS, "certificate is not trusted")
	insecure, err := NewClient(Options{Base: mustURL(t, secure.URL), AllowPrivate: true, AcceptInvalidCerts: true})
	if err != nil {
		t.Fatal(err)
	}
	defer insecure.Close()
	_, err = insecure.Find(t.Context())
	wantError(t, err, apperr.NotFound, "No calendars or address books")

	// A name that leads to a private address.
	guarded, err := NewClient(Options{Base: mustURL(t, "https://localhost/")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = guarded.Find(t.Context())
	wantError(t, err, apperr.Invalid, "at public addresses")
}

func TestStatusErrors(t *testing.T) {
	u := mustURL(t, "https://example.com/a%20b")
	for status, want := range map[int]apperr.Kind{
		400: apperr.Server, 403: apperr.Invalid, 404: apperr.NotFound, 410: apperr.NotFound, 412: apperr.Invalid,
		413: apperr.TooLarge, 423: apperr.Server, 500: apperr.Network, 503: apperr.Network, 200: apperr.Network,
	} {
		wantError(t, (&Reply{Status: status, URL: u}).StatusError("x"), want, fmt.Sprintf("HTTP %d for x at /a%%20b", status))
	}
}

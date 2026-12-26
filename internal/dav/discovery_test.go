package dav

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
)

func TestFindAndList(t *testing.T) {
	s := newServer(t)
	for _, path := range []string{"", "/", "/dav/", "/dav/principals/bob@lowmail.test/"} {
		c := newClient(t, s.URL+path, oauth.WithPassword(password))
		homes, err := c.Find(t.Context())
		if err != nil {
			t.Fatalf("%q: %v", path, err)
		}
		if homes.Calendar.String() != s.URL+"/dav/calendars/bob@lowmail.test/" || homes.AddressBook.String() != s.URL+"/dav/addressbooks/bob@lowmail.test/" {
			t.Fatalf("%q: %v", path, homes)
		}
		calendars, err := c.List(t.Context(), homes.Calendar)
		if err != nil || len(calendars) != 1 {
			t.Fatalf("%v, %v", calendars, err)
		}
		cal := calendars[0]
		if cal.URL.String() != s.URL+calendarPath || !cal.Calendar || cal.Name != "Work & more" || model.Str(cal.Color) != "#3e63dd" ||
			cal.ReadOnly || model.Str(cal.SyncToken) != "http://example.com/sync/0" || model.Str(cal.CTag) != "0" {
			t.Fatalf("%+v", cal)
		}
		books, err := c.List(t.Context(), homes.AddressBook)
		if err != nil || len(books) != 1 || books[0].Calendar || books[0].Name != "people" || books[0].Color != nil {
			t.Fatalf("%+v, %v", books, err)
		}
	}
	_, err := newClient(t, s.URL, oauth.WithPassword(password)).List(t.Context(), mustURL(t, s.URL+"/nothing/"))
	wantError(t, err, apperr.NotFound, "HTTP 404 for the collections at /nothing/")
}

// The credentials go nowhere but to the server's site.
func TestRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	// Another port of the same host is the same site; another name is not.
	elsewhereURL := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	var location string
	var requests int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header()["Location"] = []string{location}
		w.WriteHeader(http.StatusFound)
	}))
	defer s.Close()
	c := newClient(t, s.URL, oauth.WithPassword(password))
	for _, c := range []struct{ location, text string }{
		{elsewhereURL, "another site"},
		{"https://example.org/", "another site"},
		{"http://[bad", "invalid address"},
		{"/again", "redirected too many times"},
	} {
		location = c.location
		requests = 0
		client := newClient(t, s.URL, oauth.WithPassword(password))
		_, err := client.sendFollowing(t.Context(), "PROPFIND", client.Base(), nil, "<x/>")
		wantError(t, err, apperr.Server, c.text)
		if want := map[bool]int{true: maxRedirects + 1, false: 1}[c.location == "/again"]; requests != want {
			t.Errorf("%s: %d requests", c.location, requests)
		}
	}
	// The search goes on at the .well-known addresses, and ends.
	location, requests = elsewhereURL, 0
	_, err := c.Find(t.Context())
	wantError(t, err, apperr.NotFound, "No calendars or address books were found")
	if requests != 3 {
		t.Errorf("%d requests", requests)
	}
	if elsewhere.Load() != 0 {
		t.Fatal("a request went to another site")
	}
	// Without a Location it is an answer like any other.
	location = ""
	if reply, err := c.sendFollowing(t.Context(), "GET", c.Base(), nil, ""); err != nil || reply.Status != http.StatusFound {
		t.Fatalf("%+v, %v", reply, err)
	}
}

func TestServersWithoutHomes(t *testing.T) {
	principal := "/me/"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var a answer
		if r.URL.Path == "/" {
			a.found("/", "<D:current-user-principal><D:href>"+principal+"</D:href></D:current-user-principal>")
		} else {
			a.found(r.URL.Path, "")
		}
		a.send(w)
	}))
	defer s.Close()
	c := newClient(t, s.URL, oauth.WithPassword(password))
	_, err := c.Find(t.Context())
	wantError(t, err, apperr.NotFound, "This server has no calendars or address books")
	principal = "https://evil.example.org/me/"
	_, err = c.Find(t.Context())
	wantError(t, err, apperr.Server, "another site")
}

func TestCandidates(t *testing.T) {
	defer func(srv func(context.Context, string) ([]*net.SRV, error), txt func(context.Context, string) ([]string, error)) {
		lookupSRV, lookupTXT = srv, txt
	}(lookupSRV, lookupTXT)
	lookupSRV = func(_ context.Context, name string) ([]*net.SRV, error) {
		switch name {
		case "_caldavs._tcp.example.com":
			return []*net.SRV{{Target: "cal.example.net", Port: 8443}, {Target: "bad host", Port: 1}, {Target: "cal2.example.net", Port: 443}}, nil
		case "_carddavs._tcp.example.com":
			return []*net.SRV{{Target: "cal2.example.net", Port: 443}}, nil
		}
		return nil, errors.New("no such name")
	}
	lookupTXT = func(_ context.Context, name string) ([]string, error) {
		if strings.HasPrefix(name, "_caldavs") {
			return []string{"other=1", "path=/dav/"}, nil
		}
		return []string{"path=nowhere"}, nil
	}
	for _, c := range []struct {
		domain, mailHost string
		want             []string
	}{
		{"example.com", "mail.example.com", []string{
			"https://cal.example.net:8443/dav/", "https://cal2.example.net/dav/", "https://cal2.example.net/", "https://example.com/", "https://mail.example.com/",
		}},
		{"example.org", "example.org", []string{"https://example.org/"}},
		{"", "10.0.0.1", []string{"https://10.0.0.1/"}},
		{"", "", nil},
	} {
		var got []string
		for _, u := range Candidates(t.Context(), c.domain, c.mailHost) {
			got = append(got, u.String())
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s, %s:\n got %q\nwant %q", c.domain, c.mailHost, got, c.want)
		}
	}
}

package dav

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

// Finding the user's calendars and address books (RFC 6764, RFC 4791,
// RFC 6352): the principal (current-user-principal, from the address itself
// or /.well-known/caldav|carddav), its calendar-home-set and
// addressbook-home-set, and the collections inside them. Without an address,
// the e-mail domain's DNS SRV records (_caldavs._tcp, _carddavs._tcp, with a
// TXT path=) and then the domain itself.

// Homes are where the calendars and address books live; nil for none.
type Homes struct {
	Calendar    *url.URL
	AddressBook *url.URL
}

// Listed is a calendar or address book on the server.
type Listed struct {
	URL *url.URL
	// Calendar is false for an address book.
	Calendar bool
	Name     string
	// Color is #rrggbb, nil when there is none.
	Color    *string
	ReadOnly bool
	// SyncToken and CTag change with the collection; nil when the server has
	// none.
	SyncToken *string
	CTag      *string
}

// principalAt is the principal named at an address, or the address itself
// when it carries the home sets, and the homes if they are there; nil when it
// is not a DAV address.
func (c *Client) principalAt(ctx context.Context, at *url.URL) (*url.URL, *Homes, error) {
	reply, err := c.sendFollowing(ctx, "PROPFIND", at, depth("0"),
		propfind("d:current-user-principal", "c:calendar-home-set", "card:addressbook-home-set"))
	if apperr.Is(err, apperr.Server) {
		// Another site, too many redirects: try the next candidate.
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if reply.Status != http.StatusMultiStatus {
		return nil, nil, nil
	}
	answer, err := parseMultistatus(reply.Body)
	if err != nil || len(answer.responses) == 0 {
		return nil, nil, nil
	}
	r := answer.responses[0]
	homes, err := c.homesOf(reply, r)
	if err != nil {
		return nil, nil, err
	}
	if href, ok := r.prop(nsDAV, "current-user-principal").href(); ok {
		principal, err := c.Resolve(reply.URL, href)
		return principal, homes, err
	}
	if homes == nil {
		return nil, nil, nil
	}
	return reply.URL, homes, nil
}

// homesOf is nil when the answer names neither home.
func (c *Client) homesOf(reply *Reply, r *response) (*Homes, error) {
	home := func(space, name string) (*url.URL, error) {
		href, ok := r.prop(space, name).href()
		if !ok {
			return nil, nil
		}
		return c.Resolve(reply.URL, href)
	}
	calendar, err := home(nsCalDAV, "calendar-home-set")
	if err != nil {
		return nil, err
	}
	addressBook, err := home(nsCardDAV, "addressbook-home-set")
	if err != nil || calendar == nil && addressBook == nil {
		return nil, err
	}
	return &Homes{calendar, addressBook}, nil
}

// Find looks for the homes of the account at the server's address, then at
// its .well-known ones. An Invalid error (the password was refused) means
// that there is no point in asking elsewhere.
func (c *Client) Find(ctx context.Context) (Homes, error) {
	candidates := []*url.URL{c.base}
	for _, path := range []string{"/.well-known/caldav", "/.well-known/carddav"} {
		if u, err := netx.JoinURL(c.base, path); err == nil && u.String() != c.base.String() {
			candidates = append(candidates, u)
		}
	}
	var principal *url.URL
	var homes *Homes
	for _, u := range candidates {
		var err error
		if principal, homes, err = c.principalAt(ctx, u); err != nil {
			return Homes{}, err
		}
		if principal != nil {
			break
		}
	}
	if principal == nil {
		return Homes{}, apperr.NewNotFound("No calendars or address books were found at this address. Check the server address in Settings.").
			WithDetail(fmt.Sprintf("no current-user-principal at %s", c.base))
	}
	if homes != nil && homes.Calendar != nil && homes.AddressBook != nil {
		return *homes, nil
	}
	reply, err := c.sendFollowing(ctx, "PROPFIND", principal, depth("0"), propfind("c:calendar-home-set", "card:addressbook-home-set"))
	if err != nil {
		return Homes{}, err
	}
	if reply.Status != http.StatusMultiStatus {
		return Homes{}, reply.StatusError("the principal")
	}
	answer, err := parseMultistatus(reply.Body)
	if err != nil {
		return Homes{}, err
	}
	homes = nil
	if len(answer.responses) > 0 {
		if homes, err = c.homesOf(reply, answer.responses[0]); err != nil {
			return Homes{}, err
		}
	}
	if homes == nil {
		return Homes{}, apperr.NewNotFound("This server has no calendars or address books for your account.").
			WithDetail(fmt.Sprintf("principal %s", principal))
	}
	return *homes, nil
}

// Lookups of DNS records; tests replace them.
var (
	lookupSRV = netx.LookupSRV
	lookupTXT = netx.LookupTXT
)

// Candidates are the addresses to try for an e-mail domain: its DNS SRV
// records, then the domain and mailHost themselves (https).
func Candidates(ctx context.Context, domain, mailHost string) []*url.URL {
	var out []*url.URL
	add := func(address string) {
		u, err := netx.ParseURL(address)
		if err == nil && !slices.ContainsFunc(out, func(known *url.URL) bool { return known.String() == u.String() }) {
			out = append(out, u)
		}
	}
	if domain != "" {
		for _, service := range []string{"_caldavs._tcp.", "_carddavs._tcp."} {
			for _, address := range serviceURLs(ctx, service+domain) {
				add(address)
			}
		}
	}
	for _, host := range []string{domain, mailHost} {
		if host != "" {
			add("https://" + host + "/")
		}
	}
	return out
}

// serviceURLs are https://target:port/path of a service's SRV records, with
// the path of its TXT record (RFC 6764).
func serviceURLs(ctx context.Context, name string) []string {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	servers, err := lookupSRV(ctx, name)
	if err != nil || len(servers) == 0 {
		return nil
	}
	path := "/"
	texts, _ := lookupTXT(ctx, name)
	for _, text := range texts {
		if named, ok := strings.CutPrefix(text, "path="); ok {
			if strings.HasPrefix(named, "/") {
				path = named
			}
			break
		}
	}
	urls := make([]string, len(servers))
	for i, s := range servers {
		urls[i] = fmt.Sprintf("https://%s:%d%s", s.Target, s.Port, path)
	}
	return urls
}

// List has the calendars (those with events) and address books in a home.
func (c *Client) List(ctx context.Context, home *url.URL) ([]Listed, error) {
	reply, err := c.send(ctx, "PROPFIND", home, depth("1"), propfind(
		"d:resourcetype", "d:displayname", "d:sync-token", "d:current-user-privilege-set",
		"cs:getctag", "ic:calendar-color", "c:supported-calendar-component-set"))
	if err != nil {
		return nil, err
	}
	if reply.Status != http.StatusMultiStatus {
		return nil, reply.StatusError("the collections")
	}
	answer, err := parseMultistatus(reply.Body)
	if err != nil {
		return nil, err
	}
	var out []Listed
	for _, r := range answer.responses {
		calendar := r.isType(nsCalDAV, "calendar")
		if !calendar && !r.isType(nsCardDAV, "addressbook") || calendar && !holdsEvents(r) {
			continue
		}
		u, err := c.Resolve(reply.URL, r.href)
		if err != nil {
			continue
		}
		name := r.prop(nsDAV, "displayname").value()
		if name == "" {
			name = lastSegment(u.EscapedPath())
		}
		out = append(out, Listed{
			URL:       u,
			Calendar:  calendar,
			Name:      truncate(name, 200),
			Color:     colorOf(r),
			ReadOnly:  readOnly(r),
			SyncToken: model.Text(r.prop(nsDAV, "sync-token").value()),
			CTag:      model.Text(r.prop(nsCS, "getctag").value()),
		})
	}
	return out, nil
}

// holdsEvents is false for a calendar that only takes other things (tasks).
func holdsEvents(r *response) bool {
	set := r.prop(nsCalDAV, "supported-calendar-component-set")
	return set == nil || len(set.children) == 0 || slices.ContainsFunc(set.children, func(e *element) bool {
		return e.is(nsCalDAV, "comp") && netx.LowerASCII(e.attr("name")) == "vevent"
	})
}

// readOnly: the server lists the user's privileges and writing is not one.
func readOnly(r *response) bool {
	set := r.prop(nsDAV, "current-user-privilege-set")
	if set == nil {
		return false
	}
	for _, privilege := range set.children {
		if !privilege.is(nsDAV, "privilege") {
			continue
		}
		for _, p := range privilege.children {
			switch p.name.Local {
			case "all", "write", "write-content", "bind":
				return false
			}
		}
	}
	return true
}

// colorOf takes #rrggbb and #rrggbbaa.
func colorOf(r *response) *string {
	color := netx.LowerASCII(r.prop(nsApple, "calendar-color").value())
	if len(color) != 7 && len(color) != 9 || color[0] != '#' || strings.Trim(color[1:], "0123456789abcdef") != "" {
		return nil
	}
	return model.Ptr(color[:7])
}

func lastSegment(path string) string {
	trimmed := strings.TrimRight(path, "/")
	if trimmed == "" {
		return path
	}
	return trimmed[strings.LastIndexByte(trimmed, '/')+1:]
}

// truncate leaves the first n characters.
func truncate(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

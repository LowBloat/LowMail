package davd

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/testserver/httpwire"
	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

const (
	maxBody     = 10 * 1024 * 1024
	tokenPrefix = "http://lowmail.test/sync/"
	namespaces  = `xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:card="urn:ietf:params:xml:ns:carddav" xmlns:cs="http://calendarserver.org/ns/" xmlns:ic="http://apple.com/ns/ical/"`
)

// Handle serves the requests of one connection until either side closes it.
// The password is that of the mail account in mail. The caller closes conn,
// before Handle returns when the server hangs up (the context ends at the same
// time) and else after it.
func Handle(_ context.Context, conn net.Conn, mail *mailstore.Store, dav *Store) {
	reader := wire.NewLineReader(conn)
	for {
		req, err := httpwire.ReadRequest(reader, maxBody)
		if err != nil {
			return
		}
		if err := dav.respond(mail, req).Write(conn); err != nil || wire.EqualFold(req.Header("Connection"), "close") {
			return
		}
	}
}

func (s *Store) respond(mail *mailstore.Store, req *httpwire.Request) httpwire.Response {
	s.mu.Lock()
	s.requests[req.Method]++
	s.mu.Unlock()

	path := req.Path
	if path == "/.well-known/caldav" || path == "/.well-known/carddav" {
		return httpwire.Response{Status: http.StatusMovedPermanently, Header: []string{"Location: /dav/"}}
	}
	if path != "/dav" && !strings.HasPrefix(path, "/dav/") {
		return status(http.StatusNotFound)
	}
	user, ok := authenticate(mail, req)
	if !ok {
		return httpwire.Response{
			Status: http.StatusUnauthorized,
			Header: []string{`WWW-Authenticate: Basic realm="LowMail test DAV"`},
		}
	}
	if req.Method == "OPTIONS" {
		return httpwire.Response{Status: http.StatusOK, Header: []string{
			"DAV: 1, 3, calendar-access, addressbook",
			"Allow: OPTIONS, GET, PUT, DELETE, PROPFIND, REPORT",
		}}
	}
	// "dav", the kind, the user, the collection and the object.
	levels := strings.Split(strings.Trim(path, "/"), "/")
	if len(levels) > 2 && !wire.EqualFold(levels[2], user) {
		return status(http.StatusForbidden)
	}
	kind := ""
	if len(levels) > 1 {
		kind = levels[1]
	}
	collections := kind == "calendars" || kind == "addressbooks"

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case req.Method == "PROPFIND" && len(levels) == 1:
		return principal("/dav/", user)
	case req.Method == "PROPFIND" && len(levels) == 3 && kind == "principals":
		return principal(principalPath(user), user)
	case req.Method == "PROPFIND" && len(levels) == 3 && collections:
		return s.home(user, kind == "calendars", req)
	case req.Method == "PROPFIND" && len(levels) == 4 && collections:
		return s.propfind(strings.TrimRight(path, "/")+"/", req)
	case req.Method == "REPORT" && len(levels) == 4 && collections:
		return s.report(strings.TrimRight(path, "/")+"/", req)
	case len(levels) == 5 && collections:
		return s.object(path, req)
	}
	switch req.Method {
	case "PROPFIND", "REPORT", "GET", "PUT", "DELETE":
		return status(http.StatusNotFound)
	}
	return status(http.StatusMethodNotAllowed)
}

// authenticate returns the login in lower case.
func authenticate(mail *mailstore.Store, req *httpwire.Request) (user string, ok bool) {
	scheme, credentials, _ := strings.Cut(req.Header("Authorization"), " ")
	if !wire.EqualFold(scheme, "Basic") {
		return "", false
	}
	text, err := base64.StdEncoding.DecodeString(strings.TrimSpace(credentials))
	if err != nil {
		return "", false
	}
	user, password, _ := strings.Cut(string(text), ":")
	return mail.Authenticate(user, password)
}

func status(code int) httpwire.Response { return httpwire.Response{Status: code} }

func xmlResponse(code int, root, content string) httpwire.Response {
	return httpwire.Response{
		Status: code,
		Header: []string{"Content-Type: application/xml; charset=utf-8"},
		Body:   fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?><d:%s %s>%s</d:%[1]s>`, root, namespaces, content),
	}
}

func multistatus(responses ...string) httpwire.Response {
	return xmlResponse(http.StatusMultiStatus, "multistatus", strings.Join(responses, ""))
}

// escape is for text. The line ends of an object have to survive the parser of
// the client, which reads a bare CR LF as LF.
var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\r", "&#13;").Replace

func found(href, props string) string {
	return "<d:response><d:href>" + escape(href) + "</d:href><d:propstat><d:prop>" + props +
		"</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>"
}

func missing(href string) string {
	return "<d:response><d:href>" + escape(href) + "</d:href><d:status>HTTP/1.1 404 Not Found</d:status></d:response>"
}

func principalPath(user string) string { return "/dav/principals/" + user + "/" }

func principal(href, user string) httpwire.Response {
	return multistatus(found(href, "<d:current-user-principal><d:href>"+escape(principalPath(user))+"</d:href></d:current-user-principal>"+
		"<d:resourcetype><d:collection/><d:principal/></d:resourcetype>"+
		"<c:calendar-home-set><d:href>"+escape(homePath(user, true))+"</d:href></c:calendar-home-set>"+
		"<card:addressbook-home-set><d:href>"+escape(homePath(user, false))+"</d:href></card:addressbook-home-set>"))
}

// home lists the calendars, or the address books, of the user.
func (s *Store) home(user string, calendar bool, req *httpwire.Request) httpwire.Response {
	home := homePath(user, calendar)
	responses := []string{found(home, "<d:resourcetype><d:collection/></d:resourcetype>")}
	if req.Header("Depth") != "0" {
		for _, path := range slices.Sorted(maps.Keys(s.collections)) {
			if strings.HasPrefix(path, home) {
				responses = append(responses, found(path, s.props(s.collections[path])))
			}
		}
	}
	return multistatus(responses...)
}

func (s *Store) props(c *collection) string {
	kind := "<card:addressbook/>"
	if c.calendar {
		kind = "<c:calendar/>"
	}
	var out strings.Builder
	fmt.Fprintf(&out, `<d:resourcetype><d:collection/>%s</d:resourcetype><d:displayname>%s</d:displayname><cs:getctag>"%d"</cs:getctag>`,
		kind, escape(c.name), c.rev)
	if !s.noSyncCollection {
		out.WriteString(c.token())
	}
	if c.calendar {
		out.WriteString(`<c:supported-calendar-component-set><c:comp name="VEVENT"/></c:supported-calendar-component-set>`)
		if c.color != "" {
			out.WriteString("<ic:calendar-color>" + escape(c.color) + "</ic:calendar-color>")
		}
	}
	out.WriteString("<d:current-user-privilege-set><d:privilege><d:read/></d:privilege>")
	if !c.readonly {
		out.WriteString("<d:privilege><d:write/></d:privilege>")
	}
	out.WriteString("</d:current-user-privilege-set>")
	return out.String()
}

// token is the sync token of the collection as it is now.
func (c *collection) token() string {
	return fmt.Sprintf("<d:sync-token>%s%d</d:sync-token>", tokenPrefix, c.rev)
}

func (c *collection) contentType() string {
	if c.calendar {
		return "text/calendar; charset=utf-8"
	}
	return "text/vcard; charset=utf-8"
}

func (c *collection) objectProps(o object, data bool) string {
	props := "<d:getetag>" + escape(o.etag) + "</d:getetag><d:getcontenttype>" + c.contentType() + "</d:getcontenttype><d:resourcetype/>"
	if !data {
		return props
	}
	element := "card:address-data"
	if c.calendar {
		element = "c:calendar-data"
	}
	return props + "<" + element + ">" + escape(o.body) + "</" + element + ">"
}

// list are the responses for the objects that are wanted, by name.
func (c *collection) list(path string, data bool, wanted func(object) bool) []string {
	var responses []string
	for _, name := range c.names() {
		if o := c.objects[name]; wanted(o) {
			responses = append(responses, found(path+name, c.objectProps(o, data)))
		}
	}
	return responses
}

// propfind describes a collection and its objects.
func (s *Store) propfind(path string, req *httpwire.Request) httpwire.Response {
	c := s.collections[path]
	if c == nil {
		return status(http.StatusNotFound)
	}
	responses := []string{found(path, s.props(c))}
	if req.Header("Depth") != "0" {
		responses = append(responses, c.list(path, false, func(object) bool { return true })...)
	}
	return multistatus(responses...)
}

func (s *Store) report(path string, req *httpwire.Request) httpwire.Response {
	c := s.collections[path]
	if c == nil {
		return status(http.StatusNotFound)
	}
	q := readQuery(req.Body)
	switch {
	case q.root == "sync-collection":
		if s.noSyncCollection {
			return status(http.StatusForbidden)
		}
		return c.sync(path, q)
	case q.root == "calendar-query" && c.calendar:
		return multistatus(c.list(path, q.data, func(o object) bool { return inRange(o.body, q.start, q.end) })...)
	case q.root == "calendar-multiget" && c.calendar, q.root == "addressbook-multiget" && !c.calendar:
		var responses []string
		for _, href := range q.hrefs {
			name, inside := strings.CutPrefix(href, path)
			if o, ok := c.objects[name]; inside && ok {
				responses = append(responses, found(href, c.objectProps(o, true)))
			} else {
				responses = append(responses, missing(href))
			}
		}
		return multistatus(responses...)
	}
	return status(http.StatusBadRequest)
}

// sync answers with what has changed since the token of the query, or with
// everything when it has none.
func (c *collection) sync(path string, q query) httpwire.Response {
	var since uint64
	if q.token != "" {
		number, ok := strings.CutPrefix(q.token, tokenPrefix)
		rev, err := strconv.ParseUint(number, 10, 64)
		if !ok || err != nil || rev < c.minRev || rev > c.rev {
			return xmlResponse(http.StatusForbidden, "error", "<d:valid-sync-token/>")
		}
		since = rev
	}
	responses := c.list(path, q.data, func(o object) bool { return o.rev > since })
	if since > 0 {
		for _, r := range c.removed {
			if _, back := c.objects[r.name]; r.rev > since && !back {
				responses = append(responses, missing(path+r.name))
			}
		}
	}
	return multistatus(append(responses, c.token())...)
}

func (s *Store) object(path string, req *httpwire.Request) httpwire.Response {
	coll, name := splitPath(path)
	c := s.collections[coll]
	if c == nil || name == "" {
		return status(http.StatusNotFound)
	}
	o, exists := c.objects[name]
	if tag := req.Header("If-Match"); tag != "" && tag != "*" && (!exists || o.etag != tag) {
		return status(http.StatusPreconditionFailed)
	}
	switch req.Method {
	case "GET":
		if !exists {
			return status(http.StatusNotFound)
		}
		return httpwire.Response{
			Status: http.StatusOK,
			Header: []string{"Content-Type: " + c.contentType(), "ETag: " + o.etag},
			Body:   o.body,
		}
	case "PROPFIND":
		if !exists {
			return status(http.StatusNotFound)
		}
		return multistatus(found(path, c.objectProps(o, false)))
	case "PUT":
		if c.readonly {
			return status(http.StatusForbidden)
		}
		if exists && req.Header("If-None-Match") == "*" {
			return status(http.StatusPreconditionFailed)
		}
		begin := "BEGIN:VCARD"
		if c.calendar {
			begin = "BEGIN:VCALENDAR"
		}
		if !strings.HasPrefix(req.Body, begin) {
			return status(http.StatusUnsupportedMediaType)
		}
		code := http.StatusCreated
		if exists {
			code = http.StatusNoContent
		}
		return httpwire.Response{Status: code, Header: []string{"ETag: " + c.put(name, req.Body)}}
	case "DELETE":
		if c.readonly {
			return status(http.StatusForbidden)
		}
		if !c.remove(name) {
			return status(http.StatusNotFound)
		}
		return status(http.StatusNoContent)
	}
	return status(http.StatusMethodNotAllowed)
}

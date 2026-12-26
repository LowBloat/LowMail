package dav

import (
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/store"
)

const (
	owner    = "bob@lowmail.test"
	password = "s3cret"
	// The server writes the @ of its addresses as %40.
	calendarPath = "/dav/calendars/bob@lowmail.test/work/"
	bookPath     = "/dav/addressbooks/bob@lowmail.test/people/"
)

func basic(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

// server is a CalDAV and CardDAV server in memory, with one user, one
// calendar and one address book.
type server struct {
	*httptest.Server
	mu sync.Mutex
	// objects by path; the ETag is the number of their last change.
	objects map[string]*stored
	// changes are the paths written or deleted; a sync token is how many
	// there were.
	changes []string
	// forgotten: older sync tokens are not known any more.
	forgotten int
	// requests counts them by method (or name of the REPORT).
	requests map[string]int

	authorization string
	noSync        bool
	noETags       bool
	readOnly      bool
	// pageSize of sync-collection answers, 0 for no limit.
	pageSize int
	// intercept may answer instead (true: it did).
	intercept func(w http.ResponseWriter, r *http.Request) bool
}

type stored struct {
	body string
	etag string
}

func newServer(t *testing.T) *server {
	s := &server{objects: map[string]*stored{}, requests: map[string]int{}, authorization: basic(owner, password)}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

// put and remove are another device's writes.
func (s *server) put(path, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.write(path, body)
}

func (s *server) remove(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.write(path, "")
}

func (s *server) write(path, body string) {
	s.changes = append(s.changes, path)
	if body == "" {
		delete(s.objects, path)
		return
	}
	s.objects[path] = &stored{body, fmt.Sprintf(`"%d"`, len(s.changes))}
}

// find is the path and text of the object with this in it, "" for none.
func (s *server) find(text string) (path, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, path := range slices.Sorted(maps.Keys(s.objects)) {
		if strings.Contains(s.objects[path].body, text) {
			return path, s.objects[path].body
		}
	}
	return "", ""
}

func (s *server) count(request string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[request]
}

func (s *server) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *server) token() string { return "http://example.com/sync/" + strconv.Itoa(len(s.changes)) }

// answer builds a multistatus.
type answer struct{ strings.Builder }

func href(path string) string {
	return xmlEscapes.Replace(strings.ReplaceAll((&url.URL{Path: path}).EscapedPath(), "@", "%40"))
}

func (a *answer) found(path, props string) {
	fmt.Fprintf(a, "<D:response><D:href>%s</D:href><D:propstat><D:prop>%s</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>"+
		"<D:propstat><D:prop><D:nothing/></D:prop><D:status>HTTP/1.1 404 Not Found</D:status></D:propstat></D:response>", href(path), props)
}

func (a *answer) status(path string, status int) {
	fmt.Fprintf(a, "<D:response><D:href>%s</D:href><D:status>HTTP/1.1 %d %s</D:status></D:response>", href(path), status, http.StatusText(status))
}

func (a *answer) send(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusMultiStatus)
	io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:" xmlns:A="urn:ietf:params:xml:ns:caldav" xmlns:R="urn:ietf:params:xml:ns:carddav" xmlns:S="http://calendarserver.org/ns/" xmlns:I="http://apple.com/ns/ical/">`+
		a.String()+"</D:multistatus>")
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, _ := io.ReadAll(r.Body)
	body, name := string(data), r.Method
	var root *element
	if r.Method == "REPORT" || r.Method == "PROPFIND" {
		var err error
		if root, err = parseXML(body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.Method == "REPORT" {
			name = root.name.Local
		}
	}
	s.requests[name]++
	switch {
	case s.intercept != nil && s.intercept(w, r):
	case r.Header.Get("Authorization") != s.authorization:
		w.WriteHeader(http.StatusUnauthorized)
	case strings.HasPrefix(r.URL.Path, "/.well-known/"):
		http.Redirect(w, r, "/dav/", http.StatusMovedPermanently)
	case r.Method == "PROPFIND":
		s.propfind(w, r)
	case name == "sync-collection":
		s.sync(w, r, root.child(nsDAV, "sync-token").value())
	case name == "calendar-query":
		s.query(w, root)
	case r.Method == "REPORT":
		s.multiget(w, r, root)
	default:
		s.edit(w, r, body)
	}
}

func (s *server) etagOf(path string) string {
	if s.noETags {
		return ""
	}
	return "<D:getetag>" + xmlEscapes.Replace(s.objects[path].etag) + "</D:getetag>"
}

func (s *server) members(collection string) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(s.objects)), func(path string) bool { return !strings.HasPrefix(path, collection) })
}

func (s *server) propfind(w http.ResponseWriter, r *http.Request) {
	var a answer
	collection := func(path, kind, more string) {
		privileges := "<D:privilege><D:read/></D:privilege>"
		if !s.readOnly {
			privileges += "<D:privilege><D:write-content/></D:privilege>"
		}
		if !s.noSync {
			more += "<D:sync-token>" + s.token() + "</D:sync-token>"
		}
		a.found(path, "<D:resourcetype><D:collection/>"+kind+"</D:resourcetype><S:getctag>"+strconv.Itoa(len(s.changes))+
			"</S:getctag><D:current-user-privilege-set>"+privileges+"</D:current-user-privilege-set>"+more)
	}
	switch path := r.URL.Path; path {
	case "/dav/":
		a.found(path, "<D:current-user-principal><D:href>/dav/principals/bob%40lowmail.test/</D:href></D:current-user-principal>")
	case "/dav/principals/bob@lowmail.test/":
		a.found(path, "<A:calendar-home-set><D:href>/dav/calendars/bob%40lowmail.test/</D:href></A:calendar-home-set>"+
			"<R:addressbook-home-set><D:href>/dav/addressbooks/bob%40lowmail.test/</D:href></R:addressbook-home-set>")
	case "/dav/calendars/bob@lowmail.test/":
		a.found(path, "<D:resourcetype><D:collection/></D:resourcetype>")
		collection(calendarPath, "<A:calendar/>", "<D:displayname>Work &amp; more</D:displayname><I:calendar-color>#3E63DDFF</I:calendar-color>"+
			`<A:supported-calendar-component-set><A:comp name="VEVENT"/></A:supported-calendar-component-set>`)
		collection("/dav/calendars/bob@lowmail.test/tasks/", "<A:calendar/>",
			`<A:supported-calendar-component-set><A:comp name="VTODO"/></A:supported-calendar-component-set>`)
	case "/dav/addressbooks/bob@lowmail.test/":
		collection(bookPath, "<R:addressbook/>", "")
	case calendarPath, bookPath:
		collection(path, "", "")
		if r.Header.Get("Depth") == "1" {
			for _, member := range s.members(path) {
				a.found(member, "<D:resourcetype/>"+s.etagOf(member))
			}
		}
	default:
		if s.objects[path] == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		a.found(path, s.etagOf(path))
	}
	a.send(w)
}

func (s *server) sync(w http.ResponseWriter, r *http.Request, token string) {
	from, err := strconv.Atoi(strings.TrimPrefix(token, "http://example.com/sync/"))
	if err != nil || s.noSync || from < s.forgotten {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `<D:error xmlns:D="DAV:"><D:valid-sync-token/></D:error>`)
		return
	}
	var a answer
	to := len(s.changes)
	if s.pageSize > 0 && from+s.pageSize < to {
		to = from + s.pageSize
		a.status(r.URL.Path, http.StatusInsufficientStorage)
	}
	for _, path := range s.changes[from:to] {
		switch {
		case !strings.HasPrefix(path, r.URL.Path):
		case s.objects[path] == nil:
			a.status(path, http.StatusNotFound)
		default:
			a.found(path, s.etagOf(path))
		}
	}
	fmt.Fprintf(&a, "<D:sync-token>http://example.com/sync/%d</D:sync-token>", to)
	a.send(w)
}

func (s *server) query(w http.ResponseWriter, root *element) {
	var times *element
	for e := root.child(nsCalDAV, "filter"); e != nil; e = e.child(nsCalDAV, "comp-filter") {
		times = e.child(nsCalDAV, "time-range")
	}
	from, _ := time.Parse("20060102T150405Z", times.attr("start"))
	to, _ := time.Parse("20060102T150405Z", times.attr("end"))
	var a answer
	for _, path := range s.members(calendarPath) {
		if len(Occurrences(s.objects[path].body, from.UnixMilli(), to.UnixMilli())) > 0 {
			a.found(path, s.etagOf(path))
		}
	}
	a.send(w)
}

func (s *server) multiget(w http.ResponseWriter, r *http.Request, root *element) {
	var a answer
	for _, e := range root.children {
		if !e.is(nsDAV, "href") {
			continue
		}
		path, _ := url.PathUnescape(e.value())
		if s.objects[path] == nil {
			a.status(path, http.StatusNotFound)
			continue
		}
		name := "R:address-data"
		if r.URL.Path == calendarPath {
			name = "A:calendar-data"
		}
		a.found(path, s.etagOf(path)+"<"+name+">"+strings.ReplaceAll(xmlEscapes.Replace(s.objects[path].body), "\r", "&#13;")+"</"+name+">")
	}
	a.send(w)
}

// edit answers PUT and DELETE.
func (s *server) edit(w http.ResponseWriter, r *http.Request, body string) {
	old := s.objects[r.URL.Path]
	match := r.Header.Get("If-Match")
	switch {
	case s.readOnly:
		w.WriteHeader(http.StatusForbidden)
	case old == nil && r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNotFound)
	case match != "" && (old == nil || old.etag != match), r.Header.Get("If-None-Match") == "*" && old != nil:
		w.WriteHeader(http.StatusPreconditionFailed)
	default:
		s.write(r.URL.Path, body)
		if o := s.objects[r.URL.Path]; o != nil && !s.noETags {
			w.Header().Set("ETag", o.etag)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---- what the tests share --------------------------------------------------

func mustURL(t *testing.T, address string) *url.URL {
	t.Helper()
	u, err := ParseURL(address, true)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func newClient(t *testing.T, address string, credentials oauth.Credentials) *Client {
	t.Helper()
	c, err := NewClient(Options{Base: mustURL(t, address), User: owner, Credentials: credentials, AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// wantError checks the kind and part of the message or detail.
func wantError(t *testing.T, err error, kind apperr.Kind, text string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error; want %s: %s", kind, text)
	}
	e := apperr.From(err)
	if e.Kind != kind || !strings.Contains(e.Message+" "+e.Detail, text) {
		t.Fatalf("error %s: %s (%s); want %s: %s", e.Kind, e.Message, e.Detail, kind, text)
	}
}

// device is one LowMail with its own store.
type device struct {
	*Sync
	t *testing.T
	// now is when its calendars sync.
	now time.Time
}

func newDevice(t *testing.T, s *server) *device {
	db, err := store.Memory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &device{
		Sync: &Sync{Client: newClient(t, s.URL, oauth.WithPassword(password)), Store: db, Owner: owner},
		t:    t, now: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC),
	}
}

// collection lists the calendars or address books again, keeps them in the
// store as the account's client does, and returns the first.
func (d *device) collection(calendar bool) Listed {
	d.t.Helper()
	homes, err := d.Client.Find(d.t.Context())
	if err != nil {
		d.t.Fatal(err)
	}
	home, kind := homes.AddressBook, "addressbook"
	if calendar {
		home, kind = homes.Calendar, "calendar"
	}
	list, err := d.Client.List(d.t.Context(), home)
	if err != nil {
		d.t.Fatal(err)
	}
	var rows []store.CollectionRow
	for _, l := range list {
		rows = append(rows, store.CollectionRow{Href: l.URL.String(), Kind: kind, Name: l.Name, Color: l.Color, ReadOnly: l.ReadOnly})
	}
	if _, err := d.Store.SetDAVCollections(owner, kind, rows); err != nil {
		d.t.Fatal(err)
	}
	if len(list) != 1 {
		d.t.Fatalf("%d collections", len(list))
	}
	return list[0]
}

func (d *device) syncCards() CardReport {
	d.t.Helper()
	report, err := d.Cards(d.t.Context(), d.collection(false))
	if err != nil {
		d.t.Fatal(err)
	}
	return report
}

func (d *device) syncCalendar() bool {
	d.t.Helper()
	changed, err := d.Calendar(d.t.Context(), d.collection(true), d.now)
	if err != nil {
		d.t.Fatal(err)
	}
	return changed
}

func (d *device) contacts() []model.Contact {
	d.t.Helper()
	list, err := d.Store.Contacts(owner, "", false, 1000)
	if err != nil {
		d.t.Fatal(err)
	}
	return list
}

// names of the contacts, sorted.
func (d *device) names() []string {
	var out []string
	for _, c := range d.contacts() {
		out = append(out, c.Name)
	}
	slices.Sort(out)
	return out
}

func (d *device) contact(name string) *model.Contact {
	d.t.Helper()
	for _, c := range d.contacts() {
		if c.Name == name {
			return &c
		}
	}
	d.t.Fatalf("no contact %q in %q", name, d.names())
	return nil
}

func (d *device) save(c *model.Contact) model.Contact {
	d.t.Helper()
	saved, err := d.Store.SaveContact(owner, *c)
	if err != nil {
		d.t.Fatal(err)
	}
	return saved
}

// titles of the events in the store between now and some days later.
func (d *device) titles(days int) []string {
	d.t.Helper()
	from := d.now.UnixMilli()
	to := d.now.AddDate(0, 0, days).UnixMilli()
	rows, err := d.Store.DAVEventsBetween(owner, from, to)
	if err != nil {
		d.t.Fatal(err)
	}
	var out []string
	for _, row := range rows {
		for _, o := range Occurrences(row.Data, from, to) {
			out = append(out, o.Summary)
		}
	}
	slices.Sort(out)
	return out
}

func equal[T comparable](t *testing.T, got, want []T, what string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

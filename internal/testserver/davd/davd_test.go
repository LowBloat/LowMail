package davd

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/httpwire"
	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

func TestReadQuery(t *testing.T) {
	q := readQuery(`<?xml version="1.0"?><d:sync-collection xmlns:d="DAV:"><d:sync-token>http://lowmail.test/sync/3</d:sync-token><d:prop><d:getetag/></d:prop></d:sync-collection>`)
	if q.root != "sync-collection" || q.token != "http://lowmail.test/sync/3" || q.data || q.hrefs != nil {
		t.Errorf("got %+v", q)
	}
	q = readQuery(`<C:calendar-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><C:calendar-data/></D:prop><D:href>/dav/calendars/a%40b/x/1.ics</D:href> <D:href>
		/a&amp;b&#60;.ics </D:href><D:href/></C:calendar-multiget>`)
	if q.root != "calendar-multiget" || !q.data || !slices.Equal(q.hrefs, []string{"/dav/calendars/a@b/x/1.ics", "/a&b<.ics"}) {
		t.Errorf("got %+v", q)
	}
	q = readQuery(`<c:calendar-query xmlns:c="urn:ietf:params:xml:ns:caldav"><c:time-range start="20260101T000000Z" end="20260201T000000Z"/></c:calendar-query>`)
	if !q.start.Equal(utc(2026, 1, 1)) || !q.end.Equal(utc(2026, 2, 1)) {
		t.Errorf("got %+v", q)
	}
	q = readQuery(`<calendar-query><time-range start="20260101T000000Z"/></calendar-query>`)
	if !q.start.Equal(utc(2026, 1, 1)) || !q.end.IsZero() {
		t.Errorf("got %+v", q)
	}
	if q = readQuery(`<d:sync-collection xmlns:d="DAV:"><d:sync-token/></d:sync-collection>`); q.root != "sync-collection" || q.token != "" {
		t.Errorf("got %+v", q)
	}
	// What came before the damage counts.
	if q = readQuery(`<sync-collection><sync-token>t</sync-token></oops>`); q.root != "sync-collection" || q.token != "t" {
		t.Errorf("got %+v", q)
	}
	if q = readQuery("no XML"); q.root != "" {
		t.Errorf("got %+v", q)
	}
}

func utc(year, month, day int) time.Time {
	return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
}

func TestParseTime(t *testing.T) {
	at := time.Date(2026, 1, 2, 10, 20, 30, 0, time.UTC)
	for value, want := range map[string]time.Time{
		"20260102T102030Z": at, "20260102T102030": at, " 20260102 ": utc(2026, 1, 2),
		"20260102T1020": utc(2026, 1, 2), "20260102T996030Z": utc(2026, 1, 2),
		"": {}, "2026": {}, "20261302": {}, "tomorrow": {},
	} {
		if got := parseTime(value); !got.Equal(want) {
			t.Errorf("%q: %s, want %s", value, got, want)
		}
	}
}

func TestTimeRangesAreRough(t *testing.T) {
	const (
		event  = "BEGIN:VEVENT\r\nDTSTART:20260110T100000Z\r\nDTEND:20260110T110000Z\r\nEND:VEVENT\r\n"
		noEnd  = "BEGIN:VEVENT\r\ndtstart;VALUE=DATE:20260110\r\nEND:VEVENT\r\n"
		series = "BEGIN:VEVENT\r\nDTSTART;TZID=X:20250110T100000\r\nRRULE:FREQ=WEEKLY\r\nEND:VEVENT\r\n"
		// The time zone has the first DTSTART.
		zoned = "BEGIN:VTIMEZONE\r\nDTSTART:19700101T000000\r\nEND:VTIMEZONE\r\n" + event
	)
	for _, tt := range []struct {
		name, body string
		start, end time.Time
		want       bool
	}{
		{"in the month", event, utc(2026, 1, 1), utc(2026, 2, 1), true},
		{"the month after", event, utc(2026, 2, 1), utc(2026, 3, 1), false},
		{"the month before", event, utc(2025, 12, 1), utc(2026, 1, 1), false},
		{"a day of margin before", event, utc(2025, 12, 1), utc(2026, 1, 10), true},
		{"a day of margin after", event, utc(2026, 1, 11), utc(2026, 2, 1), true},
		{"open start", event, time.Time{}, utc(2026, 1, 1), false},
		{"open end", event, utc(2026, 1, 1), time.Time{}, true},
		{"no end, the day after", noEnd, utc(2026, 1, 11), utc(2026, 2, 1), true},
		{"no end, two days after", noEnd, utc(2026, 1, 12), utc(2026, 2, 1), false},
		{"series, a year later", series, utc(2026, 2, 1), utc(2026, 3, 1), true},
		{"series, before it starts", series, utc(2024, 1, 1), utc(2024, 2, 1), false},
		{"with a time zone, before", zoned, utc(2025, 1, 1), utc(2025, 2, 1), true},
		{"with a time zone, after", zoned, utc(2026, 2, 1), utc(2026, 3, 1), false},
		{"no DTSTART", "BEGIN:VEVENT\r\n", utc(2026, 1, 1), utc(2026, 2, 1), true},
	} {
		if got := inRange(tt.body, tt.start, tt.end); got != tt.want {
			t.Errorf("%s: %t", tt.name, got)
		}
	}
}

func TestObjectsKeepETagsAndRemovals(t *testing.T) {
	dav := NewStore()
	coll := dav.AddCollection("A@b", false, "book", "Book", "")
	if coll != "/dav/addressbooks/a@b/book/" || coll != CollectionPath("a@B", false, "book") {
		t.Errorf("path %q", coll)
	}
	const card = "BEGIN:VCARD\r\nEND:VCARD\r\n"
	etag, ok := dav.Put(coll+"x.vcf", card)
	if !ok || etag != `"2-c363d029"` {
		t.Errorf("ETag %s, %t", etag, ok)
	}
	if body, got, ok := dav.Get(coll + "x.vcf"); !ok || body != card || got != etag {
		t.Errorf("got %q, %s, %t", body, got, ok)
	}
	if again, _ := dav.Put(coll+"x.vcf", card); again == etag {
		t.Error("every write has its ETag")
	}
	dav.Put(coll+"a.vcf", card)
	dav.AddCollection("a@b", false, "book", "Again", "") // stays as it is
	if got := dav.List(coll); !slices.Equal(got, []string{coll + "a.vcf", coll + "x.vcf"}) {
		t.Errorf("list %q", got)
	}
	if !dav.Delete(coll+"x.vcf") || dav.Delete(coll+"x.vcf") || !dav.Delete(coll+"a.vcf") || len(dav.List(coll)) != 0 {
		t.Error("an object can be deleted once")
	}
	if removed := dav.collections[coll].removed; !slices.Equal(removed, []removal{{"x.vcf", 5}, {"a.vcf", 6}}) {
		t.Errorf("removed %v", removed)
	}
	// Paths without a collection or without a name.
	for _, path := range []string{"", "x", coll, "/dav/addressbooks/a@b/other/x.vcf"} {
		if _, ok := dav.Put(path, card); ok || dav.Delete(path) {
			t.Errorf("%q is no object", path)
		}
		if _, _, ok := dav.Get(path); ok {
			t.Errorf("%q is no object", path)
		}
	}
	dav.SetReadonly("missing", true)
	if dav.List("missing") != nil {
		t.Error("a list without a collection")
	}
}

// server has a calendar and an address book of the user a@b.
type server struct {
	t         *testing.T
	mail      *mailstore.Store
	dav       *Store
	cal, book string
}

func newServer(t *testing.T) server {
	s := server{t: t, mail: mailstore.New([]mailstore.User{{Email: "A@b", Password: "p:w"}}), dav: NewStore()}
	s.cal = s.dav.AddCollection("a@b", true, "cal", "R&D", "#123456FF")
	s.book = s.dav.AddCollection("a@b", false, "book", "Book", "")
	return s
}

const authorization = "Authorization: Basic YUBiOnA6dw==\r\n" // a@b:p:w

func (s server) do(method, path, header, body string) httpwire.Response {
	s.t.Helper()
	text := fmt.Sprintf("%s %s HTTP/1.1\r\nContent-Length: %d\r\n%s\r\n%s", method, path, len(body), header, body)
	req, err := httpwire.ReadRequest(wire.NewLineReader(strings.NewReader(text)), maxBody)
	if err != nil {
		s.t.Fatal(err)
	}
	return s.dav.respond(s.mail, req)
}

func (s server) status(want int, method, path, header, body string) httpwire.Response {
	s.t.Helper()
	res := s.do(method, path, authorization+header, body)
	if res.Status != want {
		s.t.Errorf("%s %s %q: %d, want %d", method, path, header, res.Status, want)
	}
	return res
}

func TestRoutes(t *testing.T) {
	s := newServer(t)
	for _, tt := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/.well-known/carddav", 301},
		{"OPTIONS", "/dav/anything", 200},
		{"PROPFIND", "/", 404},
		{"PROPFIND", "/davx", 404},
		{"PROPFIND", "/dav", 207},
		{"PROPFIND", "/dav/principals/A%40B/", 207},
		{"PROPFIND", "/dav/principals/c@d/", 403},
		{"PROPFIND", "/dav/principals/", 404},
		{"PROPFIND", "/dav/calendars/", 404},
		{"PROPFIND", "/dav/calendars/a@b", 207},
		{"PROPFIND", s.cal, 207},
		{"PROPFIND", strings.TrimSuffix(s.cal, "/"), 207},
		{"PROPFIND", s.cal + "missing.ics", 404},
		{"PROPFIND", s.cal + "a/b", 404},
		{"PROPFIND", "/dav/calendars/a@b/missing/", 404},
		{"REPORT", "/dav/calendars/a@b/missing/", 404},
		{"REPORT", s.cal, 400},
		{"REPORT", s.cal + "x.ics", 405},
		{"GET", s.cal, 404},
		{"GET", s.cal + "missing.ics", 404},
		{"DELETE", s.cal + "missing.ics", 404},
		{"PROPPATCH", s.cal, 405},
		{"PROPPATCH", s.cal + "x.ics", 405},
		{"MKCALENDAR", "/dav/calendars/a@b/new/", 405},
	} {
		s.status(tt.want, tt.method, tt.path, "", "")
	}
	if s.dav.Requests("PROPPATCH") != 2 || s.dav.Requests("PUT") != 0 {
		t.Error("the requests are counted by method")
	}
	for _, header := range []string{
		"", "Authorization: Bearer YUBiOnA6dw==\r\n", "Authorization: Basic\r\n", "Authorization: Basic !\r\n",
		"Authorization: Basic YUBiOnB3\r\n", "Authorization: Basic YUBi\r\n",
	} {
		res := s.do("OPTIONS", "/dav/", header, "")
		if res.Status != 401 || !slices.Equal(res.Header, []string{`WWW-Authenticate: Basic realm="LowMail test DAV"`}) {
			t.Errorf("%q: %+v", header, res)
		}
	}
}

func TestProperties(t *testing.T) {
	s := newServer(t)
	const open = `<?xml version="1.0" encoding="utf-8"?><d:multistatus ` + namespaces + `>`
	const calendar = `<d:response><d:href>/dav/calendars/a@b/cal/</d:href><d:propstat><d:prop>` +
		`<d:resourcetype><d:collection/><c:calendar/></d:resourcetype><d:displayname>R&amp;D</d:displayname><cs:getctag>"2"</cs:getctag>` +
		`<d:sync-token>http://lowmail.test/sync/2</d:sync-token>` +
		`<c:supported-calendar-component-set><c:comp name="VEVENT"/></c:supported-calendar-component-set><ic:calendar-color>#123456FF</ic:calendar-color>` +
		`<d:current-user-privilege-set><d:privilege><d:read/></d:privilege><d:privilege><d:write/></d:privilege></d:current-user-privilege-set>` +
		`</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
	const object = `<d:response><d:href>/dav/calendars/a@b/cal/x&amp;y.ics</d:href><d:propstat><d:prop>` +
		`<d:getetag>"2-5c87b411"</d:getetag><d:getcontenttype>text/calendar; charset=utf-8</d:getcontenttype><d:resourcetype/>`
	const end = `</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
	res := s.status(201, "PUT", s.cal+"x&y.ics", "", "BEGIN:VCALENDAR\r\n<&>")
	if !slices.Equal(res.Header, []string{`ETag: "2-5c87b411"`}) {
		t.Errorf("header %q", res.Header)
	}
	if got := s.status(207, "PROPFIND", s.cal, "Depth: 0\r\n", "").Body; got != open+calendar+"</d:multistatus>" {
		t.Errorf("got  %s\nwant %s", got, open+calendar)
	}
	if got := s.status(207, "PROPFIND", s.cal, "Depth: 1\r\n", "").Body; got != open+calendar+object+end+"</d:multistatus>" {
		t.Errorf("got  %s\nwant %s", got, open+calendar+object+end)
	}
	const multiget = `<c:calendar-multiget xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:d="DAV:"><d:href>/dav/calendars/a%40b/cal/x%26y.ics</d:href><d:href>x&amp;y.ics</d:href></c:calendar-multiget>`
	want := open + object + "<c:calendar-data>BEGIN:VCALENDAR&#13;\n&lt;&amp;&gt;</c:calendar-data>" + end +
		`<d:response><d:href>x&amp;y.ics</d:href><d:status>HTTP/1.1 404 Not Found</d:status></d:response></d:multistatus>`
	if got := s.status(207, "REPORT", s.cal, "", multiget).Body; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// Each kind of collection has its own reports.
	s.status(400, "REPORT", s.book, "", multiget)
	s.status(400, "REPORT", s.book, "", "<calendar-query/>")
	s.status(400, "REPORT", s.cal, "", "<addressbook-multiget/>")
	// The home has the collections of its kind.
	body := s.status(207, "PROPFIND", "/dav/addressbooks/a@b/", "", "").Body
	if strings.Count(body, "<d:response>") != 2 || !strings.Contains(body, s.book) || strings.Contains(body, "color") {
		t.Errorf("home %s", body)
	}
	if body := s.status(207, "PROPFIND", "/dav/addressbooks/a@b/", "Depth: 0\r\n", "").Body; strings.Count(body, "<d:response>") != 1 {
		t.Errorf("home %s", body)
	}
}

func TestReadonly(t *testing.T) {
	s := newServer(t)
	path := s.book + "x.vcf"
	s.status(201, "PUT", path, "", "BEGIN:VCARD")
	s.dav.SetReadonly(s.book, true)
	s.status(403, "PUT", path, "", "BEGIN:VCARD")
	s.status(403, "DELETE", path, "", "")
	s.status(200, "GET", path, "", "")
	if body := s.status(207, "PROPFIND", s.book, "Depth: 0\r\n", "").Body; strings.Contains(body, "<d:write/>") {
		t.Errorf("a read-only collection: %s", body)
	}
	s.dav.SetReadonly(s.book, false)
	s.status(204, "DELETE", path, "", "")
}

func TestSyncTokens(t *testing.T) {
	s := newServer(t)
	sync := func(want int, token string) string {
		t.Helper()
		return s.status(want, "REPORT", s.book, "", "<sync-collection><sync-token>"+token+"</sync-token></sync-collection>").Body
	}
	for _, name := range []string{"b", "a", "c"} { // revisions 2 to 4
		s.dav.Put(s.book+name, "BEGIN:VCARD")
	}
	s.dav.Delete(s.book + "b")             // 5
	s.dav.Delete(s.book + "c")             // 6
	s.dav.Put(s.book+"c", "BEGIN:VCARD 2") // 7
	names := func(body string) (changed, gone []string) {
		for _, response := range strings.Split(body, "<d:response>")[1:] {
			href, _, _ := strings.Cut(strings.TrimPrefix(response, "<d:href>"+s.book), "<")
			if strings.Contains(response, "404 Not Found") {
				gone = append(gone, href)
			} else {
				changed = append(changed, href)
			}
		}
		return changed, gone
	}
	for _, tt := range []struct {
		token         string
		changed, gone string
	}{
		{"", "a c", ""},
		{tokenPrefix + "0", "a c", ""}, // The first synchronisation has nothing to forget.
		{tokenPrefix + "2", "a c", "b"},
		{tokenPrefix + "5", "c", ""},
		{tokenPrefix + "7", "", ""},
	} {
		body := sync(207, tt.token)
		changed, gone := names(body)
		if strings.Join(changed, " ") != tt.changed || strings.Join(gone, " ") != tt.gone {
			t.Errorf("%q: changed %q, gone %q", tt.token, changed, gone)
		}
		if !strings.HasSuffix(body, "<d:sync-token>"+tokenPrefix+"7</d:sync-token></d:multistatus>") {
			t.Errorf("%q: %s", tt.token, body)
		}
	}
	for _, token := range []string{tokenPrefix + "8", tokenPrefix + "x", "7", "http://other/7"} {
		if body := sync(403, token); !strings.Contains(body, "<d:valid-sync-token/></d:error>") {
			t.Errorf("%q: %s", token, body)
		}
	}
	s.dav.ForgetTokens()
	sync(403, tokenPrefix+"7")
	sync(207, tokenPrefix+"8")
	s.dav.SetSyncCollection(false)
	if body := sync(403, ""); body != "" {
		t.Errorf("got %s", body)
	}
}

func TestSeed(t *testing.T) {
	users := []mailstore.User{{Email: "Alice@x", Password: "a"}, {Email: "Bob@x", Password: "b"}}
	// The evening of the 9th in São Paulo is the 10th in UTC.
	now := time.Date(2026, 3, 10, 1, 2, 3, 0, time.UTC).In(time.FixedZone("", 9*3600))
	dav := NewStore()
	Seed(dav, users, now, true)
	var all []string
	for _, slug := range []string{"trabalho", "pessoal"} {
		all = append(all, dav.List(CollectionPath("alice@x", true, slug))...)
	}
	all = append(all, dav.List(CollectionPath("alice@x", false, "contatos"))...)
	want := []string{
		"/dav/calendars/alice@x/trabalho/fornecedores.ics", "/dav/calendars/alice@x/trabalho/one-on-one.ics",
		"/dav/calendars/alice@x/trabalho/planejamento.ics", "/dav/calendars/alice@x/pessoal/aniversario.ics",
		"/dav/calendars/alice@x/pessoal/dentista.ics", "/dav/addressbooks/alice@x/contatos/emily-chen.vcf",
		"/dav/addressbooks/alice@x/contatos/mariana-costa.vcf", "/dav/addressbooks/alice@x/contatos/pedro-almeida.vcf",
		"/dav/addressbooks/alice@x/contatos/sarah-johnson.vcf",
	}
	if !slices.Equal(all, want) {
		t.Errorf("objects %q", all)
	}
	for path, parts := range map[string][]string{
		want[0]: {"PRODID:-//LowMail demo//EN\r\nBEGIN:VEVENT", "DTSTART:20260314T150000Z\r\n", "mailto:alice@x\r\n"},
		want[1]: {"DTSTART;TZID=America/Sao_Paulo:20260223T100000\r\n", "RRULE:FREQ=WEEKLY\r\n"},
		want[2]: {"DTSTAMP:20260310T010203Z\r\n", "Sao_Paulo:20260309T150000\r\n", "Sao_Paulo:20260309T160000\r\n", "SUMMARY:Reunião"},
		want[3]: {"DTSTART;VALUE=DATE:20260311\r\nDTEND;VALUE=DATE:20260312\r\n"},
		want[4]: {"END:VTIMEZONE\r\nBEGIN:VEVENT\r\n", "Sao_Paulo:20260316T090000\r\n"},
		want[5]: {"BEGIN:VCARD\r\nVERSION:3.0\r\nUID:emily-chen\r\nFN:Emily Chen\r\n", "ADR;TYPE=WORK:;;5th Avenue\\, 100;New York"},
	} {
		body, _, _ := dav.Get(path)
		for _, part := range parts {
			if !strings.Contains(body, part) {
				t.Errorf("%s has no %q: %s", path, part, body)
			}
		}
	}
	paths := func(dav *Store) string {
		var out []string
		for path := range dav.collections {
			out = append(out, path)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	const forBob = "/dav/calendars/bob@x/calendario/"
	if got := paths(dav); got != "/dav/addressbooks/alice@x/contatos/ /dav/addressbooks/bob@x/contatos/ /dav/calendars/alice@x/pessoal/ /dav/calendars/alice@x/trabalho/ "+forBob {
		t.Errorf("collections %s", got)
	}
	if len(dav.List(forBob)) != 0 {
		t.Error("Bob has no events")
	}
	empty := NewStore()
	Seed(empty, users[:1], now, false)
	if got := paths(empty); got != "/dav/addressbooks/alice@x/contatos/ /dav/calendars/alice@x/calendario/" {
		t.Errorf("collections %s", got)
	}
}

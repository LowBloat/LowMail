package testserver_test

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/testserver"
)

// davClient sends requests as Alice, over one connection.
type davClient struct {
	t        *testing.T
	http     *http.Transport
	server   *testserver.Server
	password string
}

type davAnswer struct {
	header http.Header
	body   string
}

func connectDAV(t *testing.T, server *testserver.Server) *davClient {
	c := &davClient{t: t, http: &http.Transport{}, server: server, password: "alice"}
	t.Cleanup(c.http.CloseIdleConnections)
	return c
}

// request checks the status. The header has names and values.
func (c *davClient) request(want int, method, path, body string, header ...string) davAnswer {
	c.t.Helper()
	req, err := http.NewRequestWithContext(c.t.Context(), method, "http://"+c.server.DAVAddr().String()+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	if c.password != "" {
		req.SetBasicAuth(alice, c.password)
	}
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := c.http.RoundTrip(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	if res.StatusCode != want {
		c.t.Errorf("%s %s %q: %s, want %d", method, path, header, res.Status, want)
	}
	return davAnswer{res.Header, string(text)}
}

// has checks that the body has every text.
func (a davAnswer) has(t *testing.T, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(a.body, text) {
			t.Errorf("no %q in %s", text, a.body)
		}
	}
}

func (a davAnswer) token() string {
	_, rest, _ := strings.Cut(a.body, "<d:sync-token>")
	token, _, _ := strings.Cut(rest, "<")
	return token
}

func TestDAVDiscoveryAndAuthentication(t *testing.T) {
	c := connectDAV(t, start(t))
	c.password = ""
	if r := c.request(301, "PROPFIND", "/.well-known/caldav", ""); r.header.Get("Location") != "/dav/" {
		t.Errorf("header %v", r.header)
	}
	if r := c.request(401, "PROPFIND", "/dav/", "", "Depth", "0"); !strings.HasPrefix(r.header.Get("WWW-Authenticate"), "Basic ") {
		t.Errorf("header %v", r.header)
	}
	c.password = "wrong"
	c.request(401, "PROPFIND", "/dav/", "", "Depth", "0")
	c.password = "alice"
	c.request(207, "PROPFIND", "/dav/", "", "Depth", "0").
		has(t, "<d:href>/dav/principals/alice@lowmail.test/</d:href>", "/dav/calendars/alice@lowmail.test/", "/dav/addressbooks/alice@lowmail.test/")
	// The calendars of the demo, with their colors and sync tokens.
	c.request(207, "PROPFIND", "/dav/calendars/alice@lowmail.test/", "", "Depth", "1").
		has(t, "Trabalho", "Pessoal", "#E5484DFF", `<c:comp name="VEVENT"/>`, "<d:sync-token>http://lowmail.test/sync/")
	// Those of someone else are off limits.
	c.request(403, "PROPFIND", "/dav/calendars/bob@lowmail.test/", "", "Depth", "1")
	if n := c.server.DAVRequests("PROPFIND"); n != 6 {
		t.Errorf("%d requests", n)
	}
}

func TestObjectsSyncWithTokensAndETags(t *testing.T) {
	const card = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:x\r\nFN:Ana\r\nEND:VCARD\r\n"
	server := start(t, withoutSeed)
	c := connectDAV(t, server)
	book := server.DAVCollection(alice, false, "contatos")
	path := book + "ana.vcf"
	sync := func(want int, token string) davAnswer {
		t.Helper()
		return c.request(want, "REPORT", book, `<?xml version="1.0"?><d:sync-collection xmlns:d="DAV:"><d:sync-token>`+token+
			`</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>`, "Depth", "0")
	}
	empty := sync(207, "")
	if strings.Contains(empty.body, "<d:response>") || empty.token() == "" {
		t.Errorf("the first synchronisation: %s", empty.body)
	}

	// A new card, which cannot be new twice.
	etag := c.request(201, "PUT", path, card, "If-None-Match", "*").header.Get("ETag")
	if !strings.HasPrefix(etag, `"`) {
		t.Errorf("ETag %s", etag)
	}
	c.request(412, "PUT", path, card, "If-None-Match", "*")
	c.request(415, "PUT", path, "not a card")
	changed := sync(207, empty.token())
	changed.has(t, path, etag)

	// Only the ETag of the card as it is lets it change.
	c.request(412, "PUT", path, card, "If-Match", `"0-0"`)
	etag2 := c.request(204, "PUT", path, strings.ReplaceAll(card, "Ana", "Ana Souza"), "If-Match", etag).header.Get("ETag")
	if etag2 == etag {
		t.Error("the ETag is the same")
	}
	c.request(207, "REPORT", book, `<card:addressbook-multiget xmlns:d="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav"><d:prop><d:getetag/><card:address-data/></d:prop><d:href>`+
		path+`</d:href><d:href>`+book+`gone.vcf</d:href></card:addressbook-multiget>`, "Depth", "1").
		has(t, "FN:Ana Souza", "404 Not Found")

	// The next synchronisation knows what is gone.
	c.request(412, "DELETE", path, "", "If-Match", etag)
	c.request(204, "DELETE", path, "", "If-Match", etag2)
	sync(207, changed.token()).has(t, path, "404 Not Found")

	server.DAVForgetSyncTokens()
	sync(403, changed.token()).has(t, "valid-sync-token")
	server.DAVSetSyncCollection(false)
	r := c.request(207, "PROPFIND", book, "", "Depth", "0")
	r.has(t, "getctag")
	if strings.Contains(r.body, "sync-token") {
		t.Errorf("a sync token without the report: %s", r.body)
	}
	server.DAVSetReadonly(book, true)
	c.request(403, "PUT", path, card)
}

func TestCalendarQueryFiltersByTime(t *testing.T) {
	server := start(t, withoutSeed)
	c := connectDAV(t, server)
	cal := server.DAVCollection(alice, true, "calendario")
	for uid, start := range map[string]string{"old": "20200101T100000Z", "new": "20300101T100000Z"} {
		if _, ok := server.DAVPut(cal+uid+".ics", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:"+uid+"\r\nDTSTART:"+start+"\r\nDTEND:"+start+
			"\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"); !ok {
			t.Fatal("there is no calendar")
		}
	}
	r := c.request(207, "REPORT", cal, `<c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:getetag/></d:prop><c:filter><c:comp-filter name="VCALENDAR">`+
		`<c:comp-filter name="VEVENT"><c:time-range start="20291201T000000Z" end="20300201T000000Z"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`, "Depth", "1")
	r.has(t, "new.ics")
	if strings.Contains(r.body, "old.ics") {
		t.Errorf("got %s", r.body)
	}
	r = c.request(200, "GET", cal+"new.ics", "")
	r.has(t, "UID:new")
	if body, etag, ok := server.DAVGet(cal + "new.ics"); !ok || body != r.body || etag == "" || r.header.Get("ETag") != etag {
		t.Errorf("DAVGet: %q, %s, %t", body, etag, ok)
	}
	if !server.DAVDelete(cal+"old.ics") || !slices.Equal(server.DAVList(cal), []string{cal + "new.ics"}) {
		t.Errorf("DAVList: %q", server.DAVList(cal))
	}
	other := server.DAVAddCollection(alice, true, "outro", "Outro")
	c.request(207, "PROPFIND", other, "", "Depth", "0").has(t, "<d:displayname>Outro</d:displayname>")
}

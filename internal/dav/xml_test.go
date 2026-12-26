package dav

import (
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

func TestMultistatusWithAnyPrefix(t *testing.T) {
	m, err := parseMultistatus(`<?xml version="1.0"?>
<multistatus xmlns="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:x="http://calendarserver.org/ns/">
  <response>
    <href>/dav/calendars/alice/home/</href>
    <propstat>
      <prop>
        <resourcetype><collection/><C:calendar/></resourcetype>
        <displayname>Casa &amp; trabalho</displayname>
        <x:getctag>"42"</x:getctag>
      </prop>
      <status>HTTP/1.1 200 OK</status>
    </propstat>
    <propstat>
      <prop><sync-token/></prop>
      <status>HTTP/1.1 404 Not Found</status>
    </propstat>
  </response>
  <response>
    <href>/dav/calendars/alice/home/gone.ics</href>
    <status>HTTP/1.1 404 Not Found</status>
  </response>
  <response><status>HTTP/1.1 200 OK</status></response>
  <sync-token>http://example.com/sync/7</sync-token>
</multistatus>`)
	if err != nil {
		t.Fatal(err)
	}
	if m.syncToken != "http://example.com/sync/7" || len(m.responses) != 2 {
		t.Fatalf("%q, %d responses", m.syncToken, len(m.responses))
	}
	first := m.responses[0]
	if !first.isType(nsDAV, "collection") || !first.isType(nsCalDAV, "calendar") || first.isType(nsCardDAV, "addressbook") || first.status != 0 {
		t.Fatalf("%+v", first)
	}
	if name, tag := first.prop(nsDAV, "displayname").value(), first.prop(nsCS, "getctag").value(); name != "Casa & trabalho" || tag != `"42"` {
		t.Fatalf("%q, %q", name, tag)
	}
	if first.prop(nsDAV, "sync-token") != nil {
		t.Fatal("a property that was not found")
	}
	if m.responses[1].status != 404 || m.responses[1].etag() != "" {
		t.Fatalf("%+v", m.responses[1])
	}
}

// objectText is what a multiget answer with this property content gives.
func objectText(t *testing.T, content string) (data, etag string) {
	t.Helper()
	m, err := parseMultistatus(`<d:multistatus xmlns:d="DAV:" xmlns:cal="urn:ietf:params:xml:ns:caldav"><d:response><d:href>/a.ics</d:href><d:propstat><d:prop>` +
		content + `</d:prop></d:propstat></d:response></d:multistatus>`)
	if err != nil {
		t.Fatal(err)
	}
	if e := m.responses[0].prop(nsCalDAV, "calendar-data"); e != nil {
		data = e.text
	}
	return data, m.responses[0].etag()
}

func TestTextOfProperties(t *testing.T) {
	data, etag := objectText(t, "<cal:calendar-data><![CDATA[BEGIN:VCALENDAR\nEND:VCALENDAR\n]]></cal:calendar-data><d:getetag> &quot;1&#45;2&quot; </d:getetag>")
	if data != "BEGIN:VCALENDAR\nEND:VCALENDAR\n" || etag != `"1-2"` {
		t.Fatalf("%q, %q", data, etag)
	}
	for in, want := range map[string]string{
		"a&#13;\nb":                         "a\r\nb",
		"a&#xD;&#10;b":                      "a\r\nb",
		"a<!-- no -->b<![CDATA[<c>&amp;]]>": "ab<c>&amp;",
		"caf&eacute; &lt;x&gt;":             "café <x>",
		// What XML cannot hold, from other programs' texts.
		"a\x01b\x0bc\x00d\ufffe":                     "abcd",
		"a&#1;b&#x0B;c&#0;d":                         "abcd",
		"&#xD800;&#x110000;&#99999999999999999999;x": "x",
	} {
		if got, _ := objectText(t, "<cal:calendar-data>"+in+"</cal:calendar-data>"); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	// A declaration that no longer holds for the decoded text.
	for _, head := range []string{"\ufeff", "\r\n ", `<?xml version="1.1" encoding="iso-8859-1"?>`, "<!DOCTYPE html>"} {
		if _, err := parseMultistatus(head + `<multistatus xmlns="DAV:"/>`); err != nil {
			t.Errorf("%q: %v", head, err)
		}
	}
}

func TestStatusLines(t *testing.T) {
	for line, want := range map[string]int{
		"HTTP/1.1 207 Multi-Status": 207, " HTTP/1.1\t404\n": 404, "HTTP/1.1": 0, "HTTP/1.1 OK": 0, "HTTP/1.1 -200 OK": 0,
		"HTTP/1.1 99999 No": 0, "HTTP/1.1 99999999999999999999 No": 0, "": 0,
	} {
		if got := statusCode(line); got != want {
			t.Errorf("%q: %d, want %d", line, got, want)
		}
	}
}

func TestOtherDocuments(t *testing.T) {
	for _, text := range []string{
		"", "   ", "not xml at all <", "<html><body>Login</body></html>", "<html><p>a<br>b</p></html>",
		`<multistatus xmlns="DAV:">`, `<multistatus xmlns="DAV:"></response></multistatus>`,
		"<multistatus/>", `<multistatus xmlns="http://example.com/"/>`, `<?xml version="1.0"`,
	} {
		_, err := parseMultistatus(text)
		wantError(t, err, apperr.Server, "")
	}
}

func TestHostileXML(t *testing.T) {
	begin := time.Now()
	entities := `<!DOCTYPE m [<!ENTITY a "aaaaaaaaaa"><!ENTITY b "&a;&a;&a;&a;&a;&a;&a;&a;&a;&a;"><!ENTITY f SYSTEM "file:///C:/Windows/win.ini">]>`
	for name, text := range map[string]string{
		"entity":          entities + `<m xmlns="DAV:">&b;</m>`,
		"external entity": entities + `<m xmlns="DAV:">&f;</m>`,
		"in an attribute": entities + `<m xmlns="DAV:" a="&b;"/>`,
		"depth":           strings.Repeat("<a>", 5_000_000),
		"one too deep":    strings.Repeat("<a>", maxDepth+1) + strings.Repeat("</a>", maxDepth+1),
		"elements":        "<a>" + strings.Repeat("<b/>", maxElements) + "</a>",
	} {
		_, err := parseXML(text)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		wantError(t, err, apperr.Server, "")
	}
	if _, err := parseXML(strings.Repeat("<a>", maxDepth) + strings.Repeat("</a>", maxDepth)); err != nil {
		t.Error(err)
	}
	// Text in a great many pieces.
	e, err := parseXML("<a>" + strings.Repeat("x<!---->", 1<<20) + "</a>")
	if err != nil || len(e.text) != 1<<20 {
		t.Errorf("%v", err)
	}
	if spent := time.Since(begin); spent > 20*time.Second {
		t.Fatalf("took %v", spent)
	}
}

func TestRequestBodies(t *testing.T) {
	const odd = `/book/a&b<"'>.vcf`
	for _, body := range []string{multiget(false, []string{odd}), multiget(true, []string{odd}), syncCollection(odd), propfind("d:getetag", "cs:getctag"), calendarQuery("20260101T000000Z", "20270101T000000Z")} {
		root, err := parseXML(body)
		if err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		if href, ok := root.href(); ok && href != odd {
			t.Errorf("%q", href)
		}
		if e := root.child(nsDAV, "sync-token"); e != nil && e.value() != odd {
			t.Errorf("%q", e.value())
		}
	}
	if !strings.Contains(syncCollection(""), "<d:sync-token></d:sync-token>") {
		t.Error("the first sync needs an empty token")
	}
}

func TestCollectionProperties(t *testing.T) {
	r := func(props string) *response {
		m, err := parseMultistatus(`<multistatus xmlns="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:I="http://apple.com/ns/ical/"><response><href>/</href><propstat><prop>` + props + `</prop></propstat></response></multistatus>`)
		if err != nil {
			t.Fatal(err)
		}
		return m.responses[0]
	}
	for color, want := range map[string]string{"#3E63DDFF": "#3e63dd", "#3e63dd": "#3e63dd", "red": "", "#12345": "", "#12345g": "", "#+12345": "", "": "", "<x/>": ""} {
		if got := model.Str(colorOf(r("<I:calendar-color>" + color + "</I:calendar-color>"))); got != want {
			t.Errorf("%s: %s", color, got)
		}
	}
	for props, want := range map[string]bool{
		"":                              false,
		"<current-user-privilege-set/>": true,
		"<current-user-privilege-set><privilege><read/></privilege><privilege><write-properties/></privilege></current-user-privilege-set>": true,
		"<current-user-privilege-set><privilege><read/></privilege><privilege><bind/></privilege></current-user-privilege-set>":             false,
	} {
		if got := readOnly(r(props)); got != want {
			t.Errorf("%s: read-only %v", props, got)
		}
	}
	for props, want := range map[string]bool{
		"":                                      true,
		"<C:supported-calendar-component-set/>": true,
		`<C:supported-calendar-component-set><C:comp name="vevent"/></C:supported-calendar-component-set>`: true,
		`<C:supported-calendar-component-set><C:comp name="VTODO"/></C:supported-calendar-component-set>`:  false,
	} {
		if got := holdsEvents(r(props)); got != want {
			t.Errorf("%s: events %v", props, got)
		}
	}
}

func FuzzXML(f *testing.F) {
	f.Add(`<multistatus xmlns="DAV:"><response><href>/a</href><propstat><prop><getetag>"1"</getetag></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
	f.Add("<?xml version=\"1.0\"?><!DOCTYPE a><a>&#x1;&eacute;<![CDATA[x]]></a>")
	f.Fuzz(func(t *testing.T, text string) {
		m, err := parseMultistatus(text)
		if err != nil {
			return
		}
		for _, r := range m.responses {
			readOnly(r)
			holdsEvents(r)
			colorOf(r)
			r.prop(nsDAV, "current-user-principal").href()
		}
	})
}

package dav

import (
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// The namespaces of WebDAV and its extensions. Answers are read into a small
// tree with namespaces resolved (servers use any prefix, or none).
const (
	nsDAV     = "DAV:"
	nsCalDAV  = "urn:ietf:params:xml:ns:caldav"
	nsCardDAV = "urn:ietf:params:xml:ns:carddav"
	// nsCS has getctag (CalendarServer), the collection tag before RFC 6578.
	nsCS = "http://calendarserver.org/ns/"
	// nsApple has calendar-color.
	nsApple = "http://apple.com/ns/ical/"
)

const (
	// maxDepth is the deepest nesting read; multistatus answers need about 8.
	maxDepth = 64
	// maxElements is the most elements read from one answer.
	maxElements = 500_000
)

type element struct {
	name     xml.Name
	attrs    []xml.Attr
	children []*element
	// text is the character data directly inside, not trimmed.
	text string
}

func (e *element) is(space, name string) bool {
	return e.name.Local == name && e.name.Space == space
}

// child is the first one with this name, nil when there is none.
func (e *element) child(space, name string) *element {
	for _, c := range e.children {
		if c.is(space, name) {
			return c
		}
	}
	return nil
}

// value is the trimmed text; "" for a nil element.
func (e *element) value() string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.text)
}

func (e *element) attr(name string) string {
	for _, a := range e.attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// href is the first DAV:href inside a property, at any depth; false when it
// has none, also for a nil element.
func (e *element) href() (string, bool) {
	if e == nil {
		return "", false
	}
	if e.is(nsDAV, "href") {
		return e.value(), true
	}
	for _, c := range e.children {
		if href, ok := c.href(); ok {
			return href, true
		}
	}
	return "", false
}

// parseXML reads a document into its root element. encoding/xml expands no
// entities but the predefined ones and HTML's, and reads nothing from
// elsewhere: a DOCTYPE does nothing.
func parseXML(text string) (*element, error) {
	bad := func(err error) error {
		return apperr.NewServer("The calendar and contacts server sent an answer LowMail cannot read.").WithDetail(err.Error())
	}
	d := xml.NewDecoder(strings.NewReader(readable(text)))
	d.Entity = xml.HTMLEntity
	// An element while it is open: its text comes in any number of pieces.
	type open struct {
		*element
		text []byte
	}
	var stack []open
	count := 0
	for {
		token, err := d.Token()
		if err == io.EOF {
			return nil, bad(errors.New("no root element"))
		}
		if err != nil {
			return nil, bad(err)
		}
		last := len(stack) - 1
		switch t := token.(type) {
		case xml.StartElement:
			if count++; count > maxElements || len(stack) == maxDepth {
				return nil, bad(errors.New("too large or too deep"))
			}
			e := &element{name: t.Name, attrs: t.Attr}
			if last >= 0 {
				stack[last].children = append(stack[last].children, e)
			}
			stack = append(stack, open{element: e})
		case xml.EndElement:
			// The decoder only gives the ones that match a start.
			stack[last].element.text = string(stack[last].text)
			if last == 0 {
				return stack[0].element, nil
			}
			stack = stack[:last]
		case xml.CharData:
			if last >= 0 {
				stack[last].text = append(stack[last].text, t...)
			}
		}
	}
}

var charRef = regexp.MustCompile(`&#(?:x[0-9A-Fa-f]+|[0-9]+);`)

// readable makes text that encoding/xml accepts. It has been decoded, so the
// XML declaration goes (another version or encoding in it would be an
// error), and so do control characters, which XML cannot hold: events copied
// from other programs have them, and one must not keep a whole calendar from
// being read.
func readable(text string) string {
	text = strings.TrimSpace(strings.TrimPrefix(text, "\uFEFF"))
	if strings.HasPrefix(text, "<?xml") {
		_, text, _ = strings.Cut(text, "?>")
	}
	text = strings.Map(func(r rune) rune {
		if !inXML(r) {
			return -1
		}
		return r
	}, text)
	if !strings.Contains(text, "&#") {
		return text
	}
	return charRef.ReplaceAllStringFunc(text, func(ref string) string {
		digits, base := ref[2:len(ref)-1], 10
		if digits[0] == 'x' {
			digits, base = digits[1:], 16
		}
		if n, err := strconv.ParseInt(digits, base, 32); err != nil || !inXML(rune(n)) {
			return ""
		}
		return ref
	})
}

// inXML reports the characters of XML 1.0.
func inXML(r rune) bool {
	return r == '\t' || r == '\n' || r == '\r' || r >= ' ' && r < 0xD800 || r >= 0xE000 && r < 0xFFFE || r >= 0x10000 && r <= 0x10FFFF
}

// response is one DAV:response of a multistatus answer.
type response struct {
	href string
	// status is the response's own (404 for a member that is gone, in a
	// sync-collection report), 0 when it has none.
	status int
	// props are the properties found with a 2xx status.
	props []*element
}

func isOK(status int) bool { return status/100 == 2 }

// prop is nil when the property is missing.
func (r *response) prop(space, name string) *element {
	for _, p := range r.props {
		if p.is(space, name) {
			return p
		}
	}
	return nil
}

func (r *response) etag() string { return r.prop(nsDAV, "getetag").value() }

func (r *response) isType(space, name string) bool {
	t := r.prop(nsDAV, "resourcetype")
	return t != nil && t.child(space, name) != nil
}

// statusCode of "HTTP/1.1 404 Not Found"; 0 when there is none.
func statusCode(line string) int {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	code, err := strconv.ParseUint(fields[1], 10, 16)
	if err != nil {
		return 0
	}
	return int(code)
}

type multistatus struct {
	responses []*response
	// syncToken is the new one after a sync-collection report.
	syncToken string
}

func parseMultistatus(text string) (*multistatus, error) {
	root, err := parseXML(text)
	if err != nil {
		return nil, err
	}
	if !root.is(nsDAV, "multistatus") {
		return nil, apperr.NewServer("The calendar and contacts server sent an unexpected answer.").WithDetail("root " + root.name.Local)
	}
	out := &multistatus{syncToken: root.child(nsDAV, "sync-token").value()}
	for _, e := range root.children {
		href := e.child(nsDAV, "href")
		if !e.is(nsDAV, "response") || href == nil {
			continue
		}
		r := &response{href: href.value(), status: statusCode(e.child(nsDAV, "status").value())}
		for _, found := range e.children {
			if !found.is(nsDAV, "propstat") {
				continue
			}
			status := statusCode(found.child(nsDAV, "status").value())
			if prop := found.child(nsDAV, "prop"); prop != nil && (status == 0 || isOK(status)) {
				r.props = append(r.props, prop.children...)
			}
		}
		out.responses = append(out.responses, r)
	}
	return out, nil
}

// ---- request bodies --------------------------------------------------------

var xmlEscapes = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

// request is a body whose root element (with one of the prefixes) has this
// content.
func request(root, content string) string {
	return `<?xml version="1.0" encoding="utf-8"?><` + root +
		` xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:card="urn:ietf:params:xml:ns:carddav"` +
		` xmlns:cs="http://calendarserver.org/ns/" xmlns:ic="http://apple.com/ns/ical/">` +
		content + "</" + root + ">"
}

// propfind asks for properties (with their prefix: d:getetag).
func propfind(props ...string) string {
	return request("d:propfind", "<d:prop><"+strings.Join(props, "/><")+"/></d:prop>")
}

// syncCollection asks for what changed since token (RFC 6578).
func syncCollection(token string) string {
	return request("d:sync-collection", "<d:sync-token>"+xmlEscapes.Replace(token)+
		"</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop>")
}

// multiget asks for the objects at hrefs with their data.
func multiget(calendar bool, hrefs []string) string {
	root, data := "card:addressbook-multiget", "card:address-data"
	if calendar {
		root, data = "c:calendar-multiget", "c:calendar-data"
	}
	var list strings.Builder
	for _, href := range hrefs {
		list.WriteString("<d:href>" + xmlEscapes.Replace(href) + "</d:href>")
	}
	return request(root, "<d:prop><d:getetag/><"+data+"/></d:prop>"+list.String())
}

// calendarQuery asks for the ETags of the events overlapping a range (times
// in UTC, 20260101T000000Z).
func calendarQuery(start, end string) string {
	return request("c:calendar-query", `<d:prop><d:getetag/></d:prop><c:filter><c:comp-filter name="VCALENDAR">`+
		`<c:comp-filter name="VEVENT"><c:time-range start="`+start+`" end="`+end+`"/></c:comp-filter></c:comp-filter></c:filter>`)
}

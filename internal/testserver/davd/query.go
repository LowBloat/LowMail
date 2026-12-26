package davd

import (
	"encoding/xml"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/httpwire"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// query is what the body of a REPORT asks for.
type query struct {
	// root is the name of the report, without its namespace.
	root string
	// hrefs are the objects of a multiget, without escapes.
	hrefs []string
	// token is the sync token, "" for the first synchronisation.
	token string
	// start and end are the time range; a zero time is open.
	start, end time.Time
	// data asks for the objects themselves.
	data bool
}

// readQuery takes what it can read, up to the first error in the XML.
func readQuery(body string) query {
	var q query
	decoder := xml.NewDecoder(strings.NewReader(body))
	element, text := "", ""
	for {
		token, err := decoder.Token()
		if err != nil {
			return q
		}
		switch token := token.(type) {
		case xml.StartElement:
			element, text = token.Name.Local, ""
			if q.root == "" {
				q.root = element
			}
			switch element {
			case "calendar-data", "address-data":
				q.data = true
			case "time-range":
				for _, attr := range token.Attr {
					switch attr.Name.Local {
					case "start":
						q.start = parseTime(attr.Value)
					case "end":
						q.end = parseTime(attr.Value)
					}
				}
			}
		case xml.CharData:
			text += string(token)
		case xml.EndElement:
			text = strings.TrimSpace(text)
			switch {
			case element == "href" && text != "":
				q.hrefs = append(q.hrefs, httpwire.Unescape(text))
			case element == "sync-token":
				q.token = text
			}
			element, text = "", ""
		}
	}
}

// parseTime reads "20260101T100000Z", "20260101T100000" or "20260101", all as
// UTC. The time is zero when it is none of them.
func parseTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if len(value) >= 15 {
		if t, err := time.Parse("20060102 150405", value[:8]+" "+value[9:15]); err == nil {
			return t
		}
	}
	day, _ := time.Parse("20060102", value[:min(8, len(value))])
	return day
}

// inRange says whether a calendar object may have an event in the time range.
// That is a rough answer: there is a day of margin for the time zones, an
// event that repeats does so for ever, and what counts is the first DTSTART
// and DTEND of the object, be it of a time zone.
func inRange(body string, start, end time.Time) bool {
	first := parseTime(property(body, "DTSTART"))
	if first.IsZero() {
		return true
	}
	const day = 24 * time.Hour
	last := parseTime(property(body, "DTEND"))
	if last.IsZero() {
		last = first.Add(day)
	}
	repeats := property(body, "RRULE") != "" || property(body, "RDATE") != ""
	return (start.IsZero() || repeats || last.Add(day).After(start)) && (end.IsZero() || first.Add(-day).Before(end))
}

// property is the value of the first property with the name, "" when there is
// none.
func property(body, name string) string {
	for line := range strings.Lines(body) {
		left, value, ok := strings.Cut(line, ":")
		left, _, _ = strings.Cut(left, ";")
		if ok && wire.EqualFold(left, name) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

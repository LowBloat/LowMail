package imapd

import (
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

const nestedMessage = "Subject: outer\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
	"--b\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nhello\r\n" +
	"--b\r\nContent-Type: application/pdf; name=\"x.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\nAAAA\r\n" +
	"--b\r\nContent-Type: message/rfc822\r\n\r\nSubject: inner\r\nX-Tag: 1\r\nContent-Type: multipart/alternative; boundary=c\r\n\r\n" +
	"--c\r\n\r\nfirst\r\n--c\r\nContent-Type: text/html\r\n\r\n<p>\r\n--c--\r\n" +
	"--b\r\nContent-Type: message/rfc822\r\n\r\nSubject: plain\r\n\r\ntext\r\n" +
	"--b--\r\n"

func testMessage(raw string, flags ...string) mailstore.Message {
	return mailstore.Message{
		UID: 10, Flags: flags, ModSeq: 7, Data: mailstore.NewMessageData([]byte(raw)),
		InternalDate: time.Date(2025, 10, 7, 10, 0, 0, 0, time.FixedZone("", -3*3600)),
	}
}

// fetched is the response to FETCH with the items.
func fetched(t *testing.T, items string, m mailstore.Message) string {
	t.Helper()
	p := wire.NewParser([]byte(items))
	list, err := parseFetchItems(p)
	if err != nil {
		t.Fatalf("%s: %v", items, err)
	}
	if err := p.End(); err != nil {
		t.Fatalf("%s: %v", items, err)
	}
	return string(appendFetch(nil, 1, list, m))
}

func TestFetchItems(t *testing.T) {
	m := testMessage("Subject: Hi\r\nX: 1\r\n\r\nbody\r\n", `\Seen`)
	m.Recent = true
	date, envelope := `INTERNALDATE "07-Oct-2025 10:00:00 -0300"`, `ENVELOPE (NIL "Hi" NIL NIL NIL NIL NIL NIL NIL NIL)`
	body := `BODY ("TEXT" "PLAIN" ("CHARSET" "us-ascii") NIL NIL "7BIT" 6 1)`
	fast := `FLAGS (\Seen \Recent) ` + date + ` RFC822.SIZE 27`
	for items, want := range map[string]string{
		"fast":                                   fast,
		"ALL":                                    fast + " " + envelope,
		"FULL":                                   fast + " " + envelope + " " + body,
		"UID":                                    "UID 10",
		"( uid  ModSeq )":                        "UID 10 MODSEQ (7)",
		"BODYSTRUCTURE":                          strings.TrimSuffix(strings.Replace(body, "BODY", "BODYSTRUCTURE", 1), ")") + " NIL NIL NIL NIL)",
		"RFC822.HEADER":                          "RFC822.HEADER {21}\r\nSubject: Hi\r\nX: 1\r\n\r\n",
		"RFC822.TEXT":                            "RFC822.TEXT {6}\r\nbody\r\n",
		"RFC822":                                 "RFC822 {27}\r\nSubject: Hi\r\nX: 1\r\n\r\nbody\r\n",
		"BODY[]<2.3>":                            "BODY[]<2> {3}\r\nbje",
		"BODY[text]<4.99>":                       "BODY[TEXT]<4> {2}\r\n\r\n",
		"BODY.PEEK[TEXT]<99.1>":                  "BODY[TEXT]<99> {0}\r\n",
		"BODY.PEEK[TEXT]<4294967295.4294967295>": "BODY[TEXT]<4294967295> {0}\r\n",
		"BODY[HEADER.FIELDS (x \"A b\" {0}\r\n)]":  "BODY[HEADER.FIELDS (x \"A b\" \"\")] {8}\r\nX: 1\r\n\r\n",
		"BODY[header.fields.not (x)]":              "BODY[HEADER.FIELDS.NOT (x)] {15}\r\nSubject: Hi\r\n\r\n",
		"BODY.PEEK[HEADER.FIELDS ( From Subject)]": "BODY[HEADER.FIELDS (From Subject)] {15}\r\nSubject: Hi\r\n\r\n",
		"BODY[HEADER.FIELDS ()]":                   "BODY[HEADER.FIELDS ()] {2}\r\n\r\n",
	} {
		if got := fetched(t, items, m); got != "* 1 FETCH ("+want+")\r\n" {
			t.Errorf("%s:\n got %q\nwant %q", items, got, want)
		}
	}
}

func TestFetchItemErrors(t *testing.T) {
	for items, want := range map[string]string{
		"":                        "expected fetch attribute",
		"[]":                      "expected fetch attribute",
		"()":                      "empty fetch list",
		"(UID":                    "unterminated fetch list",
		"(FAST)":                  "unsupported fetch attribute FAST",
		"BODY.PEEK":               "unsupported fetch attribute BODY.PEEK",
		"RFC822.PEEK":             "unsupported fetch attribute RFC822.PEEK",
		"BODY[0]":                 "section parts start at 1",
		"BODY[1.0]":               "section parts start at 1",
		"BODY[99999999999]":       "expected number",
		"BODY[MIME]":              "invalid section MIME",
		"BODY[1.]":                "invalid section ",
		"BODY[9.9.9.HEADERX]":     "invalid section HEADERX",
		"BODY[1":                  "expected '.'",
		"BODY[TEXT":               "expected ']'",
		"BODY[HEADER.FIELDS]":     "expected space",
		"BODY[HEADER.FIELDS X]":   "expected '('",
		"BODY[HEADER.FIELDS (X":   "unterminated header list",
		"BODY[]<5>":               "expected '.'",
		"BODY[]<0.99999999999>":   "expected number",
		"BODY[]<0.1":              "expected '>'",
		"BODY[HEADER.FIELDS (%)]": "expected astring",
	} {
		if got, err := parseFetchItems(wire.NewParser([]byte(items))); err == nil || err.Error() != want {
			t.Errorf("%q: %+v, %v, want %q", items, got, err, want)
		}
	}
}

func TestSections(t *testing.T) {
	for section, want := range map[string]string{
		"1":                             "hello",
		"1.MIME":                        "Content-Type: text/plain; charset=utf-8\r\n\r\n",
		"1.1":                           "hello",
		"1.HEADER":                      "",
		"2":                             "AAAA",
		"3.HEADER":                      "Subject: inner\r\nX-Tag: 1\r\nContent-Type: multipart/alternative; boundary=c\r\n\r\n",
		"3.HEADER.FIELDS (X-TAG)":       "X-Tag: 1\r\n\r\n",
		"3.1":                           "first",
		"3.2.MIME":                      "Content-Type: text/html\r\n\r\n",
		"3.3":                           "",
		"4.TEXT":                        "text",
		"4.1":                           "text",
		"4.2":                           "",
		"4.1.1":                         "text",
		"5":                             "",
		"4294967295":                    "",
		"7.3":                           "",
		"HEADER.FIELDS (Subject X-Tag)": "Subject: outer\r\n\r\n",
	} {
		p := wire.NewParser([]byte("[" + section + "]"))
		s, err := parseSection(p)
		if err != nil {
			t.Fatalf("%s: %v", section, err)
		}
		if s.String() != section {
			t.Errorf("%s comes back as %s", section, s)
		}
		if got := string(s.extract(mailstore.NewMessageData([]byte(nestedMessage)))); got != want {
			t.Errorf("%s: %q, want %q", section, got, want)
		}
	}
	// The whole part 1 of a message with one part is its text.
	if s := (section{path: []uint32{1}}); string(s.extract(mailstore.NewMessageData([]byte("Subject: x\r\n\r\nbody")))) != "body" {
		t.Error("part 1 of a simple message")
	}
	if s := (section{path: []uint32{1}}); len(s.extract(mailstore.NewMessageData(nil))) != 0 {
		t.Error("part 1 of nothing")
	}
	// The last field may end the message.
	if got := string(filterHeader([]byte("A: 1\nB: 2"), []string{"b"}, false)); got != "B: 2\r\n\r\n" {
		t.Errorf("%q", got)
	}
}

func TestSetsSeen(t *testing.T) {
	for items, want := range map[string]bool{
		"BODY[]": true, "BODY[1.MIME]": true, "BODY.PEEK[]": false, "RFC822": true, "RFC822.TEXT": true,
		"RFC822.HEADER": false, "BODY": false, "BODYSTRUCTURE": false, "FLAGS": false,
	} {
		list, err := parseFetchItems(wire.NewParser([]byte(items)))
		if err != nil || list[0].setsSeen() != want {
			t.Errorf("%s: %v, %v", items, list, err)
		}
	}
}

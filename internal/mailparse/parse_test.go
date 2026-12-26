package mailparse

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// crlf makes the line breaks of a message those of the network.
func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

func mustParse(t *testing.T, raw string) *Message {
	t.Helper()
	m, ok := Parse([]byte(raw))
	if !ok {
		t.Fatalf("no message in %.200q", raw)
	}
	return m
}

func ids(parts []*Part) []int {
	var out []int
	for _, p := range parts {
		out = append(out, p.ID())
	}
	return out
}

// outline writes the tree of a message as "mixed(text html*[...])".
func outline(m *Message) string {
	var part func(p *Part) string
	part = func(p *Part) string {
		name := [...]string{"text", "html", "binary", "inline", "multipart", "message"}[p.Kind()]
		for i, c := range p.Children() {
			sep := " "
			if i == 0 {
				sep = "("
			}
			name += sep + part(c)
		}
		if len(p.Children()) > 0 {
			name += ")"
		}
		if p.Nested() != nil {
			name += "[" + part(p.Nested().Root()) + "]"
		}
		return name
	}
	return part(m.Root())
}

const sample = `From: =?UTF-8?Q?Jo=C3=A3o_Silva?= <joao@example.com>
To: Ana <ana@example.com>, bob@example.com
Subject: =?ISO-8859-1?Q?Relat=F3rio?= mensal
Date: Mon, 2 Mar 2026 10:00:00 -0300
Message-ID: <abc@example.com>
In-Reply-To: <b@example.com>
References: <a@example.com>
 <b@example.com>
Content-Type: multipart/mixed; boundary="b1"

preamble
--b1
Content-Type: multipart/related; boundary="b2"

--b2
Content-Type: text/html; charset=utf-8

<p>Olá <img src="cid:logo@x"></p>
--b2
Content-Type: image/png
Content-ID: <logo@x>
Content-Transfer-Encoding: base64

iVBORw0KGgo=
--b2--
between
--b1
Content-Type: application/pdf; name="wrong.pdf"
Content-Disposition: attachment; filename="relatório.pdf"
Content-Transfer-Encoding: base64

JVBERi0xLjQK
--b1--
epilogue
`

func TestParseSample(t *testing.T) {
	m := mustParse(t, crlf(sample))
	if got, want := outline(m), "multipart(multipart(html inline) binary)"; got != want {
		t.Fatalf("outline %s, want %s", got, want)
	}
	h := m.Headers()
	if h.Subject() != "Relatório mensal" || h.MessageID() != "abc@example.com" {
		t.Errorf("subject %q, id %q", h.Subject(), h.MessageID())
	}
	if date, ok := h.Date(); !ok || date.UnixMilli() != 1_772_456_400_000 {
		t.Errorf("date %+v, %v", date, ok)
	}
	if want := (AddressList{box("João Silva", "joao@example.com")}); !reflect.DeepEqual(h.From(), want) {
		t.Errorf("from %+v", h.From())
	}
	if len(h.To()) != 2 || h.Cc() != nil || h.Bcc() != nil || h.ReplyTo() != nil {
		t.Errorf("recipients %+v", h.To())
	}
	if !reflect.DeepEqual(h.InReplyTo(), []string{"b@example.com"}) ||
		!reflect.DeepEqual(h.References(), []string{"a@example.com", "b@example.com"}) {
		t.Errorf("ids %q %q", h.InReplyTo(), h.References())
	}

	if got := fmt.Sprint(ids(m.HTMLBody()), ids(m.TextBody()), ids(m.Attachments()), ids(m.Parts())); got != "[2] [2] [3 4] [0 1 2 3 4]" {
		t.Errorf("lists %s", got)
	}
	html, image, pdf := m.Part(2), m.Part(3), m.Part(4)
	if text, ok := html.Text(); !ok || text != `<p>Olá <img src="cid:logo@x"></p>` {
		t.Errorf("html %q", text)
	}
	if text, ok := m.FirstText(); !ok || text != "Olá\n" {
		t.Errorf("first text %q", text)
	}
	if image.ContentID() != "logo@x" || image.ContentType().String() != "image/png" || image.DecodedLen() != 8 ||
		image.Encoding() != EncodingBase64 || image.FileName() != "" {
		t.Errorf("image %+v", image)
	}
	if _, ok := image.Text(); ok {
		t.Error("an image has text")
	}
	if pdf.FileName() != "relatório.pdf" || string(pdf.Decoded()) != "%PDF-1.4\n" || pdf.Disposition().Type != "attachment" {
		t.Errorf("pdf %q %q", pdf.FileName(), pdf.Decoded())
	}
	if pdf.Parent() != m.Root() || image.Parent() != m.Part(1) || m.Root().Parent() != nil || pdf.Message() != m {
		t.Error("the tree is wrong")
	}
	if html.InTextBody() != true || image.IsAttachment() != true || pdf.InHTMLBody() {
		t.Error("the roles are wrong")
	}
	if m.Part(-1) != nil || m.Part(5) != nil {
		t.Error("parts that do not exist")
	}
}

// What goes in the bodies and what is an attachment, by RFC 8621 section
// 4.1.4 with the repairs that mail in the wild needs.
func TestStructure(t *testing.T) {
	multi := func(kind string, parts ...string) string {
		boundary := "b" + fmt.Sprint(len(kind), strings.Count(strings.Join(parts, ""), "--"))
		boundary = strings.ReplaceAll(boundary, " ", "x")
		s := "Content-Type: multipart/" + kind + "; boundary=" + boundary + "\n\n"
		for _, p := range parts {
			s += "--" + boundary + "\n" + p + "\n"
		}
		return s + "--" + boundary + "--\n"
	}
	plain := "Content-Type: text/plain\n\nplain"
	html := "Content-Type: text/html\n\n<b>html</b>"
	image := "Content-Type: image/png\n\nPNG"
	file := "Content-Type: application/zip\nContent-Disposition: attachment; filename=a.zip\n\nPK"
	calendar := "Content-Type: text/calendar\n\nBEGIN:VCALENDAR"
	named := "Content-Type: text/plain; name=notes.txt\n\nnotes"
	attached := "Content-Type: text/plain\nContent-Disposition: attachment\n\nnotes"
	message := "Content-Type: message/rfc822\n\nSubject: inner\n\ninner"

	for _, tt := range []struct {
		name, raw, outline, lists string
	}{
		{"plain", plain, "text", "[0] [0] []"},
		{"html", html, "html", "[0] [0] []"},
		{"no type", "Subject: a\n\nbody", "text", "[0] [0] []"},
		{"only a file", file, "binary", "[] [] [0]"},
		{"only an image", image, "binary", "[0] [0] []"},
		{"alternative", multi("alternative", plain, html), "multipart(text html)", "[1] [2] []"},
		{"alternative without text", multi("alternative", html), "multipart(html)", "[1] [1] []"},
		{"alternative without html", multi("alternative", plain, calendar), "multipart(text text)", "[1] [1] [2]"},
		{"mixed", multi("mixed", plain, file), "multipart(text binary)", "[1] [1] [2]"},
		{"two texts", multi("mixed", plain, html), "multipart(text html)", "[1 2] [1 2] []"},
		{"named text", multi("mixed", plain, named, attached), "multipart(text text text)", "[1] [1] [2 3]"},
		{"image in the text", multi("mixed", plain, image, plain), "multipart(text binary text)", "[1 2 3] [1 2 3] []"},
		{"related", multi("related", html, image), "multipart(html inline)", "[1] [1] [2]"},
		{"all of them", multi("mixed", multi("alternative", plain, multi("related", html, image)), file),
			"multipart(multipart(text multipart(html inline)) binary)", "[2] [4] [5 6]"},
		{"attached message", multi("mixed", plain, message), "multipart(text message[text])", "[1] [1] [2]"},
		{"digest", multi("digest", "\nSubject: inner\n\ninner"), "multipart(message[text])", "[] [] [1]"},
		{"unknown multipart", multi("x-new", plain, file), "multipart(text binary)", "[1] [1] [2]"},
		// Broken multiparts.
		{"no boundary", "Content-Type: multipart/mixed\n\n--b\n\na\n", "binary", "[] [] [0]"},
		{"empty boundary", "Content-Type: multipart/mixed; boundary=\"\"\n\na", "binary", "[] [] [0]"},
		{"boundary never seen", "Content-Type: multipart/mixed; boundary=b\n\na", "text", "[] [] [0]"},
		{"line break in the boundary", "Content-Type: multipart/mixed; boundary=\"=?utf-8?q?a=0Ab?=\"\n\n--a\nb\n\nx", "text", "[] [] [0]"},
		{"never closed", "Content-Type: multipart/mixed; boundary=b\n\n--b\n\na\n--b\n\nb", "multipart(text text)", "[1 2] [1 2] []"},
		{"closed by the outer one", "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: multipart/mixed; boundary=c\n\n--c\n\na\n--b\n\nb\n--b--",
			"multipart(multipart(text) text)", "[2 3] [2 3] []"},
		{"boundary in the headers", "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/html\n--b\n\nb\n--b--",
			"multipart(html text)", "[1 2] [1 2] []"},
		{"prefix of a boundary", "Content-Type: multipart/mixed; boundary=b\n\n--b\n\n--bc\n--b--", "multipart(text)", "[1] [1] []"},
	} {
		for _, raw := range []string{tt.raw, crlf(tt.raw)} {
			m := mustParse(t, raw)
			lists := fmt.Sprint(ids(m.TextBody()), ids(m.HTMLBody()), ids(m.Attachments()))
			if got := outline(m); got != tt.outline || lists != tt.lists {
				t.Errorf("%s: %s %s, want %s %s", tt.name, got, lists, tt.outline, tt.lists)
			}
		}
	}
}

func TestNestedMessage(t *testing.T) {
	inner := "Subject: inner\nContent-Type: multipart/mixed; boundary=i\n\n--i\n\none\n--i\nContent-Disposition: attachment\n\ntwo\n--i--"
	for _, encoded := range []bool{false, true} {
		body, header := inner, ""
		if encoded {
			body, header = "U3ViamVjdDogaW5uZXIKQ29udGVudC1UeXBlOiBtdWx0aXBhcnQvbWl4ZWQ7IGJvdW5kYXJ5PWkK\n"+
				"Ci0taQoKb25lCi0taQpDb250ZW50LURpc3Bvc2l0aW9uOiBhdHRhY2htZW50Cgp0d28KLS1pLS0=", "Content-Transfer-Encoding: base64\n"
		}
		m := mustParse(t, "Subject: outer\nContent-Type: multipart/mixed; boundary=o\n\n--o\n\nhi\n--o\n"+
			"Content-Type: message/rfc822\n"+header+"\n"+body+"\n--o\n\nbye\n--o--\n")
		if got := outline(m); got != "multipart(text message[multipart(text text)] text)" {
			t.Fatalf("encoded %v: %s", encoded, got)
		}
		part := m.Part(2)
		nested := part.Nested()
		if nested.Container() != part || nested.Headers().Subject() != "inner" || m.Headers().Subject() != "outer" {
			t.Errorf("encoded %v: nested %q", encoded, nested.Headers().Subject())
		}
		if got := fmt.Sprint(ids(m.AllParts()), ids(m.Parts()), ids(nested.Parts()), ids(nested.Attachments()), ids(m.Attachments())); got !=
			"[0 1 2 3 4 5 6] [0 1 2 6] [3 4 5] [5] [2]" {
			t.Errorf("encoded %v: %s", encoded, got)
		}
		if m.Part(4) != nested.Part(4) || nested.Part(2) != nil || nested.Part(6) != nil {
			t.Errorf("encoded %v: Part by id", encoded)
		}
		if string(part.Decoded()) != inner {
			t.Errorf("encoded %v: the attached message is %q", encoded, part.Decoded())
		}
		if string(nested.Root().Raw()) != inner || string(nested.Part(5).RawBody()) != "two" {
			t.Errorf("encoded %v: raw bytes of the inner parts", encoded)
		}
	}
}

// The signature of a multipart/signed is of the exact bytes of its first
// part.
func TestRawBytes(t *testing.T) {
	signed := "Content-Type: text/plain; charset=utf-8\r\nX-Odd :  a\r\n\tb\r\n\r\nline one \r\n\r\nline three\r\n"
	raw := "Content-Type: multipart/signed; protocol=\"application/pgp-signature\"; boundary=s\r\n\r\n" +
		"--s\r\n" + signed + "\r\n--s  \r\nContent-Type: application/pgp-signature\r\n\r\nSIG\r\n--s--\r\n"
	m := mustParse(t, raw)
	part := m.Root().Children()[0]
	if got := string(part.Raw()); got != signed {
		t.Errorf("raw part\n got %q\nwant %q", got, signed)
	}
	headers, body, _ := strings.Cut(signed, "\r\n\r\n")
	if string(part.RawHeaders()) != headers+"\r\n\r\n" || string(part.RawBody()) != body {
		t.Errorf("headers %q, body %q", part.RawHeaders(), part.RawBody())
	}
	from, at, end := part.Offsets()
	if raw[from:end] != signed || raw[at:end] != body || &m.Raw()[from] != &part.Raw()[0] {
		t.Error("the offsets are wrong")
	}
	if protocol, _ := m.Root().ContentType().Param("protocol"); protocol != "application/pgp-signature" {
		t.Errorf("protocol %q", protocol)
	}
	if root := string(m.Root().Raw()); root != raw {
		t.Errorf("the root is %q", root)
	}
	odd := part.Headers()[1]
	if odd.Name != "X-Odd" || string(odd.Value) != "  a\r\n\tb\r\n" || odd.Raw() != "  a\r\n\tb\r\n" {
		t.Errorf("header %+v", odd)
	}
	field, value, stop := odd.Offsets()
	if raw[field:stop] != "X-Odd :  a\r\n\tb\r\n" || raw[value:stop] != string(odd.Value) {
		t.Errorf("header at %d %d %d", field, value, stop)
	}
}

func TestHeaders(t *testing.T) {
	m, ok := ParseHeaders([]byte("not a field\nSubject: first\nsubject: =?utf-8?q?s=C3=A9cond?=\n folded\n" +
		"Empty:\nMessage-ID: <a@x> <b@x>\nReferences: no brackets\n: no name\nX\xff: y\nLast: 1"))
	if !ok {
		t.Fatal("no headers")
	}
	h := m.Headers()
	var names []string
	for _, f := range h {
		names = append(names, f.Name)
	}
	if want := []string{"Subject", "subject", "Empty", "Message-ID", "References", "X\uFFFD", "Last"}; !reflect.DeepEqual(names, want) {
		t.Errorf("names %q, want %q", names, want)
	}
	if h.Subject() != "sécond folded" || !h.Has("SUBJECT") || h.Has("Date") || h.Text("Empty") != "" || h.Text("Date") != "" {
		t.Errorf("subject %q", h.Subject())
	}
	if h.MessageID() != "b@x" || !reflect.DeepEqual(h.References(), []string{"no brackets"}) || h.InReplyTo() != nil {
		t.Errorf("ids %q %q", h.MessageID(), h.References())
	}
	if _, ok := h.Get("Nothing"); ok {
		t.Error("found a field that is not there")
	}
}

// A letter that Unicode folds to one of ASCII does not make a known name: a
// server that removes forged Authentication-Results fields does not know
// "Authentication-Re\u017fults" either.
func TestHeaderNamesFoldOnlyASCII(t *testing.T) {
	m, ok := ParseHeaders([]byte("subject: a\n\u017fubject: b\nAuthentication-Re\u017fults: x; spf=pass\nX-\u212aey: c\nLi\u017ft-Id: d\n\n"))
	if !ok {
		t.Fatal("no headers")
	}
	h := m.Headers()
	if h.Subject() != "a" || h.Has("Authentication-Results") || h.Has("X-Key") || h.Has("List-Id") {
		t.Errorf("a field was found by a name it does not have: %q", h.Subject())
	}
	for i, want := range []bool{true, false} {
		if got := h[i].Is("SUBJECT"); got != want {
			t.Errorf("%q: Is(SUBJECT) = %v", h[i].Name, got)
		}
	}
	if h[4].Form() != FormOther || (Header{Name: "L\u0130ST-ID"}).Form() != FormOther {
		t.Error("the form of a field with another name")
	}
}

func TestParseHeadersLeavesTheBody(t *testing.T) {
	m, ok := ParseHeaders([]byte(crlf(sample)))
	if !ok || len(m.AllParts()) != 1 || m.Root().Kind() != KindMultipart || m.Root().Children() != nil {
		t.Fatalf("got %+v", m)
	}
	if !strings.HasPrefix(string(m.Root().RawBody()), "preamble") {
		t.Errorf("body %.20q", m.Root().RawBody())
	}
	if m.TextBody() != nil || m.HTMLBody() != nil || m.Attachments() != nil {
		t.Error("there are bodies")
	}
}

func TestNothingToParse(t *testing.T) {
	for _, raw := range []string{"", " ", "\t \r", "no field at all", "two\nlines"} {
		if m, ok := Parse([]byte(raw)); ok {
			t.Errorf("Parse(%q) = %s", raw, outline(m))
		}
	}
	for _, raw := range []string{"\n", "\r\n", "\n\nbody", "a:"} {
		if m := mustParse(t, raw); outline(m) != "text" {
			t.Errorf("Parse(%q) = %s", raw, outline(m))
		}
	}
}

func TestParseIDs(t *testing.T) {
	for value, want := range map[string][]string{
		"":                        nil,
		" <> \r\n":                nil,
		" <a@x>\r\n":              {"a@x"},
		"<a@x><b@x>, <c@x>":       {"a@x", "b@x", "c@x"},
		"<a@x>\r\n\t<b@x>\r\n":    {"a@x", "b@x"},
		"your mail of <a@x> (hi)": {"a@x"},
		"< a@x >":                 {"a@x"},
		"a@x":                     {"a@x"},
		"a@x b@x":                 {"a@x b@x"},
		"<a@x":                    nil,
		"<a@x>\nNext: <b@x>":      {"a@x"},
	} {
		if got := ParseIDs([]byte(value)); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseIDs(%q) = %q, want %q", value, got, want)
		}
	}
}

func TestHeaderForm(t *testing.T) {
	for name, want := range map[string]Form{
		"SUBJECT": FormText, "from": FormAddresses, "List-Unsubscribe": FormAddresses,
		"Date": FormOther, "Message-ID": FormOther, "X-Anything": FormOther,
	} {
		if got := (Header{Name: name}).Form(); got != want {
			t.Errorf("%s: %d, want %d", name, got, want)
		}
	}
}

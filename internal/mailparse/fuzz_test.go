package mailparse

import (
	"bytes"
	"testing"
	"unicode/utf8"
)

// check panics when a message breaks a promise of the package.
func check(m *Message) {
	for i, p := range m.AllParts() {
		if p.ID() != m.Root().ID()+i || m.Part(p.ID()) != p {
			panic("the ids are not in order")
		}
		from, body, end := p.Offsets()
		if from < 0 || from > body || body > end || end > len(p.Message().Raw()) {
			panic("the offsets are not in order")
		}
		if p.Parent() != nil && !p.Parent().IsMultipart() {
			panic("a parent that is no multipart")
		}
		for _, c := range p.Children() {
			if c.Parent() != p || c.Message() != p.Message() || c.ID() <= p.ID() {
				panic("a child of another part")
			}
		}
		if (p.Nested() != nil) != (p.Kind() == KindMessage) {
			panic("a message part without its message")
		}
		if text, ok := p.Text(); ok && !utf8.ValidString(text) {
			panic("text that is not UTF-8")
		}
		for _, h := range p.Headers() {
			field, value, end := h.Offsets()
			if !utf8.ValidString(h.Name+h.Text()+h.Raw()) || field > value || value > end ||
				!bytes.Equal(p.Message().Raw()[value:end], h.Value) {
				panic("a broken header")
			}
			for _, a := range h.Addresses().Mailboxes() {
				if !utf8.ValidString(a.Name+a.Address) || a.Group {
					panic("a broken address")
				}
			}
		}
	}
	for _, list := range [][]*Part{m.Parts(), m.TextBody(), m.HTMLBody(), m.Attachments()} {
		last := -1
		for _, p := range list {
			if p.Message() != m || p.ID() <= last {
				panic("a part in the wrong list")
			}
			last = p.ID()
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(sample))
	f.Add([]byte(crlf(sample)))
	f.Add([]byte("Content-Type: multipart/alternative; boundary=a\n\n--a\n\nx\n--a\nContent-Type: text/html\n\n<p>y&amp;</p>\n--a--"))
	f.Add([]byte("Content-Type: multipart/digest; boundary=\"-\"\n\n---\n\nSubject: x\n\ny\n---\nContent-Type: multipart/mixed\n\n---"))
	f.Add([]byte("Content-Type: message/rfc822\nContent-Transfer-Encoding: base64\n\nU3ViamVjdDogeAoKaGVsbG8K"))
	f.Add([]byte("Content-Type: message/global\nContent-Transfer-Encoding: quoted-printable\n\nSubject:=20x=\n\n\ny=3D"))
	f.Add([]byte("From: g: \"a\\\"b\" (c(d)) <e@f>, =?utf-8?b?w6E=?=;\nDate: Mon, 2 Mar 26 10:00 +3\nReferences: <a> <b\n\n"))
	f.Add([]byte("Content-Type: x/y; a*0*=utf-8'pt'%C3; a*1*=%A1; b=\"=?q?q?=\"; c*=''\\\n\nContent-Disposition:inline;filename=\"x"))
	f.Add([]byte("Content-Type: text/plain; charset=utf-7\nSubject: =?gb18030?q?=81=30?= =?utf-16?q?a?=\n\n+2D3eAA- +A"))
	f.Add([]byte("Content-Type: multipart/mixed; boundary=\"=?utf-8?q?a=0A--?=\"\n\n--a\n--\n\nx\n--a\n----"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		before := bytes.Clone(raw)
		if m, ok := Parse(raw); ok {
			walk(m)
			check(m)
		}
		if m, ok := ParseHeaders(raw); ok {
			walk(m)
			check(m)
		}
		if !bytes.Equal(before, raw) {
			t.Error("the message was changed")
		}
	})
}

package mailparse

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// walk calls everything a message offers.
func walk(m *Message) {
	for _, p := range m.AllParts() {
		p.ContentType()
		p.FileName()
		p.ContentID()
		if got := len(p.Decoded()); got != p.DecodedLen() {
			panic(fmt.Sprintf("part %d: DecodedLen %d for %d bytes", p.ID(), p.DecodedLen(), got))
		}
		if text, ok := p.Text(); ok && p.Kind() == KindHTML {
			HTMLToText(text)
		}
		for _, h := range p.Headers() {
			ThreadName(h.Text())
			h.Addresses().Mailboxes()
			h.Date()
			h.IDs()
			ParseContentType(h.Value)
		}
	}
	m.FirstText()
}

// Messages made to exhaust the memory, the stack or the time. A parser that
// is quadratic in any of them does not end here.
func TestHostileMessages(t *testing.T) {
	const size = 1 << 20
	repeat := func(s string) string { return strings.Repeat(s, size/len(s)) }
	nest := func(n int, header string) string {
		var s strings.Builder
		for i := range n {
			fmt.Fprintf(&s, "Content-Type: "+header+"\n\n", i)
			if strings.HasPrefix(header, "multipart") {
				fmt.Fprintf(&s, "--b%d\n", i)
			}
		}
		return s.String()
	}
	encoded := "Subject: last\n\nlast"
	for range 12 {
		encoded = "Content-Type: message/rfc822\nContent-Transfer-Encoding: base64\n\n" +
			base64.StdEncoding.EncodeToString([]byte(encoded))
	}
	multipart := "Content-Type: multipart/mixed; boundary=b\n\n"
	never := func(n int) string {
		var s strings.Builder
		for i := range n {
			fmt.Fprintf(&s, "--b\nContent-Type: multipart/mixed; boundary=never%d\n\n", i)
		}
		return s.String()
	}
	// Boundaries made of lines that are nearly the same as those of the body.
	lines := func() string {
		var s strings.Builder
		for i := range 60 {
			boundary := strings.Repeat("\n--", 5000) + fmt.Sprint("x", i)
			fmt.Fprintf(&s, "Content-Type: multipart/mixed; boundary=\"")
			for word := range slices.Chunk([]byte(boundary), 600) {
				s.WriteString("=?utf-8?b?" + base64.StdEncoding.EncodeToString(word) + "?=")
			}
			s.WriteString("\"\n\n--" + boundary + "\n")
		}
		return s.String() + strings.Repeat("\n--", 2*size/3)
	}
	for name, raw := range map[string]string{
		"boundaries with line breaks": lines(),
		"nested multiparts":           nest(20_000, "multipart/mixed; boundary=b%d"),
		"the same boundary":           repeat("Content-Type: multipart/mixed; boundary=b\n\n--b\n"),
		"nested messages":             nest(20_000, "message/rfc822; n=%d"),
		"encoded messages":            encoded,
		"many parts":                  multipart + repeat("--b\n\n\n"),
		"empty parts":                 multipart + repeat("--b\n"),
		"closing delimiters":          multipart + repeat("--b--\n"),
		"boundaries never seen":       multipart + never(15_000),
		"almost delimiters":           multipart + repeat("--c\n"),
		"dashes":                      multipart + repeat("-"),
		"dashed lines":                "Content-Type: multipart/mixed; boundary=-\n\n" + repeat("---\n"),
		"many fields":                 repeat("a:b\n"),
		"fields without name":         repeat(":\n"),
		"lines without colon":         repeat("a\n"),
		"one long field":              "Subject: " + repeat("a"),
		"folding":                     "Subject: " + repeat("\n "),
		"line breaks":                 repeat("\r"),
		"many content types":          repeat("Content-Type: a/b; c=d\n"),
		"encoded words":               "Subject: " + repeat("=?utf-8?q?a?= "),
		"almost encoded words":        "Subject: " + repeat("=?"),
		"unfinished words":            "Subject: " + repeat("=?utf-8?q?a "),
		"parentheses":                 "From: " + repeat("("),
		"pairs of parentheses":        "From: " + repeat("(") + repeat(")"),
		"angle brackets":              "References: " + repeat("<"),
		"quotes":                      "From: " + repeat("\""),
		"backslashes":                 "From: \"" + repeat("\\"),
		"groups":                      "From: " + repeat("a:"),
		"commas":                      "From: " + repeat("a,"),
		"comments in a date":          "Date: 1 Jan 2026 " + repeat("("),
		"parameters":                  "Content-Type: a/b" + repeat(";a*1*=%"),
		"languages":                   "Content-Type: a/b" + repeat("; a*=x'y'z"),
		"subject prefixes":            "Subject: " + repeat("Re: "),
		"forward markers":             "Subject: " + repeat("(fwd)"),
		"brackets":                    "Subject: " + repeat("[]"),
		"tags":                        "Content-Type: text/html\n\n" + repeat("<"),
		"comments never closed":       "Content-Type: text/html\n\n" + repeat("<!--"),
		"entities":                    "Content-Type: text/html\n\n" + repeat("&"),
		"entities that are not":       "Content-Type: text/html\n\n&" + repeat("amp"),
		"utf-7":                       "Content-Type: text/plain; charset=utf-7\n\n" + repeat("+"),
		"zeros":                       repeat("\x00"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, ok := Parse([]byte(raw))
			if ok {
				walk(m)
				if n := len(m.AllParts()); n > maxParts {
					t.Errorf("%d parts", n)
				}
			}
			if m, ok := ParseHeaders([]byte(raw)); ok {
				walk(m)
			}
		})
	}
}

func TestLimits(t *testing.T) {
	depth := func(m *Message) int {
		deepest := 0
		for _, p := range m.AllParts() {
			n := 1
			for q := p; q != nil; {
				if q.Parent() != nil {
					q = q.Parent()
				} else {
					q = q.Message().Container()
				}
				n++
			}
			deepest = max(deepest, n)
		}
		return deepest
	}
	var s strings.Builder
	for i := range 200 {
		fmt.Fprintf(&s, "Content-Type: multipart/mixed; boundary=b%d\n\n--b%d\n", i, i)
	}
	m := mustParse(t, s.String())
	if got := depth(m); got < 20 || got > maxDepth+2 {
		t.Errorf("multiparts are %d deep", got)
	}
	if last := m.AllParts()[len(m.AllParts())-1]; last.Kind() != KindText || !strings.Contains(string(last.RawBody()), "b199") {
		t.Error("what is too deep is not kept as text")
	}

	m = mustParse(t, "Content-Type: multipart/mixed; boundary=b\n\n"+strings.Repeat("--b\n\nx\n", maxParts+100)+"--b--\n")
	if len(m.AllParts()) != maxParts || len(m.TextBody()) != maxParts-1 {
		t.Errorf("%d parts", len(m.AllParts()))
	}

	m = mustParse(t, strings.Repeat("a: b\n", maxHeaders+10)+"Content-Type: text/html\n\nx")
	if len(m.Headers()) != maxHeaders || m.Root().Kind() != KindHTML {
		t.Errorf("%d fields, kind %d", len(m.Headers()), m.Root().Kind())
	}

	inner := "Subject: 0\n\nlast"
	for i := 1; i <= maxEncodedNesting+2; i++ {
		inner = fmt.Sprintf("Subject: %d\nContent-Type: message/rfc822\nContent-Transfer-Encoding: base64\n\n%s",
			i, base64.StdEncoding.EncodeToString([]byte(inner)))
	}
	m = mustParse(t, inner)
	if got := len(m.AllParts()); got != maxEncodedNesting+1 {
		t.Errorf("%d encoded messages were opened", got-1)
	}
	if last := m.Part(maxEncodedNesting); last.Kind() != KindBinary || !strings.HasPrefix(string(last.Decoded()), "Subject: 1") {
		t.Errorf("the message that was not opened is %d %q", last.Kind(), last.Decoded())
	}
}

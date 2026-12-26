package calendar

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func param(t *testing.T, p *Property, name string) string {
	t.Helper()
	v, ok := p.Param(name)
	if !ok {
		t.Fatalf("no %s in %q", name, p.line())
	}
	return v
}

func TestContentLines(t *testing.T) {
	p, ok := parseLine(`attendee;CN="Doe, John";ROLE=CHAIR;DELEGATED-TO="mailto:a@x","mailto:b@x":mailto:john@x`)
	want := Property{Name: "ATTENDEE", Value: "mailto:john@x", Params: []Param{
		{"CN", "Doe, John"}, {"ROLE", "CHAIR"}, {"DELEGATED-TO", "mailto:a@x,mailto:b@x"},
	}}
	if !ok || !reflect.DeepEqual(p, want) {
		t.Errorf("%+v", p)
	}
	if param(t, &p, "cn") != "Doe, John" {
		t.Error("parameters are found in any letter case")
	}
	if _, ok := p.Param("RSVP"); ok {
		t.Error("RSVP is not there")
	}
	// RFC 6868 caret escapes; a colon in the value.
	p, _ = parseLine(`LOCATION;X-ADDR="Rua ^'A^', 10^nSão ^^ ^x^":https://maps.example/x`)
	if got := param(t, &p, "X-ADDR"); got != "Rua \"A\", 10\nSão ^ ^x^" || p.Value != "https://maps.example/x" {
		t.Errorf("%q, %q", got, p.Value)
	}
	// Parameters without a value are left out; an empty value is one.
	p, ok = parseLine("X-A;B;C=;D=1,2:")
	if want := []Param{{"C", ""}, {"D", "1,2"}}; !ok || !slices.Equal(p.Params, want) || p.Value != "" {
		t.Errorf("%+v", p)
	}
	for _, bad := range []string{
		"no colon here", "BAD NAME:x", ":x", "AÇÃO:x", "X;A=1", "X;A", `X;A="open:x`, `X;A="a"b:x`, "", ";:",
	} {
		if p, ok := parseLine(bad); ok {
			t.Errorf("%q was read as %+v", bad, p)
		}
	}
}

func TestTextValues(t *testing.T) {
	for _, c := range []struct{ escaped, text string }{
		{`a\, b\; c\nd\\e`, "a, b; c\nd\\e"},
		{`\\n`, `\n`},
		{"São Paulo", "São Paulo"},
	} {
		if got := Unescape(c.escaped); got != c.text {
			t.Errorf("Unescape(%q) = %q", c.escaped, got)
		}
		if got := Escape(c.text); got != c.escaped {
			t.Errorf("Escape(%q) = %q", c.text, got)
		}
	}
	if got := Unescape(`a\Nb\é\x\`); got != "a\nbéx\\" {
		t.Errorf("%q", got)
	}
	if got := Escape("a\r\nb\tc\x00\u0085"); got != `a\nbc` {
		t.Errorf("control characters: %q", got)
	}
}

func TestFolding(t *testing.T) {
	for _, long := range []string{
		"DESCRIPTION:" + strings.Repeat("ção ", 40),
		"X:" + strings.Repeat("𝄞", 60),
		"X:" + strings.Repeat("a", 73),
		"X:" + strings.Repeat("a", 74),
		"X:",
	} {
		var out strings.Builder
		writeLine(&out, long)
		text, ok := strings.CutSuffix(out.String(), "\r\n")
		lines := strings.Split(text, "\r\n")
		for i, line := range lines {
			if len(line) > foldAt || i > 0 && line[0] != ' ' || !ok {
				t.Errorf("a line of %d octets: %q", len(line), line)
			}
			if i < len(lines)-1 && len(line) <= foldAt-4 {
				t.Errorf("folded early: %q", line)
			}
		}
		if got := unfold(out.String()); !slices.Equal(got, []string{long}) {
			t.Errorf("%q", got)
		}
	}
	// Line feeds alone, tabs, blank lines and folds of folds.
	for text, want := range map[string][]string{
		"SUMMARY:a\n\tb\n c\n\nX:y": {"SUMMARY:abc", "X:y"},
		"A:1\r\n\r\n  2\r\n \r\nB:": {"A:1 2", "B:"},
		" A:1\n 2":                  {" A:12"},
		"":                          nil,
		"\r\n \n":                   nil,
	} {
		if got := unfold(text); !slices.Equal(got, want) {
			t.Errorf("unfold(%q) = %q", text, got)
		}
	}
}

func TestComponents(t *testing.T) {
	text := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:1\r\nATTENDEE;CN=\"a;b\":mailto:x@y\r\nATTENDEE:mailto:z@y\r\n" +
		"BEGIN:VALARM\r\nTRIGGER:-PT10M\r\nEND:VALARM\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	roots := Parse(text)
	if len(roots) != 1 || Write(roots...) != text {
		t.Fatalf("%q", Write(roots...))
	}
	event := roots[0].Children[0]
	if n := len(slices.Collect(event.PropsNamed("ATTENDEE"))); n != 2 || event.Prop("NONE") != nil || event.Text("NONE") != "" {
		t.Errorf("%d attendees", n)
	}
	// A copy shares nothing.
	copied := roots[0].Clone()
	copied.Children[0].Props[1].Params[0].Value = "changed"
	copied.Children[0].Children[0].Props[0].Value = "changed"
	copied.Children[0].Name = "CHANGED"
	if Write(roots...) != text {
		t.Error("changing the copy changed the original")
	}
	// What is not closed ends with what is around it, or with the text; an
	// END of nothing is ignored. A byte order mark is not part of the name.
	for text, want := range map[string]string{
		"END:VEVENT\nBEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:x\n":                "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:x\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
		"BEGIN:a\nBEGIN:b\nBEGIN:a\nEND:A\nX:1\nEND:A\nY:2\nBEGIN:c\nEND:c": "BEGIN:A\r\nBEGIN:B\r\nX:1\r\nBEGIN:A\r\nEND:A\r\nEND:B\r\nEND:A\r\nBEGIN:C\r\nEND:C\r\n",
		"\uFEFFBEGIN:X\nEND:X": "BEGIN:X\r\nEND:X\r\n",
		"junk\nX:1":            "",
	} {
		if got := Write(Parse(text)...); got != want {
			t.Errorf("%q\n got %q\nwant %q", text, got, want)
		}
	}
	// Parameter values cannot get out of their quotes.
	p := Property{Name: "X", Params: []Param{{"A", "a\":b\r\n;"}, {"B", "c"}}, Value: "v"}
	if got := p.line(); got != `X;A="a:b;";B=c:v` {
		t.Errorf("%q", got)
	}
}

func TestLimits(t *testing.T) {
	depth := 0
	for c := Parse(strings.Repeat("BEGIN:X\r\n", 100)); len(c) > 0; c = c[0].Children {
		depth++
	}
	if depth != maxDepth {
		t.Errorf("%d deep", depth)
	}
	many := Parse("BEGIN:X\n" + strings.Repeat("A:1\n", maxLines*2) + "END:X\n")
	if len(many) != 1 || len(many[0].Props) != maxLines-1 {
		t.Errorf("%d properties", len(many[0].Props))
	}
	// A line folded after every character takes time for its length only.
	folded := Parse("BEGIN:X\nSUMMARY:" + strings.Repeat("\n a", 1_000_000) + "\nEND:X")
	if len(folded[0].Text("SUMMARY")) != 1_000_000 {
		t.Error("the folded line is not whole")
	}
}

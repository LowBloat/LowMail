package wire

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParserStrings(t *testing.T) {
	p := NewParser([]byte("atom \"quo\\\"ted\" {5}\r\nlit\r\n {3+}\r\nabc"))
	for i, want := range []string{"atom", `quo"ted`, "lit\r\n", "abc"} {
		if i > 0 {
			if err := p.Space(); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := p.AString(); err != nil || string(got) != want {
			t.Errorf("got %q, %v, want %q", got, err, want)
		}
	}
	if !p.AtEnd() {
		t.Error("not at the end")
	}
}

func TestParserErrors(t *testing.T) {
	aString := func(p *Parser) error { _, err := p.AString(); return err }
	quotedOrLiteral := func(p *Parser) error { _, err := p.QuotedOrLiteral(); return err }
	flagList := func(p *Parser) error { _, err := p.FlagList(); return err }
	for _, tt := range []struct {
		command string
		read    func(*Parser) error
		want    string
	}{
		{"", aString, "expected astring"},
		{"(", aString, "expected astring"},
		{`"abc`, aString, "unterminated quoted string"},
		{`"abc\`, aString, "unterminated quoted string"},
		{"\"a\r\nb\"", aString, "unterminated quoted string"},
		{"{}\r\n", aString, "invalid literal length"},
		{"{99999999999999999999}\r\n", aString, "invalid literal length"},
		{"{18446744073709551615}\r\nabc", aString, "truncated literal"},
		{"{4}\r\nabc", aString, "truncated literal"},
		{"{3}abc", aString, "expected '\n'"},
		{"{3\r\nabc", aString, "expected '}'"},
		{"atom", quotedOrLiteral, "expected string"},
		{"x", (*Parser).Space, "expected space"},
		{"  x", (*Parser).End, "unexpected extra arguments"},
		{"", func(p *Parser) error { _, err := p.Atom(); return err }, "expected atom"},
		{"+ OK", func(p *Parser) error { _, err := p.Tag(); return err }, "missing tag"},
		{"4294967296", func(p *Parser) error { _, err := p.Number(); return err }, "expected number"},
		{"x", func(p *Parser) error { _, err := p.Number64(); return err }, "expected number"},
		{"0", func(p *Parser) error { _, err := p.SequenceSet(); return err }, "sequence numbers start at 1"},
		{"1:", func(p *Parser) error { _, err := p.SequenceSet(); return err }, "expected number"},
		{"(", func(p *Parser) error { _, err := p.ListMailbox(); return err }, "expected mailbox pattern"},
		{`\Seen`, flagList, "expected '('"},
		{`(\Seen`, flagList, "unterminated flag list"},
		{`(\)`, flagList, "expected atom"},
		{"(a", func(p *Parser) error { _, err := p.AtomList(); return err }, "unterminated list"},
		{"31-Feb-2025", func(p *Parser) error { _, err := p.Date(); return err }, "invalid date"},
		{`"7-Oct-2025"`, func(p *Parser) error { _, err := p.DateTime(); return err }, "invalid date-time"},
	} {
		err := tt.read(NewParser([]byte(tt.command)))
		if _, ok := err.(ParseError); !ok || err.Error() != tt.want {
			t.Errorf("%q: got %v, want %s", tt.command, err, tt.want)
		}
	}
}

func TestParserWords(t *testing.T) {
	p := NewParser([]byte(`a1 UID fetch 7 12345678901 return (x-tag Subject) INBOX/% "a b*" ção] \Seen $Junk`))
	if tag, err := p.Tag(); err != nil || tag != "a1" {
		t.Errorf("tag %q, %v", tag, err)
	}
	p.SkipSpace()
	if p.Keyword("UI") || !p.Keyword("uid") {
		t.Error("a keyword is a whole word in any letter case")
	}
	p.SkipSpace()
	if a, err := p.Atom(); err != nil || a != "fetch" {
		t.Errorf("atom %q, %v", a, err)
	}
	if p.Peek() != ' ' || p.PeekAt(1) != '7' || p.PeekAt(1000) != 0 {
		t.Error("Peek and PeekAt")
	}
	p.SkipSpace()
	if n, err := p.Number(); err != nil || n != 7 {
		t.Errorf("number %d, %v", n, err)
	}
	p.SkipSpace()
	if n, err := p.Number64(); err != nil || n != 12345678901 {
		t.Errorf("number %d, %v", n, err)
	}
	p.SkipSpace()
	p.Keyword("RETURN")
	p.SkipSpace()
	if list, err := p.AtomList(); err != nil || !slices.Equal(list, []string{"X-TAG", "SUBJECT"}) {
		t.Errorf("atoms %q, %v", list, err)
	}
	for _, want := range []string{"INBOX/%", "a b*"} {
		p.SkipSpace()
		if got, err := p.ListMailbox(); err != nil || got != want {
			t.Errorf("pattern %q, %v", got, err)
		}
	}
	p.SkipSpace()
	if got, err := p.AStringText(); err != nil || got != "ção]" {
		t.Errorf("astring %q, %v", got, err)
	}
	for _, want := range []string{`\Seen`, "$Junk"} {
		p.SkipSpace()
		if got, err := p.Flag(); err != nil || got != want {
			t.Errorf("flag %q, %v", got, err)
		}
	}
	if err := p.End(); err != nil {
		t.Error(err)
	}
}

func TestSequenceSets(t *testing.T) {
	parse := func(text string) SeqSet {
		t.Helper()
		set, err := NewParser([]byte(text)).SequenceSet()
		if err != nil {
			t.Fatal(err)
		}
		return set
	}
	set := parse("1:3,7,10:*")
	if !set.Contains(2, 20) || set.Contains(5, 20) || !set.Contains(15, 20) || !set.Contains(7, 20) {
		t.Errorf("%v", set)
	}
	set = parse("100:*")
	if !set.Contains(50, 50) || set.Contains(49, 50) {
		t.Errorf("%v", set)
	}
	if set = parse("5:2"); !set.Contains(3, 50) || set.Contains(6, 50) {
		t.Errorf("%v", set)
	}
	if set = parse("*"); !set.Contains(50, 50) || set.Contains(1, 50) {
		t.Errorf("%v", set)
	}
}

func TestDates(t *testing.T) {
	if d, ok := ParseDate("1-Feb-1994"); !ok || d != (Date{1994, time.February, 1}) {
		t.Errorf("got %v, %t", d, ok)
	}
	for _, text := range []string{"", "1-Feb", "1-Feb-1994-1", "30-Feb-1994", "0-Feb-1994", "1-Fev-1994", "x-Feb-1994", "1-Feb-x", "300-Feb-1994"} {
		if d, ok := ParseDate(text); ok {
			t.Errorf("ParseDate(%q) = %v", text, d)
		}
	}
	when, ok := ParseDateTime(" 7-Oct-2025 10:20:30 -0300")
	if !ok || when.Format(time.RFC3339) != "2025-10-07T10:20:30-03:00" {
		t.Errorf("got %v, %t", when, ok)
	}
	if got := FormatDateTime(when); got != `"07-Oct-2025 10:20:30 -0300"` {
		t.Errorf("formatted: %s", got)
	}
	for _, text := range []string{
		"", "7-Oct-2025", "7-Oct-2025 10:20:30", "7-Oct-2025 10:20 +0000", "7-Oct-2025 24:00:00 +0000",
		"7-Oct-2025 10:60:00 +0000", "7-Oct-2025 10:20:61 +0000", "7-Oct-2025 10:20:30 GMT", "7-Oct-2025 10:20:30 +2400",
		"7-Oct-2025 10:20:30 +0000 x", "7-Oct-2025 -1:20:30 +0000", "7-Oct-2025 10:20:30 00000",
	} {
		if when, ok := ParseDateTime(text); ok {
			t.Errorf("ParseDateTime(%q) = %v", text, when)
		}
	}
	p := NewParser([]byte(`(\Seen $Junk \*) 7-oct-2025 "8-Oct-2025"`))
	if flags, err := p.FlagList(); err != nil || !slices.Equal(flags, []string{`\Seen`, "$Junk", `\*`}) {
		t.Errorf("flags %q, %v", flags, err)
	}
	for _, day := range []int{7, 8} {
		p.SkipSpace()
		if d, err := p.Date(); err != nil || d != (Date{2025, time.October, day}) {
			t.Errorf("date %v, %v", d, err)
		}
	}
	// A day is that of its own time zone.
	late := time.Date(2025, 10, 7, 23, 0, 0, 0, time.FixedZone("", -3*3600))
	if DateOf(late) != (Date{2025, time.October, 7}) {
		t.Error("the day of a time")
	}
	days := []Date{{2024, 12, 31}, {2025, 1, 30}, {2025, 2, 1}, {2025, 2, 2}}
	for i, a := range days {
		for j, b := range days {
			if got := a.Compare(b); (got < 0) != (i < j) || (got > 0) != (i > j) {
				t.Errorf("%v compared with %v: %d", a, b, got)
			}
		}
	}
}

func TestFormat(t *testing.T) {
	out := AppendString(nil, "plain")
	out = AppendString(out, "ção")
	out = AppendNString(out, "", false)
	out = AppendNString(out, "", true)
	if string(out) != "\"plain\"{5}\r\nçãoNIL\"\"" {
		t.Errorf("%q", out)
	}
	for _, s := range []string{`a"b`, `a\b`, "a\nb", "a\x7f", strings.Repeat("x", 1024)} {
		if got := FormatString(s); !strings.HasPrefix(got, "{") || !strings.HasSuffix(got, "}\r\n"+s) {
			t.Errorf("%q has to be a literal: %q", s, got)
		}
	}
	if got := FormatUIDSet([]uint32{1, 2, 3, 5, 9, 10}); got != "1:3,5,9:10" {
		t.Errorf("%s", got)
	}
	if got := FormatUIDSet([]uint32{5, 4, 5}); got != "5,4:5" {
		t.Errorf("%s", got)
	}
	if got := FormatFlags([]string{`\Seen`}, true); got != `(\Seen \Recent)` {
		t.Errorf("%s", got)
	}
	if a, b := FormatFlags(nil, false), FormatFlags(nil, true); a != "()" || b != `(\Recent)` {
		t.Errorf("%s %s", a, b)
	}
}

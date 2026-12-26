// Package calendar reads and writes iCalendar objects (RFC 5545), and the
// invitations sent by e-mail (iMIP, RFC 6047) with a scheduling method
// (iTIP, RFC 5546).
//
// A small parser of our own: content lines are unfolded, parameters read
// with their quoting (and RFC 6868 caret escapes), text values unescaped.
// Times with a TZID are converted with the VTIMEZONE the object carries
// (RFC 5545 requires one for every TZID used). A TZID without one is handed
// to the interface as written (its UTC stays empty), which converts IANA
// names with the browser's time zone data: there is no time zone database
// here. Times without a zone are floating (the same wall-clock time
// everywhere).
//
// Calendars come from anyone who can send a message: size, lines and nesting
// are limited, and what cannot be read is left out.
package calendar

import (
	"iter"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxLines is the most content lines read from one object.
	maxLines = 20_000
	// maxDepth is the most nested components (VCALENDAR > VEVENT > VALARM is
	// 3).
	maxDepth = 8
	// foldAt is the longest line written, in octets (RFC 5545 section 3.1).
	foldAt = 75
)

// Param is a parameter of a property. Several values of one parameter are
// kept joined by commas.
type Param struct {
	// Name is in upper case.
	Name  string
	Value string
}

// Property is a content line, NAME;PARAM=value:VALUE.
type Property struct {
	// Name is in upper case.
	Name   string
	Params []Param
	// Value as written, still escaped: see Unescape.
	Value string
}

// Param is the value of a parameter, by its name in any letter case.
func (p *Property) Param(name string) (string, bool) {
	name = upper(name)
	for _, param := range p.Params {
		if upper(param.Name) == name {
			return param.Value, true
		}
	}
	return "", false
}

// Dates are the values of a property with dates or times (DTSTART, EXDATE,
// RDATE), without those that cannot be read.
func (p *Property) Dates() []DateValue {
	var dates []DateValue
	for v := range strings.SplitSeq(p.Value, ",") {
		if date, ok := p.date(v); ok {
			dates = append(dates, date)
		}
	}
	return dates
}

// date reads one value of the property.
func (p *Property) date(value string) (DateValue, bool) {
	date, ok := ParseDateValue(value)
	if declared, _ := p.Param("VALUE"); ok && upper(declared) == "DATE" {
		date = date.day()
	}
	return date, ok
}

// line is the property as a content line, unfolded.
func (p *Property) line() string {
	var out strings.Builder
	out.WriteString(p.Name)
	for _, param := range p.Params {
		out.WriteString(";" + param.Name + "=" + paramValue(param.Value))
	}
	out.WriteString(":" + p.Value)
	return out.String()
}

// Component is what is between a BEGIN and its END.
type Component struct {
	// Name is in upper case: VCALENDAR, VEVENT, VTIMEZONE...
	Name     string
	Props    []Property
	Children []*Component
}

// Prop is the first property with this name (in upper case), nil when there
// is none.
func (c *Component) Prop(name string) *Property {
	for p := range c.PropsNamed(name) {
		return p
	}
	return nil
}

// PropsNamed are the properties with this name (in upper case).
func (c *Component) PropsNamed(name string) iter.Seq[*Property] {
	return func(yield func(*Property) bool) {
		for i := range c.Props {
			if c.Props[i].Name == name && !yield(&c.Props[i]) {
				return
			}
		}
	}
}

// Text is a text property, unescaped and trimmed; "" when missing.
func (c *Component) Text(name string) string {
	p := c.Prop(name)
	if p == nil {
		return ""
	}
	return strings.TrimSpace(Unescape(p.Value))
}

// value is the trimmed value of a property that is not text; "" when missing.
func (c *Component) value(name string) string {
	p := c.Prop(name)
	if p == nil {
		return ""
	}
	return strings.TrimSpace(p.Value)
}

// ChildrenNamed are the components with this name (in upper case) in this
// one.
func (c *Component) ChildrenNamed(name string) iter.Seq[*Component] {
	return func(yield func(*Component) bool) {
		for _, child := range c.Children {
			if child.Name == name && !yield(child) {
				return
			}
		}
	}
}

// Clone is a copy that shares nothing with the component.
func (c *Component) Clone() *Component {
	out := &Component{Name: c.Name, Props: slices.Clone(c.Props)}
	for i := range out.Props {
		out.Props[i].Params = slices.Clone(out.Props[i].Params)
	}
	for _, child := range c.Children {
		out.Children = append(out.Children, child.Clone())
	}
	return out
}

func (c *Component) write(out *strings.Builder) {
	writeLine(out, "BEGIN:"+c.Name)
	for i := range c.Props {
		writeLine(out, c.Props[i].line())
	}
	for _, child := range c.Children {
		child.write(out)
	}
	writeLine(out, "END:"+c.Name)
}

// Write is the text of components, folded and with CRLF.
func Write(roots ...*Component) string {
	var out strings.Builder
	for _, c := range roots {
		c.write(&out)
	}
	return out.String()
}

// Parse reads the top-level components of a text (normally one VCALENDAR).
// Components without an END end with the text; an END of nothing is ignored.
func Parse(text string) []*Component {
	var roots, stack []*Component
	closeLast := func() {
		last := len(stack) - 1
		c := stack[last]
		stack = stack[:last]
		if last == 0 {
			roots = append(roots, c)
		} else {
			stack[last-1].Children = append(stack[last-1].Children, c)
		}
	}
lines:
	for _, line := range unfold(strings.TrimPrefix(text, "\uFEFF")) {
		p, ok := parseLine(line)
		if !ok {
			continue
		}
		switch p.Name {
		case "BEGIN":
			if len(stack) == maxDepth {
				break lines
			}
			stack = append(stack, &Component{Name: upper(strings.TrimSpace(p.Value))})
		case "END":
			name := upper(strings.TrimSpace(p.Value))
			depth := len(stack) - 1
			for depth >= 0 && stack[depth].Name != name {
				depth--
			}
			// What was left open inside of it ends too.
			for depth >= 0 && len(stack) > depth {
				closeLast()
			}
		default:
			if len(stack) > 0 {
				c := stack[len(stack)-1]
				c.Props = append(c.Props, p)
			}
		}
	}
	for len(stack) > 0 {
		closeLast()
	}
	return roots
}

// unfold joins folded lines (one that starts with a space or tab continues
// the one before) and drops blank ones.
func unfold(text string) []string {
	var lines []string
	// The last line while it is being put together: a line may be folded
	// after every character.
	var folded []byte
	finish := func() {
		if len(folded) > 0 {
			lines[len(lines)-1] = string(folded)
			folded = folded[:0]
		}
	}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if len(lines) > 0 && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			if len(folded) == 0 {
				folded = append(folded, lines[len(lines)-1]...)
			}
			folded = append(folded, line[1:]...)
			continue
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(lines) == maxLines {
			break
		}
		finish()
		lines = append(lines, line)
	}
	finish()
	return lines
}

// caretEscapes are those of RFC 6868.
var caretEscapes = strings.NewReplacer("^n", "\n", "^N", "\n", "^'", `"`, "^^", "^")

// parseLine reads a content line. Parameter values may be quoted (and then
// contain ;, : and ,).
func parseLine(line string) (p Property, ok bool) {
	end := strings.IndexAny(line, ";:")
	if end < 0 {
		return p, false
	}
	p.Name = upper(strings.TrimSpace(line[:end]))
	if p.Name == "" || strings.ContainsFunc(p.Name, func(c rune) bool {
		return (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-'
	}) {
		return p, false
	}
	rest := line[end:]
	for strings.HasPrefix(rest, ";") {
		rest = rest[1:]
		eq := strings.IndexAny(rest, "=:;")
		if eq < 0 {
			return p, false
		}
		if rest[eq] != '=' {
			// A parameter without a value: skip it.
			rest = rest[eq:]
			continue
		}
		name := upper(strings.TrimSpace(rest[:eq]))
		rest = rest[eq:]
		var values []string
		// The = or the comma before each value.
		for len(values) == 0 || strings.HasPrefix(rest, ",") {
			rest = rest[1:]
			var value string
			if quoted, ok := strings.CutPrefix(rest, `"`); ok {
				if value, rest, ok = strings.Cut(quoted, `"`); !ok {
					return p, false
				}
			} else {
				stop := strings.IndexAny(rest, ",;:")
				if stop < 0 {
					stop = len(rest)
				}
				value, rest = rest[:stop], rest[stop:]
			}
			values = append(values, caretEscapes.Replace(value))
		}
		p.Params = append(p.Params, Param{Name: name, Value: strings.Join(values, ",")})
	}
	p.Value, ok = strings.CutPrefix(rest, ":")
	return p, ok
}

// Unescape undoes the escapes of a TEXT value: \\, \;, \, and \n (RFC 5545
// section 3.3.11).
func Unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			i++
			if c = s[i]; c == 'n' || c == 'N' {
				c = '\n'
			}
		}
		out = append(out, c)
	}
	return string(out)
}

// Escape writes a TEXT value. Control characters other than the line break
// are left out.
func Escape(s string) string {
	var out strings.Builder
	for _, c := range s {
		switch {
		case c == '\n':
			out.WriteString(`\n`)
		case unicode.IsControl(c):
		case c == '\\' || c == ';' || c == ',':
			out.WriteByte('\\')
			fallthrough
		default:
			out.WriteRune(c)
		}
	}
	return out.String()
}

// paramValue is a parameter value, quoted when it has to be. Double quotes
// and control characters are left out: not every program knows the caret
// escapes.
func paramValue(v string) string {
	v = strings.Map(func(c rune) rune {
		if c == '"' || unicode.IsControl(c) {
			return -1
		}
		return c
	}, v)
	if strings.ContainsAny(v, ";:,") {
		return `"` + v + `"`
	}
	return v
}

// writeLine adds a content line folded at 75 octets (between characters),
// with its CRLF.
func writeLine(out *strings.Builder, line string) {
	room := foldAt
	for len(line) > room {
		cut := room
		for cut > room-utf8.UTFMax && !utf8.RuneStart(line[cut]) {
			cut--
		}
		out.WriteString(line[:cut] + "\r\n ")
		line = line[cut:]
		// The space that marks the continuation counts.
		room = foldAt - 1
	}
	out.WriteString(line + "\r\n")
}

// upper is s with its ASCII letters in upper case and all others as they are,
// how names are compared: strings.ToUpper would also turn a long s into S.
func upper(s string) string {
	return strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		return c
	}, s)
}

// lower is s with only its ASCII letters in lower case.
func lower(s string) string {
	return strings.Map(func(c rune) rune {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		return c
	}, s)
}

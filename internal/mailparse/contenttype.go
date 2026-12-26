package mailparse

import (
	"bytes"
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// maxParams is how many parameters one field may have, or sections of
// parameters that are written in several (RFC 2231).
const maxParams = 1000

// ContentType is the value of a Content-Type or Content-Disposition field.
// Every method works on a nil one, which is an empty one.
type ContentType struct {
	// Type and Subtype are in lower case; Subtype is "" when it is missing,
	// as in every Content-Disposition.
	Type, Subtype string
	// Params are in the order they are written, without the ones that are
	// empty. The sections of a parameter that is written in several are one
	// here.
	Params []Param
}

// Param is a parameter. The name is in lower case, the value is decoded.
type Param struct {
	Name, Value string
}

// Param is the value of a parameter, by its name in lower case; when it is
// repeated the first one counts.
func (c *ContentType) Param(name string) (string, bool) {
	if c != nil {
		for _, p := range c.Params {
			if p.Name == name {
				return p.Value, true
			}
		}
	}
	return "", false
}

// Is compares the type and subtype, given in lower case.
func (c *ContentType) Is(mainType, subtype string) bool {
	return c != nil && c.Type == mainType && c.Subtype == subtype
}

// String is "type/subtype", or only the type without a subtype.
func (c *ContentType) String() string {
	if c == nil {
		return ""
	}
	if c.Subtype == "" {
		return c.Type
	}
	return c.Type + "/" + c.Subtype
}

type paramState uint8

const (
	inType paramState = iota
	inSubtype
	inParamName
	inParamValue
	inQuotedValue
	inParamComment
)

type paramParser struct {
	value []byte
	state paramState
	// around is the state to go back to after a comment of this depth.
	around paramState
	depth  int
	// start and end are of the text that is being read, start < 0 when
	// there is none.
	start, end int
	// atStart is set where an encoded word may start.
	atStart, escaped bool

	out  ContentType
	name string
	// text is the start of a value that has escapes or encoded words.
	text    strings.Builder
	hasText bool
	// folded is set when a line break was seen inside of the quotes.
	folded bool

	// A name with a "*" is a parameter of RFC 2231: extended when its value
	// has "%" escapes, in sections when the "*" has a number after it.
	starred, extended bool
	position          uint32
	charset           string
	// quotes counts the apostrophes of charset'language'value.
	quotes int

	budget   int
	sections []section
}

// section is a piece of an RFC 2231 parameter.
type section struct {
	name  string
	class sectionClass
	// index is that of the parameter it is in or, for a continued section,
	// its number.
	index uint32
	kind  sectionKind
	value string
}

type sectionClass uint8

const (
	wholeParam sectionClass = iota
	languageParam
	firstSection
	continuedSection
)

type sectionKind uint8

const (
	charsetSection sectionKind = iota
	plainSection
	extendedSection
)

// ParseContentType reads the value of a Content-Type or Content-Disposition
// field; nil when it has no type.
func ParseContentType(value []byte) *ContentType {
	p := paramParser{value: value[:fieldEnd(value, 0)], start: -1, atStart: true, budget: maxParams}
	p.run()
	if p.out.Type == "" {
		return nil
	}
	p.join()
	return &p.out
}

func (p *paramParser) run() {
	value := p.value
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case isBlank(c):
			p.atStart = true
			if p.state == inQuotedValue {
				p.extend(i)
			}
			continue
		case c == '\n':
			folded := i+1 < len(value) && isBlank(value[i+1])
			switch p.state {
			case inQuotedValue:
				if folded {
					i++
					p.folded = true
					continue
				}
				p.endValue()
			case inParamValue:
				p.endValue()
			case inParamComment:
			default:
				p.endName()
			}
			if !folded {
				return
			}
			if p.state != inType {
				p.state = inParamName
				p.atStart = true
				i++
			}
			continue
		case c == '/' && p.state == inType:
			p.endName()
			p.state = inSubtype
			continue
		case c == ';' && p.state <= inParamName:
			p.endName()
			p.state = inParamName
			continue
		case c == ';' && p.state == inParamValue:
			if !p.escaped {
				p.endValue()
				p.state = inParamName
			}
			p.escaped = false
			continue
		case c == '*' && p.state == inParamName:
			switch {
			case !p.starred:
				p.starred = p.endName()
			case !p.extended:
				p.endPosition()
				p.extended = true
			default:
				p.reset()
			}
			continue
		case c == '=' && p.state == inParamName:
			switch {
			case !p.starred:
				if !p.endName() {
					continue
				}
			case !p.extended:
				p.extended = !p.endPosition()
			default:
				p.reset()
			}
			p.state = inParamValue
			p.quotes = 0
			continue
		case c == '=' && (p.state == inParamValue || p.state == inQuotedValue):
			// RFC 2047 forbids encoded words here, but many programs write
			// file names with them.
			if p.atStart {
				if n, ok := p.encodedWord(value[i:]); ok {
					i += n - 1
					continue
				}
			}
		case c == '"':
			if p.state == inParamValue {
				p.atStart = true
				p.state = inQuotedValue
				continue
			}
			if p.state != inQuotedValue {
				continue
			}
			if !p.escaped {
				p.endValue()
				p.state = inParamName
				continue
			}
		case c == '\\':
			switch p.state {
			case inParamValue, inQuotedValue:
				if !p.escaped {
					p.keepText(i)
					p.escaped = true
					continue
				}
			case inParamComment:
			default:
				continue
			}
		case c == '\'' && p.extended && !p.escaped && p.quotes < 2 &&
			(p.state == inParamValue || p.state == inQuotedValue):
			p.endPrefix()
			continue
		case c == '(' && p.state != inQuotedValue:
			if !p.escaped {
				switch p.state {
				case inParamValue:
					p.endValue()
				case inParamComment:
				default:
					p.endName()
				}
				if p.state == inParamComment {
					p.depth++
				} else {
					p.around, p.state = p.state, inParamComment
					p.depth = 1
				}
			}
			p.escaped = false
			continue
		case c == ')' && p.state == inParamComment:
			if !p.escaped {
				if p.depth--; p.depth == 0 {
					p.state = p.around
				}
				p.reset()
			}
			p.escaped = false
			continue
		case c == '\r':
			continue
		}
		p.escaped, p.atStart = false, false
		p.extend(i)
	}
	switch p.state {
	case inParamValue, inQuotedValue:
		p.endValue()
	case inParamComment:
	default:
		p.endName()
	}
}

func (p *paramParser) extend(i int) {
	if p.start < 0 {
		p.start = i
	}
	p.end = i + 1
}

func (p *paramParser) reset() {
	p.start = -1
	p.atStart = true
}

// endName takes the type, the subtype or the name of a parameter; false when
// there is none.
func (p *paramParser) endName() bool {
	if p.start < 0 {
		return false
	}
	name := lowerASCII(lossy(p.value[p.start:p.end]))
	switch p.state {
	case inType:
		p.out.Type = name
	case inSubtype:
		p.out.Subtype = name
	case inParamName:
		p.name = name
	}
	p.reset()
	return true
}

// endPosition takes the number of a section; false when there is none.
func (p *paramParser) endPosition() bool {
	if p.start < 0 {
		return false
	}
	digits := strings.TrimPrefix(string(p.value[p.start:p.end]), "+")
	n, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		n = 0
	}
	p.position = uint32(n)
	p.reset()
	return true
}

// endPrefix takes the charset or the language before an extended value. The
// language becomes a parameter of its own.
func (p *paramParser) endPrefix() {
	p.quotes++
	if p.start < 0 {
		return
	}
	text := lossy(p.value[p.start:p.end])
	if p.charset == "" {
		p.charset = text
	} else if p.spend() {
		p.sections = append(p.sections, section{
			name: p.name + "-language", class: languageParam, index: uint32(len(p.out.Params)), kind: plainSection,
		})
		p.out.Params = append(p.out.Params, Param{Name: p.name + "-language", Value: text})
	}
	p.reset()
}

func (p *paramParser) spend() bool {
	p.budget--
	return p.budget >= 0
}

// keepText puts aside what was read of a value, up to the backslash at
// escape or, before an encoded word (escape < 0), all of it.
func (p *paramParser) keepText(escape int) {
	if p.start < 0 {
		return
	}
	end := p.end
	if p.state == inQuotedValue && escape >= 0 {
		end = escape
	}
	p.text.WriteString(lossy(p.value[p.start:end]))
	if p.state != inQuotedValue {
		p.text.WriteByte(' ')
	}
	p.hasText = true
	p.reset()
}

func (p *paramParser) encodedWord(b []byte) (length int, ok bool) {
	word, length, ok := parseEncodedWord(b)
	if !ok {
		return 0, false
	}
	decoded, ok := word.decode()
	if !ok {
		return 0, false
	}
	p.keepText(-1)
	p.text.WriteString(decodeCharset(word.charset, decoded))
	p.hasText = true
	return length, true
}

// endValue ends a parameter or a section of one.
func (p *paramParser) endValue() {
	if p.name == "" || p.start < 0 && !p.hasText {
		return
	}
	if p.start >= 0 {
		text := p.value[p.start:p.end]
		if p.folded {
			p.folded = false
			text = bytes.ReplaceAll(bytes.ReplaceAll(text, []byte("\r"), nil), []byte("\n"), nil)
		}
		p.text.WriteString(lossy(text))
	}
	name, value := p.name, p.text.String()
	p.name = ""
	p.text.Reset()
	p.hasText = false
	p.reset()

	if !p.starred {
		if p.spend() {
			p.out.Params = append(p.out.Params, Param{Name: name, Value: value})
		}
		return
	}
	extended, charset, position := p.extended, p.charset, p.position
	p.starred, p.extended, p.charset, p.position = false, false, "", 0
	if !p.spend() {
		return
	}
	s := section{name: name, class: continuedSection, index: position}
	if position == 0 {
		s.class, s.index = firstSection, uint32(len(p.out.Params))
		decoded := value
		if extended {
			if b, ok := decodePercent(value); ok {
				decoded = decodeCharset(charset, b)
			}
		}
		p.out.Params = append(p.out.Params, Param{Name: name, Value: decoded})
	}
	if extended && charset != "" {
		s.kind, s.value = charsetSection, charset
		p.sections = append(p.sections, s)
	}
	s.kind, s.value = plainSection, value
	if extended {
		s.kind = extendedSection
	}
	p.sections = append(p.sections, s)
}

// join puts the sections of the parameters together, in the order of their
// numbers wherever they are written.
func (p *paramParser) join() {
	if !slices.ContainsFunc(p.sections, func(s section) bool { return s.class != firstSection }) {
		return
	}
	all := p.sections
	for i, param := range p.out.Params {
		all = append(all, section{name: param.Name, class: wholeParam, index: uint32(i)})
	}
	slices.SortFunc(all, func(a, b section) int {
		return cmp.Or(
			cmp.Compare(a.name, b.name),
			cmp.Compare(a.class, b.class),
			cmp.Compare(a.index, b.index),
			cmp.Compare(a.kind, b.kind),
			cmp.Compare(a.value, b.value),
		)
	})
	for len(all) > 0 {
		n := 1
		for n < len(all) && all[n].name == all[0].name {
			n++
		}
		p.joinParam(all[:n])
		all = all[n:]
	}
	// The names of the repeated languages were removed.
	p.out.Params = slices.DeleteFunc(p.out.Params, func(param Param) bool { return param.Name == "" })
}

// joinParam joins the sections of one parameter. sections has them sorted by
// class: the parameters with this name, its languages, the first sections
// and the ones after them.
func (p *paramParser) joinParam(sections []section) {
	first := -1
	if sections[0].class == wholeParam {
		first = int(sections[0].index)
	}
	continued := false
	pieces := make([]section, 0, len(sections))
	charset := ""
	for _, s := range sections {
		switch s.class {
		case languageParam:
			if int(s.index) != first {
				p.out.Params[s.index].Name = ""
			}
			continue
		case firstSection:
			if int(s.index) != first {
				continue
			}
		case continuedSection:
			continued = true
		default:
			continue
		}
		if s.kind != charsetSection {
			pieces = append(pieces, s)
		} else if charset == "" {
			charset = s.value
		}
	}
	if !continued {
		return
	}
	var text strings.Builder
	if first >= 0 && pieces[0].class == continuedSection {
		text.WriteString(p.out.Params[first].Value)
	}
	// Adjacent extended sections are converted together: a character may be
	// split between them.
	var extended []byte
	for _, s := range pieces {
		if s.kind == extendedSection {
			if b, ok := decodePercent(s.value); ok {
				extended = append(extended, b...)
				continue
			}
		}
		text.WriteString(decodeCharset(charset, extended))
		extended = nil
		text.WriteString(s.value)
	}
	text.WriteString(decodeCharset(charset, extended))
	if first >= 0 {
		p.out.Params[first].Value = text.String()
	} else {
		p.out.Params = append(p.out.Params, Param{Name: sections[0].name, Value: text.String()})
	}
}

func lowerASCII(s string) string {
	for i := range len(s) {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] |= 0x20
				}
			}
			return string(b)
		}
	}
	return s
}

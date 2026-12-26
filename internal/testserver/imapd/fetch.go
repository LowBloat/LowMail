package imapd

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// The data items of FETCH, by the name they have in the response.
const (
	itemUID           = "UID"
	itemFlags         = "FLAGS"
	itemInternalDate  = "INTERNALDATE"
	itemSize          = "RFC822.SIZE"
	itemEnvelope      = "ENVELOPE"
	itemBodyStructure = "BODYSTRUCTURE"
	itemBody          = "BODY"
	itemRFC822        = "RFC822"
	itemHeader        = "RFC822.HEADER"
	itemText          = "RFC822.TEXT"
	itemModSeq        = "MODSEQ"
	// itemSection is BODY[...] or BODY.PEEK[...].
	itemSection = "BODY[]"
)

// fetchItem is one item that a client asks for.
type fetchItem struct {
	name string
	// The rest is for an itemSection.
	peek    bool
	section section
	// partial is the "<start.length>", nil for all.
	partial *partial
}

type partial struct{ start, length uint32 }

// setsSeen says whether the item marks the message as read.
func (f fetchItem) setsSeen() bool {
	return f.name == itemRFC822 || f.name == itemText || f.name == itemSection && !f.peek
}

func hasItem(items []fetchItem, name string) bool {
	return slices.ContainsFunc(items, func(f fetchItem) bool { return f.name == name })
}

// The texts of a section. "" is all of it.
const (
	textHeader    = "HEADER"
	textFields    = "HEADER.FIELDS"
	textFieldsNot = "HEADER.FIELDS.NOT"
	textBody      = "TEXT"
	textMIME      = "MIME"
)

// section is a part of a message: "2.1.HEADER" has the path 2, 1.
type section struct {
	path []uint32
	text string
	// fields are the names for textFields and textFieldsNot.
	fields []string
}

// String is the section as the response repeats it.
func (s section) String() string {
	var out []string
	for _, n := range s.path {
		out = append(out, strconv.FormatUint(uint64(n), 10))
	}
	if s.text != "" {
		out = append(out, s.text)
	}
	spec := strings.Join(out, ".")
	if s.text != textFields && s.text != textFieldsNot {
		return spec
	}
	names := make([]string, len(s.fields))
	for i, name := range s.fields {
		isSpecial := func(c rune) bool { return c >= 0x80 || !wire.IsAtomChar(byte(c)) }
		if name == "" || strings.ContainsFunc(name, isSpecial) {
			name = wire.FormatString(name)
		}
		names[i] = name
	}
	return spec + " (" + strings.Join(names, " ") + ")"
}

// parseFetchItems reads a macro, an item or a list of items.
func parseFetchItems(p *wire.Parser) ([]fetchItem, error) {
	macro := []fetchItem{{name: itemFlags}, {name: itemInternalDate}, {name: itemSize}, {name: itemEnvelope}, {name: itemBody}}
	switch {
	case p.Eat('('):
	case p.Keyword("FAST"):
		return macro[:3], nil
	case p.Keyword("ALL"):
		return macro[:4], nil
	case p.Keyword("FULL"):
		return macro, nil
	default:
		item, err := parseFetchItem(p)
		return []fetchItem{item}, err
	}
	var items []fetchItem
	p.SkipSpace()
	for !p.Eat(')') {
		item, err := parseFetchItem(p)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		p.SkipSpace()
		if p.AtEnd() {
			return nil, bad("unterminated fetch list")
		}
	}
	if len(items) == 0 {
		return nil, bad("empty fetch list")
	}
	return items, nil
}

func parseFetchItem(p *wire.Parser) (fetchItem, error) {
	name := wire.Upper(string(p.TakeWhile(func(c byte) bool { return wire.IsAtomChar(c) && c != '[' && c != '<' })))
	switch name {
	case itemBody, "BODY.PEEK":
		if p.Peek() == '[' {
			return parseSectionItem(p, name == "BODY.PEEK")
		}
		if name == itemBody {
			return fetchItem{name: name}, nil
		}
	case itemUID, itemFlags, itemInternalDate, itemSize, itemEnvelope, itemBodyStructure, itemRFC822, itemHeader, itemText, itemModSeq:
		return fetchItem{name: name}, nil
	case "":
		return fetchItem{}, bad("expected fetch attribute")
	}
	return fetchItem{}, bad("unsupported fetch attribute %s", name)
}

func parseSectionItem(p *wire.Parser, peek bool) (fetchItem, error) {
	item := fetchItem{name: itemSection, peek: peek}
	var err error
	if item.section, err = parseSection(p); err != nil || !p.Eat('<') {
		return item, err
	}
	item.partial = &partial{}
	if item.partial.start, err = p.Number(); err != nil {
		return item, err
	}
	if err = p.Expect('.'); err != nil {
		return item, err
	}
	if item.partial.length, err = p.Number(); err != nil {
		return item, err
	}
	return item, p.Expect('>')
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func parseSection(p *wire.Parser) (section, error) {
	var s section
	if err := p.Expect('['); err != nil {
		return s, err
	}
	for isDigit(p.Peek()) {
		n, err := p.Number()
		if err != nil {
			return s, err
		}
		if n == 0 {
			return s, bad("section parts start at 1")
		}
		s.path = append(s.path, n)
		if p.Peek() != '.' || !isDigit(p.PeekAt(1)) {
			break
		}
		p.Eat('.')
	}
	if p.Eat(']') {
		return s, nil
	}
	if len(s.path) > 0 {
		if err := p.Expect('.'); err != nil {
			return s, err
		}
	}
	s.text = wire.Upper(string(p.TakeWhile(func(c byte) bool {
		return isDigit(c) || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '.'
	})))
	switch {
	case s.text == textHeader || s.text == textBody || s.text == textMIME && len(s.path) > 0:
	case s.text == textFields || s.text == textFieldsNot:
		var err error
		if s.fields, err = parseFieldNames(p); err != nil {
			return s, err
		}
	default:
		return s, bad("invalid section %s", s.text)
	}
	return s, p.Expect(']')
}

func parseFieldNames(p *wire.Parser) ([]string, error) {
	if err := p.Space(); err != nil {
		return nil, err
	}
	if err := p.Expect('('); err != nil {
		return nil, err
	}
	var names []string
	p.SkipSpace()
	for !p.Eat(')') {
		name, err := p.AStringText()
		if err != nil {
			return nil, err
		}
		names = append(names, name)
		p.SkipSpace()
		if p.AtEnd() {
			return nil, bad("unterminated header list")
		}
	}
	return names, nil
}

// appendFetch appends the FETCH response for a message, which is Recent if
// it is for the session.
func appendFetch(out []byte, seq int, items []fetchItem, m mailstore.Message) []byte {
	out = fmt.Appendf(out, "* %d FETCH (", seq)
	for i, item := range items {
		if i > 0 {
			out = append(out, ' ')
		}
		out = item.append(out, m)
	}
	return append(out, ")\r\n"...)
}

func (f fetchItem) append(out []byte, m mailstore.Message) []byte {
	if f.name == itemSection {
		return f.appendSection(out, m.Data)
	}
	out = append(out, f.name...)
	out = append(out, ' ')
	switch f.name {
	case itemUID:
		out = strconv.AppendUint(out, uint64(m.UID), 10)
	case itemModSeq:
		out = fmt.Appendf(out, "(%d)", m.ModSeq)
	case itemFlags:
		out = append(out, wire.FormatFlags(m.Flags, m.Recent)...)
	case itemInternalDate:
		out = append(out, wire.FormatDateTime(m.InternalDate)...)
	case itemSize:
		out = strconv.AppendInt(out, int64(m.Size()), 10)
	case itemEnvelope:
		out = append(out, m.Data.Meta().Envelope...)
	case itemBodyStructure:
		out = append(out, m.Data.Meta().BodyStructure...)
	case itemBody:
		out = append(out, m.Data.Meta().Body...)
	case itemRFC822:
		out = wire.AppendLiteral(out, m.Data.Raw)
	case itemHeader:
		out = wire.AppendLiteral(out, m.Data.Header())
	case itemText:
		out = wire.AppendLiteral(out, m.Data.Text())
	}
	return out
}

func (f fetchItem) appendSection(out []byte, data *mailstore.MessageData) []byte {
	content := f.section.extract(data)
	out = fmt.Appendf(out, "BODY[%s]", f.section)
	if f.partial != nil {
		out = fmt.Appendf(out, "<%d>", f.partial.start)
		content = content[min(uint64(f.partial.start), uint64(len(content))):]
		content = content[:min(uint64(f.partial.length), uint64(len(content)))]
	}
	out = append(out, ' ')
	return wire.AppendLiteral(out, content)
}

// extract is the content of the section, empty when there is no such part. It
// may share memory with the message.
func (s section) extract(data *mailstore.MessageData) []byte {
	if len(s.path) == 0 {
		return s.pick(data.Raw, data.Header(), data.Text())
	}
	msg, ok := mailparse.Parse(data.Raw)
	if !ok {
		return nil
	}
	part := findPart(msg, s.path)
	switch {
	case part == nil:
		return nil
	case s.text == "":
		return part.RawBody()
	case s.text == textMIME:
		return part.RawHeaders()
	case part.Nested() == nil:
		// Only an attached message has a header and a text.
		return nil
	}
	root := part.Nested().Root()
	return s.pick(nil, root.RawHeaders(), root.RawBody())
}

func (s section) pick(all, header, text []byte) []byte {
	switch s.text {
	case textHeader:
		return header
	case textBody:
		return text
	case textFields, textFieldsNot:
		return filterHeader(header, s.fields, s.text == textFieldsNot)
	}
	return all
}

// findPart finds a part by its number (RFC 3501 section 6.4.5): the parts of
// a multipart count from 1, anything else has itself as part 1, and an
// attached message has the numbers of its own parts.
func findPart(msg *mailparse.Message, path []uint32) *mailparse.Part {
	part := msg.Root()
	for i, n := range path {
		if nested := part.Nested(); i > 0 && nested != nil {
			part = nested.Root()
		}
		if part.IsMultipart() {
			children := part.Children()
			if uint64(n) > uint64(len(children)) {
				return nil
			}
			part = children[n-1]
		} else if n != 1 {
			return nil
		}
	}
	return part
}

// filterHeader keeps the fields with one of the names, or with not those that
// have none of them, and ends them with a blank line.
func filterHeader(header []byte, names []string, not bool) []byte {
	var out []byte
	for _, field := range mailstore.HeaderFields(header) {
		if slices.ContainsFunc(names, field.Is) == not {
			continue
		}
		out = append(out, field.Raw...)
		if !strings.HasSuffix(string(field.Raw), "\n") {
			out = append(out, "\r\n"...)
		}
	}
	return append(out, "\r\n"...)
}

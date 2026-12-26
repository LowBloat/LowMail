package mailparse

import (
	"bytes"
	"strings"
)

// Header is one header field as written.
type Header struct {
	// Name is the field name in the letter case it was written in.
	Name string
	// Value is everything after the colon: folding, encoded words and the
	// final line break included. It shares memory with the message.
	Value []byte

	start, end int
}

// Offsets are where the field, its value and its end are in the Raw bytes of
// the message.
func (h Header) Offsets() (field, value, end int) { return h.start, h.end - len(h.Value), h.end }

// Is says whether the field has this name, in any letter case. Do not compare
// names with strings.EqualFold: see equalFold.
func (h Header) Is(name string) bool { return equalFold(h.Name, name) }

// Raw is the value as written, as a string in valid UTF-8.
func (h Header) Raw() string { return lossy(h.Value) }

// Text is the value with its folding undone and its RFC 2047 encoded words
// decoded, for fields of free text like Subject.
func (h Header) Text() string { return ParseText(h.Value) }

// Addresses are the mailboxes and groups in the value.
func (h Header) Addresses() AddressList { return ParseAddresses(h.Value) }

// Date is the date and time in the value, false when there is none.
func (h Header) Date() (DateTime, bool) { return ParseDate(h.Value) }

// IDs are the message ids in the value, without angle brackets.
func (h Header) IDs() []string { return ParseIDs(h.Value) }

// Form is how the values of a field are written.
type Form uint8

const (
	// FormOther is for the fields that are neither text nor addresses:
	// dates, ids, Content-Type, and all that are not known.
	FormOther Form = iota
	// FormText is for Subject and the like: see Header.Text.
	FormText
	// FormAddresses is for From and the like: see Header.Addresses.
	FormAddresses
)

// Form is the form of the values of this field, from its name.
func (h Header) Form() Form {
	switch lowerASCII(h.Name) {
	case "subject", "comments", "content-description", "content-location", "content-transfer-encoding":
		return FormText
	case "from", "to", "cc", "bcc", "reply-to", "sender",
		"resent-from", "resent-to", "resent-cc", "resent-bcc", "resent-sender",
		"list-archive", "list-help", "list-id", "list-owner", "list-post", "list-subscribe", "list-unsubscribe":
		return FormAddresses
	}
	return FormOther
}

// Headers are the header fields of a part in the order they are written.
type Headers []Header

// Get finds a field by its name in any letter case. When it is repeated the
// last one counts: the ones before it were added on the way here.
func (hs Headers) Get(name string) (Header, bool) {
	for i := len(hs) - 1; i >= 0; i-- {
		if hs[i].Is(name) {
			return hs[i], true
		}
	}
	return Header{}, false
}

// Has says whether there is a field with this name.
func (hs Headers) Has(name string) bool {
	_, ok := hs.Get(name)
	return ok
}

// Text is the decoded value of a field of free text, "" when it is missing.
func (hs Headers) Text(name string) string {
	if h, ok := hs.Get(name); ok {
		return h.Text()
	}
	return ""
}

// Addresses are the mailboxes and groups of a field, none when it is
// missing.
func (hs Headers) Addresses(name string) AddressList {
	if h, ok := hs.Get(name); ok {
		return h.Addresses()
	}
	return nil
}

// IDs are the message ids of a field, none when it is missing.
func (hs Headers) IDs(name string) []string {
	if h, ok := hs.Get(name); ok {
		return h.IDs()
	}
	return nil
}

func (hs Headers) lastID(name string) string {
	ids := hs.IDs(name)
	if len(ids) == 0 {
		return ""
	}
	return ids[len(ids)-1]
}

// Subject is the decoded subject, "" when it is missing.
func (hs Headers) Subject() string { return hs.Text("Subject") }

// From has the addresses of the From field.
func (hs Headers) From() AddressList { return hs.Addresses("From") }

// To has the addresses of the To field.
func (hs Headers) To() AddressList { return hs.Addresses("To") }

// Cc has the addresses of the Cc field.
func (hs Headers) Cc() AddressList { return hs.Addresses("Cc") }

// Bcc has the addresses of the Bcc field.
func (hs Headers) Bcc() AddressList { return hs.Addresses("Bcc") }

// ReplyTo has the addresses of the Reply-To field.
func (hs Headers) ReplyTo() AddressList { return hs.Addresses("Reply-To") }

// Date is the Date field, false when it is missing or has no date.
func (hs Headers) Date() (DateTime, bool) {
	if h, ok := hs.Get("Date"); ok {
		return h.Date()
	}
	return DateTime{}, false
}

// MessageID is the Message-ID without angle brackets, "" when it is missing.
func (hs Headers) MessageID() string { return hs.lastID("Message-ID") }

// InReplyTo has the ids of the In-Reply-To field.
func (hs Headers) InReplyTo() []string { return hs.IDs("In-Reply-To") }

// References has the ids of the References field, the oldest message first.
func (hs Headers) References() []string { return hs.IDs("References") }

type blockEnding uint8

const (
	endOfSource blockEnding = iota
	endBlankLine
	endDelimiter
)

// headerBlock is what the headers of a part say.
type headerBlock struct {
	headers Headers
	// fields counts them all, those over maxHeaders too.
	fields                   int
	contentType, disposition *ContentType
	encoding                 Encoding
	ending                   blockEnding
	// body is where the headers end; delimiter is set when a boundary cut
	// them off.
	body      int
	delimiter *delimiter
}

// headerBlock reads header fields up to a blank line, a delimiter or the end
// of the source. Lines that are no field are skipped.
func (p *parser) headerBlock(offset int) headerBlock {
	var b headerBlock
	var contentType, disposition []byte
	src := p.src
	line := offset
fields:
	for {
		if p.open > 0 {
			if d := p.delimiterAt(line); d != nil {
				b.ending, b.body, b.delimiter = endDelimiter, d.line, d
				break
			}
		}
		// A field without a name may go on with a folded line that has one.
		for end := -1; end < 0 || line < end; {
			start := line
			for start < len(src) && strings.IndexByte(" \t\r\f", src[start]) >= 0 {
				start++
			}
			if start == len(src) {
				b.ending, b.body = endOfSource, len(src)
				break fields
			}
			if src[start] == '\n' {
				b.ending, b.body = endBlankLine, start+1
				break fields
			}
			if end < 0 {
				end = fieldEnd(src, start)
			}
			name, colon, ok := fieldName(src[start:end])
			if !ok {
				line = start + colon
				continue
			}
			line = end
			b.fields++
			value := src[start+colon+1 : end : end]
			if p.headers < maxHeaders {
				p.headers++
				b.headers = append(b.headers, Header{Name: lossy(name), Value: value, start: start, end: end})
			}
			switch {
			case equalFold(string(name), "Content-Type"):
				contentType = value
			case equalFold(string(name), "Content-Disposition"):
				disposition = value
			case equalFold(string(name), "Content-Transfer-Encoding"):
				b.encoding = parseEncoding(value)
			}
		}
	}
	b.contentType = ParseContentType(contentType)
	b.disposition = ParseContentType(disposition)
	return b
}

// fieldName splits a field at its colon. Without one in the first line it
// answers false and the start of the next line.
func fieldName(field []byte) (name []byte, colon int, ok bool) {
	for colon < len(field) && field[colon] == ':' {
		colon++
	}
	for ; colon < len(field); colon++ {
		switch field[colon] {
		case ':':
			return bytes.TrimRight(field[:colon], " \t"), colon, true
		case '\n':
			return nil, colon + 1, false
		}
	}
	return nil, len(field), false
}

// fieldEnd is where a header field ends: after the first line break that is
// not followed by white space.
func fieldEnd(src []byte, from int) int {
	for {
		i := bytes.IndexByte(src[from:], '\n')
		if i < 0 {
			return len(src)
		}
		from += i + 1
		if from == len(src) || src[from] != ' ' && src[from] != '\t' {
			return from
		}
	}
}

// equalFold compares a field name with one in ASCII. Only the letters of ASCII
// have two cases: with those of Unicode a sender could write
// "Authentication-Re\u017fults", which mail servers do not take out, and have
// it read as theirs. Such letters are longer in UTF-8, so they fail on the
// length.
func equalFold(s, name string) bool {
	return len(s) == len(name) && strings.EqualFold(s, name)
}

// ParseIDs reads a list of message ids, as in References. Without angle
// brackets the whole value is one id.
func ParseIDs(value []byte) []string {
	value = value[:fieldEnd(value, 0)]
	var ids []string
	open := -1
	for i, c := range value {
		switch {
		case c == '<' && open < 0:
			open = i + 1
		case c == '>' && open >= 0:
			if id := bytes.Trim(value[open:i], fold+"<"); len(id) > 0 {
				ids = append(ids, lossy(id))
			}
			open = -1
		}
	}
	if len(ids) > 0 {
		return ids
	}
	// What is outside of the brackets, from the first to the last such
	// piece.
	first, last := -1, -1
	outside := func(from, to int) {
		if piece := bytes.Trim(value[from:to], fold+">"); len(piece) > 0 {
			start := from + bytes.Index(value[from:to], piece)
			if first < 0 {
				first = start
			}
			last = start + len(piece)
		}
	}
	from := 0
	for i, c := range value {
		switch {
		case c == '<' && from >= 0:
			outside(from, i)
			from = -1
		case c == '>' && from < 0:
			from = i + 1
		}
	}
	if from >= 0 {
		outside(from, len(value))
	}
	if first < 0 {
		return nil
	}
	return []string{lossy(value[first:last])}
}

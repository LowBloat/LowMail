package mailstore

import (
	"bytes"
	"fmt"
	"slices"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// envelopeAddress is an address of an ENVELOPE.
type envelopeAddress struct{ name, mailbox, host []byte }

// appendEnvelope writes the ENVELOPE of a header. Its values are raw, with
// their RFC 2047 encoded words, as real servers have them.
func appendEnvelope(out, header []byte) []byte {
	fields := HeaderFields(header)
	get := func(name string) ([]byte, bool) {
		for _, f := range fields {
			if f.Is(name) {
				return Unfold(f.Value), true
			}
		}
		return nil, false
	}
	appendField := func(out []byte, name string) []byte {
		value, ok := get(name)
		return wire.AppendNString(out, value, ok)
	}
	addresses := func(name string) []envelopeAddress {
		value, _ := get(name)
		return parseAddresses(value)
	}

	out = append(out, '(')
	out = appendField(out, "Date")
	out = append(out, ' ')
	out = appendField(out, "Subject")
	for _, name := range []string{"From", "Sender", "Reply-To", "To", "Cc", "Bcc"} {
		list := addresses(name)
		if len(list) == 0 && (name == "Sender" || name == "Reply-To") {
			// RFC 3501 section 7.4.2: From stands in for these two.
			list = addresses("From")
		}
		out = append(out, ' ')
		out = appendAddresses(out, list)
	}
	out = append(out, ' ')
	out = appendField(out, "In-Reply-To")
	out = append(out, ' ')
	out = appendField(out, "Message-ID")
	return append(out, ')')
}

func appendAddresses(out []byte, list []envelopeAddress) []byte {
	if len(list) == 0 {
		return append(out, "NIL"...)
	}
	out = append(out, '(')
	for _, a := range list {
		out = append(out, '(')
		out = wire.AppendNString(out, a.name, len(a.name) > 0)
		out = append(out, " NIL "...)
		out = wire.AppendString(out, a.mailbox)
		out = append(out, ' ')
		out = wire.AppendString(out, a.host)
		out = append(out, ')')
	}
	return append(out, ')')
}

// splitAddresses cuts a list at the commas between addresses and leaves out
// the names of groups.
func splitAddresses(value []byte) [][]byte {
	var items [][]byte
	start, comments := 0, 0
	quoted, escaped, angle := false, false, false
	for i, c := range value {
		if escaped {
			escaped = false
			continue
		}
		switch {
		case c == '\\' && (quoted || comments > 0):
			escaped = true
		case c == '"' && comments == 0:
			quoted = !quoted
		case quoted:
		case c == '(':
			comments++
		case comments > 0:
			if c == ')' {
				comments--
			}
		case c == '<':
			angle = true
		case c == '>':
			angle = false
		case c == ':' && !angle:
			start = i + 1
		case (c == ',' || c == ';') && !angle:
			items = append(items, value[start:i])
			start = i + 1
		}
	}
	return append(items, value[start:])
}

// cleanPhrase takes the quotes, escapes and comments out of a display name.
func cleanPhrase(raw []byte) []byte {
	var out []byte
	quoted, comments := false, 0
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case c == '\\' && quoted && i+1 < len(raw):
			i++
			out = append(out, raw[i])
		case c == '"' && comments == 0:
			quoted = !quoted
		case c == '(' && !quoted:
			comments++
		case c == ')' && !quoted && comments > 0:
			comments--
		case comments == 0:
			out = append(out, c)
		}
	}
	return wire.TrimSpace(out)
}

// firstComment is the name in "ana@example.com (Ana)".
func firstComment(raw []byte) []byte {
	_, rest, _ := bytes.Cut(raw, []byte("("))
	comment, _, closed := bytes.Cut(rest, []byte(")"))
	if !closed {
		return nil
	}
	return wire.TrimSpace(comment)
}

func parseAddresses(value []byte) []envelopeAddress {
	var list []envelopeAddress
	for _, item := range splitAddresses(value) {
		item = wire.TrimSpace(item)
		if len(item) == 0 {
			continue
		}
		var name, address []byte
		if open := angleStart(item); open >= 0 {
			address, _, _ = bytes.Cut(item[open+1:], []byte(">"))
			if bytes.HasPrefix(address, []byte("@")) {
				// An obsolete route: "@relay.example:ana@example.com".
				if _, rest, ok := bytes.Cut(address, []byte(":")); ok {
					address = rest
				}
			}
			name, address = cleanPhrase(item[:open]), wire.TrimSpace(address)
		} else {
			name = firstComment(item)
			address = withoutSpace(cleanPhrase(item))
		}
		if len(address) == 0 {
			continue
		}
		mailbox, host := address, []byte("MISSING_DOMAIN")
		if at := bytes.LastIndexByte(address, '@'); at >= 0 {
			mailbox, host = address[:at], address[at+1:]
		}
		list = append(list, envelopeAddress{name, mailbox, host})
	}
	return list
}

func withoutSpace(b []byte) []byte {
	return slices.DeleteFunc(bytes.Clone(b), func(c byte) bool { return len(wire.TrimSpace([]byte{c})) == 0 })
}

// angleStart is where the "<" of an address is, -1 when there is none outside
// of quotes.
func angleStart(item []byte) int {
	quoted, escaped := false, false
	for i, c := range item {
		switch {
		case escaped:
			escaped = false
		case c == '\\' && quoted:
			escaped = true
		case c == '"':
			quoted = !quoted
		case c == '<' && !quoted:
			return i
		}
	}
	return -1
}

// rawHeader is the value of the first field with the name, in one line but
// not decoded.
func rawHeader(part *mailparse.Part, name string) ([]byte, bool) {
	for _, h := range part.Headers() {
		if h.Is(name) {
			return Unfold(h.Value), true
		}
	}
	return nil, false
}

func lineCount(body []byte) int {
	n := bytes.Count(body, []byte("\n"))
	if len(body) > 0 && !bytes.HasSuffix(body, []byte("\n")) {
		n++
	}
	return n
}

func appendParams(out []byte, params []mailparse.Param) []byte {
	if len(params) == 0 {
		return append(out, "NIL"...)
	}
	for i, p := range params {
		if i == 0 {
			out = append(out, '(')
		} else {
			out = append(out, ' ')
		}
		out = wire.AppendString(out, p.Name)
		out = append(out, ' ')
		out = wire.AppendString(out, p.Value)
	}
	return append(out, ')')
}

// typeParams are the parameters of a Content-Type, whose names go out in
// upper case.
func typeParams(ct *mailparse.ContentType) []mailparse.Param {
	if ct == nil {
		return nil
	}
	params := make([]mailparse.Param, len(ct.Params))
	for i, p := range ct.Params {
		params[i] = mailparse.Param{Name: wire.Upper(p.Name), Value: p.Value}
	}
	return params
}

func appendDisposition(out []byte, part *mailparse.Part) []byte {
	disposition := part.Disposition()
	if disposition == nil {
		return append(out, "NIL"...)
	}
	out = append(out, '(')
	out = wire.AppendString(out, disposition.Type)
	out = append(out, ' ')
	out = appendParams(out, disposition.Params)
	return append(out, ')')
}

// appendFallbackStructure stands for content that cannot be read as a
// message.
func appendFallbackStructure(out []byte, size int) []byte {
	return fmt.Appendf(out, `("TEXT" "PLAIN" ("CHARSET" "us-ascii") NIL NIL "7BIT" %d 0)`, size)
}

// appendBodyStructure writes the BODYSTRUCTURE of a part or, without the
// extension data, its BODY.
func appendBodyStructure(out []byte, part *mailparse.Part, extended bool) []byte {
	ct := part.ContentType()
	if part.IsMultipart() {
		return appendMultipart(out, part, ct, extended)
	}
	mainType, subtype := "TEXT", "PLAIN"
	if ct != nil {
		mainType, subtype = wire.Upper(ct.Type), wire.Upper(ct.Subtype)
		if subtype == "" && mainType == "TEXT" {
			subtype = "PLAIN"
		} else if subtype == "" {
			subtype = "OCTET-STREAM"
		}
	}
	params := typeParams(ct)
	if _, ok := ct.Param("charset"); !ok && mainType == "TEXT" {
		params = append(params, mailparse.Param{Name: "CHARSET", Value: "us-ascii"})
	}
	encoding, _ := rawHeader(part, "Content-Transfer-Encoding")
	if len(encoding) == 0 {
		encoding = []byte("7BIT")
	}
	body := part.RawBody()

	out = append(out, '(')
	out = wire.AppendString(out, mainType)
	out = append(out, ' ')
	out = wire.AppendString(out, subtype)
	out = append(out, ' ')
	out = appendParams(out, params)
	for _, name := range []string{"Content-ID", "Content-Description"} {
		value, ok := rawHeader(part, name)
		out = append(out, ' ')
		out = wire.AppendNString(out, value, ok)
	}
	out = append(out, ' ')
	out = wire.AppendString(out, wire.Upper(string(encoding)))
	out = fmt.Appendf(out, " %d", len(body))

	if mainType == "TEXT" {
		out = fmt.Appendf(out, " %d", lineCount(body))
	} else if nested := part.Nested(); nested != nil && mainType == "MESSAGE" && subtype == "RFC822" {
		out = append(out, ' ')
		out = appendEnvelope(out, nested.Root().RawHeaders())
		out = append(out, ' ')
		out = appendBodyStructure(out, nested.Root(), extended)
		out = fmt.Appendf(out, " %d", lineCount(body))
	}

	if extended {
		out = append(out, " NIL "...)
		out = appendDisposition(out, part)
		out = append(out, " NIL NIL"...)
	}
	return append(out, ')')
}

func appendMultipart(out []byte, part *mailparse.Part, ct *mailparse.ContentType, extended bool) []byte {
	out = append(out, '(')
	children := part.Children()
	for _, child := range children {
		out = appendBodyStructure(out, child, extended)
	}
	if len(children) == 0 {
		out = appendFallbackStructure(out, 0)
	}
	subtype := "MIXED"
	if ct != nil && ct.Subtype != "" {
		subtype = wire.Upper(ct.Subtype)
	}
	out = append(out, ' ')
	out = wire.AppendString(out, subtype)
	if extended {
		out = append(out, ' ')
		out = appendParams(out, typeParams(ct))
		out = append(out, ' ')
		out = appendDisposition(out, part)
		out = append(out, " NIL NIL"...)
	}
	return append(out, ')')
}

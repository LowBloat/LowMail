package mailstore

import (
	"bytes"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// HeaderEnd is where the text of a message starts: after the blank line that
// ends the header, or at the end when there is none.
func HeaderEnd(raw []byte) int {
	for i := 0; ; {
		rest := raw[i:]
		if bytes.HasPrefix(rest, []byte("\r\n")) {
			return i + 2
		}
		if bytes.HasPrefix(rest, []byte("\n")) {
			return i + 1
		}
		line := bytes.IndexByte(rest, '\n')
		if line < 0 {
			return len(raw)
		}
		i += line + 1
	}
}

// RawField is a header field as it is written. It shares memory with the
// message.
type RawField struct {
	// Name has no white space around it.
	Name string
	// Raw is the whole field: name, folding and line break.
	Raw []byte
	// Value is everything after the colon, folding included.
	Value []byte
}

// Is says whether the field has the name, in any letter case.
func (f RawField) Is(name string) bool { return wire.EqualFold(f.Name, name) }

// HeaderFields takes a header apart, up to its first blank line. Lines that
// are no field are skipped.
func HeaderFields(header []byte) []RawField {
	type span struct{ start, colon, end int }
	var spans []span
	for i := 0; i < len(header); {
		end := len(header)
		if n := bytes.IndexByte(header[i:], '\n'); n >= 0 {
			end = i + n + 1
		}
		line := wire.TrimEOL(header[i:end])
		if len(line) == 0 {
			break
		}
		if line[0] == ' ' || line[0] == '\t' {
			if len(spans) > 0 {
				spans[len(spans)-1].end = end
			}
		} else if colon := bytes.IndexByte(line, ':'); colon >= 0 {
			spans = append(spans, span{i, i + colon, end})
		}
		i = end
	}
	fields := make([]RawField, len(spans))
	for i, s := range spans {
		fields[i] = RawField{
			Name:  string(wire.TrimSpace(header[s.start:s.colon])),
			Raw:   header[s.start:s.end:s.end],
			Value: header[s.colon+1 : s.end : s.end],
		}
	}
	return fields
}

// Unfold takes the line breaks out of a value, and the white space around it.
func Unfold(value []byte) []byte {
	joined := make([]byte, 0, len(value))
	for _, c := range value {
		if c != '\r' && c != '\n' {
			joined = append(joined, c)
		}
	}
	return wire.TrimSpace(joined)
}

// DecodeText is the value of any field with its RFC 2047 encoded words
// decoded, for searches in the header.
func DecodeText(value []byte) string { return mailparse.ParseText(value) }

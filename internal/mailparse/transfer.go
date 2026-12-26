package mailparse

import "bytes"

// Encoding is a Content-Transfer-Encoding.
type Encoding uint8

const (
	// EncodingNone is for 7bit, 8bit and binary, and for the names that are
	// not known.
	EncodingNone Encoding = iota
	EncodingBase64
	EncodingQuotedPrintable
)

func parseEncoding(value []byte) Encoding {
	name, _, _ := bytes.Cut(value, []byte("("))
	switch lowerASCII(string(bytes.TrimSpace(name))) {
	case "base64":
		return EncodingBase64
	case "quoted-printable":
		return EncodingQuotedPrintable
	}
	return EncodingNone
}

// Decode undoes the encoding of a body. Nothing is an error: base64 goes on
// after garbage, and a broken quoted-printable escape stays as written. The
// result may share memory with the body.
func (e Encoding) Decode(body []byte) []byte {
	switch e {
	case EncodingBase64:
		decoded, _ := decodeBase64(body, true)
		return decoded
	case EncodingQuotedPrintable:
		return decodeQuotedPrintable(body)
	}
	return body
}

func (e Encoding) decodedLen(body []byte) int {
	if e != EncodingBase64 {
		return len(e.Decode(body))
	}
	length, pending := 0, 0
	for _, c := range body {
		switch {
		case base64Values[c] < 64:
			if pending++; pending == 4 {
				length, pending = length+3, 0
			}
		case c == '=':
			length, pending = length+max(pending-1, 0), 0
		}
	}
	return length + max(pending-1, 0)
}

const (
	base64Space   = 64
	base64Garbage = 65
)

// base64Values has the value of each digit.
var base64Values = func() (t [256]byte) {
	for i := range t {
		t[i] = base64Garbage
	}
	for _, c := range " \t\r\n\v\f" {
		t[c] = base64Space
	}
	for i, c := range "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/" {
		t[c] = byte(i)
	}
	return t
}()

// decodeBase64 decodes base64 with missing padding, or with some in the
// middle where two encoded texts were put together. Other characters are
// skipped as garbage or make it answer false.
func decodeBase64(text []byte, garbage bool) ([]byte, bool) {
	out := make([]byte, 0, len(text)/4*3+2)
	var word uint32
	pending := 0
	flush := func() {
		switch pending {
		case 2:
			out = append(out, byte(word>>4))
		case 3:
			out = append(out, byte(word>>10), byte(word>>2))
		}
		word, pending = 0, 0
	}
	for i := 0; i < len(text); i++ {
		// Whole groups of four, which nearly all of the text is.
		if pending == 0 {
			for i+4 <= len(text) {
				a, b, c, d := base64Values[text[i]], base64Values[text[i+1]], base64Values[text[i+2]], base64Values[text[i+3]]
				if a|b|c|d >= 64 {
					break
				}
				out = append(out, a<<2|b>>4, b<<4|c>>2, c<<6|d)
				i += 4
			}
			if i == len(text) {
				break
			}
		}
		switch v := base64Values[text[i]]; {
		case v < 64:
			word = word<<6 | uint32(v)
			if pending++; pending == 4 {
				out = append(out, byte(word>>16), byte(word>>8), byte(word))
				word, pending = 0, 0
			}
		case text[i] == '=':
			flush()
		case v == base64Garbage && !garbage:
			return nil, false
		}
	}
	flush()
	return out, true
}

// decodeQuotedPrintable decodes a body (RFC 2045 section 6.7).
func decodeQuotedPrintable(body []byte) []byte {
	out := make([]byte, 0, len(body))
	// What is before keep was written on purpose. Blanks after it that end
	// a line were added on the way and go.
	keep := 0
	trim := func() {
		for len(out) > keep && isBlank(out[len(out)-1]) {
			out = out[:len(out)-1]
		}
	}
	for i := 0; i < len(body); i++ {
		switch c := body[i]; c {
		case '=':
			if b, ok := hexPair(body[i+1:]); ok {
				out = append(out, b)
				i += 2
			} else if n, ok := softBreak(body[i+1:]); ok {
				i += n
			} else {
				out = append(out, '=')
				if i++; body[i] != '\r' {
					out = append(out, body[i])
				}
			}
			keep = len(out)
		case '\n':
			trim()
			if i > 0 && body[i-1] == '\r' {
				out = append(out, '\r')
			}
			out = append(out, '\n')
			keep = len(out)
		case '\r':
		default:
			out = append(out, c)
		}
	}
	trim()
	return out
}

// softBreak is the length of the blanks and the line break, or the end of
// the body, after a "=" that ends a line.
func softBreak(after []byte) (int, bool) {
	n := 0
	for n < len(after) && isBlank(after[n]) {
		n++
	}
	switch rest := after[n:]; {
	case len(rest) == 0:
		return n, true
	case rest[0] == '\n':
		return n + 1, true
	case bytes.HasPrefix(rest, []byte("\r\n")):
		return n + 2, true
	}
	return 0, false
}

// decodePercent decodes the "%" escapes of RFC 2231, false when one is
// broken. One that is cut off at the end is left out.
func decodePercent(text string) ([]byte, bool) {
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		if text[i] != '%' {
			out = append(out, text[i])
			continue
		}
		rest := []byte(text[i+1 : min(i+3, len(text))])
		b, ok := hexPair(rest)
		if !ok {
			if len(rest) == 1 {
				_, ok = hexDigit(rest[0])
			}
			return out, ok || len(rest) == 0
		}
		out = append(out, b)
		i += 2
	}
	return out, true
}

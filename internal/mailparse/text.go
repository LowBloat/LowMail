package mailparse

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

const fold = " \t\r\n"

// ParseText reads free text, as in Subject: it undoes the folding and
// decodes the RFC 2047 encoded words. What is not a valid encoded word stays
// as it is written. Like the other functions that read values it takes what
// follows the colon of a field, and leaves what comes after the field.
func ParseText(value []byte) string {
	value = bytes.Trim(value[:fieldEnd(value, 0)], fold)
	if !bytes.ContainsAny(value, "\r\n") && !bytes.Contains(value, []byte("=?")) {
		return lossy(value)
	}
	var out strings.Builder
	// word has the bytes of the encoded words read last: adjacent ones in
	// the same charset are converted together, because some programs split a
	// character between two words.
	var word []byte
	charset := ""
	endWord := func() {
		if charset != "" {
			out.WriteString(decodeCharset(charset, word))
			word, charset = word[:0], ""
		}
	}
	for i := 0; i < len(value); {
		// The space between two encoded words is not part of the text.
		at := i
		for at < len(value) && isFold(value[at]) {
			at++
		}
		if at == i || charset != "" {
			if w, n, ok := parseEncodedWord(value[at:]); ok {
				if decoded, ok := w.decode(); ok {
					if !strings.EqualFold(charset, w.charset) {
						endWord()
					}
					word, charset = append(word, decoded...), w.charset
					i = at + n
					continue
				}
			}
		}
		endWord()
		if at > i {
			if bytes.ContainsAny(value[i:at], "\r\n") {
				out.WriteByte(' ')
			} else {
				out.Write(value[i:at])
			}
			i = at
			continue
		}
		end := len(value)
		if n := bytes.IndexAny(value[i+1:], "=\r\n"); n >= 0 {
			end = i + 1 + n
		}
		text := value[i:end]
		if end < len(value) && value[end] != '=' {
			text = bytes.TrimRight(text, fold)
		}
		out.WriteString(lossy(text))
		i += len(text)
	}
	endWord()
	return out.String()
}

func isFold(c byte) bool { return strings.IndexByte(fold, c) >= 0 }

// maxWord is the longest charset or text of an encoded word that is read.
// RFC 2047 allows 75 characters for the whole word, but many programs do not
// care.
const maxWord = 998

// encodedWord is "=?charset?encoding?text?=".
type encodedWord struct {
	charset string
	base64  bool
	text    []byte
}

// parseEncodedWord reads the encoded word at the start of b, and answers how
// long it is.
func parseEncodedWord(b []byte) (w encodedWord, length int, ok bool) {
	if !bytes.HasPrefix(b, []byte("=?")) {
		return w, 0, false
	}
	rest := b[2:]
	end := bytes.IndexByte(rest[:min(len(rest), maxWord)], '?')
	if end <= 0 || len(rest) < end+3 || rest[end+2] != '?' {
		return w, 0, false
	}
	for _, c := range rest[:end] {
		if c <= ' ' || c >= 0x7f {
			return w, 0, false
		}
	}
	// RFC 2231 section 5: "charset*language".
	charset, _, _ := bytes.Cut(rest[:end], []byte("*"))
	if len(charset) == 0 {
		return w, 0, false
	}
	switch rest[end+1] {
	case 'b', 'B':
		w.base64 = true
	case 'q', 'Q':
	default:
		return w, 0, false
	}
	rest = rest[end+3:]
	end = bytes.Index(rest[:min(len(rest), maxWord+1)], []byte("?="))
	if end < 0 {
		return w, 0, false
	}
	w.charset, w.text = string(charset), rest[:end]
	return w, len(b) - len(rest) + end + 2, true
}

func (w encodedWord) decode() ([]byte, bool) {
	if w.base64 {
		return decodeBase64(w.text, false)
	}
	return decodeQ(w.text)
}

// decodeQ decodes the Q encoding of RFC 2047, false when an escape is
// broken.
func decodeQ(text []byte) ([]byte, bool) {
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case '_':
			out = append(out, ' ')
		case '=':
			b, ok := hexPair(text[i+1:])
			if !ok {
				return nil, false
			}
			out = append(out, b)
			i += 2
		case '\r':
		case '\n':
			// Folding inside of the word.
			for i+1 < len(text) && isBlank(text[i+1]) {
				i++
			}
		default:
			out = append(out, c)
		}
	}
	return out, true
}

func hexPair(b []byte) (byte, bool) {
	if len(b) < 2 {
		return 0, false
	}
	high, ok1 := hexDigit(b[0])
	low, ok2 := hexDigit(b[1])
	return high<<4 | low, ok1 && ok2
}

func hexDigit(c byte) (byte, bool) {
	switch {
	case isDigit(c):
		return c - '0', true
	case c|0x20 >= 'a' && c|0x20 <= 'f':
		return c | 0x20 - 'a' + 10, true
	}
	return 0, false
}

// lossy makes a string of what should be UTF-8, with U+FFFD in the place of
// each sequence that is not.
func lossy(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return decodeUTF8(b)
}

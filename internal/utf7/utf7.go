// Package utf7 reads and writes the modified UTF-7 of IMAP mailbox names
// (RFC 3501, section 5.1.3).
package utf7

import (
	"encoding/base64"
	"strings"
	"unicode/utf16"
)

// alphabet is that of base64 with "," for "/".
const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+,"

var encoding = base64.NewEncoding(alphabet).WithPadding(base64.NoPadding)

// Encode writes a folder name for the server.
func Encode(name string) string {
	var out strings.Builder
	var pending []byte
	flush := func() {
		if len(pending) > 0 {
			out.WriteString("&" + encoding.EncodeToString(pending) + "-")
			pending = pending[:0]
		}
	}
	for _, c := range name {
		if c < ' ' || c > '~' {
			for _, unit := range utf16.AppendRune(nil, c) {
				pending = append(pending, byte(unit>>8), byte(unit))
			}
			continue
		}
		flush()
		out.WriteRune(c)
		if c == '&' {
			out.WriteByte('-')
		}
	}
	flush()
	return out.String()
}

// Decode reads a folder name from the server. Invalid sequences are kept as
// they are.
func Decode(name string) string {
	var out strings.Builder
	for {
		before, after, found := strings.Cut(name, "&")
		out.WriteString(before)
		if !found {
			return out.String()
		}
		encoded, rest, found := strings.Cut(after, "-")
		if !found {
			out.WriteString("&" + after)
			return out.String()
		}
		if encoded == "" {
			out.WriteByte('&')
		} else if text, ok := decodeRun(encoded); ok {
			out.WriteString(text)
		} else {
			out.WriteString("&" + encoded + "-")
		}
		name = rest
	}
}

func decodeRun(encoded string) (string, bool) {
	var units []uint16
	bits, count := uint32(0), 0
	for _, c := range []byte(encoded) {
		v := strings.IndexByte(alphabet, c)
		if v < 0 {
			return "", false
		}
		bits, count = bits<<6|uint32(v), count+6
		if count >= 16 {
			count -= 16
			units = append(units, uint16(bits>>count))
		}
	}
	// Up to seven bits are left as padding; more are half a character.
	if count >= 8 {
		return "", false
	}
	var out strings.Builder
	for i := 0; i < len(units); i++ {
		c := rune(units[i])
		if utf16.IsSurrogate(c) {
			if i+1 == len(units) {
				return "", false
			}
			i++
			if c = utf16.DecodeRune(c, rune(units[i])); c == '\uFFFD' {
				return "", false
			}
		}
		out.WriteRune(c)
	}
	return out.String(), true
}

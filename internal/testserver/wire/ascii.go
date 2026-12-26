package wire

import (
	"bytes"
	"unicode/utf8"

	"golang.org/x/text/encoding/unicode"
)

// asciiSpace is the white space of the protocols: no vertical tab and
// nothing outside of ASCII.
const asciiSpace = " \t\n\f\r"

// EqualFold compares names, flags and keywords in any letter case. Only ASCII
// letters have a case in the mail protocols: strings.EqualFold takes the
// Kelvin sign for a "k".
func EqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if lower(a[i]) != lower(b[i]) {
			return false
		}
	}
	return true
}

// Lower makes the ASCII letters lower case, as for account names.
func Lower(s string) string { return mapBytes(s, lower) }

// Upper makes the ASCII letters upper case, as for command names.
func Upper(s string) string { return mapBytes(s, upper) }

func lower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func upper(c byte) byte {
	if c >= 'a' && c <= 'z' {
		return c - ('a' - 'A')
	}
	return c
}

func mapBytes(s string, f func(byte) byte) string {
	out := []byte(s)
	for i, c := range out {
		out[i] = f(c)
	}
	return string(out)
}

// TrimSpace takes the ASCII white space off both ends.
func TrimSpace(b []byte) []byte { return bytes.Trim(b, asciiSpace) }

// Text is what a client sent as a string in valid UTF-8, with U+FFFD for each
// sequence that is not.
func Text(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	out, _ := unicode.UTF8.NewDecoder().Bytes(b)
	return string(out)
}

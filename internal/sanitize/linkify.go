// How addresses are found in text follows linkify
// (https://github.com/robinst/linkify).
//
// SPDX-FileCopyrightText: 2017 Robin Stocker
// SPDX-License-Identifier: Apache-2.0 OR MIT

package sanitize

import (
	"strings"
	"unicode/utf8"
)

// findLink finds the first web or e-mail address in a text (RFC 3986 and
// RFC 6531, international names included) and leaves out what is likely the
// sentence's and not the address's: a full stop at the end, the bracket or
// quote closing one before the address. start is negative when there is
// none.
func findLink(text string) (start, end int, email bool) {
	for i := 0; i < len(text); i++ {
		n := strings.IndexAny(text[i:], ":@")
		if n < 0 {
			break
		}
		i += n
		if email = text[i] == '@'; email {
			start, end = emailAt(text, i)
		} else {
			start, end = urlAt(text, i)
		}
		if start >= 0 {
			return start, end, email
		}
	}
	return -1, -1, false
}

// emailAt reads the address around the @ at index at.
func emailAt(text string, at int) (start, end int) {
	start = localPartStart(text[:at])
	if start < 0 {
		return -1, -1
	}
	n, dot := authorityEnd(text[at+1:], false, true, false)
	if n < 0 || dot < 0 {
		return -1, -1
	}
	return start, at + 1 + n
}

func localPartStart(text string) int {
	first, boundary := -1, true
	for i := len(text); i > 0; {
		r, size := utf8.DecodeLastRuneInString(text[:i])
		i -= size
		switch {
		case isLetter(r) || isDigit(r) || r >= 0x80 || strings.ContainsRune("!#$%&'*+-/=?^_`{|}~", r):
			first, boundary = i, false
		case r == '.' && !boundary:
			boundary = true
		case r == '@':
			// In "@me@a.com", me@a.com is not the address.
			return -1
		default:
			return first
		}
	}
	return first
}

// urlAt reads the address around the "://" at index colon.
func urlAt(text string, colon int) (start, end int) {
	after, ok := strings.CutPrefix(text[colon:], "://")
	if !ok || after == "" {
		return -1, -1
	}
	start, quote := schemeStart(text[:colon])
	if start < 0 {
		return -1, -1
	}
	host := false
	switch text[start:colon] {
	case "https", "http", "ftp", "ssh":
		host = true
	}
	authority, _ := authorityEnd(after, true, host, true)
	if authority < 0 {
		return -1, -1
	}
	n := authority + pathEnd(after[authority:], quote)
	if n == 0 {
		return -1, -1
	}
	return start, colon + len("://") + n
}

// schemeStart finds where the scheme that ends the text starts, and the
// quote before it.
func schemeStart(text string) (start int, quote byte) {
	start, digit := -1, -1
loop:
	for i := len(text) - 1; i >= 0; i-- {
		switch c := text[i]; {
		case isLetter(rune(c)):
			start = i
		case isDigit(rune(c)):
			digit = i
		case c == '+' || c == '-' || c == '.':
		case c == '@':
			return -1, 0
		case c == '\'' || c == '"':
			quote = c
			break loop
		default:
			break loop
		}
	}
	// "abc://foo" is not the address in "1abc://foo". ".abc://foo" is fine:
	// a full stop is more of a separator.
	if start > 0 && digit == start-1 {
		return -1, quote
	}
	return start, quote
}

// authorityEnd reads [userinfo@]host[:port]. It returns where it ends and
// where the last dot of the host is, negative when it is no authority or has
// no dot. Without needHost anything goes that an authority may contain, for
// schemes that name other things than hosts.
func authorityEnd(text string, userinfo, needHost, port bool) (end, lastDot int) {
	dot, dots := -1, 0
	lastDot = -1
	dotAllowed, hyphenAllowed, numeric, isHost, ended := false, false, true, true, false
loop:
	for i, r := range text {
		last := false
		switch {
		case isLetter(r) || r >= 0x80 || isDigit(r):
			// May start or end a label.
			dotAllowed, hyphenAllowed = true, true
			if !isDigit(r) {
				lastDot, numeric = dot, false
			} else if lastDot != dot {
				lastDot = dot
				dots++
			}
			if ended {
				isHost = false
			}
			last = !needHost || !ended
		case r == '-':
			// Not at the start of a label nor at its end.
			if !hyphenAllowed {
				isHost = false
			}
			dotAllowed, numeric = false, false
			last = !needHost
		case r == '.':
			if !dotAllowed {
				// An empty label.
				ended = true
			}
			dotAllowed, hyphenAllowed = false, false
			dot = i
		case r == '_' || r == '~':
			// Not in host names, and no delimiters either.
			isHost = false
		case strings.ContainsRune("!$&'()*+,;=", r):
			ended = true
			if !userinfo && needHost {
				break loop
			}
		case r == ':':
			// In the user info, or a port follows.
			if !userinfo && !port {
				break loop
			}
			dot = lastDot
		case r == '@':
			if !userinfo {
				return -1, -1
			}
			// All of it was user info: the host starts here.
			userinfo = false
			dot, lastDot = -1, -1
			dotAllowed, hyphenAllowed, numeric, isHost, ended = false, false, true, true, false
		case r == '/':
			if !needHost {
				end = i
			}
			break loop
		default:
			break loop
		}
		if last {
			end = i + utf8.RuneLen(r)
		}
	}
	if !needHost {
		return end, lastDot
	}
	if !isHost {
		return -1, -1
	}
	if numeric {
		// An IPv4 address has four numbers.
		if dots != 3 {
			return -1, -1
		}
	} else if lastDot >= 0 && !validSuffix(text[lastDot+1:]) {
		return -1, -1
	}
	return end, lastDot
}

// validSuffix: a top-level domain starts with two letters; abc@v1.1 is no
// address.
func validSuffix(s string) bool {
	return len(s) >= 2 && isLetter(rune(s[0])) && isLetter(rune(s[1]))
}

// pathEnd finds where the path and query after an authority end. Brackets
// have to come in pairs; quote closes one before the address.
func pathEnd(text string, quote byte) int {
	if !strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "?") {
		return 0
	}
	end := 0
	round, square, curly := 0, 0, 0
	apostrophe := false
	previous := true
	for i, r := range text {
		last := true
		switch {
		case r <= ' ', r >= 0x7f && r <= 0x9f, strings.ContainsRune("|\"<>`", r):
			// Never part of an address.
			return end
		case strings.ContainsRune("?!.,:;*", r):
			// Allowed at the end too, but there they belong to the sentence.
			last = false
		case r == '/':
			last = previous
		case r == '(':
			round++
			last = false
		case r == ')':
			round--
		case r == '[':
			square++
			last = false
		case r == ']':
			square--
		case r == '{':
			curly++
			last = false
		case r == '}':
			curly--
		case r == rune(quote):
			return end
		case r == '\'':
			apostrophe = !apostrophe
			last = !apostrophe
		}
		if round < 0 || square < 0 || curly < 0 {
			return end
		}
		if last {
			end = i + utf8.RuneLen(r)
		}
		previous = last
	}
	return end
}

func isLetter(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

func isDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

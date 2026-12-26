// How header fields are folded and encoded follows mail-builder
// (https://github.com/stalwartlabs/mail-builder).
//
// SPDX-FileCopyrightText: 2020 Stalwart Labs LLC <hello@stalw.art>
// SPDX-License-Identifier: Apache-2.0 OR MIT

package compose

import (
	"bytes"
	"encoding/base64"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/model"
)

const (
	// maxLine is the length lines of a header field stay within (RFC 5322
	// section 2.1.1) and maxEncodedLine that of those with encoded words
	// (RFC 2047 section 2).
	maxLine        = 78
	maxEncodedLine = 76
	// maxWord is the longest an encoded word may be.
	maxWord = 75
	// maxParameter is how long a section of a parameter gets.
	maxParameter = 75
	// maxUnbroken is the longest text without a space that goes in a field
	// as it is: servers may refuse or cut lines over 998 characters.
	maxUnbroken = 900
)

// fieldWriter writes the value of a header field. It takes atoms, which stay
// whole, and the separators between them, where it breaks lines that get too
// long.
type fieldWriter struct {
	out *bytes.Buffer
	// column is the length of the line so far, and start the column its
	// first atom is at: a line is not broken before that one.
	column, start int
	// separator goes before the next atom: "", " " or "; ".
	separator string
	// encoded: the line has an encoded word.
	encoded bool
}

// field writes a header field; value writes what follows its name.
func field(out *bytes.Buffer, name string, value func(*fieldWriter)) {
	out.WriteString(name)
	out.WriteString(": ")
	w := &fieldWriter{out: out, column: len(name) + 2, start: len(name) + 2}
	value(w)
	out.WriteString("\r\n")
}

func (w *fieldWriter) limit() int {
	if w.encoded {
		return maxEncodedLine
	}
	return maxLine
}

func (w *fieldWriter) write(s string) {
	w.out.WriteString(s)
	w.column += len(s)
}

// fits says whether n more characters may go on this line.
func (w *fieldWriter) fits(n int) bool { return w.column <= w.start || w.column+n <= w.limit() }

// newLine breaks the line; it goes on after indent.
func (w *fieldWriter) newLine(indent string) {
	w.out.WriteString("\r\n" + indent)
	w.column, w.start, w.encoded = len(indent), len(indent), false
}

// atom prepares for an atom of n characters: writes the separator, on this
// line or with a new one.
func (w *fieldWriter) atom(n int) {
	switch {
	case w.separator == "":
	case w.fits(len(w.separator) + n):
		w.write(w.separator)
	default:
		w.out.WriteString(strings.TrimSuffix(w.separator, " "))
		w.newLine(" ")
	}
	w.separator = ""
}

// space writes white space that is part of the value before an atom of n
// characters, on a new line when the atom does not fit on this one:
// unfolding gives the value back.
func (w *fieldWriter) space(blank string, n int) {
	if blank == "" {
		return
	}
	if w.fits(len(blank) + n) {
		w.write(blank)
	} else {
		w.newLine(blank)
	}
}

// words writes text as it is, broken only at its white space. Each word is
// written by write, which adds as many characters as length says. The last
// one is followed by after more.
func (w *fieldWriter) words(text string, after int, length func(string) int, write func(string)) {
	for text != "" {
		rest := strings.TrimLeft(text, " \t")
		blank := text[:len(text)-len(rest)]
		if rest == "" {
			w.write(blank)
			return
		}
		end := strings.IndexAny(rest, " \t")
		if end < 0 {
			end = len(rest)
		}
		word := rest[:end]
		text = rest[end:]
		n := length(word)
		if text == "" {
			n += after
		}
		w.space(blank, n)
		write(word)
	}
}

// plain writes ASCII text without encoding it.
func (w *fieldWriter) plain(text string) {
	if w.column+len(text) <= w.limit() {
		w.write(text)
		return
	}
	w.words(text, 0, func(word string) int { return len(word) }, w.write)
}

// text writes a value of free text, such as a subject.
func (w *fieldWriter) text(text string) {
	if needsWords(text) {
		w.encodedWords(text, qText)
	} else {
		w.plain(text)
	}
}

// phrase writes a display name.
func (w *fieldWriter) phrase(name string) {
	if needsWords(name) {
		w.encodedWords(name, qPhrase)
		return
	}
	n := quotedLen(name)
	w.atom(n)
	w.write(`"`)
	w.quoted(name, n, 0)
	w.write(`"`)
}

// quoted writes the inside of a quoted string that is n characters long with
// its quotes and is followed by after more.
func (w *fieldWriter) quoted(text string, n, after int) {
	if w.fits(n - 1 + after) {
		w.write(escapeQuoted(text))
		return
	}
	w.words(text, after+1, func(word string) int { return quotedLen(word) - 2 }, func(word string) { w.write(escapeQuoted(word)) })
}

var quotedEscapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func escapeQuoted(s string) string { return quotedEscapes.Replace(s) }

func quotedLen(s string) int { return len(s) + strings.Count(s, `\`) + strings.Count(s, `"`) + 2 }

// needsWords says whether header text goes out as encoded words: it is not
// ASCII, it is long, white space at its end would be lost, or it looks like
// an encoded word.
func needsWords(text string) bool {
	return !isASCII(text) || len(text) >= maxLine || strings.HasSuffix(text, " ") || strings.HasSuffix(text, "\t") ||
		strings.Contains(text, "=?")
}

func isASCII[T string | []byte](s T) bool {
	for i := range len(s) {
		if s[i] >= 0x7f {
			return false
		}
	}
	return true
}

// qSet has what the "Q" encoding writes as it is, besides the space, which
// becomes "_".
type qSet [256]bool

func newQSet(plain func(byte) bool) *qSet {
	var set qSet
	for c := range 256 {
		set[c] = plain(byte(c))
	}
	return &set
}

var (
	qText = newQSet(func(c byte) bool { return c >= ' ' && c <= '~' && c != '=' && c != '?' && c != '_' })
	// qPhrase is for words in a display name (RFC 2047 section 5, rule 3).
	qPhrase = newQSet(func(c byte) bool {
		return c == ' ' || isAlphanumeric(c) || strings.IndexByte("!*+-/", c) >= 0
	})
)

func isAlphanumeric(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// prefix is how many bytes of text, whole characters, have an encoding of at
// most budget characters, and how long that is.
func (q *qSet) prefix(text string, budget int) (taken, n int) {
	for taken < len(text) {
		_, size := utf8.DecodeRuneInString(text[taken:])
		add := 0
		for i := range size {
			if add++; !q[text[taken+i]] {
				add += 2
			}
		}
		if n+add > budget {
			break
		}
		taken, n = taken+size, n+add
	}
	return taken, n
}

const upperHex = "0123456789ABCDEF"

func (q *qSet) encode(text string) string {
	var b strings.Builder
	for i := range len(text) {
		switch c := text[i]; {
		case c == ' ':
			b.WriteByte('_')
		case q[c]:
			b.WriteByte(c)
		default:
			b.WriteByte('=')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&15])
		}
	}
	return b.String()
}

// encodedWords writes text as RFC 2047 encoded words of whole characters,
// with "Q" or "B", whichever is shorter.
func (w *fieldWriter) encodedWords(text string, q *qSet) {
	before := "=?utf-8?Q?"
	if isASCII(text) {
		before = "=?us-ascii?Q?"
	}
	minimum := 12 // the longest character
	prefix, encode := q.prefix, q.encode
	if _, n := qText.prefix(text, 3*len(text)); n >= base64.StdEncoding.EncodedLen(len(text)) {
		before, minimum = "=?utf-8?B?", 8
		prefix, encode = base64Prefix, func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	}
	around := len(before) + len("?=")
	for {
		room := maxEncodedLine - w.column - len(w.separator)
		if w.column > w.start && room < maxWord {
			// All of it on this line, or else as much as fits.
			need := around + minimum
			if taken, n := prefix(text, maxWord-around); taken == len(text) {
				need = around + n
			}
			if room < need {
				w.out.WriteString(strings.TrimSuffix(w.separator, " "))
				w.newLine(" ")
				w.separator, room = "", maxEncodedLine-1
			}
		}
		w.write(w.separator)
		w.separator, w.encoded = " ", true
		taken, _ := prefix(text, max(min(room, maxWord)-around, minimum))
		w.write(before + encode(text[:taken]) + "?=")
		if text = text[taken:]; text == "" {
			w.separator = ""
			return
		}
	}
}

func base64Prefix(text string, budget int) (taken, n int) {
	taken = min(budget/4*3, len(text))
	for taken < len(text) && taken > 0 && !utf8.RuneStart(text[taken]) {
		taken--
	}
	return taken, base64.StdEncoding.EncodedLen(taken)
}

// mailbox writes an address, followed by after.
func (w *fieldWriter) mailbox(a model.Address, after string) {
	if name := oneLine(model.Str(a.Name)); strings.TrimSpace(name) != "" {
		w.phrase(name)
		w.separator = " "
	}
	email := addrSpec(a.Email)
	w.atom(len(email) + 2 + len(after))
	w.write("<" + email + ">" + after)
}

func (w *fieldWriter) mailboxes(list []model.Address) {
	for i, a := range list {
		if i == len(list)-1 {
			w.mailbox(a, "")
			return
		}
		w.mailbox(a, ",")
		w.separator = " "
	}
}

func (w *fieldWriter) ids(ids []string) {
	for i, id := range ids {
		if i > 0 {
			w.separator = " "
		}
		w.atom(len(id) + 2)
		w.write("<" + id + ">")
	}
}

// param is a parameter of Content-Type or Content-Disposition.
type param struct{ name, value string }

// parameters writes a value with parameters.
func (w *fieldWriter) parameters(value string, params []param) {
	w.write(value)
	for i, p := range params {
		after := 1 // the semicolon
		if i == len(params)-1 {
			after = 0
		}
		w.separator = "; "
		w.parameter(p, after)
	}
}

func (w *fieldWriter) parameter(p param, after int) {
	if !isASCII(p.value) || strings.ContainsFunc(p.value, func(c rune) bool { return c < ' ' }) || len(p.value) > maxUnbroken {
		w.extendedParameter(p, after)
		return
	}
	n := quotedLen(p.value)
	w.atom(len(p.name) + 1 + n + after)
	w.write(p.name + `="`)
	w.quoted(p.value, n, after)
	w.write(`"`)
}

// extendedParameter writes a parameter as RFC 2231 says, in several sections
// when it is long.
func (w *fieldWriter) extendedParameter(p param, after int) {
	const charset = "UTF-8''"
	value, all := percentPrefix(p.value, 3*len(p.value))
	if before := p.name + "*=" + charset; value == len(p.value) && len(before)+all+after <= maxParameter {
		w.atom(len(before) + all + after)
		w.write(before + percentEncode(p.value))
		return
	}
	rest := p.value
	for section := 0; ; section++ {
		before := p.name + "*" + strconv.Itoa(section) + "*="
		if section == 0 {
			before += charset
		} else {
			w.separator = "; "
		}
		taken, n := percentPrefix(rest, max(maxParameter-len(before)-1, 12))
		last := taken == len(rest)
		if last {
			w.atom(len(before) + n + after)
		} else {
			w.atom(len(before) + n + 1)
		}
		w.write(before + percentEncode(rest[:taken]))
		if last {
			return
		}
		rest = rest[taken:]
	}
}

// percentSet has what an RFC 2231 value holds as it is.
var percentSet = newQSet(func(c byte) bool { return isAlphanumeric(c) || strings.IndexByte("!#$&+-.^_`{|}~", c) >= 0 })

func percentPrefix(text string, budget int) (taken, n int) { return percentSet.prefix(text, budget) }

func percentEncode(text string) string {
	var b strings.Builder
	for i := range len(text) {
		if c := text[i]; percentSet[c] {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&15])
		}
	}
	return b.String()
}

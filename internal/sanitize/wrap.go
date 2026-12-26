// How HTML becomes plain text follows html2text
// (https://github.com/jugglerchris/rust-html2text).
//
// SPDX-FileCopyrightText: 2016 Chris Emerson
// SPDX-License-Identifier: MIT

package sanitize

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// line is a line of text or of a table's border.
type line struct {
	text   string
	width  int
	border *border
}

func (l line) String() string {
	if l.border != nil {
		return l.border.String()
	}
	return l.text
}

// wrapper breaks running text into lines.
type wrapper struct {
	width int
	lines []line
	// line is the one being filled, word what comes next in it, spaces how
	// many go before the word.
	line       []byte
	lineWidth  int
	word       []byte
	wordWidth  int
	spaces     int
	keepSpaces bool // they are from preformatted text
}

func takesSpace(r rune) bool {
	return r == '\u00a0' || !unicode.IsSpace(r)
}

// add writes text. Preformatted text keeps its line breaks and spaces and is
// broken only where a line is full.
func (w *wrapper) add(text string, pre bool) {
	for _, r := range text {
		if !pre && w.wordWidth > 0 && (r == '\u200b' || !takesSpace(r)) {
			w.endWord()
		}
		columns, visible := runeWidth(r)
		switch {
		case r == '\u200b':
		case takesSpace(r):
			if visible {
				w.wordWidth += columns
				w.word = utf8.AppendRune(w.word, r)
			}
		case !pre:
			if w.lineWidth > 0 && w.spaces == 0 {
				w.spaces, w.keepSpaces = 1, false
			}
		case r == '\n':
			w.endWord()
			w.breakLine()
			w.spaces = 0
		case r == '\t':
			w.endWord()
			w.tab()
		case visible && len(w.word) == 0:
			w.spaces, w.keepSpaces = w.spaces+columns, true
		case visible:
			w.word = utf8.AppendRune(w.word, r)
			w.wordWidth += columns
		}
	}
}

func (w *wrapper) tab() {
	column := w.lineWidth + w.spaces
	for moved := false; !moved || column%8 != 0; {
		if column >= w.width {
			w.endLine()
			column = 0
			continue
		}
		w.pad(1)
		column++
		moved = true
	}
}

func (w *wrapper) pad(n int) {
	w.line = append(w.line, strings.Repeat(" ", n)...)
	w.lineWidth += n
}

// endWord puts the word in the line, or in the next one when it has no room.
func (w *wrapper) endWord() {
	if len(w.word) == 0 {
		w.wordWidth = 0
		return
	}
	room := max(0, w.width-w.lineWidth)
	if w.spaces+w.wordWidth <= room {
		w.pad(w.spaces)
		w.line = append(w.line, w.word...)
		w.lineWidth += textColumns(string(w.word))
	} else {
		if w.spaces >= room && w.keepSpaces {
			w.spaces -= room
		} else {
			if w.keepSpaces {
				w.pad(w.spaces)
			}
			w.spaces = 0
		}
		w.endLine()
		for w.spaces > 0 {
			n := min(w.spaces, w.width)
			w.pad(n)
			if n == w.width {
				w.endLine()
			}
			w.spaces -= n
		}
		w.breakWord()
	}
	w.spaces = 0
	w.word, w.wordWidth = w.word[:0], 0
}

// breakWord puts a word in the line that may be longer than it.
func (w *wrapper) breakWord() {
	left := w.wordWidth
	word := string(w.word)
	for start := 0; ; {
		if left <= w.width-w.lineWidth {
			w.line = append(w.line, word[start:]...)
			w.lineWidth += textColumns(word[start:])
			return
		}
		end := start
		for end < len(word) {
			r, size := utf8.DecodeRuneInString(word[end:])
			columns, _ := runeWidth(r)
			// A character wider than the line has to go somewhere.
			if w.lineWidth+columns > w.width && w.lineWidth > 0 {
				break
			}
			w.lineWidth += columns
			left -= columns
			end += size
		}
		w.line = append(w.line, word[start:end]...)
		start = end
		if start == len(word) {
			return
		}
		w.breakLine()
	}
}

func (w *wrapper) endLine() {
	if len(w.line) > 0 {
		w.breakLine()
	}
}

func (w *wrapper) breakLine() {
	w.lines = append(w.lines, line{text: string(w.line), width: w.lineWidth})
	w.line, w.lineWidth = w.line[:0], 0
}

// renderer puts what HTML shows in lines of text. Every cell of a table and
// every indented block has its own.
type renderer struct {
	width int
	lines []line
	// content says that some line is not empty: a new block leaves a blank
	// line above it.
	content bool
	// blockEnded: a block ended and what comes next starts another.
	blockEnded bool
	wrapper    *wrapper
	// Inside so many <pre> and struck out elements.
	pre, struck int
}

func (r *renderer) addLine(l line) {
	r.lines = append(r.lines, l)
	r.content = r.content || l.text != "" || l.border != nil && len(l.border.holes) == 0
}

// flush ends the running text.
func (r *renderer) flush() {
	if w := r.wrapper; w != nil {
		r.wrapper = nil
		w.endWord()
		w.endLine()
		for _, l := range w.lines {
			r.addLine(l)
		}
	}
}

func (r *renderer) emptyLine() {
	r.flush()
	r.addLine(line{})
	r.blockEnded = false
}

func (r *renderer) startBlock() {
	r.flush()
	if r.content {
		r.addLine(line{})
	}
	r.blockEnded = false
}

func (r *renderer) lineBreak() {
	if w := r.wrapper; w != nil && w.wordWidth+w.lineWidth > 0 {
		r.flush()
	} else {
		r.emptyLine()
	}
}

// inline adds to the running text.
func (r *renderer) inline(text string) {
	if r.blockEnded {
		if r.pre == 0 && strings.TrimSpace(text) == "" {
			return
		}
		r.startBlock()
	}
	if r.struck > 0 {
		text = strikeOut(text)
	}
	if r.wrapper == nil {
		r.wrapper = &wrapper{width: max(r.width, 1)}
	}
	r.wrapper.add(text, r.pre > 0)
}

func strikeOut(text string) string {
	var out strings.Builder
	for _, c := range text {
		out.WriteRune(c)
		if columns, _ := runeWidth(c); columns > 0 {
			out.WriteRune('\u0336')
		}
	}
	return out.String()
}

func (r *renderer) empty() bool {
	w := r.wrapper
	return len(r.lines) == 0 && (w == nil || len(w.lines)+w.lineWidth+w.wordWidth == 0)
}

// append adds the lines of another renderer, which is not used after that,
// behind a prefix; the first line has one of its own.
func (r *renderer) append(other *renderer, first, rest string) {
	r.flush()
	other.flush()
	prefix := first
	for i := range other.lines {
		l := &other.lines[i]
		if l.border != nil {
			*l = line{text: l.border.String(), width: len(l.border.segments)}
		}
		l.text = prefix + l.text
		l.width += len(prefix)
		r.content = r.content || l.text != ""
		prefix = rest
	}
	if len(r.lines) == 0 {
		r.lines = other.lines
	} else {
		r.lines = append(r.lines, other.lines...)
	}
}

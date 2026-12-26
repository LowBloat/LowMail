package mailparse

import (
	"html"
	"strconv"
	"strings"
	"unicode/utf8"
)

// htmlElement is an element that HTMLToText knows about.
type htmlElement uint8

const (
	otherElement htmlElement = iota
	breakElement
	paragraphElement
	// Of the hidden ones the text is left out.
	headElement
	styleElement
	scriptElement
	templateElement
)

func elementOf(name string) htmlElement {
	switch lowerASCII(name) {
	case "br":
		return breakElement
	case "p":
		return paragraphElement
	case "head":
		return headElement
	case "style":
		return styleElement
	case "script":
		return scriptElement
	case "template":
		return templateElement
	}
	return otherElement
}

// HTMLToText takes the text out of HTML in one pass, for searching and for
// text that is only an envelope (inline OpenPGP): line breaks after <br> and
// </p>, one space for each run of white space, no links or lists.
func HTMLToText(input string) string {
	var out strings.Builder
	out.Grow(len(input) / 2)
	// open says which hidden elements are open.
	var open [templateElement + 1]bool
	hidden := false
	inTag, closing := false, false
	// words counts the words of the tag: only the first is the name.
	words := 0
	// start and end are of the word or tag name that is being read, start
	// < 0 when there is none.
	start, end := -1, 0
	newLine, spaced := true, false
	emit := func() {
		if start < 0 {
			return
		}
		if spaced && !newLine {
			out.WriteByte(' ')
		}
		if text, ok := entity(input[start:end]); ok {
			out.WriteString(text)
		} else {
			out.WriteString(input[start:end])
		}
		start = -1
		newLine, spaced = false, false
	}

	for i := 0; i < len(input); i++ {
		c := input[i]
		switch {
		case c == '<':
			if !inTag {
				emit()
			}
			inTag, closing = true, false
			words, start = 0, -1
		case inTag:
			switch c {
			case '>':
				if words > 0 {
					switch e := elementOf(input[start:end]); e {
					case otherElement:
					case breakElement, paragraphElement:
						if closing || e == breakElement {
							out.WriteByte('\n')
							newLine, spaced = true, false
						}
					default:
						open[e] = !closing
						hidden = open[headElement] || open[styleElement] || open[scriptElement] || open[templateElement]
					}
				}
				inTag, start = false, -1
			case '/':
				if words == 0 {
					closing = true
				}
			case ' ', '\t', '\r', '\n':
				if words == 1 {
					words++
				}
			default:
				if c == '!' && words == 0 && strings.HasPrefix(input[i:], "!--") {
					length := htmlCommentEnd(input[i+1:])
					if length < 0 {
						return out.String()
					}
					i += 1 + length
					inTag = false
					continue
				}
				if words == 0 {
					words, start = 1, i
				}
				if words == 1 {
					end = i + 1
				}
			}
		case hidden:
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			emit()
			spaced = true
		default:
			if c == '&' {
				emit()
			}
			if start < 0 {
				start = i
			}
			end = i + 1
			if c == ';' {
				emit()
			}
		}
	}
	if !inTag && !hidden {
		emit()
	}
	return out.String()
}

// htmlCommentEnd is where the ">" of a comment is, given what follows "<!"; -1
// when it has no end.
func htmlCommentEnd(comment string) int {
	for from := 0; ; {
		i := strings.IndexByte(comment[from:], '>')
		if i < 0 {
			return -1
		}
		i += from
		body := comment[:i]
		if strings.HasSuffix(body, "--") || len(body) >= 5 && strings.HasSuffix(body, "--!") {
			return i
		}
		from = i + 1
	}
}

// entity decodes "&amp;", "&#38;" or "&#x26;".
func entity(token string) (string, bool) {
	if len(token) < 3 || token[0] != '&' || token[len(token)-1] != ';' {
		return "", false
	}
	if number, ok := strings.CutPrefix(token[1:len(token)-1], "#"); ok {
		base := 10
		if number != "" && number[0]|0x20 == 'x' {
			number, base = number[1:], 16
		}
		n, err := strconv.ParseUint(strings.TrimPrefix(number, "+"), base, 32)
		if err != nil {
			return "", false
		}
		if n > utf8.MaxRune {
			n = utf8.RuneError
		}
		return string(rune(n)), true
	}
	// The standard library also takes the longest name that a word starts
	// with, and then leaves the rest of the word and the semicolon.
	text := html.UnescapeString(token)
	return text, text == ";" || !strings.HasSuffix(text, ";")
}

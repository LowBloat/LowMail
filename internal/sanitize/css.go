package sanitize

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// filterStyleSheet filters the content of a <style> element, which stays
// inside it: nothing left may read as its end tag.
func (c *cleaner) filterStyleSheet(css string) string {
	css = c.filterCSS(strings.ReplaceAll(css, "\x00", "\ufffd"))
	const endTag = "</style"
	lower := lowerASCII(css)
	var out strings.Builder
	for {
		i := strings.Index(lower, endTag)
		if i < 0 {
			out.WriteString(css)
			return out.String()
		}
		// To CSS an escaped slash is a slash.
		out.WriteString(css[:i] + `<\/`)
		css, lower = css[i+len("</"):], lower[i+len("</"):]
	}
}

var (
	// oldScripts are the ways old browsers ran scripts from CSS.
	oldScripts = regexp.MustCompile(`(?i)expression\(|behavior|-moz-binding`)
	// fixed keeps position: fixed from covering the reader's interface.
	fixed = strings.NewReplacer("position:fixed", "position:static", "position: fixed", "position: static")
	// windowHeight is a length in parts of the height of the window (100vh).
	windowHeight = regexp.MustCompile(`^(-?[0-9][0-9e-]*)[dls]?(?:vh|vb|vmax)$`)
)

// filterCSS removes remote images, @import and behaviours from CSS.
//
// It goes by the tokens a browser reads. Looking for "url(" in the text is
// not enough: a comment or a string that seems to open a harmless address
// would hide the real one after it.
func (c *cleaner) filterCSS(css string) string {
	var out strings.Builder
	out.Grow(len(css))
	// last is the last byte written: taking something out must not join what
	// was around it into something new.
	last := byte(';')
	write := func(s string) {
		if s != "" {
			out.WriteString(s)
			last = s[len(s)-1]
		}
	}
	checked := 0 // the strings are known to be fine up to here
	for i := 0; i < len(css); {
		kind, value, n := nextCSS(css[i:])
		text := css[i : i+n]
		refused := false
		switch kind {
		case cssComment:
			body, closed := strings.CutSuffix(text[2:], "*/")
			if text = "/*" + c.filterText(body); closed {
				text += "*/"
			}
		case cssString:
			if i >= checked {
				body, closed := strings.CutSuffix(text[1:], text[:1])
				if text = text[:1] + c.filterText(body); closed {
					text += text[:1]
				}
			}
		case cssAddress:
			refused = !c.imageAllowed(value)
		case cssFunction:
			if i >= checked && takesImage(value) {
				length, ok := c.imagesAllowed(css[i:])
				if refused = !ok; refused {
					n = length
				} else {
					checked = i + length
				}
			}
			if value != "url" && strings.HasSuffix(value, "url") {
				// Browsers do not agree on all characters names are made of:
				// to some this is another function, to others url().
				text = "none("
			}
			text = disarm(text)
		case cssName:
			if strings.HasSuffix(value, "url") && strings.HasPrefix(css[i+n:], "(") {
				// The same, after a # or an @.
				text = "none"
			}
			if m := windowHeight.FindStringSubmatch(value); m != nil {
				// The frame of a message is as tall as the message: one as
				// tall as its frame, and a bit, would grow without an end.
				text = m[1] + "vw"
			}
			text = disarm(text)
			if strings.HasPrefix(value, "@import") {
				c.result.Remote = true
				n += endOfStatement(css[i+n:])
				if text = ""; strings.IndexByte("; \t\n\r\f{}", last) < 0 {
					text = " "
				}
			}
		}
		i += n
		if refused {
			if text = "none"; i < len(css) && nameByte(css[i]) {
				text = "none "
			}
		}
		write(text)
	}
	return fixed.Replace(out.String())
}

// filterText filters what looks like an address in a comment or a string.
// Browsers do not fetch it, but nothing is lost by being sure.
func (c *cleaner) filterText(text string) string {
	const start = "url("
	lower := lowerASCII(text)
	if !strings.Contains(lower, start) {
		return text
	}
	var out strings.Builder
	for {
		i := strings.Index(lower, start)
		if i < 0 {
			out.WriteString(text)
			return out.String()
		}
		address, _, closed := strings.Cut(text[i+len(start):], ")")
		end := i + len(start) + len(address)
		if closed {
			end++
		}
		if c.imageAllowed(strings.Trim(address, cssSpace+`"'`)) {
			out.WriteString(text[:end])
		} else {
			out.WriteString(text[:i] + "none")
		}
		text, lower = text[end:], lower[end:]
	}
}

// imageAllowed judges the address of an image in CSS: data: images, and
// remote ones when the reader allows them.
func (c *cleaner) imageAllowed(address string) bool {
	lower := lowerASCII(strings.TrimLeftFunc(address, func(r rune) bool { return r <= ' ' }))
	if strings.HasPrefix(lower, "data:image/") {
		return true
	}
	return (strings.HasPrefix(lower, "http") || strings.HasPrefix(lower, "//")) && c.remoteAllowed()
}

func (c *cleaner) remoteAllowed() bool {
	c.result.Remote = true
	return c.allowRemote
}

// takesImage: a string is the address of an image in this function, as in
// url("https://...") and image-set("https://..." 1x).
func takesImage(function string) bool {
	return function == "url" || strings.HasSuffix(function, "image-set") || strings.HasSuffix(function, "image") || strings.HasSuffix(function, "src")
}

// imagesAllowed judges the strings in the function css starts with; the
// addresses in it without quotes are for filterCSS. It returns the length of
// the function.
func (c *cleaner) imagesAllowed(css string) (length int, ok bool) {
	ok = true
	depth := 0
	mediaType := 0 // the depth of the type("image/png") being read
	for length < len(css) {
		kind, value, n := nextCSS(css[length:])
		length += n
		switch kind {
		case cssFunction:
			depth++
			switch {
			case mediaType > 0:
			case value == "type":
				mediaType = depth
			case value == "var", value == "env", value == "attr", value == "inherit", value == "if", strings.HasPrefix(value, "--"):
				// The address is written elsewhere.
				ok = c.remoteAllowed() && ok
			}
		case cssString:
			if mediaType == 0 {
				ok = c.imageAllowed(value) && ok
			}
		case cssOther:
			switch css[length-1] {
			case '(':
				depth++
			case ')':
				if depth == mediaType {
					mediaType = 0
				}
				if depth--; depth == 0 {
					return length, ok
				}
			}
		}
	}
	return length, ok
}

// disarm breaks the ways old browsers ran scripts from CSS.
func disarm(text string) string {
	return oldScripts.ReplaceAllStringFunc(text, func(s string) string { return "x-removed" + s[1:] })
}

// endOfStatement is the length of the rest of an at-rule without a block.
func endOfStatement(css string) int {
	length := 0
	for length < len(css) {
		kind, _, n := nextCSS(css[length:])
		length += n
		if kind == cssOther && css[length-1] == ';' {
			break
		}
	}
	return length
}

type cssKind int

const (
	cssOther cssKind = iota // a character
	cssComment
	cssName     // a word, a number with its unit, #name or @name
	cssFunction // a name and its bracket; value is the name
	cssString   // value is what is in it
	cssAddress  // url(...), all of it; value is the address
)

// nextCSS reads the token css starts with (CSS Syntax Level 3, section 4).
// Names come in lowercase, and values with their escapes decoded: \75rl( is
// url( to a browser. css is not empty.
func nextCSS(css string) (kind cssKind, value string, length int) {
	switch first := css[0]; {
	case strings.HasPrefix(css, "/*"):
		if end := strings.Index(css[2:], "*/"); end >= 0 {
			return cssComment, "", end + 4
		}
		return cssComment, "", len(css)
	case strings.HasPrefix(css, "<!--"):
		return cssOther, "", len("<!--")
	case first == '"' || first == '\'':
		value, length = cssText(css)
		return cssString, value, length
	case first == '#' || first == '@':
		n := nameLength(css[1:])
		if n == 0 {
			return cssOther, "", 1
		}
		return cssName, lowerASCII(unescapeCSS(css[:1+n])), 1 + n
	}
	n := nameLength(css)
	if n == 0 {
		return cssOther, "", 1
	}
	name := lowerASCII(unescapeCSS(css[:n]))
	if n == len(css) || css[n] != '(' {
		return cssName, name, n
	}
	n++
	if name != "url" {
		return cssFunction, name, n
	}
	address := strings.TrimLeft(css[n:], cssSpace)
	if strings.HasPrefix(address, `"`) || strings.HasPrefix(address, "'") {
		value, length = cssText(address)
		switch rest := strings.TrimLeft(address[length:], cssSpace); {
		case rest == "":
			return cssAddress, value, len(css)
		case rest[0] == ')':
			return cssAddress, value, len(css) - len(rest) + 1
		}
		return cssFunction, name, n
	}
	for i := 0; i < len(address); i++ {
		switch address[i] {
		case '\\':
			i++
		case ')':
			return cssAddress, unescapeCSS(address[:i]), len(css) - len(address) + i + 1
		}
	}
	return cssAddress, unescapeCSS(address), len(css)
}

const cssSpace = " \t\n\r\f"

// cssText reads the quoted string css starts with. Forgotten quotes end with
// the line.
func cssText(css string) (value string, length int) {
	for i := 1; i < len(css); {
		switch css[i] {
		case css[0]:
			return unescapeCSS(css[1:i]), i + 1
		case '\n', '\r', '\f':
			return unescapeCSS(css[1:i]), i
		case '\\':
			_, n := cssEscape(css[i:])
			if i += n; n == 1 {
				i += lineBreak(css[i:])
			}
		default:
			i++
		}
	}
	return unescapeCSS(css[1:]), len(css)
}

// lineBreak is the length of the line break css starts with, 0 when there is
// none.
func lineBreak(css string) int {
	switch {
	case strings.HasPrefix(css, "\r\n"):
		return 2
	case css != "" && strings.IndexByte("\n\r\f", css[0]) >= 0:
		return 1
	}
	return 0
}

// nameLength is how much of css is characters of names, escapes included. A
// number is read the same: what follows it is its unit, not a name.
func nameLength(css string) int {
	i := 0
	for i < len(css) {
		if css[i] == '\\' {
			_, n := cssEscape(css[i:])
			if n < 2 {
				break
			}
			i += n
			continue
		}
		if !nameByte(css[i]) {
			break
		}
		i++
	}
	return i
}

func nameByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '-' || b == '_' || b == '\\' || b >= utf8.RuneSelf
}

// cssEscape reads the escape css starts with: what it stands for and its
// length, 1 when the backslash escapes nothing.
func cssEscape(css string) (r rune, length int) {
	end := 1
	for end < len(css) && end < 7 && isHex(css[end]) {
		end++
	}
	if end == 1 {
		if len(css) == 1 || lineBreak(css[1:]) > 0 {
			return 0, 1
		}
		r, n := utf8.DecodeRuneInString(css[1:])
		return r, 1 + n
	}
	code, _ := strconv.ParseUint(css[1:end], 16, 32)
	if code == 0 || code > utf8.MaxRune || !utf8.ValidRune(rune(code)) {
		code = utf8.RuneError
	}
	// One space ends the escape and belongs to it.
	if n := lineBreak(css[end:]); n > 0 {
		end += n
	} else if end < len(css) && (css[end] == ' ' || css[end] == '\t') {
		end++
	}
	return rune(code), end
}

// unescapeCSS decodes the escapes in a name, a string or an address.
func unescapeCSS(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var out strings.Builder
	for s != "" {
		i := strings.IndexByte(s, '\\')
		if i < 0 {
			break
		}
		out.WriteString(s[:i])
		r, n := cssEscape(s[i:])
		if s = s[i+n:]; n > 1 {
			out.WriteRune(r)
		} else {
			// A string goes on after an escaped line break.
			s = s[lineBreak(s):]
		}
	}
	return out.String() + s
}

func isHex(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}

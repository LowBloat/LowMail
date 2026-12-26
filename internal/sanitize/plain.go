package sanitize

import "strings"

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")

// Escape writes text for use in HTML, between tags or in a quoted attribute.
func Escape(s string) string {
	return htmlEscaper.Replace(s)
}

// plainStart opens what TextToHTML makes; HTMLToText knows it by this.
const plainStart = `<div class="lm-plain"`

// TextToHTML shows plain text as HTML: escaped, links clickable, ">" quotes
// as blockquotes.
func TextToHTML(text string) string {
	var out strings.Builder
	out.WriteString(plainStart + ` style="white-space: pre-wrap">`)
	text = strings.ReplaceAll(strings.ToValidUTF8(text, "\ufffd"), "\r\n", "\n")
	depth := 0
	for line := range strings.SplitSeq(text, "\n") {
		level, rest := 0, line
		for {
			quoted, ok := strings.CutPrefix(strings.TrimLeft(rest, " "), ">")
			if !ok {
				break
			}
			level++
			rest = strings.TrimPrefix(quoted, " ")
		}
		for ; depth < level; depth++ {
			out.WriteString(`<blockquote type="cite">`)
		}
		for ; depth > level; depth-- {
			out.WriteString("</blockquote>")
		}
		writeLinked(&out, rest)
		out.WriteByte('\n')
	}
	for ; depth > 0; depth-- {
		out.WriteString("</blockquote>")
	}
	out.WriteString("</div>")
	return out.String()
}

// writeLinked writes a line of text with its addresses as links.
func writeLinked(out *strings.Builder, text string) {
	for text != "" {
		start, end, email := findLink(text)
		if start < 0 {
			break
		}
		out.WriteString(Escape(text[:start]))
		link := Escape(text[start:end])
		if email {
			out.WriteString(`<a href="mailto:` + link + `">` + link + "</a>")
		} else {
			out.WriteString(`<a href="` + link + `" target="_blank" rel="noopener noreferrer">` + link + "</a>")
		}
		text = text[end:]
	}
	out.WriteString(Escape(text))
}

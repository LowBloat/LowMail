package sanitize

import (
	"strings"

	"golang.org/x/net/html"
)

var (
	// A carriage return is written as a reference: read as it is, it would
	// come back as a line break.
	textEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\u00a0", "&nbsp;", "\r", "&#13;")
	// Attributes do not need < and > escaped, but whatever looks for tags in
	// the result with less care than a parser does.
	attrEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "\u00a0", "&nbsp;", "\r", "&#13;")
)

// render writes the content of root as HTML.
func render(root *html.Node) string {
	var out strings.Builder
	// The parser drops a line break right after <pre>.
	afterPre := false
	for n := root.FirstChild; n != nil; {
		if n.Type == html.TextNode {
			if afterPre && strings.HasPrefix(n.Data, "\n") {
				out.WriteByte('\n')
			}
			// An empty text is nothing: the one after it comes first.
			afterPre = afterPre && n.Data == ""
			if n.Parent.Data == "style" {
				out.WriteString(n.Data)
			} else {
				out.WriteString(textEscaper.Replace(n.Data))
			}
		} else {
			startTag(&out, n.Data, n.Attr)
			afterPre = n.Data == "pre"
			if n.FirstChild != nil {
				n = n.FirstChild
				continue
			}
			if !voidTags[n.Data] {
				out.WriteString("</" + n.Data + ">")
				afterPre = false
			}
		}
		// Close what ends here.
		for n.NextSibling == nil && n.Parent != root {
			n = n.Parent
			out.WriteString("</" + n.Data + ">")
			afterPre = false
		}
		n = n.NextSibling
	}
	return out.String()
}

func startTag(out *strings.Builder, name string, attributes []html.Attribute) {
	out.WriteString("<" + name)
	for _, a := range attributes {
		out.WriteString(" " + a.Key + `="`)
		_, _ = attrEscaper.WriteString(out, a.Val)
		out.WriteByte('"')
	}
	out.WriteByte('>')
}

// StripLinkMarks removes the engine's link marks (LinkHostAttr), for HTML
// that leaves the reading pane (a reply, a forward, a message edited as new).
func StripLinkMarks(input string) string {
	if !strings.Contains(input, LinkHostAttr) {
		return input
	}
	var out strings.Builder
	z := html.NewTokenizer(strings.NewReader(input))
	for {
		kind := z.Next()
		raw := z.Raw()
		if (kind == html.StartTagToken || kind == html.SelfClosingTagToken) && strings.Contains(string(raw), LinkHostAttr) {
			token := z.Token()
			kept := token.Attr[:0]
			for _, a := range token.Attr {
				if a.Key != LinkHostAttr {
					kept = append(kept, a)
				}
			}
			startTag(&out, token.Data, kept)
			continue
		}
		out.Write(raw)
		if kind == html.ErrorToken {
			return out.String()
		}
	}
}

// StripStyleBlocks removes <style> elements, for HTML that is quoted into the
// editor, where the original's global styles would restyle the reply.
func StripStyleBlocks(input string) string {
	if !strings.Contains(lowerASCII(input), "<style") {
		return input
	}
	var out strings.Builder
	z := html.NewTokenizer(strings.NewReader(input))
	inside := false
	for {
		kind := z.Next()
		// TagName changes what Raw gives.
		raw := string(z.Raw())
		if kind == html.ErrorToken {
			if !inside {
				out.WriteString(raw)
			}
			return out.String()
		}
		if kind != html.TextToken && kind != html.CommentToken && kind != html.DoctypeToken {
			if name, _ := z.TagName(); string(name) == "style" {
				inside = kind != html.EndTagToken
				continue
			}
		}
		if !inside {
			out.WriteString(raw)
		}
	}
}

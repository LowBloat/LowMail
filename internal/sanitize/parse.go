package sanitize

import (
	"bytes"
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// parseFragment reads HTML as a browser reads what is put inside a <div>.
func parseFragment(input string) []*html.Node {
	context := &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"}
	return parse(input, true, func(s string) ([]*html.Node, error) {
		return html.ParseFragment(strings.NewReader(s), context)
	})
}

// parseDocument reads HTML as a page of its own, for whoever does not run
// scripts: the content of <noscript> counts.
func parseDocument(input string) []*html.Node {
	return parse(input, false, func(s string) ([]*html.Node, error) {
		root, err := html.ParseWithOptions(strings.NewReader(s), html.ParseOptionEnableScripting(false))
		if err != nil {
			return nil, err
		}
		return []*html.Node{root}, nil
	})
}

// parse never fails. The HTML parser refuses documents nested deeper than
// 512 elements, and some small ones cost it gigabytes; those are read with
// their markup simplified.
func parse(input string, scripting bool, read func(string) ([]*html.Node, error)) []*html.Node {
	input = strings.TrimLeft(strings.ToValidUTF8(input, "\ufffd"), "\ufeff")
	if !tooCostly(input, scripting) {
		if nodes, err := read(input); err == nil {
			return nodes
		}
	}
	for _, depth := range []int{400, 200, 0} {
		if nodes, err := read(simplify(input, scripting, depth)); err == nil {
			restoreNames(nodes)
			return nodes
		}
	}
	return nil
}

// formatting elements (<b>, <font>, <a>...) left open when the block around
// them ends are opened again in the next one, all of them, each time.
var formatting = set("a b big code em font i nobr s small strike strong tt u")

// scopes are the elements an end tag does not reach across.
var scopes = set("applet caption frameset html marquee math object select svg table td template th")

var voidTags = set("area base basefont bgsound br col embed frame hr image img input keygen link meta param source track wbr")

const (
	// maxDepth is how many open elements the parser takes.
	maxDepth = 512
	// maxAttributes is more than any element in a message has.
	maxAttributes = 1000
	// Nodes the parser may make of a message: a fixed number and so many
	// for each tag and text in it.
	costAllowance, costPerToken = 1 << 20, 8
)

// tooCostly finds messages the parser would turn into far more elements than
// they have tags: a few hundred formatting elements left open, and thousands
// of paragraphs in which all of them are opened again. The estimate is never
// too low: a formatting element only counts as closed where nothing can keep
// its end tag from closing it.
func tooCostly(input string, scripting bool) bool {
	z := html.NewTokenizer(strings.NewReader(input))
	cost, limit := 0, costAllowance
	// open are the elements without an end tag so far, inner ones last;
	// pending counts formatting elements that may come back.
	var open []string
	pending, pageAttributes := 0, 0
	raw, foreign, closing := false, false, true
	for {
		kind := z.Next()
		cost += 1 + min(pending, maxDepth)
		limit += costPerToken
		if cost > limit {
			return true
		}
		switch kind {
		case html.ErrorToken:
			return false
		case html.TextToken:
			if n := bytes.Count(z.Raw(), []byte("<")); raw && foreign && n > 0 {
				// Text only here: inside svg the parser reads it as markup.
				pending += n
				cost += 2 * n * (1 + min(pending, maxDepth))
				closing = false
			}
		case html.CommentToken:
			// Text only here as well.
			closing = closing && !bytes.HasPrefix(z.Raw(), []byte("<![CDATA["))
		case html.StartTagToken, html.SelfClosingTagToken:
			name, more := z.TagName()
			tag := string(name)
			attributes := 0
			for more {
				_, _, more = z.TagAttr()
				attributes++
			}
			if attributes > maxAttributes {
				return true
			}
			switch {
			case tag == "html" || tag == "body":
				// Their attributes are added to those of the page.
				pageAttributes += attributes
				cost += pageAttributes
				continue
			case voidTags[tag]:
				continue
			case tag == "noscript" && !scripting:
				z.NextIsNotRawText()
			case tag == "a" && closing && closeFormatting(&open, tag):
				// A link ends where the next one starts.
				pending--
			}
			raw = rawTextTags[tag]
			foreign = foreign || tag == "svg" || tag == "math"
			if len(open) == 2*maxSearch {
				open = slices.Delete(open, 0, maxSearch)
			}
			open = append(open, tag)
			if formatting[tag] {
				pending++
			}
			continue
		case html.EndTagToken:
			name, _ := z.TagName()
			if tag := string(name); !formatting[tag] {
				closeElement(&open, tag)
			} else if closing && closeFormatting(&open, tag) {
				pending--
			}
		}
		raw = false
	}
}

// maxSearch bounds the search for the start tag of an end tag; elements left
// open longer ago are forgotten.
const maxSearch = 100

// closeElement closes an element and those left open inside it, unless one
// of these is a scope of its own.
func closeElement(open *[]string, tag string) {
	for i, name := range slices.Backward(*open) {
		if name == tag {
			*open = (*open)[:i]
			return
		}
		if scopes[name] || len(*open)-i > maxSearch {
			return
		}
	}
}

// closeFormatting closes a formatting element and says whether the parser is
// sure to forget it: it gives up after moving it out of eight blocks.
func closeFormatting(open *[]string, tag string) bool {
	between := 0
	for i, name := range slices.Backward(*open) {
		if name == tag {
			*open = slices.Delete(*open, i, i+1)
			return true
		}
		if !formatting[name] {
			between++
		}
		if scopes[name] || between > 7 || len(*open)-i > maxSearch {
			return false
		}
	}
	return false
}

// rawTextTags have text and no elements for content.
var rawTextTags = set("iframe noembed noframes noscript plaintext script style textarea title xmp")

// ordinary is put before the names of formatting elements in simplified
// markup, which makes them elements like any other.
const ordinary = "x-lm-"

// simplify writes the markup again with every element closed in its place,
// none nested deeper than depth, and formatting elements that end where the
// element around them does. Only the content of scripts is lost.
func simplify(input string, scripting bool, depth int) string {
	var out strings.Builder
	var open []string
	rest := input
	z := html.NewTokenizer(strings.NewReader(rest))
	// hidden is the raw text element whose text comes next.
	hidden := ""
	for {
		kind := z.Next()
		token := z.Raw()
		rest = rest[len(token):]
		within := hidden
		hidden = ""
		switch kind {
		case html.ErrorToken:
			for _, tag := range slices.Backward(open) {
				endTag(&out, tag)
			}
			return out.String()
		case html.TextToken:
			switch {
			case within == "script":
			case within == "style" && depth > 0:
				out.WriteString("<style>")
				out.Write(token)
				out.WriteString("</style>")
			case within == "textarea" || within == "title":
				out.WriteString(Escape(html.UnescapeString(string(token))))
			case within == "":
				out.Write(token)
			case within != "style":
				out.WriteString(Escape(string(token)))
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			attributes := string(token[bytes.IndexAny(token, " \t\n\r\f/>"):])
			name, more := z.TagName()
			tag := string(name)
			if rawTextTags[tag] {
				if hidden = tag; tag == "noscript" && !scripting {
					hidden = ""
					z.NextIsNotRawText()
				}
				continue
			}
			count := 0
			for ; more && count <= maxAttributes; count++ {
				_, _, more = z.TagAttr()
			}
			if count > maxAttributes {
				attributes = ">"
				// The tokenizer keeps, and clears for each tag, a table as
				// large as this one needed.
				z = html.NewTokenizer(strings.NewReader(rest))
			}
			if simplifyDrops[tag] || depth == 0 && tag != "br" {
				continue
			}
			if voidTags[tag] {
				out.WriteString("<" + tag + attributes)
				continue
			}
			if len(open) >= depth {
				continue
			}
			open = append(open, tag)
			if formatting[tag] {
				tag = ordinary + tag
			}
			out.WriteString("<" + tag + attributes)
		case html.EndTagToken:
			name, _ := z.TagName()
			i := len(open) - 1
			for i >= 0 && open[i] != string(name) {
				i--
			}
			if i < 0 {
				continue
			}
			for _, tag := range slices.Backward(open[i:]) {
				endTag(&out, tag)
			}
			open = open[:i]
		}
	}
}

// simplifyDrops are the tags that matter to the parser and not to the
// reader.
var simplifyDrops = set("applet body form frame frameset head html marquee math object select svg template")

func endTag(out *strings.Builder, tag string) {
	if formatting[tag] {
		tag = ordinary + tag
	}
	out.WriteString("</" + tag + ">")
}

func restoreNames(nodes []*html.Node) {
	for _, root := range nodes {
		for n := root; n != nil; n = following(n, root, true) {
			if name, ok := strings.CutPrefix(n.Data, ordinary); ok && n.Type == html.ElementNode && formatting[name] {
				n.Data, n.DataAtom = name, atom.Lookup([]byte(name))
			}
		}
	}
}

// following is the next node in document order under root, nil after the
// last one. inside false leaves out what n contains.
func following(n, root *html.Node, inside bool) *html.Node {
	if inside && n.FirstChild != nil {
		return n.FirstChild
	}
	for ; n != root; n = n.Parent {
		if n.NextSibling != nil {
			return n.NextSibling
		}
	}
	return nil
}

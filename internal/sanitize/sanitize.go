// The lists of allowed elements, attributes and address schemes are those of
// ammonia (https://github.com/rust-ammonia/ammonia).
//
// SPDX-FileCopyrightText: 2015-2022 The ammonia Developers
// SPDX-License-Identifier: Apache-2.0 OR MIT

// Package sanitize makes received HTML safe to show: no scripts, forms or
// active content, and no remote images, styles or fonts unless the reader
// allows them (they tell the sender the message was opened). The interface
// also shows the result in a sandboxed frame with a Content-Security-Policy;
// this is the first line.
//
// It also turns HTML into readable text and plain text into HTML.
package sanitize

import (
	"maps"
	"slices"
	"strings"

	"golang.org/x/net/html"

	"github.com/LowBloat/LowMail/internal/trust/weburl"
)

// BlockedImage is a 1x1 transparent GIF that keeps the layout of blocked
// images.
const BlockedImage = "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7"

// LinkHostAttr is set on links whose text names another site; its value is
// the host the text shows. Mail cannot carry it: the allowlist drops data-*.
const LinkHostAttr = "data-lm-link-host"

// Result is a sanitized HTML body and what was found in it.
type Result struct {
	HTML string
	// Remote content was found (and removed unless allowed).
	Remote bool
	// UsedCIDs are the Content-IDs whose images were put in place, so those
	// parts are not listed as attachments.
	UsedCIDs map[string]bool
	// Trackers counts tracking pixels and images from known trackers
	// (blocked even when remote content is allowed).
	Trackers uint32
	// BlockedImages counts remote images replaced by a blank image.
	BlockedImages uint32
	// LinkMismatches counts links marked with LinkHostAttr because their
	// text shows another site than the one they open.
	LinkMismatches uint32
}

func set(names string) map[string]bool {
	m := make(map[string]bool)
	for name := range strings.FieldsSeq(names) {
		m[name] = true
	}
	return m
}

// allowedTags stay; the others are taken out and their content is kept,
// except a script's.
var allowedTags = set(`a abbr acronym area article aside b bdi bdo big blockquote br caption center cite code col
	colgroup data dd del details dfn div dl dt em figcaption figure font footer h1 h2 h3 h4 h5 h6 header hgroup hr i
	img ins kbd li main map mark nav ol p picture pre q rp rt rtc ruby s samp section small span strike strong style
	sub summary sup table tbody td tfoot th thead time tr tt u ul var wbr`)

// anyTagAttributes are allowed on every element.
var anyTagAttributes = set(`align alt bgcolor border cellpadding cellspacing class color colspan dir face height id
	lang nowrap role rowspan size start style title type valign width`)

// tagAttributes are allowed besides on these.
var tagAttributes = map[string]map[string]bool{
	"a":          set("href hreflang name target"),
	"blockquote": set("cite"),
	"col":        set("char charoff span"),
	"colgroup":   set("char charoff span"),
	"del":        set("cite datetime"),
	"img":        set("hspace src vspace"),
	"ins":        set("cite datetime"),
	"q":          set("cite"),
	"table":      set("background char charoff summary"),
	"tbody":      set("char charoff"),
	"td":         set("background char charoff headers"),
	"tfoot":      set("char charoff"),
	"th":         set("char charoff headers scope"),
	"thead":      set("char charoff"),
	"tr":         set("char charoff"),
}

// urlSchemes are the addresses links and images may have; whatever has no
// scheme is refused, for a message has no address of its own. (Links have
// been through linkAddress.)
var urlSchemes = set(`bitcoin cid data ftp ftps geo http https im irc ircs magnet mailto mms mx news nntp openpgp4fpr
	sip sms smsto ssh tel url webcal wtai xmpp`)

// embeddedNames are the elements of SVG and MathML. An HTML element with
// one of these names is a sign of a parser led from one language into the
// other, the way to smuggle markup past a sanitizer: it goes with its
// content. (a, font, script, span, style and title are both.)
var embeddedNames = set(`animate circle defs desc discard ellipse filter g image line marker mask metadata mpath path
	pattern polygon polyline rect set stop svg switch symbol text tspan use view
	abs and annotation annotation-xml apply approx arccos arccosh arccot arccoth arccsc arccsch arcsec arcsech arcsin
	arcsinh arctan arctanh arg bind bvar card cartesianproduct cbytes ceiling cerror ci cn codomain complexes compose
	condition conjugate cos cosh cot coth cs csc csch csymbol curl declare degree determinant diff divergence divide
	domain domainofapplication emptyset eq equivalent eulergamma exists exp exponentiale factorial factorof false floor
	fn forall gcd geq grad gt ident imaginary imaginaryi implies in infinity int integers intersect interval inverse
	lambda laplacian lcm leq limit list ln log logbase lowlimit lt maction maligngroup malignmark math matrix matrixrow
	max mean median menclose merror mfenced mfrac mglyph mi min minus mlabeledtr mlongdiv mmultiscripts mn mo mode
	moment momentabout mover mpadded mphantom mprescripts mroot mrow ms mscarries mscarry msgroup msline mspace msqrt
	msrow mstack mstyle msub msubsup msup mtable mtd mtext mtr munder munderover naturalnumbers neq none not notanumber
	notin notprsubset notsubset or otherwise outerproduct partialdiff pi piece piecewise plus power primes product
	prsubset quotient rationals real reals reln rem root scalarproduct sdev sec sech selector semantics sep setdiff
	share sin sinh subset sum tan tanh tendsto times transpose true union uplimit variance vector vectorproduct xor`)

// maxPasses bounds the search for a stable result.
const maxPasses = 8

// Sanitize cleans an HTML body. cids maps Content-IDs (without brackets) to
// data: addresses with the images of the inline parts.
//
// The result is a fixed point: reading it again gives the tree that was
// approved, and cleaning that changes nothing. Markup that means one thing
// to the sanitizer and another to the browser that shows it (mutation XSS)
// needs exactly this difference to work.
func Sanitize(input string, cids map[string]string, allowRemote bool) Result {
	c := cleaner{allowRemote: allowRemote, cids: cids, cidKeys: make(map[string]string, len(cids))}
	for _, id := range slices.Sorted(maps.Keys(cids)) {
		c.cidKeys[lowerASCII(id)] = id
	}
	c.result.UsedCIDs = make(map[string]bool)
	out := c.pass(input)
	for range maxPasses {
		again := c.pass(out)
		if again == out {
			c.result.HTML = out
			return c.result
		}
		out = again
	}
	// Markup that will not settle was not written by a mail client: the
	// reader gets its text.
	c.result.HTML = c.pass(TextToHTML(HTMLToText(out)))
	return c.result
}

// cleaner carries what is found from one pass to the next. Nothing counts
// twice: a blocked image is no longer a remote one in the next pass.
type cleaner struct {
	allowRemote bool
	cids        map[string]string
	// cidKeys finds a Content-ID whatever its case.
	cidKeys map[string]string
	result  Result
}

func (c *cleaner) pass(input string) string {
	root, blocked := c.clean(parseFragment(input))
	c.inspect(root, blocked)
	return render(root)
}

// clean rebuilds the tree with what is allowed in it, under a root of its
// own. blocked has the original address of each remote image left out.
func (c *cleaner) clean(nodes []*html.Node) (root *html.Node, blocked map[*html.Node]string) {
	root = &html.Node{Type: html.ElementNode, Data: "div"}
	blocked = make(map[*html.Node]string)
	// A stack of our own: the depth of a message is up to its sender.
	type item struct{ node, parent *html.Node }
	stack := make([]item, 0, len(nodes))
	for _, n := range slices.Backward(nodes) {
		stack = append(stack, item{n, root})
	}
	for len(stack) > 0 {
		n, parent := stack[len(stack)-1].node, stack[len(stack)-1].parent
		stack = stack[:len(stack)-1]
		switch n.Type {
		case html.TextNode:
			parent.AppendChild(&html.Node{Type: html.TextNode, Data: strings.ReplaceAll(n.Data, "\x00", "")})
			continue
		case html.ElementNode:
		default:
			// Comments and doctypes.
			continue
		}
		allowed := allowedTags[n.Data]
		kept := &html.Node{Type: html.ElementNode, Data: n.Data}
		kept.Attr = c.attributes(n, allowed, func(address string) { blocked[kept] = address })
		// A template's content is no part of the page.
		if n.Data == "script" || n.Data == "template" || !expected(n) {
			continue
		}
		if n.Data == "style" {
			css := c.filterStyleSheet(textOf(n))
			kept.AppendChild(&html.Node{Type: html.TextNode, Data: css})
			parent.AppendChild(kept)
			continue
		}
		if allowed {
			parent.AppendChild(kept)
			parent = kept
		}
		for child := n.LastChild; child != nil; child = child.PrevSibling {
			stack = append(stack, item{child, parent})
		}
	}
	return root, blocked
}

// expected: the element is where only HTML can be (what is kept above it is
// HTML). An svg or math element passes, to be taken out with its elements;
// text directly inside stays.
func expected(n *html.Node) bool {
	if n.Namespace != "" {
		return n.Data == n.Namespace
	}
	return !embeddedNames[n.Data]
}

// textOf joins the text directly inside an element.
func textOf(n *html.Node) string {
	var b strings.Builder
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.TextNode {
			b.WriteString(child.Data)
		}
	}
	return b.String()
}

// attributes gives the attributes an element keeps. Those of an element
// that is not allowed are looked at all the same: they too say whether the
// message has remote content.
func (c *cleaner) attributes(n *html.Node, allowed bool, blocked func(address string)) []html.Attribute {
	var kept []html.Attribute
	for _, a := range n.Attr {
		value := strings.ReplaceAll(a.Val, "\x00", "\ufffd")
		if n.Data == "a" && a.Key == "href" {
			value = linkAddress(value)
		}
		if allowed && !attributeAllowed(n.Data, a.Key, value) {
			continue
		}
		value, ok := c.attribute(n.Data, a.Key, value, blocked)
		if ok {
			kept = append(kept, html.Attribute{Key: a.Key, Val: value})
		}
	}
	if n.Data == "a" {
		// Links open in the browser, which learns nothing of where from.
		kept = slices.DeleteFunc(kept, func(a html.Attribute) bool { return a.Key == "target" })
		kept = append(kept, html.Attribute{Key: "target", Val: "_blank"}, html.Attribute{Key: "rel", Val: "noopener noreferrer"})
	}
	return kept
}

func attributeAllowed(tag, name, value string) bool {
	if !anyTagAttributes[name] && !tagAttributes[tag][name] {
		return false
	}
	if name != "href" && name != "src" || name == "href" && strings.HasPrefix(value, "#") {
		return true
	}
	u, err := weburl.Parse(value)
	if err != nil || !urlSchemes[u.Scheme] {
		return false
	}
	// Content written into the address of a link would open as a page.
	return name != "href" || u.Scheme != "data" && u.Scheme != "cid"
}

// attribute rewrites the value of an attribute; false drops it.
func (c *cleaner) attribute(tag, name, value string, blocked func(address string)) (string, bool) {
	switch {
	case name == "style":
		return c.filterCSS(value), true
	case tag == "img" && name == "src":
		return c.imageSource(strings.TrimSpace(value), blocked)
	case name == "background":
		if strings.HasPrefix(lowerASCII(strings.TrimSpace(value)), "http") {
			c.result.Remote = true
			return value, c.allowRemote
		}
		return "", false
	}
	return value, true
}

func (c *cleaner) imageSource(src string, blocked func(address string)) (string, bool) {
	lower := lowerASCII(src)
	switch {
	case strings.HasPrefix(lower, "cid:"):
		id, ok := c.cidKeys[strings.Trim(lower[len("cid:"):], "<>")]
		if !ok {
			return BlockedImage, true
		}
		c.result.UsedCIDs[id] = true
		return c.cids[id], true
	case strings.HasPrefix(lower, "data:image/"):
		return src, true
	case isRemote(src):
		c.result.Remote = true
		if !c.allowRemote {
			blocked(src)
			return BlockedImage, true
		}
		return src, true
	}
	return "", false
}

func isRemote(address string) bool {
	lower := lowerASCII(strings.TrimSpace(address))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "//")
}

func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

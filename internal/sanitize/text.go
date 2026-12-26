// How HTML becomes plain text follows html2text
// (https://github.com/jugglerchris/rust-html2text).
//
// SPDX-FileCopyrightText: 2016 Chris Emerson
// SPDX-License-Identifier: MIT

package sanitize

import (
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// lineColumns is where lines of text are broken.
const lineColumns = 78

// HTMLToText writes HTML as readable plain text, for the text part of sent
// messages and for quotes: paragraphs, lists, quotes and tables keep their
// form, and the addresses of links are listed at the end.
func HTMLToText(input string) string {
	var t textMaker
	r := &renderer{width: lineColumns}
	for _, root := range parseDocument(plainBreaks(input)) {
		if n := build(root); n != nil {
			n.measure()
			t.render(r, n)
		}
	}
	r.flush()
	if len(t.links) > 0 {
		r.startBlock()
		for i, address := range t.links {
			r.footnote("[" + strconv.Itoa(i+1) + "]: " + strings.ReplaceAll(address, "\n", " "))
		}
	}
	var out strings.Builder
	for i, l := range r.lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(strings.TrimRightFunc(l.String(), unicode.IsSpace))
	}
	return strings.TrimSpace(out.String())
}

// plainBreaks writes the line breaks inside the blocks TextToHTML makes,
// which are shown with white-space: pre-wrap, as <br>.
func plainBreaks(input string) string {
	var out strings.Builder
	rest := input
	for {
		start := strings.Index(rest, plainStart)
		if start < 0 {
			out.WriteString(rest)
			return out.String()
		}
		out.WriteString(rest[:start])
		block := rest[start:]
		// The end of the block: the </div> that closes it.
		end := len(block)
		depth := 0
		for i := 0; i < len(block); {
			n := strings.IndexByte(block[i:], '<')
			if n < 0 {
				break
			}
			i += n
			switch {
			case strings.HasPrefix(block[i:], "<div"):
				depth++
			case strings.HasPrefix(block[i:], "</div>"):
				depth--
			}
			if i++; depth == 0 {
				end = i + len("/div>")
				break
			}
		}
		out.WriteString(strings.NewReplacer("\r\n", "<br>", "\n", "<br>").Replace(block[:end]))
		rest = block[end:]
	}
}

type nodeKind int

const (
	textNode    nodeKind = iota
	anchorNode           // something to link to, nothing to show
	breakNode            // a line break
	imageNode            // text is what stands for the image
	groupNode            // running text
	linkNode             // text is the address
	strikeNode           // struck out
	raisedNode           // superscript
	blockNode            // blank lines around it
	preNode              // the same, preformatted
	divNode              // lines of its own
	headerNode           // number is its level
	quoteNode            // quoted
	bulletsNode          // a list
	numbersNode          // number is the first one's
	itemNode             // of a list
	termsNode            // a list of terms and what they mean
	termNode             // a term
	meaningNode          // what it means
	tableNode            // table has it
	rowsNode             // rows has them
	rowNode              // cells has it
	cellNode             // cells has it, alone
)

// node is what an element becomes in the text.
type node struct {
	kind     nodeKind
	text     string
	number   int64
	children []*node
	// size is about how many columns it wants, least about how few it can do
	// with.
	size, least int

	table *table
	rows  [][]*cell
	cells []*cell
}

func buildChildren(n *html.Node) []*node {
	var children []*node
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if c := build(child); c != nil {
			children = append(children, c)
		}
	}
	return children
}

// build returns nil for what does not show at all.
func build(n *html.Node) *node {
	switch n.Type {
	case html.TextNode:
		return &node{kind: textNode, text: n.Data}
	case html.DocumentNode:
		return &node{kind: groupNode, children: buildChildren(n)}
	case html.ElementNode:
	default:
		return nil
	}
	made := buildElement(n)
	_, target := attr(n, "id")
	if !target && n.Data == "a" && n.Namespace == "" {
		_, target = attr(n, "name")
	}
	if !target {
		return made
	}
	// Something can link here, so there is something here.
	anchor := &node{kind: anchorNode}
	if made == nil {
		return anchor
	}
	switch made.kind {
	case groupNode, blockNode, preNode, divNode, quoteNode, itemNode, termsNode, termNode, meaningNode:
		made.children = append(made.children, anchor)
		return made
	case rowsNode, rowNode, cellNode, tableNode:
		return made
	}
	return &node{kind: groupNode, children: []*node{anchor, made}}
}

func buildElement(n *html.Node) *node {
	name := n.Data
	if n.Namespace != "" {
		if name == "svg" && n.Namespace == "svg" {
			return &node{kind: imageNode, text: imageTitle(n)}
		}
		name = "" // no HTML element, whatever its name
	}
	switch name {
	case "link", "meta", "hr", "script", "style", "head":
		return nil
	case "br":
		return &node{kind: breakNode}
	case "wbr":
		return &node{kind: textNode, text: "\u200b"}
	case "img":
		alt, _ := attr(n, "alt")
		if src, _ := attr(n, "src"); src == "" {
			return nil
		}
		return &node{kind: imageNode, text: alt}
	case "td", "th":
		c := &cell{columns: span(n, "colspan"), rows: max(1, span(n, "rowspan")), children: buildChildren(n)}
		return &node{kind: cellNode, cells: []*cell{c}}
	case "template":
		// Its content is no part of the page.
		return nil
	}

	children := buildChildren(n)
	of := func(kind nodeKind) *node { return &node{kind: kind, children: children} }
	// around puts signs around the content, as in Markdown.
	around := func(kind nodeKind, sign string) *node {
		all := make([]*node, 0, len(children)+2)
		all = append(all, &node{kind: textNode, text: sign})
		all = append(all, children...)
		all = append(all, &node{kind: textNode, text: sign})
		return &node{kind: kind, children: all}
	}
	switch name {
	case "html", "body", "i", "ins":
		return of(groupNode)
	case "a":
		address, ok := attr(n, "href")
		if !ok {
			return of(groupNode)
		}
		for _, child := range children {
			if !child.blank() {
				return &node{kind: linkNode, text: address, children: children}
			}
		}
		return nil
	case "em":
		return around(groupNode, "*")
	case "dt":
		return around(termNode, "*")
	case "strong", "b":
		return around(groupNode, "**")
	case "code":
		return around(groupNode, "`")
	case "s", "del":
		return of(strikeNode)
	case "sup":
		return of(raisedNode)
	case "h1", "h2", "h3", "h4", "h5", "h6":
		return &node{kind: headerNode, number: int64(name[1] - '0'), children: children}
	case "pre":
		return of(preNode)
	case "li":
		return of(itemNode)
	case "dd":
		return of(meaningNode)
	case "table":
		var rows [][]*cell
		for _, child := range children {
			rows = append(rows, child.rows...)
		}
		if len(rows) == 0 {
			return nil
		}
		return &node{kind: tableNode, table: newTable(rows)}
	case "tr":
		var cells []*cell
		for _, child := range children {
			if child.kind == cellNode {
				cells = append(cells, child.cells...)
			}
		}
		return &node{kind: rowNode, cells: cells}
	}

	if len(children) == 0 {
		return nil
	}
	switch name {
	case "p":
		return of(blockNode)
	case "div":
		return of(divNode)
	case "blockquote":
		return of(quoteNode)
	case "ul":
		return of(bulletsNode)
	case "ol":
		start, _ := attr(n, "start")
		first, err := strconv.ParseInt(start, 10, 64)
		if err != nil {
			first = 1
		}
		return &node{kind: numbersNode, number: first, children: only(children, itemNode, itemNode)}
	case "dl":
		return &node{kind: termsNode, children: only(children, termNode, meaningNode)}
	case "thead", "tbody":
		return &node{kind: rowsNode, rows: buildRows(children)}
	}
	return of(groupNode)
}

// imageTitle is the title an svg starts with.
func imageTitle(n *html.Node) string {
	title := ""
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if child.Type != html.ElementNode {
			continue
		}
		if child.Data != "title" {
			break
		}
		title = textOf(child)
	}
	return title
}

// only leaves out what is between the items of a list.
func only(children []*node, kinds ...nodeKind) []*node {
	var kept []*node
	for _, child := range children {
		if child.kind == kinds[0] || child.kind == kinds[1] {
			kept = append(kept, child)
		}
	}
	return kept
}

// span reads how many columns or rows a cell takes. Zero columns are the
// rest of the row.
func span(n *html.Node, name string) int {
	value, _ := attr(n, name)
	count, err := strconv.ParseUint(strings.TrimPrefix(value, "+"), 10, 64)
	if err != nil {
		return 1
	}
	return int(min(count, maxSpan))
}

func buildRows(children []*node) [][]*cell {
	var rows [][]*cell
	widest := 0
	width := func(row []*cell) (columns int) {
		for _, c := range row {
			columns += max(1, c.columns)
		}
		return columns
	}
	for _, child := range children {
		if child.kind == rowNode {
			rows = append(rows, child.cells)
			widest = max(widest, width(child.cells))
		}
	}
	for _, row := range rows {
		rest := widest - width(row) + 1
		for _, c := range row {
			if c.columns == 0 {
				c.columns = rest
			}
		}
	}
	return rows
}

// blank says whether there is nothing in a node, by a look at the node
// alone.
func (n *node) blank() bool {
	switch n.kind {
	case textNode, imageNode:
		return strings.TrimSpace(n.text) == ""
	case breakNode, anchorNode:
		return true
	case tableNode, rowsNode, rowNode, cellNode:
		return false
	}
	return len(n.children) == 0
}

// leastText is how short the pieces are that words may be broken into to
// make a table or an indented block fit.
const leastText = 3

func measureAll(nodes []*node) (size, least int) {
	for _, n := range nodes {
		n.measure()
		size += n.size
		least = max(least, n.least)
	}
	return size, least
}

func (n *node) measure() {
	switch n.kind {
	case textNode, imageNode:
		n.size = measureText(n.text)
		if n.kind == imageNode {
			n.size += len("[]")
		}
		n.least = min(n.size, leastText)
		return
	case breakNode:
		n.size, n.least = 1, 1
		return
	case tableNode:
		n.size, n.least = n.table.measure()
		return
	}
	n.size, n.least = measureAll(n.children)
	prefix := 0
	switch n.kind {
	case linkNode:
		n.size, n.least = n.size+5, max(n.least, 5)
	case headerNode:
		prefix = int(n.number) + 1
	case quoteNode, bulletsNode, meaningNode:
		prefix = 2
	case numbersNode:
		prefix = n.numberWidth()
	}
	n.size += prefix
	n.least += prefix
}

// measureText is the length of a text with its spaces collapsed.
func measureText(text string) int {
	trimmed := strings.TrimFunc(text, func(r rune) bool { return !takesSpace(r) })
	size := 0
	space := false
	for _, r := range trimmed {
		if !takesSpace(r) {
			space = true
			continue
		}
		columns, _ := runeWidth(r)
		if size += columns; space {
			size++
		}
		space = false
	}
	if size > 0 && !strings.HasPrefix(text, trimmed) {
		size++
	}
	return size
}

// numberWidth is the length of the longest number of a list, with the full
// stop and the space after it.
func (n *node) numberWidth() int {
	return max(len(numbered(n.number)), len(numbered(n.number+int64(len(n.children))-1)))
}

func numbered(i int64) string {
	return strconv.FormatInt(i, 10) + ". "
}

// textMaker writes nodes to a renderer. It collects the addresses of links.
type textMaker struct {
	links []string
}

func (t *textMaker) renderAll(r *renderer, nodes []*node) {
	for _, n := range nodes {
		t.render(r, n)
	}
}

func (t *textMaker) render(r *renderer, n *node) {
	switch n.kind {
	case textNode:
		r.inline(n.text)
	case breakNode:
		r.lineBreak()
	case imageNode:
		if n.text != "" {
			r.inline("[" + n.text + "]")
		}
	case groupNode:
		t.renderAll(r, n.children)
	case linkNode:
		t.links = append(t.links, n.text)
		r.inline("[")
		t.renderAll(r, n.children)
		r.inline("]")
		r.inline("[" + strconv.Itoa(len(t.links)) + "]")
	case strikeNode:
		r.struck++
		t.renderAll(r, n.children)
		r.struck--
	case raisedNode:
		if digits, ok := raisedDigits(n.children); ok {
			r.inline(digits)
			return
		}
		r.inline("^{")
		t.renderAll(r, n.children)
		r.inline("}")
	case preNode:
		r.pre++
		t.block(r, n.children)
		r.pre--
	case blockNode, itemNode:
		t.block(r, n.children)
	case divNode:
		r.flush()
		t.renderAll(r, n.children)
		r.flush()
	case headerNode:
		prefix := strings.Repeat("#", int(n.number)) + " "
		t.indentBlock(r, n, prefix)
	case quoteNode:
		t.indentBlock(r, n, "> ")
	case bulletsNode:
		for _, item := range n.children {
			t.indent(r, []*node{item}, n.least, "* ", "  ")
		}
	case numbersNode:
		width := n.numberWidth()
		indent := strings.Repeat(" ", width)
		for i, item := range n.children {
			number := numbered(n.number + int64(i))
			t.indent(r, []*node{item}, n.least, number+indent[len(number):], indent)
		}
	case termsNode:
		r.startBlock()
		t.renderAll(r, n.children)
	case termNode:
		r.flush()
		t.renderAll(r, n.children)
	case meaningNode:
		t.indent(r, n.children, n.least, "  ", "  ")
	case tableNode:
		t.table(r, n.table)
	}
}

func (t *textMaker) block(r *renderer, children []*node) {
	r.startBlock()
	t.renderAll(r, children)
	r.blockEnded = true
}

func (t *textMaker) indentBlock(r *renderer, n *node, prefix string) {
	sub, prefix, _ := t.indented(r, n.children, n.least, prefix, prefix)
	r.startBlock()
	r.append(sub, prefix, prefix)
	r.blockEnded = true
}

func (t *textMaker) indent(r *renderer, children []*node, least int, first, rest string) {
	sub, first, rest := t.indented(r, children, least, first, rest)
	r.append(sub, first, rest)
}

// narrow is less than any text should be squeezed into.
const narrow = 20

// indented renders nodes beside a prefix. Deep inside others an indented
// block gets none: nothing would be left of the line for the text. least is
// with the prefix.
func (t *textMaker) indented(r *renderer, children []*node, least int, first, rest string) (sub *renderer, _, _ string) {
	width := r.width
	if width >= min(least, len(first)+narrow) {
		width = max(0, width-len(first))
	} else {
		first, rest = "", ""
	}
	sub = &renderer{width: width}
	t.renderAll(sub, children)
	return sub, first, rest
}

// raisedDigits: a number has characters for its superscript.
func raisedDigits(children []*node) (string, bool) {
	if len(children) != 1 || children[0].kind != textNode {
		return "", false
	}
	var out strings.Builder
	for _, r := range children[0].text {
		if !isDigit(r) {
			return "", false
		}
		out.WriteRune([]rune("⁰¹²³⁴⁵⁶⁷⁸⁹")[r-'0'])
	}
	return out.String(), true
}

// footnote adds a line that is broken anywhere.
func (r *renderer) footnote(text string) {
	start, width := 0, 0
	if textColumns(text) > r.width {
		for i, c := range text {
			columns, _ := runeWidth(c)
			if width+columns > r.width {
				r.addLine(line{text: text[start:i], width: width})
				start, width = i, 0
			}
			width += columns
		}
	}
	r.addLine(line{text: text[start:], width: width})
}

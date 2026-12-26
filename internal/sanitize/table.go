// How HTML becomes plain text follows html2text
// (https://github.com/jugglerchris/rust-html2text).
//
// SPDX-FileCopyrightText: 2016 Chris Emerson
// SPDX-License-Identifier: MIT

package sanitize

import (
	"slices"
	"strings"
)

// cell is a cell of a table.
type cell struct {
	columns, rows int
	children      []*node
	size, least   int
	// above is set on the blank cells that hold the place of one that spans
	// rows in the rows below its first.
	above *cell
}

type table struct {
	rows    [][]*cell
	columns int
}

const (
	// maxSpan is more columns than the rest of any row has.
	maxSpan = 1 << 30
	// maxBlanks bounds the places held for cells that span rows.
	maxBlanks = 1 << 16
	// wideTable is a number of columns that never fits in the text.
	wideTable = 100
)

// newTable puts the cells in columns. The columns are numbered anew, for
// some tables have cells that span a billion of them: those that no cell
// tells apart are one.
func newTable(rows [][]*cell) *table {
	blanks := 0
	for i, row := range rows {
		for _, c := range row {
			c.rows = min(c.rows, len(rows)-i)
			blanks += c.rows - 1
		}
	}
	if blanks > maxBlanks {
		for _, row := range rows {
			for _, c := range row {
				c.rows = 1
			}
		}
	}

	// hanging are the cells that go on in the next row, the leftmost last.
	type span struct {
		cell        *cell
		rows, start int
	}
	var hanging []span
	edges := []int{0}
	for i, row := range rows {
		var cells []*cell
		var next []span
		column := 0
		put := func(c *cell) {
			cells = append(cells, c)
			column += c.columns
			edges = append(edges, column)
		}
		hold := func() {
			s := hanging[len(hanging)-1]
			hanging = hanging[:len(hanging)-1]
			put(&cell{columns: s.cell.columns, rows: 1, above: s.cell})
			if s.rows > 1 {
				next = append(next, span{s.cell, s.rows - 1, s.start})
			}
		}
		for _, c := range row {
			for len(hanging) > 0 && hanging[len(hanging)-1].start <= column {
				hold()
			}
			if c.rows > 1 {
				next = append(next, span{c, c.rows - 1, column})
			}
			put(c)
		}
		for len(hanging) > 0 {
			if gap := hanging[len(hanging)-1].start - column; gap > 0 {
				put(&cell{columns: gap, rows: 1})
			}
			hold()
		}
		rows[i] = cells
		slices.Reverse(next)
		hanging = next
	}
	slices.Sort(edges)
	edges = slices.Compact(edges)

	t := &table{rows: rows}
	for _, row := range rows {
		position, column := 0, 0
		for _, c := range row {
			position += c.columns
			next, _ := slices.BinarySearch(edges, position)
			c.columns, column = next-column, next
		}
		t.columns = max(t.columns, column)
	}
	return t
}

// measure estimates the columns the table wants and the least it can do
// with.
func (t *table) measure() (size, least int) {
	if t.columns == 0 {
		return 0, 0
	}
	size, least = t.columns-1, t.columns-1
	if t.columns > wideTable {
		for _, row := range t.rows {
			for _, c := range row {
				c.size, c.least = measureAll(c.children)
				size += c.size
			}
		}
		return size, least
	}
	leasts := make([]int, t.columns)
	for _, row := range t.rows {
		column := 0
		for _, c := range row {
			c.size, c.least = measureAll(c.children)
			size += c.size / c.columns * c.columns
			for range c.columns {
				leasts[column] = max(leasts[column], c.least/c.columns)
				column++
			}
		}
	}
	for _, n := range leasts {
		least += n
	}
	return size, least
}

// layout gives each column its share of width, by how much there is in it.
// ok is false when they do not fit side by side.
func (t *table) layout(width int) (widths []int, ok bool) {
	if t.columns > wideTable || width == 0 {
		return nil, false
	}
	sizes, leasts := make([]int, t.columns), make([]int, t.columns)
	for _, row := range t.rows {
		column := 0
		for _, c := range row {
			for range c.columns {
				sizes[column] = max(sizes[column], c.size/c.columns)
				leasts[column] = max(leasts[column], c.least/c.columns)
				column++
			}
		}
	}
	total, needed := 0, max(0, t.columns-1)
	for i := range sizes {
		total += sizes[i]
		needed += leasts[i]
	}
	if needed > width {
		return nil, false
	}
	widths = make([]int, t.columns)
	used := max(0, t.columns-1)
	for i, size := range sizes {
		if size > 0 {
			widths[i] = min(size, max(size*width/total, leasts[i]))
			used += widths[i]
		}
	}
	for ; used > width; used-- {
		// Take one from the column with the most to spare, and of those from
		// the widest.
		best := 0
		for i := range widths {
			spare, most := max(0, widths[i]-leasts[i]), max(0, widths[best]-leasts[best])
			if spare > most || spare == most && widths[i] > widths[best] {
				best = i
			}
		}
		widths[best]--
	}
	return widths, true
}

// table writes a table with lines around its cells, or the cells one below
// the other when they do not fit.
func (t *textMaker) table(r *renderer, table *table) {
	widths, ok := table.layout(r.width)
	border := r.width
	if ok {
		border = -1
		for _, w := range widths {
			if w > 0 {
				border += w + 1
			}
		}
	}
	r.startBlock()
	if border > 0 {
		r.addLine(line{border: newBorder(border, '─')})
	}
	var hanging []column
	for _, row := range table.rows {
		if ok {
			hanging = t.row(r, row, widths, hanging)
		} else {
			t.stackedRow(r, row)
		}
	}
}

// row writes the cells of a row side by side. hanging are the ones of the
// rows above that go on in this one; it returns those that go on below.
func (t *textMaker) row(r *renderer, row []*cell, widths []int, hanging []column) []column {
	var columns []column
	show := false
	first := 0
	for _, c := range row {
		width := 0
		for _, w := range widths[first : first+c.columns] {
			width += w
		}
		first += c.columns
		if c.above != nil {
			show = true
			if i := slices.IndexFunc(hanging, func(h column) bool { return h.cell == c.above }); i >= 0 {
				columns = append(columns, hanging[i])
				continue
			}
		}
		if width == 0 {
			// Nothing in the whole column.
			continue
		}
		width += c.columns - 1
		sub := &renderer{width: width}
		t.renderAll(sub, c.children)
		show = show || !sub.empty()
		sub.flush()
		sub.fill()
		columns = append(columns, column{c, width, c.rows, sub.lines})
	}
	if !show {
		return nil
	}
	return r.appendRow(columns)
}

func (t *textMaker) stackedRow(r *renderer, row []*cell) {
	r.flush()
	if r.width > 0 {
		for i, c := range row {
			if i > 0 {
				r.addLine(line{border: newBorder(r.width, '/')})
			}
			// The width a cell across several columns gets in a row, but no
			// more than twice what a line has.
			sub := &renderer{width: min(r.width+c.columns-1, max(r.width, 2*lineColumns))}
			t.renderAll(sub, c.children)
			r.append(sub, "", "")
		}
	}
	r.addLine(line{border: newBorder(r.width, '─')})
}

// column is a cell being written beside the others of its row.
type column struct {
	cell  *cell
	width int
	// rows is in how many rows the cell is, from this one on.
	rows  int
	lines []line
}

func (c column) height() int {
	return len(c.lines) / c.rows
}

// fill makes all lines as wide as the renderer.
func (r *renderer) fill() {
	for i := range r.lines {
		l := &r.lines[i]
		if l.border != nil {
			l.border.stretch(r.width)
		} else if l.width < r.width {
			l.text += strings.Repeat(" ", r.width-l.width)
			l.width = r.width
		}
	}
}

// appendRow writes a row of cells and the line below it. It returns the
// cells that go on in the next row.
func (r *renderer) appendRow(columns []column) (hanging []column) {
	r.flush()
	total := 0
	for _, c := range columns {
		total += c.width + 1
	}
	below := newBorder(max(0, total-1), '─')
	above := newBorder(0, '─')
	if len(r.lines) > 0 && r.lines[len(r.lines)-1].border != nil {
		above = r.lines[len(r.lines)-1].border
	}
	position := 0
	for _, c := range columns {
		if position > 0 {
			above.joinBelow(position - 1)
			below.joinAbove(position - 1)
		}
		position += c.width + 1
	}
	above.stretch(position - 1)

	// The borders of a table in a cell become part of the ones of the row.
	paddings := make([]string, len(columns))
	position = 0
	for i := range columns {
		c := &columns[i]
		paddings[i] = strings.Repeat(" ", c.width)
		if len(c.lines) > 0 && c.lines[0].border != nil {
			above.mergeFromBelow(c.lines[0].border, position)
			c.lines = c.lines[1:]
		}
		if n := len(c.lines); n > 0 && c.lines[n-1].border != nil {
			last := c.lines[n-1].border
			below.mergeFromAbove(last, position)
			paddings[i] = last.linesAbove()
			c.lines = c.lines[:n-1]
		}
		position += c.width + 1
	}

	height := 0
	for _, c := range columns {
		height = max(height, c.height())
	}
	r.lines = slices.Grow(r.lines, height+1)
	parts := make([]string, len(columns))
	for i := range height {
		width := len(columns) - 1
		for j, c := range columns {
			if i < len(c.lines) {
				parts[j] = c.lines[i].String()
				width += max(c.width, c.lines[i].width)
			} else {
				parts[j] = paddings[j]
				width += c.width
			}
		}
		r.addLine(line{text: strings.Join(parts, "│"), width: width})
	}

	// A cell that goes on in the next row is not cut by the line below.
	position = 0
	for _, c := range columns {
		if c.rows > 1 {
			text := strings.Repeat(" ", c.width)
			if height < len(c.lines) {
				text = c.lines[height].String()
			}
			below.open(position, c.width, text)
			c.lines = c.lines[min(height+1, len(c.lines)):]
			c.rows--
			hanging = append(hanging, c)
		}
		position += c.width + 1
	}
	r.addLine(line{border: below})
	return hanging
}

// border is a horizontal line of a table, drawn as one character a column.
type border struct {
	segments []rune
	holes    []hole
}

// hole is where a cell passes through a border.
type hole struct {
	start, width int
	text         string
}

func newBorder(width int, segment rune) *border {
	return &border{segments: slices.Repeat([]rune{segment}, width)}
}

func (b *border) String() string {
	var out strings.Builder
	position := 0
	for _, h := range b.holes {
		out.WriteString(string(b.segments[position:h.start]))
		out.WriteString(h.text)
		position = h.start + h.width
	}
	out.WriteString(string(b.segments[position:]))
	return out.String()
}

func (b *border) stretch(width int) {
	for len(b.segments) < width {
		b.segments = append(b.segments, '─')
	}
}

// What a segment becomes when a vertical line joins it from above or from
// below, and when the border ends on its right or on its left.
var (
	joinedAbove = map[rune]rune{'─': '┴', '┬': '┼', '┌': '├', '┐': '┤'}
	joinedBelow = map[rune]rune{'─': '┬', '┴': '┼', '└': '├', '┘': '┤'}
	cutRight    = map[rune]rune{'┬': '┐', '┴': '┘', '┼': '┤', '├': '│', '┌': '│', '└': '│'}
	cutLeft     = map[rune]rune{'┬': '┌', '┴': '└', '┼': '├', '┤': '│', '┐': '│', '┘': '│'}
)

func (b *border) change(i int, to map[rune]rune) {
	if i >= 0 && i < len(b.segments) {
		if segment, ok := to[b.segments[i]]; ok {
			b.segments[i] = segment
		}
	}
}

func (b *border) joinAbove(i int) {
	b.stretch(i + 1)
	b.change(i, joinedAbove)
}

func (b *border) joinBelow(i int) {
	b.stretch(i + 1)
	b.change(i, joinedBelow)
}

func (b *border) mergeFromBelow(other *border, start int) {
	for i, segment := range other.segments {
		if strings.ContainsRune("┴┬┼└┘", segment) {
			b.joinBelow(start + i)
		}
	}
}

func (b *border) mergeFromAbove(other *border, start int) {
	for i, segment := range other.segments {
		if strings.ContainsRune("┴┬┼┌┐", segment) {
			b.joinAbove(start + i)
		}
	}
}

// linesAbove are the vertical lines that end in the border, for the lines
// above it.
func (b *border) linesAbove() string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune("┴┼└┘", r) {
			return '│'
		}
		return ' '
	}, string(b.segments))
}

// open makes a hole and ends the border on both sides of it.
func (b *border) open(start, width int, text string) {
	b.change(start-1, cutRight)
	b.change(start+width, cutLeft)
	b.holes = append(b.holes, hole{start, width, text})
}

package mailparse

import (
	"bytes"
	"math"
	"slices"
	"strings"
)

const (
	// maxDepth is how deep multiparts and attached messages may be nested,
	// the message itself included.
	maxDepth = 64
	maxParts = 10_000
	// maxEncodedNesting is how many base64 or quoted-printable messages may
	// be inside each other: each one is decoded to a copy.
	maxEncodedNesting = 3
	// maxHeaders is for all parts together; the fields over it are left out
	// of the headers but still describe their part.
	maxHeaders = 100_000
	// maxPasses is how often the whole message may be searched for the
	// delimiters of multiparts that turn out to be broken.
	maxPasses = 20
)

// Parse reads a message. It answers false only when there is nothing to
// read: no header field and no blank line.
func Parse(raw []byte) (*Message, bool) { return parse(raw, false) }

// ParseHeaders reads the header fields of a message and leaves its body
// alone: the message has one part, with the Kind that its Content-Type says,
// and nothing in its lists of bodies and attachments.
func ParseHeaders(raw []byte) (*Message, bool) { return parse(raw, true) }

// parser goes through a message from its start to its end, in one loop: the
// open multiparts and attached messages are frames of a stack instead of
// recursive calls.
type parser struct {
	// src is what is being read: the message, or an attached message that
	// was decoded.
	src     []byte
	parts   []*Part
	headers int
	frames  []frame
	// pending are the parts of the open multiparts: those of the innermost
	// one are at the end.
	pending []*Part
	// first is the index of the first frame of src, open the number of
	// multiparts in src whose closing delimiter was not seen yet.
	first, open int
	memo        seekMemo
	encoded     int
	// budget is how many more bytes may be searched for the delimiters of
	// broken multiparts.
	budget      int64
	headersOnly bool
	// stopped is set when there may be no more parts.
	stopped bool
}

type frame struct {
	// part is the multipart, or the part a message is attached as (nil for
	// the message that is being parsed).
	part    *Part
	message *Message
	state   container
	// multipart is false for a message.
	multipart bool
	// dashed is the boundary of a multipart with the "--" before it.
	dashed []byte
	closed bool
	// children is the index in pending of its first part.
	children int
	// outer is set for a message that was decoded: where to go on after it.
	outer *outerSource
}

type outerSource struct {
	src         []byte
	first, open int
	memo        seekMemo
	next        *delimiter
}

func parse(raw []byte, headersOnly bool) (*Message, bool) {
	p := &parser{src: raw, headersOnly: headersOnly, budget: maxPasses * int64(len(raw))}
	message := p.openMessage(nil, nil)
	next, more := 0, true
	for more {
		next, more = p.part(next)
		for !more && p.encoded > 0 {
			after := p.leave()
			if !p.stopped {
				next, more = p.advance(after)
			}
		}
	}
	p.unwind(0, nil)
	return message, message.root != nil
}

// part reads the part that starts at offset. It answers where the next one
// starts, false when src has no more.
func (p *parser) part(offset int) (next int, more bool) {
	if len(p.parts) >= maxParts {
		p.extendLast()
		p.stopped = true
		return 0, false
	}
	block := p.headerBlock(offset)
	body := block.body
	if block.delimiter != nil {
		body = block.delimiter.contentEnd(p.src, offset)
	}
	parent := &p.frames[len(p.frames)-1]
	message := parent.message
	if block.fields == 0 && (block.ending == endOfSource ||
		block.ending != endBlankLine && !parent.multipart && message.root == nil) {
		return p.advance(block.delimiter)
	}

	class := classify(block.contentType, parent.state.mime)
	part := &Part{
		id:          len(p.parts),
		message:     message,
		headers:     block.headers,
		contentType: block.contentType,
		disposition: block.disposition,
		start:       offset,
		body:        body,
		end:         body,
		encoding:    block.encoding,
	}
	parent.state.parts++
	if parent.multipart {
		part.parent = parent.part
		p.pending = append(p.pending, part)
	}
	p.parts = append(p.parts, part)
	if message.root == nil {
		message.root = part
	}
	if p.headersOnly {
		part.kind = class.kind()
		part.end = len(p.src)
		return 0, false
	}

	// ending is known when the part was cut off in its headers, or when the
	// search for the delimiters of a multipart found only that.
	ending, known := block.delimiter, block.delimiter != nil
	boundary := ""
	hasBoundary := false
	if class.multipart {
		boundary, hasBoundary = part.contentType.Param("boundary")
	}
	switch {
	case hasBoundary:
		if !known && len(p.frames) < maxDepth && p.budget > 0 {
			var opened bool
			if ending, opened = p.openMultipart(part, boundary, class.mime); opened {
				part.kind = KindMultipart
				return p.advance(ending)
			}
			known = true
		}
		class = brokenMultipart
	case class.mime == mimeMessage && part.encoding == EncodingNone && !known && len(p.frames) < maxDepth:
		message.addRoles(part, roleAttachment)
		part.kind = KindMessage
		part.nested = p.openMessage(part, nil)
		return part.body, true
	}
	class.multipart = false

	if !known {
		ending = p.seek(part.body)
	}
	ending = p.leafEnd(part.body, ending, !known)
	floor := part.body
	if ending != nil && ending.frame+1 < len(p.frames) {
		floor = 0
	}
	part.setEnd(ending.end(p.src, floor))

	if class.mime == mimeMessage {
		message.addRoles(part, roleAttachment)
		if part.encoding != EncodingNone && p.encoded < maxEncodedNesting && len(p.frames) < maxDepth {
			p.enter(part, ending)
			return 0, true
		}
		part.kind = KindBinary
		return p.advance(ending)
	}
	kind, add := p.frames[len(p.frames)-1].state.place(leaf{
		class:       class,
		disposition: dispositionOf(part.disposition),
		named:       class.isTextBody() && part.FileName() != "",
	})
	part.kind = kind
	message.addRoles(part, add)
	return p.advance(ending)
}

func (p *Part) setEnd(end int) {
	p.start = min(p.start, end)
	p.body = min(p.body, end)
	p.end = end
}

// advance closes what the delimiter ends and answers where the next part
// starts.
func (p *parser) advance(d *delimiter) (next int, more bool) {
	for d != nil {
		p.unwind(d.frame+1, d)
		if !d.close {
			return d.next, true
		}
		p.closeMultipart(d.frame)
		d = p.seek(d.next)
	}
	return 0, false
}

func (p *parser) openMessage(container *Part, outer *outerSource) *Message {
	m := &Message{src: p.src, container: container}
	p.frames = append(p.frames, frame{part: container, message: m, state: messageContainer(), outer: outer})
	return m
}

// enter goes on with the decoded body of an attached message.
func (p *parser) enter(part *Part, next *delimiter) {
	outer := &outerSource{src: p.src, first: p.first, open: p.open, memo: p.memo, next: next}
	p.src = part.Decoded()
	p.first, p.open, p.memo = len(p.frames), 0, seekMemo{}
	p.encoded++
	part.kind = KindMessage
	part.nested = p.openMessage(part, outer)
}

// leave goes back to the source around a decoded message, and answers the
// delimiter after it.
func (p *parser) leave() *delimiter {
	p.unwind(p.first+1, nil)
	f := p.frames[len(p.frames)-1]
	p.frames = p.frames[:len(p.frames)-1]
	if f.message.root != nil {
		f.message.root.end = len(p.src)
	}
	p.closeMessage(f, KindBinary)
	outer := f.outer
	p.src, p.first, p.open, p.memo = outer.src, outer.first, outer.open, outer.memo
	p.encoded--
	return outer.next
}

// openMultipart looks for the first delimiter of a multipart. It answers
// that one, or false and the delimiter that ends the part when its own are
// missing: such a part is only text.
func (p *parser) openMultipart(part *Part, boundary string, mime mimeType) (*delimiter, bool) {
	// An encoded word can hide line breaks in a boundary. No delimiter has
	// them, and comparing over many lines at each line would take forever.
	if boundary == "" || strings.Contains(boundary, "\n") {
		return p.seek(part.body), false
	}
	parent := p.frames[len(p.frames)-1]
	index := len(p.frames)
	p.frames = append(p.frames, frame{
		part:      part,
		message:   part.message,
		state:     parent.state.multipart(mime, part.message),
		multipart: true,
		dashed:    []byte("--" + boundary),
		children:  len(p.pending),
	})
	p.open++
	p.memo = seekMemo{}
	found := p.seek(part.body)
	if found != nil && found.frame == index && !found.close {
		return found, true
	}
	p.remember(part.body, found)
	limit := len(p.src)
	if found != nil {
		limit = found.line
	}
	p.budget -= int64(limit - part.body)
	// Some programs forget the line break before the delimiter.
	inLine := p.midLine(index, part.body, limit)
	if found != nil && found.frame == index {
		if inLine != nil && !inLine.close {
			return inLine, true
		}
		return found, true
	}
	if inLine != nil {
		return inLine, true
	}
	p.frames = p.frames[:index]
	p.open--
	return found, false
}

// closeMultipart ends a multipart at its closing delimiter. Its frame stays
// until a delimiter of another one: what follows belongs to no part.
func (p *parser) closeMultipart(index int) {
	f := &p.frames[index]
	if f.closed {
		return
	}
	f.closed = true
	p.finishMultipart(f)
}

func (p *parser) finishMultipart(f *frame) {
	p.open--
	p.memo = seekMemo{}
	f.part.children = slices.Clone(p.pending[f.children:])
	p.pending = p.pending[:f.children]
	if f.state.sharesAlternative() {
		p.shareAlternative(f)
	}
}

// shareAlternative puts the parts of a multipart/alternative that has no
// other version of them in both bodies.
func (p *parser) shareAlternative(f *frame) {
	var from, to roles
	noText := f.message.textCount == f.state.textCount
	noHTML := f.message.htmlCount == f.state.htmlCount
	switch {
	case noText && !noHTML:
		from, to = roleHTML, roleText
	case noHTML && !noText:
		from, to = roleText, roleHTML
	default:
		return
	}
	for _, part := range p.parts[f.part.id+1:] {
		if part.message == f.message && part.roles&from != 0 {
			f.message.addRoles(part, to)
		}
	}
}

// unwind closes the frames over the first keep ones, which end at the
// delimiter or, without one, at the end of the source.
func (p *parser) unwind(keep int, d *delimiter) {
	for len(p.frames) > keep {
		f := p.frames[len(p.frames)-1]
		p.frames = p.frames[:len(p.frames)-1]
		if f.multipart && !f.closed {
			p.finishMultipart(&f)
		}
		if f.part == nil {
			if f.message.root != nil {
				f.message.root.end = len(p.src)
			}
		} else {
			floor := f.part.body
			if len(p.frames) > keep {
				floor = 0
			}
			f.part.setEnd(d.end(p.src, floor))
		}
		if !f.multipart {
			p.closeMessage(f, KindText)
		}
	}
}

// closeMessage ends a message. A part that turned out to have no message in
// it gets the kind empty.
func (p *parser) closeMessage(f frame, empty Kind) {
	if f.message.root != nil {
		f.message.closeMessage(p.parts)
	} else if f.part != nil {
		f.part.kind = empty
		f.part.nested = nil
	}
}

// extendLast gives the rest of the source to the last part, when there may
// be no more.
func (p *parser) extendLast() {
	f := p.frames[len(p.frames)-1]
	last := p.parts[len(p.parts)-1]
	if f.multipart && last.parent == f.part && last.kind != KindMultipart && last.kind != KindMessage {
		last.end = len(p.src)
	}
}

// delimiter is a boundary line of an open multipart.
type delimiter struct {
	frame int
	// line is where the "--" is, next the start of the line after it.
	line, next int
	// close is set for the last one, which has "--" after the boundary.
	close bool
}

// end is where the content before the delimiter ends: the line break before
// it is its own. It is never before floor. Without a delimiter the content
// goes to the end of the source.
func (d *delimiter) end(src []byte, floor int) int {
	if d == nil {
		return len(src)
	}
	return d.contentEnd(src, floor)
}

func (d *delimiter) contentEnd(src []byte, floor int) int {
	end := max(d.line, floor)
	if end > floor && src[end-1] == '\n' {
		end--
		if end > floor && src[end-1] == '\r' {
			end--
		}
	}
	return end
}

// seekMemo remembers that there is no delimiter between from and line, so
// that a message with many parts that have lost theirs is not searched again
// for each one.
type seekMemo struct {
	set        bool
	from, line int
}

func (p *parser) remember(from int, found *delimiter) {
	p.memo = seekMemo{set: true, from: from, line: math.MaxInt}
	if found != nil {
		p.memo.line = found.line
	}
}

// seek finds the next line, from the one that starts at from on, that is a
// delimiter of an open multipart.
func (p *parser) seek(from int) *delimiter {
	if p.open == 0 {
		return nil
	}
	if m := p.memo; m.set && m.from <= from && from <= m.line && (from == m.from || p.src[from-1] == '\n') {
		if m.line == math.MaxInt {
			return nil
		}
		return p.delimiterAt(m.line)
	}
	for {
		if d := p.delimiterAt(from); d != nil {
			return d
		}
		i := bytes.Index(p.src[from:], []byte("\n--"))
		if i < 0 {
			return nil
		}
		from += i + 1
	}
}

// delimiterAt reads the line as a delimiter of one of the open multiparts,
// the innermost first.
func (p *parser) delimiterAt(line int) *delimiter {
	rest := p.src[line:]
	if !bytes.HasPrefix(rest, []byte("--")) {
		return nil
	}
	for i := len(p.frames) - 1; i >= p.first; i-- {
		f := &p.frames[i]
		if !f.multipart || f.closed || !bytes.HasPrefix(rest, f.dashed) {
			continue
		}
		after := rest[len(f.dashed):]
		isClose := bytes.HasPrefix(after, []byte("--"))
		if isClose || len(after) == 0 || strings.IndexByte("\n\r \t", after[0]) >= 0 {
			return &delimiter{frame: i, line: line, next: p.lineAfter(line + len(f.dashed)), close: isClose}
		}
	}
	return nil
}

// midLine finds the first delimiter of a multipart that is not at the start
// of a line.
func (p *parser) midLine(index, from, limit int) *delimiter {
	dashed := p.frames[index].dashed
	i := bytes.Index(p.src[from:max(from, limit)], dashed)
	if i < 0 {
		return nil
	}
	after := from + i + len(dashed)
	return &delimiter{
		frame: index,
		line:  from + i,
		next:  p.lineAfter(after),
		close: bytes.HasPrefix(p.src[after:], []byte("--")),
	}
}

// leafEnd is the delimiter that ends a part without parts of its own, given
// the next delimiter line. When that one is of an outer multipart, the
// innermost one may have a delimiter that is not at the start of a line.
func (p *parser) leafEnd(body int, found *delimiter, remember bool) *delimiter {
	innermost := -1
	for i := len(p.frames) - 1; i >= p.first; i-- {
		if p.frames[i].multipart && !p.frames[i].closed {
			innermost = i
			break
		}
	}
	if innermost < 0 || found != nil && found.frame == innermost {
		return found
	}
	if remember {
		p.remember(body, found)
	}
	limit := len(p.src)
	if found != nil {
		limit = found.line
	}
	if d := p.midLine(innermost, body, limit); d != nil {
		return d
	}
	return found
}

func (p *parser) lineAfter(from int) int {
	i := bytes.IndexByte(p.src[from:], '\n')
	if i < 0 {
		return len(p.src)
	}
	return from + i + 1
}

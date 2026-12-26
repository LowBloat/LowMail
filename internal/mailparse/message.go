// The rules for broken messages and the lists of subject prefixes are those of
// mail-parser (https://github.com/stalwartlabs/mail-parser).
//
// SPDX-FileCopyrightText: 2020 Stalwart Labs LLC <hello@stalw.art>
// SPDX-License-Identifier: Apache-2.0 OR MIT

// Package mailparse reads e-mail messages as they are found in the wild: any
// bytes give an answer, with the mistakes of the program that wrote them
// repaired the way mail readers have come to expect.
//
// A message is untrusted input. Nothing in it makes the parser panic or do
// more than a bounded number of passes over its bytes: nesting and the
// numbers of parts and headers are limited, and what goes over a limit is
// kept as plain content instead of being taken apart.
package mailparse

import "slices"

// Kind is what a part holds.
type Kind uint8

const (
	// KindText is text other than HTML.
	KindText Kind = iota
	// KindHTML is text/html.
	KindHTML
	// KindBinary is anything that is not text.
	KindBinary
	// KindInlineBinary is a KindBinary to be shown in the text: marked
	// inline, or a resource of a multipart/related.
	KindInlineBinary
	// KindMultipart has Children.
	KindMultipart
	// KindMessage is an attached message (message/rfc822), taken apart in
	// Nested.
	KindMessage
)

// Message is the message that was parsed, or one attached to it.
type Message struct {
	src       []byte
	root      *Part
	container *Part
	// all has the parts from the root to the last one inside this message,
	// those of attached messages included; parts only its own.
	all, parts, text, html, attachments []*Part

	textCount, htmlCount int
}

// Raw is what the offsets of the message's parts and headers count from: the
// bytes given to Parse or, for a message that was attached encoded, its
// decoded bytes.
func (m *Message) Raw() []byte { return m.src }

// Root is the part of the message itself: its headers and its whole body.
func (m *Message) Root() *Part { return m.root }

// Headers are the header fields of the message.
func (m *Message) Headers() Headers { return m.root.headers }

// Container is the part a nested message is attached as, nil for the message
// that was parsed.
func (m *Message) Container() *Part { return m.container }

// AllParts has every part, those of attached messages included, in the order
// they are written. In the message that was parsed the index of a part is
// its ID.
func (m *Message) AllParts() []*Part { return m.all }

// Parts are the parts of this message, without those of messages attached to
// it.
func (m *Message) Parts() []*Part { return m.parts }

// Part finds a part of this message, or of one attached to it, by ID; nil
// when there is none.
func (m *Message) Part(id int) *Part {
	i := id - m.root.id
	if i < 0 || i >= len(m.all) {
		return nil
	}
	return m.all[i]
}

// TextBody are the parts to show, one after the other, as the plain text of
// the message (RFC 8621 section 4.1.4). A message without text has its HTML
// parts here, and images between the texts are included.
func (m *Message) TextBody() []*Part { return m.text }

// HTMLBody are the parts to show, one after the other, as the HTML of the
// message; like TextBody, with the text parts of a message without HTML.
func (m *Message) HTMLBody() []*Part { return m.html }

// Attachments are the parts to offer as attachments (RFC 8621 section
// 4.1.4), the inline images of an HTML body included.
func (m *Message) Attachments() []*Part { return m.attachments }

// FirstText is the first part of the text body as text, taken out of the
// HTML when there is no other; false when the body starts with something
// else or is missing.
func (m *Message) FirstText() (string, bool) {
	if len(m.text) == 0 {
		return "", false
	}
	text, ok := m.text[0].Text()
	if ok && m.text[0].kind == KindHTML {
		text = HTMLToText(text)
	}
	return text, ok
}

// Part is one part of a message: the message itself, a multipart or
// something inside one.
type Part struct {
	id                       int
	message                  *Message
	parent                   *Part
	children                 []*Part
	nested                   *Message
	headers                  Headers
	contentType, disposition *ContentType
	start, body, end         int
	kind                     Kind
	encoding                 Encoding
	roles                    roles
}

// roles say in which lists of its message a part is.
type roles uint8

const (
	roleText roles = 1 << iota
	roleHTML
	roleAttachment
)

// ID is the number of the part among all parts of the message that was
// parsed, in the order they are written; the message itself is 0. The same
// bytes always give the same numbers.
func (p *Part) ID() int { return p.id }

// Kind is what the part holds, whatever its Content-Type says: a multipart
// whose parts cannot be found is text, one that names no boundary is binary.
func (p *Part) Kind() Kind { return p.kind }

// Message is the message the part belongs to.
func (p *Part) Message() *Message { return p.message }

// Parent is the multipart the part is in; nil for the root of a message.
func (p *Part) Parent() *Part { return p.parent }

// Children are the parts of a multipart.
func (p *Part) Children() []*Part { return p.children }

// Nested is the attached message of a KindMessage part, nil for any other.
func (p *Part) Nested() *Message { return p.nested }

// IsMultipart says that the part was taken apart into Children.
func (p *Part) IsMultipart() bool { return p.kind == KindMultipart }

// InTextBody says that the part is in the TextBody of its message.
func (p *Part) InTextBody() bool { return p.roles&roleText != 0 }

// InHTMLBody says that the part is in the HTMLBody of its message.
func (p *Part) InHTMLBody() bool { return p.roles&roleHTML != 0 }

// IsAttachment says that the part is in the Attachments of its message.
func (p *Part) IsAttachment() bool { return p.roles&roleAttachment != 0 }

// Headers are the header fields of the part.
func (p *Part) Headers() Headers { return p.headers }

// ContentType is the last Content-Type of the part; nil when it is missing
// or has no type at all.
func (p *Part) ContentType() *ContentType { return p.contentType }

// Disposition is the last Content-Disposition of the part, with "inline",
// "attachment"... as its Type; nil when missing.
func (p *Part) Disposition() *ContentType { return p.disposition }

// ContentID is the Content-ID without angle brackets, "" when there is none.
func (p *Part) ContentID() string { return p.headers.lastID("Content-ID") }

// FileName is the name the part gives to its file, decoded but otherwise as
// the sender wrote it: it may have slashes or control characters, but nothing
// that shows its end somewhere else. "" when there is none.
func (p *Part) FileName() string {
	name, ok := p.disposition.Param("filename")
	if !ok {
		name, _ = p.contentType.Param("name")
	}
	return leftToRight(name)
}

// Encoding is the Content-Transfer-Encoding of the part.
func (p *Part) Encoding() Encoding { return p.encoding }

// Offsets are where the headers, the body and the end of the part are in the
// Raw bytes of its Message.
func (p *Part) Offsets() (header, body, end int) { return p.start, p.body, p.end }

// Raw is the part as it is in the message, headers included, without the
// line break that belongs to the boundary after it: what a multipart/signed
// signature covers (RFC 3156 section 5).
func (p *Part) Raw() []byte { return p.slice(p.start, p.end) }

// RawHeaders are the header fields as written, with the blank line that ends
// them.
func (p *Part) RawHeaders() []byte { return p.slice(p.start, p.body) }

// RawBody is the body as written, still encoded.
func (p *Part) RawBody() []byte { return p.slice(p.body, p.end) }

func (p *Part) slice(from, to int) []byte {
	if from > to {
		return nil
	}
	return p.message.src[from:to:to]
}

// Decoded is the body without its transfer encoding. It may share memory
// with the message: do not change it.
func (p *Part) Decoded() []byte { return p.encoding.Decode(p.RawBody()) }

// DecodedLen is the length of Decoded.
func (p *Part) DecodedLen() int { return p.encoding.decodedLen(p.RawBody()) }

// Text is the decoded body in UTF-8, read with the charset the part names;
// false for a part that is neither KindText nor KindHTML.
func (p *Part) Text() (string, bool) {
	if p.kind != KindText && p.kind != KindHTML {
		return "", false
	}
	label, _ := p.contentType.Param("charset")
	return decodeCharset(label, p.Decoded()), true
}

// closeMessage makes the lists of a message whose parts are all known.
func (m *Message) closeMessage(parts []*Part) {
	m.all = slices.Clip(parts[m.root.id:])
	for _, p := range m.all {
		if p.message != m {
			continue
		}
		m.parts = append(m.parts, p)
		if p.InTextBody() {
			m.text = append(m.text, p)
		}
		if p.InHTMLBody() {
			m.html = append(m.html, p)
		}
		if p.IsAttachment() {
			m.attachments = append(m.attachments, p)
		}
	}
}

func (m *Message) addRoles(p *Part, add roles) {
	add &^= p.roles
	p.roles |= add
	if add&roleText != 0 {
		m.textCount++
	}
	if add&roleHTML != 0 {
		m.htmlCount++
	}
}

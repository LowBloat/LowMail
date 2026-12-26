// How the encoding of a part is chosen follows mail-builder
// (https://github.com/stalwartlabs/mail-builder).
//
// SPDX-FileCopyrightText: 2020 Stalwart Labs LLC <hello@stalw.art>
// SPDX-License-Identifier: Apache-2.0 OR MIT

package compose

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"strings"
)

// part is a MIME part: one with children is a multipart.
type part struct {
	contentType string
	params      []param
	// disposition is "inline", "attachment" or "" for none.
	disposition string
	filename    string
	contentID   string
	children    []*part
	body        []byte
	// text: the body is lines of text, whose ends may be written another way.
	text bool
	// raw: the body goes as it is. Neither an attached message (RFC 2046
	// section 5.2.1) nor the report of a receipt (RFC 8098 section 3) may be
	// encoded.
	raw bool
}

func textPart(contentType, body string, params ...param) *part {
	return &part{contentType: contentType, params: params, body: []byte(body), text: true}
}

var utf8Charset = param{"charset", "utf-8"}

func multipart(subtype string, children ...*part) *part {
	return &part{contentType: "multipart/" + subtype, children: children}
}

// eightBit says whether the part goes with bytes that are not ASCII.
func (p *part) eightBit() bool {
	for _, child := range p.children {
		if child.eightBit() {
			return true
		}
	}
	return p.raw && !isASCII(p.body)
}

// write writes the header fields of the part, a blank line and its body.
func (p *part) write(out *bytes.Buffer) {
	params := p.params
	var boundary string
	if p.children != nil {
		// Neither quoted-printable nor base64 can have "=_".
		boundary = "=_" + rand.Text()
		params = append(params[:len(params):len(params)], param{"boundary", boundary})
	}
	field(out, "Content-Type", func(w *fieldWriter) { w.parameters(p.contentType, params) })
	switch p.disposition {
	case "inline":
		out.WriteString("Content-Disposition: inline\r\n")
	case "attachment":
		field(out, "Content-Disposition", func(w *fieldWriter) { w.parameters("attachment", []param{{"filename", p.filename}}) })
	}
	if p.contentID != "" {
		field(out, "Content-ID", func(w *fieldWriter) { w.ids([]string{p.contentID}) })
	}
	switch {
	case p.children != nil:
		if p.eightBit() {
			out.WriteString("Content-Transfer-Encoding: 8bit\r\n") // RFC 2045 section 6.4
		}
		out.WriteString("\r\n")
		for _, child := range p.children {
			out.WriteString("\r\n--" + boundary + "\r\n")
			child.write(out)
		}
		out.WriteString("\r\n--" + boundary + "--\r\n")
	case p.raw:
		encoding := "7bit"
		if p.eightBit() {
			encoding = "8bit"
		}
		out.WriteString("Content-Transfer-Encoding: " + encoding + "\r\n\r\n")
		out.Write(crlf(p.body))
	default:
		writeBody(out, p.body, p.text, strings.HasPrefix(p.contentType, "text/"))
	}
}

// writeBody writes the Content-Transfer-Encoding, the blank line and the
// body. lines: it is lines of text; else its line ends are kept, but it may
// still be readable text.
func writeBody(out *bytes.Buffer, body []byte, lines, readable bool) {
	const field = "Content-Transfer-Encoding: "
	if lines || readable {
		if isPlain(body, lines) {
			out.WriteString(field + "7bit\r\n\r\n")
			out.Write(crlf(body))
			return
		}
		start := out.Len()
		out.WriteString(field + "quoted-printable\r\n\r\n")
		if writeQuotedPrintable(out, body, lines, base64Len(len(body))-1) {
			return
		}
		out.Truncate(start)
	}
	if lines {
		body = crlf(body) // RFC 2045 section 6.8
	}
	out.WriteString(field + "base64\r\n\r\n")
	writeBase64(out, body)
}

// isPlain says whether text can go without an encoding: ASCII in short lines
// that end in CRLF or, where line ends may change, in LF, without spaces
// that would be lost.
func isPlain(body []byte, lines bool) bool {
	const longest = 77 // with the line end
	start := 0
	for i, c := range body {
		switch {
		case c >= 0x7f, c == 0, c == '\r' && (i+1 == len(body) || body[i+1] != '\n'):
			return false
		case c == '\n':
			end := i
			if i > 0 && body[i-1] == '\r' {
				end--
			} else if !lines {
				return false
			}
			if i+1-start > longest || lines && end > 0 && isBlank(body[end-1]) {
				return false
			}
			start = i + 1
		}
	}
	return len(body)-start <= longest && (len(body) == 0 || !isBlank(body[len(body)-1]))
}

func isBlank(c byte) bool { return c == ' ' || c == '\t' }

// crlf ends every line in CRLF.
func crlf(body []byte) []byte {
	var out []byte
	done := 0
	for i, c := range body {
		switch {
		case c == '\r' && (i+1 == len(body) || body[i+1] != '\n'), c == '\n' && (i == 0 || body[i-1] != '\r'):
			out = append(append(out, body[done:i]...), '\r', '\n')
			done = i + 1
		}
	}
	if done == 0 {
		return body
	}
	return append(out, body[done:]...)
}

// writeQuotedPrintable writes body in lines of at most 76 characters (RFC
// 2045 section 6.7); false when that takes over limit characters. Unless it
// is lines of text its line ends are encoded too.
func writeQuotedPrintable(out *bytes.Buffer, body []byte, lines bool, limit int) bool {
	const longest = 75 // and "=" at the end of a line that goes on
	limit += out.Len()
	column := 0
	need := func(n int) {
		if column+n > longest {
			out.WriteString("=\r\n")
			column = 0
		}
		column += n
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		lineEnd := lineEndAt(body, i)
		switch {
		case lines && lineEnd > 0:
			out.WriteString("\r\n")
			column = 0
			i += lineEnd - 1
		case c > ' ' && c <= '~' && c != '=', isBlank(c) && i+1 < len(body) && !(lines && lineEndAt(body, i+1) > 0):
			need(1)
			out.WriteByte(c)
		default:
			need(3)
			out.WriteByte('=')
			out.WriteByte(upperHex[c>>4])
			out.WriteByte(upperHex[c&15])
		}
		if out.Len() > limit {
			return false
		}
	}
	return true
}

// lineEndAt is the length of the LF or CRLF at i, 0 when there is none.
func lineEndAt(body []byte, i int) int {
	switch {
	case body[i] == '\n':
		return 1
	case body[i] == '\r' && i+1 < len(body) && body[i+1] == '\n':
		return 2
	}
	return 0
}

const (
	// base64Input bytes make a line of base64Line characters.
	base64Input = 57
	base64Line  = 76
)

func base64Len(n int) int {
	encoded := base64.StdEncoding.EncodedLen(n)
	return encoded + (encoded+base64Line-1)/base64Line*len("\r\n")
}

func writeBase64(out *bytes.Buffer, body []byte) {
	out.Grow(base64Len(len(body)))
	var line [base64Line + 2]byte
	for len(body) > 0 {
		n := min(base64Input, len(body))
		encoded := append(base64.StdEncoding.AppendEncode(line[:0], body[:n]), '\r', '\n')
		out.Write(encoded)
		body = body[n:]
	}
}

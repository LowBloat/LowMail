// Package wire has what the protocols of the test server share: a reader for
// lines and literals, the grammar of IMAP commands and responses (ManageSieve
// uses the same strings) and the SASL mechanisms.
package wire

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strconv"
)

// ErrTooLong is the error for a line over the limit of its reader.
var ErrTooLong = errors.New("line too long")

// LineReader reads lines that end in CRLF or LF, and blocks of a known size.
type LineReader struct {
	src io.Reader
	// buf has what was read and not handed out yet; its first scanned bytes
	// have no line end.
	buf     []byte
	scanned int
}

// NewLineReader reads from src, usually a connection.
func NewLineReader(src io.Reader) *LineReader { return &LineReader{src: src} }

// ReadLine reads one line and returns it with its line end. The error is
// io.EOF when the input ends before a line, io.ErrUnexpectedEOF when it ends
// inside of one and ErrTooLong when limit bytes have come without a line end.
// The caller may keep and change the line.
func (r *LineReader) ReadLine(limit int) ([]byte, error) {
	for {
		if i := bytes.IndexByte(r.buf[r.scanned:], '\n'); i >= 0 {
			return r.take(r.scanned + i + 1), nil
		}
		r.scanned = len(r.buf)
		if len(r.buf) > limit {
			return nil, ErrTooLong
		}
		if err := r.fill(0); err != nil {
			if err == io.EOF && len(r.buf) > 0 {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}
}

// ReadExact reads n bytes, io.ErrUnexpectedEOF when there are fewer. The
// memory grows with what arrives, not with what the client announced. The
// caller may keep and change the block.
func (r *LineReader) ReadExact(n int) ([]byte, error) {
	for len(r.buf) < n {
		if err := r.fill(n - len(r.buf)); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}
	return r.take(n), nil
}

// fill reads what there is, with room for about hint bytes.
func (r *LineReader) fill(hint int) error {
	r.buf = slices.Grow(r.buf, min(max(hint, 4096), 1<<20))
	n, err := r.src.Read(r.buf[len(r.buf):cap(r.buf)])
	r.buf = r.buf[:len(r.buf)+n]
	if n > 0 {
		// An error that came with the bytes comes again with the next read.
		return nil
	}
	return err
}

// take hands out the first n bytes. Their capacity ends with them, so that
// appending to them does not write over the rest.
func (r *LineReader) take(n int) []byte {
	out := r.buf[:n:n]
	r.buf = r.buf[n:]
	r.scanned = 0
	return out
}

// TrimEOL takes a CRLF or LF off the end of a line.
func TrimEOL(line []byte) []byte {
	return bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
}

// LiteralMarker reads the "{n}" or "{n+}" at the end of a line without its
// line end: the size of the literal that follows, and whether the client waits
// for a go-ahead before it sends it (no "+").
func LiteralMarker(line []byte) (size int, synchronizing, ok bool) {
	inner, ok := bytes.CutSuffix(line, []byte("}"))
	if !ok {
		return 0, false, false
	}
	open := bytes.LastIndexByte(inner, '{')
	if open < 0 {
		return 0, false, false
	}
	digits, plus := bytes.CutSuffix(inner[open+1:], []byte("+"))
	if len(digits) > 12 || !isDigits(digits) {
		return 0, false, false
	}
	size, err := strconv.Atoi(string(digits))
	return size, !plus, err == nil
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isDigits(b []byte) bool {
	for _, c := range b {
		if !isDigit(c) {
			return false
		}
	}
	return len(b) > 0
}

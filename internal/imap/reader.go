package imap

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/netx"
)

const (
	// maxResponse is the most one response may take in memory: a message
	// that size is refused by every provider anyway.
	maxResponse = 512 << 20
	// maxText is the most of a response outside its literals: the threads or
	// the UIDs of a folder of millions of messages fit.
	maxText = 64 << 20
)

var errTooLarge = errors.New("incoming data too large")

// reader splits what a server sends into responses: a line, or, for data, a
// line with the literals announced at its end ({12}) and the lines that go
// on after them. It does not look further into them, so an answer the client
// cannot make sense of never puts it out of step with the server.
type reader struct {
	src *bufio.Reader
	// The response being read. It stays here when a read times out and next
	// goes on from there: IDLE depends on it.
	buf []byte
	// line is where the current line starts in buf.
	line int
	// literal is how much of a literal is still to come.
	literal int
	// text counts the bytes outside literals.
	text int
}

func newReader(src io.Reader) *reader { return &reader{src: bufio.NewReaderSize(src, 32<<10)} }

// next is the next response, without its final CRLF. The slice is the
// caller's.
func (r *reader) next() ([]byte, error) {
	for {
		if err := r.readLiteral(); err != nil {
			return nil, err
		}
		chunk, err := r.src.ReadSlice('\n')
		r.buf = append(r.buf, chunk...)
		r.text += len(chunk)
		if r.text > maxText || len(r.buf) > maxResponse {
			return nil, errTooLarge
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// A line feed alone is part of the line: some servers let one
		// through inside a quoted file name.
		line, whole := bytes.CutSuffix(r.buf[r.line:], []byte("\r\n"))
		if !whole {
			continue
		}
		size, literal := announcedLiteral(line)
		if !literal || r.line == 0 && isStatusLine(line) {
			response := r.buf[:len(r.buf)-2]
			r.buf, r.line, r.text = nil, 0, 0
			return response, nil
		}
		if size > uint64(maxResponse-len(r.buf)) {
			return nil, errTooLarge
		}
		r.literal = int(size)
		r.line = len(r.buf) + r.literal
	}
}

// readLiteral reads what is left of a literal. The buffer grows with what
// arrives, not with what was announced.
func (r *reader) readLiteral() error {
	for r.literal > 0 {
		if len(r.buf) == cap(r.buf) {
			r.buf = slices.Grow(r.buf, min(r.literal+128, max(len(r.buf), 256<<10)))
		}
		end := min(cap(r.buf), len(r.buf)+r.literal)
		n, err := r.src.Read(r.buf[len(r.buf):end])
		r.buf = r.buf[:len(r.buf)+n]
		r.literal -= n
		if err != nil {
			return err
		}
	}
	return nil
}

// announcedLiteral reads the size of the literal at the end of a line:
// {12}, or ~{12} for binary data.
func announcedLiteral(line []byte) (uint64, bool) {
	inner, ok := bytes.CutSuffix(line, []byte("}"))
	if !ok {
		return 0, false
	}
	// 20 digits and a plus sign are more than any size needs.
	open := bytes.LastIndexByte(inner[max(0, len(inner)-22):], '{')
	if open < 0 {
		return 0, false
	}
	open += max(0, len(inner)-22)
	if open > 0 && strings.IndexByte(` (~"]>)`, inner[open-1]) < 0 {
		// The end of a name that is not quoted, not a literal.
		return 0, false
	}
	digits, _ := bytes.CutSuffix(inner[open+1:], []byte("+"))
	size, err := strconv.ParseUint(string(digits), 10, 64)
	return size, err == nil
}

// isStatusLine recognizes the lines that end in text for people, which has
// no literals even when it looks like one: "* OK", "A0001 NO", "+ ".
func isStatusLine(line []byte) bool {
	if bytes.HasPrefix(line, []byte("+")) {
		return true
	}
	_, rest, _ := strings.Cut(string(line[:min(len(line), 128)]), " ")
	word, _, _ := strings.Cut(strings.TrimLeft(rest, " "), " ")
	return isStatus(netx.LowerASCII(word))
}

func isStatus(word string) bool {
	switch word {
	case "ok", "no", "bad", "bye", "preauth":
		return true
	}
	return false
}

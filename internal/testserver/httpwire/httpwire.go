// Package httpwire is the little HTTP/1.1 that the CalDAV and OAuth servers of
// the test server need. Unlike net/http it takes a request as it comes, with a
// stray "%" in the path for example, and it answers with exactly the header
// fields that it is given.
package httpwire

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

const maxHeader = 64 * 1024

var errRefused = errors.New("not a request for this server")

// Request is a request that has been read as a whole.
type Request struct {
	// Method is in upper case.
	Method string
	// Path is without escapes; Query is as it came, without the "?".
	Path, Query string
	// Body is valid UTF-8.
	Body   string
	header map[string]string
}

// Header is the value of the first field with the name, "" when there is none.
func (r *Request) Header(name string) string { return r.header[wire.Lower(name)] }

// ReadRequest reads the next request of a connection. After an error the
// connection is of no use: it is over, or the request is too large or has a
// body without a Content-Length.
func ReadRequest(r *wire.LineReader, maxBody int) (*Request, error) {
	lines, err := readHead(r)
	if err != nil {
		return nil, err
	}
	words := strings.Fields(lines[0])
	if len(words) < 2 {
		return nil, errRefused
	}
	path, query, _ := strings.Cut(words[1], "?")
	req := &Request{Method: wire.Upper(words[0]), Path: Unescape(path), Query: query, header: map[string]string{}}
	for _, line := range lines[1:] {
		name, value, ok := strings.Cut(line, ":")
		name = wire.Lower(strings.TrimSpace(name))
		if _, seen := req.header[name]; ok && !seen {
			req.header[name] = strings.TrimSpace(value)
		}
	}
	// Without a number there is no body.
	size, _ := strconv.ParseUint(req.Header("Content-Length"), 10, 63)
	if _, chunked := req.header["transfer-encoding"]; chunked || size > uint64(maxBody) {
		return nil, errRefused
	}
	body, err := r.ReadExact(int(size))
	if err != nil {
		return nil, err
	}
	req.Body = wire.Text(body)
	return req, nil
}

// readHead reads the lines up to the blank one, at least one of them. Blank
// lines before the request do not count.
func readHead(r *wire.LineReader) ([]string, error) {
	var lines []string
	size := 0
	for {
		raw, err := r.ReadLine(maxHeader)
		if err != nil {
			return nil, err
		}
		line := strings.TrimRight(string(raw), "\r\n")
		size += len(line)
		if size > maxHeader || !utf8.ValidString(line) {
			return nil, errRefused
		}
		if line != "" {
			lines = append(lines, line)
		} else if len(lines) > 0 {
			return lines, nil
		}
	}
}

// Unescape decodes "%2F" and the like, and leaves alone a "%" that does not
// begin an escape.
func Unescape(text string) string {
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		if text[i] == '%' && i+2 < len(text) {
			if c, err := strconv.ParseUint(text[i+1:i+3], 16, 8); err == nil {
				out = append(out, byte(c))
				i += 2
				continue
			}
		}
		out = append(out, text[i])
	}
	return wire.Text(out)
}

// Response is an answer. Its Content-Length is that of the body.
type Response struct {
	Status int
	// Header has whole fields, "ETag: 1" for example.
	Header []string
	Body   string
}

// Write sends the response.
func (r Response) Write(w io.Writer) error {
	head := append([]string{
		fmt.Sprintf("HTTP/1.1 %d %s", r.Status, http.StatusText(r.Status)),
		fmt.Sprintf("Content-Length: %d", len(r.Body)),
	}, r.Header...)
	_, err := io.WriteString(w, strings.Join(head, "\r\n")+"\r\n\r\n"+r.Body)
	return err
}

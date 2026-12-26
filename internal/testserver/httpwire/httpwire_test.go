package httpwire

import (
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

func TestReadRequest(t *testing.T) {
	r := wire.NewLineReader(strings.NewReader("\r\n\nput /dav/a%40b/1%.ics?x=%41 HTTP/1.1\r\n" +
		"if-match: \"1\" \r\nIf-Match: \"2\"\r\nno field\r\nX-Colon: a:b\nContent-Length: 6\r\n\r\nol\u00e1\xff!" +
		"GET /dav/\r\nContent-Length: many\r\n\r\n" +
		"GET\r\n\r\n"))
	req, err := ReadRequest(r, 6)
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != "PUT" || req.Path != "/dav/a@b/1%.ics" || req.Query != "x=%41" || req.Body != "olá\ufffd!" {
		t.Errorf("got %+v", req)
	}
	for name, want := range map[string]string{"IF-MATCH": `"1"`, "x-colon": "a:b", "Depth": "", "no field": ""} {
		if got := req.Header(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	// The next one on the connection, without a version or a good length.
	if req, err = ReadRequest(r, 6); err != nil || req.Method != "GET" || req.Path != "/dav/" || req.Body != "" {
		t.Errorf("got %+v, %v", req, err)
	}
	if req, err = ReadRequest(r, 6); err == nil {
		t.Errorf("a request without a target: %+v", req)
	}
}

func TestReadRequestRefuses(t *testing.T) {
	line := "X: " + strings.Repeat("x", 1000) + "\r\n"
	for name, text := range map[string]string{
		"nothing":          "",
		"half a line":      "GET /",
		"half a header":    "GET / HTTP/1.1\r\nHost: x\r\n",
		"half a body":      "PUT / HTTP/1.1\r\nContent-Length: 3\r\n\r\nab",
		"too large a body": "PUT / HTTP/1.1\r\nContent-Length: 11\r\n\r\n01234567890",
		"a chunked body":   "PUT / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n1\r\na\r\n0\r\n\r\n",
		"8-bit header":     "GET / HTTP/1.1\r\nX: \xff\r\n\r\n",
		"a long line":      "GET / HTTP/1.1\r\nX: " + strings.Repeat("x", maxHeader) + "\r\n\r\n",
		"many lines":       "GET / HTTP/1.1\r\n" + strings.Repeat(line, maxHeader/len(line)+1) + "\r\n",
	} {
		if req, err := ReadRequest(wire.NewLineReader(strings.NewReader(text)), 10); err == nil {
			t.Errorf("%s: got %+v", name, req)
		}
	}
}

func TestUnescape(t *testing.T) {
	for text, want := range map[string]string{
		"/dav/a%40b/": "/dav/a@b/", "%41": "A", "%c3%A1": "á", "%zz%": "%zz%", "100%": "100%", "%4": "%4", "%+1": "%+1", "%ff": "\ufffd", "a+b": "a+b",
	} {
		if got := Unescape(text); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

func TestWrite(t *testing.T) {
	var out strings.Builder
	if err := (Response{Status: 207, Header: []string{"ETag: 1", "X: y"}, Body: "olá"}).Write(&out); err != nil {
		t.Fatal(err)
	}
	if err := (Response{Status: 404}).Write(&out); err != nil {
		t.Fatal(err)
	}
	want := "HTTP/1.1 207 Multi-Status\r\nContent-Length: 4\r\nETag: 1\r\nX: y\r\n\r\noláHTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n"
	if out.String() != want {
		t.Errorf("got %q", out.String())
	}
}

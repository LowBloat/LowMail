package wire

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestLiteralMarker(t *testing.T) {
	for _, tt := range []struct {
		line string
		size int
		sync bool
		ok   bool
	}{
		{"a APPEND INBOX {12}", 12, true, true},
		{"a APPEND INBOX {12+}", 12, false, true},
		{"{0}", 0, true, true},
		{"{a}{7}", 7, true, true},
		{"{999999999999}", 999999999999, true, true},
		{"a LOGIN x y", 0, false, false},
		{"a {}", 0, false, false},
		{"a {+}", 0, false, false},
		{"a {-1}", 0, false, false},
		{"a {1} ", 0, false, false},
		{"a 1}", 0, false, false},
		{"a {9999999999999}", 0, false, false},
		{"", 0, false, false},
	} {
		size, sync, ok := LiteralMarker([]byte(tt.line))
		if ok != tt.ok || ok && (size != tt.size || sync != tt.sync) {
			t.Errorf("LiteralMarker(%q) = %d, %t, %t", tt.line, size, sync, ok)
		}
	}
}

func TestTrimEOL(t *testing.T) {
	for line, want := range map[string]string{"a\r\n": "a", "a\n": "a", "a\r": "a", "a\n\r\n": "a\n", "\r\n": "", "": ""} {
		if got := string(TrimEOL([]byte(line))); got != want {
			t.Errorf("TrimEOL(%q) = %q, want %q", line, got, want)
		}
	}
}

func TestLineReader(t *testing.T) {
	const data = "one\r\ntwo\nabcdethree\r\n"
	for name, src := range map[string]io.Reader{
		"at once":       strings.NewReader(data),
		"byte by byte":  iotest.OneByteReader(strings.NewReader(data)),
		"end with data": iotest.DataErrReader(strings.NewReader(data)),
	} {
		t.Run(name, func(t *testing.T) {
			r := NewLineReader(src)
			line := func() string {
				t.Helper()
				b, err := r.ReadLine(100)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			if got := line(); got != "one\r\n" {
				t.Errorf("got %q", got)
			}
			if got := line(); got != "two\n" {
				t.Errorf("got %q", got)
			}
			if got, err := r.ReadExact(5); err != nil || string(got) != "abcde" {
				t.Errorf("got %q, %v", got, err)
			}
			if got := line(); got != "three\r\n" {
				t.Errorf("got %q", got)
			}
			if _, err := r.ReadLine(100); err != io.EOF {
				t.Errorf("at the end: %v", err)
			}
		})
	}
}

func TestLineReaderErrors(t *testing.T) {
	if _, err := NewLineReader(strings.NewReader("half a line")).ReadLine(100); err != io.ErrUnexpectedEOF {
		t.Errorf("a line without its end: %v", err)
	}
	if _, err := NewLineReader(strings.NewReader("abc")).ReadExact(4); err != io.ErrUnexpectedEOF {
		t.Errorf("a short block: %v", err)
	}
	if _, err := NewLineReader(strings.NewReader("")).ReadExact(1); err != io.ErrUnexpectedEOF {
		t.Errorf("no block: %v", err)
	}
	if got, err := NewLineReader(strings.NewReader("")).ReadExact(0); err != nil || len(got) != 0 {
		t.Errorf("an empty block: %q, %v", got, err)
	}
	broken := errors.New("broken")
	if _, err := NewLineReader(iotest.ErrReader(broken)).ReadLine(100); err != broken {
		t.Errorf("a broken connection: %v", err)
	}
	// The error comes as soon as the limit is passed, not when the line ends.
	client, server := io.Pipe()
	go server.Write(bytes.Repeat([]byte("x"), 101))
	if _, err := NewLineReader(client).ReadLine(100); err != ErrTooLong {
		t.Errorf("a line over the limit: %v", err)
	}
}

// What was handed out stays as it is, whatever the caller does with it and
// whatever is read next.
func TestLineReaderDoesNotAlias(t *testing.T) {
	r := NewLineReader(strings.NewReader("first\nsecond\nthird\n"))
	first, _ := r.ReadLine(100)
	_ = append(first, "overwritten"...)
	second, _ := r.ReadLine(100)
	third, _ := r.ReadExact(6)
	if string(first) != "first\n" || string(second) != "second\n" || string(third) != "third\n" {
		t.Errorf("got %q, %q, %q", first, second, third)
	}
}

func TestASCII(t *testing.T) {
	if !EqualFold(`\seen`, `\SEEN`) || EqualFold("k", "\u212a") || EqualFold("a", "ab") {
		t.Error("EqualFold folds the ASCII letters and no others")
	}
	if got := Lower("ÇÃo@Example.COM"); got != "ÇÃo@example.com" {
		t.Errorf("Lower: %q", got)
	}
	if got := Upper("ção-fetch"); got != "çãO-FETCH" {
		t.Errorf("Upper: %q", got)
	}
	if got := Text([]byte("a\xe2\x82b\xff")); got != "a\ufffdb\ufffd" {
		t.Errorf("Text: %q", got)
	}
	if got := TrimSpace([]byte(" \t\v a \r\n")); string(got) != "\v a" {
		t.Errorf("TrimSpace: %q", got)
	}
}

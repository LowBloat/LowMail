package mailparse

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestParseContentType(t *testing.T) {
	for _, tt := range []struct {
		value, want string
		params      []Param
	}{
		{" text/plain\r\n", "text/plain", nil},
		{"Text/HTML; Charset=UTF-8", "text/html", []Param{{"charset", "UTF-8"}}},
		{"text/plain;charset=\"utf-8\";format=flowed", "text/plain", []Param{{"charset", "utf-8"}, {"format", "flowed"}}},
		{"multipart/mixed;\r\n\tboundary=\"a b;c=\\\"d\"", "multipart/mixed", []Param{{"boundary", `a b;c="d`}}},
		{"multipart/mixed; boundary = x ; y = z", "multipart/mixed", []Param{{"boundary", "x"}, {"y", "z"}}},
		{"text/plain (a comment; charset=x); charset=utf-8", "text/plain", []Param{{"charset", "utf-8"}}},
		{"attachment; filename=a b.txt", "attachment", []Param{{"filename", "a b.txt"}}},
		{"attachment; filename=\"a.txt", "attachment", []Param{{"filename", "a.txt"}}},
		{"attachment; filename=", "attachment", nil},
		{"attachment; filename=\"\"; size=3", "attachment", []Param{{"size", "3"}}},
		{"inline", "inline", nil},
		{"text", "text", nil},
		{"text/plain;;; ;a=b;", "text/plain", []Param{{"a", "b"}}},
		{"text/plain\r\nX-Next: a=b", "text/plain", nil},
		// Encoded words, which RFC 2047 forbids here.
		{`x/y; name="=?utf-8?q?relat=C3=B3rio.pdf?="`, "x/y", []Param{{"name", "relatório.pdf"}}},
		{"x/y; name==?utf-8?b?w6EucGRm?=", "x/y", []Param{{"name", "á.pdf"}}},
		{"x/y; name=\"=?utf-8?q?a?=\r\n =?utf-8?q?b?=\"", "x/y", []Param{{"name", "ab"}}},
		// Bytes that are not ASCII.
		{"x/y; name=\"relatório.pdf\"", "x/y", []Param{{"name", "relatório.pdf"}}},
		{"x/y; name=\"caf\xe9\"", "x/y", []Param{{"name", "caf\uFFFD"}}},
		// RFC 2231.
		{"x/y; name*=utf-8''relat%C3%B3rio.pdf", "x/y", []Param{{"name", "relatório.pdf"}}},
		{"x/y; name*=iso-8859-1'pt'relat%F3rio.pdf", "x/y", []Param{{"name-language", "pt"}, {"name", "relatório.pdf"}}},
		{"x/y; name*0=\"a\"; name*1=\"b\"; name*2=c", "x/y", []Param{{"name", "abc"}}},
		{"x/y; name*2=c; name*0=a; name*1=b", "x/y", []Param{{"name", "abc"}}},
		{"x/y; name*0*=utf-8''%C3; name*1*=%A1; name*2=%20b", "x/y", []Param{{"name", "á%20b"}}},
		{"x/y; name*=utf-8''100%", "x/y", []Param{{"name", "100"}}},
		{"x/y; name*=utf-8''100%zz", "x/y", []Param{{"name", "100%zz"}}},
		{"x/y; name*1=b; size=3", "x/y", []Param{{"size", "3"}, {"name", "b"}}},
	} {
		got := ParseContentType([]byte(tt.value))
		if got.String() != tt.want || !reflect.DeepEqual(got.Params, tt.params) {
			t.Errorf("ParseContentType(%q)\n got %s %q\nwant %s %q", tt.value, got, got.Params, tt.want, tt.params)
		}
	}
}

func TestNoContentType(t *testing.T) {
	for _, value := range []string{"", " \r\n", ";a=b", "/plain", "(comment)", "\"\""} {
		if got := ParseContentType([]byte(value)); got != nil {
			t.Errorf("ParseContentType(%q) = %+v", value, got)
		}
	}
	var none *ContentType
	if _, ok := none.Param("charset"); ok || none.Is("", "") || none.String() != "" {
		t.Error("a nil ContentType is not empty")
	}
}

func TestContentTypeParam(t *testing.T) {
	ct := ParseContentType([]byte("a/b; x=1; X=2"))
	if v, ok := ct.Param("x"); !ok || v != "1" {
		t.Errorf("got %q, %v; the first one counts", v, ok)
	}
	if _, ok := ct.Param("y"); ok {
		t.Error("found a parameter that is not there")
	}
	if !ct.Is("a", "b") || ct.Is("a", "") {
		t.Error("Is is wrong")
	}
}

func TestManyParams(t *testing.T) {
	for _, format := range []string{"; a%d=b", "; a*%d=b", "; a*%d*=%%41", "; a%d*=x'y'z", "; a=b"} {
		var value strings.Builder
		value.WriteString("x/y")
		for i := range 50_000 {
			if strings.Contains(format, "%d") {
				fmt.Fprintf(&value, format, i)
			} else {
				value.WriteString(format)
			}
		}
		if got := ParseContentType([]byte(value.String())); len(got.Params) > maxParams {
			t.Errorf("%q: %d parameters", format, len(got.Params))
		}
	}
}

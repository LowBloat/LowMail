package mailparse

import (
	"strings"
	"testing"
)

func TestParseText(t *testing.T) {
	for value, want := range map[string]string{
		"":                      "",
		" \r\n":                 "",
		" Saying Hello\r\n":     "Saying Hello",
		" a\r\n b\r\n\tc \r\n":  "a b c",
		" a  b":                 "a  b",
		" a \r\nTo: next field": "a",
		" =?ISO-8859-1?Q?Relat=F3rio?= mensal\r\n": "Relatório mensal",
		"=?utf-8?B?w6E=?=":                         "á",
		"=?utf-8?b?w6E?=":                          "á",
		"=?UTF-8*pt?q?=C3=A1?=":                    "á",
		"=?utf-8?q?a_b=5F?=":                       "a b_",
		"x =?utf-8?q?a?= y":                        "x a y",
		"x=?utf-8?q?a?=y":                          "xay",
		// White space between two words is only how they were split.
		"=?utf-8?q?a?= =?utf-8?q?b?=":        "ab",
		"=?utf-8?q?a?=\r\n =?utf-8?q?b?=":    "ab",
		"=?utf-8?q?a?==?utf-8?q?b?=":         "ab",
		"=?utf-8?q?a?= =?iso-8859-1?q?=E9?=": "aé",
		"=?utf-8?q?a?= b =?utf-8?q?c?=":      "a b c",
		// A character split between two words.
		"=?utf-8?q?=C3?= =?UTF-8?q?=A1?=":     "á",
		"=?utf-8?b?4p?= =?utf-8?b?g?=":        "\uFFFD",
		"=?gb2312?b?xOM=?= =?gb2312?b?usM=?=": "你好",
		"=?iso-2022-jp?b?GyRCRnxLXBsoQg==?=":  "日本",
		"=?utf-7?q?Fr+APY-sche?=":             "Frösche",
		// Spaces and folding inside of the word, which are not allowed.
		"=?utf-8?q?a b?=":      "a b",
		"=?utf-8?q?a\r\n  b?=": "ab",
		"=?utf-8?b?w6 E=?=":    "á",
		// Words that are not valid stay.
		"=?utf-8?q?=ZZ?=":        "=?utf-8?q?=ZZ?=",
		"=?utf-8?b?w6*E?=":       "=?utf-8?b?w6*E?=",
		"=?utf-8?x?a?=":          "=?utf-8?x?a?=",
		"=??q?a?=":               "=??q?a?=",
		"=?*en?q?a?=":            "=?*en?q?a?=",
		"=?utf-8?q?a":            "=?utf-8?q?a",
		"=?utf-8?q?a?= =?broken": "a =?broken",
		"=?":                     "=?",
		"2 = 2 ?= 3":             "2 = 2 ?= 3",
		// Bytes that are not ASCII.
		"caf\xc3\xa9":                     "café",
		"caf\xe9 =?utf-8?q?a?=":           "caf\uFFFD a",
		"=?no-such-charset?q?=C3=A1=E9?=": "á\uFFFD",
	} {
		if got := ParseText([]byte(value)); got != want {
			t.Errorf("ParseText(%q) = %q, want %q", value, got, want)
		}
	}
}

func TestLongEncodedWord(t *testing.T) {
	text := strings.Repeat("a", 900)
	if got := ParseText([]byte("=?utf-8?q?" + text + "?=")); got != text {
		t.Error("a word much longer than RFC 2047 allows was not read")
	}
	value := "=?utf-8?q?" + strings.Repeat("a", 2000) + "?="
	if got := ParseText([]byte(value)); got != value {
		t.Error("a word without a sensible end was read")
	}
}

func TestLossy(t *testing.T) {
	// One U+FFFD for each sequence that breaks off, as browsers do it.
	for in, want := range map[string]string{
		"ok é":          "ok é",
		"\xff\xfe":      "\uFFFD\uFFFD",
		"\xe2\x82x":     "\uFFFDx",
		"\xf0\x9f\x98":  "\uFFFD",
		"\xed\xa0\x80":  "\uFFFD\uFFFD\uFFFD",
		"\xef\xbb\xbfa": "\uFEFFa",
		"\xc0\xaf":      "\uFFFD\uFFFD",
	} {
		if got := lossy([]byte(in)); got != want {
			t.Errorf("lossy(%q) = %+q, want %+q", in, got, want)
		}
	}
}

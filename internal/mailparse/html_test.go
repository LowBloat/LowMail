package mailparse

import "testing"

func TestHTMLToText(t *testing.T) {
	for in, want := range map[string]string{
		"":                               "",
		"plain":                          "plain",
		"  a \r\n\t b  ":                 "a b",
		"<p>One</p><p>Two</p>":           "One\nTwo\n",
		"One<br>Two<BR/>Three":           "One\nTwo\nThree",
		"<b>bo</b>ld <i>it</i>":          "bold it",
		"<head><title>T</title></head>a": "a",
		"<style>p{}</style>a<script>x()</script>b<template>c</template>": "ab",
		"a<!-- b > c -->d":                           "ad",
		"a<!-- never ends":                           "a",
		"<!DOCTYPE html><html>a</html>":              "a",
		"&lt;a&gt; &amp; &eacute;&#233;&#xe9;&#XE9;": "<a> & éééé",
		"&copy;2026 a&nbsp;b":                        "©2026 a\u00a0b",
		"&nosuch; &amp &#x110000; &#xD800;":          "&nosuch; &amp \uFFFD \uFFFD",
		"&NotEqualTilde;":                            "≂̸",
		"a & b; c":                                   "a & b; c",
		"<a href=\"https://x\">link</a>":             "link",
		"a < b":                                      "a",
		"<p":                                         "",
		"<style>never closed":                        "",
	} {
		if got := HTMLToText(in); got != want {
			t.Errorf("HTMLToText(%q) = %q, want %q", in, got, want)
		}
	}
}

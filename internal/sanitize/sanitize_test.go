package sanitize

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/LowBloat/LowMail/internal/trust/weburl"
)

func contains(t *testing.T, got string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(got, part) {
			t.Errorf("%q is missing in %q", part, got)
		}
	}
}

func lacks(t *testing.T, got string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(got, part) {
			t.Errorf("%q is in %q", part, got)
		}
	}
}

func TestRemovesScriptsAndRemoteImages(t *testing.T) {
	const input = `<p onclick="x()">Hi<script>alert(1)</script><img src="https://t.example/p.gif"><img src="cid:logo@x"></p>
            <style>@import url(https://x/y.css); body { background: url('https://x/bg.png') } p { color: red }</style>
            <a href="javascript:alert(1)">bad</a><a href="https://ok.example">ok</a><form><input></form>`
	cids := map[string]string{"logo@x": "data:image/png;base64,AAAA"}
	s := Sanitize(input, cids, false)
	if !s.Remote || !s.UsedCIDs["logo@x"] {
		t.Errorf("got %+v", s)
	}
	contains(t, s.HTML, "color: red", "data:image/png;base64,AAAA", "https://ok.example", BlockedImage)
	lacks(t, s.HTML, "script", "onclick", "https://t.example", "https://x/bg.png", "@import", "<input", "<form")

	contains(t, Sanitize(input, cids, true).HTML, "https://t.example/p.gif")
}

func TestContentIDs(t *testing.T) {
	cids := map[string]string{"Logo@X": "data:image/png;base64,AAAA", "other@x": "data:image/png;base64,BBBB"}
	s := Sanitize(`<img src="cid:logo@x"><img src=" CID:<LOGO@x> "><img src="cid:gone@x"><img src="cid:other@x" onclick="x">`, cids, false)
	want := `<img src="data:image/png;base64,AAAA"><img src="data:image/png;base64,AAAA"><img src="` + BlockedImage +
		`"><img src="data:image/png;base64,BBBB">`
	if s.HTML != want {
		t.Errorf("got  %s\nwant %s", s.HTML, want)
	}
	if used := slices.Sorted(maps.Keys(s.UsedCIDs)); !slices.Equal(used, []string{"Logo@X", "other@x"}) {
		t.Errorf("used %q", used)
	}
	if s.Remote || s.BlockedImages != 0 {
		t.Errorf("got %+v", s)
	}
}

func TestCountsAndBlocksTrackers(t *testing.T) {
	const input = `<p>Hi</p>
            <img src="https://images.shop.example/hero.jpg" width="600" alt="Hero">
            <img src="https://track.shop.example/open.gif?u=1" width="1" height="1">
            <img src="https://shop.example/o.png" style="display:none">
            <img src="https://t.list-manage.com/track/open.php?u=2" width="20" height="20">
            <img src="cid:missing@x"><img src="data:image/png;base64,AAAA" width="1" height="1">`
	s := Sanitize(input, nil, false)
	if s.Trackers != 3 || s.BlockedImages != 4 || !s.Remote {
		t.Errorf("got %+v", s)
	}
	lacks(t, s.HTML, "example/")
	// The last one: inline images are not trackers.
	contains(t, s.HTML, `alt="Hero"`, "data:image/png;base64,AAAA")

	// Showing images still blocks the trackers.
	shown := Sanitize(input, nil, true)
	if shown.Trackers != 3 || shown.BlockedImages != 0 || !shown.Remote {
		t.Errorf("got %+v", shown)
	}
	contains(t, shown.HTML, "https://images.shop.example/hero.jpg")
	lacks(t, shown.HTML, "track.shop.example", "list-manage", "shop.example/o.png")

	none := Sanitize("<p>plain <b>text</b></p>", nil, false)
	if none.HTML != "<p>plain <b>text</b></p>" || none.Remote || none.Trackers+none.BlockedImages+none.LinkMismatches != 0 || len(none.UsedCIDs) != 0 {
		t.Errorf("got %+v", none)
	}
}

func TestBlockedImageInMessageDoesNotCount(t *testing.T) {
	if s := Sanitize(`<img src="`+BlockedImage+`"><img src="`+BlockedImage+`#lm-0">`, nil, false); s.BlockedImages != 0 || s.Trackers != 0 {
		t.Errorf("got %+v", s)
	}
}

func TestMarksLinksWhoseTextNamesAnotherSite(t *testing.T) {
	const input = `<p><a href="https://evil.example/login?a=1&amp;b=2">https://bank.example/login</a>
            <a href="https://click.bank.example/c/1"><b>bank.example</b>/offers</a>
            <a href="https://evil.example">Read more</a>
            <a href="https://www.bank.example">www.bank.example</a>
            <a href="mailto:x@bank.example">bank.example</a>
            <a href="https://evil.example" data-lm-link-host="trusted.example">evil</a>
            <abbr title="x">bank.example</abbr></p>
            <style>/* <a href="https://evil.example">bank.example</a> */ p { color: red }</style>`
	s := Sanitize(input, nil, false)
	if s.LinkMismatches != 1 || strings.Count(s.HTML, LinkHostAttr) != 1 {
		t.Errorf("got %+v", s)
	}
	contains(t, s.HTML, `data-lm-link-host="bank.example"`, `href="https://evil.example/login?a=1&amp;b=2"`, `rel="noopener noreferrer"`)
	// Mail cannot set the mark itself.
	lacks(t, s.HTML, "trusted.example")

	// Marks are removed again for HTML that leaves the reading pane.
	stripped := StripLinkMarks(s.HTML)
	lacks(t, stripped, LinkHostAttr)
	if want := strings.Replace(s.HTML, ` data-lm-link-host="bank.example"`, "", 1); stripped != want {
		t.Errorf("got  %s\nwant %s", stripped, want)
	}
	if got := StripLinkMarks("<p>x</p>"); got != "<p>x</p>" {
		t.Errorf("got %s", got)
	}
}

func TestLinkMismatch(t *testing.T) {
	tests := []struct {
		input  string
		marked bool
	}{
		// A closing tag inside an attribute does not end the link.
		{`<a href="https://evil.example/login"><span title="</a>">https://bank.example/login</span></a>`, true},
		{`<a href="https://evil.example/login"><img alt="</a>" src="data:image/gif;base64,R0lGODlhAQABAAAAACw=">https://bank.example/login</a>`, true},
		// A hidden space splitting the address.
		{`<a href="https://evil.example/login">https://bank.example/<span style="font-size:0"> </span>login</a>`, true},
		// A styled child that does not make the text show again.
		{`<a href="https://evil.example/login">https://bank.example/<span style="font-size:0"><b style="color:red"> </b></span>login</a>`, true},
		{`<a href="https://evil.example/login">bank.example<span style="display:none"> x</span>/login</a>`, true},
		// A hidden decoy naming the real destination first.
		{`<a href="https://evil.example/login"><span style="display:none">https://evil.example </span>https://bank.example/login</a>`, true},
		{`<a href="https://evil.example/login"><div style="opacity:0"><b style="color:red">evil.example</b></div>bank.example</a>`, true},
		// So is what a style element contains.
		{`<a href="https://evil.example/login"><style>evil.example</style>bank.example</a>`, true},
		// A zero-width space inside the domain.
		{`<a href="https://evil.example">bank&#8203;.example</a>`, true},
		{"<a href=\"https://evil.example\">bank\u200b.example</a>", true},
		// Text inside a font-size:0 wrapper that sets its own size shows.
		{`<a href="https://evil.example"><span style="font-size:0"><span style="font-size:16px">bank.example</span></span></a>`, true},
		// Hidden text is ignored, not the link: an honest one stays unmarked.
		{`<a href="https://bank.example"><span style="display:none">evil.example</span>bank.example</a>`, false},
	}
	for _, test := range tests {
		s := Sanitize(test.input, nil, false)
		if marked := strings.Contains(s.HTML, `data-lm-link-host="bank.example"`); marked != test.marked || (s.LinkMismatches == 1) != test.marked {
			t.Errorf("%s: got %+v", test.input, s)
		}
	}
}

func TestVisibleText(t *testing.T) {
	root := &html.Node{Type: html.ElementNode, Data: "div"}
	for _, n := range parseFragment(` a<span style="display:none">b<span>c</span>d</span>e<br>f` + "\n\u00a0 <i>g </i>") {
		root.AppendChild(n)
	}
	if got := visibleText(root, nil); got != "aef g" {
		t.Errorf("got %q", got)
	}
}

func TestAllowlist(t *testing.T) {
	const link = ` target="_blank" rel="noopener noreferrer"`
	for input, want := range map[string]string{
		"":                         "",
		"1 < 2":                    "1 &lt; 2",
		"a & b &amp; c &copy;":     "a &amp; b &amp; c ©",
		"\"quoted\" 'text' > &gt;": `"quoted" 'text' &gt; &gt;`,
		"a\u00a0b&nbsp;c":          "a&nbsp;b&nbsp;c",
		"a\r\nb\rc&#13;d":          "a\nb\nc&#13;d",
		"a\x00b\xffc":              "ab\ufffdc",
		"\ufeffabc":                "abc",

		// Unknown elements go, their content stays.
		"<o:p>a</o:p><x-y>b</x-y><blink>c</blink><marquee>d</marquee>":     "abcd",
		"<html><head>a</head><body bgcolor=red><div>b</div></body></html>": "a<div>b</div>",
		"<!doctype html><!-- comment --><?php x ?><p>a<!-- b --></p>":      "<p>a</p>",
		"<title>a<b></title><textarea><i>b</textarea>":                     "a&lt;b&gt;&lt;i&gt;b",
		"<noscript><b>a</b></noscript><iframe src=x><p>b</p></iframe>":     "&lt;b&gt;a&lt;/b&gt;&lt;p&gt;b&lt;/p&gt;",
		"<button>a</button><select><option>b</select><label>c</label>":     "abc",
		// These with it.
		"an <script>evil()</script> example":                          "an  example",
		"a<script src=x></script>b<script>c":                          "ab",
		"a<template><p>b</p></template>c":                             "ac",
		"a<svg><title>b</title><circle/><g><text>c</text></g></svg>d": "ad",
		"a<math><mi>b</mi>c</math>d":                                  "acd",
		"a<image src=x>b<set>c</set>d":                                "a<img>bd",

		// Elements are closed and put where they belong.
		"<b>a<p>b":                            "<b>a<p>b</p></b>",
		"</p></div><p>a</div>":                "<p></p><p>a</p>",
		"<table><td>a<p>b</table>":            "<table><tbody><tr><td>a<p>b</p></td></tr></tbody></table>",
		"<table>a<tr><td>b</td></tr></table>": "a<table><tbody><tr><td>b</td></tr></tbody></table>",
		"<ul><li>a<li>b</ul>":                 "<ul><li>a</li><li>b</li></ul>",
		"<p>a<br/>b<hr>c<wbr>d<img>":          "<p>a<br>b</p><hr>c<wbr>d<img>",
		"<pre>\n\na\n</pre><pre>\nb</pre>":    "<pre>\n\na\n</pre><pre>b</pre>",

		// Attributes.
		`<p id="a" CLASS=b lang='c' dir=rtl title="&quot;<&amp;>" onclick=x data-a=b hidden>a`: `<p id="a" class="b" lang="c" dir="rtl" title="&quot;&lt;&amp;&gt;">a</p>`,
		`<table background="x"><tr><td nowrap width=1% background="cid:x">a`:                   `<table><tbody><tr><td nowrap="" width="1%">a</td></tr></tbody></table>`,
		`<blockquote cite="javascript:x" type=cite>a</blockquote><p cite=x>b`:                  `<blockquote cite="javascript:x" type="cite">a</blockquote><p>b</p>`,
		`<p x"y='z' <b =c title=a>d`:       `<p title="a">d</p>`,
		`<p title=a title=b>c`:             `<p title="a">c</p>`,
		`<ol start=3 type=a><li value=2>a`: `<ol start="3" type="a"><li>a</li></ol>`,

		// Links.
		`<a href="HTTPS://A.example/?a=1&b">a</a>`:                         `<a href="HTTPS://A.example/?a=1&amp;b"` + link + `>a</a>`,
		`<a href="mailto:a@b.example" target=_top rel=opener name=n>a</a>`: `<a href="mailto:a@b.example" name="n"` + link + `>a</a>`,
		`<a>a</a>`:                                 `<a` + link + `>a</a>`,
		`<a href="/a">a</a>`:                       `<a` + link + `>a</a>`,
		`<a href=" #a">a</a>`:                      `<a href="#a"` + link + `>a</a>`,
		`<a href="//a.example">a</a>`:              `<a href="https://a.example"` + link + `>a</a>`,
		`<a href="www.a.com.br/x?y#z">a</a>`:       `<a href="https://www.a.com.br/x?y#z"` + link + `>a</a>`,
		`<img src="//a.example/x.png">`:            `<img>`,
		`<a href="javascript:alert(1)">a</a>`:      `<a` + link + `>a</a>`,
		`<a href=" java&#10;script&colon;x">a</a>`: `<a` + link + `>a</a>`,
		`<a href="&#1;javascript:x">a</a>`:         `<a` + link + `>a</a>`,
		`<a href="vbscript:x">a</a>`:               `<a` + link + `>a</a>`,
		`<a href="file:///C:/x">a</a>`:             `<a` + link + `>a</a>`,
		`<a href="data:text/html,x">a</a>`:         `<a` + link + `>a</a>`,
		"<a href=\"da\tta:text/html,x\">a</a>":     `<a` + link + `>a</a>`,
		`<a href="cid:x">a</a>`:                    `<a` + link + `>a</a>`,
		`<p href="https://a.example">a`:            `<p>a</p>`,

		// Images.
		`<img src="x.png" alt=a><img src="blob:x"><img src="data:text/html,x"><img src="ftp://a.example/x.png">`: `<img alt="a"><img><img><img>`,
		`<img srcset="https://a.example/x.png 2x" src="data:image/png;base64,A" loading=lazy>`:                   `<img src="data:image/png;base64,A">`,
	} {
		if got := Sanitize(input, nil, false).HTML; got != want {
			t.Errorf("%q\ngot  %q\nwant %q", input, got, want)
		}
	}
}

func TestLinkAddress(t *testing.T) {
	for href, want := range map[string]string{
		"https://a.example/x":       "https://a.example/x",
		"mailto:ana@example.com":    "mailto:ana@example.com",
		"javascript:alert(1)":       "javascript:alert(1)",
		"java\nscript:x.com":        "java\nscript:x.com",
		"a.com:javascript:alert(1)": "a.com:javascript:alert(1)",
		"":                          "",
		"#":                         "#",
		"#top":                      "#top",
		" #to\np ":                  "#top",
		"//example.com/x":           "https://example.com/x",
		`\\example.com\x`:           `https:\\example.com\x`,
		"//":                        "//",
		"/x":                        "/x",
		"www.example.com":           "https://www.example.com",
		"WWW.Example.COM/A?b":       "https://WWW.Example.COM/A?b",
		"\n empresa.com.br \n":      "https://empresa.com.br",
		"example.com:8080/x":        "https://example.com:8080/x",
		"example.com?x=ana@b.com":   "https://example.com?x=ana@b.com",
		"lojas.exemplo.com.br#x":    "https://lojas.exemplo.com.br#x",
		"ação.com.br":               "https://ação.com.br",
		"lowbloat.github.io":        "https://lowbloat.github.io",
		"ana@example.com":           "mailto:ana@example.com",
		"ana@example.com/x":         "ana@example.com/x",
		"@example.com":              "@example.com",
		"ana@localhost":             "ana@localhost",
		// Files, and what is no site.
		"page.html":      "page.html",
		"img/a.png":      "img/a.png",
		"../a.com":       "../a.com",
		"com.br":         "com.br",
		".com":           ".com",
		"a b.com":        "a b.com",
		"click here":     "click here",
		"[link]":         "[link]",
		"{{url}}":        "{{url}}",
		"192.168.0.1/x":  "192.168.0.1/x",
		"a.com%2Fx.com":  "a.com%2Fx.com",
		"%7B%7Burl%7D.a": "%7B%7Burl%7D.a",
	} {
		got := linkAddress(href)
		if got != want {
			t.Errorf("%q: got %q, want %q", href, got, want)
		}
		if again := linkAddress(got); again != got {
			t.Errorf("%q: %q becomes %q", href, got, again)
		}
	}
	// The warning about another site sees the address completed here.
	r := Sanitize(`<a href="www.evil.com/x">www.bank.com</a>`, nil, false)
	if r.LinkMismatches != 1 || !strings.Contains(r.HTML, `data-lm-link-host="www.bank.com"`) {
		t.Errorf("%+v", r)
	}
}

func TestRemote(t *testing.T) {
	for input, want := range map[string]bool{
		`<img src="https://a.example/x.png">`:                           true,
		`<img src=" //a.example/x.png">`:                                false, // no address of its own to complete it
		`<img src="data:image/png;base64,A">`:                           false,
		`<table background="https://a.example/x.png"><tr><td>a</table>`: true,
		`<body background="http://a.example/x.png">`:                    false, // the parser leaves no body
		`<x-y background="http://a.example/x.png">`:                     true,
		`<p style="background: URL( 'https://a.example/x.png')">`:       true,
		`<style>@import "x.css";</style>`:                               true,
		`<a href="https://a.example">a</a>`:                             false,
	} {
		if s := Sanitize(input, nil, false); s.Remote != want {
			t.Errorf("%s: got %+v", input, s)
		} else {
			lacks(t, strings.ReplaceAll(s.HTML, `href="https://a.example"`, ""), "a.example")
		}
	}
}

// safe reports what should not be in sanitized HTML, as read by a browser
// that puts it in a page.
func safe(t *testing.T, input, output string) {
	t.Helper()
	context := &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"}
	for _, scripting := range []bool{true, false} {
		nodes, err := html.ParseFragmentWithOptions(strings.NewReader(output), context, html.ParseOptionEnableScripting(scripting))
		if err != nil {
			t.Fatalf("%q -> %q: %v", input, output, err)
		}
		for _, root := range nodes {
			for n := root; n != nil; n = following(n, root, true) {
				switch {
				case n.Type == html.TextNode:
					continue
				case n.Type != html.ElementNode, !allowedTags[n.Data], n.Namespace != "":
					t.Fatalf("%q -> %q: %s %s", input, output, n.Namespace, n.Data)
				}
				for _, a := range n.Attr {
					ok := a.Namespace == "" && (anyTagAttributes[a.Key] || tagAttributes[n.Data][a.Key] || n.Data == "a" && (a.Key == "rel" || a.Key == LinkHostAttr))
					if place := a.Key == "href" && strings.HasPrefix(a.Val, "#"); !place && (a.Key == "href" || a.Key == "src") {
						u, err := weburl.Parse(a.Val)
						ok = ok && err == nil && urlSchemes[u.Scheme] && (a.Key == "src") == (u.Scheme == "data") && u.Scheme != "cid"
					}
					if !ok {
						t.Fatalf("%q -> %q: %s %s=%q", input, output, n.Data, a.Key, a.Val)
					}
				}
				if n.Data == "a" {
					if rel, _ := attr(n, "rel"); rel != "noopener noreferrer" {
						t.Fatalf("%q -> %q: rel=%q", input, output, rel)
					}
				}
			}
		}
	}
	if again := Sanitize(output, nil, false); again.HTML != output {
		t.Fatalf("%q\nonce  %q\ntwice %q", input, output, again.HTML)
	} else if again.Remote {
		t.Fatalf("%q\nremote content in %q", input, output)
	}
}

// Ways to make the sanitizer and the browser read different things.
var mutations = []string{
	`<svg></p><style><a id="</style><img src=1 onerror=alert(1)>">`,
	`<svg><p><style><!--</style><img src=x onerror=alert(1)>--></style></svg>`,
	`<svg><style><img src=x onerror=alert(1)></style></svg>`,
	`<svg><desc><style><img src=x onerror=alert(1)></style></desc></svg>`,
	`<svg><title><style><img src=x onerror=alert(1)></style></title></svg>`,
	`<svg><foreignObject><math><mi><style></style><img src=x onerror=alert(1)></mi></math></foreignObject></svg>`,
	`<math><style><img src=x onerror=alert(1)></style></math>`,
	`<math><mtext><table><mglyph><style><!--</style><img title="--&gt;&lt;img src=1 onerror=alert(1)&gt;">`,
	`<math><mtext><table><mglyph><style><math><img src=x onerror=alert(1)></style>`,
	`<math><annotation-xml encoding="text/html"><style><img src=x onerror=alert(1)></style></annotation-xml></math>`,
	`<form><math><mtext></form><form><mglyph><style></math><img src onerror=alert(1)>`,
	`<math><mi><malignmark><style><img src=x onerror=alert(1)></style></malignmark></mi></math>`,
	`<noscript><p title="</noscript><img src=x onerror=alert(1)>">`,
	`<noscript><style></noscript><img src=x onerror=alert(1)></style>`,
	`<title><p title="</title><img src=x onerror=alert(1)>">`,
	`<textarea><p title="</textarea><img src=x onerror=alert(1)>">`,
	`<xmp><p title="</xmp><img src=x onerror=alert(1)>">`,
	`<iframe><p title="</iframe><img src=x onerror=alert(1)>">`,
	`<noembed><p title="</noembed><img src=x onerror=alert(1)>">`,
	`<noframes><p title="</noframes><img src=x onerror=alert(1)>">`,
	`<plaintext></plaintext><img src=x onerror=alert(1)>`,
	`<template><p title="</template><img src=x onerror=alert(1)>">`,
	`<template><style></template><img src=x onerror=alert(1)></style>`,
	`<style><img src="</style><img src=x onerror=alert(1)>">`,
	`<style><!--</style><img src=x onerror=alert(1)>--></style>`,
	`<style></st@import x;yle><img src=x onerror=alert(1)></style>`,
	`<style></s@import x;tyle ><img src=x onerror=alert(1)></style>`,
	`<style></url(x)style><img src=x onerror=alert(1)></style>`,
	`<style></\73tyle><img src=x onerror=alert(1)></style>`,
	`<style></\s\t\y\l\65 ><img src=x onerror=alert(1)></style>`,
	"<style></st\x00yle><img src=x onerror=alert(1)></style>",
	`<style>&lt;/style>&lt;img src=x onerror=alert(1)></style>`,
	`<svg><style>&lt;/style>&lt;img src=x onerror=alert(1)></style></svg>`,
	`<svg><title>&lt;/title>&lt;img src=x onerror=alert(1)></title></svg>`,
	`<p title="</p><img src=x onerror=alert(1)>">`,
	"<p title='`\"><img src=x onerror=alert(1)>'>",
	"<img alt=\"``onerror=alert(1)\" src=x>",
	`<img src="x` + "`" + `<script>alert(1)</script>"` + "`" + ` >`,
	`<a href="https://a.example" title="&quot;onclick=&quot;alert(1)">bank.example</a>`,
	`<!--><img src=x onerror=alert(1)>-->`,
	`<!--->a--!><img src=x onerror=alert(1)>-->`,
	`<![CDATA[<img src=x onerror=alert(1)>]]>`,
	`<svg><![CDATA[><img src=x onerror=alert(1)>]]></svg>`,
	`<svg><![CDATA[</svg><img src=x onerror=alert(1)>]]>`,
	`<?x <img src=x onerror=alert(1)>?>`,
	`</p <img src=x onerror=alert(1)>>`,
	`<img<img src=x onerror=alert(1)>`,
	`<img src=x onerror=alert(1)//`,
	`<img/src=x/onerror=alert(1)>`,
	"<img\x0csrc=x\x0conerror=alert(1)>",
	`<script <b>alert(1)</script </b>>`,
	`<scr<script>ipt>alert(1)</scr</script>ipt>`,
	`<svg/onload=alert(1)>`,
	`<svg><animate onbegin=alert(1) attributeName=x>`,
	`<svg><a xlink:href="javascript:alert(1)"><text>a</text></a></svg>`,
	`<svg><use href="data:image/svg+xml;base64,x#x"/></svg>`,
	`<math href="javascript:alert(1)"><mi>a</mi></math>`,
	`<object data="javascript:alert(1)"><embed src="javascript:alert(1)">`,
	`<base href="javascript:/"><a href="alert(1)">a</a>`,
	`<meta http-equiv=refresh content="0;url=javascript:alert(1)">`,
	`<link rel=stylesheet href="https://a.example/x.css">`,
	`<form action="javascript:alert(1)"><input type=submit><button formaction="javascript:alert(1)">`,
	`<form id=a><p><form id=b></form><input>`,
	`<details open ontoggle=alert(1)>`,
	`<a href="https://a.example"><a href="https://b.example"><table><a href="https://c.example"><tr><td><a>`,
	`<table><style><p title="</style><img src=x onerror=alert(1)>">`,
	`<table><td><table><b><tr><td><i></b></table><p>a</i>`,
	`<b><i><u><p>a</b>b</i>c</u>d<p>e`,
	`<nobr><nobr><p><nobr><button><nobr>`,
	`<select><style></select><img src=x onerror=alert(1)></style>`,
	`<select><math><mtext><option><style></select><img src=x onerror=alert(1)></style>`,
	`<ruby><rt><rtc><rp><rt>a<p><rt>b`,
	`<h1><h2><h3>a</h1>b</h4>`,
	`<li><ul><li><dd><dt><dl><dd></li>`,
	`<frameset><frame src="javascript:alert(1)"></frameset><p>a`,
	"<pre>\n<pre>\n\n<!-- a -->\n<span>\n</span></pre>",
	"<pre><!-- a -->\n<!-- b -->\nc</pre><pre></b>\n</pre>",
	"&lt;img src=x onerror=alert(1)&gt; &amp;lt;b&amp;gt; &#60;p&#62;",
	"\r<pre>\r\n\r\n</pre><p title=\"\r\n&#13;&#10;\">&#13;\r",
	"<b\x00>a</b><p\u00a0title=x>\u0085</p>",
	`<image src=x onerror=alert(1)><isindex><keygen><listing>a</listing>`,
	`<style>/* url(data:image/*/ a{b:url(https://a.example/x)}</style>`,
	`<style>a{b:"url(data:image/";c:url(https://a.example/x)}</style>`,
	`<style>a{b:image-set(/*'data:image/*/"https://a.example/x" 1x /*'*/)}</style>`,
	`<p style='--x:"https://a.example/x";background:image\2dset(var(--x) 1x)'>`,
	"<p style='b:\"\\41&#13;&#10;url(data:image/\\)\";c:u\\rl(https://a.example/x)@import \"x;\";d:url(\"//a.example/x\"'>",
}

func TestMutations(t *testing.T) {
	for _, input := range mutations {
		safe(t, input, Sanitize(input, nil, false).HTML)
	}
}

func TestNesting(t *testing.T) {
	for _, tag := range []string{"b", "b-b", "div", "a", "font", "table", "table><tr><td", "svg", "math", "math><mi", "svg><desc", "template",
		"select", "blockquote", "ul><li", "span", "p><b", "form", "nobr", "button", "object"} {
		// Unclosed, closed and with text at every level.
		for _, input := range []string{
			strings.Repeat("<"+tag+">", 5_000),
			strings.Repeat("<"+tag+">", 5_000) + strings.Repeat("</"+tag+">", 5_000),
			strings.Repeat("a<"+tag+">", 5_000) + "end",
		} {
			got := Sanitize(input, nil, false).HTML
			if strings.HasSuffix(input, "end") && tag != "template" && !strings.HasPrefix(tag, "math>") && !strings.HasPrefix(tag, "svg>") && !strings.Contains(got, "end") {
				t.Errorf("%s: the text is gone", tag)
			}
			safe(t, input[:20], got)
			HTMLToText(input)
		}
	}
}

// Small messages that would become huge ones, or take forever.
func TestHostileSize(t *testing.T) {
	var fonts strings.Builder
	for i := range 450 {
		fonts.WriteString("<font id=" + strings.Repeat("x", i) + ">")
	}
	var attributes strings.Builder
	for range 100_000 {
		attributes.WriteString(" a=1")
	}
	repeat := func(s string) string { return strings.Repeat(s, 20_000) }
	for name, input := range map[string]string{
		"formatting":            fonts.String() + repeat("<p>a"),
		"formatting in svg":     "<svg><plaintext>" + fonts.String() + repeat("<p>a"),
		"formatting in tables":  fonts.String() + repeat("<table>a<td>b"),
		"attributes":            "<p" + attributes.String() + ">" + repeat("<p>a"),
		"attributes of body":    repeat("<body a=1>"),
		"unclosed addresses":    "<style>" + repeat("url(") + "</style>",
		"unclosed image sets":   "<style>" + repeat("image-set(") + "</style>",
		"unclosed strings":      "<style>" + repeat(`image-set("`) + "</style>",
		"unclosed imports":      "<style>" + repeat("@import") + "</style>",
		"end tags in style":     "<style>" + repeat("</styl") + "</style>",
		"misnested":             repeat("<b><i></b>"),
		"nested hidden links":   repeat(`<a href="https://a.example"><span style="font-size:0">bank.example`),
		"comments":              repeat("<!--"),
		"character references":  repeat("&#x"),
		"images":                repeat(`<img src="https://a.example/x.gif" width=1>`),
		"rows of hanging cells": "<table><tr>" + repeat("<td rowspan=99999>a") + repeat("<tr><td>a"),
		"rows of wide cells":    "<table><tr>" + repeat("<td>a") + repeat("<tr><td colspan=99999>a"),
		"plain blocks":          repeat(`<div class="lm-plain">` + "\n"),
		"quotes":                repeat(">") + "\n" + repeat("> a\n>> b\n"),
	} {
		got := Sanitize(input, nil, false)
		if len(got.HTML) > 5<<20+5*len(input) {
			t.Errorf("%s: %d bytes from %d", name, len(got.HTML), len(input))
		}
		HTMLToText(input)
		TextToHTML(input)
		StripLinkMarks(input)
		StripStyleBlocks(input)
	}
}

func TestSimplifiedMarkupKeepsTheMessage(t *testing.T) {
	var fonts strings.Builder
	for i := range 450 {
		fonts.WriteString("<font id=" + strings.Repeat("x", i) + ">")
	}
	input := `<p style="color:red">Hi <b>there</b> <a href="https://a.example">link</a><img src="cid:x"></p>
<style>p { color: red }</style><script>evil()</script><textarea><i>a</textarea><ul><li>one<li>two</ul>
<table><tr><td>cell</table>` + fonts.String() + strings.Repeat("<p>a", 20_000)
	s := Sanitize(input, map[string]string{"x": "data:image/png;base64,A"}, false)
	safe(t, "simplified", s.HTML)
	contains(t, s.HTML, `<p style="color:red">Hi <b>there</b> <a href="https://a.example" target="_blank" rel="noopener noreferrer">link</a>`+
		`<img src="data:image/png;base64,A"></p>`, "<style>p { color: red }</style>", "&lt;i&gt;a", "<li>two</li>", "<td>cell</td>")
	lacks(t, s.HTML, "evil", ordinary)
}

func TestFilterCSS(t *testing.T) {
	tests := []struct {
		input, want string
		remote      bool
	}{
		{"p { color: red }", "p { color: red }", false},
		{"a{background:url(https://x/y.png)}", "a{background:none}", true},
		{"a{background:URL( \"HTTP://x/y.png\" ) no-repeat}", "a{background:none no-repeat}", true},
		{"a{background:url(//x/y.png)no-repeat}", "a{background:none no-repeat}", true},
		{"a{background:url(y.png)}", "a{background:none}", false},
		{"a{background:url('data:image/png;base64,A')}", "a{background:url('data:image/png;base64,A')}", false},
		{"a{background:url(data:text/html,x)}", "a{background:none}", false},
		{"a{background:url(https://x/y.png", "a{background:none", true},
		// An address may be written with escapes.
		{`a{background:\75rl(https://x/y.png)}`, "a{background:none}", true},
		{`a{background:\000075 rl(https://x/y.png)}`, "a{background:none}", true},
		{`a{background:u\r\l(https://x/y.png)}`, "a{background:none}", true},
		{`a{background:url("\68 ttps://x/y.png")}`, "a{background:none}", true},
		{`a{background:url("\2f\2fx/y.png")}`, "a{background:none}", true},
		{`@\69mport "https://x/y.css";a{}`, "a{}", true},
		{`a::before{content:"\201C\a"}`, `a::before{content:"\201C\a"}`, false},
		{`.a\:b{color:red}`, `.a\:b{color:red}`, false},
		// Functions that take an address without url().
		{`a{background:image-set("https://x/y.png" 1x)}`, "a{background:none}", true},
		{`a{background:-webkit-image-set(url(https://x/y.png) 1x)}`, "a{background:-webkit-image-set(none 1x)}", true},
		{`a{background:image-set("data:image/png;base64,A" type("image/png"), url(data:image/png;base64,B) 2x)}`,
			`a{background:image-set("data:image/png;base64,A" type("image/png"), url(data:image/png;base64,B) 2x)}`, false},
		{`a{background:image-set("https://x/y.png`, "a{background:none", true},
		{`a{background:src("https://x/y.png")}`, "a{background:none}", true},
		{`a{background:image\2dset("https://x/y.png" 1x)}`, "a{background:none}", true},
		{`a{background:image\-set("https://x/y.png" 1x)}`, "a{background:none}", true},
		{`a{background:image-set(url("https://x/y.png") 1x, url( 'data:image/png;base64,A' ) 2x)}`, `a{background:image-set(none 1x, url( 'data:image/png;base64,A' ) 2x)}`, true},
		{`a{background:url("https://x/y.png" crossorigin(anonymous))}`, "a{background:none}", true},
		{`a{--x:"https://x/y.png";background:image-set(var(--x) 1x)}`, `a{--x:"https://x/y.png";background:none}`, true},
		{`@function --f(){result:"https://x/y.png"}a{background:image-set(--f() 1x)}`, `@function --f(){result:"https://x/y.png"}a{background:none}`, true},
		{`a{background:image-set("data:image/png;base64,A" type(")") 1x, "https://x/y.png" 2x)}`, "a{background:none}", true},
		// Comments, strings and escapes that seem to open a harmless address
		// do not hide the real one.
		{`/* url(data:image/*/ a{b:url(https://x/y)}`, `/* url(data:image/*/ a{b:none}`, true},
		{`a{b:"url(data:image/";c:url(https://x/y)}`, `a{b:"url(data:image/";c:none}`, true},
		{`a{b:'\'url(data:image/';c:url(https://x/y)}`, `a{b:'\'url(data:image/';c:none}`, true},
		{"a{b:\"\\41\nurl(data:image/\";c:url(https://x/y)}", "a{b:\"\\41\nurl(data:image/\";c:none}", true},
		{"a{b:\"\\\r\nurl(data:image/\";c:url(https://x/y)}", "a{b:\"\\\r\nurl(data:image/\";c:none}", true},
		{"a{b:\"\nc:url(https://x/y);d:\"}", "a{b:\"\nc:none;d:\"}", true},
		{`a{b:url(data:image/\);c:"d)url(https://x/y)}`, `a{b:url(data:image/\);c:"d)none}`, true},
		{`a{b:url(data:image/"');c:url(https://x/y)}`, `a{b:url(data:image/"');c:none}`, true},
		{`a{b:image-set(/*'data:image/*/"https://x/y" 1x /*'*/)}`, "a{b:none}", true},
		{`/*image-set('data:image/*/ a{b:image-set("https://x/y" 1x) /*')*/}`, `/*image-set('data:image/*/ a{b:none /*')*/}`, true},
		{`a{b:1url(data:image/*);c:url(https://x/y)/**/}`, `a{b:none(data:image/*);c:none/**/}`, true},
		{"a{b:\u00d7url(\"data:image/)\");c:url(https://x/y)}", "a{b:none(\"data:image/)\");c:none}", true},
		{"a{b:#\u00d7url(x)}", "a{b:none(x)}", false},
		// Text is only text, but the addresses in it go all the same.
		{`a{b:"url(https://x/y) @import"}/* URL('https://x/y') @import */c{}`, `a{b:"none @import"}/* none @import */c{}`, true},
		{`a{b:"url(https://x/y";c:'url(data:image/png;base64,A)'}/*url(x*/d{}/*url(y`, `a{b:"none";c:'url(data:image/png;base64,A)'}/*none*/d{}/*none`, true},
		{`a{b:"\url(x)\"@import ;";c:d}`, `a{b:"\none\"@import ;";c:d}`, false},
		{`a{b:image-set("data:image/svg+xml,url(x)" 1x)}`, `a{b:image-set("data:image/svg+xml,url(x)" 1x)}`, false},
		{"<!-- a{b:url(https://x/y)} -->", "<!-- a{b:none} -->", true},
		// The end of an @import is not in its address.
		{`@import url("https://x/css2?family=A:wght@400;700&display=swap");a{b:c}`, "a{b:c}", true},
		{`@import url(https://x/css2?family=A:wght@400;700&display=swap);a{b:c}`, "a{b:c}", true},
		// What is taken out does not join what was around it.
		{"@import url(https://x/y.css); p{color:red}", " p{color:red}", true},
		{"@import 'x'", "", true},
		{"a{b:url(https://x/y)c}", "a{b:none c}", true},
		{"a{b:c}@import x;d{}", "a{b:c}d{}", true},
		{"@im@import x;port 'https://x/y.css';", "@im port 'https://x/y.css';", true},
		{"ur@import x;l(https://x/y.png)", "ur l(https://x/y.png)", true},
		// Old ways to run scripts.
		{"a{scroll-Behavior:smooth}", "a{scroll-x-removedehavior:smooth}", false},
		{"a{width:expression(alert(1));behavior:url(x);-moz-binding:url(x)}", "a{width:x-removedxpression(alert(1));x-removedehavior:none;x-removedmoz-binding:none}", false},
		{"a{position:fixed;b:c}d{position: fixed}", "a{position:static;b:c}d{position: static}", false},
		// The height of the window is that of the message itself.
		{"a{min-height:100vh;height:calc(-33.5dvh + 1px);b:1VMAX 2v\\68}", "a{min-height:100vw;height:calc(-33.5vw + 1px);b:1vw 2vw}", false},
		{".h-100vh{a:10vw 5vmin url(data:image/1vh) '1vh' #1vh vh;--1vh:0}", ".h-100vh{a:10vw 5vmin url(data:image/1vh) '1vh' #1vh vh;--1vh:0}", false},
		{`a{b:1\3c/style\3evh}`, `a{b:1\3c/style\3evh}`, false},
	}
	for _, test := range tests {
		var c cleaner
		if got := c.filterCSS(test.input); got != test.want || c.result.Remote != test.remote {
			t.Errorf("%s\ngot  %s, %v\nwant %s, %v", test.input, got, c.result.Remote, test.want, test.remote)
		}
	}
	c := cleaner{allowRemote: true}
	const remote = `a{background:url(https://x/y.png)}b{background:image-set("https://x/y.png" 1x)}c{d:url(x)}`
	if got, want := c.filterCSS(remote), strings.Replace(remote, "url(x)", "none", 1); got != want || !c.result.Remote {
		t.Errorf("got %s", got)
	}
}

func TestStripStyleBlocks(t *testing.T) {
	for input, want := range map[string]string{
		"<p>a</p>": "<p>a</p>",
		"<p>a</p><style>p{}</style><b title='>'>b</b>": "<p>a</p><b title='>'>b</b>",
		"<STYLE type=x>p{}</Style >a<style>b":          "a",
		"<styled>a</styled><style></style>":            "<styled>a</styled>",
		"<p title='<style>'>a</p><!-- <style> -->":     "<p title='<style>'>a</p><!-- <style> -->",
		"a<style><p></style></style>b":                 "ab",
	} {
		if got := StripStyleBlocks(input); got != want {
			t.Errorf("%s: got %s, want %s", input, got, want)
		}
	}
}

func FuzzSanitize(f *testing.F) {
	for _, input := range mutations {
		f.Add(input, false)
	}
	f.Add(`<p style="background:url(https://x/y);color:red">a<img src="https://a.example/x.gif" width=1 height=1><img src="cid:x"></p>`, true)
	f.Add(`<a href="https://a.example">www.bank.example</a><style>@import "x";a{b:url(x)}</style>`, true)
	f.Add(`<a href="#top">up</a><a href="www.a.example">a</a><p style="height:100vh">`, false)
	f.Fuzz(func(t *testing.T, input string, allowRemote bool) {
		s := Sanitize(input, map[string]string{"x": "data:image/png;base64,A"}, allowRemote)
		if !allowRemote {
			safe(t, input, s.HTML)
		} else if again := Sanitize(s.HTML, nil, true).HTML; again != s.HTML {
			t.Fatalf("%q\nonce  %q\ntwice %q", input, s.HTML, again)
		}
	})
}

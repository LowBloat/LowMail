package sanitize

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPlainTextRoundTripKeepsLines(t *testing.T) {
	text := HTMLToText("<p>Oi</p>" + TextToHTML("linha 1\nlinha 2\r\n\n> citado\n>> mais") + "<p>fim</p>")
	const want = "Oi\n\nlinha 1\nlinha 2\n\n\n> citado\n>\n> > mais\n\nfim"
	if text != want {
		t.Errorf("got  %q\nwant %q", text, want)
	}
}

func TestTextToHTML(t *testing.T) {
	const start, end = `<div class="lm-plain" style="white-space: pre-wrap">`, "\n</div>"
	for input, want := range map[string]string{
		"":              "",
		"a\r\nb":        "a\nb",
		`<a> & "b" 'c'`: "&lt;a&gt; &amp; &quot;b&quot; &#39;c&#39;",
		"a\xffb":        "a\ufffdb",
		"a > b":         "a &gt; b",
		"Hello <you>\n> quoted https://example.com\n>> deeper\nback": "Hello &lt;you&gt;\n" + `<blockquote type="cite">quoted <a href="https://example.com" ` +
			`target="_blank" rel="noopener noreferrer">https://example.com</a>` + "\n" + `<blockquote type="cite">deeper` + "\n</blockquote></blockquote>back",
		"> > a\n  >b": `<blockquote type="cite"><blockquote type="cite">a` + "\n</blockquote>b",
		"see https://a.example/?b=1&c=\"2\", or me@a.example.": `see <a href="https://a.example/?b=1&amp;c=" target="_blank" rel="noopener noreferrer">` +
			`https://a.example/?b=1&amp;c=</a>&quot;2&quot;, or <a href="mailto:me@a.example">me@a.example</a>.`,
		"javascript://a.example/%0aalert(1)": `<a href="javascript://a.example/%0aalert(1)" target="_blank" rel="noopener noreferrer">javascript://a.example/%0aalert(1)</a>`,
	} {
		want = start + want + end
		if strings.HasPrefix(input, "> > a") {
			want = strings.TrimSuffix(want, "</div>") + "</blockquote></div>"
		}
		if got := TextToHTML(input); got != want {
			t.Errorf("%q\ngot  %s\nwant %s", input, got, want)
		}
	}
}

func TestHTMLToText(t *testing.T) {
	const word = "abcdefghijklmnopqrstuvwxyz"
	tests := []struct{ input, want string }{
		{"", ""},
		{" \n<p> </p>", ""},
		{"a  b\n\tc&nbsp; d&amp;", "a b c\u00a0 d&"},
		{"a<br>b<br><br>c", "a\nb\n\nc"},
		{"<p>a</p><p>b</p>c<div>d</div><div>e<div>f</div></div>g", "a\n\nb\n\nc\nd\ne\nf\ng"},
		{"<title>x</title><style>y</style><script>z</script><p>a<!-- b --></p>", "a"},
		{"<noscript>a</noscript><template>b</template><textarea>c<b></textarea>", "ac<b>"},
		{"<h1>a</h1><h3>b<br>c</h3>d", "# a\n\n### b\n### c\n\nd"},
		{"<b>a</b> <strong>b</strong> <em>c</em> <i>d</i> <code>e</code> <u>f</u>", "**a** **b** *c* d `e` f"},
		{"<s>ab c</s> <del>d</del>", "a\u0336b\u0336 \u0336c\u0336 d\u0336"},
		{"x<sup>2</sup> y<sup>10</sup> z<sup>th</sup>", "x² y¹⁰ z^{th}"},
		{"a&shy;b\u200bc<wbr>d\u200ce", "a\u00adbcd\u200ce"},

		// Links and images.
		{`<a href="https://a.example/?b&amp;c">a</a> and <a href="mailto:b@c.example"> b </a><a name=x>c</a><a href=x> </a>`,
			"[a][1] and [ b ][2]c\n\n[1]: https://a.example/?b&c\n[2]: mailto:b@c.example"},
		{`<img src=x alt="a photo"><img src=x><img alt=y><a href="https://a.example"><img src=x></a><svg><title>b</title><path/></svg>`, "[a photo][b]"},
		{`<a href="https://a.example/` + strings.Repeat(word, 3) + `">a</a>`,
			"[a][1]\n\n[1]: https://a.example/" + strings.Repeat(word, 2) + word[:3] + "\n" + word[3:]},

		// Lists.
		{"<ul><li>a<li>b<ul><li>c</ul></ul>", "* a\n* b\n  * c"},
		{"<ol><li>a<li>b<br>c</ol>", "1. a\n2. b\n   c"},
		{"<ol start=9> <li>a</li> <li>b</li> text</ol>", "9.  a\n10. b"},
		{"<ol start=-1><li>a<li>b<li>c</ol><ol start=x><li>d</ol>", "-1. a\n0.  b\n1.  c\n1. d"},
		{"<dl><dt>a</dt><dd>b<br>c</dd></dl>", "*a*\n  b\n  c"},

		// Quotes and preformatted text.
		{"a<blockquote>b<br>c<blockquote>d</blockquote></blockquote>e", "a\n\n> b\n> c\n>\n> > d\n\ne"},
		{"<pre>\n a  b\n\n\tc\n</pre>d", "a  b\n\n        c\n\nd"},
		{"x<pre>a\tb</pre>", "x\n\na       b"},
		{"<pre>" + strings.Repeat("ab ", 30) + "</pre>", strings.Repeat("ab ", 25) + "ab\n" + strings.TrimSpace(strings.Repeat("ab ", 4))},

		// Lines are 78 columns wide.
		{"<p>" + strings.Repeat("abcdefghi ", 9), strings.TrimSpace(strings.Repeat("abcdefghi ", 7)) + "\nabcdefghi abcdefghi"},
		{strings.Repeat(word, 4), strings.Repeat(word, 3) + "\n" + word},
		{"a " + strings.Repeat(word, 4), "a\n" + strings.Repeat(word, 3) + "\n" + word},
		{strings.Repeat("日本", 20), strings.Repeat("日本", 19) + "日\n本"},
		{strings.Repeat("👍🏽👨\u200d👩\u200d👧 ", 16), strings.TrimSpace(strings.Repeat("👍🏽👨\u200d👩\u200d👧 ", 14)) + "\n" + "👍🏽👨\u200d👩\u200d👧 👍🏽👨\u200d👩\u200d👧"},

		// Tables.
		{"<table><tr><td>a</td><td>b</td></tr><tr><td>cc</td><td></td></tr></table>x", "──┬─\na │b\n──┼─\ncc│\n──┴─\nx"},
		{"<table><tr><td></td></tr></table>x<table></table>", "x"},
		{"<table><tr><td colspan=2>abc<tr><td>d<td>e</table>", "───\nabc\n─┬─\nd│e\n─┴─"},
		{"<table><tr><td rowspan=2>a<br>b<br>c<td>d<tr><td>e</table>", "─────┬─\na    │d\nb    ├─\nc    │e\n─────┴─"},
		{"<table><tr><td rowspan=9>a<td>b</table>c", "─┬─\na│b\n─┴─\nc"},
		{"<table><tr><td>a<td rowspan=0>b</table>c", "─┬─\na│b\n─┴─\nc"},
		{"<table><tr><td>a<td><table><tr><td>b<td>c<tr><td>d<td>e</table></table>", "─┬─┬───\na│b│c\n │─┼───\n │d│e\n─┴─┴───"},
		{"<table><tr><td>" + strings.Repeat("a ", 60) + "<td>" + strings.Repeat("b ", 30) + "</table>",
			strings.Repeat("─", 52) + "┬" + strings.Repeat("─", 25) + "\n" +
				strings.Repeat("a ", 26) + "│" + strings.Repeat("b ", 12) + "b\n" + strings.Repeat("a ", 26) + "│" + strings.Repeat("b ", 12) + "b\n" +
				strings.Repeat("a ", 8) + strings.Repeat(" ", 36) + "│" + strings.TrimSpace(strings.Repeat("b ", 4)) + "\n" + strings.Repeat("─", 52) + "┴" + strings.Repeat("─", 25)},
	}
	for _, test := range tests {
		if got := HTMLToText(test.input); got != test.want {
			t.Errorf("%q\ngot\n%s\nwant\n%s", test.input, got, test.want)
		}
	}
}

func TestTablesTooWideAreStacked(t *testing.T) {
	got := HTMLToText("<table><tr>" + strings.Repeat("<td>word", 30) + "<tr><td>x<td>y</table>")
	line := strings.Repeat("─", 78)
	want := line + "\nword" + strings.Repeat("\n"+strings.Repeat("/", 78)+"\nword", 29) + "\n" + line + "\nx\n" + strings.Repeat("/", 78) + "\ny\n" + line
	if got != want {
		t.Errorf("got\n%s", got)
	}
}

// Indentation stops before nothing is left of the line.
func TestDeepQuotesStayReadable(t *testing.T) {
	quotes := strings.Repeat("<blockquote>", 60)
	for input, words := range map[string]int{
		quotes + strings.Repeat("word ", 30):                                 30,
		quotes + "<table><tr>" + strings.Repeat("<td>word", 30) + "</table>": 30,
		strings.Repeat("<ul><li>", 60) + "<ol><li>word":                      1,
	} {
		got := HTMLToText(input)
		if strings.Count(strings.Join(strings.FieldsFunc(got, func(r rune) bool { return strings.ContainsRune("> \n", r) }), ""), "word") != words {
			t.Errorf("got\n%s", got)
		}
		for line := range strings.Lines(got) {
			if textColumns(strings.TrimSuffix(line, "\n")) > lineColumns {
				t.Errorf("too long: %s", line)
			}
		}
	}
}

func TestTextColumns(t *testing.T) {
	for text, want := range map[string]int{
		"":                     0,
		"abc":                  3,
		"ção":                  3,
		"日本":                   4,
		"ｱ":                    1,
		"Ａ":                    2,
		"e\u0301":              1,
		"a\u00ad\u200b\u200d":  1,
		"❤":                    1,
		"❤\ufe0f":              2,
		"1\ufe0f\u20e3":        2,
		"👍":                    2,
		"👍🏽":                   2,
		"☝🏽":                   2,
		"👨\u200d👩\u200d👧":      2,
		"❤\ufe0f\u200d🔥":       2,
		"👁\ufe0f\u200d🗨\ufe0f": 2,
		"👍\u200da":             3,
		"🇧🇷":                   2,
		"السلام":               5,
		"각":                    2,
		"\u1100\u1161":         2,
	} {
		if got := textColumns(text); got != want {
			t.Errorf("%q: got %d, want %d", text, got, want)
		}
	}
}

func FuzzHTMLToText(f *testing.F) {
	for _, input := range mutations {
		f.Add(input)
	}
	f.Add(`<table><tr><td rowspan=3>a<td colspan=2>b<tr><td>c<tr><td><table><tr><td>d</table><td rowspan=2>e<tr></table>`)
	f.Add(`<ol start=99><li><pre> a	b</pre><li><blockquote>c<dl><dt>d<dd>e</dl></blockquote></ol>`)
	f.Add(`<div class="lm-plain">` + "a\nb</div>\n<s>c</s><a href=x>d</a>")
	f.Fuzz(func(t *testing.T, input string) {
		text := HTMLToText(input)
		if !utf8.ValidString(text) || text != strings.TrimSpace(text) {
			t.Fatalf("%q -> %q", input, text)
		}
		// Back into HTML and to text again nothing is lost.
		safe(t, input, Sanitize(TextToHTML(text), nil, false).HTML)
	})
}

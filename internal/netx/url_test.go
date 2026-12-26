package netx

import (
	"net/url"
	"strings"
	"testing"
)

func TestParseURL(t *testing.T) {
	for text, want := range map[string]string{
		"https://news.example/u/1":               "https://news.example/u/1",
		"https://News.Example":                   "https://news.example/",
		"HTTPS://x.example:443/a?b=1&c=2#frag":   "https://x.example/a?b=1&c=2#frag",
		"http://x.example:80":                    "http://x.example/",
		"http://x.example:8080/":                 "http://x.example:8080/",
		"https://x.example:/":                    "https://x.example/",
		"  https://x.example/trim\r\n ":          "https://x.example/trim",
		"https://x.example/a\r\n\tb":             "https://x.example/ab",
		"https://x.example/a b?c d":              "https://x.example/a%20b?c%20d",
		"https://x.example/ção/á?q=é&z='a'\"<b>": "https://x.example/%C3%A7%C3%A3o/%C3%A1?q=%C3%A9&z=%27a%27%22%3Cb%3E",
		"https://x.example/a%2Fb%2fc":            "https://x.example/a%2Fb%2fc",
		"https://x.example/a%2Fb|c^d[e]%2B":      "https://x.example/a%2Fb%7Cc%5Ed[e]%2B",
		"https://x.example/#a%2Fb{|}\\#c":        "https://x.example/#a%2Fb%7B%7C%7D%5C%23c",
		"https://x.example/100%/u?e=50%&x=%zz":   "https://x.example/100%25/u?e=50%&x=%zz",
		"https://x.example/~a!$&'()*+,;=:@-._":   "https://x.example/~a!$&'()*+,;=:@-._",
		"https://x.example?a=1":                  "https://x.example/?a=1",
		"https://x.example/?":                    "https://x.example/?",
		"https://x.example/a?x=y?z&w=/&v=\\":     "https://x.example/a?x=y?z&w=/&v=\\",
		"https://x.example#top":                  "https://x.example/#top",
		"https:x.example/u":                      "https://x.example/u",
		"https:///x.example/u":                   "https://x.example/u",
		`https:\\x.example\u\v`:                  "https://x.example/u/v",
		"https://x.example/a/./b/../c/%2e%2E/d":  "https://x.example/a/d",
		"https://x.example/a/..":                 "https://x.example/",
		"https://x.example/a/.":                  "https://x.example/a/",
		"https://x.example/..//a":                "https://x.example//a",
		"https://x.example./":                    "https://x.example./",
		"https://bücher.example/ü":               "https://xn--bcher-kva.example/%C3%BC",
		"https://faß.example/":                   "https://xn--fa-hia.example/",
		"https://日本語。jp/":                        "https://xn--wgv71a119e.jp/",
		"https://ex%61mple.com/":                 "https://example.com/",
		"https://a_b.example/":                   "https://a_b.example/",
		"https://1e100.net/":                     "https://1e100.net/",
		"https://2130706433/":                    "https://127.0.0.1/",
		"https://0x7f.1/":                        "https://127.0.0.1/",
		"https://0177.0.0.01/":                   "https://127.0.0.1/",
		"https://1.2.3.4./":                      "https://1.2.3.4/",
		"https://[0:0::1]:8443/u":                "https://[::1]:8443/u",
		"https://user:pw@x.example/u":            "https://user:pw@x.example/u",
		"https://a@b@x.example/u":                "https://a%40b@x.example/u",
		"https://:@x.example/u":                  "https://x.example/u",
		"ftp://files.example/x":                  "ftp://files.example/x",
		"JavaScript:alert(1)":                    "javascript:alert(1)",
	} {
		u, err := ParseURL(text)
		if err != nil {
			t.Errorf("%q: %v", text, err)
		} else if u.String() != want {
			t.Errorf("%q\n got %q\nwant %q", text, u, want)
		}
	}
	for _, text := range []string{
		"", "not a url", "x.example/u", "//x.example/u", ":x", "1http://x", "https://", "https:///", "https://?q", "https://:80/",
		"https://x y.example/", "https://a<b.example/", "https://ex%zzample.com/", "https://x%2fy.example/", "https://x%00.example/",
		"https://x.example:99999/", "https://x.example:abc/", "https://x.example:-1/", "https://1.2.3.4.5/", "https://256.1.1.1/",
		"https://1.2.3.256/", "https://x.example.1/", "https://x.0x/", "https://09.1.1.1/", "https://4294967296/",
		"https://[::1]x/", "https://[::1/", "https://[1.2.3.4]/", "https://[fe80::1%25eth0]/", "https://xn--a.example/",
		"https://" + strings.Repeat("9", 400) + "/",
	} {
		if u, err := ParseURL(text); err == nil {
			t.Errorf("%q: accepted as %q", text, u)
		}
	}
	u, _ := ParseURL("https://x.example/a%20b/%C3%A7#%20")
	if u.Path != "/a b/ç" || u.Fragment != " " {
		t.Errorf("decoded %q %q", u.Path, u.Fragment)
	}
}

func TestJoinURL(t *testing.T) {
	base, err := ParseURL("https://a.example:8443/x%2Fy/z?q=1#f")
	if err != nil {
		t.Fatal(err)
	}
	const site = "https://a.example:8443"
	for ref, want := range map[string]string{
		"":                      site + "/x%2Fy/z?q=1",
		"#g h":                  site + "/x%2Fy/z?q=1#g%20h",
		"?r=2":                  site + "/x%2Fy/z?r=2",
		"n/m?a:b":               site + "/x%2Fy/n/m?a:b",
		"../n":                  site + "/n",
		"..":                    site + "/",
		" /n%2Fm|50%\n":         site + "/n%2Fm%7C50%25",
		`\n\m`:                  site + "/n/m",
		"//B.example/n":         "https://b.example/n",
		`\\b.example`:           "https://b.example/",
		"http://b.example":      "http://b.example/",
		"HTTPS://b.example:443": "https://b.example/",
		"https:n":               site + "/x%2Fy/n",
		"https:/n":              site + "/n",
		"http:b.example/n":      "http://b.example/n",
		"mailto:a@b.example":    "mailto:a@b.example",
	} {
		if u, err := JoinURL(base, ref); err != nil || u.String() != want {
			t.Errorf("%q: got %v, want %s, %v", ref, u, want, err)
		}
	}
	for _, ref := range []string{"//", "https://", "http:", "//b.example:x/"} {
		if u, err := JoinURL(base, ref); err == nil {
			t.Errorf("%q: accepted as %s", ref, u)
		}
	}
	// One that net/url made, without a path.
	if u, err := JoinURL(&url.URL{Scheme: "http", Host: "a.example"}, "n"); err != nil || u.String() != "http://a.example/n" {
		t.Error(u, err)
	}
}

func TestLowerASCII(t *testing.T) {
	// The Kelvin sign is no k.
	if got := LowerASCII("AZaz09[@`{É\u212A\xff"); got != "azaz09[@`{É\u212A\xff" {
		t.Errorf("%q", got)
	}
}

func TestPercentDecode(t *testing.T) {
	for text, want := range map[string]string{
		"a%20b%2Bc+d": "a b+c+d", "100%": "100%", "%4": "%4", "%zz%41": "%zzA", "%%41": "%A", "%C3%a9": "é", "%FFx": "\uFFFDx", "%\x14\x11": "%\x14\x11", "": "",
	} {
		if got := PercentDecode(text); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func FuzzParseURL(f *testing.F) {
	f.Add("https://x.example/a%zz?b#c")
	f.Add("https://0x7f.1")
	f.Add("http:\\\\a@b@[::1]:80")
	f.Fuzz(func(t *testing.T, text string) {
		u, err := ParseURL(text)
		if err != nil || u.Scheme != "https" {
			return
		}
		// What is sent is what was checked.
		again, err := ParseURL(u.String())
		if err != nil || again.String() != u.String() || again.Hostname() != u.Hostname() {
			t.Errorf("%q -> %q -> %v, %v", text, u, again, err)
		}
	})
}

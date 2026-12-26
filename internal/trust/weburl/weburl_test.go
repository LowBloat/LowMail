package weburl

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	for raw, want := range map[string]URL{
		"https://bank.example/login":         {"https", "bank.example"},
		"  HTTPS://Bank.Example:443/x ":      {"https", "bank.example"},
		"ht\ttps://bank\n.example":           {"https", "bank.example"},
		`https:\\bank.example\x`:             {"https", "bank.example"},
		"https:bank.example":                 {"https", "bank.example"},
		"http:////bank.example":              {"http", "bank.example"},
		"http://ana:x@bank.example/":         {"http", "bank.example"},
		"http://a@b@bank.example?q=@evil":    {"http", "bank.example"},
		`http://bank.example\@evil.example`:  {"http", "bank.example"},
		"http://bank.example#@evil.example":  {"http", "bank.example"},
		"http://ba%6Ek.example":              {"http", "bank.example"},
		"http://\uff42ank\u3002example":      {"http", "bank.example"},
		"http://b\u00adank.example":          {"http", "bank.example"},
		"http://b\u00fccher.example":         {"http", "xn--bcher-kva.example"},
		"http://stra\u00dfe.example":         {"http", "xn--strae-oqa.example"},
		"http://under_score.example.":        {"http", "under_score.example."},
		"http://127.0.0.1:8080/":             {"http", "127.0.0.1"},
		"http://0x7f.1":                      {"http", "127.0.0.1"},
		"http://2130706433":                  {"http", "127.0.0.1"},
		"http://0177.0.0.01/":                {"http", "127.0.0.1"},
		"http://[::1]:80/":                   {"http", "[::1]"},
		"http://[1:0:0:2:0:0:0:3]":           {"http", "[1:0:0:2::3]"},
		"http://[::ffff:127.0.0.1]":          {"http", "[::ffff:7f00:1]"},
		"http://[0:0:0:0:0:0:0:0]":           {"http", "[::]"},
		"http://[1:2:3:4:5:6:0:0]":           {"http", "[1:2:3:4:5:6::]"},
		"mailto:ana@example.com":             {"mailto", ""},
		"tel:+55 11":                         {"tel", ""},
		"data:image/png;base64,AA":           {"data", ""},
		"cid:logo@x":                         {"cid", ""},
		"im:":                                {"im", ""},
		"xmpp://user@host/x":                 {"xmpp", ""},
		"JavaScript:alert(1)":                {"javascript", ""},
		"java\nscript://%0aalert(1)":         {"javascript", ""},
		"x-y.z+1:rest":                       {"x-y.z+1", ""},
		"http://a.example:65535":             {"http", "a.example"},
		"http://a.example:":                  {"http", "a.example"},
		"http://xn--bcher-kva.example/%zz%%": {"http", "xn--bcher-kva.example"},
	} {
		if got, err := Parse(raw); err != nil || got != want {
			t.Errorf("%q: got %+v, %v, want %+v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "/x", "//bank.example", "bank.example/x", "#top", "?x", ":x", "1http://x", "ht tp://x", "\u00e9:x"} {
		if _, err := Parse(raw); !errors.Is(err, ErrRelative) {
			t.Errorf("%q: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"http://", "http:///", "http://:80", "http://@", "http://@/x", "http://a@/", "http://a b.example", "http://a%00.example", "http://a%2fb",
		"http://a.example:65536", "http://a.example:8a", "http://a.example:99999999999999999999", "http://1.2.3.256", "http://1.2.3.4.5",
		"http://4294967296", "http://a.1", "http://0x100.1.1.1", "http://[::1", "http://[::1]x", "http://[fe80::1%25eth0]", "http://[1.2.3.4]",
		"http://\u200d.example", "http://xn--a\u00e9.example", "http://xn--", "http://\u00ad", "http://a\xffb", "http://" + strings.Repeat("\u00e9", 5000),
		"mailto://a b", "x://:80", "x://a@", "x://a:b",
	} {
		if got, err := Parse(raw); err == nil || errors.Is(err, ErrRelative) {
			t.Errorf("%q: %+v, %v", raw, got, err)
		}
	}
}

func TestDomains(t *testing.T) {
	for domain, want := range map[string][2]string{
		"Example.COM":              {"example.com", "example.com"},
		"p\u0430ypal.com":          {"xn--pypal-4ve.com", "p\u0430ypal.com"},
		"xn--pypal-4ve.com":        {"xn--pypal-4ve.com", "p\u0430ypal.com"},
		"r3---sn-x.example":        {"r3---sn-x.example", "r3---sn-x.example"},
		"10.0.0.1":                 {"", ""},
		"[::1]":                    {"", ""},
		"":                         {"", ""},
		"a b":                      {"", ""},
		"\u05d0a.example":          {"", ""},
		"\u05d0\u05d1\u05d2.co.il": {"xn--4dbcd.co.il", "\u05d0\u05d1\u05d2.co.il"},
	} {
		if got := DomainToASCII(domain); got != want[0] {
			t.Errorf("%q: ASCII %q, want %q", domain, got, want[0])
		}
		if got := DomainToUnicode(domain); got != want[1] {
			t.Errorf("%q: Unicode %q, want %q", domain, got, want[1])
		}
	}
}

// A megabyte of host name is refused before the quadratic punycode step.
func TestLongHostsAreCheap(t *testing.T) {
	start := time.Now()
	for _, host := range []string{"xn--" + strings.Repeat("a", 1<<20), strings.Repeat("\u00e9", 1<<20), strings.Repeat("0", 1<<20), strings.Repeat("1.", 1<<20)} {
		_, _ = Parse("http://" + host)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

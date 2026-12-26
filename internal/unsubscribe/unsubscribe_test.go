package unsubscribe

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/model"
)

func oneClick(url string) Plan { return Plan{Method: model.UnsubscribeOneClick, URL: url} }
func browser(url string) Plan  { return Plan{Method: model.UnsubscribeBrowser, URL: url} }
func mail(to, subject, body string) Plan {
	return Plan{Method: model.UnsubscribeMail, To: to, Subject: subject, Body: body}
}

func TestURIs(t *testing.T) {
	for header, want := range map[string][]string{
		"<mailto:leave@x.example?subject=bye>,\r\n <https://x.example/u?a=1&b=2>": {"mailto:leave@x.example?subject=bye", "https://x.example/u?a=1&b=2"},
		"<https://x.example/very/\r\n long>":                                      {"https://x.example/very/long"},
		"https://no-brackets.example":                                             nil,
		"<>, <unterminated":                                                       nil,
	} {
		if got := uris(header); !slices.Equal(got, want) {
			t.Errorf("%q: %q", header, got)
		}
	}
}

func TestPlans(t *testing.T) {
	both := "<mailto:leave@news.example>, <https://news.example/u/1>"
	leave := mail("leave@news.example", "unsubscribe", "")
	for _, c := range []struct {
		header   string
		oneClick bool
		want     []Plan
	}{
		// Every way, best first, to fall back on when one fails.
		{both, true, []Plan{oneClick("https://news.example/u/1"), leave, browser("https://news.example/u/1")}},
		{both, false, []Plan{leave, browser("https://news.example/u/1")}},
		{"<https://news.example/u/1>", false, []Plan{browser("https://news.example/u/1")}},
		{"<https://news.example/u/1>", true, []Plan{oneClick("https://news.example/u/1"), browser("https://news.example/u/1")}},
		// One-click needs https; a plain http page is only opened.
		{"<http://news.example/u/1>", true, []Plan{browser("http://news.example/u/1")}},
		{"<http://a.example/u>, <https://b.example/u>", false, []Plan{browser("https://b.example/u")}},
		{"<HTTPS://News.Example?u=é>", true, []Plan{oneClick("https://news.example/?u=%C3%A9"), browser("https://news.example/?u=%C3%A9")}},
		{"<https://news.example/u%2F1|a>", false, []Plan{browser("https://news.example/u%2F1%7Ca")}},
		{"<https://>, <https://b.example/u>", true, []Plan{oneClick("https://b.example/u"), browser("https://b.example/u")}},
		{"<mailto:nobody>, <mailto:a@b.example>", false, []Plan{mail("a@b.example", "unsubscribe", "")}},
		{"<ftp://x.example/u>, <javascript:alert(1)>", true, nil},
		{"", true, nil},
	} {
		if got := Plans(c.header, c.oneClick); !slices.Equal(got, c.want) {
			t.Errorf("%q, %v:\n got %+v\nwant %+v", c.header, c.oneClick, got, c.want)
		}
	}
	if !IsOneClick(" list-unsubscribe=one-click ") || IsOneClick("List-Unsubscribe=Maybe") || IsOneClick("") || IsOneClick("List-Unsubscribe=One-Clic\u212A") {
		t.Error("IsOneClick")
	}
	if got := browser("https://[::1]:8443/u").Target(); got != "[::1]" {
		t.Error(got)
	}
}

func TestParseMailto(t *testing.T) {
	for uri, want := range map[string]Plan{
		"mailto:list%2Bleave@x.example?subject=Remove%20me&body=Please%0D%0Aremove+me&cc=other@x.example": mail("list+leave@x.example", "Remove me", "Please\r\nremove+me"),
		"MAILTO:?to=a@x.example,b@x.example&subject=%0D%0ABcc:%20evil@x.example":                          mail("a@x.example", "Bcc: evil@x.example", ""),
		"mailto:a@x.example?subject=100%&body=%zz%4":                                                      mail("a@x.example", "100%", "%zz%4"),
		"mailto:a@x.example?subject=%\x14\x11":                                                            mail("a@x.example", "%\x14\x11", ""),
		"mailto:a@x.example?subject=%FF":                                                                  mail("a@x.example", "\uFFFD", ""),
		"mailto:a@x.example?&&":                                                                           mail("a@x.example", "unsubscribe", ""),
		"mailto:a@x.example?Subject=one&subject=two":                                                      mail("a@x.example", "two", ""),
	} {
		if got, ok := parseMailto(uri); !ok || got != want {
			t.Errorf("%q: %+v", uri, got)
		}
	}
	for _, uri := range []string{"mailto:not-an-address", "https://x.example", "mailto:", "mail"} {
		if got, ok := parseMailto(uri); ok {
			t.Errorf("%q: %+v", uri, got)
		}
	}
	for _, letter := range []string{"a", "é"} {
		got, _ := parseMailto("mailto:a@x.example?body=" + strings.Repeat(letter, 10_000))
		if got.Body != strings.Repeat(letter, maxMailBody) {
			t.Errorf("body of %d bytes", len(got.Body))
		}
	}
}

func TestListKeys(t *testing.T) {
	from := []model.Address{model.NewAddress("", "News@Shop.Example")}
	for _, c := range []struct {
		listID string
		from   []model.Address
		want   string
	}{
		{"Rust Brasil <Rust-BR.lists.example>", from, "list:rust-br.lists.example"},
		{"plain.id.example", from, "list:plain.id.example"},
		// Only ASCII letters change, as in the databases there already are.
		{"\u00a0LISTÉ\u212A.Example", from, "list:listÉ\u212A.example"},
		{"", []model.Address{{Email: "É@Shop.Example"}}, "from:É@shop.example"},
		// Without a List-Id, the sender's address: two lists on one shared
		// domain stay apart.
		{"", from, "from:news@shop.example"},
		{"<>", from, "from:news@shop.example"},
		{"  ", nil, ""},
		{"", []model.Address{{Email: "@shop.example"}}, ""},
		{"", []model.Address{{Email: "news@"}}, ""},
		{"", []model.Address{{Email: "news"}}, ""},
	} {
		if got, ok := listKey(c.listID, c.from); ok != (c.want != "") || ok && got != c.want {
			t.Errorf("%q: %q %v, want %q", c.listID, got, ok, c.want)
		}
	}
}

func TestInfo(t *testing.T) {
	from := []model.Address{model.NewAddress("", "News@Shop.Example")}
	for _, c := range []struct {
		header   string
		oneClick bool
		from     []model.Address
		want     string
	}{
		{"<https://shop.example/u>", false, from,
			`{"method":"browser","target":"shop.example","url":"https://shop.example/u","subject":null,"body":null,"alternatives":[],"list":"from:news@shop.example","unsubscribedAt":null}`},
		// The e-mail's subject and body go to the interface, to be shown.
		{"<mailto:leave@shop.example?subject=Stop&body=Remove%20me>", false, nil,
			`{"method":"mail","target":"leave@shop.example","url":null,"subject":"Stop","body":"Remove me","alternatives":[],"list":"target:leave@shop.example","unsubscribedAt":null}`},
		// One-click keeps the e-mail and the page as fallbacks.
		{"<mailto:leave@shop.example?subject=Stop>, <https://shop.example/u>", true, from,
			`{"method":"oneClick","target":"shop.example","url":null,"subject":null,"body":null,"alternatives":[` +
				`{"method":"mail","target":"leave@shop.example","url":null,"subject":"Stop","body":""},` +
				`{"method":"browser","target":"shop.example","url":"https://shop.example/u","subject":null,"body":null}],` +
				`"list":"from:news@shop.example","unsubscribedAt":null}`},
	} {
		got, err := json.Marshal(Info(c.header, c.oneClick, "", c.from))
		if err != nil || string(got) != c.want {
			t.Errorf("%q: %v\n got %s\nwant %s", c.header, err, got, c.want)
		}
	}
	if Info("", true, "x", from) != nil {
		t.Error("nothing offered")
	}
}

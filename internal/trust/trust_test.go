package trust

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/model"
)

func context(known ...string) Context {
	return Context{AccountDomains: []string{"example.com", "imap.example.com"}, KnownDomains: known}
}

func from(name, email string) *model.Address {
	a := model.NewAddress(name, email)
	return &a
}

func warnings(name, email string, listDomains ...string) []model.TrustWarning {
	w, _ := senderSignals(from(name, email), nil, listDomains, nil)
	return w
}

func TestSpoofingCapsAPass(t *testing.T) {
	// The lookalike domain authenticates as itself: not "verified".
	got := Assess(Sender{
		From:        from("Bank", "alerts@bnak.example"),
		AuthResults: []string{"mx.example.com; spf=pass smtp.mailfrom=bnak.example; dkim=pass header.d=bnak.example; dmarc=pass"},
	}, context("bank.example"))
	if got.Auth.Verdict != model.VerdictPartial {
		t.Errorf("verdict %s", got.Auth.Verdict)
	}
	want := []model.TrustWarning{{Kind: model.WarnLookalike, Domain: "bnak.example", Imitates: "bank.example"}}
	if !reflect.DeepEqual(got.Warnings, want) {
		t.Errorf("warnings %+v", got.Warnings)
	}
	// Without a warning the pass stands.
	got = Assess(Sender{
		From:        from("Bank", "alerts@bank.example"),
		AuthResults: []string{"mx.example.com; spf=pass smtp.mailfrom=bank.example; dmarc=none"},
	}, context("bank.example"))
	if got.Auth.Verdict != model.VerdictPass || len(got.Warnings) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestAssessOrdersWarnings(t *testing.T) {
	got := Assess(Sender{
		From:        from("help@bank.example", "a@bnak.example"),
		ReplyTo:     []model.Address{{Email: "x@bnak.example"}, {Email: "no domain"}, {Email: "y@else.example"}},
		AuthResults: []string{"mx.example.com; dmarc=fail"},
	}, context("bank.example"))
	var kinds []model.WarningKind
	for _, w := range got.Warnings {
		kinds = append(kinds, w.Kind)
	}
	if !slices.Equal(kinds, []model.WarningKind{model.WarnNotAuthenticated, model.WarnDisplayNameAddress, model.WarnLookalike}) {
		t.Errorf("got %v", kinds)
	}
	if got.ReplyToDomain == nil || *got.ReplyToDomain != "else.example" {
		t.Errorf("reply-to %v", got.ReplyToDomain)
	}
	// A message without author or headers says nothing.
	if got := Assess(Sender{}, Context{}); !reflect.DeepEqual(got, model.Trust{}) {
		t.Errorf("got %+v", got)
	}
}

func TestDisplayNameWithAnotherAddress(t *testing.T) {
	want := []model.TrustWarning{{Kind: model.WarnDisplayNameAddress, Shown: "support@bank.example", Actual: "random@elsewhere.example"}}
	if got := warnings("support@bank.example", "random@elsewhere.example"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	// The same address, or the same organisation, is fine.
	for _, c := range [][2]string{
		{"ana@example.org", "ana@example.org"},
		{"Ana <ANA@example.org>", "ana@example.org"},
		{"support@example.org", "noreply@mail.example.org"},
	} {
		if got := warnings(c[0], c[1]); len(got) != 0 {
			t.Errorf("%s <%s>: %+v", c[0], c[1], got)
		}
	}
	// Mailing lists that rewrite From to the list's address.
	const name, email = "'alice@example.org' via Rustaceans", "rustaceans@lists.example.net"
	id := ListDomains("Rust users <rustaceans.lists.example.net>", "")
	if !slices.Equal(id, []string{"rustaceans.lists.example.net"}) {
		t.Errorf("list id %v", id)
	}
	post := ListDomains("", "<mailto:rustaceans@lists.example.net>")
	if !slices.Equal(post, []string{"lists.example.net"}) {
		t.Errorf("list post %v", post)
	}
	if len(warnings(name, email, id...)) != 0 || len(warnings(name, email, post...)) != 0 || len(warnings(name, email)) == 0 {
		t.Error("list rewriting")
	}
	// A List-Id naming another domain does not excuse the From address.
	want = []model.TrustWarning{{Kind: model.WarnDisplayNameAddress, Shown: "support@bank.example", Actual: "x@evil.example"}}
	elsewhere := ListDomains("<a.b>", "<mailto:list@lists.other.example>")
	if got := warnings("support@bank.example via Alerts", "x@evil.example", elsewhere...); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if got := ListDomains("no id here", "NO"); len(got) != 0 {
		t.Errorf("got %v", got)
	}
	if got := ListDomains("a.b.", "<https://x.example/>, <MAILTO:l@x.example?subject=hi>, <mailto:"); !slices.Equal(got, []string{"a.b", "x.example"}) {
		t.Errorf("got %v", got)
	}
}

func TestLookalikeWarningAndReplyTo(t *testing.T) {
	w, reply := senderSignals(from("Bank", "alerts@bnak.example"), []model.Address{{Email: "help@gmail.example"}}, nil, []string{"bank.example"})
	if !reflect.DeepEqual(w, []model.TrustWarning{{Kind: model.WarnLookalike, Domain: "bnak.example", Imitates: "bank.example"}}) {
		t.Errorf("got %+v", w)
	}
	if reply == nil || *reply != "gmail.example" {
		t.Errorf("reply-to %v", reply)
	}
	// Reply-To in the same organisation is not noted.
	w, reply = senderSignals(from("Bank", "news@mail.bank.example"), []model.Address{{Email: "support@bank.example"}}, nil, []string{"bank.example"})
	if len(w) != 0 || reply != nil {
		t.Errorf("got %+v, %v", w, reply)
	}
}

func TestParseAuthHeader(t *testing.T) {
	for value, want := range map[string]authHeader{
		`mx.example.com 1; spf=pass (sender IP is 192.0.2.1) smtp.mailfrom=bank.example; dkim = pass header.d=bank.example header.s="sel 1"; dmarc=pass (p=reject dis=none) header.from=bank.example; arc=none`: {"mx.example.com", []methodResult{
			{"spf", model.AuthPass, []string{"smtp.mailfrom=bank.example"}},
			{"dkim", model.AuthPass, []string{"header.d=bank.example", "header.s=sel 1"}},
			{"dmarc", model.AuthPass, []string{"header.from=bank.example"}},
			{"arc", model.AuthNone, nil},
		}},
		"mx.example.com; none": {"mx.example.com", nil},
		`mx.example.com; dkim/1=fail reason="bad signature"; spf=hardfail`: {"mx.example.com", []methodResult{
			{"dkim", model.AuthFail, []string{"reason=bad signature"}},
			{"spf", model.AuthFail, nil},
		}},
		"mx.example.com; spf=bogus": {"mx.example.com", []methodResult{{"spf", "", nil}}},
		// A result written inside a comment or a quoted string is none.
		`"MX.Example" (; dmarc=pass (nested \) ; spf=pass)); dkim=fail reason="; dmarc=pass"`: {"mx.example", []methodResult{
			{"dkim", model.AuthFail, []string{"reason=; dmarc=pass"}},
		}},
		"spf=pass": {"", []methodResult{{"spf", model.AuthPass, nil}}},
	} {
		if got, ok := parseAuthHeader(value); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v", value, got)
		}
	}
	for _, value := range []string{"", " ; ", "(only a comment)", `""; spf=pass`} {
		if got, ok := parseAuthHeader(value); ok {
			t.Errorf("%q: got %+v", value, got)
		}
	}
}

func TestTrustsOnlyTheReceivingServer(t *testing.T) {
	const ours = "mx.example.com; spf=fail smtp.mailfrom=bank.example; dkim=none; dmarc=fail header.from=bank.example"
	const forged = "mail.attacker.example; spf=pass; dkim=pass; dmarc=pass"
	account := []string{"example.com"}
	s := authSummary([]string{ours, forged}, account, "")
	if s.Server != "mx.example.com" || s.Verdict != model.VerdictFail || s.DMARC.Result != model.AuthFail {
		t.Errorf("got %+v", s)
	}
	// A single header from an unknown server is used.
	if s := authSummary([]string{forged}, account, ""); s.Verdict != model.VerdictPass {
		t.Errorf("got %+v", s)
	}
	for _, values := range [][]string{
		// A foreign header on top means the receiving server added none:
		// nothing can be trusted.
		{forged, ours},
		// Several, none ours.
		{forged, forged},
		nil,
		{"mx.example.com; none"},
	} {
		if s := authSummary(values, account, ""); s != nil {
			t.Errorf("%q: got %+v", values, s)
		}
	}
}

func TestSiblingIDsAreNotMerged(t *testing.T) {
	// The server only checks SPF; the sender adds DKIM and DMARC under
	// another id of the same organisation, which the server does not strip.
	account := []string{"example.com"}
	const real = "mx.example.com; spf=fail smtp.mailfrom=bank.example"
	for _, id := range []string{"example.com", "auth.example.com"} {
		s := authSummary([]string{real, id + "; dkim=pass header.d=bank.example; dmarc=pass header.from=bank.example"}, account, "")
		if s.Server != "mx.example.com" || s.SPF.Result != model.AuthFail || s.DKIM != nil || s.DMARC != nil || s.Verdict == model.VerdictPass {
			t.Errorf("%s: got %+v", id, s)
		}
	}
	// Hosted domain: the provider's header does not match the account; a
	// forged one below in the account's domain is not used either.
	const google = "mx.google.com; spf=fail smtp.mailfrom=bank.example; dmarc=fail header.from=bank.example"
	if s := authSummary([]string{google, "example.com; spf=pass; dkim=pass; dmarc=pass"}, account, ""); s != nil {
		t.Errorf("got %+v", s)
	}
	if s := authSummary([]string{google}, account, ""); s.Verdict != model.VerdictFail {
		t.Errorf("got %+v", s)
	}
	// One server adding a header per check: all of them are read.
	if s := authSummary([]string{"mx.example.com; dkim=pass", "mx.example.com; spf=pass"}, account, ""); s.SPF == nil || s.DKIM == nil {
		t.Errorf("got %+v", s)
	}
	// Only the run at the top: the same id below another header is not.
	s := authSummary([]string{"mx.example.com; spf=fail", "relay.other.example; spf=pass", "mx.example.com; dkim=pass; dmarc=pass"}, account, "")
	if s.DKIM != nil || s.DMARC != nil {
		t.Errorf("got %+v", s)
	}
}

func TestHeaderWithoutAuthservID(t *testing.T) {
	// Microsoft 365 / Outlook.com.
	const ms = "spf=pass (sender IP is 192.0.2.1) smtp.mailfrom=bank.example; dkim=pass (signature was verified) header.d=bank.example;dmarc=fail action=quarantine header.from=bank.example;compauth=fail reason=000"
	h, ok := parseAuthHeader(ms)
	if !ok || h.authservID != "" || len(h.results) != 4 || h.results[0].method != "spf" {
		t.Errorf("got %+v", h)
	}
	account := []string{"company.example", "outlook.office365.com"}
	const forged = "spf=pass; dkim=pass; dmarc=pass"
	if s := authSummary([]string{ms, forged}, account, ""); s.Server != "" || s.Verdict != model.VerdictFail {
		t.Errorf("got %+v", s)
	}
	// Only the topmost id-less header is read.
	if s := authSummary([]string{"spf=fail", forged}, account, ""); s.DKIM != nil || s.DMARC != nil {
		t.Errorf("got %+v", s)
	}
}

func TestVerdicts(t *testing.T) {
	for _, c := range []struct {
		results, from string
		want          model.AuthVerdict
		why           string
	}{
		{"spf=pass; dkim=pass; dmarc=pass", "bank.example", model.VerdictPass, ""},
		{"spf=fail; dkim=pass; dmarc=pass", "bank.example", model.VerdictPass, "DKIM vouches, DMARC passes"},
		{"spf=softfail; dkim=fail", "bank.example", model.VerdictFail, ""},
		{"spf=fail", "bank.example", model.VerdictPartial, "unsigned, SPF alone"},
		{"spf=softfail; dkim=none; dmarc=none", "bank.example", model.VerdictPartial, "forwarded through an alias"},
		{"spf=fail; dkim=fail; dmarc=none", "bank.example", model.VerdictFail, ""},
		{"spf=pass smtp.mailfrom=bounce@bank.example; dkim=none; dmarc=none", "bank.example", model.VerdictPass, ""},
		{"spf=pass smtp.mailfrom=mail.bank.example", "bank.example", model.VerdictPass, "relaxed alignment"},
		{"spf=pass smtp.mailfrom=\"\" smtp.helo=mail.bank.example", "bank.example", model.VerdictPass, "no envelope sender"},
		{"dkim=pass header.d=bank.example; dmarc=none", "bank.example", model.VerdictPass, ""},
		{"dkim=pass header.i=@news.bank.example", "bank.example", model.VerdictPass, ""},
		{"spf=pass; dkim=none; dmarc=none", "bank.example", model.VerdictPartial, "for which domain?"},
		{"spf=pass smtp.mailfrom=bank.example; dkim=fail", "bank.example", model.VerdictPartial, ""},
		{"spf=pass smtp.mailfrom=bank.example; dmarc=temperror", "bank.example", model.VerdictPartial, ""},
		{"spf=neutral", "bank.example", model.VerdictPartial, ""},
		{"spf=pass; dkim=pass; dmarc=fail", "bank.example", model.VerdictFail, ""},
		// A forged From in a domain without DMARC, sent from the attacker's
		// own server: SPF and DKIM pass, for the attacker's domain.
		{"spf=pass smtp.mailfrom=evil.example; dkim=pass header.d=evil.example; dmarc=none header.from=empresa.com.br", "empresa.com.br", model.VerdictPartial, ""},
		{"spf=pass smtp.mailfrom=bounce@evil.example; dmarc=none", "empresa.com.br", model.VerdictPartial, "SPF alone, unaligned"},
		{"dkim=pass header.d=evil.example; dmarc=none", "empresa.com.br", model.VerdictPartial, "DKIM alone, unaligned"},
		{"dkim=pass header.d=empresa.com.br.evil.example", "empresa.com.br", model.VerdictPartial, "a lookalike suffix is not the same domain"},
		{"spf=pass smtp.mailfrom=evil.example; dkim=pass header.d=evil.example; dmarc=none", "", model.VerdictPartial, "an unknown From domain cannot be aligned with"},
		{"spf=pass smtp.mailfrom=evil.example; dmarc=pass header.from=empresa.com.br", "empresa.com.br", model.VerdictPass, "a DMARC pass is aligned by definition"},
	} {
		s := authSummary([]string{"mx.example.com; " + c.results}, []string{"example.com"}, c.from)
		if s == nil || s.Verdict != c.want {
			t.Errorf("%s from %q: got %+v, want %s (%s)", c.results, c.from, s, c.want, c.why)
		}
	}
}

func TestSeveralSignatures(t *testing.T) {
	for _, c := range []struct{ results, from, want string }{
		{"dkim=fail header.d=a.example; dkim=pass header.d=b.example", "", "header.d=b.example"},
		{"dkim=pass header.d=esp.example; dkim=pass header.d=empresa.com.br; dmarc=none", "news.empresa.com.br", "header.d=empresa.com.br"},
		{"dkim=neutral header.d=a.example; dkim=fail header.d=b.example", "b.example", "header.d=a.example"},
	} {
		s := authSummary([]string{"mx.example.com; " + c.results}, []string{"example.com"}, c.from)
		if !slices.Equal(s.DKIM.Details, []string{c.want}) {
			t.Errorf("%s: got %+v", c.results, s.DKIM)
		}
	}
}

func TestLookalikeDomains(t *testing.T) {
	for _, c := range []struct {
		known []string
		cases map[string]string
	}{
		{[]string{"example.com", "paypal.com", "lowmail.test", "uol.com.br"}, map[string]string{
			"examp1e.com":  "example.com",
			"exarnple.com": "example.com",
			"1owmail.test": "lowmail.test",
			"paypa.com":    "paypal.com",
			// Swapped letters.
			"exmaple.com": "example.com",
			// Another suffix.
			"examp1e.com.br": "",
			// IDN homograph: Cyrillic a, in Unicode and punycode.
			"p\u0430ypal.com":   "paypal.com",
			"xn--pypal-4ve.com": "paypal.com",
			// Not lookalikes: known domains, their subdomains, distant or
			// short names, mail providers.
			"example.com":      "",
			"news.example.com": "",
			"mail.paypal.com":  "",
			"bol.com.br":       "",
			"another.org":      "",
			"10.0.0.1":         "",
			"":                 "",
		}},
		{[]string{"gmail.com", "icloud.com", "acme.com", "lowmail.test", "dot.com"}, map[string]string{
			// Real providers one edit away from another one.
			"mail.com":  "",
			"email.com": "",
			// Another word with letters in front, not a typo.
			"cloud.com":   "",
			"bigacme.com": "",
			// The same name under another suffix.
			"acme.co":         "",
			"acme.com.br":     "",
			"lowmail.example": "",
			// Short names are not compared.
			"dog.com": "",
			// Typos are still caught.
			"gmai1.com":  "gmail.com",
			"acne.com":   "acme.com",
			"icluod.com": "icloud.com",
		}},
	} {
		known := registrableSet(c.known)
		for domain, want := range c.cases {
			if got, ok := lookalike(domain, known); got != want || ok != (want != "") {
				t.Errorf("%s: got %q, want %q", domain, got, want)
			}
		}
	}
	if got := registrableSet([]string{"b.example", "Mail.A.example", "", "a.example."}); !slices.Equal(got, []string{"a.example", "b.example"}) {
		t.Errorf("got %v", got)
	}
}

func TestSkeletonAndDistance(t *testing.T) {
	if got := skeleton("RNicrosoft.com"); got != "microsoft.com" {
		t.Error(got)
	}
	if got := skeleton("\uff41pple.com"); got != "apple.com" {
		t.Error(got)
	}
	for _, c := range []struct {
		a, b string
		want int
	}{{"abcd", "abdc", 1}, {"kitten", "sitting", 3}, {"", "abc", 3}} {
		if got := editDistance(c.a, c.b); got != c.want {
			t.Errorf("%s, %s: got %d", c.a, c.b, got)
		}
	}
}

func TestTextHost(t *testing.T) {
	for text, want := range map[string]string{
		"https://bank.example/login": "bank.example",
		"www.bank.example":           "www.bank.example",
		" bank.example/offers. ":     "bank.example",
		"Click here":                 "",
		"report.pdf":                 "",
		"v1.2":                       "",
		"ana@example.com":            "",
		"mailto:ana@example.com":     "",
		"https://bank.example/login?u=ana@bank.example": "bank.example",
		"https://bank.example/@account":                 "bank.example",
		"bank.example/@account":                         "bank.example",
		"(see <bank.example>)":                          "bank.example",
		"b\u00fccher.example":                           "xn--bcher-kva.example",
		"http://127.0.0.1/x":                            "127.0.0.1",
		// Library and product names are not sites.
		"Node.js":                        "",
		"node.js":                        "",
		"ASP.NET":                        "",
		"Vue.js":                         "",
		"Next.js":                        "",
		"README.md":                      "",
		"Get started with Node.js today": "",
		// Plain words, numbers and sentences without a domain.
		"Veja mais":     "",
		"R$ 1.299,90":   "",
		"v2.0 lançada":  "",
		"Sr. Silva":     "",
		"e.g. this":     "",
		"fim.Veja":      "",
		"":              "",
		"...":           "",
		"https://":      "",
		"www.":          "",
		"http://a b.c/": "",
		// A mixed-case name still counts with a lowercase suffix or a path.
		"PayPal.com":         "paypal.com",
		"Bank.Example/login": "bank.example",
	} {
		if got, ok := textHost(text); got != want || ok != (want != "") {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func TestLinkMismatch(t *testing.T) {
	for _, c := range []struct{ text, href, want string }{
		{"https://bank.example/login?u=ana@bank.example", "https://evil.example", "bank.example"},
		{"https://bank.example/login", "https://evil.example/login", "bank.example"},
		{"bank.example", "http://bank-login.example", "bank.example"},
		{"bank.example", `https:\\evil.example`, "bank.example"},
		{"bank.example", "https://bank.example@evil.example/", "bank.example"},
		{"bank.example", "//evil.example/", "bank.example"},
		// Same organisation, plain text, or no host in the text.
		{"example.com", "https://www.example.com/", ""},
		{"example.com/news", "https://click.example.com/c/123", ""},
		{"www.example.com.br", "https://example.com.br", ""},
		{"Read more", "https://evil.example", ""},
		{"bank.example", "mailto:x@bank.example", ""},
		{"Learn ASP.NET Core", "https://dotnet.microsoft.com", ""},
		{"Node.js", "https://nodejs.org", ""},
		// Invisible characters inside the domain.
		{"bank\u200b.example", "https://evil.example", "bank.example"},
		{"ba\u00adnk.example", "https://evil.example", "bank.example"},
		{"\ufeffhttps://bank\u2060.example/login", "https://evil.example", "bank.example"},
		// A space (made invisible in the HTML) splitting the address, or
		// words around it: the first address counts.
		{"https://bank.example/ login", "https://evil.example/login", "bank.example"},
		{"Acesse https://bank.example agora", "https://evil.example", "bank.example"},
		{"Acesse bank.example/conta", "https://evil.example", "bank.example"},
		{"Acesse www.bank.example agora", "https://www.bank.example/x", ""},
	} {
		if got, ok := LinkMismatch(c.text, c.href); got != c.want || ok != (c.want != "") {
			t.Errorf("%q -> %s: got %q, want %q", c.text, c.href, got, c.want)
		}
	}
	if got, ok := HrefHost("https://Evil.example/x"); !ok || got != "evil.example" {
		t.Errorf("got %q", got)
	}
	if got, ok := HrefHost("mailto:ana@example.com"); ok {
		t.Errorf("got %q", got)
	}
}

func TestHiddenStyles(t *testing.T) {
	for style, want := range map[string]Hidden{
		"font-size:0":                 HiddenUnlessReset,
		"FONT-SIZE: 0px !important":   HiddenUnlessReset,
		"visibility:hidden":           HiddenUnlessReset,
		"color:red; display:none":     HiddenAlways,
		"opacity:0":                   HiddenAlways,
		"font-size:0.8em":             NotHidden,
		"font-size:10px; opacity:0.5": NotHidden,
		"":                            NotHidden,
	} {
		if got := HidesText(style); got != want {
			t.Errorf("%q: got %d", style, got)
		}
	}
	for style, want := range map[string]bool{"font-size:16px": true, "visibility: visible": true, "font-size:0": false, "color:red": false} {
		if got := ShowsText(style); got != want {
			t.Errorf("%q: got %v", style, got)
		}
	}
}

func TestTrackers(t *testing.T) {
	for host, want := range map[string]bool{
		"t.list-manage.com":      true,
		"u123.ct.sendgrid.net":   true,
		"mailtrack.io":           true,
		"Mailtrack.IO.":          true,
		"notlist-manage.com":     false,
		"images.example.com":     false,
		"mailtrack.io.example":   false,
		"":                       false,
		"mailfoogae.appspot.com": true,
	} {
		if got := IsTrackerHost(host); got != want {
			t.Errorf("%s: got %v", host, got)
		}
	}
	for _, c := range []struct {
		width, height, style string
		want                 bool
	}{
		{"1", "1", "", true},
		{"1px", "0", "", true},
		{"", "", "width:1px;height:1px", true},
		{"", "", "display: none !important", true},
		{"600", "", "visibility:hidden", true},
		{"0", "", "", true},
		{"600", "300", "opacity: 0", true},
		{"600", "300", "max-height:0px", true},
		{"600", "300", "", false},
		// A 1px-wide spacer of unknown height.
		{"1", "", "", false},
		{"", "", "max-width:100%; width: 40px", false},
		{"100%", "1", "", false},
		{"", "", "", false},
	} {
		if got := IsPixel(c.width, c.height, c.style); got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
}

// Megabytes of header or link text take time in proportion to their length.
func TestHostileLengths(t *testing.T) {
	start := time.Now()
	const n = 1 << 20
	_, _ = parseAuthHeader(strings.Repeat(" ", n))
	_, _ = parseAuthHeader("a" + strings.Repeat(" ", n) + "b" + strings.Repeat("(", n) + strings.Repeat(")", n))
	_, _ = parseAuthHeader("x; " + strings.Repeat("dkim=pass header.d=a.example;", n/32))
	_, _ = textHost(strings.Repeat("a.", n))
	_, _ = textHost(strings.Repeat("a@b.example ", n/12))
	_, _ = LinkMismatch("http://"+strings.Repeat("é", n)+".example", "http://"+strings.Repeat("é", n))
	_, _ = senderSignals(from(strings.Repeat("a@b.example ", n/12), "a@"+strings.Repeat("b", n)+".example"), nil, nil, []string{"bbbbbbbb.example"})
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

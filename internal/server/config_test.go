package server

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/ai"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
)

// setEnv sets LOWMAIL_* variables ("NAME=value") and clears the others.
func setEnv(t *testing.T, vars ...string) {
	t.Helper()
	for _, v := range os.Environ() {
		if name, _, _ := strings.Cut(v, "="); strings.HasPrefix(name, "LOWMAIL_") {
			t.Setenv(name, "")
		}
	}
	for _, v := range vars {
		name, value, _ := strings.Cut(v, "=")
		t.Setenv("LOWMAIL_"+name, value)
	}
}

func config(t *testing.T, vars ...string) Config {
	t.Helper()
	setEnv(t, vars...)
	c, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConfigDefaults(t *testing.T) {
	c := config(t)
	if got := c.Listen.String(); got != "0.0.0.0:8480" {
		t.Errorf("listen %s", got)
	}
	want := Config{
		Listen: c.Listen, DataDir: "data", SessionIdle: 4 * time.Hour, ProductName: "LowMail", PoolSize: 3, SMTPAuth: true, WebPush: true,
		IMAP:  ServerTemplate{"localhost", 993, model.SecurityTLS},
		SMTP:  ServerTemplate{"localhost", 587, model.SecurityStartTLS},
		Sieve: &ServerTemplate{"localhost", 4190, model.SecurityStartTLS},
	}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("%+v", c)
	}
}

func TestConfigServers(t *testing.T) {
	c := config(t, "IMAP_HOST= mail.example.com ", "IMAP_SECURITY=none", "SMTP_SECURITY=SSL", "SMTP_HOST=smtp.{domain}")
	if c.IMAP != (ServerTemplate{"mail.example.com", 143, model.SecurityNone}) || c.SMTP != (ServerTemplate{"smtp.{domain}", 465, model.SecurityTLS}) ||
		*c.Sieve != (ServerTemplate{"mail.example.com", 4190, model.SecurityNone}) {
		t.Errorf("%+v %+v %+v", c.IMAP, c.SMTP, c.Sieve)
	}
	c = config(t, "IMAP_SECURITY=StartTLS", "IMAP_PORT=1143", "SMTP_SECURITY=plain", "SIEVE_HOST=sieve", "SIEVE_PORT=2000", "SIEVE_SECURITY=implicit")
	if c.IMAP != (ServerTemplate{"localhost", 1143, model.SecurityStartTLS}) || c.SMTP != (ServerTemplate{"localhost", 25, model.SecurityNone}) ||
		*c.Sieve != (ServerTemplate{"sieve", 2000, model.SecurityTLS}) {
		t.Errorf("%+v %+v %+v", c.IMAP, c.SMTP, c.Sieve)
	}
	if c = config(t, "SIEVE=off", "SIEVE_SECURITY=nonsense"); c.Sieve != nil {
		t.Errorf("%+v", c.Sieve)
	}
}

func TestConfigValues(t *testing.T) {
	c := config(t, "LISTEN=[::1]:81", "DATA_DIR=/data", "DOMAIN=@Example.COM", "ALLOWED_DOMAINS= @a.com,, B.com ", "LOGIN_LOCAL_PART=yes",
		"ACCEPT_INVALID_CERTS=1", "SESSION_MINUTES=1", "SECURE_COOKIES=False", "PRODUCT_NAME=Mail", "TRUST_PROXY=TRUE", "IMAP_CONNECTIONS=99",
		"SMTP_AUTH=no", "PUSH=0", "PUSH_CONTACT=admin@a.com", "CACHE=Session")
	if c.Listen.String() != "[::1]:81" || c.DataDir != "/data" || c.DefaultDomain != "example.com" || !slices.Equal(c.AllowedDomains, []string{"a.com", "b.com"}) ||
		!c.LoginLocalPart || !c.AcceptInvalidCerts || c.SessionIdle != 5*time.Minute || c.SecureCookies == nil || *c.SecureCookies || c.ProductName != "Mail" ||
		!c.TrustProxy || c.PoolSize != 10 || c.SMTPAuth || c.WebPush || c.PushContact != "admin@a.com" || c.MailCache != MailCacheSession {
		t.Errorf("%+v", c)
	}
	if got := *c.cachePolicy(); got != (cache.Policy{Dir: filepath.Join("/data", "cache"), DefaultOn: true, WipeOnClose: true}) {
		t.Errorf("%+v", got)
	}
	for text, want := range map[string]MailCacheMode{"off": MailCacheOff, "0": MailCacheOff, "on": MailCacheOn, "yes": MailCacheOn} {
		if c := config(t, "CACHE="+text); c.MailCache != want || (c.cachePolicy() == nil) != (want == MailCacheOff) {
			t.Errorf("%s: %v", text, c.MailCache)
		}
	}
	for text, want := range map[string]int{"0": 1, "-1": 3, "x": 3, "5": 5} {
		if c := config(t, "IMAP_CONNECTIONS="+text); c.PoolSize != want {
			t.Errorf("%s connections: %d", text, c.PoolSize)
		}
	}
	if c := config(t, "SESSION_MINUTES=18446744073709551615"); c.SessionIdle < 24*365*time.Hour {
		t.Errorf("%v", c.SessionIdle)
	}
}

func TestConfigErrors(t *testing.T) {
	for vars, want := range map[string]string{
		"LISTEN=8480":                            "LOWMAIL_LISTEN must be",
		"LISTEN=localhost:8480":                  "LOWMAIL_LISTEN must be",
		"IMAP_SECURITY=ssh":                      "LOWMAIL_IMAP_SECURITY must be tls, starttls or none, not ssh",
		"SMTP_PORT=99999":                        "LOWMAIL_SMTP_PORT is not a port number: 99999",
		"SIEVE_PORT=x":                           "LOWMAIL_SIEVE_PORT is not a port number: x",
		"SESSION_MINUTES=long":                   "LOWMAIL_SESSION_MINUTES is not a number: long",
		"CACHE=always":                           "LOWMAIL_CACHE must be off, on or session, not always",
		"AI_PROVIDER=gemini":                     "LOWMAIL_AI_PROVIDER must be anthropic or openai, not gemini",
		"AI_PROVIDER=openai":                     "LOWMAIL_AI_BASE_URL is needed with LOWMAIL_AI_PROVIDER=openai",
		"AI_PROVIDER=anthropic":                  "LOWMAIL_AI_API_KEY is needed with LOWMAIL_AI_PROVIDER=anthropic",
		"AI_PROVIDER=openai AI_BASE_URL=ftp://x": "LOWMAIL_AI_BASE_URL: ",
		"DAV_URL=ftp://x":                        "LOWMAIL_DAV_URL: ",
	} {
		setEnv(t, strings.Fields(vars)...)
		if _, err := ConfigFromEnv(); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v", vars, err)
		}
	}
}

func TestAIPolicy(t *testing.T) {
	if p := config(t).AI; p != (ai.Policy{}) {
		t.Errorf("%+v", p)
	}
	p := config(t, "AI=off", "AI_PRIVATE_URLS=1", "AI_PROVIDER=OpenAI", "AI_BASE_URL=http://10.0.0.5:11434/v1", "AI_MODEL=llama", "AI_API_KEY=k").AI
	if !p.Off || !p.AllowPrivate || *p.Shared != (ai.SharedProvider{Kind: ai.OpenAI, BaseURL: "http://10.0.0.5:11434/v1", Model: "llama", APIKey: "k"}) {
		t.Errorf("%+v", p)
	}
	if p = config(t, "AI_PROVIDER=anthropic", "AI_API_KEY=k").AI; *p.Shared != (ai.SharedProvider{Kind: ai.Anthropic, APIKey: "k"}) {
		t.Errorf("%+v", p)
	}
}

func TestDAVPolicy(t *testing.T) {
	if p := config(t).DAV; p != (dav.Policy{}) {
		t.Errorf("%+v", p)
	}
	p := config(t, "DAV=off", "DAV_PRIVATE_URLS=yes", "DAV_URL= http://10.0.0.5/dav/ ").DAV
	if p != (dav.Policy{Off: true, AllowPrivate: true, ServerURL: "http://10.0.0.5/dav/"}) {
		t.Errorf("%+v", p)
	}
}

func TestAccounts(t *testing.T) {
	c := config(t, "IMAP_HOST=imap.{domain}", "SMTP_HOST=mail.example.org", "ACCEPT_INVALID_CERTS=1", "DOMAIN=example.com", "SMTP_AUTH=0")
	if !c.anyDomain() {
		t.Error("anyone can choose the server")
	}
	email, err := c.normalizeLogin(" Ana ")
	if err != nil || email != "ana@example.com" {
		t.Fatalf("%s, %v", email, err)
	}
	a := c.accountFor(email)
	want := model.AccountConfig{
		ID: email, Email: email, Username: email,
		IMAP:  model.Endpoint{Host: "imap.example.com", Port: 993, Security: model.SecurityTLS, AcceptInvalidCerts: true},
		SMTP:  model.Endpoint{Host: "mail.example.org", Port: 587, Security: model.SecurityStartTLS, AcceptInvalidCerts: true},
		Sieve: &model.Endpoint{Host: "imap.example.com", Port: 4190, Security: model.SecurityStartTLS, AcceptInvalidCerts: true},
	}
	if !reflect.DeepEqual(a, want) {
		t.Errorf("%+v", a)
	}
	c = config(t, "LOGIN_LOCAL_PART=1", "SIEVE=0", "ALLOWED_DOMAINS=example.com", "IMAP_HOST={domain}")
	if c.anyDomain() {
		t.Error("only example.com's server")
	}
	if a := c.accountFor("ana@example.com"); a.Username != "ana" || a.Sieve != nil || !a.SMTPAuth {
		t.Errorf("%+v", a)
	}
	for typed, want := range map[string]string{
		"": "Enter your e-mail address.", "ana": "Enter your full e-mail address.", "ana@": "Enter your full e-mail address.",
		"@example.com": "Enter your full e-mail address.", "ana@example.org": "This server does not handle that domain.",
		"ana@example.com@example.org": "This server does not handle that domain.",
	} {
		if email, err := c.normalizeLogin(typed); err == nil || err.Error() != want {
			t.Errorf("%q: %s, %v", typed, email, err)
		}
	}
}

func TestPushSubject(t *testing.T) {
	for vars, want := range map[string]string{
		"":                                   "https://github.com/LowBloat/LowMail",
		"DOMAIN=example.com":                 "mailto:postmaster@example.com",
		"PUSH_CONTACT=admin@example.com":     "mailto:admin@example.com",
		"PUSH_CONTACT=mailto:a@example.com":  "mailto:a@example.com",
		"PUSH_CONTACT=https://example.com/a": "https://example.com/a",
		"PUSH_CONTACT=nobody DOMAIN=x.com":   "mailto:postmaster@x.com",
	} {
		if c := config(t, strings.Fields(vars)...); c.pushSubject() != want {
			t.Errorf("%s: %s", vars, c.pushSubject())
		}
	}
}

func TestOAuthSettings(t *testing.T) {
	read := func(vars ...string) (*OAuth, error) {
		setEnv(t, vars...)
		return OAuthFromEnv()
	}
	if o, err := read("PUBLIC_URL=https://mail.example.com"); o != nil || err != nil || len(o.info()) != 0 {
		t.Errorf("%+v, %v", o, err)
	}
	const public = "PUBLIC_URL=https://mail.example.com/webmail/"
	o, err := read("OAUTH=google, Microsoft,generic", public, "OAUTH_GOOGLE_CLIENT_ID=g", "OAUTH_GOOGLE_CLIENT_SECRET=s", "OAUTH_GOOGLE_SCOPES=openid  email",
		"OAUTH_MICROSOFT_CLIENT_ID=m", "OAUTH_MICROSOFT_TENANT=contoso", "OAUTH_MICROSOFT_NAME=Contoso",
		"OAUTH_GENERIC_CLIENT_ID=x", "OAUTH_GENERIC_NAME=Ours", "OAUTH_GENERIC_ISSUER=https://id.example.com", "OAUTH_GENERIC_MAIL_SCOPES=mail other")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := o.info(), []providerInfo{{"google", "Google"}, {"microsoft", "Contoso"}, {"generic", "Ours"}}; !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
	google, microsoft, generic := o.providers[0].Provider, o.providers[1].Provider, o.providers[2]
	if google.ClientID != "g" || !slices.Equal(google.Scopes, []string{"openid", "email"}) || !strings.Contains(microsoft.AuthURL, "contoso") ||
		generic.Discover != "https://id.example.com" || !slices.Equal(generic.Provider.MailScopes, []string{"mail", "other"}) {
		t.Errorf("%+v %+v %+v", google, microsoft, generic)
	}
	if o.redirectURI() != "https://mail.example.com/webmail/api/oauth/callback" || o.back("") != "https://mail.example.com/webmail/" ||
		o.back(oauth.CodeState) != "https://mail.example.com/webmail/#oauth-error=oauthState" {
		t.Errorf("%s %s", o.redirectURI(), o.back("x"))
	}

	// Known endpoints need no discovery.
	o, err = read("OAUTH=generic", public, "OAUTH_GENERIC_CLIENT_ID=x", "OAUTH_GENERIC_AUTH_URL=https://id.example.com/a", "OAUTH_GENERIC_TOKEN_URL=https://id.example.com/t")
	if err != nil || o.providers[0].Discover != "" {
		t.Errorf("%+v, %v", o, err)
	}

	for _, c := range []struct {
		vars []string
		want string
	}{
		{[]string{"OAUTH=google"}, "LOWMAIL_PUBLIC_URL is needed with LOWMAIL_OAUTH (the address users open)"},
		{[]string{"OAUTH=yahoo", public}, "LOWMAIL_OAUTH: unknown provider yahoo (google, microsoft, generic)"},
		{[]string{"OAUTH=google", public}, "LOWMAIL_OAUTH_GOOGLE_CLIENT_ID is missing"},
		{[]string{"OAUTH=google,google", public, "OAUTH_GOOGLE_CLIENT_ID=g"}, "LOWMAIL_OAUTH lists google twice"},
		{[]string{"OAUTH=generic", public, "OAUTH_GENERIC_CLIENT_ID=x", "OAUTH_GENERIC_AUTH_URL=https://a/"}, "LOWMAIL_OAUTH_GENERIC_ISSUER, or"},
		{[]string{"OAUTH=google", "PUBLIC_URL=http://mail.example.com", "OAUTH_GOOGLE_CLIENT_ID=g"}, "LOWMAIL_PUBLIC_URL: "},
		{[]string{"OAUTH=generic", public, "OAUTH_GENERIC_CLIENT_ID=x", "OAUTH_GENERIC_AUTH_URL=http://a.example/", "OAUTH_GENERIC_TOKEN_URL=https://b.example/"}, "OAuth provider generic: "},
	} {
		if o, err := read(c.vars...); err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%v: %+v, %v", c.vars, o, err)
		}
	}
}

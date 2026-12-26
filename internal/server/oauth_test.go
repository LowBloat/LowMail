package server

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// "Sign in with ..." against the mail server for the tests and its stub
// authorization server; nothing leaves the machine.

func startOAuth(t *testing.T, allowed string) (*webmail, *testserver.Server) {
	t.Helper()
	config := testConfig(t)
	config.AllowedDomains = []string{allowed}
	config.WebPush = false
	mail := startMail(t, &config, true)
	e := prepare(t, config)
	e.signIn = e.mailSignIn
	// Endpoints come from the issuer's discovery document on first use.
	issuer := mail.OAuthIssuer()
	p := oauth.NewGeneric("Test provider", "lowmail-test", "", oauth.Endpoints{Issuer: issuer}, []string{"openid", "email", "offline_access", testserver.MailScope})
	p.MailScopes = []string{testserver.MailScope}
	l := local(t)
	var err error
	if e.oauth, err = NewOAuth("http://"+l.Addr().String(), &OAuthProvider{Provider: p, Discover: issuer}); err != nil {
		t.Fatal(err)
	}
	e.listen(l)
	return e, mail
}

// begin starts a sign-in: the provider's URL and the pre-session cookie.
func (b *browser) begin() (to, cookie string) {
	b.t.Helper()
	r := b.get("/api/oauth/start?provider=generic&hint=alice")
	if r.status != http.StatusFound || !strings.HasPrefix(r.header.Get("Set-Cookie"), "lowmail_oauth=") {
		b.t.Fatalf("%d %v", r.status, r.header)
	}
	return r.header.Get("Location"), r.header.Get("Set-Cookie")
}

// user is who is signed in.
func (b *browser) user() string {
	b.t.Helper()
	return b.get("/api/session").json("account.email")
}

// goesTo checks where a redirect leads: to the page, with an error code.
func (r reply) goesTo(t *testing.T, e *webmail, code string) {
	t.Helper()
	want := e.base + "/"
	if code != "" {
		want += "#oauth-error=" + code
	}
	if got := r.header.Get("Location"); r.status != http.StatusFound || got != want {
		t.Errorf("%d %s, not %s", r.status, got, want)
	}
}

func approve(t *testing.T, mail *testserver.Server, to string, scope bool) string {
	t.Helper()
	back, err := mail.ApproveAuthorization(to, "alice@lowmail.test", scope)
	if err != nil {
		t.Fatal(err)
	}
	return back
}

func TestOAuthButtonsOnlyWhenConfigured(t *testing.T) {
	e, _ := startOAuth(t, "lowmail.test")
	b := e.browser()
	if r := b.get("/api/config"); r.json("oauth") != `[{"id":"generic","name":"Test provider"}]` {
		t.Error(r.body)
	}
	b.get("/api/oauth/start?provider=google").want(t, 404, `{"kind":"notFound","message":"Unknown sign-in provider."}`)
	b.get("/api/oauth/start").want(t, 400, "Failed to deserialize query string: missing field `provider`")
	b.get("/api/oauth/start?provider=a&provider=b").want(t, 400, "Failed to deserialize query string: duplicate field `provider`")

	off := start(t).browser()
	if r := off.get("/api/config"); r.json("oauth") != "[]" {
		t.Error(r.body)
	}
	for _, path := range []string{"/api/oauth/start?provider=generic", "/api/oauth/callback"} {
		off.get(path).want(t, 404, `{"kind":"notFound","message":"OAuth sign-in is off on this server."}`)
	}
}

func TestSignInWithTheProvider(t *testing.T) {
	e, mail := startOAuth(t, "lowmail.test")
	b := e.browser()
	to, cookie := b.begin()
	if !strings.HasPrefix(to, mail.OAuthIssuer()+"/authorize?") || strings.Contains(to, "verifier") {
		t.Error(to)
	}
	for _, part := range []string{"code_challenge_method=S256", "code_challenge=", "state=", "nonce=", "login_hint=alice%40lowmail.test"} {
		if !strings.Contains(to, part) {
			t.Errorf("no %s in %s", part, to)
		}
	}
	// The pre-session cookie: HttpOnly, Lax (the redirect back is
	// cross-site), no token.
	if _, attributes, _ := strings.Cut(cookie, "; "); attributes != "Path=/; HttpOnly; SameSite=Lax" {
		t.Error(cookie)
	}
	if n := e.oauth.pending(); n != 1 {
		t.Errorf("%d pending", n)
	}

	back := approve(t, mail, to, true)
	if !strings.HasPrefix(back, e.base+"/api/oauth/callback?") {
		t.Fatal(back)
	}
	r := b.get(back)
	r.goesTo(t, e, "")
	set := strings.Join(r.header.Values("Set-Cookie"), "\n")
	if !strings.Contains(set, "lowmail_oauth=; Path=/; Max-Age=0") || !strings.Contains(set, "lowmail_session=") || !strings.Contains(set, "HttpOnly; SameSite=Strict") {
		t.Error(set)
	}
	if e.oauth.pending() != 0 || mail.TokenRequests() != 1 {
		t.Errorf("%d pending, %d token requests", e.oauth.pending(), mail.TokenRequests())
	}
	if got := b.user(); got != "alice@lowmail.test" {
		t.Errorf("signed in as %q", got)
	}

	// The same redirect again: the pre-session is gone.
	other := e.browser()
	other.get(back).goesTo(t, e, "oauthState")
	if got := other.user(); got != "" {
		t.Errorf("signed in as %q", got)
	}
	// Password sign-in is unchanged next to it.
	if got := e.as("bob").user(); got != "bob@lowmail.test" {
		t.Errorf("signed in as %q", got)
	}
}

func TestWrongStateOrMissingPreSession(t *testing.T) {
	e, mail := startOAuth(t, "lowmail.test")
	b := e.browser()
	to, _ := b.begin()
	back := approve(t, mail, to, true)

	// Another browser (no pre-session cookie) cannot use the redirect.
	other := e.browser()
	other.get(back).goesTo(t, e, "oauthState")
	if got := other.user(); got != "" {
		t.Errorf("signed in as %q", got)
	}
	// A tampered state fails, and spends the pre-session.
	u, err := url.Parse(back)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("state", "forged")
	u.RawQuery = q.Encode()
	b.get(u.String()).goesTo(t, e, "oauthState")
	b.get(back).goesTo(t, e, "oauthState")
	if got := b.user(); got != "" || mail.TokenRequests() != 0 {
		t.Errorf("signed in as %q, %d token requests", got, mail.TokenRequests())
	}
}

func TestRefusalsComeBackAsCodes(t *testing.T) {
	e, mail := startOAuth(t, "lowmail.test")

	// The user said no at the provider.
	b := e.browser()
	to, _ := b.begin()
	u, _ := url.Parse(to)
	b.get("/api/oauth/callback?error=access_denied&error_description=No&state="+u.Query().Get("state")).goesTo(t, e, oauth.CodeDenied)

	// Signed in, but without the mail permission.
	b = e.browser()
	to, _ = b.begin()
	b.get(approve(t, mail, to, false)).goesTo(t, e, oauth.CodeScope)
	if got := b.user(); got != "" {
		t.Errorf("signed in as %q", got)
	}

	// Revoked at the provider between consent and sign-in: the mail server
	// refuses the token.
	b = e.browser()
	to, _ = b.begin()
	back := approve(t, mail, to, true)
	mail.SetTokenLifetime(0)
	if got := b.get(back).header.Get("Location"); !strings.HasPrefix(got, e.base+"/#oauth-error=oauth") {
		t.Error(got)
	}
	if got := b.user(); got != "" {
		t.Errorf("signed in as %q", got)
	}
}

func TestDomainsOAuthMayNotUse(t *testing.T) {
	e, mail := startOAuth(t, "example.org")
	b := e.browser()
	to, _ := b.begin()
	// An address that cannot sign in here is not suggested.
	if strings.Contains(to, "login_hint") {
		t.Error(to)
	}
	b.get(approve(t, mail, to, true)).goesTo(t, e, codeDomain)
	if got := b.user(); got != "" {
		t.Errorf("signed in as %q", got)
	}
}

func TestOAuthIsLimitedAndEndsWithTheServer(t *testing.T) {
	e, mail := startOAuth(t, "lowmail.test")
	for range maxFailsPerUser {
		e.browser().login("alice", "nope")
	}
	b := e.browser()
	to, _ := b.begin()
	b.get(approve(t, mail, to, true)).goesTo(t, e, codeTooMany)

	b = e.browser()
	to, _ = b.begin()
	back := approve(t, mail, to, true)
	e.signIn = func(ctx context.Context, o service.Options) (mailClient, error) {
		t.Error("signed in while stopping")
		return e.mailSignIn(ctx, o)
	}
	e.stopping.Store(true)
	b.get(back).goesTo(t, e, codeNetwork)
	b.get("/api/oauth/start?provider=generic").goesTo(t, e, codeNetwork)
}

// A provider that is down is asked again next time.
func TestProviderThatIsDown(t *testing.T) {
	l := local(t)
	l.Close()
	e := prepare(t, testConfig(t))
	own := local(t)
	p := oauth.NewGeneric("x", "x", "", oauth.Endpoints{}, nil)
	entry := &OAuthProvider{Provider: p, Discover: "http://" + l.Addr().String()}
	var err error
	if e.oauth, err = NewOAuth("http://"+own.Addr().String(), entry); err != nil {
		t.Fatal(err)
	}
	e.listen(own)
	r := e.browser().get("/api/oauth/start?provider=generic")
	r.goesTo(t, e, codeNetwork)
	if entry.found.Load() != nil || r.header.Get("Set-Cookie") != "" {
		t.Errorf("%v", r.header)
	}
}

func TestFlowsAreTakenOnceAndGetOld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &OAuth{flows: map[string]oauthFlow{}}
		first := o.begin(nil, nil)
		if _, ok := o.take(first); !ok {
			t.Error("not there")
		}
		if _, ok := o.take(first); ok {
			t.Error("taken twice")
		}
		old := o.begin(nil, nil)
		time.Sleep(flowLife)
		if _, ok := o.take(old); ok {
			t.Error("taken too late")
		}
		o.begin(nil, nil)
		time.Sleep(flowLife)
		o.begin(nil, nil)
		if n := o.pending(); n != 1 {
			t.Errorf("%d pending", n)
		}
		// The oldest makes room.
		oldest := ""
		for id := range o.flows {
			oldest = id
		}
		time.Sleep(time.Second)
		for i := range maxFlows - 1 {
			o.flows[strconv.Itoa(i)] = oauthFlow{started: time.Now()}
		}
		newest := o.begin(nil, nil)
		if n := o.pending(); n != maxFlows {
			t.Errorf("%d pending", n)
		}
		if _, ok := o.take(oldest); ok {
			t.Error("the oldest stays")
		}
		if _, ok := o.take(newest); !ok {
			t.Error("the newest went")
		}
	})
}

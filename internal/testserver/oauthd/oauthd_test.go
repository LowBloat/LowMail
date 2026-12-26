package oauthd

import (
	"encoding/base64"
	"encoding/json/v2"
	"maps"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/httpwire"
	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
)

func TestForms(t *testing.T) {
	got := parseForm("a=1&b=x+y&c=%2Fz%3D&&d=&e&a=2&%C3%A1=%zz%")
	if want := map[string]string{"a": "2", "b": "x y", "c": "/z=", "d": "", "e": "", "á": "%zz%"}; !maps.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	if got := withQuery("http://h/cb", "code", "a b+", "state", "s/t"); got != "http://h/cb?code=a%20b%2B&state=s%2Ft" {
		t.Errorf("got %s", got)
	}
	if got := withQuery("http://h/cb?x=1", "code", "c-._~"); got != "http://h/cb?x=1&code=c-._~" {
		t.Errorf("got %s", got)
	}
	if a, b := random(), random(); a == b || len(a) != 32 {
		t.Errorf("random %s and %s", a, b)
	}
	for asked, want := range map[string][2]string{"openid mail email": {"openid email", "openid mail email"}, " mail ": {"", "mail"}, "": {"", ""}} {
		if without, with := granted(asked, false), granted(asked, true); without != want[0] || with != want[1] {
			t.Errorf("%q: %q and %q", asked, without, with)
		}
	}
}

const (
	issuer   = "http://127.0.0.1:1"
	redirect = "http://127.0.0.1:9/cb"
	// The example of RFC 7636.
	verifier  = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
)

func newStub(secret string) (*Stub, *mailstore.Store) {
	store := mailstore.New([]mailstore.User{{Email: "Ana@x", Password: "a"}})
	config := DefaultConfig()
	config.ClientSecret = secret
	return New(config, issuer, store), store
}

// request is a good authorization request, with changes; a change to "-"
// leaves the parameter out.
func request(changes ...string) string {
	q := url.Values{
		"response_type": {"code"}, "client_id": {"lowmail-test"}, "redirect_uri": {redirect}, "scope": {"openid mail"},
		"state": {"s&t"}, "nonce": {`n"1`}, "code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}
	for i := 0; i < len(changes); i += 2 {
		q.Set(changes[i], changes[i+1])
		if changes[i+1] == "-" {
			q.Del(changes[i])
		}
	}
	return issuer + "/authorize?" + q.Encode()
}

func (s *Stub) do(t *testing.T, method, target, body string) httpwire.Response {
	t.Helper()
	path, query, _ := strings.Cut(target, "?")
	return s.respond(&httpwire.Request{Method: method, Path: path, Query: query, Body: body})
}

// exchange approves a request and trades the code for tokens.
func (s *Stub) exchange(t *testing.T, form ...string) httpwire.Response {
	t.Helper()
	to, err := s.Approve(request(), "ana@x", true)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(to)
	if err != nil {
		t.Fatal(err)
	}
	return s.trade(t, u.Query().Get("code"), form...)
}

func (s *Stub) trade(t *testing.T, code string, form ...string) httpwire.Response {
	t.Helper()
	q := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "client_id": {"lowmail-test"}, "code_verifier": {verifier},
	}
	for i := 0; i < len(form); i += 2 {
		q.Set(form[i], form[i+1])
	}
	return s.do(t, "POST", "/token", q.Encode())
}

func TestDiscovery(t *testing.T) {
	s, _ := newStub("")
	want := `{"issuer":"http://127.0.0.1:1","authorization_endpoint":"http://127.0.0.1:1/authorize","token_endpoint":"http://127.0.0.1:1/token",` +
		`"response_types_supported":["code"],"grant_types_supported":["authorization_code","refresh_token"],` +
		`"code_challenge_methods_supported":["S256"],"scopes_supported":["openid","email","offline_access","mail"]}`
	if res := s.do(t, "GET", "/.well-known/openid-configuration", ""); res.Status != 200 || res.Body != want {
		t.Errorf("got %+v", res)
	}
	if res := s.do(t, "GET", "/token", ""); res.Status != 404 || res.Body != `{"error":"not_found"}` {
		t.Errorf("got %+v", res)
	}
}

func TestBadAuthorizationRequests(t *testing.T) {
	s, _ := newStub("")
	for _, tt := range []struct{ name, value, why string }{
		{"client_id", "other", "unknown client"},
		{"client_id", "-", "unknown client"},
		{"redirect_uri", "-", "redirect_uri"},
		{"redirect_uri", "app:/cb", "redirect_uri"},
		{"response_type", "token", "response_type"},
		{"code_challenge_method", "plain", "PKCE S256 is required"},
		{"code_challenge", challenge[1:], "PKCE S256 is required"},
	} {
		page := "<!doctype html><p>Invalid request: " + tt.why + "</p>"
		if to, err := s.Approve(request(tt.name, tt.value), "ana@x", true); err == nil || err.Error() != page || to != "" {
			t.Errorf("%s=%s: %q, %v", tt.name, tt.value, to, err)
		}
		if res := s.do(t, "GET", strings.TrimPrefix(request(tt.name, tt.value), issuer), ""); res.Status != 400 || res.Body != page || len(res.Header) != 1 {
			t.Errorf("%s=%s: %+v", tt.name, tt.value, res)
		}
	}
	if len(s.pending) != 0 {
		t.Error("bad requests are not kept")
	}
	_, err := s.Approve(request(), "<eve>@x", true)
	if err == nil || !strings.Contains(err.Error(), `<p role="alert">Unknown account.</p>`) || !strings.Contains(err.Error(), `value="&lt;eve&gt;@x"`) {
		t.Errorf("an unknown account: %v", err)
	}
}

func TestSignInPage(t *testing.T) {
	s, _ := newStub("")
	page := s.do(t, "GET", strings.TrimPrefix(request("login_hint", `"ana"@x`), issuer), "")
	_, rest, _ := strings.Cut(page.Body, `name="request" value="`)
	id, _, _ := strings.Cut(rest, `"`)
	want := `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Test sign-in</title></head><body>
<h1>LowMail test sign-in</h1>
<form method="post" action="/authorize">
<input type="hidden" name="request" value="` + id + `">
<label>E-mail <input name="email" value="&quot;ana&quot;@x"></label>
<label><input type="checkbox" name="mail" value="on" checked> Read and send mail</label>
<button name="decision" value="allow">Allow</button>
<button name="decision" value="deny">Deny</button>
</form></body></html>`
	if page.Status != 200 || len(id) != 32 || page.Body != want {
		t.Errorf("got %+v", page)
	}
	res := s.do(t, "POST", "/authorize", "request="+id+"&decision=deny&email=ana%40x")
	if res.Status != 302 || len(res.Header) != 2 || res.Header[1] != "Location: "+redirect+"?error=access_denied&state=s%26t" {
		t.Errorf("got %+v", res)
	}
	// An answer counts once.
	res = s.do(t, "POST", "/authorize", "request="+id+"&decision=allow&email=ana%40x")
	if res.Status != 400 || res.Body != "<!doctype html><p>This sign-in expired. Start again.</p>" {
		t.Errorf("got %+v", res)
	}
	// A client without a state gets none back.
	if to, err := s.Approve(request("state", "-", "redirect_uri", redirect+"?a=1"), " ANA@x ", true); err != nil ||
		!strings.HasPrefix(to, redirect+"?a=1&code=code-") || strings.Contains(to, "state") {
		t.Errorf("got %s, %v", to, err)
	}
}

func TestTokens(t *testing.T) {
	s, store := newStub("")
	s.SetLifetime(90 * time.Second)
	res := s.exchange(t)
	var got tokenResponse
	if err := json.Unmarshal([]byte(res.Body), &got); err != nil || res.Status != 200 {
		t.Fatalf("%+v: %v", res, err)
	}
	if got.TokenType != "Bearer" || got.ExpiresIn != 90 || got.Scope != "openid mail" || !strings.HasPrefix(got.RefreshToken, "rt-") {
		t.Errorf("got %+v", got)
	}
	parts := strings.Split(got.IDToken, ".")
	if len(parts) != 3 || parts[0] != "eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0" || parts[2] != "" {
		t.Fatalf("ID token %q", got.IDToken)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var id claims
	if err := json.Unmarshal(raw, &id); err != nil {
		t.Fatal(err)
	}
	if id != (claims{issuer, "lowmail-test", "ana@x", "ana@x", true, id.IssuedAt, id.IssuedAt + 3600, `n"1`}) || time.Since(time.Unix(id.IssuedAt, 0)) > time.Minute {
		t.Errorf("claims %+v", id)
	}
	if login, refusal := store.AuthenticateBearer("ANA@x", got.AccessToken); login != "ana@x" || refusal != "" {
		t.Errorf("the access token: %q, %q", login, refusal)
	}

	// A refresh token has the grant of the first and counts once.
	form := "grant_type=refresh_token&client_id=lowmail-test&refresh_token=" + got.RefreshToken
	res = s.do(t, "POST", "/token", form)
	var next tokenResponse
	if err := json.Unmarshal([]byte(res.Body), &next); err != nil || next.Scope != got.Scope || next.IDToken != "" || next.RefreshToken == got.RefreshToken {
		t.Errorf("%+v: %v", res, err)
	}
	const invalid = `{"error":"invalid_grant","error_description":"stub: invalid_grant"}`
	if res := s.do(t, "POST", "/token", form); res.Status != 400 || res.Body != invalid {
		t.Errorf("got %+v", res)
	}
	if res := s.do(t, "POST", "/token", "client_id=lowmail-test"); res.Status != 400 ||
		res.Body != `{"error":"unsupported_grant_type","error_description":"stub: unsupported_grant_type"}` {
		t.Errorf("got %+v", res)
	}
	if res := s.do(t, "POST", "/token", "client_id=x"); res.Status != 401 || res.Body != `{"error":"invalid_client"}` {
		t.Errorf("got %+v", res)
	}
	if s.TokenRequests() != 5 {
		t.Errorf("%d requests", s.TokenRequests())
	}

	s.Revoke("Ana@X")
	if _, refusal := store.AuthenticateBearer("ana@x", next.AccessToken); refusal != mailstore.InvalidToken {
		t.Errorf("after the revocation: %q", refusal)
	}
	if res := s.do(t, "POST", "/token", "grant_type=refresh_token&client_id=lowmail-test&refresh_token="+next.RefreshToken); res.Body != invalid {
		t.Errorf("got %+v", res)
	}
}

func TestCodesAreChecked(t *testing.T) {
	s, _ := newStub("s3cret")
	for _, tt := range []struct {
		form []string
		want int
	}{
		{[]string{"client_secret", "s3cret"}, 200},
		{nil, 401},
		{[]string{"client_secret", "other"}, 401},
		{[]string{"client_secret", "s3cret", "redirect_uri", redirect + "/"}, 400},
		{[]string{"client_secret", "s3cret", "code_verifier", challenge}, 400},
		{[]string{"client_secret", "s3cret", "code_verifier", ""}, 400},
		{[]string{"client_secret", "s3cret", "code", "code-1"}, 400},
	} {
		if res := s.exchange(t, tt.form...); res.Status != tt.want {
			t.Errorf("%q: %+v", tt.form, res)
		}
	}
}

func TestLifetimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, store := newStub("")
		token := s.IssueAccess("ANA@x", time.Minute, false)
		if _, refusal := store.AuthenticateBearer("ana@x", token); refusal != mailstore.InsufficientScope {
			t.Errorf("without the mail scope: %q", refusal)
		}
		time.Sleep(time.Minute)
		if _, refusal := store.AuthenticateBearer("ana@x", token); refusal != mailstore.InvalidToken {
			t.Errorf("after its lifetime: %q", refusal)
		}
		start := func() string {
			id, err := s.start(parseForm(strings.TrimPrefix(request(), issuer+"/authorize?")))
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		late := start()
		to, _ := s.decide(start(), "ana@x", true, true)
		code := parseForm(to[strings.Index(to, "?")+1:])["code"]
		time.Sleep(codeLifetime - time.Second)
		inTime := start()
		time.Sleep(time.Second)
		if to, _ := s.decide(late, "ana@x", true, true); to != "" {
			t.Error("the sign-in was too late")
		}
		if res := s.trade(t, code); res.Status != 400 {
			t.Errorf("the code was too old: %+v", res)
		}
		if to, _ := s.decide(inTime, "ana@x", true, true); to == "" {
			t.Error("the sign-in was in time")
		}
		// A new request sweeps out the old ones.
		start()
		time.Sleep(codeLifetime)
		if start(); len(s.pending) != 1 {
			t.Errorf("%d sign-ins are kept", len(s.pending))
		}
	})
}

package oauth

import (
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

// wantCode checks an error's kind and code.
func wantCode(t *testing.T, err error, kind apperr.Kind, code string) *apperr.Error {
	t.Helper()
	e, ok := err.(*apperr.Error)
	if !ok || e.Kind != kind || e.Code != code {
		t.Fatalf("got %#v, want kind %q and code %q", err, kind, code)
	}
	return e
}

func generic() Provider {
	return NewGeneric("Company", "client-1", "", Endpoints{
		AuthURL: "https://id.example.com/auth", TokenURL: "https://id.example.com/token", Issuer: "https://id.example.com",
	}, nil)
}

func TestAuthorizationRequestCarriesPKCEStateAndNonce(t *testing.T) {
	p := NewGoogle(" abc.apps.googleusercontent.com ", "not-secret")
	r, err := NewAuthRequest(p, "http://127.0.0.1:5555/", " ana@gmail.com ")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(r.URL)
	if err != nil || u.Host != "accounts.google.com" {
		t.Fatal(r.URL, err)
	}
	q := u.Query()
	for name, want := range map[string]string{
		"response_type": "code", "client_id": "abc.apps.googleusercontent.com", "redirect_uri": "http://127.0.0.1:5555/",
		"code_challenge_method": "S256", "code_challenge": challenge(r.Verifier), "state": r.State, "nonce": r.Nonce,
		"login_hint": "ana@gmail.com", "access_type": "offline", "prompt": "consent", "scope": "openid email " + GoogleMailScope,
	} {
		if got := q.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	// Neither the verifier nor the secret is in the URL.
	if strings.Contains(r.URL, r.Verifier) || strings.Contains(r.URL, "not-secret") {
		t.Error(r.URL)
	}
	// Each request is new.
	other, err := NewAuthRequest(p, "http://127.0.0.1:5555/", "")
	if err != nil || other.State == r.State || other.Verifier == r.Verifier || other.Nonce == r.Nonce || strings.Contains(other.URL, "login_hint") {
		t.Errorf("%+v %v", other, err)
	}

	// Parameters the endpoint already has stay; no nonce without OpenID.
	plain := generic()
	plain.AuthURL += "?realm=a%20b"
	plain.Scopes = []string{"mail"}
	if r, err = NewAuthRequest(plain, "https://mail.example.com/cb", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.URL, "https://id.example.com/auth?realm=a%20b&response_type=code&") || strings.Contains(r.URL, "nonce") {
		t.Error(r.URL)
	}
	if _, err = NewAuthRequest(Provider{ClientID: "x", AuthURL: "http://id.example.com/"}, "", ""); err == nil {
		t.Error("plain http accepted")
	}
}

func TestStateIsChecked(t *testing.T) {
	r, err := NewAuthRequest(generic(), "https://mail.example.com/api/oauth/callback", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CheckState(r.State); err != nil {
		t.Error(err)
	}
	for _, state := range []string{"forged", "", r.State + "x"} {
		wantCode(t, r.CheckState(state), apperr.Auth, CodeState)
	}
	if (&AuthRequest{}).CheckState("") == nil {
		t.Error("an empty state never matches")
	}
}

func TestPrintedValuesHideSecrets(t *testing.T) {
	p := NewMicrosoft("cid", "s3cret", "")
	r, err := NewAuthRequest(p, "http://127.0.0.1:1/", "")
	if err != nil {
		t.Fatal(err)
	}
	g := Grant{AccessToken: "at-123", RefreshToken: "rt-456", IDToken: "id-789"}
	source := NewTokenSource(p, "rt-456", &g, nil)
	secrets := []string{"s3cret", r.Verifier, r.State, r.Nonce, "at-123", "rt-456", "id-789", "hunter2"}
	for _, v := range []any{
		p, &p, *r, r, g, &g, source, WithPassword("hunter2"), WithTokens(source), Secret{Value: "hunter2"}, []Grant{g},
		struct{ G Grant }{g},
	} {
		shown := []string{fmt.Sprint(v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", v)}
		// Nor in JSON.
		if b, err := json.Marshal(v); err == nil {
			shown = append(shown, string(b))
		}
		for _, text := range shown {
			for _, secret := range secrets {
				if strings.Contains(text, secret) {
					t.Errorf("%T shows %s", v, secret)
				}
			}
		}
	}
}

func TestEndpointsMustBeHTTPSExceptOnThisMachine(t *testing.T) {
	for _, address := range []string{
		"https://id.example.com/token", "http://127.0.0.1:8080/token", "http://localhost/token", "http://LOCALHOST/token", "http://[::1]:9/token",
	} {
		if _, err := CheckEndpoint(address); err != nil {
			t.Error(address, err)
		}
	}
	for address, message := range map[string]string{
		"http://id.example.com/token":          "OAuth provider addresses must start with https://.",
		"http://localhost.example.com/token":   "OAuth provider addresses must start with https://.",
		"ftp://id.example.com":                 "OAuth provider addresses must start with https://.",
		"https://user:pw@id.example.com/token": "Invalid OAuth provider address.",
		"https://":                             "Invalid OAuth provider address.",
		"id.example.com":                       "Invalid OAuth provider address.",
	} {
		_, err := CheckEndpoint(address)
		if e := wantCode(t, err, apperr.Invalid, ""); e.Message != message || e.Detail != address {
			t.Errorf("%s: %+v", address, e)
		}
	}
	if u, _ := CheckEndpoint("\u00a0https://Mail.Example.com "); u.String() != "https://mail.example.com/" {
		t.Error(u)
	}
	p := generic()
	if err := p.Validate(); err != nil {
		t.Error(err)
	}
	p.ClientID = " "
	if p.Validate() == nil {
		t.Error("no client id")
	}
	p = generic()
	p.TokenURL = ""
	if p.Validate() == nil {
		t.Error("no token endpoint")
	}
}

func TestPresets(t *testing.T) {
	p := NewMicrosoft("cid", "", "contoso.onmicrosoft.com")
	if p.AuthURL != "https://login.microsoftonline.com/contoso.onmicrosoft.com/oauth2/v2.0/authorize" || !slices.Contains(p.Scopes, "offline_access") {
		t.Errorf("%+v", p)
	}
	if p = NewMicrosoft("cid", "", " "); p.TokenURL != "https://login.microsoftonline.com/common/oauth2/v2.0/token" {
		t.Error(p.TokenURL)
	}
	if p = NewGeneric(" ", " cid ", "", Endpoints{}, []string{"mail"}); p.Name != "OpenID" || p.ClientID != "cid" || len(p.Scopes) != 1 {
		t.Errorf("%+v", p)
	}
	got, ok := MailServers(Microsoft, " Ana@Contoso.com")
	want := model.AccountConfig{
		Email: "ana@contoso.com", Username: "ana@contoso.com", SMTPAuth: true,
		IMAP: model.Endpoint{Host: "outlook.office365.com", Port: 993, Security: model.SecurityTLS},
		SMTP: model.Endpoint{Host: "smtp.office365.com", Port: 587, Security: model.SecurityStartTLS},
	}
	if !ok || got != want {
		t.Errorf("%+v", got)
	}
	if got, ok := MailServers(Google, "É\u212AA@gmail.com"); !ok || got.Email != "É\u212Aa@gmail.com" || got.IMAP.Host != "imap.gmail.com" || got.SMTP.Port != 465 {
		t.Errorf("%+v", got)
	}
	if _, ok := MailServers(Generic, "a@b.c"); ok {
		t.Error("generic providers have no known servers")
	}
}

func TestKinds(t *testing.T) {
	for text, want := range map[string]Kind{"Gmail": Google, "google": Google, "office365": Microsoft, " M365 ": Microsoft, "oidc": Generic, "yahoo": ""} {
		if got, ok := ParseKind(text); got != want || ok != (want != "") {
			t.Errorf("%q: %q %v", text, got, ok)
		}
	}
	var k Kind
	if err := json.Unmarshal([]byte(`"microsoft"`), &k); err != nil || k != Microsoft {
		t.Error(k, err)
	}
	if json.Unmarshal([]byte(`"yahoo"`), &k) == nil {
		t.Error("unknown kinds are refused")
	}
	if b, err := json.Marshal(Google); string(b) != `"google"` || err != nil {
		t.Errorf("%s %v", b, err)
	}
}

func TestGrantsAreParsedAndScopesChecked(t *testing.T) {
	g, err := parseGrant([]byte(`{"access_token":"at","token_type":"Bearer","expires_in":"1800","refresh_token":"rt","scope":"openid https://mail.google.com/"}`))
	if err != nil || g != (Grant{AccessToken: "at", RefreshToken: "rt", ExpiresIn: 30 * time.Minute, Scope: "openid https://mail.google.com/"}) {
		t.Fatalf("%q %v", g.AccessToken, err)
	}
	google := NewGoogle("cid", "")
	if err := g.CheckScopes(google); err != nil {
		t.Error(err)
	}
	narrow := g
	narrow.Scope = "openid email"
	if e := wantCode(t, narrow.CheckScopes(google), apperr.Auth, CodeScope); e.Detail != GoogleMailScope {
		t.Error(e.Detail)
	}
	narrow.Scope = "" // Not in the answer: nothing to check.
	if err := narrow.CheckScopes(google); err != nil {
		t.Error(err)
	}
	for body, message := range map[string]string{
		`{"token_type":"Bearer"}`: "The provider sent no access token.",
		`{"access_token":""}`:     "The provider sent no access token.",
		`{"access_token":7}`:      "The provider sent no access token.",
		`[]`:                      "The provider sent no access token.",
		`{"access_token":"x","token_type":"mac"}`: "The provider sent a token of an unknown type.",
		`<html>`: "The provider's token answer is not valid JSON.",
		``:       "The provider's token answer is not valid JSON.",
	} {
		_, err := parseGrant([]byte(body))
		if e := wantCode(t, err, apperr.Server, CodeFailed); e.Message != message {
			t.Errorf("%s: %s", body, e.Message)
		}
	}
	for expires, want := range map[string]time.Duration{
		`60`: time.Minute, `"60"`: time.Minute, `0`: 0, `null`: time.Hour, `-5`: time.Hour, `1.5`: time.Hour, `"soon"`: time.Hour, `{}`: time.Hour,
		`18446744073709551615`: maxLifetime,
	} {
		g, err := parseGrant([]byte(`{"access_token":"x","access_token":"y","expires_in":` + expires + `}`))
		if err != nil || g.ExpiresIn != want || g.AccessToken != "y" {
			t.Errorf("%s: %v %v", expires, g.ExpiresIn, err)
		}
	}
	if g, _ := parseGrant([]byte(`{"access_token":"x"}`)); g.ExpiresIn != defaultLifetime {
		t.Error(g.ExpiresIn)
	}
}

func jwt(claims map[string]any) string {
	encode := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	return encode(map[string]string{"alg": "RS256"}) + "." + encode(claims) + ".sig"
}

func TestIDTokensGiveTheAddress(t *testing.T) {
	p := generic()
	expires := time.Now().Add(10 * time.Minute).Unix()
	good := map[string]any{
		"iss": "https://id.example.com", "aud": "client-1", "exp": expires, "nonce": "n1", "email": "Ana@Example.com", "name": "Ana",
	}
	who, err := ReadIDToken(p, jwt(good), "n1")
	if err != nil || who.Email != "ana@example.com" || who.Name == nil || *who.Name != "Ana" {
		t.Fatalf("%+v %v", who, err)
	}
	with := func(key string, value any) (SignedIn, error) {
		claims := maps.Clone(good)
		claims[key] = value
		return ReadIDToken(p, jwt(claims), "n1")
	}
	for _, ok := range []struct {
		key   string
		value any
	}{
		{"aud", []string{"other", "client-1"}}, {"iss", "https://id.example.com/"}, {"email_verified", true},
		{"exp", time.Now().Add(-time.Minute).Unix()},
	} {
		if _, err := with(ok.key, ok.value); err != nil {
			t.Error(ok, err)
		}
	}
	// The Kelvin sign is no "k": this is not mike@example.com.
	if who, err := with("email", "Mi\u212Ae@Example.com"); err != nil || who.Email != "mi\u212Ae@example.com" {
		t.Errorf("%+v %v", who, err)
	}
	if who, err := with("name", " "); err != nil || who.Name != nil {
		t.Error("a blank name is none")
	}
	for _, c := range []struct {
		key    string
		value  any
		detail string
	}{
		{"aud", "someone-else", "audience"}, {"aud", []any{"other", 1}, "audience"}, {"aud", nil, "audience"},
		{"exp", 1000, "expired"}, {"exp", "tomorrow", "expired"}, {"exp", nil, "expired"},
		{"nonce", "n2", "nonce"}, {"nonce", nil, "nonce"}, {"iss", "https://evil.example.com", "issuer"},
	} {
		_, err := with(c.key, c.value)
		if e := wantCode(t, err, apperr.Auth, CodeFailed); e.Detail != c.detail {
			t.Errorf("%v: %s", c, e.Detail)
		}
	}
	for key, value := range map[string]any{"email": "not an address", "email_verified": false} {
		_, err := with(key, value)
		wantCode(t, err, apperr.Auth, CodeNoEmail)
	}
	_, err = with("email_verified", "false")
	wantCode(t, err, apperr.Auth, CodeNoEmail)
	for token, detail := range map[string]string{"garbage": "not a JWT", "": "not a JWT", "a.!.c": "payload", "a.YQ.c": "payload JSON", "a.W10.c": "audience"} {
		_, err := ReadIDToken(p, token, "n1")
		if e := wantCode(t, err, apperr.Auth, CodeFailed); e.Detail != detail {
			t.Errorf("%q: %s", token, e.Detail)
		}
	}
	// A nonce that was never made proves nothing.
	noNonce := maps.Clone(good)
	delete(noNonce, "nonce")
	if _, err := ReadIDToken(p, jwt(noNonce), ""); err == nil {
		t.Error("accepted without a nonce")
	}

	// Microsoft: any tenant's issuer, and the user name when there is no
	// email.
	ms := NewMicrosoft("client-1", "", "common")
	who, err = ReadIDToken(ms, jwt(map[string]any{
		"iss": "https://login.microsoftonline.com/9188040d-6c67-4c5b-b112-36a304b66dad/v2.0", "aud": "client-1", "exp": expires, "nonce": "n",
		"preferred_username": "bo@contoso.com",
	}), "n")
	if err != nil || who.Email != "bo@contoso.com" {
		t.Error(who, err)
	}
	google := NewGoogle("client-1", "")
	claims := map[string]any{"iss": "https://login.microsoftonline.com/x/v2.0", "aud": "client-1", "exp": expires, "nonce": "n", "email": "a@gmail.com"}
	if _, err := ReadIDToken(google, jwt(claims), "n"); err == nil {
		t.Error("a Microsoft token for Google")
	}
	for _, issuer := range []string{"https://accounts.google.com", "accounts.google.com"} {
		claims["iss"] = issuer
		if _, err := ReadIDToken(google, jwt(claims), "n"); err != nil {
			t.Error(issuer, err)
		}
	}
}

func TestProviderErrorsAtTheRedirect(t *testing.T) {
	if e := wantCode(t, AuthorizationError("access_denied", "The user said no"), apperr.Auth, CodeDenied); e.Detail != "access_denied: The user said no" {
		t.Error(e.Detail)
	}
	if e := wantCode(t, AuthorizationError("server_error", "bad\r\nthing"), apperr.Auth, CodeFailed); e.Detail != "server_error: badthing" {
		t.Error(e.Detail)
	}
	if e := wantCode(t, AuthorizationError("x", strings.Repeat("é", 1000)), apperr.Auth, CodeFailed); len([]rune(e.Detail)) != 300 {
		t.Error(len(e.Detail))
	}
}

func TestRefusalsExplainThemselves(t *testing.T) {
	e := wantCode(t, Refused("mail server", &SASLError{Status: "403"}, "AUTHENTICATE failed"), apperr.Auth, CodeScope)
	if e.Message != "The mail server says the sign-in lacks the mail permissions." || e.Detail != "AUTHENTICATE failed" {
		t.Errorf("%+v", e)
	}
	wantCode(t, Refused("mail server", nil, "[ALERT] Your account is not enabled for IMAP use."), apperr.Auth, CodeIMAPDisabled)
	e = wantCode(t, Refused("outgoing server", &SASLError{Status: "400"}, "Invalid credentials"), apperr.Auth, CodeRejected)
	if e.Message != "The outgoing server refused the sign-in token." {
		t.Error(e.Message)
	}
}

func TestPKCE(t *testing.T) {
	// Appendix B of RFC 7636.
	if got := challenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"); got != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Error(got)
	}
	a, b := newVerifier(), newVerifier()
	if a == b || len(a) != 43 || strings.Trim(a, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~") != "" || len(challenge(a)) != 43 {
		t.Error(a, b)
	}
	if !same("abc", "abc") || same("abc", "abd") || same("abc", "ab") || !same("", "") {
		t.Error("same")
	}
}

func TestSASL(t *testing.T) {
	if got := XOAuth2.InitialResponse("ana@example.com", "tok", "h", 1); string(got) != "user=ana@example.com\x01auth=Bearer tok\x01\x01" {
		t.Errorf("%q", got)
	}
	got := OAuthBearer.InitialResponse("a,b=c@example.com", "tok", "imap.example.com", 993)
	if string(got) != "n,a=a=2Cb=3Dc@example.com,\x01host=imap.example.com\x01port=993\x01auth=Bearer tok\x01\x01" {
		t.Errorf("%q", got)
	}
	if string(OAuthBearer.AfterError()) != "\x01" || len(XOAuth2.AfterError()) != 0 {
		t.Error("AfterError")
	}
	for _, c := range []struct {
		offered []string
		want    Mechanism
	}{
		{[]string{"PLAIN", "XOAUTH2", "OAUTHBEARER"}, OAuthBearer}, {[]string{"plain", "xoauth2"}, XOAuth2}, {[]string{"PLAIN", "LOGIN"}, ""}, {nil, ""},
	} {
		if got, ok := PickMechanism(c.offered); got != c.want || ok != (c.want != "") {
			t.Errorf("%q: %q %v", c.offered, got, ok)
		}
	}
	e := ParseSASLError([]byte(` {"status":"400","schemes":"Bearer","scope":"https://mail.google.com/"}` + "\r\n"))
	if e == nil || *e != (SASLError{"400", "https://mail.google.com/"}) || e.IsScope() {
		t.Errorf("%+v", e)
	}
	if e := ParseSASLError([]byte(`{"status":"Insufficient_Scope"}`)); e == nil || !e.IsScope() {
		t.Errorf("%+v", e)
	}
	for _, text := range []string{"not json", "", "[]", `{"status":400}`, "\xff"} {
		if e := ParseSASLError([]byte(text)); e != nil {
			t.Errorf("%q: %+v", text, e)
		}
	}
}

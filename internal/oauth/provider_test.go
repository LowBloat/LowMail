package oauth

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// stub is a small authorization server: one-time codes, PKCE, rotating
// refresh tokens.
type stub struct {
	*httptest.Server
	mu        sync.Mutex
	challenge map[string]string // of each code not used yet
	refresh   string            // the valid refresh token
	issued    int
	requests  int
	// answer replaces the token endpoint's.
	answer func(w http.ResponseWriter)
	// hold keeps the token endpoint waiting until it closes.
	hold chan struct{}
}

const secret = "stub-secret"

func newStub(t *testing.T) *stub {
	s := &stub{challenge: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["User-Agent"]; ok || r.Header.Get("Accept") != "application/json" {
			t.Errorf("headers %q", r.Header)
		}
		writeJSON(w, 200, map[string]string{"issuer": s.URL, "authorization_endpoint": s.URL + "/authorize", "token_endpoint": s.URL + "/token"})
	})
	mux.HandleFunc("POST /token", s.token)
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.MarshalWrite(w, v)
}

func (s *stub) token(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests++
	hold, answer := s.hold, s.answer
	s.mu.Unlock()
	if hold != nil {
		<-hold
	}
	if answer != nil {
		answer(w)
		return
	}
	refuse := func(code string) { writeJSON(w, 400, map[string]string{"error": code, "error_description": "no\nway"}) }
	if r.FormValue("client_id") != "lowmail-test" || r.FormValue("client_secret") != secret {
		refuse("invalid_client")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.FormValue("grant_type") {
	case "authorization_code":
		want, ok := s.challenge[r.FormValue("code")]
		delete(s.challenge, r.FormValue("code"))
		if !ok || challenge(r.FormValue("code_verifier")) != want || r.FormValue("redirect_uri") != "http://127.0.0.1:9/" {
			refuse("invalid_grant")
			return
		}
	case "refresh_token":
		if s.refresh == "" || r.FormValue("refresh_token") != s.refresh {
			refuse("invalid_grant")
			return
		}
	default:
		refuse("unsupported_grant_type")
		return
	}
	s.issued++
	s.refresh = fmt.Sprint("rt-", s.issued)
	writeJSON(w, 200, map[string]any{
		"access_token": fmt.Sprint("at-", s.issued), "token_type": "Bearer", "expires_in": 3600, "refresh_token": s.refresh, "scope": "openid mail",
	})
}

func (s *stub) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *stub) tokenRequests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

func (s *stub) provider(t *testing.T) Provider {
	t.Helper()
	endpoints, err := Discover(t.Context(), s.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	p := NewGeneric("Stub", "lowmail-test", secret, endpoints, []string{"openid", "email", "mail"})
	p.MailScopes = []string{"mail"}
	return p
}

// signIn approves a request as the user would in the browser.
func (s *stub) signIn(t *testing.T, p Provider) Grant {
	t.Helper()
	request, err := NewAuthRequest(p, "http://127.0.0.1:9/", "alice@lowmail.test")
	if err != nil {
		t.Fatal(err)
	}
	s.set(func() { s.challenge["the code"] = challenge(request.Verifier) })
	grant, err := ExchangeCode(t.Context(), p, request, "the code")
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.CheckScopes(p); err != nil {
		t.Fatal(err)
	}
	// A code works once.
	_, err = ExchangeCode(t.Context(), p, request, "the code")
	if e := wantCode(t, err, apperr.Auth, CodeState); e.Message != "The sign-in code was refused. Try again." || e.Detail != "invalid_grant: noway" {
		t.Errorf("%+v", e)
	}
	return grant
}

func TestDiscoveryAndCodeExchange(t *testing.T) {
	s := newStub(t)
	p := s.provider(t)
	if p.AuthURL != s.URL+"/authorize" || p.TokenURL != s.URL+"/token" || p.Issuer != s.URL {
		t.Errorf("%+v", p)
	}
	if g := s.signIn(t, p); g.AccessToken != "at-1" || g.RefreshToken != "rt-1" || g.ExpiresIn != time.Hour {
		t.Errorf("%q %q %v", g.AccessToken, g.RefreshToken, g.ExpiresIn)
	}
}

func TestDiscoveryFailures(t *testing.T) {
	status, body, location := 200, "", ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if location != "" {
			w.Header().Set("Location", location)
		}
		w.WriteHeader(status)
		io.WriteString(w, strings.ReplaceAll(body, "URL", "http://"+r.Host))
	}))
	defer s.Close()
	for _, c := range []struct {
		status        int
		body          string
		kind          apperr.Kind
		message, code string
	}{
		{404, "", apperr.NotFound, "The OpenID provider's configuration was not found.", ""},
		{302, "", apperr.NotFound, "The OpenID provider's configuration was not found.", ""},
		{200, "<html>", apperr.Server, "The OpenID configuration is not valid JSON.", ""},
		{200, `{"issuer":"https://evil.example.com"}`, apperr.Server, "The OpenID configuration belongs to another issuer.", ""},
		{200, `{}`, apperr.Server, "The OpenID configuration belongs to another issuer.", ""},
		{200, `{"issuer":"URL"}`, apperr.Server, "The provider has no authorization endpoint.", ""},
		{200, `{"issuer":"URL","authorization_endpoint":"URL/a"}`, apperr.Server, "The provider has no token endpoint.", ""},
		{200, `{"issuer":"URL","authorization_endpoint":"http://id.example.com/a","token_endpoint":"URL/t"}`, apperr.Invalid, "OAuth provider addresses must start with https://.", ""},
		{200, `{"x":"` + strings.Repeat("x", maxBody) + `"}`, apperr.Server, "The sign-in provider's answer is too large.", CodeFailed},
	} {
		status, body, location = c.status, c.body, ""
		if status == 302 {
			location = "/elsewhere"
		}
		_, err := Discover(t.Context(), s.URL)
		if e := wantCode(t, err, c.kind, c.code); e.Message != c.message {
			t.Errorf("%.60s: %s", c.body, e.Message)
		}
	}
	if _, err := Discover(t.Context(), "http://id.example.com"); !apperr.Is(err, apperr.Invalid) {
		t.Error(err)
	}
	s.Close()
	_, err := Discover(t.Context(), s.URL)
	if e := wantCode(t, err, apperr.Network, ""); e.Message != "Could not reach the sign-in provider." {
		t.Error(e.Message)
	}
}

func TestTokenEndpointErrors(t *testing.T) {
	s := newStub(t)
	p := s.provider(t)
	for _, c := range []struct {
		status       int
		body         string
		kind         apperr.Kind
		code, detail string
	}{
		{400, `{"error":"invalid_grant"}`, apperr.Auth, CodeRevoked, "invalid_grant: "},
		{400, `{"error":"invalid_scope","error_description":"mail"}`, apperr.Auth, CodeScope, "invalid_scope: mail"},
		{401, `{"error":"invalid_client"}`, apperr.Auth, CodeFailed, "invalid_client: "},
		{403, `denied`, apperr.Auth, CodeFailed, "HTTP 403 Forbidden"},
		{503, ``, apperr.Network, "", "HTTP 503 Service Unavailable"},
		{200, `{"access_token":""}`, apperr.Server, CodeFailed, ""},
	} {
		s.set(func() { s.answer = func(w http.ResponseWriter) { w.WriteHeader(c.status); io.WriteString(w, c.body) } })
		_, err := refresh(t.Context(), p, "rt")
		if e := wantCode(t, err, c.kind, c.code); e.Detail != c.detail {
			t.Errorf("%d %s: %q", c.status, c.body, e.Detail)
		}
	}
}

func TestRefreshesOnceForEveryoneAndHandsOverRotatedTokens(t *testing.T) {
	s := newStub(t)
	p := s.provider(t)
	grant := s.signIn(t, p)
	// An access token about to expire is refreshed before use.
	nearly := grant
	nearly.ExpiresIn = 30 * time.Second
	var rotated []string
	source := NewTokenSource(p, grant.RefreshToken, &nearly, func(token string) { rotated = append(rotated, token) })
	before := s.tokenRequests()
	hold := make(chan struct{})
	s.set(func() { s.hold = hold })
	// One caller gives up while waiting; the others get the result.
	impatient, cancel := context.WithCancel(t.Context())
	gone := make(chan error)
	go func() { _, err := source.AccessToken(impatient); gone <- err }()
	for s.tokenRequests() == before {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-gone; !apperr.Is(err, apperr.Network) {
		t.Errorf("a cancelled caller: %v", err)
	}
	tokens := make(chan string, 5)
	for range cap(tokens) {
		go func() {
			token, err := source.AccessToken(t.Context())
			if err != nil {
				t.Error(err)
			}
			tokens <- token
		}()
	}
	close(hold)
	for range cap(tokens) {
		if token := <-tokens; token != "at-2" {
			t.Errorf("got %q", token)
		}
	}
	if n := s.tokenRequests() - before; n != 1 {
		t.Errorf("%d refreshes for six callers", n)
	}
	// The stub rotates refresh tokens: the new one was handed over.
	if !slices.Equal(rotated, []string{"rt-2"}) {
		t.Errorf("rotated %q", rotated)
	}
	// Still fresh: no request. Refused by a server: one with the new
	// refresh token; an old token means nothing.
	for _, c := range []struct {
		refused, want string
	}{{"", "at-2"}, {"at-1", "at-2"}, {"at-2", "at-3"}} {
		source.Invalidate(c.refused)
		if token, err := source.AccessToken(t.Context()); token != c.want || err != nil {
			t.Errorf("after %q was refused: %q %v", c.refused, token, err)
		}
	}
	if len(rotated) != 2 || s.tokenRequests()-before != 2 {
		t.Errorf("rotated %q, %d requests", rotated, s.tokenRequests()-before)
	}
	// Access revoked at the provider; the failure is not remembered.
	s.set(func() { s.refresh = "" })
	source.Invalidate("at-3")
	for range 2 {
		_, err := source.AccessToken(t.Context())
		if e := wantCode(t, err, apperr.Auth, CodeRevoked); e.Message != "The sign-in expired or access was revoked. Sign in again." {
			t.Error(e.Message)
		}
	}
	s.set(func() { s.refresh = "rt-3" })
	if token, err := source.AccessToken(t.Context()); token != "at-4" || err != nil {
		t.Errorf("%q %v", token, err)
	}
}

func TestWithoutRefreshToken(t *testing.T) {
	source := NewTokenSource(generic(), "", &Grant{AccessToken: "at", ExpiresIn: time.Hour}, nil)
	if token, err := source.AccessToken(t.Context()); token != "at" || err != nil {
		t.Error(token, err)
	}
	source.Invalidate("at")
	_, err := source.AccessToken(t.Context())
	if e := wantCode(t, err, apperr.Auth, CodeRevoked); e.Message != "The sign-in expired. Sign in again." {
		t.Error(e.Message)
	}
	_, err = NewTokenSource(generic(), "", nil, nil).AccessToken(t.Context())
	wantCode(t, err, apperr.Auth, CodeRevoked)
}

func TestARefusedTokenIsRefreshedAndTriedOnceMore(t *testing.T) {
	s := newStub(t)
	p := s.provider(t)
	grant := s.signIn(t, p)
	// The provider thinks the token is valid for an hour, the server does
	// not know it (revoked early, say).
	stale := Grant{AccessToken: "at-unknown", ExpiresIn: time.Hour}
	credentials := WithTokens(NewTokenSource(p, grant.RefreshToken, &stale, nil))
	var used []string
	signIn := func(c Credentials, server func(token string) error) (string, error) {
		used = nil
		return SignIn(t.Context(), c, func(_ context.Context, secret Secret) (string, error) {
			used = append(used, secret.Value)
			return "session", server(secret.Value)
		})
	}
	session, err := signIn(credentials, func(token string) error {
		if token != "at-2" {
			return Refused("mail server", nil, "Invalid credentials")
		}
		return nil
	})
	if session != "session" || err != nil || !slices.Equal(used, []string{"at-unknown", "at-2"}) {
		t.Errorf("%q %v, used %q", session, err, used)
	}
	// Refused again: once is enough.
	_, err = signIn(credentials, func(string) error { return Refused("mail server", nil, "no") })
	wantCode(t, err, apperr.Auth, CodeRejected)
	if !slices.Equal(used, []string{"at-2", "at-3"}) {
		t.Errorf("used %q", used)
	}
	// Not worth a refresh: the permission is missing, not the token.
	before := s.tokenRequests()
	_, err = signIn(credentials, func(string) error { return Refused("mail server", &SASLError{Status: "403"}, "no") })
	wantCode(t, err, apperr.Auth, CodeScope)
	if len(used) != 1 || s.tokenRequests() != before {
		t.Errorf("used %q", used)
	}
	// The refresh after the refusal fails.
	s.set(func() { s.refresh = "" })
	_, err = signIn(credentials, func(string) error { return Refused("mail server", nil, "no") })
	wantCode(t, err, apperr.Auth, CodeRevoked)

	// Passwords are tried once.
	wrong := errors.New("wrong")
	_, err = signIn(WithPassword("hunter2"), func(string) error { return wrong })
	if err != wrong || !slices.Equal(used, []string{"hunter2"}) {
		t.Errorf("%v, used %q", err, used)
	}
	if WithPassword("hunter2").Password() != "hunter2" || WithPassword("x").TokenSource() != nil || credentials.Password() != "" || credentials.TokenSource() == nil {
		t.Error("credentials")
	}
}

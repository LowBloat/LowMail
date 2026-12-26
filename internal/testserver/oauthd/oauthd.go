// Package oauthd is a stub OAuth 2.0 and OpenID Connect authorization server
// for the tests and the demo: OpenID discovery, a sign-in page where the user
// says which account it is and allows or denies the access, with or without
// the mail scope, and a token endpoint for authorization codes with PKCE and
// for refresh tokens, which are good for one use. The access tokens it gives
// out are the ones that the mail protocols of the test server accept. It is
// plain HTTP on the loopback address, and nothing in it is secret.
package oauthd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/httpwire"
	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// MailScope lets a token sign in to the mail protocols.
const MailScope = "mail"

const (
	// codeLifetime is how long a started sign-in or a code can be used.
	codeLifetime = 10 * time.Minute
	maxBody      = 64 * 1024
)

// Config is the registration of the client.
type Config struct {
	// Port of the HTTP listener, 0 for a free one.
	Port     uint16
	ClientID string
	// ClientSecret has to come with every token request when it is not ""
	// (a confidential client).
	ClientSecret string
	// TokenLifetime is that of access tokens.
	TokenLifetime time.Duration
}

// DefaultConfig is a public client with tokens for an hour, on a free port.
func DefaultConfig() Config {
	return Config{ClientID: "lowmail-test", TokenLifetime: time.Hour}
}

// authorization is an authorization request that has been checked.
type authorization struct {
	// asked are the parameters of the request.
	asked   map[string]string
	created time.Time
}

func (a authorization) expired() bool { return time.Since(a.created) >= codeLifetime }

// grant is what the user has allowed.
type grant struct {
	user string
	// mail is set with the mail scope, which scope has too then.
	mail  bool
	scope string
}

// code is an authorization code that has not been used.
type code struct {
	authorization
	grant
}

// Stub is the server. Its access tokens are in the Bearers of the store.
type Stub struct {
	config Config
	issuer string
	store  *mailstore.Store

	// mu is never held together with the lock of the store.
	mu       sync.Mutex
	lifetime time.Duration
	// pending are the sign-ins shown on the page, by the id in its form.
	pending map[string]authorization
	codes   map[string]code
	refresh map[string]grant
	// tokenRequests counts the requests to the token endpoint.
	tokenRequests int
}

// New makes the server for an issuer, "http://127.0.0.1:<port>".
func New(config Config, issuer string, store *mailstore.Store) *Stub {
	return &Stub{
		config:   config,
		issuer:   issuer,
		store:    store,
		lifetime: config.TokenLifetime,
		pending:  map[string]authorization{},
		codes:    map[string]code{},
		refresh:  map[string]grant{},
	}
}

// Issuer is the URL of the server; its OpenID configuration is at
// <issuer>/.well-known/openid-configuration.
func (s *Stub) Issuer() string { return s.issuer }

// SetLifetime is for the access tokens given out from now on.
func (s *Stub) SetLifetime(lifetime time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lifetime = lifetime
}

// TokenRequests is how many requests the token endpoint has answered.
func (s *Stub) TokenRequests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokenRequests
}

// Revoke forgets every access and refresh token of a user, who has withdrawn
// the consent.
func (s *Stub) Revoke(user string) {
	s.mu.Lock()
	maps.DeleteFunc(s.refresh, func(_ string, g grant) bool { return wire.EqualFold(g.user, user) })
	s.mu.Unlock()

	state := s.store.Lock()
	defer s.store.Unlock()
	maps.DeleteFunc(state.Bearers, func(_ string, b mailstore.Bearer) bool { return wire.EqualFold(b.User, user) })
}

// IssueAccess is an access token as the token endpoint gives it out, with or
// without the mail scope.
func (s *Stub) IssueAccess(user string, lifetime time.Duration, mail bool) string {
	token := "at-" + random()
	state := s.store.Lock()
	defer s.store.Unlock()
	state.Bearers[token] = mailstore.Bearer{User: wire.Lower(user), Expires: time.Now().Add(lifetime), Mail: mail}
	return token
}

// Approve answers an authorization request as the sign-in page does when the
// user allows it, and returns the URL that the browser would go to, with the
// code. The error is the page shown for a request that is not valid.
func (s *Stub) Approve(authorizeURL, email string, mail bool) (redirect string, err error) {
	_, query, _ := strings.Cut(authorizeURL, "?")
	id, err := s.start(parseForm(query))
	if err != nil {
		return "", errors.New(invalidRequest(err).Body)
	}
	redirect, page := s.decide(id, email, true, mail)
	if redirect == "" {
		return "", errors.New(page.Body)
	}
	return redirect, nil
}

// Handle answers the one request of a connection. The caller closes conn,
// before Handle returns when the server shuts down (the context ends at the
// same time) and else after it.
func (s *Stub) Handle(_ context.Context, conn net.Conn) {
	req, err := httpwire.ReadRequest(wire.NewLineReader(conn), maxBody)
	if err != nil {
		return
	}
	res := s.respond(req)
	res.Header = append(res.Header, "Cache-Control: no-store", "Connection: close")
	// Nobody waits for an answer that cannot be sent.
	_ = res.Write(conn)
}

func (s *Stub) respond(req *httpwire.Request) httpwire.Response {
	switch req.Method + " " + req.Path {
	case "GET /.well-known/openid-configuration":
		return jsonResponse(http.StatusOK, s.discovery())
	case "GET /authorize":
		query := parseForm(req.Query)
		id, err := s.start(query)
		if err != nil {
			return invalidRequest(err)
		}
		return signInPage(id, query["login_hint"], "")
	case "POST /authorize":
		form := parseForm(req.Body)
		redirect, page := s.decide(form["request"], form["email"], form["decision"] == "allow", form["mail"] == "on")
		if redirect != "" {
			return httpwire.Response{Status: http.StatusFound, Header: []string{"Content-Type: text/plain", "Location: " + redirect}}
		}
		return page
	case "POST /token":
		return s.token(parseForm(req.Body))
	}
	return jsonResponse(http.StatusNotFound, tokenError{Error: "not_found"})
}

type configuration struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	ResponseTypes         []string `json:"response_types_supported"`
	GrantTypes            []string `json:"grant_types_supported"`
	ChallengeMethods      []string `json:"code_challenge_methods_supported"`
	Scopes                []string `json:"scopes_supported"`
}

func (s *Stub) discovery() configuration {
	return configuration{
		Issuer:                s.issuer,
		AuthorizationEndpoint: s.issuer + "/authorize",
		TokenEndpoint:         s.issuer + "/token",
		ResponseTypes:         []string{"code"},
		GrantTypes:            []string{"authorization_code", "refresh_token"},
		ChallengeMethods:      []string{"S256"},
		Scopes:                []string{"openid", "email", "offline_access", MailScope},
	}
}

// start checks an authorization request and keeps it for the page. The id is
// for the form. The error is for the page, because nobody is sent to an
// address that has not been checked.
func (s *Stub) start(query map[string]string) (id string, err error) {
	redirect := query["redirect_uri"]
	switch {
	case query["client_id"] != s.config.ClientID:
		return "", errors.New("unknown client")
	case !strings.HasPrefix(redirect, "http://") && !strings.HasPrefix(redirect, "https://"):
		return "", errors.New("redirect_uri")
	case query["response_type"] != "code":
		return "", errors.New("response_type")
	case query["code_challenge_method"] != "S256" || len(query["code_challenge"]) < 43:
		return "", errors.New("PKCE S256 is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.pending, func(_ string, a authorization) bool { return a.expired() })
	id = random()
	s.pending[id] = authorization{asked: query, created: time.Now()}
	return id, nil
}

// decide takes the answer of the user on the page: the browser goes to the
// redirect with a code or an error, or shows another page when it is "".
func (s *Stub) decide(id, email string, allow, mail bool) (redirect string, page httpwire.Response) {
	s.mu.Lock()
	request, ok := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if !ok || request.expired() {
		return "", htmlResponse(http.StatusBadRequest, "<!doctype html><p>This sign-in expired. Start again.</p>")
	}
	if !allow {
		return request.redirect("error", "access_denied"), httpwire.Response{}
	}
	email = wire.Lower(strings.TrimSpace(email))
	known := s.store.Lock().Account(email) != nil
	s.store.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if !known {
		id = random()
		s.pending[id] = request
		return "", signInPage(id, email, "Unknown account.")
	}
	value := "code-" + random()
	s.codes[value] = code{request, grant{user: email, mail: mail, scope: granted(request.asked["scope"], mail)}}
	return request.redirect("code", value), httpwire.Response{}
}

// redirect is the address of the client with the parameter, and with the state
// if the client has sent one.
func (a authorization) redirect(name, value string) string {
	params := []string{name, value}
	if state, ok := a.asked["state"]; ok {
		params = append(params, "state", state)
	}
	return withQuery(a.asked["redirect_uri"], params...)
}

// granted are the scopes asked for, without the mail scope if the user did not
// allow it.
func granted(asked string, mail bool) string {
	return strings.Join(slices.DeleteFunc(strings.Fields(asked), func(s string) bool { return !mail && s == MailScope }), " ")
}

type tokenError struct {
	Error       string `json:"error"`
	Description string `json:"error_description,omitzero"`
}

func refused(reason string) httpwire.Response {
	return jsonResponse(http.StatusBadRequest, tokenError{reason, "stub: " + reason})
}

func (s *Stub) token(form map[string]string) httpwire.Response {
	s.mu.Lock()
	s.tokenRequests++
	s.mu.Unlock()
	if form["client_id"] != s.config.ClientID || s.config.ClientSecret != "" && form["client_secret"] != s.config.ClientSecret {
		return jsonResponse(http.StatusUnauthorized, tokenError{Error: "invalid_client"})
	}
	switch form["grant_type"] {
	case "authorization_code":
		s.mu.Lock()
		c, ok := s.codes[form["code"]]
		delete(s.codes, form["code"])
		s.mu.Unlock()
		challenge := sha256.Sum256([]byte(form["code_verifier"]))
		if !ok || c.expired() || form["redirect_uri"] != c.asked["redirect_uri"] ||
			base64.RawURLEncoding.EncodeToString(challenge[:]) != c.asked["code_challenge"] {
			return refused("invalid_grant")
		}
		idToken := ""
		if slices.Contains(strings.Fields(c.scope), "openid") {
			idToken = s.idToken(c)
		}
		return s.tokens(c.grant, idToken)
	case "refresh_token":
		s.mu.Lock()
		g, ok := s.refresh[form["refresh_token"]]
		delete(s.refresh, form["refresh_token"])
		s.mu.Unlock()
		if !ok {
			return refused("invalid_grant")
		}
		return s.tokens(g, "")
	}
	return refused("unsupported_grant_type")
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	IDToken      string `json:"id_token,omitzero"`
}

func (s *Stub) tokens(g grant, idToken string) httpwire.Response {
	refresh := "rt-" + random()
	s.mu.Lock()
	lifetime := s.lifetime
	s.refresh[refresh] = g
	s.mu.Unlock()
	return jsonResponse(http.StatusOK, tokenResponse{
		AccessToken:  s.IssueAccess(g.user, lifetime, g.mail),
		TokenType:    "Bearer",
		ExpiresIn:    int64(lifetime / time.Second),
		RefreshToken: refresh,
		Scope:        g.scope,
		IDToken:      idToken,
	})
}

type claims struct {
	Issuer        string `json:"iss"`
	Audience      string `json:"aud"`
	Subject       string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	IssuedAt      int64  `json:"iat"`
	Expires       int64  `json:"exp"`
	Nonce         string `json:"nonce,omitzero"`
}

// idToken has no signature ("alg": "none"): the client takes it straight from
// the token endpoint.
func (s *Stub) idToken(c code) string {
	now := time.Now().Unix()
	body := marshal(claims{
		Issuer:        s.issuer,
		Audience:      s.config.ClientID,
		Subject:       c.user,
		Email:         c.user,
		EmailVerified: true,
		IssuedAt:      now,
		Expires:       now + 3600,
		Nonce:         c.asked["nonce"],
	})
	encode := base64.RawURLEncoding.EncodeToString
	return encode([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + encode([]byte(body)) + "."
}

func invalidRequest(err error) httpwire.Response {
	return htmlResponse(http.StatusBadRequest, "<!doctype html><p>Invalid request: "+escapeHTML(err.Error())+"</p>")
}

// signInPage asks who the user is and what to allow. The message may be "".
func signInPage(id, email, message string) httpwire.Response {
	if message != "" {
		message = `<p role="alert">` + escapeHTML(message) + `</p>`
	}
	return htmlResponse(http.StatusOK, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Test sign-in</title></head><body>
<h1>LowMail test sign-in</h1>`+message+`
<form method="post" action="/authorize">
<input type="hidden" name="request" value="`+escapeHTML(id)+`">
<label>E-mail <input name="email" value="`+escapeHTML(email)+`"></label>
<label><input type="checkbox" name="mail" value="on" checked> Read and send mail</label>
<button name="decision" value="allow">Allow</button>
<button name="decision" value="deny">Deny</button>
</form></body></html>`)
}

func htmlResponse(status int, body string) httpwire.Response {
	return httpwire.Response{Status: status, Header: []string{"Content-Type: text/html; charset=utf-8"}, Body: body}
}

func jsonResponse(status int, body any) httpwire.Response {
	return httpwire.Response{Status: status, Header: []string{"Content-Type: application/json"}, Body: marshal(body)}
}

// marshal is for the structs of this package, which always have a JSON form.
func marshal(v any) string {
	out, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(out)
}

var escapeHTML = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;").Replace

// random is a value that cannot be guessed, 32 hexadecimal digits.
func random() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// parseForm reads a form, or the query of a URL. The last value of a name
// counts.
func parseForm(text string) map[string]string {
	decode := func(s string) string { return httpwire.Unescape(strings.ReplaceAll(s, "+", " ")) }
	form := map[string]string{}
	for pair := range strings.SplitSeq(text, "&") {
		if pair != "" {
			name, value, _ := strings.Cut(pair, "=")
			form[decode(name)] = decode(value)
		}
	}
	return form
}

// withQuery adds parameters, given as names and values, to the query of a URL.
func withQuery(uri string, params ...string) string {
	separator := "?"
	if strings.Contains(uri, "?") {
		separator = "&"
	}
	for i := 0; i < len(params); i += 2 {
		uri += separator + params[i] + "=" + strings.ReplaceAll(url.QueryEscape(params[i+1]), "+", "%20")
		separator = "&"
	}
	return uri
}

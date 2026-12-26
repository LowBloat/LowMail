package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/service"
)

// "Sign in with Google / Microsoft / your provider" for the webmail.
//
// The administrator turns providers on with LOWMAIL_OAUTH and their client
// registrations (LOWMAIL_OAUTH_<PROVIDER>_CLIENT_ID, ..._SECRET); the
// redirect URI is <LOWMAIL_PUBLIC_URL>/api/oauth/callback.
//
// GET /api/oauth/start?provider=<id> opens a pre-session: a random id in a
// short-lived cookie (HttpOnly, SameSite=Lax so it comes back with the
// provider's redirect) that names the request's state, PKCE verifier and
// nonce kept here in memory, and sends the browser to the provider. GET
// /api/oauth/callback takes the pre-session (once), checks the state,
// exchanges the code with the verifier, reads the address from the ID token
// and signs in to the mail server with the access token, exactly like a
// password sign-in: the session cookie, CSRF rule and idle timeout are the
// same. The refresh token lives only in that session's memory, like the
// password; nothing of it reaches a cookie, a URL or the logs. Errors come
// back to the page as #oauth-error=<code>.

const (
	oauthCookie = "lowmail_oauth"
	// flowLife is how long a started sign-in may take at the provider.
	flowLife = 10 * time.Minute
	// maxFlows started sign-ins are kept at once (the oldest go first).
	maxFlows = 10_000

	// Codes of the sign-in page besides those of package oauth.
	codeNetwork = "network"
	codeTooMany = "tooMany"
	// codeDomain: the address is not allowed on this server
	// (LOWMAIL_ALLOWED_DOMAINS).
	codeDomain = "oauthDomain"
)

// OAuthProvider is one provider offered on the sign-in page.
type OAuthProvider struct {
	// Provider with its endpoints, unless Discover is set.
	Provider oauth.Provider
	// Discover is the issuer to read the endpoints from, once, on first use;
	// empty when they are known.
	Discover string
	found    atomic.Pointer[oauth.Provider]
}

func (p *OAuthProvider) id() string { return string(p.Provider.Kind) }

// ready is the provider with its endpoints.
func (p *OAuthProvider) ready(ctx context.Context) (oauth.Provider, error) {
	if p.Discover == "" {
		return p.Provider, nil
	}
	if found := p.found.Load(); found != nil {
		return *found, nil
	}
	endpoints, err := oauth.Discover(ctx, p.Discover)
	if err != nil {
		return oauth.Provider{}, err
	}
	found := p.Provider
	found.AuthURL, found.TokenURL, found.Issuer = endpoints.AuthURL, endpoints.TokenURL, endpoints.Issuer
	if err := found.Validate(); err != nil {
		return oauth.Provider{}, err
	}
	p.found.Store(&found)
	return found, nil
}

type oauthFlow struct {
	provider *OAuthProvider
	request  *oauth.AuthRequest
	started  time.Time
}

// OAuth is the providers and the sign-ins in progress.
type OAuth struct {
	// publicURL has no trailing slash.
	publicURL string
	providers []*OAuthProvider

	mu    sync.Mutex
	flows map[string]oauthFlow
}

// NewOAuth offers providers to the users who open publicURL.
func NewOAuth(publicURL string, providers ...*OAuthProvider) (*OAuth, error) {
	u, err := oauth.CheckEndpoint(publicURL)
	if err != nil {
		return nil, fmt.Errorf("LOWMAIL_PUBLIC_URL: %w", err)
	}
	for _, p := range providers {
		if p.Discover != "" {
			continue
		}
		if err := p.Provider.Validate(); err != nil {
			return nil, fmt.Errorf("OAuth provider %s: %w", p.id(), err)
		}
	}
	return &OAuth{publicURL: strings.TrimRight(u.String(), "/"), providers: providers, flows: map[string]oauthFlow{}}, nil
}

// OAuthFromEnv reads LOWMAIL_OAUTH (google, microsoft, generic, comma
// separated) and each listed provider's settings; nil when it is not set.
func OAuthFromEnv() (*OAuth, error) {
	list := env("OAUTH")
	if list == "" {
		return nil, nil
	}
	publicURL := env("PUBLIC_URL")
	if publicURL == "" {
		return nil, errors.New("LOWMAIL_PUBLIC_URL is needed with LOWMAIL_OAUTH (the address users open)")
	}
	var providers []*OAuthProvider
	for name := range strings.SplitSeq(list, ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		kind, ok := oauth.ParseKind(name)
		if !ok {
			return nil, fmt.Errorf("LOWMAIL_OAUTH: unknown provider %s (google, microsoft, generic)", name)
		}
		p, err := providerFromEnv(kind)
		if err != nil {
			return nil, err
		}
		for _, other := range providers {
			if other.id() == p.id() {
				return nil, fmt.Errorf("LOWMAIL_OAUTH lists %s twice", p.id())
			}
		}
		providers = append(providers, p)
	}
	return NewOAuth(publicURL, providers...)
}

func providerFromEnv(kind oauth.Kind) (*OAuthProvider, error) {
	key := "OAUTH_" + strings.ToUpper(string(kind))
	clientID, secret, name := env(key+"_CLIENT_ID"), env(key+"_CLIENT_SECRET"), env(key+"_NAME")
	if clientID == "" {
		return nil, fmt.Errorf("LOWMAIL_%s_CLIENT_ID is missing", key)
	}
	scopes := strings.Fields(env(key + "_SCOPES"))
	p := &OAuthProvider{}
	switch kind {
	case oauth.Google:
		p.Provider = oauth.NewGoogle(clientID, secret)
	case oauth.Microsoft:
		p.Provider = oauth.NewMicrosoft(clientID, secret, env("OAUTH_MICROSOFT_TENANT"))
	case oauth.Generic:
		endpoints := oauth.Endpoints{AuthURL: env("OAUTH_GENERIC_AUTH_URL"), TokenURL: env("OAUTH_GENERIC_TOKEN_URL"), Issuer: env("OAUTH_GENERIC_ISSUER")}
		if endpoints.AuthURL == "" || endpoints.TokenURL == "" {
			if endpoints.Issuer == "" {
				return nil, errors.New("LOWMAIL_OAUTH_GENERIC_ISSUER, or LOWMAIL_OAUTH_GENERIC_AUTH_URL and _TOKEN_URL, are needed for the generic provider")
			}
			p.Discover = endpoints.Issuer
		}
		p.Provider = oauth.NewGeneric(name, clientID, secret, endpoints, scopes)
		p.Provider.MailScopes = strings.Fields(env("OAUTH_GENERIC_MAIL_SCOPES"))
		return p, nil
	}
	if len(scopes) > 0 {
		p.Provider.Scopes = scopes
	}
	if name != "" {
		p.Provider.Name = name
	}
	return p, nil
}

func (o *OAuth) redirectURI() string { return o.publicURL + "/api/oauth/callback" }

// back is the page to go back to, with an error code for the sign-in page,
// empty for none.
func (o *OAuth) back(code string) string {
	if code != "" {
		return o.publicURL + "/#oauth-error=" + code
	}
	return o.publicURL + "/"
}

// providerInfo is what the sign-in page shows of a provider.
type providerInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// info is the providers of the sign-in page; o may be nil.
func (o *OAuth) info() (list []providerInfo) {
	if o != nil {
		for _, p := range o.providers {
			list = append(list, providerInfo{p.id(), p.Provider.Name})
		}
	}
	return list
}

func (o *OAuth) find(id string) *OAuthProvider {
	for _, p := range o.providers {
		if p.id() == id {
			return p
		}
	}
	return nil
}

// begin keeps a started sign-in and returns the pre-session id for the
// cookie.
func (o *OAuth) begin(p *OAuthProvider, request *oauth.AuthRequest) string {
	id := oauth.RandomToken(32)
	o.mu.Lock()
	defer o.mu.Unlock()
	oldest := ""
	for id, f := range o.flows {
		if time.Since(f.started) >= flowLife {
			delete(o.flows, id)
		} else if oldest == "" || f.started.Before(o.flows[oldest].started) {
			oldest = id
		}
	}
	if len(o.flows) >= maxFlows {
		delete(o.flows, oldest)
	}
	o.flows[id] = oauthFlow{p, request, time.Now()}
	return id
}

// take takes the sign-in a pre-session started (each works once), unless it
// is too old.
func (o *OAuth) take(id string) (f oauthFlow, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	f, ok = o.flows[id]
	delete(o.flows, id)
	return f, ok && time.Since(f.started) < flowLife
}

// pending is the number of sign-ins in progress.
func (o *OAuth) pending() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.flows)
}

// oauthCode is the code shown for a failed sign-in.
func oauthCode(err error) string {
	switch e := apperr.From(err); {
	case e.Code != "":
		return e.Code
	case e.Kind == apperr.Auth:
		return oauth.CodeRejected
	case e.Kind == apperr.Network, e.Kind == apperr.TLS:
		return codeNetwork
	}
	return oauth.CodeFailed
}

func redirect(w http.ResponseWriter, to string) {
	w.Header().Set("Location", to)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusFound)
}

var errOAuthOff = apperr.NewNotFound("OAuth sign-in is off on this server.")

// oauthStart starts a sign-in with a provider: a pre-session cookie, then
// off to the provider's page.
func (s *Server) oauthStart(w http.ResponseWriter, r *http.Request) error {
	id, err := queryText(r, "provider")
	if err != nil {
		return err
	}
	hint, _, err := queryOptional(r, "hint")
	if err != nil {
		return err
	}
	if s.oauth == nil {
		return errOAuthOff
	}
	entry := s.oauth.find(id)
	if entry == nil {
		return apperr.NewNotFound("Unknown sign-in provider.")
	}
	if s.stopping.Load() {
		redirect(w, s.oauth.back(codeNetwork))
		return nil
	}
	provider, err := entry.ready(r.Context())
	if err != nil {
		e := apperr.From(err)
		slog.Warn("OAuth provider unavailable: "+e.Message, "provider", id, "detail", e.Detail)
		redirect(w, s.oauth.back(oauthCode(err)))
		return nil
	}
	// Only an address that may sign in here is suggested.
	if hint, err = s.config.normalizeLogin(hint); err != nil {
		hint = ""
	}
	request, err := oauth.NewAuthRequest(provider, s.oauth.redirectURI(), hint)
	if err != nil {
		redirect(w, s.oauth.back(oauthCode(err)))
		return nil
	}
	http.SetCookie(w, &http.Cookie{
		// A browser-session cookie; the flow behind it expires here after
		// flowLife and is taken at the callback.
		Name: oauthCookie, Value: s.oauth.begin(entry, request), Path: "/", HttpOnly: true,
		// Lax: the provider's redirect back is a cross-site navigation.
		SameSite: http.SameSiteLaxMode, Secure: s.secure(r),
	})
	redirect(w, request.URL)
	return nil
}

// oauthCallback is where the provider sends the browser back to, with a code
// or an error.
func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request) error {
	var q struct{ code, state, error, description string }
	for name, to := range map[string]*string{"code": &q.code, "state": &q.state, "error": &q.error, "error_description": &q.description} {
		v, _, err := queryOptional(r, name)
		if err != nil {
			return err
		}
		*to = v
	}
	if s.oauth == nil {
		return errOAuthOff
	}
	var flow oauthFlow
	started := false
	if c, err := r.Cookie(oauthCookie); err == nil {
		flow, started = s.oauth.take(c.Value)
		// The pre-session cookie goes in any case.
		http.SetCookie(w, &http.Cookie{Name: oauthCookie, Path: "/", MaxAge: -1})
	}
	failed := func(code string) error {
		redirect(w, s.oauth.back(code))
		return nil
	}
	if !started {
		return failed(oauth.CodeState)
	}
	provider := flow.provider.id()
	if r.URL.Query().Has("error") {
		err := oauth.AuthorizationError(q.error, q.description)
		slog.Info("OAuth sign-in not allowed at the provider", "provider", provider, "detail", apperr.From(err).Detail)
		return failed(oauthCode(err))
	}
	if flow.request.CheckState(q.state) != nil || q.code == "" {
		return failed(oauth.CodeState)
	}
	if s.stopping.Load() {
		return failed(codeNetwork)
	}
	client, email, code := s.oauthSignIn(r, flow, q.code)
	if code != "" {
		return failed(code)
	}
	if !s.startSession(w, r, client, email) {
		return failed(codeNetwork)
	}
	redirect(w, s.oauth.back(""))
	return nil
}

// oauthSignIn exchanges the authorization code and signs in to the mail
// server with the token; failure is the code of an error, empty when it
// worked.
func (s *Server) oauthSignIn(r *http.Request, flow oauthFlow, authorizationCode string) (client mailClient, email, failure string) {
	ip := s.clientIP(r)
	log := slog.With("provider", flow.provider.id(), "ip", ip)
	refused := func(what string, err error) (mailClient, string, string) {
		if what != "" {
			e := apperr.From(err)
			log.Info(what+": "+e.Message, "detail", e.Detail)
		}
		return nil, "", oauthCode(err)
	}
	provider, err := flow.provider.ready(r.Context())
	if err != nil {
		return refused("", err)
	}
	if s.limiter.blocked(ip, "") {
		return nil, "", codeTooMany
	}
	grant, err := oauth.ExchangeCode(r.Context(), provider, flow.request, authorizationCode)
	if err != nil {
		return refused("OAuth code exchange failed", err)
	}
	if err := grant.CheckScopes(provider); err != nil {
		return refused("", err)
	}
	if grant.IDToken == "" {
		return nil, "", oauth.CodeNoEmail
	}
	who, err := oauth.ReadIDToken(provider, grant.IDToken, flow.request.Nonce)
	if err != nil {
		return refused("OAuth ID token refused", err)
	}
	if email, err = s.config.normalizeLogin(who.Email); err != nil {
		return nil, "", codeDomain
	}
	if s.limiter.blocked(ip, email) {
		return nil, "", codeTooMany
	}
	account := s.config.accountFor(email)
	if provider.Kind != oauth.Generic {
		servers, ok := oauth.MailServers(provider.Kind, email)
		if !ok {
			return nil, "", oauth.CodeFailed
		}
		servers.ID = email
		account = servers
	}
	// The refresh token stays inside the session's client, in memory.
	source := oauth.NewTokenSource(provider, grant.RefreshToken, &grant, nil)
	client, err = s.signIn(r.Context(), s.options(account, oauth.WithTokens(source), email))
	if err != nil {
		return nil, "", s.refusedSignIn(err, email, ip, log)
	}
	s.limiter.succeeded(email)
	log.Info("signed in with OAuth", "user", email)
	return client, email, ""
}

// refusedSignIn notes a sign-in the mail server refused; the code for the
// page.
func (s *Server) refusedSignIn(err error, email string, ip netip.Addr, log *slog.Logger) string {
	if e := apperr.From(err); e.Kind == apperr.Auth {
		s.limiter.failed(ip, email)
		log.Info("OAuth sign-in refused by the mail server", "user", email, "code", e.Code)
	} else {
		log.Warn("could not reach the mail server: "+e.Message, "user", email, "detail", e.Detail)
	}
	return oauthCode(err)
}

// options are what a user's mail client is opened with.
func (s *Server) options(account model.AccountConfig, credentials oauth.Credentials, email string) service.Options {
	return service.Options{
		Account: account, Credentials: credentials, Store: s.store, Owner: email,
		PoolSize: s.config.PoolSize, Cache: s.config.cachePolicy(), AI: s.config.AI, DAV: s.config.DAV,
	}
}

// secure reports whether cookies are only for HTTPS.
func (s *Server) secure(r *http.Request) bool {
	if s.config.SecureCookies != nil {
		return *s.config.SecureCookies
	}
	return netx.LowerASCII(r.Header.Get("X-Forwarded-Proto")) == "https"
}

package desktop

import (
	"context"
	"encoding/json/v2"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/discover"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/secrets"
)

// "Sign in with Google / Microsoft / your provider" for accounts in the app.
//
// The authorization-code flow with PKCE runs in the system browser and comes
// back to a listener on 127.0.0.1 at a random port (oauth.Loopback), which
// checks the state. The client IDs of the Google and Microsoft app
// registrations come from the environment or from the build; none is in the
// source. A generic provider is entered per account (issuer and client ID of
// a public client).
//
// The refresh token goes to the system's credential store, beside where a
// password would be; the provider's settings (no secret) go to the database
// under the account. Access tokens stay in memory (oauth.TokenSource) and are
// refreshed before they expire and once when the mail server refuses one.

const (
	// signInLimit is how long the browser may take.
	signInLimit = 5 * time.Minute
	// grantKept is how long a finished sign-in waits for the account to be
	// saved.
	grantKept = 10 * time.Minute
	// oauthKey is the database key of an account's provider settings.
	oauthKey = "oauth"
)

// The app registrations of this build, set by the linker (packaging/common.sh)
// and overridden by the environment.
var (
	builtGoogleClientID     string
	builtGoogleClientSecret string
	builtMicrosoftClientID  string
	builtMicrosoftTenant    string
)

// configured is a value from the environment, else from the build.
func configured(name, built string) string {
	if value, ok := os.LookupEnv(name); ok {
		built = value
	}
	return strings.TrimSpace(built)
}

func googleClientID() string {
	return configured("LOWMAIL_GOOGLE_CLIENT_ID", builtGoogleClientID)
}

func microsoftClientID() string {
	return configured("LOWMAIL_MICROSOFT_CLIENT_ID", builtMicrosoftClientID)
}

// oauthSettings are how an account signs in, kept in the database (no secret
// in it).
type oauthSettings struct {
	Provider oauth.Kind `json:"provider"`
	// Name is shown in the app ("Sign in with …").
	Name     string   `json:"name"`
	ClientID string   `json:"clientId"`
	Issuer   *string  `json:"issuer"`
	AuthURL  string   `json:"authUrl"`
	TokenURL string   `json:"tokenUrl"`
	Scopes   []string `json:"scopes"`
}

// provider is the one to talk to. Google's secret comes from the build, never
// from the database.
func (s oauthSettings) provider() (oauth.Provider, error) {
	var p oauth.Provider
	switch s.Provider {
	case oauth.Google:
		// Google's "desktop app" clients still send their (not secret) secret.
		p = oauth.NewGoogle(s.ClientID, configured("LOWMAIL_GOOGLE_CLIENT_SECRET", builtGoogleClientSecret))
	case oauth.Microsoft:
		p = oauth.NewMicrosoft(s.ClientID, "", configured("LOWMAIL_MICROSOFT_TENANT", builtMicrosoftTenant))
	default:
		endpoints := oauth.Endpoints{AuthURL: s.AuthURL, TokenURL: s.TokenURL}
		if s.Issuer != nil {
			endpoints.Issuer = *s.Issuer
		}
		p = oauth.NewGeneric(s.Name, s.ClientID, "", endpoints, s.Scopes)
	}
	return p, p.Validate()
}

// oauthSettings are the provider settings of an account; false when it signs
// in with a password.
func (a *App) oauthSettings(account string) (oauthSettings, bool) {
	s, ok, err := a.store.Value[*oauthSettings](account, oauthKey)
	if err != nil || !ok || s == nil || s.Provider == "" {
		return oauthSettings{}, false
	}
	return *s, true
}

// storedGrant are the credentials from the saved refresh token; false when the
// account signs in with a password.
func (a *App) storedGrant(account string) (oauth.Credentials, bool, error) {
	settings, ok := a.oauthSettings(account)
	if !ok {
		return oauth.Credentials{}, false, nil
	}
	refresh, ok := a.secrets.Get(secrets.TokenID(account))
	if !ok {
		return oauth.Credentials{}, false, apperr.New(apperr.Auth, "oauth-required").WithCode(oauth.CodeRequired)
	}
	provider, err := settings.provider()
	if err != nil {
		return oauth.Credentials{}, false, err
	}
	source := oauth.NewTokenSource(provider, refresh, nil, func(token string) {
		if err := a.secrets.Set(secrets.TokenID(account), token); err != nil {
			slog.Warn("could not save the new refresh token", "error", err)
		}
	})
	return oauth.WithTokens(source), true, nil
}

// forgetGrant forgets how an account signed in with a provider.
func (a *App) forgetGrant(account string) error {
	a.secrets.Forget(secrets.TokenID(account))
	if _, ok := a.oauthSettings(account); !ok {
		return nil
	}
	return a.store.SetValue(account, oauthKey, nil)
}

// saveGrant saves a finished sign-in for an account: the refresh token in the
// credential store, the settings in the database. The address signed in must
// be the account's.
func (a *App) saveGrant(id string, account model.AccountConfig) error {
	p, err := a.signIns.take(id)
	if err != nil {
		return err
	}
	email := strings.TrimSpace(account.Email)
	if !equalFoldASCII(p.email, email) {
		return apperr.NewInvalid("You signed in as " + p.email + ", not " + email + ".")
	}
	if p.grant.RefreshToken == "" {
		return apperr.New(apperr.Auth, "The provider did not allow LowMail to stay signed in.").WithCode(oauth.CodeFailed)
	}
	if err := a.secrets.Set(secrets.TokenID(account.ID), p.grant.RefreshToken); err != nil {
		return err
	}
	if err := a.store.SetValue(account.ID, oauthKey, p.settings); err != nil {
		return err
	}
	// Signing in with the provider replaces the password.
	a.secrets.Forget(secrets.PasswordID(account.ID))
	return nil
}

func equalFoldASCII(a, b string) bool {
	lower := func(s string) string {
		return strings.Map(func(r rune) rune {
			if 'A' <= r && r <= 'Z' {
				return r + 'a' - 'A'
			}
			return r
		}, s)
	}
	return lower(a) == lower(b)
}

// signIns are the sign-in in progress and finished ones not yet saved.
type signIns struct {
	mu sync.Mutex
	// cancel ends the one in progress; attempt tells it from the next.
	cancel  context.CancelFunc
	attempt int
	pending map[string]*finishedSignIn
}

type finishedSignIn struct {
	settings oauthSettings
	email    string
	grant    oauth.Grant
	received time.Time
}

// begin starts a sign-in, which ends the one before. The context it returns
// is canceled by the next one and by stop.
func (s *signIns) begin(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	s.cancel = cancel
	s.attempt++
	attempt := s.attempt
	return ctx, func() {
		cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.attempt == attempt {
			s.cancel = nil
		}
	}
}

// stop ends the sign-in in progress, if any.
func (s *signIns) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

// keep holds a finished sign-in for a while and names it.
func (s *signIns) keep(f *finishedSignIn) string {
	id := oauth.RandomToken(24)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	if s.pending == nil {
		s.pending = map[string]*finishedSignIn{}
	}
	s.pending[id] = f
	return id
}

func (s *signIns) prune() {
	for id, f := range s.pending {
		if time.Since(f.received) >= grantKept {
			delete(s.pending, id)
		}
	}
}

func (s *signIns) find(id string) (*finishedSignIn, error) {
	s.prune()
	f, ok := s.pending[id]
	if !ok {
		return nil, apperr.New(apperr.Auth, "The sign-in expired. Sign in again.").WithCode(oauth.CodeState)
	}
	return f, nil
}

func (s *signIns) take(id string) (*finishedSignIn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.find(id)
	delete(s.pending, id)
	return f, err
}

// peek are credentials for testing a finished sign-in before it is saved; a
// refresh token the provider rotates meanwhile replaces the kept one.
func (s *signIns) peek(id string) (oauth.Credentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.find(id)
	if err != nil {
		return oauth.Credentials{}, err
	}
	provider, err := f.settings.provider()
	if err != nil {
		return oauth.Credentials{}, err
	}
	// What is left of its access token's lifetime.
	grant := f.grant
	grant.ExpiresIn = max(0, grant.ExpiresIn-time.Since(f.received))
	source := oauth.NewTokenSource(provider, grant.RefreshToken, &grant, func(token string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		f.grant.RefreshToken = token
	})
	return oauth.WithTokens(source), nil
}

type providerOption struct {
	ID   oauth.Kind `json:"id"`
	Name string     `json:"name"`
}

type providerList struct {
	Available []providerOption `json:"available"`
	// Suggested is the provider the address belongs to, when known (domain or
	// MX).
	Suggested *oauth.Kind `json:"suggested"`
}

// oauthProviders are the providers this build can sign in with, and the one
// for an address.
func (a *App) oauthProviders(ctx context.Context, email string) providerList {
	var list providerList
	if googleClientID() != "" {
		list.Available = append(list.Available, providerOption{oauth.Google, "Google"})
	}
	if microsoftClientID() != "" {
		list.Available = append(list.Available, providerOption{oauth.Microsoft, "Microsoft"})
	}
	list.Available = append(list.Available, providerOption{oauth.Generic, "OpenID"})
	if email = strings.TrimSpace(email); strings.Contains(email, "@") {
		if kind, ok := a.oauthProvider(ctx, email); ok &&
			slices.ContainsFunc(list.Available, func(o providerOption) bool { return o.ID == kind }) {
			list.Suggested = &kind
		}
	}
	return list
}

func discoverProvider(ctx context.Context, email string) (oauth.Kind, bool) {
	return discover.OAuthProvider(ctx, email)
}

func discoverServers(ctx context.Context, email string) (model.AccountConfig, error) {
	return discover.Servers(ctx, email)
}

type signInRequest struct {
	Provider string `json:"provider"`
	// Account: signing in again for this account, whose saved settings are
	// used.
	Account string `json:"account"`
	Email   string `json:"email"`
	// Issuer (OpenID discovery) of a generic provider, and the client ID
	// registered there.
	Issuer   string `json:"issuer"`
	ClientID string `json:"clientId"`
	Scopes   string `json:"scopes"`
	// DoneText and FailedText are shown by the browser at the end.
	DoneText   string `json:"doneText"`
	FailedText string `json:"failedText"`
}

// UnmarshalJSON takes null for a missing text, and wants the provider.
func (r *signInRequest) UnmarshalJSON(b []byte) error {
	type plain signInRequest
	if err := requireKeys(b, "provider"); err != nil {
		return err
	}
	return json.Unmarshal(b, (*plain)(r))
}

type signInResult struct {
	// Grant hands the sign-in to account_save and account_connect.
	Grant        string     `json:"grant"`
	Email        string     `json:"email"`
	Name         *string    `json:"name"`
	Provider     oauth.Kind `json:"provider"`
	ProviderName string     `json:"providerName"`
	// Account has the mail servers for the address, when known.
	Account *model.AccountConfig `json:"account"`
}

func (a *App) signInSettings(ctx context.Context, r signInRequest) (oauthSettings, error) {
	if r.Account != "" {
		if saved, ok := a.oauthSettings(r.Account); ok {
			return saved, nil
		}
	}
	kind, ok := oauth.ParseKind(r.Provider)
	if !ok {
		return oauthSettings{}, apperr.NewInvalid("Unknown sign-in provider.")
	}
	settings := oauthSettings{Provider: kind}
	switch kind {
	case oauth.Google:
		settings.Name, settings.ClientID = "Google", googleClientID()
		if settings.ClientID == "" {
			return settings, apperr.NewInvalid("This build has no Google client ID.")
		}
	case oauth.Microsoft:
		settings.Name, settings.ClientID = "Microsoft", microsoftClientID()
		if settings.ClientID == "" {
			return settings, apperr.NewInvalid("This build has no Microsoft client ID.")
		}
	default:
		issuer := strings.TrimSpace(r.Issuer)
		if issuer == "" {
			return settings, apperr.NewInvalid("Enter the provider's address (issuer).")
		}
		settings.ClientID = strings.TrimSpace(r.ClientID)
		if settings.ClientID == "" {
			return settings, apperr.NewInvalid("Enter the client ID.")
		}
		found, err := oauth.Discover(ctx, issuer)
		if err != nil {
			return settings, err
		}
		settings.Name = issuerHost(issuer)
		settings.AuthURL, settings.TokenURL = found.AuthURL, found.TokenURL
		if found.Issuer != "" {
			settings.Issuer = &found.Issuer
		}
		settings.Scopes = strings.Fields(r.Scopes)
	}
	return settings, nil
}

// issuerHost is the host of the issuer, to name a generic provider.
func issuerHost(issuer string) string {
	host := strings.TrimPrefix(strings.TrimPrefix(issuer, "https://"), "http://")
	if end := strings.IndexAny(host, "/:"); end >= 0 {
		host = host[:end]
	}
	return host
}

// oauthSignIn signs in with a provider in the system browser. The result names
// a finished sign-in kept here for a few minutes; no token reaches the page.
func (a *App) oauthSignIn(ctx context.Context, r signInRequest) (*signInResult, error) {
	settings, err := a.signInSettings(ctx, r)
	if err != nil {
		return nil, err
	}
	provider, err := settings.provider()
	if err != nil {
		return nil, err
	}
	loopback, err := oauth.NewLoopback()
	if err != nil {
		return nil, err
	}
	defer loopback.Close()
	hint := strings.TrimSpace(r.Email)
	if !strings.Contains(hint, "@") {
		hint = ""
	}
	request, err := oauth.NewAuthRequest(provider, loopback.RedirectURI(), hint)
	if err != nil {
		return nil, err
	}
	pages := oauth.DefaultPages()
	if r.DoneText != "" {
		pages.Done = r.DoneText
	}
	if r.FailedText != "" {
		pages.Failed = r.FailedText
	}
	waiting, done := a.signIns.begin(ctx)
	defer done()
	if err := a.openURL(request.URL); err != nil {
		return nil, apperr.NewInternal("Could not open the browser.").WithDetail(errorText(err))
	}
	code, err := loopback.Wait(waiting, request, signInLimit, pages)
	if waiting.Err() != nil {
		return nil, apperr.New(apperr.Auth, "cancelled").WithCode(oauth.CodeDenied)
	}
	if err != nil {
		return nil, err
	}
	received := time.Now()
	grant, err := oauth.ExchangeCode(ctx, provider, request, code)
	if err != nil {
		return nil, err
	}
	if err := grant.CheckScopes(provider); err != nil {
		return nil, err
	}
	if grant.IDToken == "" {
		return nil, apperr.New(apperr.Auth, "The provider did not say which address signed in.").WithCode(oauth.CodeNoEmail)
	}
	who, err := oauth.ReadIDToken(provider, grant.IDToken, request.Nonce)
	if err != nil {
		return nil, err
	}
	result := &signInResult{Email: who.Email, Name: who.Name, Provider: settings.Provider, ProviderName: settings.Name}
	if settings.Provider == oauth.Generic {
		if account, err := a.discoverAccount(ctx, who.Email); err == nil {
			result.Account = &account
		}
	} else if account, ok := oauth.MailServers(settings.Provider, who.Email); ok {
		result.Account = &account
	}
	result.Grant = a.signIns.keep(&finishedSignIn{settings: settings, email: who.Email, grant: grant, received: received})
	return result, nil
}

// errorText is an error with its detail, on one line.
func errorText(err error) string {
	e := apperr.From(err)
	if e.Detail == "" {
		return e.Message
	}
	return e.Message + " " + e.Detail
}

type accountAuth struct {
	Provider oauth.Kind `json:"provider"`
	Name     string     `json:"name"`
	// SignedIn: a refresh token is saved.
	SignedIn bool `json:"signedIn"`
}

// accountOAuth is how an account signs in; nil for a password.
func (a *App) accountOAuth(id string) *accountAuth {
	s, ok := a.oauthSettings(id)
	if !ok {
		return nil
	}
	return &accountAuth{Provider: s.Provider, Name: s.Name, SignedIn: a.secrets.Has(secrets.TokenID(id))}
}

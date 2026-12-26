package oauth

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// refreshMargin: an access token this close to its expiry is refreshed
// before use.
const refreshMargin = 2 * time.Minute

// TokenSource keeps an account's tokens: the refresh token, and the current
// access token, refreshed before it expires and when a server refuses it.
// One refresh runs at a time; callers meanwhile wait for its result.
type TokenSource struct {
	provider Provider
	onRotate func(refreshToken string)

	mu           sync.Mutex
	refreshToken string
	access       string // "" for none
	expires      time.Time
	running      *refreshing // nil when none is
}

// refreshing is a refresh under way; its result is there when done closes.
type refreshing struct {
	done  chan struct{}
	token string
	err   error
}

// NewTokenSource starts with the access token of initial, if not nil.
// refreshToken may be empty (a provider that gives none): the access token
// then lasts as long as it lasts. onRotate, if not nil, is called with a new
// refresh token when the provider replaces the old one (the desktop saves it
// in the credential store), one call at a time.
func NewTokenSource(p Provider, refreshToken string, initial *Grant, onRotate func(refreshToken string)) *TokenSource {
	s := &TokenSource{provider: p, refreshToken: refreshToken, onRotate: onRotate}
	if initial != nil {
		s.access, s.expires = initial.AccessToken, time.Now().Add(initial.ExpiresIn)
	}
	return s
}

// Provider is whose tokens these are.
func (s *TokenSource) Provider() Provider { return s.provider }

func (s *TokenSource) String() string { return fmt.Sprintf("TokenSource{%s}", s.provider) }

func (s *TokenSource) GoString() string { return s.String() }

// AccessToken is a valid access token, refreshed first when it expires soon.
func (s *TokenSource) AccessToken(ctx context.Context) (string, error) {
	s.mu.Lock()
	if s.access != "" && time.Until(s.expires) > refreshMargin {
		defer s.mu.Unlock()
		return s.access, nil
	}
	if s.running == nil {
		if s.refreshToken == "" {
			s.mu.Unlock()
			return "", apperr.New(apperr.Auth, "The sign-in expired. Sign in again.").WithCode(CodeRevoked)
		}
		s.running = &refreshing{done: make(chan struct{})}
		// Not stopped with the caller: others may be waiting, and a refresh
		// token that was just replaced must not get lost. The provider's
		// time limit ends it.
		go s.refresh(context.WithoutCancel(ctx), s.running, s.refreshToken)
	}
	running := s.running
	s.mu.Unlock()
	select {
	case <-running.done:
		return running.token, running.err
	case <-ctx.Done():
		return "", apperr.From(ctx.Err())
	}
}

func (s *TokenSource) refresh(ctx context.Context, r *refreshing, refreshToken string) {
	defer close(r.done)
	grant, err := refresh(ctx, s.provider, refreshToken)
	if err == nil && grant.RefreshToken != "" && grant.RefreshToken != refreshToken && s.onRotate != nil {
		s.onRotate(grant.RefreshToken)
	}
	r.token, r.err = grant.AccessToken, err
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = nil
	if err != nil {
		return
	}
	if grant.RefreshToken != "" {
		s.refreshToken = grant.RefreshToken
	}
	s.access, s.expires = grant.AccessToken, time.Now().Add(grant.ExpiresIn)
}

// Invalidate forgets token (a server refused it), so the next call
// refreshes. A token already replaced by another caller is left alone.
func (s *TokenSource) Invalidate(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access == token {
		s.access = ""
	}
}

// Credentials are how an account signs in to its servers: with a password or
// with a provider's tokens. The zero value is an empty password.
type Credentials struct {
	password string
	source   *TokenSource
}

// WithPassword are the credentials of an account with a password.
func WithPassword(password string) Credentials { return Credentials{password: password} }

// WithTokens are the credentials of an account that signs in with OAuth.
func WithTokens(source *TokenSource) Credentials { return Credentials{source: source} }

// Password is empty for OAuth accounts.
func (c Credentials) Password() string { return c.password }

// TokenSource is nil for accounts with a password.
func (c Credentials) TokenSource() *TokenSource { return c.source }

// String shows neither password nor token.
func (c Credentials) String() string {
	if c.source != nil {
		return fmt.Sprintf("Credentials{OAuth:%s}", c.source.provider.Kind)
	}
	return "Credentials{Password:[hidden]}"
}

func (c Credentials) GoString() string { return c.String() }

// Secret is what one sign-in attempt sends.
type Secret struct {
	// Value is an access token when Bearer, else the password.
	Value  string `json:"-"`
	Bearer bool
}

// String shows no secret.
func (s Secret) String() string { return fmt.Sprintf("Secret{Bearer:%v [hidden]}", s.Bearer) }

func (s Secret) GoString() string { return s.String() }

func (c Credentials) secret(ctx context.Context) (Secret, error) {
	if c.source == nil {
		return Secret{Value: c.password}, nil
	}
	token, err := c.source.AccessToken(ctx)
	return Secret{Value: token, Bearer: true}, err
}

// SignIn signs in with these credentials through attempt, once more with a
// new access token when the server refused the first (an error with
// CodeRejected, see Refused): it may have been revoked or may have expired
// early.
func SignIn[T any](ctx context.Context, c Credentials, attempt func(ctx context.Context, secret Secret) (T, error)) (T, error) {
	var none T
	secret, err := c.secret(ctx)
	if err != nil {
		return none, err
	}
	v, err := attempt(ctx, secret)
	if err == nil || !secret.Bearer || apperr.From(err).Code != CodeRejected {
		return v, err
	}
	c.source.Invalidate(secret.Value)
	if secret, err = c.secret(ctx); err != nil {
		return none, err
	}
	return attempt(ctx, secret)
}

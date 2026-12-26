// Package oauth is OAuth 2.0 sign-in for mail servers that take an access
// token instead of a password: Gmail, Outlook / Microsoft 365, or a server of
// your own behind an OpenID provider. The protocols then authenticate with
// SASL XOAUTH2 or OAUTHBEARER (Mechanism).
//
// It has what both shells share: the providers and their presets,
// authorization requests (authorization code with PKCE S256, state and an
// OpenID nonce), the token endpoint (code exchange and refresh), the address
// in the ID token, and TokenSource, which keeps an account's access token
// fresh. The shells run the browser part: the desktop with the system browser
// and a loopback redirect (RFC 8252), the web server with a redirect to its
// own public address. Tokens never appear in URLs, cookies, logs or the text
// that fmt prints for the types here.
package oauth

import (
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

const (
	// GoogleMailScope is Gmail's IMAP and SMTP scope.
	GoogleMailScope = "https://mail.google.com/"
	// MicrosoftIMAPScope and MicrosoftSMTPScope are Exchange Online's.
	MicrosoftIMAPScope = "https://outlook.office.com/IMAP.AccessAsUser.All"
	MicrosoftSMTPScope = "https://outlook.office.com/SMTP.Send"
)

// Codes of errors about OAuth (apperr.Error.Code), each with its own text in
// the interface (error.code.<code>).
const (
	// CodeRevoked: the provider refused the refresh token, since access was
	// revoked, the password changed or the grant expired. Sign in again.
	CodeRevoked = "oauthRevoked"
	// CodeRequired: no token is saved for the account (desktop). Sign in
	// again.
	CodeRequired = "oauthRequired"
	// CodeScope: the token lacks the mail permissions (unchecked at consent).
	CodeScope = "oauthScope"
	// CodeRejected: the mail server refused a fresh token.
	CodeRejected = "oauthRejected"
	// CodeIMAPDisabled: the mail server says IMAP is off for the account.
	CodeIMAPDisabled = "oauthImapDisabled"
	// CodeDenied: the user declined at the provider.
	CodeDenied = "oauthDenied"
	// CodeState: the answer did not belong to a sign-in started here (state),
	// or it took too long.
	CodeState = "oauthState"
	// CodeFailed: the provider's token endpoint failed or refused the client.
	CodeFailed = "oauthFailed"
	// CodeNoEmail: the ID token carries no usable e-mail address.
	CodeNoEmail = "oauthNoEmail"
	// CodeUnsupported: the mail server offers neither XOAUTH2 nor
	// OAUTHBEARER.
	CodeUnsupported = "oauthUnsupported"
)

// Kind is whose authorization server a Provider is.
type Kind string

const (
	Google    Kind = "google"
	Microsoft Kind = "microsoft"
	// Generic is any OpenID Connect / OAuth 2.0 provider (Keycloak,
	// Authentik, Dovecot's own setup...), from its issuer or explicit
	// endpoints.
	Generic Kind = "generic"
)

func (k *Kind) UnmarshalText(b []byte) error {
	switch v := Kind(b); v {
	case Google, Microsoft, Generic:
		*k = v
		return nil
	}
	return apperr.NewInvalid("Invalid data.").WithDetail(fmt.Sprintf("unknown value %q", b))
}

// ParseKind reads the name of a provider in a setting.
func ParseKind(text string) (Kind, bool) {
	switch netx.LowerASCII(strings.TrimSpace(text)) {
	case "google", "gmail":
		return Google, true
	case "microsoft", "outlook", "office365", "m365":
		return Microsoft, true
	case "generic", "oidc":
		return Generic, true
	}
	return "", false
}

// Provider is an authorization server and the client registered with it.
type Provider struct {
	Kind Kind
	// Name is shown on the button ("Google", "Microsoft", "Company account").
	Name     string
	ClientID string
	// ClientSecret of web server clients, and Google's installed-app
	// "secret", which is not one. Empty for none; never in JSON.
	ClientSecret string `json:"-"`
	AuthURL      string
	TokenURL     string
	Scopes       []string
	// MailScopes must be in the token answer for mail to work: a consent
	// screen that let the user uncheck them is caught at sign-in.
	MailScopes []string
	// Issuer is the expected iss of ID tokens (generic providers), empty when
	// not known.
	Issuer string
	// AuthParams are extra parameters of the authorization request, as names
	// and values.
	AuthParams [][2]string
}

// String leaves the client secret out.
func (p Provider) String() string {
	secret := ""
	if p.ClientSecret != "" {
		secret = "[hidden]"
	}
	return fmt.Sprintf("Provider{Kind:%s Name:%q ClientID:%q ClientSecret:%s AuthURL:%q TokenURL:%q Scopes:%q}",
		p.Kind, p.Name, p.ClientID, secret, p.AuthURL, p.TokenURL, p.Scopes)
}

func (p Provider) GoString() string { return p.String() }

// NewGoogle is Google (Gmail and Workspace). Refresh tokens come only with
// access_type=offline, and again after the first time only with
// prompt=consent.
func NewGoogle(clientID, clientSecret string) Provider {
	return Provider{
		Kind:         Google,
		Name:         "Google",
		ClientID:     strings.TrimSpace(clientID),
		ClientSecret: clientSecret,
		AuthURL:      "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:     "https://oauth2.googleapis.com/token",
		Scopes:       []string{"openid", "email", GoogleMailScope},
		MailScopes:   []string{GoogleMailScope},
		AuthParams:   [][2]string{{"access_type", "offline"}, {"prompt", "consent"}},
	}
}

// NewMicrosoft is Microsoft (Outlook.com and Microsoft 365); tenant is
// common (also when empty), organizations, consumers or a tenant id or
// domain.
func NewMicrosoft(clientID, clientSecret, tenant string) Provider {
	if tenant = strings.TrimSpace(tenant); tenant == "" {
		tenant = "common"
	}
	base := "https://login.microsoftonline.com/" + tenant + "/oauth2/v2.0"
	return Provider{
		Kind:         Microsoft,
		Name:         "Microsoft",
		ClientID:     strings.TrimSpace(clientID),
		ClientSecret: clientSecret,
		AuthURL:      base + "/authorize",
		TokenURL:     base + "/token",
		Scopes:       []string{"openid", "email", "offline_access", MicrosoftIMAPScope, MicrosoftSMTPScope},
		MailScopes:   []string{MicrosoftIMAPScope, MicrosoftSMTPScope},
		AuthParams:   [][2]string{{"prompt", "select_account"}},
	}
}

// NewGeneric is any provider, from its endpoints. Without scopes it asks for
// openid, email and offline_access.
func NewGeneric(name, clientID, clientSecret string, endpoints Endpoints, scopes []string) Provider {
	if len(scopes) == 0 {
		scopes = []string{"openid", "email", "offline_access"}
	}
	if name = strings.TrimSpace(name); name == "" {
		name = "OpenID"
	}
	return Provider{
		Kind:         Generic,
		Name:         name,
		ClientID:     strings.TrimSpace(clientID),
		ClientSecret: clientSecret,
		AuthURL:      endpoints.AuthURL,
		TokenURL:     endpoints.TokenURL,
		Scopes:       scopes,
		Issuer:       endpoints.Issuer,
	}
}

// Validate checks the client id and the endpoints (https, or http on this
// machine only).
func (p Provider) Validate() error {
	if strings.TrimSpace(p.ClientID) == "" {
		return apperr.NewInvalid("The OAuth client id is missing.")
	}
	if _, err := CheckEndpoint(p.AuthURL); err != nil {
		return err
	}
	_, err := CheckEndpoint(p.TokenURL)
	return err
}

func (p Provider) wantsOpenID() bool { return slices.Contains(p.Scopes, "openid") }

// MailServers are those of a provider's accounts, as the account of email;
// false for generic providers.
func MailServers(kind Kind, email string) (model.AccountConfig, bool) {
	email = netx.LowerASCII(strings.TrimSpace(email))
	// Neither offers ManageSieve.
	account := model.AccountConfig{Email: email, Username: email, SMTPAuth: true}
	switch kind {
	case Google:
		account.IMAP = model.Endpoint{Host: "imap.gmail.com", Port: 993, Security: model.SecurityTLS}
		account.SMTP = model.Endpoint{Host: "smtp.gmail.com", Port: 465, Security: model.SecurityTLS}
	case Microsoft:
		account.IMAP = model.Endpoint{Host: "outlook.office365.com", Port: 993, Security: model.SecurityTLS}
		account.SMTP = model.Endpoint{Host: "smtp.office365.com", Port: 587, Security: model.SecurityStartTLS}
	default:
		return model.AccountConfig{}, false
	}
	return account, true
}

// CheckEndpoint reads a provider address: https, or http to this machine (a
// provider run for development or tests), never with credentials in it.
func CheckEndpoint(text string) (*url.URL, error) {
	u, err := netx.ParseURL(strings.TrimSpace(text))
	if err != nil {
		return nil, apperr.NewInvalid("Invalid OAuth provider address.").WithDetail(text)
	}
	host := strings.ToLower(u.Hostname())
	ip, err := netip.ParseAddr(host)
	loopback := host == "localhost" || err == nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return nil, apperr.NewInvalid("OAuth provider addresses must start with https://.").WithDetail(text)
	}
	if u.User != nil {
		return nil, apperr.NewInvalid("Invalid OAuth provider address.").WithDetail(text)
	}
	return u, nil
}

// AuthRequest is one authorization request: the URL to open in the browser
// and what the answer is checked against. The secrets stay with whoever
// started it (the desktop's sign-in, the web server's pre-session).
type AuthRequest struct {
	URL         string `json:"-"`
	State       string `json:"-"`
	Nonce       string `json:"-"`
	Verifier    string `json:"-"`
	RedirectURI string
}

// NewAuthRequest makes a request with fresh secrets. loginHint is the
// address to suggest at the provider, empty for none.
func NewAuthRequest(p Provider, redirectURI, loginHint string) (*AuthRequest, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	u, err := CheckEndpoint(p.AuthURL)
	if err != nil {
		return nil, err
	}
	r := &AuthRequest{State: RandomToken(32), Nonce: RandomToken(24), Verifier: newVerifier(), RedirectURI: redirectURI}
	params := [][2]string{
		{"response_type", "code"},
		{"client_id", p.ClientID},
		{"redirect_uri", redirectURI},
		{"scope", strings.Join(p.Scopes, " ")},
		{"state", r.State},
		{"code_challenge", challenge(r.Verifier)},
		{"code_challenge_method", "S256"},
	}
	if p.wantsOpenID() {
		params = append(params, [2]string{"nonce", r.Nonce})
	}
	if hint := strings.TrimSpace(loginHint); hint != "" {
		params = append(params, [2]string{"login_hint", hint})
	}
	query := formEncode(append(params, p.AuthParams...))
	if u.RawQuery != "" {
		query = u.RawQuery + "&" + query
	}
	u.RawQuery = query
	r.URL = u.String()
	return r, nil
}

// String leaves the secrets out.
func (r AuthRequest) String() string {
	return fmt.Sprintf("AuthRequest{RedirectURI:%q ...}", r.RedirectURI)
}

func (r AuthRequest) GoString() string { return r.String() }

// CheckState checks the state the browser brought back, empty for none.
func (r *AuthRequest) CheckState(state string) error {
	if state == "" || !same(state, r.State) {
		return apperr.New(apperr.Auth, "The sign-in answer does not match the sign-in that was started.").WithCode(CodeState)
	}
	return nil
}

// formEncode writes names and values as application/x-www-form-urlencoded,
// in their order.
func formEncode(pairs [][2]string) string {
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(p[0]) + "=" + url.QueryEscape(p[1]))
	}
	return b.String()
}

// AuthorizationError is the error a provider sent back to the redirect URI
// instead of a code, with its description, empty for none.
func AuthorizationError(code, description string) error {
	detail := code
	if description != "" {
		detail += ": " + description
	}
	detail = cleanText(detail)
	switch code {
	case "access_denied", "consent_required", "interaction_required":
		return apperr.New(apperr.Auth, "Access was not allowed at the provider.").WithCode(CodeDenied).WithDetail(detail)
	}
	return apperr.New(apperr.Auth, "The provider refused the sign-in.").WithCode(CodeFailed).WithDetail(detail)
}

// Refused is the error for a mail server (what: "mail server", "outgoing
// server") that refused a token: challenge is the JSON error it sent, nil for
// none, and text its final answer.
func Refused(what string, challenge *SASLError, text string) error {
	lower, detail := strings.ToLower(text), cleanText(text)
	switch {
	case strings.Contains(lower, "not enabled for imap"), strings.Contains(lower, "imap is disabled"),
		strings.Contains(lower, "imap access is disabled"):
		return apperr.New(apperr.Auth, "IMAP is turned off for this account.").WithCode(CodeIMAPDisabled).WithDetail(detail)
	case challenge != nil && challenge.IsScope():
		return apperr.New(apperr.Auth, "The "+what+" says the sign-in lacks the mail permissions.").WithCode(CodeScope).WithDetail(detail)
	}
	return apperr.New(apperr.Auth, "The "+what+" refused the sign-in token.").WithCode(CodeRejected).WithDetail(detail)
}

// cleanText keeps the start of a text from a server, on one line.
func cleanText(s string) string {
	n := 0
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || n >= 300 {
			return -1
		}
		n++
		return r
	}, s)
}

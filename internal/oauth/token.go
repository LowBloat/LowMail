package oauth

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/netx"
)

const (
	// httpTimeout is how long any request to the provider may take.
	httpTimeout = 20 * time.Second
	// maxBody is the largest answer read from the provider.
	maxBody = 256 << 10
	// defaultLifetime is assumed when the token answer gives none.
	defaultLifetime = time.Hour
	// maxLifetime bounds nonsense; no access token lasts that long.
	maxLifetime = 10 * 365 * 24 * time.Hour
	// clockSkew is the clock difference tolerated when checking an ID
	// token's expiry.
	clockSkew = 5 * time.Minute
)

// Endpoints of a provider, from OpenID discovery or typed in.
type Endpoints struct {
	AuthURL  string
	TokenURL string
	// Issuer is empty when not known.
	Issuer string
}

// Discover reads <issuer>/.well-known/openid-configuration (OpenID Connect
// Discovery 1.0). The answer must name the same issuer.
func Discover(ctx context.Context, issuer string) (Endpoints, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	u, err := CheckEndpoint(issuer + "/.well-known/openid-configuration")
	if err != nil {
		return Endpoints{}, err
	}
	status, body, err := send(ctx, http.MethodGet, u.String(), "")
	if err != nil {
		return Endpoints{}, err
	}
	if status/100 != 2 {
		return Endpoints{}, apperr.NewNotFound("The OpenID provider's configuration was not found.").WithDetail(netx.HTTPStatus(status))
	}
	doc, err := parseObject(body)
	if err != nil {
		return Endpoints{}, apperr.NewServer("The OpenID configuration is not valid JSON.").WithDetail(err.Error())
	}
	found := Endpoints{AuthURL: doc.text("authorization_endpoint"), TokenURL: doc.text("token_endpoint"), Issuer: doc.text("issuer")}
	switch {
	case strings.TrimRight(found.Issuer, "/") != issuer:
		return Endpoints{}, apperr.NewServer("The OpenID configuration belongs to another issuer.").WithDetail(found.Issuer)
	case found.AuthURL == "":
		return Endpoints{}, apperr.NewServer("The provider has no authorization endpoint.")
	case found.TokenURL == "":
		return Endpoints{}, apperr.NewServer("The provider has no token endpoint.")
	}
	for _, endpoint := range []string{found.AuthURL, found.TokenURL} {
		if _, err := CheckEndpoint(endpoint); err != nil {
			return Endpoints{}, err
		}
	}
	return found, nil
}

// Grant is a token endpoint answer.
type Grant struct {
	AccessToken string `json:"-"`
	// RefreshToken is empty when the provider gave none.
	RefreshToken string `json:"-"`
	// ExpiresIn is how long the access token lasts from when it was given.
	ExpiresIn time.Duration `json:"-"`
	// IDToken is empty when there is none.
	IDToken string `json:"-"`
	// Scope lists the granted scopes, when the provider says.
	Scope string `json:"-"`
}

// String shows no token.
func (g Grant) String() string {
	refresh := ""
	if g.RefreshToken != "" {
		refresh = "[hidden]"
	}
	return fmt.Sprintf("Grant{RefreshToken:%s ExpiresIn:%s Scope:%q ...}", refresh, g.ExpiresIn, g.Scope)
}

func (g Grant) GoString() string { return g.String() }

// CheckScopes fails when the provider says it granted fewer scopes than mail
// needs.
func (g Grant) CheckScopes(p Provider) error {
	if g.Scope == "" {
		return nil
	}
	granted := map[string]bool{}
	for _, s := range strings.Fields(g.Scope) {
		granted[strings.ToLower(s)] = true
	}
	var missing []string
	for _, s := range p.MailScopes {
		if !granted[strings.ToLower(s)] {
			missing = append(missing, s)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return apperr.New(apperr.Auth, "Permission to read and send mail was not granted.").
		WithCode(CodeScope).WithDetail(strings.Join(missing, " "))
}

func parseGrant(body []byte) (Grant, error) {
	failed := func(message, detail string) (Grant, error) {
		return Grant{}, apperr.NewServer(message).WithCode(CodeFailed).WithDetail(detail)
	}
	answer, err := parseObject(body)
	if err != nil {
		return failed("The provider's token answer is not valid JSON.", err.Error())
	}
	g := Grant{
		AccessToken:  answer.text("access_token"),
		RefreshToken: answer.text("refresh_token"),
		ExpiresIn:    lifetime(answer["expires_in"]),
		IDToken:      answer.text("id_token"),
		Scope:        answer.text("scope"),
	}
	if g.AccessToken == "" {
		return failed("The provider sent no access token.", "")
	}
	if kind := answer.text("token_type"); kind != "" && !strings.EqualFold(kind, "bearer") {
		return failed("The provider sent a token of an unknown type.", kind)
	}
	return g, nil
}

// lifetime reads expires_in: seconds, in a number or (some providers) a
// string.
func lifetime(v jsontext.Value) time.Duration {
	seconds, err := strconv.ParseUint(cmp.Or(textOf(v), string(v)), 10, 64)
	if err != nil {
		return defaultLifetime
	}
	return time.Duration(min(seconds, uint64(maxLifetime/time.Second))) * time.Second
}

// ExchangeCode exchanges an authorization code (with its PKCE verifier) for
// tokens.
func ExchangeCode(ctx context.Context, p Provider, request *AuthRequest, code string) (Grant, error) {
	return tokenRequest(ctx, p, false, [][2]string{
		{"grant_type", "authorization_code"},
		{"code", code},
		{"redirect_uri", request.RedirectURI},
		{"code_verifier", request.Verifier},
	})
}

// refresh gets a new access token for a refresh token.
func refresh(ctx context.Context, p Provider, refreshToken string) (Grant, error) {
	return tokenRequest(ctx, p, true, [][2]string{{"grant_type", "refresh_token"}, {"refresh_token", refreshToken}})
}

func tokenRequest(ctx context.Context, p Provider, refreshing bool, params [][2]string) (Grant, error) {
	u, err := CheckEndpoint(p.TokenURL)
	if err != nil {
		return Grant{}, err
	}
	params = append(params, [2]string{"client_id", p.ClientID})
	if p.ClientSecret != "" {
		params = append(params, [2]string{"client_secret", p.ClientSecret})
	}
	status, body, err := send(ctx, http.MethodPost, u.String(), formEncode(params))
	if err != nil {
		return Grant{}, err
	}
	if status/100 == 2 {
		return parseGrant(body)
	}
	answer, _ := parseObject(body)
	code := answer.text("error")
	detail := netx.HTTPStatus(status)
	if code != "" {
		detail = code + ": " + cleanText(answer.text("error_description"))
	}
	refusal := apperr.New(apperr.Auth, "The sign-in provider refused LowMail.").WithCode(CodeFailed)
	switch {
	case code == "invalid_grant" && refreshing:
		refusal = apperr.New(apperr.Auth, "The sign-in expired or access was revoked. Sign in again.").WithCode(CodeRevoked)
	case code == "invalid_grant":
		refusal = apperr.New(apperr.Auth, "The sign-in code was refused. Try again.").WithCode(CodeState)
	case code == "invalid_scope":
		refusal = apperr.New(apperr.Auth, "The provider refused the mail permissions.").WithCode(CodeScope)
	case status >= 500:
		refusal = apperr.New(apperr.Network, "The sign-in provider is not answering properly.")
	}
	return Grant{}, refusal.WithDetail(detail)
}

// send makes one request to the provider: a form when there is one.
func send(ctx context.Context, method, address, form string) (status int, body []byte, err error) {
	client := netx.NewHTTPClient(netx.HTTPOptions{Timeout: httpTimeout, ConnectTimeout: 10 * time.Second, AllowPrivate: true})
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(form))
	if err != nil {
		return 0, nil, apperr.NewInternal("The HTTP client could not start.").WithDetail(err.Error())
	}
	req.Header.Set("Accept", "application/json")
	if form != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := client.Do(req)
	if err == nil {
		defer resp.Body.Close()
		body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	}
	if err != nil {
		message := "Could not reach the sign-in provider."
		if netx.IsTimeout(err) {
			message = "The sign-in provider did not answer in time."
		}
		// The text has the address, which never carries a token here.
		return 0, nil, apperr.New(apperr.Network, message).WithDetail(err.Error())
	}
	if len(body) > maxBody {
		return 0, nil, apperr.NewServer("The sign-in provider's answer is too large.").WithCode(CodeFailed)
	}
	return resp.StatusCode, body, nil
}

// object is a JSON object of whatever a provider sent.
type object map[string]jsontext.Value

// parseObject reads an object; other valid JSON is one without members.
func parseObject(b []byte) (object, error) {
	lenient := jsontext.AllowDuplicateNames(true)
	var o object
	if err := json.Unmarshal(b, &o, lenient); err != nil && !jsontext.Value(b).IsValid(lenient) {
		return nil, err
	}
	return o, nil
}

func (o object) text(name string) string { return textOf(o[name]) }

// textOf is a JSON string's value; "" for anything else.
func textOf(v jsontext.Value) (s string) {
	if v.Kind() == '"' {
		json.Unmarshal(v, &s)
	}
	return s
}

// SignedIn is who signed in, from the ID token.
type SignedIn struct {
	Email string
	Name  *string
}

// ReadIDToken reads the address from an ID token that came straight from the
// token endpoint over TLS, which vouches for its origin (OpenID Connect Core
// 3.1.3.7), so the signature is not checked; the audience, expiry, nonce and
// issuer are. Signing in to the mail server with the access token is the
// real check: the server refuses a token for another mailbox.
func ReadIDToken(p Provider, idToken, nonce string) (SignedIn, error) {
	bad := func(why string) (SignedIn, error) {
		return SignedIn{}, apperr.New(apperr.Auth, "The provider's ID token is not valid.").WithCode(CodeFailed).WithDetail(why)
	}
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return bad("not a JWT")
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return bad("payload")
	}
	claims, err := parseObject(payload)
	if err != nil {
		return bad("payload JSON")
	}
	if !claims.isFor(p.ClientID) {
		return bad("audience")
	}
	var expires int64
	if json.Unmarshal(claims["exp"], &expires) != nil || expires < time.Now().Add(-clockSkew).Unix() {
		return bad("expired")
	}
	if p.wantsOpenID() && (nonce == "" || !same(claims.text("nonce"), nonce)) {
		return bad("nonce")
	}
	issuer := claims.text("iss")
	switch p.Kind {
	case Google:
		if issuer != "https://accounts.google.com" && issuer != "accounts.google.com" {
			return bad("issuer")
		}
	case Microsoft:
		// Of any tenant.
		if !strings.HasPrefix(issuer, "https://login.microsoftonline.com/") || !strings.HasSuffix(issuer, "/v2.0") {
			return bad("issuer")
		}
	default:
		if p.Issuer != "" && strings.TrimRight(p.Issuer, "/") != strings.TrimRight(issuer, "/") {
			return bad("issuer")
		}
	}
	if string(claims["email_verified"]) == "false" || claims.text("email_verified") == "false" {
		return SignedIn{}, apperr.New(apperr.Auth, "The provider has not verified this e-mail address.").WithCode(CodeNoEmail)
	}
	email := claims.text("email")
	if email == "" && p.Kind == Microsoft {
		// Work accounts without a mailbox address in email.
		email = cmp.Or(claims.text("preferred_username"), claims.text("upn"))
	}
	who := SignedIn{Email: netx.LowerASCII(strings.TrimSpace(email))}
	if address.Validate(who.Email) != nil {
		return SignedIn{}, apperr.New(apperr.Auth, "The provider did not say which e-mail address signed in.").WithCode(CodeNoEmail)
	}
	if name := claims.text("name"); strings.TrimSpace(name) != "" {
		who.Name = &name
	}
	return who, nil
}

// isFor reports that the aud claim, one name or a list, names the client.
func (o object) isFor(client string) bool {
	audience := []jsontext.Value{o["aud"]}
	if o["aud"].Kind() == '[' {
		json.Unmarshal(o["aud"], &audience)
	}
	for _, a := range audience {
		if client != "" && textOf(a) == client {
			return true
		}
	}
	return false
}

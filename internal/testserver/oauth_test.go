package testserver_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// startOAuth runs a server with the stub OAuth server, for a client with the
// secret unless it is "".
func startOAuth(t *testing.T, secret string) *testserver.Server {
	t.Helper()
	return start(t, withoutSeed, func(c *testserver.Config) {
		oauth := testserver.DefaultOAuthConfig()
		oauth.ClientSecret = secret
		c.OAuth = &oauth
	})
}

func xoauth2(user, token string) string {
	return wire.EncodeBase64([]byte("user=" + user + "\x01auth=Bearer " + token + "\x01\x01"))
}

func oauthBearer(user, token string) string {
	return wire.EncodeBase64([]byte("n,a=" + user + ",\x01host=localhost\x01port=1\x01auth=Bearer " + token + "\x01\x01"))
}

// challenged checks the challenge that says why a token is refused.
func challenged(t *testing.T, challenge, want string) {
	t.Helper()
	raw, _ := wire.DecodeBase64([]byte(challenge))
	var reason struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &reason); err != nil || reason.Status != want {
		t.Errorf("challenge %q: %v, want %s", challenge, err, want)
	}
}

func TestIMAPTakesTokens(t *testing.T) {
	server := startOAuth(t, "")
	token := server.IssueToken(alice, time.Minute)
	c := connect(t, server.IMAPAddr())
	expect := func(prefix string) string {
		t.Helper()
		line := c.line()
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			t.Fatalf("got %q, want %s", line, prefix)
		}
		return rest
	}
	if greeting := c.line(); !strings.Contains(greeting, "AUTH=XOAUTH2") || !strings.Contains(greeting, "AUTH=OAUTHBEARER") {
		t.Errorf("greeting %q", greeting)
	}
	// A token of another user: the error as a challenge, then NO.
	c.send("a1 AUTHENTICATE XOAUTH2 " + xoauth2(bob, token) + "\r\n")
	challenged(t, expect("+ "), "invalid_token")
	c.send("\r\n")
	expect("a1 NO")
	// Without an initial response.
	c.send("a2 AUTHENTICATE OAUTHBEARER\r\n")
	if rest := expect("+ "); rest != "" {
		t.Errorf("challenge %q", rest)
	}
	c.send(oauthBearer(alice, token) + "\r\n")
	expect("a2 OK")
	c.send("a3 SELECT INBOX\r\n")
	c.until("a3 OK")

	// Expired and revoked tokens.
	c = connect(t, server.IMAPAddr())
	c.line()
	expired, revoked := server.IssueToken(alice, 0), server.IssueToken(alice, time.Minute)
	server.RevokeTokens(alice)
	for i, token := range []string{expired, revoked} {
		c.send(fmt.Sprintf("b%d AUTHENTICATE XOAUTH2 %s\r\n", i, xoauth2(alice, token)))
		challenged(t, expect("+ "), "invalid_token")
		c.send("\r\n")
		expect(fmt.Sprintf("b%d NO", i))
	}
	// A token without the mail scope, which the user did not allow.
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	redirect, err := server.ApproveAuthorization("http://stub/authorize?"+authorization(verifier).Encode(), alice, false)
	if err != nil {
		t.Fatal(err)
	}
	grant := oauthClient{t, server}.token(200, codeForm(redirect, verifier))
	if grant["scope"] != "openid email" {
		t.Errorf("scope %q", grant["scope"])
	}
	c.send("b2 AUTHENTICATE OAUTHBEARER " + oauthBearer(alice, grant["access_token"].(string)) + "\r\n")
	challenged(t, expect("+ "), "insufficient_scope")
	c.send("AQ==\r\n")
	expect("b2 NO")
}

func TestSMTPTakesTokens(t *testing.T) {
	server := startOAuth(t, "")
	c := connectSMTP(t, server)
	if ehlo := c.command("EHLO test", "250"); !strings.Contains(ehlo, "AUTH PLAIN LOGIN XOAUTH2 OAUTHBEARER") {
		t.Errorf("EHLO: %q", ehlo)
	}
	challenged(t, c.command("AUTH XOAUTH2 "+xoauth2(alice, "nope"), "334 ")[4:], "invalid_token")
	c.command("", "535")
	c.command("AUTH OAUTHBEARER "+oauthBearer(alice, server.IssueToken(alice, time.Minute)), "235")
	c.command("MAIL FROM:<alice@lowmail.test>", "250")
}

func TestSieveTakesTokens(t *testing.T) {
	server := startOAuth(t, "")
	c := connect(t, server.SieveAddr())
	c.until("OK")
	c.send(`AUTHENTICATE "XOAUTH2" "` + xoauth2(alice, "bad") + "\"\r\n")
	challenge := c.line()
	if !strings.HasPrefix(challenge, `"`) {
		t.Errorf("challenge %s", challenge)
	}
	challenged(t, strings.Trim(challenge, `"`), "invalid_token")
	c.send("\"\"\r\n")
	if reply := c.line(); !strings.HasPrefix(reply, "NO") {
		t.Errorf("got %q", reply)
	}
	c.send(`AUTHENTICATE "OAUTHBEARER" "` + oauthBearer(alice, server.IssueToken(alice, time.Minute)) + "\"\r\nLISTSCRIPTS\r\n")
	c.until("OK")
	if reply := c.line(); !strings.HasPrefix(reply, "OK") {
		t.Errorf("LISTSCRIPTS: %q", reply)
	}
}

// oauthClient is the browser and the client of the stub OAuth server.
type oauthClient struct {
	t      *testing.T
	server *testserver.Server
}

// do sends a GET request, or a POST request with a form.
func (c oauthClient) do(want int, path string, form url.Values) (body, location string) {
	c.t.Helper()
	method := http.MethodGet
	if form != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(c.t.Context(), method, c.server.OAuthIssuer()+path, strings.NewReader(form.Encode()))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// The transport does not follow redirects.
	res, err := (&http.Transport{}).RoundTrip(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	if res.StatusCode != want || !res.Close || res.Header.Get("Cache-Control") != "no-store" {
		c.t.Errorf("%s: %s %v, want %d: %s", path, res.Status, res.Header, want, raw)
	}
	return string(raw), res.Header.Get("Location")
}

func (c oauthClient) token(want int, form url.Values) map[string]any {
	c.t.Helper()
	body, _ := c.do(want, "/token", form)
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		c.t.Fatalf("%s: %v", body, err)
	}
	return out
}

// page opens the sign-in page and returns it with the id in its form.
func (c oauthClient) page(query url.Values) (body, id string) {
	c.t.Helper()
	body, _ = c.do(200, "/authorize?"+query.Encode(), nil)
	return body, pageID(c.t, body)
}

func pageID(t *testing.T, body string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, `name="request" value="`)
	if !ok {
		t.Fatalf("no form: %s", body)
	}
	id, _, _ := strings.Cut(rest, `"`)
	return id
}

func authorization(verifier string) url.Values {
	challenge := sha256.Sum256([]byte(verifier))
	return url.Values{
		"response_type": {"code"}, "client_id": {"lowmail-test"}, "redirect_uri": {"http://127.0.0.1:9/cb"},
		"state": {"st8"}, "nonce": {"n0"}, "scope": {"openid email mail"}, "login_hint": {alice},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}
}

// codeForm trades the code in the redirect.
func codeForm(redirect, verifier string) url.Values {
	_, rest, _ := strings.Cut(redirect, "code=")
	code, _, _ := strings.Cut(rest, "&")
	return url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {"http://127.0.0.1:9/cb"},
		"client_id": {"lowmail-test"}, "code_verifier": {verifier},
	}
}

func TestOAuthCodeFlowWithPKCE(t *testing.T) {
	server := startOAuth(t, "s3cret")
	c := oauthClient{t, server}
	issuer := server.OAuthIssuer()
	body, _ := c.do(200, "/.well-known/openid-configuration", nil)
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc["issuer"] != issuer || doc["token_endpoint"] != issuer+"/token" {
		t.Errorf("%s: %v", body, err)
	}

	verifier := strings.Repeat("a", 43) + "-verifier"
	signIn := func() (redirect string) {
		t.Helper()
		page, id := c.page(authorization(verifier))
		if !strings.Contains(page, `value="alice@lowmail.test"`) {
			t.Errorf("no login hint: %s", page)
		}
		_, redirect = c.do(302, "/authorize", url.Values{"request": {id}, "email": {alice}, "mail": {"on"}, "decision": {"allow"}})
		if !strings.HasPrefix(redirect, "http://127.0.0.1:9/cb?code=") || !strings.HasSuffix(redirect, "&state=st8") {
			t.Errorf("redirect %s", redirect)
		}
		return redirect
	}
	// Without the secret and then with a wrong verifier, which uses up the
	// code.
	form := codeForm(signIn(), verifier)
	c.token(401, form)
	form.Set("client_secret", "s3cret")
	form.Set("code_verifier", "wrong-verifier-wrong-verifier-wrong-verifier")
	if refusal := c.token(400, form); refusal["error"] != "invalid_grant" {
		t.Errorf("got %v", refusal)
	}
	form.Set("code_verifier", verifier)
	c.token(400, form)

	// Another sign-in, done right.
	form = codeForm(signIn(), verifier)
	form.Set("client_secret", "s3cret")
	grant := c.token(200, form)
	if grant["token_type"] != "Bearer" || grant["expires_in"] != 3600.0 || grant["scope"] != "openid email mail" {
		t.Errorf("grant %v", grant)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(grant["id_token"].(string), ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil || claims["email"] != alice || claims["nonce"] != "n0" || claims["aud"] != "lowmail-test" {
		t.Errorf("claims %s: %v", raw, err)
	}

	// The mail servers take the access token.
	smtp := connectSMTP(t, server)
	smtp.command("AUTH XOAUTH2 "+xoauth2(alice, grant["access_token"].(string)), "235")

	// Refresh tokens change every time: the old one does not work any more.
	refresh := func(token any) url.Values {
		return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token.(string)}, "client_id": {"lowmail-test"}, "client_secret": {"s3cret"}}
	}
	server.SetTokenLifetime(time.Minute)
	next := c.token(200, refresh(grant["refresh_token"]))
	if next["refresh_token"] == grant["refresh_token"] || next["expires_in"] != 60.0 {
		t.Errorf("grant %v", next)
	}
	c.token(400, refresh(grant["refresh_token"]))
	server.RevokeTokens(alice)
	if refusal := c.token(400, refresh(next["refresh_token"])); refusal["error"] != "invalid_grant" {
		t.Errorf("got %v", refusal)
	}
	if n := server.TokenRequests(); n != 7 {
		t.Errorf("%d token requests", n)
	}
}

func TestOAuthDenialAndBadRequests(t *testing.T) {
	c := oauthClient{t, startOAuth(t, "")}
	good := func(changes ...string) url.Values {
		q := authorization("verifier")
		for i := 0; i < len(changes); i += 2 {
			q.Set(changes[i], changes[i+1])
		}
		return q
	}
	_, id := c.page(good())
	if _, redirect := c.do(302, "/authorize", url.Values{"request": {id}, "email": {""}, "decision": {"deny"}}); redirect != "http://127.0.0.1:9/cb?error=access_denied&state=st8" {
		t.Errorf("redirect %s", redirect)
	}
	// No PKCE, or another client: a page and never a redirect.
	for _, bad := range []url.Values{good("code_challenge_method", "plain"), good("client_id", "other")} {
		if page, redirect := c.do(400, "/authorize?"+bad.Encode(), nil); redirect != "" || !strings.Contains(page, "Invalid request") {
			t.Errorf("redirect %q: %s", redirect, page)
		}
	}
	// Who types an unknown account can try again.
	_, id = c.page(good())
	page, _ := c.do(200, "/authorize", url.Values{"request": {id}, "email": {"eve@lowmail.test"}, "decision": {"allow"}})
	if !strings.Contains(page, "Unknown account") {
		t.Errorf("page %s", page)
	}
	c.do(302, "/authorize", url.Values{"request": {pageID(t, page)}, "email": {alice}, "decision": {"allow"}})
	c.do(404, "/authorize/", nil)
}

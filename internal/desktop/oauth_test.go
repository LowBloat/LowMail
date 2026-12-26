package desktop

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/secrets"
	"github.com/LowBloat/LowMail/internal/testserver"
)

const alice = "alice@lowmail.test"

func startProvider(t *testing.T) *testserver.Server {
	t.Helper()
	config := testserver.DefaultConfig()
	config.IMAPPort, config.SMTPPort, config.SievePort, config.DAVPort = 0, 0, 0, 0
	provider := testserver.DefaultOAuthConfig()
	config.OAuth = &provider
	server, err := testserver.Start(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Shutdown)
	return server
}

// browse makes the app's browser the user who allows the access as email.
func (a *testApp) browse(server *testserver.Server, email string) {
	a.openURL = func(address string) error {
		redirect, err := server.ApproveAuthorization(address, email, true)
		if err != nil {
			return err
		}
		go func() {
			response, err := http.Get(redirect)
			if err != nil {
				a.t.Error(err)
				return
			}
			defer response.Body.Close()
			if page, _ := io.ReadAll(response.Body); !strings.Contains(string(page), "Pode fechar") {
				a.t.Errorf("the browser shows %s", page)
			}
		}()
		return nil
	}
}

func (a *testApp) signInWith(server *testserver.Server, account string) signInResult {
	a.t.Helper()
	var result signInResult
	answer := a.mustCall("oauth_sign_in", `{"request":{"provider":"generic","account":"`+account+`","email":null,"issuer":"`+
		server.OAuthIssuer()+`","clientId":"lowmail-test","scopes":"openid email mail offline_access","doneText":"Pode fechar"}}`)
	if err := json.Unmarshal([]byte(answer), &result); err != nil {
		a.t.Fatal(err)
	}
	return result
}

func TestProviderSignIn(t *testing.T) {
	server := startProvider(t)
	a := newTestApp(t)
	a.browse(server, alice)
	result := a.signInWith(server, "")
	if result.Email != alice || result.Provider != oauth.Generic || result.ProviderName != "127.0.0.1" ||
		result.Account == nil || result.Account.Email != alice || result.Grant == "" {
		t.Fatalf("signed in: %+v", result)
	}

	// Testing the servers keeps the sign-in.
	var token string
	a.App.testAccount = func(ctx context.Context, _ model.AccountConfig, c oauth.Credentials) (err error) {
		token, err = oauth.SignIn(ctx, c, func(_ context.Context, secret oauth.Secret) (string, error) {
			return secret.Value, nil
		})
		return err
	}
	a.mustCall("account_test", `{"account":{"email":"`+alice+`"},"oauthGrant":"`+result.Grant+`"}`)
	if token == "" {
		t.Error("no access token")
	}

	// Another address does not take it, and it is gone then.
	_, err := a.call("account_save", `{"account":{"email":"bia@lowmail.test"},"oauthGrant":"`+result.Grant+`"}`)
	if err == nil || err.Message != "You signed in as alice@lowmail.test, not bia@lowmail.test." {
		t.Errorf("another address: %+v", err)
	}
	if got := a.mustCall("accounts_list", ""); got != "[]" {
		t.Errorf("saved %s", got)
	}
	save := func(grant string) (string, *apperr.Error) {
		return a.call("account_save", `{"account":{"email":"Alice@lowmail.test","username":"other"},"oauthGrant":"`+grant+`"}`)
	}
	if _, err := save(result.Grant); err == nil || err.Code != oauth.CodeState {
		t.Errorf("used twice: %+v", err)
	}

	answer, err := save(a.signInWith(server, "").Grant)
	if err != nil {
		t.Fatal(err)
	}
	var account model.AccountConfig
	if jsonErr := json.Unmarshal([]byte(answer), &account); jsonErr != nil || account.Username != "Alice@lowmail.test" {
		t.Errorf("saved %s, %v", answer, jsonErr)
	}
	id := `{"id":"` + account.ID + `"}`
	if got := a.mustCall("account_oauth", id); got != `{"provider":"generic","name":"127.0.0.1","signedIn":true}` {
		t.Errorf("signs in with %s", got)
	}
	if got := a.mustCall("account_has_password", id); got != "true" {
		t.Errorf("has credentials: %s", got)
	}
	if a.keyring.Has(secrets.PasswordID(account.ID)) {
		t.Error("a password is saved too")
	}

	// Without the token the account asks to sign in again, with the settings
	// it has.
	a.keyring.Forget(secrets.TokenID(account.ID))
	if _, err := a.call("account_connect", id); err == nil || err.Code != oauth.CodeRequired || err.Message != "oauth-required" {
		t.Errorf("without a token: %+v", err)
	}
	if got := a.mustCall("account_oauth", id); !strings.Contains(got, `"signedIn":false`) {
		t.Errorf("without a token: %s", got)
	}
	again := a.mustCall("oauth_sign_in", `{"request":{"provider":"google","account":"`+account.ID+`","doneText":"Pode fechar"}}`)
	if err := json.Unmarshal([]byte(again), &result); err != nil || result.Provider != oauth.Generic {
		t.Fatalf("again: %s, %v", again, err)
	}
	a.mustCall("account_connect", `{"id":"`+account.ID+`","oauthGrant":"`+result.Grant+`"}`)
	if !a.keyring.Has(secrets.TokenID(account.ID)) {
		t.Error("the new token is not saved")
	}

	// A password takes its place.
	a.mustCall("account_save", `{"account":{"id":"`+account.ID+`","email":"`+alice+`"},"password":"x"}`)
	if got := a.mustCall("account_oauth", id); got != "null" {
		t.Errorf("after a password: %s", got)
	}
	if a.keyring.Has(secrets.TokenID(account.ID)) {
		t.Error("the token is still there")
	}
}

// The token endpoint gives a new refresh token each time: the last must be
// the one that is saved.
func TestRotatedTokenIsSaved(t *testing.T) {
	server := startProvider(t)
	server.SetTokenLifetime(time.Second) // Too short to use: it is refreshed at once.
	a := newTestApp(t)
	a.browse(server, alice)
	grant := a.signInWith(server, "").Grant
	use := func(c oauth.Credentials) {
		t.Helper()
		if _, err := oauth.SignIn(t.Context(), c, func(context.Context, oauth.Secret) (int, error) { return 0, nil }); err != nil {
			t.Fatal(err)
		}
	}
	before := a.signIns.pending[grant].grant.RefreshToken
	credentials, err := a.signIns.peek(grant)
	if err != nil {
		t.Fatal(err)
	}
	use(credentials)
	after := a.signIns.pending[grant].grant.RefreshToken
	if after == before {
		t.Fatal("the kept sign-in has the token that was used up")
	}
	account := model.AccountConfig{ID: "a", Email: alice}
	if err := a.saveGrant(grant, account); err != nil {
		t.Fatal(err)
	}
	if credentials, _, err = a.storedGrant("a"); err != nil {
		t.Fatal(err)
	}
	use(credentials)
	if saved, _ := a.keyring.Get(secrets.TokenID("a")); saved == after || saved == "" {
		t.Error("the new token was not saved")
	}
}

func TestSignInCanBeCancelled(t *testing.T) {
	server := startProvider(t)
	a := newTestApp(t)
	opened := make(chan struct{})
	a.openURL = func(string) error { opened <- struct{}{}; return nil }
	request := `{"request":{"provider":"generic","issuer":"` + server.OAuthIssuer() + `","clientId":"lowmail-test"}}`
	failed := make(chan *apperr.Error)
	signIn := func() { _, err := a.call("oauth_sign_in", request); failed <- err }
	check := func(what string) {
		t.Helper()
		if err := <-failed; err == nil || err.Kind != apperr.Auth || err.Message != "cancelled" || err.Code != oauth.CodeDenied {
			t.Errorf("%s: %+v", what, err)
		}
	}
	go signIn()
	<-opened
	go signIn() // The next one ends the one before.
	check("another sign-in")
	<-opened
	a.mustCall("oauth_cancel", "")
	check("cancelled")
	a.mustCall("oauth_cancel", "")

	a.openURL = func(string) error { return apperr.NewInternal("No browser.") }
	if _, err := a.call("oauth_sign_in", request); err == nil || err.Message != "Could not open the browser." || err.Detail != "No browser." {
		t.Errorf("without a browser: %+v", err)
	}
}

func TestSignInRequests(t *testing.T) {
	for _, name := range []string{"LOWMAIL_GOOGLE_CLIENT_ID", "LOWMAIL_MICROSOFT_CLIENT_ID"} {
		t.Setenv(name, "")
	}
	a := newTestApp(t)
	for request, want := range map[string]string{
		`{"provider":"yahoo"}`:                                   "Unknown sign-in provider.",
		`{"provider":"google"}`:                                  "This build has no Google client ID.",
		`{"provider":"microsoft"}`:                               "This build has no Microsoft client ID.",
		`{"provider":"generic"}`:                                 "Enter the provider's address (issuer).",
		`{"provider":"generic","issuer":" "}`:                    "Enter the provider's address (issuer).",
		`{"provider":"generic","issuer":"https://id.a.example"}`: "Enter the client ID.",
	} {
		if _, err := a.call("oauth_sign_in", `{"request":`+request+`}`); err == nil || err.Kind != apperr.Invalid || err.Message != want {
			t.Errorf("%s: %+v", request, err)
		}
	}
}

func TestProviders(t *testing.T) {
	t.Setenv("LOWMAIL_GOOGLE_CLIENT_ID", "")
	t.Setenv("LOWMAIL_MICROSOFT_CLIENT_ID", " id ")
	a := newTestApp(t)
	if got := a.mustCall("oauth_providers", `{"email":null}`); got != `{"available":[{"id":"microsoft","name":"Microsoft"},{"id":"generic","name":"OpenID"}],"suggested":null}` {
		t.Errorf("without Google: %s", got)
	}
	// The address is Google's, which this build cannot sign in with.
	if got := a.mustCall("oauth_providers", `{"email":"ana@gmail.com"}`); !strings.HasSuffix(got, `"suggested":null}`) {
		t.Errorf("suggested %s", got)
	}
	t.Setenv("LOWMAIL_GOOGLE_CLIENT_ID", "id")
	if got := a.mustCall("oauth_providers", `{"email":"ana@gmail.com"}`); !strings.HasSuffix(got, `"suggested":"google"}`) {
		t.Errorf("suggested %s", got)
	}
}

func TestConfigured(t *testing.T) {
	const name = "LOWMAIL_TEST_CLIENT_ID"
	if got := configured(name, " built "); got != "built" {
		t.Errorf("built in: %q", got)
	}
	t.Setenv(name, "")
	if got := configured(name, "built"); got != "" {
		t.Errorf("turned off by the environment: %q", got)
	}
}

func TestFinishedSignInsExpire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s signIns
		id := s.keep(&finishedSignIn{email: alice, received: time.Now()})
		time.Sleep(grantKept - time.Second)
		if _, err := s.find(id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		_, err := s.take(id)
		if e := apperr.From(err); e == nil || e.Kind != apperr.Auth || e.Code != oauth.CodeState || len(s.pending) != 0 {
			t.Errorf("after ten minutes: %v, %d kept", err, len(s.pending))
		}
	})
}

func TestIssuerHost(t *testing.T) {
	for issuer, want := range map[string]string{
		"https://id.example.com/realms/x": "id.example.com",
		"http://127.0.0.1:8080":           "127.0.0.1",
		"id.example.com":                  "id.example.com",
	} {
		if got := issuerHost(issuer); got != want {
			t.Errorf("%s: %s", issuer, got)
		}
	}
}

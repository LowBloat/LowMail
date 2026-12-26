package service

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/sieve"
	"github.com/LowBloat/LowMail/internal/smtp"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// The ways to sign in: over TLS, and with tokens in place of a password.

// secureProxy is the way to a server through TLS, with a certificate that
// nobody signed. begin gets both connections from the greeting to where TLS
// starts, and returns what the server says first inside it; nil: TLS from the
// first byte.
func secureProxy(t *testing.T, to model.Endpoint, begin func(client, server *bufio.ReadWriter) string) model.Endpoint {
	t.Helper()
	web := httptest.NewTLSServer(nil)
	config := &tls.Config{Certificates: web.TLS.Certificates}
	web.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				server, err := net.Dial("tcp", net.JoinHostPort(to.Host, fmt.Sprint(to.Port)))
				if err != nil {
					return
				}
				defer server.Close()
				back := bufio.NewReader(server)
				again := ""
				if begin != nil {
					again = begin(bufio.NewReadWriter(bufio.NewReader(client), bufio.NewWriter(client)), bufio.NewReadWriter(back, bufio.NewWriter(server)))
				}
				inside := tls.Server(client, config)
				defer inside.Close()
				io.WriteString(inside, again)
				go func() {
					defer server.Close()
					io.Copy(server, inside)
				}()
				io.Copy(inside, back)
			}()
		}
	}()
	at := endpoint(l.Addr().(*net.TCPAddr).AddrPort())
	at.Security = model.SecurityTLS
	if begin != nil {
		at.Security = model.SecurityStartTLS
	}
	return at
}

func say(to *bufio.ReadWriter, text string) {
	to.WriteString(text)
	to.Flush()
}

// beginIMAP answers STARTTLS itself; the test server does not have it.
func beginIMAP(client, server *bufio.ReadWriter) string {
	greeting, _ := server.ReadString('\n')
	say(client, greeting)
	for {
		line, err := client.ReadString('\n')
		tag, command, _ := strings.Cut(strings.TrimSpace(line), " ")
		if err != nil || command == "STARTTLS" {
			say(client, tag+" OK Begin TLS\r\n")
			return ""
		}
		say(server, line)
		for reply := ""; !strings.HasPrefix(reply, tag+" ") && err == nil; {
			reply, err = server.ReadString('\n')
			say(client, reply)
		}
	}
}

func beginSieve(client, server *bufio.ReadWriter) string {
	var offers strings.Builder
	for line, err := "", error(nil); !strings.HasPrefix(line, "OK") && err == nil; offers.WriteString(line) {
		line, err = server.ReadString('\n')
	}
	say(client, "\"STARTTLS\"\r\n"+offers.String())
	client.ReadString('\n')
	say(client, "OK \"Begin TLS\"\r\n")
	return offers.String()
}

func TestTLS(t *testing.T) {
	server := startServer(t)
	plain := options(t, server, alice).Account
	imaps, imapStartTLS := secureProxy(t, plain.IMAP, nil), secureProxy(t, plain.IMAP, beginIMAP)
	smtps, sieveStartTLS := secureProxy(t, plain.SMTP, nil), secureProxy(t, *plain.Sieve, beginSieve)
	through := func(imap model.Endpoint, lenient bool) func(o *Options) {
		return func(o *Options) {
			o.Account.IMAP, o.Account.SMTP, o.Account.Sieve = imap, smtps, &sieveStartTLS
			for _, at := range []*model.Endpoint{&o.Account.IMAP, &o.Account.SMTP, o.Account.Sieve} {
				at.AcceptInvalidCerts = lenient
			}
			o.PoolSize = 1
		}
	}
	// Only the user can say that a certificate nobody signed is fine.
	for _, at := range []model.Endpoint{imaps, imapStartTLS} {
		_, err := SignIn(t.Context(), options(t, server, alice, through(at, false)))
		wantError(t, err, apperr.TLS, "")
	}
	strict := options(t, server, alice, through(imaps, true))
	strict.Account.SMTP.AcceptInvalidCerts = false
	wantError(t, TestAccount(t.Context(), strict.Account, strict.Credentials), apperr.TLS, "Incoming mail works, but")

	for _, at := range []model.Endpoint{imaps, imapStartTLS} {
		o := options(t, server, alice, through(at, true))
		if err := TestAccount(t.Context(), o.Account, o.Credentials); err != nil {
			t.Fatal(describe(err))
		}
		c := open(t, o)
		page := mailPage(t, c, "INBOX", 5)
		must(c.message(t.Context(), "INBOX", page.UIDs[0], reading{}))(t)
		must(c.send(t.Context(), letter(t, c, "Over TLS"), true))(t)
		if out := server.Outbound(); !strings.Contains(string(out[len(out)-1].Raw), "Over TLS") {
			t.Errorf("sent %s", out[len(out)-1].Raw)
		}
		state := must(c.filters(t.Context()))(t)
		state.Filters.Vacation = sieve.Vacation{Enabled: true, Subject: "Fora", Body: "Volto logo", Days: 1}
		if err := c.saveFilters(t.Context(), &state.Filters); err != nil {
			t.Fatal(describe(err))
		}
		if !slices.ContainsFunc(server.SieveScripts(alice), func(s testserver.SieveScript) bool { return s.Active && strings.Contains(s.Content, "vacation") }) {
			t.Errorf("scripts %+v", server.SieveScripts(alice))
		}
		c.Close()
	}
}

// tokenServer is a mail server that takes access tokens, and the provider
// that gives them.
func tokenServer(t *testing.T) (*testserver.Server, oauth.Provider) {
	t.Helper()
	server := startServer(t, func(c *testserver.Config) {
		config := testserver.DefaultOAuthConfig()
		config.ClientSecret = "stub-secret"
		c.OAuth = &config
	})
	p := oauth.NewGeneric("Stub", "lowmail-test", "stub-secret", must(oauth.Discover(t.Context(), server.OAuthIssuer()))(t),
		[]string{"openid", "email", testserver.MailScope})
	p.MailScopes = []string{testserver.MailScope}
	return server, p
}

// grantFrom is a whole sign-in of alice at the provider.
func grantFrom(t *testing.T, server *testserver.Server, p oauth.Provider, mail bool) oauth.Grant {
	t.Helper()
	request := must(oauth.NewAuthRequest(p, "http://127.0.0.1:9/", alice))(t)
	redirect := must(url.Parse(must(server.ApproveAuthorization(request.URL, alice, mail))(t)))(t)
	if err := request.CheckState(redirect.Query().Get("state")); err != nil {
		t.Fatal(err)
	}
	grant := must(oauth.ExchangeCode(t.Context(), p, request, redirect.Query().Get("code")))(t)
	if who := must(oauth.ReadIDToken(p, grant.IDToken, request.Nonce))(t); who.Email != alice {
		t.Errorf("signed in as %+v", who)
	}
	return grant
}

func withTokens(p oauth.Provider, grant oauth.Grant) func(*Options) {
	return func(o *Options) {
		o.Credentials = oauth.WithTokens(oauth.NewTokenSource(p, grant.RefreshToken, &grant, nil))
	}
}

// useEverything reads, sends and gets the filters: the three servers.
func useEverything(t *testing.T, c *Client) {
	t.Helper()
	if page := mailPage(t, c, "INBOX", 5); len(page.Items) != 5 {
		t.Errorf("%d messages", len(page.Items))
	}
	must(c.send(t.Context(), letter(t, c, "token mail"), true))(t)
	must(c.filters(t.Context()))(t)
}

func TestTokens(t *testing.T) {
	server, p := tokenServer(t)
	grant := grantFrom(t, server, p, true)
	c := open(t, options(t, server, alice, withTokens(p, grant)))
	useEverything(t, c)
	// The code was exchanged once, and the first access token was enough.
	if n := server.TokenRequests(); n != 1 {
		t.Errorf("%d token requests", n)
	}
	if c.Credentials().Password() != "" {
		t.Error("a password, too")
	}
}

// The provider thinks that a token is good for an hour, and the server does
// not know it.
func TestRefusedTokens(t *testing.T) {
	server, p := tokenServer(t)
	stale := func() func(*Options) {
		grant := grantFrom(t, server, p, true)
		grant.AccessToken = "at-unknown"
		return withTokens(p, grant)
	}
	first := stale()
	before := server.TokenRequests()
	c := open(t, options(t, server, alice, first))
	if n := server.TokenRequests(); n != before+1 {
		t.Errorf("%d token requests to sign in", n-before)
	}
	useEverything(t, c)
	// Each server by itself.
	o := options(t, server, alice, stale())
	if err := smtp.Send(t.Context(), &o.Account, o.Credentials, alice, []string{bob}, []byte("Subject: retry\r\n\r\nHi\r\n")); err != nil {
		t.Error(describe(err))
	}
	o = options(t, server, alice, stale())
	must(sieve.Load(t.Context(), &o.Account, o.Credentials))(t)
}

func TestRevokedConsentAndMissingScope(t *testing.T) {
	server, p := tokenServer(t)
	signInError := func(grant oauth.Grant) *apperr.Error {
		t.Helper()
		_, err := SignIn(t.Context(), options(t, server, alice, withTokens(p, grant)))
		if err == nil {
			t.Fatal("signed in")
		}
		return apperr.From(err)
	}
	grant := grantFrom(t, server, p, true)
	server.RevokeTokens(alice)
	if e := signInError(grant); e.Kind != apperr.Auth || e.Code != oauth.CodeRevoked {
		t.Errorf("revoked: %+v", e)
	}
	// The user did not allow access to the mail. A new token would not help.
	grant = grantFrom(t, server, p, false)
	if e := apperr.From(grant.CheckScopes(p)); e == nil || e.Code != oauth.CodeScope {
		t.Errorf("scopes: %v", e)
	}
	before := server.TokenRequests()
	if e := signInError(grant); e.Code != oauth.CodeScope || server.TokenRequests() != before {
		t.Errorf("no permission: %+v, after %d token requests", e, server.TokenRequests()-before)
	}
}

func TestPasswordsBesideTokens(t *testing.T) {
	server, _ := tokenServer(t)
	useEverything(t, open(t, options(t, server, alice)))
	for _, password := range []string{"wrong", server.IssueToken(alice, time.Minute)} {
		_, err := SignIn(t.Context(), options(t, server, alice, func(o *Options) { o.Credentials = oauth.WithPassword(password) }))
		if wantError(t, err, apperr.Auth, ""); apperr.From(err).Code != "" {
			t.Errorf("code %q", apperr.From(err).Code)
		}
	}
}

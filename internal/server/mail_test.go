package server

import (
	"context"
	"net/netip"
	"testing"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/smtp"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// startMail starts the mail server for the tests and points config at it.
func startMail(t *testing.T, config *Config, oauth bool) *testserver.Server {
	t.Helper()
	c := testserver.DefaultConfig()
	c.IMAPPort, c.SMTPPort, c.SievePort = 0, 0, 0
	if oauth {
		c.OAuth = new(testserver.DefaultOAuthConfig())
	}
	mail, err := testserver.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mail.Shutdown)
	at := func(a netip.AddrPort) ServerTemplate {
		return ServerTemplate{Host: a.Addr().String(), Port: a.Port(), Security: model.SecurityNone}
	}
	config.IMAP, config.SMTP, config.Sieve = at(mail.IMAPAddr()), at(mail.SMTPAddr()), new(at(mail.SieveAddr()))
	return mail
}

// mailSignIn asks a real server whether the credentials are right.
func (e *webmail) mailSignIn(ctx context.Context, o service.Options) (mailClient, error) {
	if err := smtp.Test(ctx, &o.Account, o.Credentials); err != nil {
		return nil, err
	}
	return e.open(o), nil
}

// startReal is a webmail with real mail clients on the mail server for the
// tests.
func startReal(t *testing.T, configure ...func(*Config)) (*webmail, *testserver.Server) {
	t.Helper()
	needService(t)
	config := testConfig(t)
	mail := startMail(t, &config, false)
	for _, f := range configure {
		f(&config)
	}
	e := prepare(t, config)
	e.signIn = signIn
	e.listen(local(t))
	return e, mail
}

// needService skips the test while the engine has nothing but its API.
func needService(t *testing.T) {
	t.Helper()
	if _, err := service.SignIn(t.Context(), service.Options{}); err != nil && err.Error() == "Not implemented." {
		t.Skip("service.SignIn is not implemented yet")
	}
}

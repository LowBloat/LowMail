//go:build demo

package main

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/testserver"
)

// demo runs the server with a mail server of its own, everything in memory.
// Settings that are already in the environment stay.
func demo() error {
	config, err := demoMailConfig()
	if err != nil {
		return err
	}
	mail, err := testserver.Start(config)
	if err != nil {
		return err
	}
	defer mail.Shutdown()
	set := func(name, value string) {
		if _, ok := os.LookupEnv("LOWMAIL_" + name); !ok {
			os.Setenv("LOWMAIL_"+name, value)
		}
	}
	set("IMAP_HOST", mail.IMAPAddr().Addr().String())
	set("IMAP_PORT", strconv.Itoa(int(mail.IMAPAddr().Port())))
	set("IMAP_SECURITY", "none")
	set("SMTP_HOST", mail.SMTPAddr().Addr().String())
	set("SMTP_PORT", strconv.Itoa(int(mail.SMTPAddr().Port())))
	set("SMTP_SECURITY", "none")
	set("SIEVE_HOST", mail.SieveAddr().Addr().String())
	set("SIEVE_PORT", strconv.Itoa(int(mail.SieveAddr().Port())))
	set("SIEVE_SECURITY", "none")
	set("DAV_URL", "http://"+mail.DAVAddr().String()+"/")
	set("DOMAIN", "lowmail.test")
	set("LISTEN", "127.0.0.1:8480")
	if issuer := mail.OAuthIssuer(); issuer != "" {
		// The stub authorization server signs in the demo users too.
		set("OAUTH", "generic")
		set("OAUTH_GENERIC_ISSUER", issuer)
		set("OAUTH_GENERIC_CLIENT_ID", "lowmail-test")
		set("OAUTH_GENERIC_NAME", "Demo provider")
		set("OAUTH_GENERIC_SCOPES", "openid email offline_access "+testserver.MailScope)
		set("OAUTH_GENERIC_MAIL_SCOPES", testserver.MailScope)
		set("PUBLIC_URL", "http://"+os.Getenv("LOWMAIL_LISTEN"))
	}
	slog.Info("demo mail server running; sign in as alice@lowmail.test / alice or bob@lowmail.test / bob")
	return serve()
}

// demoMailConfig has the demo mail server's ports: LOWMAIL_DEMO_IMAP_PORT,
// LOWMAIL_DEMO_SMTP_PORT, LOWMAIL_DEMO_SIEVE_PORT and LOWMAIL_DEMO_DAV_PORT
// (0 picks a free port), else 1143, 1025, 4190 and 5232.
func demoMailConfig() (testserver.Config, error) {
	config := testserver.DefaultConfig()
	config.DAVPort = 5232
	ports := map[string]*uint16{"IMAP": &config.IMAPPort, "SMTP": &config.SMTPPort, "SIEVE": &config.SievePort, "DAV": &config.DAVPort}
	// LOWMAIL_DEMO_OAUTH=1: a stub OAuth provider too (on a free port, or
	// LOWMAIL_DEMO_OAUTH_PORT), offered on the sign-in page.
	if strings.TrimSpace(os.Getenv("LOWMAIL_DEMO_OAUTH")) == "1" {
		config.OAuth = new(testserver.DefaultOAuthConfig())
		ports["OAUTH"] = &config.OAuth.Port
	}
	for name, port := range ports {
		name = "LOWMAIL_DEMO_" + name + "_PORT"
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			n, err := strconv.ParseUint(v, 10, 16)
			if err != nil {
				return config, fmt.Errorf("%s is not a port number: %s", name, v)
			}
			*port = uint16(n)
		}
	}
	return config, nil
}

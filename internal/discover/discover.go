// Package discover guesses the servers of an address for the desktop account
// setup: the usual host names, then the domain's MX hosts (hosted mail such
// as MXRoute or cPanel serves IMAP there), on the usual ports. A server wins
// only when its certificate is valid for its name, so a web host answering
// on imap.<domain> with someone else's certificate is skipped. Everything it
// picks can be changed. Gmail and Outlook / Microsoft 365 (also behind a
// domain of your own, by its MX hosts) get their known servers, and the
// interface offers to sign in with them through OAuth.
package discover

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/oauth"
)

const probeTimeout = 8 * time.Second

// Servers finds the mail servers of an address.
func Servers(ctx context.Context, email string) (model.AccountConfig, error) {
	email = netx.LowerASCII(strings.TrimSpace(email))
	domain, ok := domainOf(email)
	if !ok {
		return model.AccountConfig{}, apperr.NewInvalid("Enter a valid e-mail address.")
	}
	// Gmail and Outlook, also behind a domain of one's own: their servers
	// are known.
	if kind, ok := providerForDomain(domain); ok {
		account, _ := oauth.MailServers(kind, email)
		return account, nil
	}
	mx := MXHosts(ctx, domain)
	if kind, ok := providerForMX(mx); ok {
		account, _ := oauth.MailServers(kind, email)
		return account, nil
	}
	hosts := func(usual string) []string {
		out := []string{usual + "." + domain, "mail." + domain, domain}
		for _, h := range mx {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
		return out
	}
	var imap, smtp server
	var imapFound, smtpFound bool
	var probes sync.WaitGroup
	probes.Go(func() {
		imap, imapFound = best(ctx, onPorts(hosts("imap"), 993, 143), imapStartTLS)
	})
	probes.Go(func() {
		smtp, smtpFound = best(ctx, onPorts(hosts("smtp"), 465, 587), smtpStartTLS)
	})
	probes.Wait()
	if ctx.Err() != nil {
		return model.AccountConfig{}, apperr.From(ctx.Err())
	}
	if !imapFound {
		return model.AccountConfig{}, apperr.NewNotFound(fmt.Sprintf("No mail server found for %s. Fill in the server settings.", domain))
	}
	if !smtpFound {
		smtp = server{imap.host, 587, model.SecurityStartTLS}
	}
	account := model.AccountConfig{Email: email, Username: email, IMAP: imap.endpoint(), SMTP: smtp.endpoint(), SMTPAuth: true}
	if sieve := (server{imap.host, 4190, model.SecurityStartTLS}); answers(ctx, sieve) {
		endpoint := sieve.endpoint()
		account.Sieve = &endpoint
	}
	return account, nil
}

// OAuthProvider is the OAuth provider that hosts the mail of an address: by
// its domain, else by its mail exchangers.
func OAuthProvider(ctx context.Context, email string) (oauth.Kind, bool) {
	domain, ok := domainOf(netx.LowerASCII(strings.TrimSpace(email)))
	if !ok {
		return "", false
	}
	if kind, ok := providerForDomain(domain); ok {
		return kind, true
	}
	return providerForMX(MXHosts(ctx, domain))
}

// MXHosts are the mail exchangers of a domain, the most preferred first;
// none when they cannot be looked up.
func MXHosts(ctx context.Context, domain string) []string {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	found, _ := netx.LookupMX(ctx, domain)
	hosts := make([]string, len(found))
	for i, mx := range found {
		hosts[i] = mx.Host
	}
	return hosts
}

func domainOf(email string) (string, bool) {
	at := strings.LastIndexByte(email, '@')
	domain := email[at+1:]
	return domain, at >= 0 && strings.Contains(domain, ".")
}

// providerForDomain is the OAuth provider of addresses at well-known
// domains.
func providerForDomain(domain string) (oauth.Kind, bool) {
	domain = strings.ToLower(strings.TrimRight(strings.TrimSpace(domain), "."))
	switch domain {
	case "gmail.com", "googlemail.com":
		return oauth.Google, true
	case "msn.com", "passport.com":
		return oauth.Microsoft, true
	}
	// outlook.com and country domains: outlook.com.br, hotmail.co.uk,
	// live.fr...
	name, rest, _ := strings.Cut(domain, ".")
	if name != "outlook" && name != "hotmail" && name != "live" || rest == "" || len(rest) > 6 {
		return "", false
	}
	for label := range strings.SplitSeq(rest, ".") {
		if len(label) > 3 {
			return "", false
		}
	}
	return oauth.Microsoft, true
}

// providerForMX is the OAuth provider behind a domain's mail exchangers:
// Google Workspace (aspmx.l.google.com, smtp.google.com) or Microsoft 365
// (<tenant>.mail.protection.outlook.com).
func providerForMX(hosts []string) (oauth.Kind, bool) {
	if len(hosts) == 0 {
		return "", false
	}
	first := strings.ToLower(strings.TrimRight(hosts[0], "."))
	for suffix, kind := range map[string]oauth.Kind{
		".google.com":                  oauth.Google,
		".googlemail.com":              oauth.Google,
		".mail.protection.outlook.com": oauth.Microsoft,
		".olc.protection.outlook.com":  oauth.Microsoft,
	} {
		if strings.HasSuffix(first, suffix) {
			return kind, true
		}
	}
	return "", false
}

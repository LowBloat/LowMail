package server

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/ai"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

// ServerTemplate is a mail server every user signs in to.
type ServerTemplate struct {
	// Host name; {domain} is replaced by the domain of the address signing
	// in.
	Host     string
	Port     uint16
	Security model.Security
}

// Config are the server's settings, from LOWMAIL_* environment variables
// (see README.md).
type Config struct {
	Listen  netip.AddrPort
	DataDir string
	IMAP    ServerTemplate
	SMTP    ServerTemplate
	// Sieve is nil without filters.
	Sieve              *ServerTemplate
	AcceptInvalidCerts bool
	// DefaultDomain is appended to user names typed without @domain; empty
	// for none.
	DefaultDomain string
	// AllowedDomains are the only ones that may sign in (empty: any).
	AllowedDomains []string
	// LoginLocalPart: the sign-in name sent to the servers is the part
	// before @, not the full address.
	LoginLocalPart bool
	SessionIdle    time.Duration
	// SecureCookies: always, never, or (nil) when the request came over
	// HTTPS.
	SecureCookies *bool
	ProductName   string
	TrustProxy    bool
	// PoolSize is the number of IMAP connections per signed-in user.
	PoolSize int
	// SMTPAuth: sign in to the SMTP server (off for relays that trust the
	// network).
	SMTPAuth bool
	// WebPush notifications for browsers with the tab closed.
	WebPush bool
	// PushContact is who push services may contact about this server (VAPID
	// "sub"): mailto: or https:, empty for the default.
	PushContact string
	// PushGuard is where push subscriptions may point; only tests loosen it.
	PushGuard netx.Guard
	// MailCache is a local copy of each user's mail on this server's disk:
	// faster lists and search, but mail at rest here.
	MailCache MailCacheMode
	AI        ai.Policy
	DAV       dav.Policy
}

// MailCacheMode is LOWMAIL_CACHE.
type MailCacheMode uint8

const (
	MailCacheOff MailCacheMode = iota
	// MailCacheOn keeps the copies between sessions.
	MailCacheOn
	// MailCacheSession wipes them at sign-out, when the session ends, and
	// at start.
	MailCacheSession
)

const repository = "https://github.com/LowBloat/LowMail"

// env is a LOWMAIL_* variable; empty when it is not set or blank.
func env(name string) string { return strings.TrimSpace(os.Getenv("LOWMAIL_" + name)) }

func envOr(name, fallback string) string {
	if v := env(name); v != "" {
		return v
	}
	return fallback
}

func securityOr(name string, fallback model.Security) (model.Security, error) {
	switch v := netx.LowerASCII(env(name)); v {
	case "":
		return fallback, nil
	case "tls", "ssl", "implicit":
		return model.SecurityTLS, nil
	case "starttls":
		return model.SecurityStartTLS, nil
	case "none", "plain":
		return model.SecurityNone, nil
	default:
		return 0, fmt.Errorf("LOWMAIL_%s must be tls, starttls or none, not %s", name, v)
	}
}

func portOr(name string, fallback uint16) (uint16, error) {
	v := env(name)
	if v == "" {
		return fallback, nil
	}
	port, err := strconv.ParseUint(v, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("LOWMAIL_%s is not a port number: %s", name, v)
	}
	return uint16(port), nil
}

// flag is nil when the variable is not set.
func flag(name string) *bool {
	v := netx.LowerASCII(env(name))
	if v == "" {
		return nil
	}
	on := v == "1" || v == "true" || v == "yes" || v == "on"
	return &on
}

func flagOr(name string, fallback bool) bool {
	if on := flag(name); on != nil {
		return *on
	}
	return fallback
}

// ConfigFromEnv reads the settings.
func ConfigFromEnv() (Config, error) {
	c := Config{
		DataDir:            envOr("DATA_DIR", "data"),
		AcceptInvalidCerts: flagOr("ACCEPT_INVALID_CERTS", false),
		DefaultDomain:      netx.LowerASCII(strings.TrimLeft(env("DOMAIN"), "@")),
		LoginLocalPart:     flagOr("LOGIN_LOCAL_PART", false),
		SecureCookies:      flag("SECURE_COOKIES"),
		ProductName:        envOr("PRODUCT_NAME", "LowMail"),
		TrustProxy:         flagOr("TRUST_PROXY", false),
		SMTPAuth:           flagOr("SMTP_AUTH", true),
		WebPush:            flagOr("PUSH", true),
		PushContact:        env("PUSH_CONTACT"),
	}
	for d := range strings.SplitSeq(env("ALLOWED_DOMAINS"), ",") {
		if d = netx.LowerASCII(strings.TrimLeft(strings.TrimSpace(d), "@")); d != "" {
			c.AllowedDomains = append(c.AllowedDomains, d)
		}
	}

	var err error
	if c.Listen, err = netip.ParseAddrPort(envOr("LISTEN", "0.0.0.0:8480")); err != nil {
		return c, fmt.Errorf("LOWMAIL_LISTEN must be an IP address and a port, like 0.0.0.0:8480: %w", err)
	}
	host := envOr("IMAP_HOST", "localhost")
	if c.IMAP, err = templateFromEnv("IMAP", host, model.SecurityTLS, map[model.Security]uint16{
		model.SecurityTLS: 993, model.SecurityStartTLS: 143, model.SecurityNone: 143,
	}); err != nil {
		return c, err
	}
	if c.SMTP, err = templateFromEnv("SMTP", host, model.SecurityStartTLS, map[model.Security]uint16{
		model.SecurityTLS: 465, model.SecurityStartTLS: 587, model.SecurityNone: 25,
	}); err != nil {
		return c, err
	}
	if flagOr("SIEVE", true) {
		security := model.SecurityStartTLS
		if c.IMAP.Security == model.SecurityNone {
			security = model.SecurityNone
		}
		sieve, err := templateFromEnv("SIEVE", host, security, map[model.Security]uint16{
			model.SecurityTLS: 4190, model.SecurityStartTLS: 4190, model.SecurityNone: 4190,
		})
		if err != nil {
			return c, err
		}
		c.Sieve = &sieve
	}

	minutes, err := strconv.ParseUint(envOr("SESSION_MINUTES", "240"), 10, 64)
	if err != nil {
		return c, fmt.Errorf("LOWMAIL_SESSION_MINUTES is not a number: %s", env("SESSION_MINUTES"))
	}
	const century = 100 * 366 * 24 * 60
	c.SessionIdle = time.Duration(min(max(minutes, 5), century)) * time.Minute
	c.PoolSize = 3
	if n, err := strconv.ParseUint(env("IMAP_CONNECTIONS"), 10, 64); err == nil {
		c.PoolSize = int(min(max(n, 1), 10))
	}
	switch v := netx.LowerASCII(env("CACHE")); v {
	case "", "off", "0", "false", "no":
	case "on", "1", "true", "yes":
		c.MailCache = MailCacheOn
	case "session":
		c.MailCache = MailCacheSession
	default:
		return c, fmt.Errorf("LOWMAIL_CACHE must be off, on or session, not %s", v)
	}
	if c.AI, err = aiPolicyFromEnv(); err != nil {
		return c, err
	}
	c.DAV, err = davPolicyFromEnv()
	return c, err
}

// templateFromEnv reads <name>_HOST, _PORT and _SECURITY.
func templateFromEnv(name, host string, security model.Security, ports map[model.Security]uint16) (t ServerTemplate, err error) {
	t.Host = envOr(name+"_HOST", host)
	if t.Security, err = securityOr(name+"_SECURITY", security); err != nil {
		return t, err
	}
	t.Port, err = portOr(name+"_PORT", ports[t.Security])
	return t, err
}

// cacheDir is where the users' mail caches are kept.
func (c *Config) cacheDir() string { return filepath.Join(c.DataDir, "cache") }

// cachePolicy is what a signed-in user's client may keep (nil: no cache).
func (c *Config) cachePolicy() *cache.Policy {
	if c.MailCache == MailCacheOff {
		return nil
	}
	return &cache.Policy{
		Dir:         c.cacheDir(),
		DefaultOn:   true,
		WipeOnClose: c.MailCache == MailCacheSession,
		// Signing in is the password check: never without the server.
		OfflineStart: false,
	}
}

// pushSubject is the VAPID "sub" claim: the configured contact, else the
// postmaster of the default domain, else the project's page.
func (c *Config) pushSubject() string {
	switch contact := c.PushContact; {
	case strings.HasPrefix(contact, "mailto:"), strings.HasPrefix(contact, "https:"):
		return contact
	case strings.Contains(contact, "@"):
		return "mailto:" + contact
	case c.DefaultDomain != "":
		return "mailto:postmaster@" + c.DefaultDomain
	}
	return repository
}

// normalizeLogin is the full address for a typed user name, or why it cannot
// sign in.
func (c *Config) normalizeLogin(typed string) (string, error) {
	email := netx.LowerASCII(strings.TrimSpace(typed))
	if email == "" {
		return "", apperr.NewInvalid("Enter your e-mail address.")
	}
	if !strings.Contains(email, "@") {
		if c.DefaultDomain == "" {
			return "", apperr.NewInvalid("Enter your full e-mail address.")
		}
		email += "@" + c.DefaultDomain
	}
	domain := domainOf(email)
	if domain == "" || email[0] == '@' {
		return "", apperr.NewInvalid("Enter your full e-mail address.")
	}
	if len(c.AllowedDomains) > 0 && !slices.Contains(c.AllowedDomains, domain) {
		return "", apperr.NewInvalid("This server does not handle that domain.")
	}
	return email, nil
}

func domainOf(email string) string { return email[strings.LastIndexByte(email, '@')+1:] }

// accountFor is the account of an address normalizeLogin gave.
func (c *Config) accountFor(email string) model.AccountConfig {
	endpoint := func(t ServerTemplate) model.Endpoint {
		return model.Endpoint{
			Host: strings.ReplaceAll(t.Host, "{domain}", domainOf(email)), Port: t.Port, Security: t.Security,
			AcceptInvalidCerts: c.AcceptInvalidCerts,
		}
	}
	a := model.AccountConfig{ID: email, Email: email, Username: email, IMAP: endpoint(c.IMAP), SMTP: endpoint(c.SMTP), SMTPAuth: c.SMTPAuth}
	if c.LoginLocalPart {
		a.Username, _, _ = strings.Cut(email, "@")
	}
	if c.Sieve != nil {
		sieve := endpoint(*c.Sieve)
		a.Sieve = &sieve
	}
	return a
}

// anyDomain reports settings that let anyone make this server connect to a
// host they choose.
func (c *Config) anyDomain() bool {
	hosts := c.IMAP.Host + " " + c.SMTP.Host
	if c.Sieve != nil {
		hosts += " " + c.Sieve.Host
	}
	return len(c.AllowedDomains) == 0 && strings.Contains(hosts, "{domain}")
}

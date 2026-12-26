// Package testserver is an IMAP4rev1, SMTP, ManageSieve, CalDAV and CardDAV
// server with everything in memory, for the tests and for "lowmail demo". It
// speaks the real protocols over plain TCP and can have a realistic demo
// mailbox. There is no persistence and no security.
//
// It is an implementation of its own, on purpose: it shares nothing with the
// protocol packages that it tests. The server and the desktop app as they are
// released must not import it.
//
//	config := testserver.DefaultConfig()
//	config.IMAPPort, config.SMTPPort, config.SievePort = 0, 0, 0
//	server, err := testserver.Start(config)
//	if err != nil {
//		t.Fatal(err)
//	}
//	t.Cleanup(server.Shutdown)
package testserver

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/davd"
	"github.com/LowBloat/LowMail/internal/testserver/imapd"
	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/oauthd"
	"github.com/LowBloat/LowMail/internal/testserver/seed"
	"github.com/LowBloat/LowMail/internal/testserver/sieved"
	"github.com/LowBloat/LowMail/internal/testserver/smtpd"
)

// MailScope is the OAuth scope that lets a token sign in to the mail
// protocols.
const MailScope = oauthd.MailScope

type (
	// User is an account: its address, which is also the login, and its
	// password.
	User = mailstore.User
	// OutboundMail is a message accepted over SMTP for recipients that have
	// no account here.
	OutboundMail = mailstore.OutboundMail
	// SieveScript is a script of a user.
	SieveScript = mailstore.SieveScript
	// OAuthConfig is the client registration of the stub OAuth server.
	OAuthConfig = oauthd.Config
)

// DefaultOAuthConfig is a public client, "lowmail-test", with tokens for an
// hour, on a free port.
func DefaultOAuthConfig() OAuthConfig { return oauthd.DefaultConfig() }

// Config is what the server starts with. A port of 0 is any free one.
type Config struct {
	// Bind is the address of every listener, 127.0.0.1 when it is not set.
	Bind netip.Addr

	IMAPPort  uint16
	SMTPPort  uint16
	SievePort uint16
	// DAVPort is for CalDAV and CardDAV (plain HTTP).
	DAVPort uint16
	// SeedDemoData fills the mailbox, calendars and contacts of the first
	// user with the demo data, and gives the others a few messages.
	SeedDemoData bool
	Users        []User
	// OAuth also runs a stub OAuth 2.0 and OpenID server, whose access tokens
	// the mail protocols accept (XOAUTH2, OAUTHBEARER).
	OAuth *OAuthConfig
}

// DefaultConfig has the demo data, the users alice@lowmail.test (password
// "alice") and bob@lowmail.test ("bob"), and the ports 1143, 1025 and 4190.
// The DAV port is a free one, so that tests which set only the mail ports
// never collide.
func DefaultConfig() Config {
	return Config{
		Bind:         netip.AddrFrom4([4]byte{127, 0, 0, 1}),
		IMAPPort:     1143,
		SMTPPort:     1025,
		SievePort:    4190,
		SeedDemoData: true,
		Users:        []User{{Email: "alice@lowmail.test", Password: "alice"}, {Email: "bob@lowmail.test", Password: "bob"}},
	}
}

// Server is a server that runs until Shutdown.
type Server struct {
	store *mailstore.Store
	dav   *davd.Store
	oauth *oauthd.Stub

	imap, smtp, sieve, davListener, oauthListener *listener
	shutdown                                      sync.Once
}

// Start opens the listeners, all of them or none.
func Start(config Config) (_ *Server, err error) {
	if !config.Bind.IsValid() {
		config.Bind = netip.AddrFrom4([4]byte{127, 0, 0, 1})
	}
	now := time.Now()
	s := &Server{store: mailstore.New(config.Users), dav: davd.NewStore()}
	if config.SeedDemoData {
		seed.Seed(s.store, config.Users, now)
	}
	davd.Seed(s.dav, config.Users, now, config.SeedDemoData)

	defer func() {
		if err != nil {
			s.Shutdown()
		}
	}()
	mail := func(handle func(context.Context, net.Conn, *mailstore.Store)) handler {
		return func(ctx context.Context, conn net.Conn) { handle(ctx, conn, s.store) }
	}
	for _, l := range []struct {
		listener **listener
		port     uint16
		name     string
		handle   handler
	}{
		{&s.imap, config.IMAPPort, "IMAP", mail(imapd.Handle)},
		{&s.smtp, config.SMTPPort, "SMTP", mail(smtpd.Handle)},
		{&s.sieve, config.SievePort, "ManageSieve", mail(sieved.Handle)},
		{&s.davListener, config.DAVPort, "CalDAV/CardDAV", func(ctx context.Context, conn net.Conn) {
			davd.Handle(ctx, conn, s.store, s.dav)
		}},
	} {
		inner, err := bind(config.Bind, l.port, l.name)
		if err != nil {
			return nil, err
		}
		*l.listener = listen(inner, l.handle)
	}
	if config.OAuth != nil {
		inner, err := bind(config.Bind, config.OAuth.Port, "OAuth")
		if err != nil {
			return nil, err
		}
		s.oauth = oauthd.New(*config.OAuth, issuer(addrPort(inner)), s.store)
		s.oauthListener = listen(inner, s.oauth.Handle)
		slog.Info("stub OAuth server listening", "issuer", s.oauth.Issuer())
	}
	slog.Info("lowmail test server listening",
		"imap", s.IMAPAddr(), "smtp", s.SMTPAddr(), "sieve", s.SieveAddr(), "dav", s.DAVAddr())
	return s, nil
}

func bind(ip netip.Addr, port uint16, name string) (net.Listener, error) {
	addr := netip.AddrPortFrom(ip, port)
	l, err := net.Listen("tcp", addr.String())
	if err != nil {
		return nil, fmt.Errorf("cannot bind %s listener on %s: %w", name, addr, err)
	}
	return l, nil
}

func addrPort(l net.Listener) netip.AddrPort {
	addr := l.Addr().(*net.TCPAddr).AddrPort()
	return netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
}

// issuer is the URL of the OAuth server for clients on this computer.
func issuer(addr netip.AddrPort) string {
	if addr.Addr().IsUnspecified() {
		addr = netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), addr.Port())
	}
	return "http://" + addr.String()
}

// IMAPAddr is where the IMAP server listens.
func (s *Server) IMAPAddr() netip.AddrPort { return addrPort(s.imap) }

// SMTPAddr is where the SMTP server listens.
func (s *Server) SMTPAddr() netip.AddrPort { return addrPort(s.smtp) }

// SieveAddr is where the ManageSieve server listens.
func (s *Server) SieveAddr() netip.AddrPort { return addrPort(s.sieve) }

// DAVAddr is where the CalDAV and CardDAV server listens (http://<addr>/).
func (s *Server) DAVAddr() netip.AddrPort { return addrPort(s.davListener) }

// DAVCollection is the path of the calendar, or else the address book, of a
// user that is named slug: /dav/calendars/<user>/<slug>/.
func (s *Server) DAVCollection(user string, calendar bool, slug string) string {
	return davd.CollectionPath(user, calendar, slug)
}

// DAVAddCollection makes a calendar or an address book, if it is missing, and
// returns its path.
func (s *Server) DAVAddCollection(user string, calendar bool, slug, name string) string {
	return s.dav.AddCollection(user, calendar, slug, name, "")
}

// DAVPut writes a calendar object or a card in a collection that exists, as
// another client would, and returns its ETag.
func (s *Server) DAVPut(path, body string) (etag string, ok bool) { return s.dav.Put(path, body) }

// DAVDelete deletes an object; false when there is none at the path.
func (s *Server) DAVDelete(path string) bool { return s.dav.Delete(path) }

// DAVGet reads an object.
func (s *Server) DAVGet(path string) (body, etag string, ok bool) { return s.dav.Get(path) }

// DAVList are the paths of the objects in a collection.
func (s *Server) DAVList(collection string) []string { return s.dav.List(collection) }

// DAVSetSyncCollection offers the report sync-collection (RFC 6578), as at the
// start, or behaves like a server that only has ctags and ETags.
func (s *Server) DAVSetSyncCollection(on bool) { s.dav.SetSyncCollection(on) }

// DAVSetReadonly makes a collection read-only, or writable again.
func (s *Server) DAVSetReadonly(collection string, readonly bool) {
	s.dav.SetReadonly(collection, readonly)
}

// DAVForgetSyncTokens refuses every sync token handed out so far
// (valid-sync-token).
func (s *Server) DAVForgetSyncTokens() { s.dav.ForgetTokens() }

// DAVRequests is how many DAV requests with the method have been answered.
func (s *Server) DAVRequests(method string) int { return s.dav.Requests(method) }

// Deliver puts a message into a mailbox, which it makes if it is missing, and
// tells the IMAP sessions. It returns the UID, and panics when the user has no
// account.
func (s *Server) Deliver(user, mailbox string, raw []byte, flags ...string) uint32 {
	uid := s.deliver(user, mailstore.NormalizeMailbox(mailbox), mailstore.NewMessageData(bytes.Clone(raw)), flags)
	s.store.Notify()
	return uid
}

func (s *Server) deliver(user, mailbox string, data *mailstore.MessageData, flags []string) uint32 {
	state := s.store.Lock()
	defer s.store.Unlock()
	if state.Mailbox(user, mailbox) == nil {
		if err := state.CreateMailbox(user, mailbox, ""); err != nil {
			panic(fmt.Sprintf("testserver: mailbox %q of %q: %v", mailbox, user, err))
		}
	}
	return state.Mailbox(user, mailbox).Append(data, flags, time.Now())
}

// LockKeywords makes the mailboxes announce PERMANENTFLAGS without \*, and
// STORE refuse the keywords that a mailbox does not have yet.
func (s *Server) LockKeywords(locked bool) {
	s.store.Lock().KeywordsLocked = locked
	s.store.Unlock()
}

// SetCondstore offers CONDSTORE and QRESYNC (RFC 7162), as at the start, or
// behaves like a server without them, for the connections opened from now on.
func (s *Server) SetCondstore(offered bool) {
	s.store.Lock().Condstore = offered
	s.store.Unlock()
}

// ResetUIDValidity gives a mailbox a new UIDVALIDITY, which it returns, and
// numbers its messages from 1 again, as a server does that has built its index
// anew. It panics when there is no such mailbox.
func (s *Server) ResetUIDValidity(user, mailbox string) uint32 {
	validity := s.renumber(user, mailstore.NormalizeMailbox(mailbox))
	s.store.Notify()
	return validity
}

func (s *Server) renumber(user, mailbox string) uint32 {
	state := s.store.Lock()
	defer s.store.Unlock()
	m := state.Mailbox(user, mailbox)
	if m == nil {
		panic(fmt.Sprintf("testserver: %q has no mailbox %q", user, mailbox))
	}
	m.Renumber(state.NewUIDValidity())
	return m.UIDValidity
}

// HighestModSeq is the highest mod-sequence of a mailbox (RFC 7162), false
// when there is no such mailbox.
func (s *Server) HighestModSeq(user, mailbox string) (uint64, bool) {
	state := s.store.Lock()
	defer s.store.Unlock()
	m := state.Mailbox(user, mailstore.NormalizeMailbox(mailbox))
	if m == nil {
		return 0, false
	}
	return m.HighestModSeq, true
}

// Outbound are the messages accepted over SMTP for recipients without an
// account here, the oldest first.
func (s *Server) Outbound() []OutboundMail {
	state := s.store.Lock()
	defer s.store.Unlock()
	out := slices.Clone(state.Outbound)
	for i, m := range out {
		out[i].Rcpt, out[i].Raw = slices.Clone(m.Rcpt), bytes.Clone(m.Raw)
	}
	return out
}

// SieveScripts are the scripts of a user.
func (s *Server) SieveScripts(user string) []SieveScript {
	state := s.store.Lock()
	defer s.store.Unlock()
	account := state.Account(user)
	if account == nil {
		return nil
	}
	return slices.Clone(account.Scripts)
}

// OAuthIssuer is the issuer URL of the stub OAuth server, "" when it does not
// run. Its OpenID configuration is at
// <issuer>/.well-known/openid-configuration.
func (s *Server) OAuthIssuer() string {
	if s.oauth == nil {
		return ""
	}
	return s.oauth.Issuer()
}

func (s *Server) stub() *oauthd.Stub {
	if s.oauth == nil {
		panic("testserver: the stub OAuth server does not run (Config.OAuth)")
	}
	return s.oauth
}

// IssueToken is an access token for a user that the mail protocols accept for
// the lifetime, as if the stub OAuth server had issued it with the mail scope.
// Like the methods after it, it panics when that server does not run.
func (s *Server) IssueToken(user string, lifetime time.Duration) string {
	return s.stub().IssueAccess(user, lifetime, true)
}

// SetTokenLifetime is for the access tokens issued from now on.
func (s *Server) SetTokenLifetime(lifetime time.Duration) { s.stub().SetLifetime(lifetime) }

// RevokeTokens revokes every token of a user, as one who has withdrawn the
// consent.
func (s *Server) RevokeTokens(user string) { s.stub().Revoke(user) }

// TokenRequests is how many requests the token endpoint has answered.
func (s *Server) TokenRequests() int { return s.stub().TokenRequests() }

// ApproveAuthorization approves an authorization request as the user, the way
// the sign-in page does (mail: with the mail scope), and returns the redirect
// URI with the code. The error is that of the page for an invalid request.
func (s *Server) ApproveAuthorization(authorizeURL, user string, mail bool) (string, error) {
	return s.stub().Approve(authorizeURL, user, mail)
}

// DropConnections closes every open connection without a goodbye, as a server
// does that restarts or drops idle clients. New connections are accepted.
func (s *Server) DropConnections() {
	for _, l := range []*listener{s.imap, s.smtp, s.sieve, s.davListener} {
		l.hangUp()
	}
}

// Shutdown closes the listeners and the connections, and waits until nothing
// of the server runs any more. Calling it again does nothing.
func (s *Server) Shutdown() {
	s.shutdown.Do(func() {
		for _, l := range []*listener{s.imap, s.smtp, s.sieve, s.davListener, s.oauthListener} {
			if l != nil {
				l.stop()
			}
		}
	})
}

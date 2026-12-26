// Package server is the LowMail webmail: the interface and its API over HTTP
// for the users of one mail server.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/LowBloat/LowMail/internal/server/push"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/webui"
)

// goodbyeTimeout is how long the requests still running may take once the
// sessions are closed.
const goodbyeTimeout = 10 * time.Second

// Server answers the requests of the webmail.
type Server struct {
	config   Config
	store    *store.Store
	sessions *sessions
	limiter  *loginLimiter
	// push is nil when it is off (LOWMAIL_PUSH).
	push *push.Sender
	// oauth is nil without sign-in providers.
	oauth  *OAuth
	assets *assets
	// signIn is service.SignIn, but in tests.
	signIn signInFunc
	// stopping: sign-ins are refused.
	stopping atomic.Bool
	// stopped closes once the sessions are closed: event streams end.
	stopped chan struct{}
	handler http.Handler
}

type signInFunc func(ctx context.Context, o service.Options) (mailClient, error)

func signIn(ctx context.Context, o service.Options) (mailClient, error) {
	client, err := service.SignIn(ctx, o)
	if err != nil {
		return nil, err
	}
	return client, nil
}

// New opens the data folder. providers are the ways to sign in besides the
// password, nil for none (see OAuthFromEnv).
func New(config Config, providers *OAuth) (_ *Server, err error) {
	s := &Server{
		config: config, sessions: newSessions(), limiter: newLoginLimiter(), oauth: providers, stopped: make(chan struct{}),
		signIn: signIn,
	}
	if s.assets, err = loadAssets(webui.Files()); err != nil {
		return nil, fmt.Errorf("reading the web interface: %w", err)
	}
	database := filepath.Join(config.DataDir, "lowmail.db")
	if s.store, err = store.Open(database); err != nil {
		return nil, fmt.Errorf("opening the database: %w", err)
	}
	if config.WebPush {
		if s.push, err = push.Open(database, config.pushSubject(), config.PushGuard); err != nil {
			s.store.Close()
			return nil, err
		}
	}
	s.handler = s.routes()
	return s, nil
}

// Handler answers every request of the webmail.
func (s *Server) Handler() http.Handler { return s.handler }

// Shutdown ends every session, which sends the messages held for "undo
// send", then the event streams, so open tabs do not hold the end of the
// server back. Call it once, while requests are still answered.
func (s *Server) Shutdown() {
	s.stopping.Store(true)
	s.sessions.closeAll()
	close(s.stopped)
}

// Close closes the databases, after the last request.
func (s *Server) Close() error {
	var err error
	if s.push != nil {
		err = s.push.Close()
	}
	return errors.Join(err, s.store.Close())
}

// reapEvery minute, idle sessions are ended.
const reapEvery = time.Minute

func (s *Server) reap(ctx context.Context) {
	tick := time.NewTicker(reapEvery)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			s.sessions.reap(s.config.SessionIdle)
		case <-ctx.Done():
			return
		}
	}
}

// Serve runs the webmail until ctx ends, then stops it: the messages held
// for "undo send" go out, open tabs are told, requests finish.
func Serve(ctx context.Context, config Config, providers *OAuth) error {
	switch config.MailCache {
	case MailCacheSession:
		// Copies of sessions a crash or a restart cut short go too.
		if err := os.RemoveAll(config.cacheDir()); err != nil {
			slog.Warn("could not wipe the mail cache of earlier sessions", "error", err)
		}
		slog.Info("mail cache on for each session, wiped at sign-out")
	case MailCacheOn:
		slog.Info("mail cache on: copies of mail are kept in " + config.cacheDir())
	}
	if config.anyDomain() {
		slog.Warn("server host names use {domain} but LOWMAIL_ALLOWED_DOMAINS is empty: anyone can make this server connect to imap.<their domain>. Set LOWMAIL_ALLOWED_DOMAINS.")
	}
	s, err := New(config, providers)
	if err != nil {
		return err
	}
	defer s.Close()
	if !s.assets.built() {
		slog.Warn("the web interface is missing: run `bun run build` before building the server")
	}
	// An IPv4 address means only that, 0.0.0.0 too: with "tcp", Go would
	// also take connections over IPv6.
	network := "tcp"
	if config.Listen.Addr().Is4() {
		network = "tcp4"
	}
	listener, err := net.Listen(network, config.Listen.String())
	if err != nil {
		return fmt.Errorf("listening on %s: %w", config.Listen, err)
	}
	slog.Info(fmt.Sprintf("LowMail %s listening on http://%s", webui.Version(), listener.Addr()),
		"imap", net.JoinHostPort(config.IMAP.Host, fmt.Sprint(config.IMAP.Port)),
		"smtp", net.JoinHostPort(config.SMTP.Host, fmt.Sprint(config.SMTP.Port)))
	return s.serve(ctx, listener)
}

// serve answers the connections of a listener until ctx ends.
func (s *Server) serve(ctx context.Context, listener net.Listener) error {
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 20 * time.Second,
		// Longer than proxies keep theirs (Caddy: two minutes), so it is not
		// this server that closes a connection as a request comes in.
		IdleTimeout: 3 * time.Minute,
		// Requests of a page on a shared domain may bring many cookies.
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
	}
	reaping, stopReaping := context.WithCancel(ctx)
	defer stopReaping()
	go s.reap(reaping)
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(listener) }()
	select {
	case err := <-failed:
		s.Shutdown()
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	s.Shutdown()
	limit, cancel := context.WithTimeout(context.Background(), goodbyeTimeout)
	defer cancel()
	if err := srv.Shutdown(limit); err != nil {
		// Someone is still taking or sending a file.
		srv.Close()
	}
	return nil
}

// Healthcheck asks the server that listens on this machine at listen, the
// value of LOWMAIL_LISTEN, whether it answers.
func Healthcheck(ctx context.Context, listen string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	to, err := netip.ParseAddrPort(listen)
	if err != nil {
		return err
	}
	ip := to.Addr()
	if ip.IsUnspecified() {
		ip = netip.AddrFrom4([4]byte{127, 0, 0, 1})
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+netip.AddrPortFrom(ip, to.Port()).String()+"/healthz", nil)
	if err != nil {
		return err
	}
	// Straight to it, whatever proxy the environment names.
	answer, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(r)
	if err != nil {
		return err
	}
	answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %s", answer.Status)
	}
	return nil
}

package discover

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

// server is one that may be the account's.
type server struct {
	host     string
	port     uint16
	security model.Security
}

func (s server) endpoint() model.Endpoint {
	return model.Endpoint{Host: s.host, Port: s.port, Security: s.security}
}

// onPorts is each host on the port for TLS, then on the one for STARTTLS.
func onPorts(hosts []string, tls, startTLS uint16) (out []server) {
	for _, h := range hosts {
		out = append(out, server{h, tls, model.SecurityTLS}, server{h, startTLS, model.SecurityStartTLS})
	}
	return out
}

type level int

const (
	closed level = iota
	// open answers, but the secure connection failed (often a certificate
	// for another name).
	open
	verified
)

// best is the first candidate with a valid certificate, else the first that
// answers (a server of your own with a self-signed certificate). All are
// tried in parallel; their order is the preference.
func best(ctx context.Context, candidates []server, startTLS startTLSFunc) (server, bool) {
	var probes sync.WaitGroup
	defer probes.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make([]chan level, len(candidates))
	for i, c := range candidates {
		results[i] = make(chan level, 1)
		probes.Go(func() { results[i] <- probe(ctx, c, startTLS) })
	}
	answering := -1
	for i, c := range candidates {
		switch <-results[i] {
		case verified:
			return c, true
		case open:
			if answering < 0 {
				answering = i
			}
		}
	}
	if answering < 0 {
		return server{}, false
	}
	return candidates[answering], true
}

// upgrade is replaced in tests, which have no certificate to trust.
var upgrade = netx.Upgrade

// probe connects and completes TLS, directly or after STARTTLS, with the
// normal certificate checks.
func probe(ctx context.Context, s server, startTLS startTLSFunc) level {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := netx.ConnectTCP(ctx, s.host, s.port)
	if err != nil {
		return closed
	}
	defer conn.Close()
	if s.security == model.SecurityStartTLS {
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		err = startTLS(conn)
		stop()
	}
	if err == nil {
		var secure net.Conn
		if secure, err = upgrade(ctx, conn, s.host, false); err == nil {
			secure.Close()
			return verified
		}
	}
	if ctx.Err() != nil {
		return closed
	}
	return open
}

// answers reports that something listens there.
func answers(ctx context.Context, s server) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := netx.ConnectTCP(ctx, s.host, s.port)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// startTLSFunc asks for STARTTLS and leaves the connection ready for the TLS
// handshake. What came in clear beyond the server's answer is dropped.
type startTLSFunc func(conn io.ReadWriter) error

var errRefused = errors.New("STARTTLS refused")

func imapStartTLS(conn io.ReadWriter) error {
	r := bufio.NewReader(conn)
	line, err := readLine(r)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "* OK") {
		return errRefused
	}
	if _, err := io.WriteString(conn, "a STARTTLS\r\n"); err != nil {
		return err
	}
	for !strings.HasPrefix(line, "a ") {
		if line, err = readLine(r); err != nil {
			return err
		}
	}
	if !strings.HasPrefix(strings.ToUpper(line), "A OK") {
		return errRefused
	}
	return nil
}

func smtpStartTLS(conn io.ReadWriter) error {
	r := bufio.NewReader(conn)
	for _, step := range []struct{ command, code string }{{"", "220"}, {"EHLO lowmail\r\n", "250"}, {"STARTTLS\r\n", "220"}} {
		if step.command != "" {
			if _, err := io.WriteString(conn, step.command); err != nil {
				return err
			}
		}
		line, err := readLine(r)
		for err == nil && len(line) > 3 && line[3] == '-' {
			line, err = readLine(r)
		}
		if err != nil {
			return err
		}
		if !strings.HasPrefix(line, step.code) {
			return errRefused
		}
	}
	return nil
}

// readLine refuses lines longer than the buffer, which no greeting has.
func readLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadSlice('\n')
	return string(line), err
}

package netx

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"

	"golang.org/x/crypto/x509roots/fallback/bundle"

	"github.com/LowBloat/LowMail/internal/apperr"
)

var strictTLS = sync.OnceValue(func() *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		RootCAs:            roots(),
		ClientSessionCache: tls.NewLRUClientSessionCache(0),
	}
})

// lenientTLS accepts any certificate; crypto/tls still checks the
// handshake's signatures.
var lenientTLS = sync.OnceValue(func() *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true,
		ClientSessionCache: tls.NewLRUClientSessionCache(0),
	}
})

// TLSConfig is the configuration of every TLS client in LowMail. The copy is
// the caller's: set its ServerName.
func TLSConfig(acceptInvalidCerts bool) *tls.Config {
	if acceptInvalidCerts {
		return lenientTLS().Clone()
	}
	return strictTLS().Clone()
}

// roots is the system's trust store plus Mozilla's, so a stale or minimal
// system store never blocks a well-known certificate authority.
func roots() *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	for root := range bundle.Roots() {
		cert, err := x509.ParseCertificate(root.Certificate)
		if err != nil {
			continue
		}
		if root.Constraint == nil {
			pool.AddCert(cert)
		} else {
			pool.AddCertWithConstraint(cert, root.Constraint)
		}
	}
	return pool
}

// Upgrade wraps a connected socket in TLS and checks the certificate for
// host (a name or an IP address), unless acceptInvalidCerts. When it fails
// the socket is closed.
func Upgrade(ctx context.Context, conn net.Conn, host string, acceptInvalidCerts bool) (net.Conn, error) {
	return upgrade(ctx, conn, host, TLSConfig(acceptInvalidCerts))
}

func upgrade(ctx context.Context, conn net.Conn, host string, config *tls.Config) (net.Conn, error) {
	if !validServerName(host) {
		conn.Close()
		return nil, apperr.NewInvalid("Invalid server name: " + host)
	}
	attempt, cancel := context.WithTimeout(ctx, ConnectTimeout)
	defer cancel()
	secure, err := handshake(attempt, conn, host, config)
	switch {
	case err == nil:
		return secure, nil
	case errors.Is(ctx.Err(), context.Canceled):
		return nil, apperr.From(ctx.Err())
	case attempt.Err() != nil:
		return nil, apperr.New(apperr.TLS, "The secure connection timed out.")
	case IsCertificateError(err):
		return nil, apperr.New(apperr.TLS, "The server certificate is not trusted. If this is your own server with a self-signed certificate, "+
			"allow invalid certificates in the account settings.").WithDetail(err.Error())
	}
	return nil, apperr.New(apperr.TLS, "The secure connection to the server failed.").WithDetail(err.Error())
}

// handshake closes conn when it fails.
func handshake(ctx context.Context, conn net.Conn, host string, config *tls.Config) (*tls.Conn, error) {
	config.ServerName = host
	secure := tls.Client(conn, config)
	if err := secure.HandshakeContext(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	return secure, nil
}

// IsCertificateError reports that a TLS connection failed because of the
// server's certificate: not trusted, expired, or for another name.
func IsCertificateError(err error) bool {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return true
	}
	// Certificates that cannot even be parsed; not the server's complaints
	// about ours ("remote error: tls: certificate required").
	return err != nil && strings.Contains(err.Error(), "certificate") && !strings.Contains(err.Error(), "remote error")
}

// validServerName accepts what a certificate can name: an IP address or a
// DNS name in ASCII.
func validServerName(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == ""
	}
	name := strings.TrimSuffix(host, ".")
	if name == "" || len(host) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range []byte(label) {
			if !(c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
				return false
			}
		}
	}
	// A last label that is a number makes it a mistyped IPv4 address.
	return !isNumber(labels[len(labels)-1])
}

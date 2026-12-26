package netx

import (
	"errors"
	"net/netip"
	"net/url"
)

// Guard says which addresses a request chosen by a message may reach. The
// zero value, Strict, is the one for real use; only tests loosen it, to talk
// to a local server over plain HTTP or with a self-signed certificate.
type Guard struct {
	AllowHTTP          bool
	AllowPrivate       bool
	AcceptInvalidCerts bool
}

var (
	// Strict lets requests reach public HTTPS addresses only.
	Strict = Guard{}
	// LocalTest is for tests with servers on this machine.
	LocalTest = Guard{AllowHTTP: true, AllowPrivate: true, AcceptInvalidCerts: true}
)

// Refusal is why a request was not sent. Errors of requests made through
// this package wrap it: errors.Is(err, netx.PrivateAddress).
type Refusal string

const (
	NotHTTPS         Refusal = "only https addresses are allowed"
	WithCredentials  Refusal = "addresses with credentials are not allowed"
	PrivateAddress   Refusal = "private, loopback and link-local addresses are not allowed"
	TooManyRedirects Refusal = "too many redirects"
)

func (r Refusal) Error() string { return string(r) }

// CheckURL refuses (with a Refusal) an address the guard does not allow, as
// far as its text tells; the addresses of its host name are checked when
// connecting.
func (g Guard) CheckURL(u *url.URL) error {
	host := u.Hostname()
	if u.Scheme != "https" && !(u.Scheme == "http" && g.AllowHTTP) || host == "" {
		return NotHTTPS
	}
	if u.User != nil {
		return WithCredentials
	}
	if ip, err := netip.ParseAddr(host); err == nil && !g.AllowPrivate && !IsPublicIP(ip) {
		return PrivateAddress
	}
	return nil
}

func refusalOf(err error) (Refusal, bool) { return errors.AsType[Refusal](err) }

// notPublic are the networks that are not on the public internet: private,
// loopback, link-local, shared (CGNAT), multicast, documentation or
// reserved.
var notPublic = func() (nets []netip.Prefix) {
	for _, p := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24",
		"192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		// Unspecified, loopback and the deprecated IPv4-compatible ones.
		"::/96",
		// IPv4 addresses translated for one network's own use (RFC 8215).
		"64:ff9b:1::/48",
		"100::/64", "2001::/32", "2001:db8::/32", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8",
	} {
		nets = append(nets, netip.MustParsePrefix(p))
	}
	return nets
}()

var (
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour = netip.MustParsePrefix("2002::/16")
)

// IsPublicIP reports an address on the public internet, also judging the
// IPv4 address that an IPv6 one carries.
func IsPublicIP(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	if !ip.IsValid() {
		return false
	}
	if ip.Is6() {
		b := ip.As16()
		switch {
		case nat64.Contains(ip):
			ip = netip.AddrFrom4([4]byte(b[12:16]))
		case sixToFour.Contains(ip):
			ip = netip.AddrFrom4([4]byte(b[2:6]))
		}
	}
	for _, private := range notPublic {
		if private.Contains(ip) {
			return false
		}
	}
	return true
}

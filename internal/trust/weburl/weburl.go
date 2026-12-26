// Package weburl reads addresses the way browsers do (the WHATWG URL
// Standard): the host it reports is the one a click would open. net/url
// follows RFC 3986 and disagrees on exactly the addresses written to
// deceive (backslashes, tabs inside the scheme, 0x7f.1, percent-encoded and
// full-width host names).
package weburl

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
	"golang.org/x/text/unicode/norm"
)

// URL is the part of an address decisions are made on.
type URL struct {
	// Scheme is lowercase and without the colon.
	Scheme string
	// Host is filled in for http, https, ws, wss and ftp: a domain in ASCII
	// (punycode) form, an IPv4 address or an IPv6 address in brackets.
	Host string
}

var (
	// ErrRelative: the address has no scheme and only means something next to
	// the address of a page.
	ErrRelative = errors.New("relative address without a base")

	errEmptyHost   = errors.New("empty host")
	errInvalidHost = errors.New("invalid host")
	errInvalidPort = errors.New("invalid port")
)

// Parse reads an absolute address.
func Parse(raw string) (URL, error) {
	s := strings.TrimFunc(raw, func(r rune) bool { return r <= ' ' })
	if strings.ContainsAny(s, "\t\n\r") {
		s = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
	}
	scheme, rest, ok := splitScheme(s)
	if !ok {
		return URL{}, ErrRelative
	}
	u := URL{Scheme: scheme}
	switch scheme {
	case "http", "https", "ws", "wss", "ftp":
		// One slash, none or a dozen: browsers go on to the host.
		host, err := authority(strings.TrimLeft(rest, `/\`), true)
		if err != nil {
			return URL{}, err
		}
		u.Host = host
	case "file":
		// Not an address on the network; nothing here asks for its host.
	default:
		if after, found := strings.CutPrefix(rest, "//"); found {
			if _, err := authority(after, false); err != nil {
				return URL{}, err
			}
		}
	}
	return u, nil
}

func splitScheme(s string) (scheme, rest string, ok bool) {
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		case i > 0 && c == ':':
			return strings.ToLower(s[:i]), s[i+1:], true
		default:
			return "", "", false
		}
	}
	return "", "", false
}

// authority reads [user[:password]@]host[:port] up to the path and checks
// all of it. The host of a non-special scheme is opaque: it is only checked.
func authority(s string, special bool) (string, error) {
	end := "/?#"
	if special {
		end = `/?#\`
	}
	if i := strings.IndexAny(s, end); i >= 0 {
		s = s[:i]
		if s == "@" {
			return "", errEmptyHost
		}
	}
	userinfo := false
	if at := strings.LastIndexByte(s, '@'); at >= 0 {
		userinfo = at > 0 && s[:at] != ":"
		s = s[at+1:]
	}
	host, port, hasPort := splitPort(s)
	if host == "" && (special || hasPort || userinfo) {
		return "", errEmptyHost
	}
	var err error
	if special {
		host, _, err = ParseHost(host)
	} else {
		err = checkOpaqueHost(host)
	}
	if err != nil {
		return "", err
	}
	if hasPort {
		// A backslash ends the port of any scheme.
		port, _, _ = strings.Cut(port, `\`)
		if !validPort(port) {
			return "", errInvalidPort
		}
	}
	return host, nil
}

// splitPort cuts at the first colon outside the brackets of an IPv6 address.
func splitPort(s string) (host, port string, hasPort bool) {
	inside := false
	for i := range len(s) {
		switch s[i] {
		case '[':
			inside = true
		case ']':
			inside = false
		case ':':
			if !inside {
				return s[:i], s[i+1:], true
			}
		}
	}
	return s, "", false
}

func validPort(s string) bool {
	port := 0
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
		if port = port*10 + int(s[i]-'0'); port > 65535 {
			return false
		}
	}
	return true
}

func checkOpaqueHost(host string) error {
	if strings.HasPrefix(host, "[") {
		_, err := parseIPv6(host)
		return err
	}
	if strings.ContainsAny(host, "\x00\t\n\r #/:<>?@[\\]^|") {
		return errInvalidHost
	}
	return nil
}

// ParseHost reads the host of an http address: a domain, which comes back
// in ASCII form, or an IP address (ip is then true).
func ParseHost(s string) (host string, ip bool, err error) {
	if strings.HasPrefix(s, "[") {
		host, err = parseIPv6(s)
		return host, true, err
	}
	domain, err := toASCII(percentDecode(s))
	if err != nil {
		return "", false, err
	}
	if domain == "" {
		return "", false, errEmptyHost
	}
	if endsInNumber(domain) {
		host, err = parseIPv4(domain)
		return host, true, err
	}
	return domain, false, nil
}

// DomainToASCII is the ASCII (punycode) form of a domain; empty when it is
// not one (an IP address, a character no domain has).
func DomainToASCII(domain string) string {
	host, ip, err := ParseHost(domain)
	if err != nil || ip {
		return ""
	}
	return host
}

// DomainToUnicode is a domain as it is displayed, punycode decoded; empty
// when it is not one.
func DomainToUnicode(domain string) string {
	ascii := DomainToASCII(domain)
	if ascii == "" {
		return ""
	}
	unicode, _ := profile.ToUnicode(ascii)
	return unicode
}

// profile is UTS #46 with the choices of the URL Standard: no transitional
// processing, hyphens anywhere, no length limits. The characters a host may
// not have are checked on the result (forbiddenInDomain).
var profile = idna.New(
	idna.MapForLookup(), idna.Transitional(false), idna.BidiRule(), idna.CheckJoiners(true),
	idna.CheckHyphens(false), idna.StrictDomainName(false), idna.VerifyDNSLength(false),
)

// maxInternational bounds the names given to the punycode algorithm, whose
// time grows with the square of the length. DNS allows 253.
const maxInternational = 1000

func toASCII(domain string) (string, error) {
	plain := true
	for i := range len(domain) {
		if domain[i] >= utf8.RuneSelf {
			plain = false
			break
		}
	}
	domain = lowerASCII(domain)
	if !plain || strings.Contains(domain, "xn--") {
		if len(domain) > maxInternational || !utf8.ValidString(domain) || mixedPunycode(domain) {
			return "", errInvalidHost
		}
		ascii, err := profile.ToASCII(domain)
		if err != nil {
			return "", errInvalidHost
		}
		domain = ascii
	}
	for i := range len(domain) {
		if forbiddenInDomain(domain[i]) {
			return "", errInvalidHost
		}
	}
	return domain, nil
}

// mixedPunycode: a label announces punycode and has other characters than
// ASCII, which no browser takes and x/net/idna decodes to something.
func mixedPunycode(domain string) bool {
	domain = norm.NFKC.String(ignored.Replace(domain))
	for label := range strings.FieldsFuncSeq(domain, func(r rune) bool { return r == '.' || r == '\u3002' }) {
		if len(label) >= 4 && strings.EqualFold(label[:4], "xn--") && strings.ContainsFunc(label, func(r rune) bool { return r >= utf8.RuneSelf }) {
			return true
		}
	}
	return false
}

// ignored are the common characters domain names lose when they are mapped:
// the soft hyphen, the zero-width space, the word joiner, the byte-order mark.
var ignored = strings.NewReplacer("\u00ad", "", "\u200b", "", "\u2060", "", "\ufeff", "")

func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

func forbiddenInDomain(c byte) bool {
	return c <= ' ' || c >= 0x7f || strings.IndexByte(`%#/:<>?@[\]^|`, c) >= 0
}

func percentDecode(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// endsInNumber: the last label is a number (decimal, or hexadecimal with
// 0x), so the host can only be an IPv4 address.
func endsInNumber(domain string) bool {
	domain = strings.TrimSuffix(domain, ".")
	last := domain[strings.LastIndexByte(domain, '.')+1:]
	if last == "" {
		return false
	}
	if strings.Trim(last, "0123456789") == "" {
		return true
	}
	_, ok := ipv4Number(last)
	return ok
}

// ipv4Number reads a part of an IPv4 address in decimal, octal (leading 0)
// or hexadecimal (0x). Numbers beyond 32 bits come back as more than 32 bits.
func ipv4Number(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	base := 10
	switch {
	case strings.HasPrefix(s, "0x"):
		s, base = s[2:], 16
	case len(s) >= 2 && s[0] == '0':
		s, base = s[1:], 8
	}
	if s == "" {
		return 0, true
	}
	if strings.Trim(s, "0123456789abcdef"[:base]) != "" {
		return 0, false
	}
	n, err := strconv.ParseUint(s, base, 64)
	if err != nil {
		return 1 << 32, true
	}
	return n, true
}

// parseIPv4 reads the forms browsers accept: 127.1, 0x7f000001, 0177.0.0.1.
func parseIPv4(domain string) (string, error) {
	parts := strings.Split(strings.TrimSuffix(domain, "."), ".")
	if len(parts) > 4 {
		return "", errInvalidHost
	}
	var address uint64
	for i, part := range parts {
		n, ok := ipv4Number(part)
		if !ok {
			return "", errInvalidHost
		}
		if i < len(parts)-1 {
			if n > 255 {
				return "", errInvalidHost
			}
			address |= n << (8 * (3 - i))
			continue
		}
		// The last part fills the remaining bytes.
		if n >= 1<<(8*(4-i)) {
			return "", errInvalidHost
		}
		address |= n
	}
	b := [4]byte{byte(address >> 24), byte(address >> 16), byte(address >> 8), byte(address)}
	return netip.AddrFrom4(b).String(), nil
}

// parseIPv6 reads an address in brackets and writes it in its canonical
// form, always in hexadecimal.
func parseIPv6(s string) (string, error) {
	inner, ok := strings.CutSuffix(s[1:], "]")
	if !ok || strings.Contains(inner, "%") {
		return "", errInvalidHost
	}
	addr, err := netip.ParseAddr(inner)
	if err != nil || !addr.Is6() {
		return "", errInvalidHost
	}
	bytes := addr.As16()
	var groups [8]uint16
	for i := range groups {
		groups[i] = uint16(bytes[2*i])<<8 | uint16(bytes[2*i+1])
	}
	// The longest run of two or more zeros, the first of equals, is "::".
	start, length := -1, 1
	for i := 0; i < 8; i++ {
		j := i
		for j < 8 && groups[j] == 0 {
			j++
		}
		if j-i > length {
			start, length = i, j-i
		}
		i = max(i, j-1)
	}
	var b strings.Builder
	b.WriteByte('[')
	for i := 0; i < 8; i++ {
		if i == start {
			b.WriteString("::")
			i += length - 1
			continue
		}
		if i > 0 && i != start+length {
			b.WriteByte(':')
		}
		b.WriteString(strconv.FormatUint(uint64(groups[i]), 16))
	}
	b.WriteByte(']')
	return b.String(), nil
}

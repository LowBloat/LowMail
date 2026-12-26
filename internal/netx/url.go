package netx

import (
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

var errBadURL = errors.New("invalid URL")

// hostNames maps an international host name to its ASCII form as browsers
// do (UTS #46, non-transitional).
var hostNames = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.Transitional(false), idna.StrictDomainName(false), idna.CheckHyphens(false))

// ParseURL reads a web address the way browsers do, so what LowMail checks
// and shows is what a browser would open: characters that do not belong in
// a URL are escaped, the host is in lower case and ASCII, IPv4 addresses in
// other notations (http://2130706433) become plain ones, a default port
// goes away and an empty path is "/". Other schemes than http and https are
// left as they are, for the caller to refuse.
func ParseURL(text string) (*url.URL, error) {
	text = trimURL(text)
	scheme, rest, ok := cutScheme(text)
	if !ok {
		return nil, errBadURL
	}
	if scheme != "http" && scheme != "https" {
		return url.Parse(text)
	}
	u := &url.URL{Scheme: scheme}
	rest, fragment, hasFragment := strings.Cut(rest, "#")
	rest, query, hasQuery := strings.Cut(rest, "?")
	rest = strings.TrimLeft(strings.ReplaceAll(rest, `\`, "/"), "/")
	authority, path, _ := strings.Cut(rest, "/")
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		u.User = userinfo(authority[:at])
		authority = authority[at+1:]
	}
	var err error
	if u.Host, err = parseHost(authority, scheme); err != nil {
		return nil, err
	}
	// net/url keeps both the decoded form and the exact one, but only while
	// the exact one has no character it would escape itself: with one, it
	// writes the address anew from the decoded form, where %2F is a slash. So
	// "|", "^" and the like, which browsers leave alone, are escaped here.
	u.RawPath = cleanPath(path)
	u.Path, _ = url.PathUnescape(u.RawPath)
	if hasQuery {
		u.RawQuery = escape(query, ` "#<>'`)
		u.ForceQuery = query == ""
	}
	if hasFragment {
		u.RawFragment = escape(fixPercents(fragment), " \"#<>\\^`{|}")
		u.Fragment, _ = url.PathUnescape(u.RawFragment)
	}
	return u, nil
}

// JoinURL reads an address that a page or an answer at base names (a
// Location, an href), which may leave out what is the same as in base, as
// browsers do; see ParseURL. base is an http or https address.
func JoinURL(base *url.URL, ref string) (*url.URL, error) {
	ref = trimURL(ref)
	if scheme, rest, ok := cutScheme(ref); ok {
		if scheme != base.Scheme || slashes(rest) >= 2 {
			return ParseURL(ref)
		}
		ref = rest // "https:x" is x next to a base with https.
	}
	if slashes(ref) >= 2 {
		return ParseURL(base.Scheme + ":" + ref)
	}
	path := base.EscapedPath()
	switch {
	case slashes(ref) == 1:
		path = ""
	case ref == "" || ref[0] == '#':
		if base.RawQuery != "" || base.ForceQuery {
			path += "?" + base.RawQuery
		}
	case ref[0] != '?':
		path = path[:strings.LastIndexByte(path, '/')+1]
		if path == "" {
			path = "/"
		}
	}
	site := url.URL{Scheme: base.Scheme, User: base.User, Host: base.Host}
	return ParseURL(site.String() + path + ref)
}

// slashes counts those an address begins with; browsers take a backslash
// for one.
func slashes(s string) int { return len(s) - len(strings.TrimLeft(s, `/\`)) }

// trimURL takes away what browsers ignore in an address.
func trimURL(text string) string {
	text = strings.TrimFunc(text, func(r rune) bool { return r <= ' ' })
	return strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(text)
}

// cutScheme splits an address after its scheme, returned in lower case.
func cutScheme(text string) (scheme, rest string, ok bool) {
	scheme, rest, ok = strings.Cut(text, ":")
	scheme = LowerASCII(scheme)
	for i, c := range []byte(scheme) {
		letter := c >= 'a' && c <= 'z'
		if !letter && (i == 0 || !(c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.')) {
			return "", "", false
		}
	}
	return scheme, rest, ok && scheme != ""
}

// userinfo is nil when there is neither a user name nor a password.
func userinfo(text string) *url.Userinfo {
	name, password, _ := strings.Cut(text, ":")
	if name == "" && password == "" {
		return nil
	}
	unescape := func(s string) string {
		s, _ = url.PathUnescape(fixPercents(s))
		return s
	}
	if password == "" {
		return url.User(unescape(name))
	}
	return url.UserPassword(unescape(name), unescape(password))
}

func parseHost(authority, scheme string) (string, error) {
	host, port := authority, ""
	if strings.HasPrefix(authority, "[") {
		end := strings.IndexByte(authority, ']')
		if end < 0 {
			return "", errBadURL
		}
		addr, err := netip.ParseAddr(authority[1:end])
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", errBadURL
		}
		host = "[" + addr.String() + "]"
		after := authority[end+1:]
		if after != "" && after[0] != ':' {
			return "", errBadURL
		}
		port = strings.TrimPrefix(after, ":")
	} else {
		host, port, _ = strings.Cut(authority, ":")
		var err error
		if host, err = parseHostName(host); err != nil {
			return "", err
		}
	}
	if port == "" {
		return host, nil
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return "", errBadURL
	}
	if scheme == "https" && n == 443 || scheme == "http" && n == 80 {
		return host, nil
	}
	return host + ":" + strconv.FormatUint(n, 10), nil
}

func parseHostName(text string) (string, error) {
	host, err := url.PathUnescape(fixPercents(text))
	if err != nil {
		return "", errBadURL
	}
	if ascii(host) && !strings.Contains(strings.ToLower(host), "xn--") {
		host = strings.ToLower(host)
	} else if host, err = hostNames.ToASCII(host); err != nil {
		return "", errBadURL
	}
	if host == "" || strings.ContainsFunc(host, func(r rune) bool {
		return r <= ' ' || r >= 0x7f || strings.ContainsRune(`#/:<>?@[\]^|%`, r)
	}) {
		return "", errBadURL
	}
	name := strings.TrimSuffix(host, ".")
	if isNumber(name[strings.LastIndexByte(name, '.')+1:]) {
		return parseIPv4(name)
	}
	return host, nil
}

// LowerASCII is s with the ASCII letters in lower case and all others as they
// are, how mail and web protocols compare names. strings.ToLower would also
// turn the Kelvin sign into a "k", and one e-mail address into another.
func LowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// PercentDecode undoes %XX escapes. A percent sign that begins none stays,
// and what is not UTF-8 becomes U+FFFD.
func PercentDecode(s string) string {
	s, _ = url.PathUnescape(fixPercents(s))
	return strings.ToValidUTF8(s, "\uFFFD")
}

func ascii(s string) bool {
	for _, c := range []byte(s) {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

// isNumber reports a host label that is a decimal, octal or hexadecimal
// number: a host that ends in one can only be an IPv4 address.
func isNumber(label string) bool {
	if label == "" {
		return false
	}
	if strings.Trim(label, "0123456789") == "" {
		return true
	}
	hex, ok := strings.CutPrefix(strings.ToLower(label), "0x")
	return ok && strings.Trim(hex, "0123456789abcdef") == ""
}

// parseIPv4 reads the forms inet_aton takes: one to four numbers, the last
// one filling the bytes that are left.
func parseIPv4(text string) (string, error) {
	parts := strings.Split(text, ".")
	if len(parts) > 4 {
		return "", errBadURL
	}
	var ip uint64
	for i, part := range parts {
		n, err := parseIPv4Number(part)
		if err != nil {
			return "", err
		}
		bits := 8
		if i == len(parts)-1 {
			bits = 8 * (5 - len(parts))
		}
		if n>>bits != 0 {
			return "", errBadURL
		}
		ip = ip<<bits | n
	}
	return netip.AddrFrom4([4]byte{byte(ip >> 24), byte(ip >> 16), byte(ip >> 8), byte(ip)}).String(), nil
}

func parseIPv4Number(s string) (uint64, error) {
	if !isNumber(s) {
		return 0, errBadURL
	}
	base := 10
	if hex, ok := strings.CutPrefix(s, "0x"); ok {
		s, base = "0"+hex, 16
	} else if len(s) > 1 && s[0] == '0' {
		base = 8
	}
	n, err := strconv.ParseUint(s, base, 33)
	if err != nil {
		return 0, errBadURL
	}
	return n, nil
}

// cleanPath resolves "." and ".." and escapes what a path cannot hold.
func cleanPath(path string) string {
	var out []string
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		last := i == len(segments)-1
		switch strings.ReplaceAll(strings.ToLower(segment), "%2e", ".") {
		case "..":
			out = out[:max(len(out)-1, 0)]
			if last {
				out = append(out, "")
			}
		case ".":
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, escape(fixPercents(segment), " \"#<>?^`{|}"))
		}
	}
	return "/" + strings.Join(out, "/")
}

// escape writes control and non-ASCII characters and those of set as %XX.
func escape(s, set string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c < ' ' || c >= 0x7f || strings.IndexByte(set, c) >= 0 {
			const digits = "0123456789ABCDEF"
			b.Write([]byte{'%', digits[c>>4], digits[c&15]})
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// fixPercents escapes the percent signs that begin no escape, which
// net/url refuses.
func fixPercents(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	hex := func(i int) bool { return i < len(s) && strings.IndexByte("0123456789abcdefABCDEF", s[i]) >= 0 }
	var b strings.Builder
	for i := range len(s) {
		b.WriteByte(s[i])
		if s[i] == '%' && !(hex(i+1) && hex(i+2)) {
			b.WriteString("25")
		}
	}
	return b.String()
}

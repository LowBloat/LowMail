package sanitize

import (
	"strings"

	"golang.org/x/net/publicsuffix"
)

// linkAddress is what the address of a link means. People write links by hand
// that no browser can follow from a message, which has no address of its own:
// "www.example.com/x", "//example.com/x", "ana@example.com". They mean the web
// site or the person, and a link that does nothing looks like a broken
// program. A place in the same message ("#top") stays one, and anything else
// is given back as it is.
func linkAddress(href string) string {
	// Browsers drop line breaks inside an address and spaces around it.
	s := strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(href)
	s = strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
	if strings.HasPrefix(s, "#") {
		return s
	}
	if len(s) > 2 && isSlash(s[0]) && isSlash(s[1]) {
		return "https:" + s
	}
	host, rest := s, ""
	if i := strings.IndexAny(s, `/\?#:`); i >= 0 {
		host, rest = s[:i], s[i:]
	}
	if port, ok := strings.CutPrefix(rest, ":"); ok && (port == "" || port[0] < '0' || port[0] > '9') {
		return href // "mailto:", "javascript:"
	}
	if person, domain, ok := strings.Cut(host, "@"); ok {
		if person != "" && rest == "" && isSite(domain) {
			return "mailto:" + s
		}
		return href
	}
	if isSite(host) {
		return "https://" + s
	}
	return href
}

func isSlash(b byte) bool { return b == '/' || b == '\\' }

// isSite tells the name of a site from that of a file ("page.html"): it ends
// in a domain that exists, and has something before it.
func isSite(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if strings.ContainsFunc(host, func(r rune) bool { return r <= ' ' || strings.ContainsRune(`"'<>()%,;`, r) }) {
		return false
	}
	suffix, icann := publicsuffix.PublicSuffix(host)
	return (icann || strings.Contains(suffix, ".")) && len(host) > len(suffix)+1 && host[0] != '.'
}

// Package openurl hands links to the user's default browser, mail, phone or
// messaging app, and saved files to the app that opens them.
//
// Links come from messages, which strangers write: only addresses of a few
// schemes leave LowMail, rewritten so that every app reads them the way the
// webview showed them. Everything else (file:, javascript:, \\server\share,
// programs) is refused.
package openurl

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// The codes of the errors, for the interface's own texts.
const (
	codeRefused = "linkRefused"
	codeFailed  = "openFailed"
)

var errRefused = apperr.NewInvalid("LowMail opens only web, e-mail, phone and SMS links.").WithCode(codeRefused)

// Open opens address with the user's default app. It returns once that app has
// been started, or with an error when the address is refused or no app opens
// it: show it, a click that does nothing cannot be told from a broken link.
func Open(address string) error {
	clean, err := Clean(address)
	if err != nil {
		return err
	}
	if err := open(clean); err != nil {
		return apperr.NewInternal("The link could not be opened.").WithDetail(err.Error()).WithCode(codeFailed)
	}
	return nil
}

// OpenFile opens the file at path, which must be absolute, with the app the
// user has for it. A program would run: the caller refuses those first.
func OpenFile(path string) error {
	failed := func(err error) error {
		return apperr.NewInternal("No app opens this kind of file.").WithDetail(err.Error()).WithCode(codeFailed)
	}
	if !filepath.IsAbs(path) {
		return apperr.NewInvalid("The file could not be opened.").WithDetail("not an absolute path: " + path)
	}
	if _, err := os.Stat(path); err != nil {
		return failed(err)
	}
	if err := openFile(path); err != nil {
		return failed(err)
	}
	return nil
}

// Clean checks address and returns it as Open passes it on: an http, https,
// mailto, tel or sms address in plain ASCII, without characters that end an
// argument on a command line. It reads it as browsers do (WHATWG URL): spaces
// around it and line breaks inside it do not count, neither does the case of
// the scheme, and a backslash in a web address is a slash.
func Clean(address string) (string, error) {
	address = strings.TrimFunc(address, func(r rune) bool { return r <= ' ' })
	address = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(address)
	scheme, rest, ok := strings.Cut(address, ":")
	if !ok || !utf8.ValidString(rest) {
		return "", errRefused
	}
	switch scheme = strings.ToLower(scheme); scheme {
	case "http", "https":
		return cleanWeb(scheme, rest)
	case "mailto", "tel", "sms":
		if rest = escape(rest); rest == "" {
			return "", errRefused
		}
		return scheme + ":" + rest, nil
	}
	return "", errRefused
}

func cleanWeb(scheme, rest string) (string, error) {
	rest = strings.TrimLeft(rest, `/\`)
	end := strings.IndexAny(rest, `/\?#`)
	if end < 0 {
		end = len(rest)
	}
	authority, rest := rest[:end], rest[end:]
	userinfo := ""
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		userinfo, authority = escape(authority[:at])+"@", authority[at+1:]
	}
	host, port := authority, ""
	if colon := strings.LastIndexByte(authority, ':'); colon > strings.LastIndexByte(authority, ']') {
		host, port = authority[:colon], authority[colon:]
	}
	if strings.Trim(port, ":0123456789") != "" {
		return "", errRefused
	}
	host, ok := cleanHost(host)
	if !ok {
		return "", errRefused
	}
	path := rest
	if query := strings.IndexAny(rest, "?#"); query >= 0 {
		path = rest[:query]
	}
	path = strings.ReplaceAll(path, `\`, "/")
	return scheme + "://" + userinfo + host + port + escape(path+rest[len(path):]), nil
}

// cleanHost returns the host in ASCII: international names as punycode.
func cleanHost(host string) (string, bool) {
	if literal, ok := strings.CutPrefix(host, "["); ok {
		literal, ok = strings.CutSuffix(literal, "]")
		return host, ok && literal != "" && strings.Trim(literal, "0123456789abcdefABCDEF:.") == ""
	}
	host, err := url.PathUnescape(host)
	if err != nil || host == "" {
		return "", false
	}
	for _, r := range host {
		if r >= utf8.RuneSelf {
			host, err = idna.Lookup.ToASCII(host)
			if err != nil {
				return "", false
			}
			break
		}
	}
	// WHATWG's forbidden domain code points, and the quotes and separators
	// shells know.
	for _, c := range []byte(host) {
		if c <= ' ' || c >= 0x7f || strings.IndexByte("\"#%/:<>?@[\\]^|`'$&;(){}!*,=~+", c) >= 0 {
			return "", false
		}
	}
	return strings.ToLower(host), host != ""
}

// escape percent-encodes what may not stand in an address as it is. A "%"
// stays: the address is escaped already, or it is a sloppy one that browsers
// accept.
func escape(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for _, c := range []byte(s) {
		if c <= ' ' || c >= 0x7f || strings.IndexByte("\"<>\\^`{|}", c) >= 0 {
			b.Write([]byte{'%', hex[c>>4], hex[c&15]})
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

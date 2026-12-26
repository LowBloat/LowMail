// Package unsubscribe leaves mailing lists: the List-Unsubscribe header
// (RFC 2369) and its one-click form (RFC 8058).
//
// The engine picks the method: an HTTPS POST when the sender offers
// one-click (netx.PostOneClick), else an e-mail to the list's mailto:
// address, else the sender's page, opened in the browser by the interface.
package unsubscribe

import (
	"net/url"
	"strings"
	"unicode"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

const (
	defaultSubject = "unsubscribe"
	// maxMailBody is the longest body taken from a mailto: URI, in
	// characters.
	maxMailBody = 4000
)

// Plan is what unsubscribing from one message does.
type Plan struct {
	Method model.UnsubscribeMethod
	// URL that UnsubscribeOneClick posts to, or the page UnsubscribeBrowser
	// opens.
	URL string
	// To, Subject and Body of the e-mail that UnsubscribeMail sends from the
	// account to the list.
	To, Subject, Body string
}

// Target is where the request goes, for people to read: a host or an
// address.
func (p Plan) Target() string {
	if p.Method == model.UnsubscribeMail {
		return p.To
	}
	u, err := url.Parse(p.URL)
	if err != nil {
		return p.URL
	}
	return strings.TrimSuffix(u.Host, ":"+u.Port())
}

// uris are those of a List-Unsubscribe header, in order: each one inside
// <>, without the white space of folded lines.
func uris(header string) (out []string) {
	for {
		_, after, found := strings.Cut(header, "<")
		if !found {
			return out
		}
		uri, rest, found := strings.Cut(after, ">")
		if !found {
			return out
		}
		uri = strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, uri)
		if uri != "" {
			out = append(out, uri)
		}
		header = rest
	}
}

// IsOneClick reports that a List-Unsubscribe-Post header asks for
// one-click.
func IsOneClick(post string) bool {
	return netx.LowerASCII(strings.TrimSpace(post)) == netx.LowerASCII(netx.OneClick)
}

func hasScheme(uri, scheme string) bool {
	return len(uri) >= len(scheme) && strings.EqualFold(uri[:len(scheme)], scheme)
}

// Plans is every way the message offers, best first: one-click when offered
// with an https URI, then the e-mail address, then the page. At most one of
// each.
func Plans(header string, oneClick bool) (out []Plan) {
	uris := uris(header)
	web := func(scheme string) string {
		for _, uri := range uris {
			if hasScheme(uri, scheme) {
				if u, err := netx.ParseURL(uri); err == nil {
					return u.String()
				}
			}
		}
		return ""
	}
	https := web("https:")
	if oneClick && https != "" {
		out = append(out, Plan{Method: model.UnsubscribeOneClick, URL: https})
	}
	for _, uri := range uris {
		if mail, ok := parseMailto(uri); ok {
			out = append(out, mail)
			break
		}
	}
	page := https
	if page == "" {
		page = web("http:")
	}
	if page != "" {
		out = append(out, Plan{Method: model.UnsubscribeBrowser, URL: page})
	}
	return out
}

// parseMailto reads a mailto: URI (RFC 6068) as an unsubscribe e-mail: the
// first valid address, the subject ("unsubscribe" when missing) and the
// body. "+" stays a plus sign there.
func parseMailto(uri string) (Plan, bool) {
	const scheme = "mailto:"
	if !hasScheme(uri, scheme) {
		return Plan{}, false
	}
	path, query, _ := strings.Cut(uri[len(scheme):], "?")
	to := strings.Split(netx.PercentDecode(path), ",")
	var subject, body string
	for pair := range strings.SplitSeq(query, "&") {
		key, value, _ := strings.Cut(pair, "=")
		value = netx.PercentDecode(value)
		switch netx.LowerASCII(netx.PercentDecode(key)) {
		case "to":
			to = append(to, strings.Split(value, ",")...)
		case "subject":
			subject = value
		case "body":
			body = value
		}
	}
	plan := Plan{Method: model.UnsubscribeMail, Subject: oneLine(subject), Body: firstRunes(body, maxMailBody)}
	if plan.Subject == "" {
		plan.Subject = defaultSubject
	}
	for _, a := range to {
		if a = strings.TrimSpace(a); address.Validate(a) == nil {
			plan.To = a
			return plan, true
		}
	}
	return Plan{}, false
}

// oneLine joins lines with spaces: the message chose the subject, and must
// not add headers through it.
func oneLine(s string) string {
	var lines []string
	for _, line := range strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' }) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, " ")
}

func firstRunes(s string, n int) string {
	for i := range s {
		if n--; n < 0 {
			return s[:i]
		}
	}
	return s
}

// listKey names the list a message belongs to, to remember that the user
// left it: its List-Id, else the sender's address. Not the sender's domain:
// on a shared domain (a webmail provider, a newsletter platform) that would
// mark every other list from it as left too.
func listKey(listID string, from []model.Address) (string, bool) {
	if start, end := strings.LastIndexByte(listID, '<'), strings.LastIndexByte(listID, '>'); start >= 0 && start < end {
		listID = listID[start+1 : end]
	}
	if id := netx.LowerASCII(strings.TrimSpace(listID)); id != "" {
		return "list:" + id, true
	}
	if len(from) == 0 {
		return "", false
	}
	email := netx.LowerASCII(strings.TrimSpace(from[0].Email))
	at := strings.LastIndexByte(email, '@')
	return "from:" + email, at > 0 && at < len(email)-1
}

func option(p Plan) model.UnsubscribeOption {
	o := model.UnsubscribeOption{Method: p.Method, Target: p.Target()}
	switch p.Method {
	case model.UnsubscribeBrowser:
		o.URL = &p.URL
	case model.UnsubscribeMail:
		o.Subject, o.Body = &p.Subject, &p.Body
	}
	return o
}

// Info is what the reading pane shows about unsubscribing: the engine's
// choice, and the other ways to fall back on. It is nil when the message
// offers none. header and listID are the List-Unsubscribe and List-Id
// headers, empty when missing.
func Info(header string, oneClick bool, listID string, from []model.Address) *model.UnsubscribeInfo {
	plans := Plans(header, oneClick)
	if len(plans) == 0 {
		return nil
	}
	first := option(plans[0])
	list, ok := listKey(listID, from)
	if !ok {
		list = "target:" + netx.LowerASCII(first.Target)
	}
	info := &model.UnsubscribeInfo{
		Method: first.Method, Target: first.Target, URL: first.URL, Subject: first.Subject, Body: first.Body, List: list,
	}
	for _, p := range plans[1:] {
		info.Alternatives = append(info.Alternatives, option(p))
	}
	return info
}

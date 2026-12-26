package trust

import (
	"errors"
	"iter"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/trust/weburl"
)

// fileExtensions are the endings that make name.ext a file or a code library
// (Node.js) rather than a domain.
var fileExtensions = []string{
	"asp", "aspx", "csv", "doc", "docx", "eml", "gif", "htm", "html", "ics", "jpeg", "jpg", "js", "json", "jsp", "jsx",
	"md", "mp3", "mp4", "odt", "pdf", "php", "png", "ppt", "pptx", "py", "rb", "svg", "ts", "tsx", "txt", "vcf", "webp",
	"xls", "xlsx", "xml",
}

// invisible characters take no room on screen: zero-width spaces and
// joiners, soft hyphens, bidirectional controls and the byte-order mark. A
// link text can hide them inside a domain (bank&#8203;.example).
func invisible(r rune) bool {
	switch {
	case r == 0xad, r == 0x34f, r == 0x61c, r == 0x180e, r == 0xfeff,
		r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2060 && r <= 0x2064, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// textHost is the host a link's visible text names, when the text is or
// contains a URL or a domain (https://bank.example/login, www.bank.example,
// bank.example, "Acesse https://bank.example/ agora"): the first such word
// counts. In ASCII (punycode) form.
func textHost(text string) (string, bool) {
	text = strings.Map(func(r rune) rune {
		if invisible(r) {
			return -1
		}
		return r
	}, text)
	for word := range strings.FieldsSeq(text) {
		if host, ok := wordHost(word); ok {
			return host, true
		}
	}
	return "", false
}

// wordHost is the host one word of a link text names (see textHost). A bare
// domain (no scheme, no www.) must end in a lowercase suffix that is not a
// file extension, unless a path follows: Node.js and ASP.NET are names, not
// sites.
func wordHost(word string) (string, bool) {
	t := strings.TrimRight(strings.TrimLeft(word, `(<["'`), `.,;:!?)>]"'`)
	if t == "" {
		return "", false
	}
	lower := strings.ToLower(t)
	hasScheme := strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
	// An @ before the path is an e-mail address (or user info); one in the
	// path or query (/login?u=ana@bank.example) is fine.
	authority := lower
	if _, after, ok := strings.Cut(lower, "://"); ok {
		authority = after
	}
	if strings.Contains(beforePath(authority), "@") {
		return "", false
	}
	if !hasScheme && !strings.HasPrefix(lower, "www.") && !bareDomain(t, lower) {
		return "", false
	}
	if !hasScheme {
		lower = "http://" + lower
	}
	u, err := weburl.Parse(lower)
	if err != nil {
		return "", false
	}
	host := strings.TrimRight(u.Host, ".")
	return host, strings.Contains(host, ".")
}

func beforePath(s string) string {
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		return s[:i]
	}
	return s
}

// bareDomain: a word without scheme names a site; lower is the word in
// lowercase.
func bareDomain(word, lower string) bool {
	labels := strings.Split(beforePath(lower), ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" || strings.ContainsFunc(label, func(r rune) bool { return r != '-' && !alphabetic(r) && !unicode.IsNumber(r) }) {
			return false
		}
	}
	suffix := labels[len(labels)-1]
	if utf8.RuneCountInString(suffix) < 2 || strings.ContainsFunc(suffix, func(r rune) bool { return !alphabetic(r) }) {
		return false
	}
	if strings.Contains(lower, "/") {
		return true
	}
	written := beforePath(word)
	written = written[strings.LastIndexByte(written, '.')+1:]
	return !slices.Contains(fileExtensions, suffix) && !strings.ContainsFunc(written, uppercase)
}

func alphabetic(r rune) bool {
	return unicode.IsLetter(r) || unicode.In(r, unicode.Nl, unicode.Other_Alphabetic)
}

func uppercase(r rune) bool {
	return unicode.IsUpper(r) || unicode.Is(unicode.Other_Uppercase, r)
}

// Hidden says how an inline style hides an element's text, so a link text
// can slip a word break or a decoy into it.
type Hidden int

const (
	// NotHidden: the text shows.
	NotHidden Hidden = iota
	// HiddenAlways: display:none, opacity:0. Nothing inside shows.
	HiddenAlways
	// HiddenUnlessReset: font-size:0, visibility:hidden. An element inside
	// can show again with its own style (see ShowsText).
	HiddenUnlessReset
)

// declarations walks the declarations of an inline style: lowercase
// property and lowercase value without !important.
func declarations(style string) iter.Seq2[string, string] {
	return func(yield func(property, value string) bool) {
		for declaration := range strings.SplitSeq(style, ";") {
			property, value, ok := strings.Cut(declaration, ":")
			if !ok {
				continue
			}
			value = strings.TrimSpace(value)
			for strings.HasSuffix(value, "!important") {
				value = strings.TrimSuffix(value, "!important")
			}
			if !yield(lowerASCII(strings.TrimSpace(property)), lowerASCII(strings.TrimSpace(value))) {
				return
			}
		}
	}
}

// zero: the value starts with a number and the number is zero (0, 0px, 0.0em).
func zero(value string) bool {
	if end := strings.IndexFunc(value, func(r rune) bool { return (r < '0' || r > '9') && r != '.' }); end >= 0 {
		value = value[:end]
	}
	n, ok := number(value)
	return ok && n == 0
}

// HidesText says whether an inline style hides the text of its element.
func HidesText(style string) Hidden {
	hidden := NotHidden
	for property, value := range declarations(style) {
		switch property {
		case "display":
			if value == "none" {
				return HiddenAlways
			}
		case "opacity":
			if zero(value) {
				return HiddenAlways
			}
		case "visibility":
			if value == "hidden" || value == "collapse" {
				hidden = HiddenUnlessReset
			}
		case "font-size":
			if zero(value) {
				hidden = HiddenUnlessReset
			}
		}
	}
	return hidden
}

// ShowsText says whether an inline style makes text show again inside a
// HiddenUnlessReset element: a non-zero font-size or visibility:visible.
func ShowsText(style string) bool {
	for property, value := range declarations(style) {
		if property == "font-size" && !zero(value) || property == "visibility" && value == "visible" {
			return true
		}
	}
	return false
}

// HrefHost is the host an http(s) link opens.
func HrefHost(href string) (string, bool) {
	href = strings.TrimSpace(href)
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	}
	u, err := weburl.Parse(href)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	return strings.TrimRight(u.Host, "."), true
}

// LinkMismatch is the host a link's text shows when it belongs to another
// organisation than the one the link opens (www. and subdomains of the same
// registrable domain are fine).
func LinkMismatch(text, href string) (string, bool) {
	shown, ok := textHost(text)
	if !ok {
		return "", false
	}
	actual, ok := HrefHost(href)
	if !ok || address.RegistrableDomain(shown) == address.RegistrableDomain(actual) {
		return "", false
	}
	return shown, true
}

// trackerHosts serve open-tracking pixels for mailing services and e-mail
// trackers (matched with their subdomains).
var trackerHosts = []string{
	"awstrack.me", "bananatag.com", "doubleclick.net", "emltrk.com", "exct.net", "getnotify.com", "google-analytics.com",
	"list-manage.com", "mailfoogae.appspot.com", "mailtrack.io", "mandrillapp.com", "mixpanel.com", "sendgrid.net", "yesware.com",
}

// IsTrackerHost says whether a host is known to serve tracking pixels.
func IsTrackerHost(host string) bool {
	host = lowerASCII(strings.TrimRight(host, "."))
	return slices.ContainsFunc(trackerHosts, func(tracker string) bool {
		rest, ok := strings.CutSuffix(host, tracker)
		return ok && (rest == "" || strings.HasSuffix(rest, "."))
	})
}

// IsPixel recognises an image nobody is meant to see: 1x1 (or zero-sized) by
// its attributes or style, or hidden with display:none, visibility:hidden or
// opacity:0. Attributes the image lacks are passed empty.
func IsPixel(width, height, style string) bool {
	w, hasWidth := pixels(width)
	h, hasHeight := pixels(height)
	for property, value := range declarations(style) {
		n, isLength := pixels(value)
		switch property {
		case "display":
			if value == "none" {
				return true
			}
		case "visibility":
			if value == "hidden" {
				return true
			}
		case "opacity":
			if o, ok := number(value); ok && o <= 0 {
				return true
			}
		case "max-width", "max-height":
			if isLength && n <= 0 {
				return true
			}
		case "width":
			if isLength {
				w, hasWidth = n, true
			}
		case "height":
			if isLength {
				h, hasHeight = n, true
			}
		}
	}
	switch {
	case hasWidth && hasHeight:
		return w <= 1 && h <= 1
	case hasWidth:
		return w <= 0
	case hasHeight:
		return h <= 0
	}
	return false
}

// pixels reads a CSS or attribute length (1, 1px).
func pixels(value string) (float64, bool) {
	return number(strings.TrimSpace(strings.TrimSuffix(lowerASCII(strings.TrimSpace(value)), "px")))
}

func number(s string) (float64, bool) {
	if strings.ContainsAny(s, "xX_") {
		return 0, false
	}
	n, err := strconv.ParseFloat(s, 32)
	return n, err == nil || errors.Is(err, strconv.ErrRange)
}

func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

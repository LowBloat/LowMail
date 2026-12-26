package imap

import (
	"math"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

// fetchData is what one FETCH response tells about a message. Servers may
// send it in parts, and on their own when a flag changes.
type fetchData struct {
	// uid is 0 when the response has none.
	uid uint32
	// flags as the server names them; hasFlags tells no flags from no
	// answer.
	flags    []string
	hasFlags bool
	modSeq   uint64
	// arrived is INTERNALDATE in milliseconds since the epoch.
	arrived *int64
	size    uint32
	// files: the BODYSTRUCTURE has attachments; nil without one.
	files *bool
	// header and body are nil when not in the response.
	header []byte
	body   []byte
}

// merge adds what a later response says about the same message.
func (f *fetchData) merge(next *fetchData) {
	if next.hasFlags {
		f.flags, f.hasFlags = next.flags, true
	}
	f.modSeq = max(f.modSeq, next.modSeq)
	if next.arrived != nil {
		f.arrived = next.arrived
	}
	if next.size != 0 {
		f.size = next.size
	}
	if next.files != nil {
		f.files = next.files
	}
	if next.header != nil {
		f.header = next.header
	}
	if next.body != nil {
		f.body = next.body
	}
}

// fetch reads the attributes of a FETCH response: (UID 5 FLAGS (\Seen) ...).
// Those the client does not know are skipped, whatever they hold.
func (s *scanner) fetch() (response, error) {
	s.spaces()
	if !s.take('(') {
		return nil, errSyntax
	}
	f := &fetchData{}
	for {
		s.spaces()
		if s.take(')') {
			return f, nil
		}
		name := s.attribute()
		s.spaces()
		v, err := s.value(0)
		if err != nil {
			return nil, err
		}
		if err := f.set(name, v); err != nil {
			return nil, err
		}
	}
}

// attribute reads the name of a FETCH attribute in upper case, with its
// section: BODY[HEADER.FIELDS (DATE FROM)].
func (s *scanner) attribute() string {
	start := s.i
	section := false
	for ; s.i < len(s.b); s.i++ {
		c := s.b[s.i]
		if section {
			section = c != ']'
			continue
		}
		if c == '[' {
			section = true
		} else if isDelimiter(c) || c == '"' || c == '{' {
			break
		}
	}
	return upperASCII(string(s.b[start:s.i]))
}

func (f *fetchData) set(name string, v node) error {
	switch name {
	case "UID":
		n, ok := v.number()
		if !ok || n > math.MaxUint32 {
			return errSyntax
		}
		f.uid = uint32(n)
	case "FLAGS":
		f.flags, f.hasFlags = nil, true
		for _, flag := range v.list {
			f.flags = append(f.flags, text(flag.text))
		}
	case "MODSEQ":
		// In parentheses, which some servers forget.
		if v.kind == listNode {
			v = v.at(0)
		}
		f.modSeq, _ = v.number()
	case "INTERNALDATE":
		if t, err := time.Parse("_2-Jan-2006 15:04:05 -0700", strings.TrimSpace(string(v.text))); err == nil {
			ms := t.UnixMilli()
			f.arrived = &ms
		}
	case "RFC822.SIZE":
		n, _ := v.number()
		f.size = clamp32(n)
	case "BODYSTRUCTURE":
		if v.kind == listNode {
			files := hasAttachments(v)
			f.files = &files
		}
	default:
		if v.kind != stringNode {
			return nil
		}
		// A partial fetch would tell where it starts: BODY[]<0>.
		section, _, _ := strings.Cut(name, "<")
		switch {
		case section == "BODY[]" || section == "RFC822":
			f.body = v.text
		case section == "RFC822.HEADER" || strings.HasPrefix(section, "BODY[HEADER"):
			f.header = v.text
		}
	}
	return nil
}

// flagsOf sorts out a message's flags. Names are compared without regard to
// case, as servers differ in it; labels keep the case they have.
func flagsOf(names []string) model.Flags {
	var out model.Flags
	for _, name := range names {
		switch netx.LowerASCII(name) {
		case `\seen`:
			out.Seen = true
		case `\answered`:
			out.Answered = true
		case `\flagged`:
			out.Flagged = true
		case `\deleted`:
			out.Deleted = true
		case `\draft`:
			out.Draft = true
		case "$forwarded":
			out.Forwarded = true
		case "$junk", "junk":
			out.Junk = true
		case "$notjunk", "notjunk", "nonjunk":
		default:
			if name != "" && !strings.HasPrefix(name, `\`) {
				out.Keywords = append(out.Keywords, name)
			}
		}
	}
	return out
}

// hasAttachments reports whether a BODYSTRUCTURE has parts people would call
// attachments: files, not the body or images shown inside it.
func hasAttachments(structure node) bool { return partHasFiles(structure, false, true) }

// The places in the BODYSTRUCTURE of a single part (RFC 3501, section 7.4.2):
//
//	type subtype params id description encoding size [lines] md5 disposition ...
const (
	partSubtype = 1
	partID      = 3
	partSize    = 6
)

func partHasFiles(part node, inRelated, top bool) bool {
	switch {
	case part.at(0).kind == listNode:
		return multipartHasFiles(part, inRelated, top)
	case part.at(0).isNil() || part.at(partSubtype).kind == listNode:
		// Not a part: nested too deep, or a multipart without parts, which
		// Exchange writes as ("MIXED" ("BOUNDARY" "x") NIL NIL).
		return false
	}
	isText := part.at(0).is("text")
	if part.at(0).is("message") && part.at(partSubtype).is("rfc822") {
		return true
	}
	next := partSize + 1
	if _, lines := part.at(next).number(); isText && lines {
		next++
	}
	disposition, params := part.at(next+1), node{}
	if disposition.kind == listNode {
		disposition, params = disposition.at(0), disposition.at(1)
	}
	if isText {
		named := false
		for i := 0; i < len(params.list); i += 2 {
			named = named || params.list[i].is("filename")
		}
		return !top && (disposition.is("attachment") || named)
	}
	id := part.at(partID)
	hasID := !id.isNil() && len(id.text) > 0
	switch {
	case disposition.is("attachment"):
		return true
	case disposition.is("inline") && (hasID || inRelated):
		return false
	}
	return !(inRelated && hasID)
}

func multipartHasFiles(part node, inRelated, top bool) bool {
	parts := part.list
	for i, p := range parts {
		if p.kind != listNode {
			parts = parts[:i]
			break
		}
	}
	subtype := part.at(len(parts))
	switch {
	// OpenPGP (RFC 3156): what is encrypted is unknown until it is opened,
	// and a signature is not a file.
	case subtype.is("encrypted"):
		return false
	case subtype.is("signed"):
		return partHasFiles(parts[0], inRelated, top)
	}
	related := subtype.is("related")
	for i, p := range parts {
		if partHasFiles(p, related || inRelated && i > 0, false) {
			return true
		}
	}
	return false
}

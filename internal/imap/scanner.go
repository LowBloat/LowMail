package imap

import (
	"bytes"
	"slices"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/netx"
)

const (
	// maxDepth is how deep lists may nest. Deeper ones read as empty: a
	// BODYSTRUCTURE nests once per multipart, so no real message gets there.
	maxDepth = 100
	// maxNodes is the most values read from one response, a hundred times
	// what the largest messages have.
	maxNodes = 1 << 20
	// maxUIDs is the most numbers a server may name with ranges.
	maxUIDs = 10_000_000
)

// scanner reads the values in the text of a response.
type scanner struct {
	b     []byte
	i     int
	nodes int
}

// node is a value of a response: every attribute of a FETCH, known or not,
// is an atom, a string, or a list of values, and BODYSTRUCTURE is made of
// them. It keeps slices of the response.
type node struct {
	kind nodeKind
	text []byte
	list []node
}

type nodeKind uint8

const (
	atomNode nodeKind = iota
	// stringNode is a quoted string or a literal.
	stringNode
	listNode
)

func (n node) isNil() bool { return n.kind == atomNode && netx.LowerASCII(string(n.text)) == "nil" }

// is compares the text of an atom or string without regard to case.
func (n node) is(lower string) bool {
	return n.kind != listNode && len(n.text) == len(lower) && netx.LowerASCII(string(n.text)) == lower
}

// number is the value of an atom of digits.
func (n node) number() (uint64, bool) {
	if n.kind != atomNode {
		return 0, false
	}
	v, err := strconv.ParseUint(string(n.text), 10, 64)
	return v, err == nil
}

// at is the value at an index of a list, nil past its end.
func (n node) at(i int) node {
	if i >= len(n.list) {
		return node{text: []byte("NIL")}
	}
	return n.list[i]
}

func (s *scanner) end() bool { return s.i >= len(s.b) }

func (s *scanner) spaces() {
	for s.i < len(s.b) && s.b[s.i] == ' ' {
		s.i++
	}
}

func (s *scanner) take(c byte) bool {
	if s.end() || s.b[s.i] != c {
		return false
	}
	s.i++
	return true
}

// takeFold skips spaces and a word written in any case.
func (s *scanner) takeFold(word string) bool {
	s.spaces()
	if len(s.b)-s.i < len(word) || upperASCII(string(s.b[s.i:s.i+len(word)])) != word {
		return false
	}
	s.i += len(word)
	return true
}

// word skips spaces and reads up to the next one.
func (s *scanner) word() string {
	s.spaces()
	start := s.i
	for s.i < len(s.b) && s.b[s.i] != ' ' {
		s.i++
	}
	return text(s.b[start:s.i])
}

// rest is all that is left, without the spaces before it.
func (s *scanner) rest() string {
	s.spaces()
	rest := s.b[s.i:]
	s.i = len(s.b)
	return text(rest)
}

// numbers reads what SEARCH and SORT found. With CONDSTORE a mod-sequence in
// parentheses may follow.
func (s *scanner) numbers() ([]uint32, error) {
	var out []uint32
	for {
		s.spaces()
		if s.end() || s.b[s.i] == '(' {
			return out, nil
		}
		start := s.i
		for s.i < len(s.b) && s.b[s.i] != ' ' && s.b[s.i] != '(' {
			s.i++
		}
		n, err := strconv.ParseUint(string(s.b[start:s.i]), 10, 32)
		if err != nil {
			return nil, errSyntax
		}
		out = append(out, uint32(n))
	}
}

// extendedSearch reads an ESEARCH response (RFC 4731), which servers of
// IMAP4rev2 send instead of SEARCH:
//
//	(TAG "A0007") UID COUNT 3 ALL 4,9:10
func (s *scanner) extendedSearch() (response, error) {
	s.spaces()
	if !s.end() && s.b[s.i] == '(' {
		if _, err := s.value(0); err != nil {
			return nil, err
		}
	}
	for !s.end() {
		switch upperASCII(s.word()) {
		case "UID", "":
		case "ALL":
			set, ok := parseSet(s.word())
			if !ok {
				return nil, errSyntax
			}
			return searchData(set), nil
		default:
			s.spaces()
			if _, err := s.value(0); err != nil {
				return nil, err
			}
		}
	}
	return searchData(nil), nil
}

// folder reads LIST and LSUB: (attributes) delimiter name, and extended data
// in parentheses that nothing here needs.
func (s *scanner) folder() (response, error) {
	s.spaces()
	attrs, err := s.value(0)
	if err != nil || attrs.kind != listNode {
		return nil, errSyntax
	}
	var d listData
	for _, a := range attrs.list {
		d.attrs = append(d.attrs, upperASCII(text(a.text)))
	}
	s.spaces()
	delimiter, err := s.value(0)
	if err != nil {
		return nil, err
	}
	if !delimiter.isNil() {
		d.delimiter = text(delimiter.text)
	}
	d.path, err = s.mailbox()
	return d, err
}

// mailbox reads a folder's name. One without quotes goes on up to what
// follows it in parentheses, since some servers forget the quotes around
// names with spaces.
func (s *scanner) mailbox() (string, error) {
	s.spaces()
	if s.end() {
		return "", errSyntax
	}
	var name string
	if c := s.b[s.i]; c == '"' || c == '{' {
		v, err := s.value(0)
		if err != nil {
			return "", err
		}
		name = text(v.text)
	} else {
		end := bytes.Index(s.b[s.i:], []byte(" ("))
		if end < 0 {
			end = len(s.b) - s.i
		}
		name = strings.TrimSpace(text(s.b[s.i : s.i+end]))
		s.i += end
	}
	if upperASCII(name) == "INBOX" {
		name = "INBOX"
	}
	return name, nil
}

// counters reads STATUS: name (MESSAGES 231 UNSEEN 4). One that cannot be
// read is a folder without counters.
func (s *scanner) counters() response {
	path, err := s.mailbox()
	if err != nil {
		return otherData{}
	}
	s.spaces()
	items, err := s.value(0)
	if err != nil {
		return otherData{}
	}
	d := folderData{path: path}
	for i := 0; i+1 < len(items.list); i += 2 {
		n, _ := items.list[i+1].number()
		switch name := items.list[i]; {
		case name.is("messages"):
			d.messages = clamp32(n)
		case name.is("unseen"):
			d.unseen = clamp32(n)
		}
	}
	return d
}

// quota reads QUOTA: root (STORAGE 10 512 MESSAGE 5 1000). Without storage
// there is nothing to show.
func (s *scanner) quota() response {
	if _, err := s.mailbox(); err != nil {
		return otherData{}
	}
	s.spaces()
	resources, err := s.value(0)
	if err != nil {
		return otherData{}
	}
	for i := 0; i+2 < len(resources.list); i += 3 {
		if resources.list[i].is("storage") {
			used, ok1 := resources.list[i+1].number()
			limit, ok2 := resources.list[i+2].number()
			if ok1 && ok2 {
				return quotaData{used, limit}
			}
		}
	}
	return otherData{}
}

// value reads an atom, a string or a list, at the nesting depth given.
func (s *scanner) value(depth int) (node, error) {
	if s.nodes++; s.nodes > maxNodes || s.end() {
		return node{}, errSyntax
	}
	switch s.b[s.i] {
	case '(':
		return s.list(depth)
	case '"':
		b, err := s.quoted()
		return node{kind: stringNode, text: b}, err
	case '{':
		b, err := s.literal()
		return node{kind: stringNode, text: b}, err
	case '~':
		if s.i+1 < len(s.b) && s.b[s.i+1] == '{' {
			s.i++
			b, err := s.literal()
			return node{kind: stringNode, text: b}, err
		}
	}
	start := s.i
	for s.i < len(s.b) && !isDelimiter(s.b[s.i]) {
		s.i++
	}
	if s.i == start {
		return node{}, errSyntax
	}
	return node{text: s.b[start:s.i]}, nil
}

// isDelimiter reports the bytes that end an atom. Servers put others in it
// that they should not, such as brackets in flags.
func isDelimiter(c byte) bool {
	return c == ' ' || c == '(' || c == ')' || c == '\r' || c == '\n'
}

func (s *scanner) list(depth int) (node, error) {
	n := node{kind: listNode}
	if depth >= maxDepth {
		return n, s.skipList()
	}
	s.i++
	for {
		s.spaces()
		if s.take(')') {
			return n, nil
		}
		item, err := s.value(depth + 1)
		if err != nil {
			return node{}, err
		}
		n.list = append(n.list, item)
	}
}

// skipList skips a list without looking into it.
func (s *scanner) skipList() error {
	depth := 0
	for !s.end() {
		switch s.b[s.i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				s.i++
				return nil
			}
		case '"':
			if _, err := s.quoted(); err != nil {
				return err
			}
			continue
		case '{':
			if _, err := s.literal(); err != nil {
				return err
			}
			continue
		}
		s.i++
	}
	return errSyntax
}

// quoted reads a quoted string, with any bytes in it. A backslash that
// escapes neither a quote nor a backslash is one the server forgot to
// escape, as in a Windows path.
func (s *scanner) quoted() ([]byte, error) {
	s.i++
	start := s.i
	escapes := false
	for ; s.i < len(s.b); s.i++ {
		switch s.b[s.i] {
		case '"':
			b := s.b[start:s.i]
			s.i++
			if escapes {
				b = unescape(b)
			}
			return b, nil
		case '\\':
			if s.i+1 < len(s.b) && (s.b[s.i+1] == '"' || s.b[s.i+1] == '\\') {
				escapes = true
				s.i++
			}
		}
	}
	return nil, errSyntax
}

func unescape(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' && i+1 < len(b) && (b[i+1] == '"' || b[i+1] == '\\') {
			i++
		}
		out = append(out, b[i])
	}
	return out
}

// literal reads {5}CRLF and the five bytes after it.
func (s *scanner) literal() ([]byte, error) {
	s.i++
	end := bytes.IndexByte(s.b[s.i:min(len(s.b), s.i+24)], '}')
	if end < 0 {
		return nil, errSyntax
	}
	digits, _ := bytes.CutSuffix(s.b[s.i:s.i+end], []byte("+"))
	size, err := strconv.ParseUint(string(digits), 10, 32)
	s.i += end + 1
	if err != nil || !bytes.HasPrefix(s.b[s.i:], []byte("\r\n")) || size > uint64(len(s.b)-s.i-2) {
		return nil, errSyntax
	}
	s.i += 2
	b := s.b[s.i : s.i+int(size)]
	s.i += int(size)
	return slices.Clip(b), nil
}

package imap

import (
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/netx"
)

// What a server sends, as far as the client has a use for it. Responses of
// other kinds are otherData; a line that is no response at all is nil.
type (
	// response is one of the types below, or *fetchData.
	response any

	// statusData is an OK, NO, BAD, BYE or PREAUTH: the end of a command
	// when it has a tag, else something the server says on its own.
	statusData struct {
		tag  string
		word string
		code code
		// text is for people. The codes the client does not know stay in
		// it, since they often say more ("[OVERQUOTA] Not now").
		text string
	}

	// goAhead is the "+" that asks for the rest of a command.
	goAhead struct{ text string }

	// capabilityData lists capabilities in upper case.
	capabilityData []string

	// enabledData is the answer to ENABLE, in upper case.
	enabledData []string

	// searchData is what a SEARCH found (as SEARCH or ESEARCH). The ranges
	// are kept: in a few bytes they can stand for any number of messages.
	searchData []uidRange

	// sortData are the numbers a SORT found, in order.
	sortData []uint32

	// threadData is the text of a THREAD response.
	threadData string

	existsData  uint32
	expungeData uint32

	// vanishedData are the messages removed: with earlier, before the
	// command that asked; otherwise now, instead of EXPUNGE (RFC 7162).
	vanishedData struct {
		earlier bool
		uids    []uidRange
	}

	// listData is a folder, from LIST or LSUB.
	listData struct {
		// attrs are in upper case.
		attrs []string
		// delimiter is empty when the server has no hierarchy.
		delimiter string
		path      string
	}

	// folderData are the counters of a folder, from STATUS.
	folderData struct {
		path             string
		messages, unseen uint32
	}

	// quotaData is the storage of a quota root, in units of 1024 bytes.
	quotaData struct{ used, limit uint64 }

	otherData struct{}
)

// code is the machine readable part of a status response.
type code struct {
	// name is in upper case, empty when there is none.
	name string
	args string
}

// uidRange is inclusive, from the lower to the higher.
type uidRange struct{ from, to uint32 }

func (r uidRange) size() uint64 { return uint64(r.to) - uint64(r.from) + 1 }

// syntaxError is an answer the client needs and cannot read. It names the
// kind of response only: the rest may be somebody's mail.
type syntaxError string

func (e syntaxError) Error() string { return "malformed " + string(e) + " response" }

var errSyntax = errors.New("syntax")

// parseResponse reads one response, without its final CRLF. Servers are
// held to the grammar only where the client depends on it.
func parseResponse(line []byte) (response, error) {
	if len(line) > 0 && line[0] == '+' {
		return goAhead{strings.TrimSpace(text(line[1:]))}, nil
	}
	s := &scanner{b: line}
	tag := s.word()
	first := s.word()
	if word := netx.LowerASCII(first); isStatus(word) {
		return parseStatus(tag, word, s.rest()), nil
	}
	if tag != "*" {
		return nil, nil
	}
	kind := upperASCII(first)
	var r response
	var err error
	if first != "" && first[0] >= '0' && first[0] <= '9' {
		kind = upperASCII(s.word())
		r, err = parseNumbered(first, kind, s)
	} else {
		r, err = parseData(kind, s)
	}
	if err != nil {
		return nil, syntaxError(kind)
	}
	return r, nil
}

// parseNumbered reads the data about one message, or the number of them.
func parseNumbered(number, kind string, s *scanner) (response, error) {
	n, err := strconv.ParseUint(number, 10, 32)
	if err != nil {
		return nil, errSyntax
	}
	switch kind {
	case "EXISTS":
		return existsData(n), nil
	case "EXPUNGE":
		return expungeData(n), nil
	case "FETCH":
		return s.fetch()
	}
	return otherData{}, nil
}

func parseData(kind string, s *scanner) (response, error) {
	switch kind {
	case "CAPABILITY":
		return capabilityData(strings.Fields(upperASCII(s.rest()))), nil
	case "ENABLED":
		return enabledData(strings.Fields(upperASCII(s.rest()))), nil
	case "SEARCH":
		numbers, err := s.numbers()
		var found searchData
		for _, n := range numbers {
			found = append(found, uidRange{n, n})
		}
		return found, err
	case "SORT":
		numbers, err := s.numbers()
		return sortData(numbers), err
	case "ESEARCH":
		return s.extendedSearch()
	case "THREAD":
		return threadData(s.rest()), nil
	case "VANISHED":
		earlier := s.takeFold("(EARLIER)")
		uids := strings.TrimSpace(s.rest())
		if uids == "" {
			return vanishedData{earlier: earlier}, nil
		}
		set, ok := parseSet(uids)
		if !ok {
			return nil, errSyntax
		}
		return vanishedData{earlier, set}, nil
	case "LIST", "LSUB":
		return s.folder()
	case "STATUS":
		return s.counters(), nil
	case "QUOTA":
		return s.quota(), nil
	}
	return otherData{}, nil
}

func parseStatus(tag, word, rest string) *statusData {
	d := &statusData{tag: tag, word: word}
	inner, after, ok := cutCode(rest)
	if ok {
		name, args, _ := strings.Cut(inner, " ")
		d.code = code{upperASCII(name), strings.TrimSpace(args)}
		if d.code.known() {
			rest = after
		}
	}
	d.text = strings.TrimSpace(rest)
	return d
}

// cutCode splits "[CODE args] text". A bracket inside parentheses does not
// end the code: some servers have flags like Seen-[Gmail]/All in
// PERMANENTFLAGS.
func cutCode(s string) (inner, after string, ok bool) {
	if !strings.HasPrefix(s, "[") {
		return "", "", false
	}
	depth := 0
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '(':
			depth++
		case s[i] == ')':
			depth--
		case s[i] == ']' && depth <= 0:
			return s[1:i], s[i+1:], true
		}
	}
	return strings.Cut(s[1:], "]")
}

// known reports whether the client understands the code, or it says no more
// than the text after it does.
func (c code) known() bool {
	switch c.name {
	case "ALERT", "APPENDUID", "BADCHARSET", "CAPABILITY", "COPYUID", "HIGHESTMODSEQ", "PARSE", "PERMANENTFLAGS", "READ-ONLY",
		"READ-WRITE", "TRYCREATE", "UIDNEXT", "UIDNOTSTICKY", "UIDVALIDITY", "UNSEEN":
		return true
	}
	return false
}

// number is the code's argument; 0 when it is not a number.
func (c code) number() uint32 { return clamp32(c.number64()) }

func (c code) number64() uint64 {
	n, err := strconv.ParseUint(c.args, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// words are the arguments of PERMANENTFLAGS, which are in parentheses.
func (c code) words() []string { return strings.Fields(strings.Trim(c.args, "()")) }

// uids reads the last set of APPENDUID (validity set) and COPYUID (validity
// from to), and the validity; at most limit of them.
func (c code) uids(limit int) (validity uint32, uids []uint32) {
	fields := strings.Fields(c.args)
	if len(fields) < 2 {
		return 0, nil
	}
	n, err := strconv.ParseUint(fields[0], 10, 32)
	set, ok := parseSet(fields[len(fields)-1])
	if err != nil || !ok {
		return 0, nil
	}
	uids, ok = expand(set, limit)
	if !ok {
		return 0, nil
	}
	return uint32(n), uids
}

// parseSet reads a set of numbers: 1,3:5,9. The ends of a range may come in
// either order.
func parseSet(s string) ([]uidRange, bool) {
	var set []uidRange
	for part := range strings.SplitSeq(s, ",") {
		from, to, isRange := strings.Cut(part, ":")
		if !isRange {
			to = from
		}
		a, err1 := strconv.ParseUint(from, 10, 32)
		b, err2 := strconv.ParseUint(to, 10, 32)
		if err1 != nil || err2 != nil {
			return nil, false
		}
		set = append(set, uidRange{uint32(min(a, b)), uint32(max(a, b))})
	}
	return set, true
}

// expand lists the numbers of a set; false when there are more than limit.
// A few bytes can stand for four billion of them.
func expand(set []uidRange, limit int) ([]uint32, bool) {
	total := uint64(0)
	for _, r := range set {
		total += r.size()
	}
	if total > uint64(limit) {
		return nil, false
	}
	if total == 0 {
		return nil, true
	}
	out := make([]uint32, 0, total)
	for _, r := range set {
		for n := uint64(r.from); n <= uint64(r.to); n++ {
			out = append(out, uint32(n))
		}
	}
	return out, true
}

// text is what the server wrote, with what is not UTF-8 replaced: it goes to
// the interface as JSON.
func text(b []byte) string { return strings.ToValidUTF8(string(b), "\uFFFD") }

// clamp32 is n, or the largest number there is room for.
func clamp32(n uint64) uint32 { return uint32(min(n, math.MaxUint32)) }

// upperASCII is s with the ASCII letters in upper case and all others as
// they are, how IMAP compares names.
func upperASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		return r
	}, s)
}

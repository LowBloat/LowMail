package imap

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/labels"
	"github.com/LowBloat/LowMail/internal/model"
)

// The operators typed in the search box arrive as a model.Query (AND, OR,
// NOT and terms) and become one IMAP search key: OR is binary and prefix
// (OR a OR b c), several keys in one operand are grouped in parentheses,
// strings are quoted or sent as LITERAL+ literals, and any string that is
// not ASCII asks for CHARSET UTF-8.
//
// has:attachment has no IMAP key. Only messages whose top-level type is not
// text/* can carry files, so attachmentCandidates narrows to those with
// HEADER Content-Type, and their BODYSTRUCTURE tells which really have files
// (the same test as the paperclip of the list). See Conn.queryUIDs.

const (
	// maxQueryDepth is the deepest nesting of AND, OR and NOT accepted from
	// the interface.
	maxQueryDepth = 16
	// maxQueryTerms is the most terms in one query.
	maxQueryTerms = 100
	// maxQueryValue is the longest string in a term, in bytes.
	maxQueryValue = 1000
)

// attachmentCandidates matches messages whose top-level type can carry
// files: every type but text/* (a message without the header is text/plain).
// The positive tests keep types whose parameters mention text/, such as
// multipart/related; type="text/html".
const attachmentCandidates = `OR HEADER Content-Type "multipart/" OR HEADER Content-Type "application/" ` +
	`OR HEADER Content-Type "message/" NOT HEADER Content-Type "text/"`

// matchNothing is a search key no message has.
const matchNothing = "NOT ALL"

// astring writes a string argument: quoted when it is 7-bit, otherwise as a
// literal that need not wait for the server when that has them (LITERAL+),
// or as UTF-8 inside quotes, which most servers accept.
func astring(s string, literals bool) string {
	s = strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(s)
	plain := true
	for i := range len(s) {
		plain = plain && s[i] >= 0x20 && s[i] < 0x7f
	}
	if !plain && literals && len(s) <= maxInlineLiteral {
		return fmt.Sprintf("{%d+}\r\n%s", len(s), s)
	}
	return Quote(s)
}

func parseDate(s string) (time.Time, bool) {
	t, err := time.Parse("2006-1-2", strings.TrimSpace(s))
	return t, err == nil
}

func imapDate(t time.Time) string { return t.Format("2-Jan-2006") }

// dateKey is a key about a date. ValidateQuery checks dates first, so a bad
// one here matches nothing rather than everything.
func dateKey(key, date string) string {
	t, ok := parseDate(date)
	if !ok {
		return matchNothing
	}
	return key + " " + imapDate(t)
}

// attachmentUse is where has:attachment appears in a query.
type attachmentUse struct {
	// topLevel: the whole query requires it (alone or inside the top-level
	// AND, not negated), so a message without files never matches.
	topLevel bool
	// nested: inside OR or NOT, so a message without files may match too.
	nested bool
}

func findAttachmentUse(query *model.Query) attachmentUse {
	var use attachmentUse
	var walk func(q *model.Query, top bool)
	walk = func(q *model.Query, top bool) {
		switch q.Kind {
		case model.QueryHasAttachment:
			use.topLevel = use.topLevel || top
			use.nested = use.nested || !top
		case model.QueryAnd, model.QueryOr:
			for i := range q.Terms {
				walk(&q.Terms[i], top && q.Kind == model.QueryAnd)
			}
		case model.QueryNot:
			if q.Term != nil {
				walk(q.Term, false)
			}
		}
	}
	if query != nil {
		walk(query, true)
	}
	return use
}

// ValidateQuery checks a query from the interface: bounded size and nesting,
// valid dates, no empty or huge strings.
func ValidateQuery(query *model.Query) error {
	count := 0
	var walk func(q *model.Query, depth int) error
	walk = func(q *model.Query, depth int) error {
		count++
		if depth > maxQueryDepth || count > maxQueryTerms {
			return apperr.NewInvalid("The search is too complex. Use fewer terms.")
		}
		switch q.Kind {
		case model.QueryAnd, model.QueryOr:
			for i := range q.Terms {
				if err := walk(&q.Terms[i], depth+1); err != nil {
					return err
				}
			}
		case model.QueryNot:
			if q.Term != nil {
				return walk(q.Term, depth+1)
			}
		case model.QueryText, model.QueryFrom, model.QueryTo, model.QueryCc, model.QuerySubject, model.QueryBody:
			if strings.TrimSpace(q.Value) == "" {
				return apperr.NewInvalid("A search term is empty.")
			}
			if len(q.Value) > maxQueryValue {
				return apperr.NewInvalid("A search term is too long.")
			}
		case model.QueryBefore, model.QueryAfter, model.QueryOn:
			if _, ok := parseDate(q.Date); !ok {
				return apperr.NewInvalid("Invalid date in the search: " + q.Date)
			}
		case model.QueryKeyword:
			if !labels.ValidKeyword(q.Value) {
				return apperr.NewInvalid("Unknown label in the search.")
			}
		}
		return nil
	}
	return walk(query, 0)
}

// attachmentKey is how has:attachment becomes a search key.
type attachmentKey string

const (
	// approximateFiles matches the messages whose top-level type can carry
	// files, a superset of those that have some: their BODYSTRUCTURE tells
	// which do.
	approximateFiles attachmentKey = "(" + attachmentCandidates + ")"
	// noFiles makes the query match as if no message had files.
	noFiles attachmentKey = matchNothing
)

// keyBuilder makes one search key of each node of a query.
type keyBuilder struct {
	scope       model.SearchScope
	literals    bool
	attachments attachmentKey
	// utf8: a string is not ASCII, so the search needs CHARSET UTF-8.
	utf8 bool
}

func (b *keyBuilder) text(s string) string {
	s = strings.TrimSpace(s)
	for i := range len(s) {
		b.utf8 = b.utf8 || s[i] >= 0x80
	}
	return astring(s, b.literals)
}

func (b *keyBuilder) scoped(text string) string {
	s := b.text(text)
	switch b.scope {
	case model.ScopeFrom:
		return "FROM " + s
	case model.ScopeTo:
		return "OR TO " + s + " CC " + s
	case model.ScopeSubject:
		return "SUBJECT " + s
	case model.ScopeBody:
		return "BODY " + s
	case model.ScopeEverything:
		return "TEXT " + s
	}
	return "OR OR OR FROM " + s + " TO " + s + " CC " + s + " SUBJECT " + s
}

func (b *keyBuilder) keys(terms []model.Query) []string {
	out := make([]string, len(terms))
	for i := range terms {
		out[i] = b.key(&terms[i])
	}
	return out
}

func (b *keyBuilder) key(q *model.Query) string {
	switch q.Kind {
	case model.QueryAnd:
		switch keys := b.keys(q.Terms); len(keys) {
		case 0:
			return "ALL"
		case 1:
			return keys[0]
		default:
			return "(" + strings.Join(keys, " ") + ")"
		}
	case model.QueryOr:
		keys := b.keys(q.Terms)
		if len(keys) == 0 {
			return matchNothing
		}
		// OR is binary: OR a OR b c.
		var out strings.Builder
		for _, key := range keys[:len(keys)-1] {
			out.WriteString("OR " + key + " ")
		}
		return out.String() + keys[len(keys)-1]
	case model.QueryNot:
		if q.Term == nil {
			return matchNothing
		}
		return "NOT " + b.key(q.Term)
	case model.QueryText:
		return b.scoped(q.Value)
	case model.QueryFrom:
		return "FROM " + b.text(q.Value)
	case model.QueryTo:
		return "TO " + b.text(q.Value)
	case model.QueryCc:
		return "CC " + b.text(q.Value)
	case model.QuerySubject:
		return "SUBJECT " + b.text(q.Value)
	case model.QueryBody:
		return "BODY " + b.text(q.Value)
	case model.QueryHasAttachment:
		return string(b.attachments)
	case model.QueryUnread:
		return "UNSEEN"
	case model.QueryRead:
		return "SEEN"
	case model.QueryFlagged:
		return "FLAGGED"
	case model.QueryUnflagged:
		return "UNFLAGGED"
	case model.QueryAnswered:
		return "ANSWERED"
	case model.QueryUnanswered:
		return "UNANSWERED"
	case model.QueryBefore:
		return dateKey("BEFORE", q.Date)
	case model.QueryAfter:
		return dateKey("SINCE", q.Date)
	case model.QueryOn:
		return dateKey("ON", q.Date)
	case model.QueryLarger:
		return fmt.Sprintf("LARGER %d", min(q.Bytes, math.MaxUint32))
	case model.QuerySmaller:
		return fmt.Sprintf("SMALLER %d", min(q.Bytes, math.MaxUint32))
	case model.QueryKeyword:
		// Sent as it is, so only if it is an atom.
		if labels.ValidKeyword(q.Value) {
			return "KEYWORD " + q.Value
		}
	}
	return matchNothing
}

// buildCriteria writes the search keys of a filter and tells whether they
// need CHARSET UTF-8.
func buildCriteria(filter *model.Filter, literals bool, attachments attachmentKey) (criteria string, utf8 bool) {
	b := keyBuilder{scope: filter.Scope, literals: literals, attachments: attachments}
	keys := []string{"UNDELETED"}
	if strings.TrimSpace(filter.Text) != "" {
		keys = append(keys, b.scoped(filter.Text))
	}
	if filter.Unread {
		keys = append(keys, "UNSEEN")
	}
	if filter.Flagged {
		keys = append(keys, "FLAGGED")
	}
	if filter.Answered {
		keys = append(keys, "ANSWERED")
	}
	if filter.Unanswered {
		keys = append(keys, "UNANSWERED")
	}
	if filter.Since != nil {
		if t, ok := parseDate(*filter.Since); ok {
			keys = append(keys, "SINCE "+imapDate(t))
		}
	}
	if filter.Before != nil {
		if t, ok := parseDate(*filter.Before); ok {
			// BEFORE is exclusive; the filter's end date is inclusive.
			keys = append(keys, "BEFORE "+imapDate(t.AddDate(0, 0, 1)))
		}
	}
	if filter.Larger != nil {
		keys = append(keys, fmt.Sprintf("LARGER %d", *filter.Larger))
	}
	if q := filter.Query; q != nil {
		// The top-level AND is spread, so simple queries stay flat.
		if q.Kind == model.QueryAnd {
			keys = append(keys, b.keys(q.Terms)...)
		} else {
			keys = append(keys, b.key(q))
		}
	}
	return strings.Join(keys, " "), b.utf8
}

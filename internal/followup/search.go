package followup

import (
	"slices"
	"strings"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/threads"
)

// SubjectMatches is how many messages with the conversation's subject are
// looked at per folder.
const SubjectMatches = 200

// Search is how to find the replies to the message of a "no reply" reminder:
// ask the server for the messages that name ID in In-Reply-To or References,
// and for the newest with Subject since Since; Answers tells which of them
// are replies.
type Search struct {
	// ID is the Message-ID, without angle brackets. It can go inside a quoted
	// IMAP string as it is.
	ID string
	// Subject the conversation shares, in lower case; "" when there is none
	// to look for.
	Subject string
	// Since is the first day to look at, as YYYY-MM-DD.
	Since string

	sentAt int64
	own    []string
	people []string
}

// NewSearch is the search for a reminder; own are the account's addresses
// and its identities'. False when nothing can be found, for want of a usable
// Message-ID.
func NewSearch(r *store.FollowUpRecord, own []string) (*Search, bool) {
	id := BareID(model.Str(r.MessageID))
	if !quotable(id) {
		return nil, false
	}
	s := &Search{
		ID: id, Subject: threads.BaseSubject(r.Subject), sentAt: r.SentAt,
		// A day earlier: SINCE has no time and the server's day may differ.
		Since: time.UnixMilli(r.SentAt).UTC().AddDate(0, 0, -1).Format(time.DateOnly),
	}
	for _, address := range own {
		s.own = append(s.own, lower(address))
	}
	for _, p := range r.People {
		s.people = append(s.people, lower(p.Email))
	}
	return s, true
}

// Answers reports whether m answers the reminder's message: it names it, or
// it is a later message of the conversation from one of its recipients (a
// reply without links).
func (s *Search) Answers(m *model.MessageSummary) bool {
	if len(m.From) == 0 {
		return false
	}
	from := lower(m.From[0].Email)
	if from == "" || slices.Contains(s.own, from) || BareID(model.Str(m.MessageID)) == s.ID {
		return false
	}
	names := func(id string) bool { return BareID(id) == s.ID }
	if names(model.Str(m.InReplyTo)) || slices.ContainsFunc(m.References, names) {
		return true
	}
	unlinked := m.InReplyTo == nil && len(m.References) == 0
	return m.Date > s.sentAt && slices.Contains(s.people, from) &&
		s.Subject != "" && threads.BaseSubject(m.Subject) == s.Subject &&
		(unlinked || threads.IsReply(m.Subject))
}

// BareID is a Message-ID without its angle brackets and spaces.
func BareID(id string) string {
	id = strings.TrimLeft(strings.TrimSpace(id), "<")
	return strings.TrimSpace(strings.TrimRight(id, ">"))
}

// quotable reports a Message-ID that can go inside a quoted IMAP string as
// it is.
func quotable(id string) bool {
	return id != "" && len(id) <= 900 &&
		!strings.ContainsFunc(id, func(c rune) bool { return c <= ' ' || c >= 0x7f || c == '"' || c == '\\' })
}

func lower(s string) string { return cases.Lower(language.Und).String(s) }

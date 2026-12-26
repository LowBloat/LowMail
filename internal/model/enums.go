package model

import (
	"fmt"
	"slices"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// Enums with a default are small integers whose zero value is the default,
// written in JSON as their name. Enums without one are strings.

func enumText(names []string, v uint8) ([]byte, error) {
	if int(v) >= len(names) {
		return nil, fmt.Errorf("invalid enum value %d", v)
	}
	return []byte(names[v]), nil
}

func parseEnum(names []string, text []byte) (uint8, error) {
	if i := slices.Index(names, string(text)); i >= 0 {
		return uint8(i), nil
	}
	return 0, unknown(string(text))
}

func unknown(value string) error {
	return apperr.NewInvalid("Invalid data.").WithDetail(fmt.Sprintf("unknown value %q", value))
}

func parseName[T ~string](text []byte, known ...T) (T, error) {
	if v := T(text); slices.Contains(known, v) {
		return v, nil
	}
	return "", unknown(string(text))
}

// Security is how a connection is encrypted.
type Security uint8

const (
	// SecurityTLS: TLS from the first byte (IMAPS 993, SMTPS 465).
	SecurityTLS Security = iota
	// SecurityStartTLS: a plain connection upgraded with STARTTLS (IMAP 143,
	// submission 587, Sieve 4190).
	SecurityStartTLS
	// SecurityNone: no encryption. Only for local test servers.
	SecurityNone
)

var securityNames = []string{"tls", "startTls", "none"}

func (s Security) String() string                { b, _ := s.MarshalText(); return string(b) }
func (s Security) MarshalText() ([]byte, error)  { return enumText(securityNames, uint8(s)) }
func (s *Security) UnmarshalText(b []byte) error { return setEnum(s, securityNames, b) }

// Priority of a message.
type Priority uint8

const (
	PriorityNormal Priority = iota
	PriorityHigh
	PriorityLow
)

var priorityNames = []string{"normal", "high", "low"}

func (p Priority) String() string                { b, _ := p.MarshalText(); return string(b) }
func (p Priority) MarshalText() ([]byte, error)  { return enumText(priorityNames, uint8(p)) }
func (p *Priority) UnmarshalText(b []byte) error { return setEnum(p, priorityNames, b) }

// SortField is the column a message list is sorted by.
type SortField uint8

const (
	SortDate SortField = iota
	SortArrival
	SortFrom
	SortTo
	SortSubject
	SortSize
)

var sortFieldNames = []string{"date", "arrival", "from", "to", "subject", "size"}

func (f SortField) String() string                { b, _ := f.MarshalText(); return string(b) }
func (f SortField) MarshalText() ([]byte, error)  { return enumText(sortFieldNames, uint8(f)) }
func (f *SortField) UnmarshalText(b []byte) error { return setEnum(f, sortFieldNames, b) }

// SearchScope is where the words of a search are looked for.
type SearchScope uint8

const (
	// ScopeHeaders: sender, recipients and subject.
	ScopeHeaders SearchScope = iota
	ScopeFrom
	ScopeTo
	ScopeSubject
	ScopeBody
	// ScopeEverything: headers and body.
	ScopeEverything
)

var searchScopeNames = []string{"headers", "from", "to", "subject", "body", "everything"}

func (s SearchScope) String() string                { b, _ := s.MarshalText(); return string(b) }
func (s SearchScope) MarshalText() ([]byte, error)  { return enumText(searchScopeNames, uint8(s)) }
func (s *SearchScope) UnmarshalText(b []byte) error { return setEnum(s, searchScopeNames, b) }

// ComposeMode is what a message being written starts from.
type ComposeMode uint8

const (
	ComposeNew ComposeMode = iota
	ComposeReply
	ComposeReplyAll
	ComposeForward
	ComposeForwardAttachment
	// ComposeEditAsNew reopens a sent or received message as a new one.
	ComposeEditAsNew
	// ComposeDraft continues a draft saved on the server.
	ComposeDraft
)

var composeModeNames = []string{"new", "reply", "replyAll", "forward", "forwardAttachment", "editAsNew", "draft"}

func (m ComposeMode) String() string                { b, _ := m.MarshalText(); return string(b) }
func (m ComposeMode) MarshalText() ([]byte, error)  { return enumText(composeModeNames, uint8(m)) }
func (m *ComposeMode) UnmarshalText(b []byte) error { return setEnum(m, composeModeNames, b) }

func setEnum[T ~uint8](to *T, names []string, text []byte) error {
	v, err := parseEnum(names, text)
	if err != nil {
		return err
	}
	*to = T(v)
	return nil
}

// FolderRole is the special use of a folder; "" (null in JSON) is none.
type FolderRole string

const (
	RoleNone    FolderRole = ""
	RoleInbox   FolderRole = "inbox"
	RoleSent    FolderRole = "sent"
	RoleDrafts  FolderRole = "drafts"
	RoleTrash   FolderRole = "trash"
	RoleJunk    FolderRole = "junk"
	RoleArchive FolderRole = "archive"
	// RoleSnoozed is where snoozed messages wait.
	RoleSnoozed FolderRole = "snoozed"
)

func (r FolderRole) MarshalJSON() ([]byte, error) {
	if r == RoleNone {
		return []byte("null"), nil
	}
	return []byte(`"` + string(r) + `"`), nil
}

func (r *FolderRole) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*r = RoleNone
		return nil
	}
	if len(b) < 2 || b[0] != '"' {
		return unknown(string(b))
	}
	v, err := parseName(b[1:len(b)-1], RoleInbox, RoleSent, RoleDrafts, RoleTrash, RoleJunk, RoleArchive, RoleSnoozed)
	if err != nil {
		return err
	}
	*r = v
	return nil
}

// OutboxStatus of a message waiting to be sent.
type OutboxStatus string

const (
	// OutboxWaiting: held until its time; it can still be taken back.
	OutboxWaiting OutboxStatus = "waiting"
	// OutboxSending: on its way to the SMTP server.
	OutboxSending OutboxStatus = "sending"
	// OutboxFailed: sending failed; the message waits to be reopened.
	OutboxFailed OutboxStatus = "failed"
)

// UnsubscribeMethod is how the engine unsubscribes from a mailing list.
type UnsubscribeMethod string

const (
	// UnsubscribeOneClick (RFC 8058): the engine sends an HTTPS POST;
	// nothing is opened.
	UnsubscribeOneClick UnsubscribeMethod = "oneClick"
	// UnsubscribeMail: the engine sends an e-mail to the list's address.
	UnsubscribeMail UnsubscribeMethod = "mail"
	// UnsubscribeBrowser: the sender's page, opened in the browser.
	UnsubscribeBrowser UnsubscribeMethod = "browser"
)

func (m *UnsubscribeMethod) UnmarshalText(b []byte) (err error) {
	*m, err = parseName(b, UnsubscribeOneClick, UnsubscribeMail, UnsubscribeBrowser)
	return err
}

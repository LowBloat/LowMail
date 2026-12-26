// Package mailstore is the state that the mail protocols of the test server
// share: accounts with their mailboxes and Sieve scripts, the mail that went
// out and the OAuth tokens. All of it is in memory.
package mailstore

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// Delimiter separates the levels in the name of a mailbox.
const Delimiter = "/"

// SystemFlags are the flags with a meaning in IMAP that messages keep;
// \Recent belongs to a session.
var SystemFlags = [...]string{`\Answered`, `\Flagged`, `\Deleted`, `\Seen`, `\Draft`}

// SpecialUse is the attribute that says what a mailbox is for (RFC 6154), ""
// for most.
type SpecialUse string

const (
	Sent    SpecialUse = `\Sent`
	Drafts  SpecialUse = `\Drafts`
	Trash   SpecialUse = `\Trash`
	Junk    SpecialUse = `\Junk`
	Archive SpecialUse = `\Archive`
)

// Message is a message in a mailbox. A copy of it stays as it is when another
// connection changes the message.
type Message struct {
	UID uint32
	// Flags are never changed in place, because copies of the message and
	// other messages share them: put a new list here, as AddFlag and
	// RemoveFlag make it.
	Flags        []string
	InternalDate time.Time
	Data         *MessageData
	// Recent is true until a session selects the mailbox.
	Recent bool
	// ModSeq is the mod-sequence of the last change (RFC 7162): the message
	// gets one when it arrives and whenever its flags change.
	ModSeq uint64
}

// HasFlag says whether the message has the flag, in any letter case.
func (m Message) HasFlag(flag string) bool { return HasFlag(m.Flags, flag) }

// Size is the length of the message in bytes.
func (m Message) Size() int { return len(m.Data.Raw) }

// HasFlag says whether the flag is in the list, in any letter case.
func HasFlag(flags []string, flag string) bool {
	return slices.ContainsFunc(flags, func(f string) bool { return wire.EqualFold(f, flag) })
}

// AddFlag is the list with the flag, and whether it was missing. The list
// given stays as it is.
func AddFlag(flags []string, flag string) ([]string, bool) {
	if HasFlag(flags, flag) {
		return flags, false
	}
	return append(slices.Clip(flags), flag), true
}

// RemoveFlag is the list without the flag, and whether it was there. The list
// given stays as it is.
func RemoveFlag(flags []string, flag string) ([]string, bool) {
	if !HasFlag(flags, flag) {
		return flags, false
	}
	return slices.DeleteFunc(slices.Clone(flags), func(f string) bool { return wire.EqualFold(f, flag) }), true
}

// CanonicalFlag writes system flags the usual way (\seen is \Seen) and leaves
// keywords alone.
func CanonicalFlag(flag string) string {
	for _, f := range SystemFlags {
		if wire.EqualFold(f, flag) {
			return f
		}
	}
	if wire.EqualFold(flag, `\Recent`) {
		return `\Recent`
	}
	return flag
}

// NormalizeMailbox is the name a mailbox is stored under: INBOX counts in any
// letter case, and delimiters at the end do not count.
func NormalizeMailbox(name string) string {
	name = strings.TrimRight(name, Delimiter)
	head, _, _ := strings.Cut(name, Delimiter)
	if wire.EqualFold(head, "INBOX") {
		return "INBOX" + name[len(head):]
	}
	return name
}

// Expunged is a message that is gone, with the mod-sequence of its removal.
type Expunged struct {
	UID    uint32
	ModSeq uint64
}

// Mailbox is a mailbox with its messages in the order of their UIDs.
type Mailbox struct {
	Name        string
	UIDValidity uint32
	UIDNext     uint32
	Subscribed  bool
	SpecialUse  SpecialUse
	// Messages is only for whoever holds the lock of the store: clone it, or
	// copy the messages, to have them for longer.
	Messages []Message
	// HighestModSeq is the last mod-sequence given out here (RFC 7162).
	HighestModSeq uint64
	// Expunged are the messages removed so far, for VANISHED (EARLIER).
	Expunged []Expunged
}

// NextModSeq gives out a mod-sequence: every change gets a higher one.
func (m *Mailbox) NextModSeq() uint64 {
	m.HighestModSeq++
	return m.HighestModSeq
}

// Touch records that the flags of the message at index have changed.
func (m *Mailbox) Touch(index int) { m.Messages[index].ModSeq = m.NextModSeq() }

// RemoveWhere removes the messages that remove picks and remembers their
// UIDs. It says whether there were any.
func (m *Mailbox) RemoveWhere(remove func(Message) bool) bool {
	var kept []Message
	var gone []uint32
	for _, msg := range m.Messages {
		if remove(msg) {
			gone = append(gone, msg.UID)
		} else {
			kept = append(kept, msg)
		}
	}
	if len(gone) == 0 {
		return false
	}
	m.Messages = kept
	modSeq := m.NextModSeq()
	for _, uid := range gone {
		m.Expunged = append(m.Expunged, Expunged{uid, modSeq})
	}
	return true
}

// Renumber gives the mailbox a new UIDVALIDITY and counts its messages from 1
// again, as a server does that has built its index anew.
func (m *Mailbox) Renumber(uidValidity uint32) {
	m.UIDValidity = uidValidity
	m.Expunged = nil
	m.UIDNext = 1
	for i := range m.Messages {
		m.Messages[i].UID = m.UIDNext
		m.UIDNext++
	}
}

// Position is the index of the message with this UID.
func (m *Mailbox) Position(uid uint32) (int, bool) {
	return slices.BinarySearchFunc(m.Messages, uid, func(msg Message, uid uint32) int { return cmp.Compare(msg.UID, uid) })
}

// Find is a copy of the message with this UID.
func (m *Mailbox) Find(uid uint32) (Message, bool) {
	i, ok := m.Position(uid)
	if !ok {
		return Message{}, false
	}
	return m.Messages[i], true
}

// Append adds a message, which is recent, and returns its UID.
func (m *Mailbox) Append(data *MessageData, flags []string, internalDate time.Time) uint32 {
	var clean []string
	for _, flag := range flags {
		if !wire.EqualFold(flag, `\Recent`) {
			clean, _ = AddFlag(clean, CanonicalFlag(flag))
		}
	}
	uid := m.UIDNext
	m.UIDNext++
	m.Messages = append(m.Messages, Message{
		UID: uid, Flags: clean, InternalDate: internalDate, Data: data, Recent: true, ModSeq: m.NextModSeq(),
	})
	return uid
}

// Unseen is how many messages do not have \Seen.
func (m *Mailbox) Unseen() int {
	return m.count(func(msg Message) bool { return !msg.HasFlag(`\Seen`) })
}

// Recent is how many messages no session has seen arrive.
func (m *Mailbox) Recent() int { return m.count(func(msg Message) bool { return msg.Recent }) }

func (m *Mailbox) count(wanted func(Message) bool) int {
	n := 0
	for _, msg := range m.Messages {
		if wanted(msg) {
			n++
		}
	}
	return n
}

// Size is how many bytes the messages have together.
func (m *Mailbox) Size() int {
	n := 0
	for _, msg := range m.Messages {
		n += msg.Size()
	}
	return n
}

// SieveScript is a script that the user keeps on the server. At most one of
// them is active.
type SieveScript struct {
	Name, Content string
	Active        bool
}

// User is an account to make: its address, which is also the login, and its
// password.
type User struct{ Email, Password string }

// Account is what one user has.
type Account struct {
	Password string
	// Mailboxes are by name, as NormalizeMailbox writes it.
	Mailboxes map[string]*Mailbox
	Scripts   []SieveScript
}

// HasChildren says whether there is a mailbox below the name.
func (a *Account) HasChildren(name string) bool {
	for other := range a.Mailboxes {
		if strings.HasPrefix(other, name+Delimiter) {
			return true
		}
	}
	return false
}

// OutboundMail is a message accepted over SMTP for people who have no account
// here.
type OutboundMail struct {
	// From is the sender of the envelope (MAIL FROM), possibly "".
	From string
	// Rcpt are the recipients of the envelope (RCPT TO) without an account.
	Rcpt []string
	// Raw is the message as it came in DATA, dot-unstuffed.
	Raw []byte
}

// Why a mailbox cannot be made.
var (
	ErrExists  = errors.New("mailbox exists")
	ErrMissing = errors.New("no such account")
	ErrInvalid = errors.New("invalid mailbox name")
)

// State is what the lock of a Store protects. Nothing in it can be used after
// Unlock, except for copies of Message, MessageData and Bearer.
type State struct {
	accounts map[string]*Account
	// Outbound has the oldest message first.
	Outbound []OutboundMail
	// KeywordsLocked refuses keywords that a mailbox does not have yet:
	// PERMANENTFLAGS is without \*.
	KeywordsLocked bool
	// Condstore offers CONDSTORE and QRESYNC (RFC 7162).
	Condstore bool
	// Bearers are the OAuth access tokens that XOAUTH2 and OAUTHBEARER
	// accept.
	Bearers      map[string]Bearer
	lastValidity uint32
}

// Account is the account of a user, nil when there is none. The letter case
// of the address does not count.
func (s *State) Account(user string) *Account { return s.accounts[wire.Lower(user)] }

// Mailbox finds a mailbox by the name NormalizeMailbox makes; nil when there
// is none.
func (s *State) Mailbox(user, name string) *Mailbox {
	if a := s.Account(user); a != nil {
		return a.Mailboxes[name]
	}
	return nil
}

// NewUIDValidity gives out a UIDVALIDITY that no mailbox had before.
func (s *State) NewUIDValidity() uint32 {
	s.lastValidity++
	return s.lastValidity
}

// CreateMailbox makes a mailbox, and those above it that are missing. The
// name is one NormalizeMailbox has made. The error is ErrExists, ErrInvalid or
// ErrMissing.
func (s *State) CreateMailbox(user, name string, specialUse SpecialUse) error {
	levels := strings.Split(name, Delimiter)
	if slices.Contains(levels, "") {
		return ErrInvalid
	}
	account := s.Account(user)
	if account == nil {
		return ErrMissing
	}
	if account.Mailboxes[name] != nil {
		return ErrExists
	}
	for i := range levels {
		path := strings.Join(levels[:i+1], Delimiter)
		if account.Mailboxes[path] != nil {
			continue
		}
		mailbox := &Mailbox{Name: path, UIDValidity: s.NewUIDValidity(), UIDNext: 1, Subscribed: true, HighestModSeq: 1}
		if path == name {
			mailbox.SpecialUse = specialUse
		}
		account.Mailboxes[path] = mailbox
	}
	return nil
}

// Usage is how many bytes the mail of a user has.
func (s *State) Usage(user string) int {
	n := 0
	if a := s.Account(user); a != nil {
		for _, m := range a.Mailboxes {
			n += m.Size()
		}
	}
	return n
}

// Store has the state behind a lock, and tells the IMAP sessions when it has
// changed. Its other methods take the lock themselves: do not call them
// between Lock and Unlock.
type Store struct {
	mu    sync.Mutex
	state State

	changeMu sync.Mutex
	changed  chan struct{}
}

// New makes the accounts, each with the usual mailboxes.
func New(users []User) *Store {
	s := &Store{
		state: State{
			accounts:     map[string]*Account{},
			Condstore:    true,
			Bearers:      map[string]Bearer{},
			lastValidity: uint32(time.Now().Unix()) & 0x3fffffff,
		},
		changed: make(chan struct{}),
	}
	for _, user := range users {
		s.state.accounts[wire.Lower(user.Email)] = &Account{Password: user.Password, Mailboxes: map[string]*Mailbox{}}
		for _, m := range []struct {
			name string
			use  SpecialUse
		}{{"INBOX", ""}, {"Sent", Sent}, {"Drafts", Drafts}, {"Trash", Trash}, {"Junk", Junk}, {"Archive", Archive}} {
			if err := s.state.CreateMailbox(user.Email, m.name, m.use); err != nil {
				panic(err)
			}
		}
	}
	return s
}

// Lock gives the state to the caller alone, until Unlock. Do not write to a
// connection in between: a client that does not read would stop everyone.
func (s *Store) Lock() *State {
	s.mu.Lock()
	return &s.state
}

// Unlock ends the use of the state.
func (s *Store) Unlock() { s.mu.Unlock() }

// Notify wakes every session that waits for changes. It may be called with or
// without the lock.
func (s *Store) Notify() {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	close(s.changed)
	s.changed = make(chan struct{})
}

// Changed is closed by the next Notify. A session takes the channel before it
// looks at the mailbox, so that no change falls between the two; after a
// change it takes a new one.
func (s *Store) Changed() <-chan struct{} {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	return s.changed
}

// Authenticate checks a password and returns the login in lower case, as the
// rest of the store takes it.
func (s *Store) Authenticate(user, password string) (login string, ok bool) {
	state := s.Lock()
	defer s.Unlock()
	account := state.Account(user)
	if account == nil || account.Password != password {
		return "", false
	}
	return wire.Lower(user), true
}

// AuthenticateBearer checks an OAuth access token that a client presents for
// a user (XOAUTH2, OAUTHBEARER). The refusal is "" when the token is good.
func (s *Store) AuthenticateBearer(user, token string) (login string, refusal BearerRefusal) {
	state := s.Lock()
	defer s.Unlock()
	bearer, ok := state.Bearers[token]
	if !ok || !wire.EqualFold(bearer.User, user) || !time.Now().Before(bearer.Expires) || state.Account(user) == nil {
		return "", InvalidToken
	}
	if !bearer.Mail {
		return "", InsufficientScope
	}
	return wire.Lower(user), ""
}

// Bearer is what an access token gives access to.
type Bearer struct {
	User    string
	Expires time.Time
	// Mail is set when the mail scope was granted.
	Mail bool
}

// BearerRefusal is why a token was refused, "" when it was not.
type BearerRefusal string

const (
	// InvalidToken is a token that is unknown, expired, revoked or of
	// another user (HTTP 401).
	InvalidToken BearerRefusal = "invalid_token"
	// InsufficientScope is a token without the mail scope (HTTP 403).
	InsufficientScope BearerRefusal = "insufficient_scope"
)

// Challenge is the error as JSON, which the server sends to the client before
// it refuses the authentication (RFC 7628 section 3.2.2).
func (r BearerRefusal) Challenge() string {
	return `{"status":"` + string(r) + `","schemes":"bearer","scope":"mail"}`
}

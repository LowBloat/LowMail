// Package model holds the types shared by the engine, the web server, the
// desktop app and the interface (camelCase JSON; see src/lib/types.ts).
//
// JSON goes through encoding/json/v2, whose nil slices are [] and whose nil
// pointers are null: an optional field is a pointer, and one the interface
// expects to be absent when empty also says omitzero or omitempty.
package model

import (
	"encoding/json/v2"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// Ptr is a pointer to a copy of v, for optional fields.
func Ptr[T any](v T) *T { return &v }

// Text is a pointer to s, or nil when s is empty.
func Text(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Str is the string an optional field holds, "" when absent.
func Str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Endpoint is a mail server's address.
type Endpoint struct {
	Host     string   `json:"host"`
	Port     uint16   `json:"port"`
	Security Security `json:"security"`
	// AcceptInvalidCerts takes self-signed or otherwise invalid certificates.
	AcceptInvalidCerts bool `json:"acceptInvalidCerts"`
}

// AccountConfig is how to reach and sign in to one mailbox.
type AccountConfig struct {
	ID string `json:"id"`
	// Label is shown in the account list ("Work", "Personal").
	Label string `json:"label"`
	// Name is the display name of the default identity.
	Name  string `json:"name"`
	Email string `json:"email"`
	// Username is the sign-in name; usually the e-mail address.
	Username string   `json:"username"`
	IMAP     Endpoint `json:"imap"`
	SMTP     Endpoint `json:"smtp"`
	// Sieve (filters and vacation); nil turns those features off.
	Sieve *Endpoint `json:"sieve"`
	// SMTPAuth: the SMTP server signs in with the same credentials (almost
	// always, and when the field is missing).
	SMTPAuth bool `json:"smtpAuth"`
}

func (a *AccountConfig) UnmarshalJSON(b []byte) error {
	type plain AccountConfig
	v := plain{SMTPAuth: true}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*a = AccountConfig(v)
	return nil
}

// Folder is a mailbox on the server.
type Folder struct {
	// Path is the name on the server (modified UTF-7); the folder's identity.
	Path string `json:"path"`
	// Name is the last segment, decoded.
	Name string `json:"name"`
	// DisplayPath is the full path, decoded, segments joined by Delimiter.
	DisplayPath string `json:"displayPath"`
	// Parent is the path of the parent folder, if any.
	Parent          *string    `json:"parent"`
	Delimiter       *string    `json:"delimiter"`
	Depth           int        `json:"depth"`
	Role            FolderRole `json:"role"`
	Subscribed      bool       `json:"subscribed"`
	Selectable      bool       `json:"selectable"`
	CanHaveChildren bool       `json:"canHaveChildren"`
	Total           uint32     `json:"total"`
	Unread          uint32     `json:"unread"`
}

// Address is a mailbox: a name and an e-mail address.
type Address struct {
	Name  *string `json:"name,omitzero"`
	Email string  `json:"email"`
}

// NewAddress makes an address; a blank name counts as none.
func NewAddress(name, email string) Address {
	if strings.TrimSpace(name) == "" {
		return Address{Email: email}
	}
	return Address{Name: &name, Email: email}
}

// Flags of a message.
type Flags struct {
	Seen      bool `json:"seen"`
	Flagged   bool `json:"flagged"`
	Answered  bool `json:"answered"`
	Forwarded bool `json:"forwarded"`
	Draft     bool `json:"draft"`
	Deleted   bool `json:"deleted"`
	Junk      bool `json:"junk"`
	// Keywords are the other ones (labels), as stored on the server.
	Keywords []string `json:"keywords,omitempty"`
}

// MessageSummary is one row of the message list.
type MessageSummary struct {
	UID       uint32    `json:"uid"`
	Folder    string    `json:"folder"`
	MessageID *string   `json:"messageId"`
	Subject   string    `json:"subject"`
	From      []Address `json:"from"`
	To        []Address `json:"to"`
	Cc        []Address `json:"cc"`
	// Date in milliseconds since the epoch (sent date, else arrival).
	Date            int64    `json:"date"`
	Size            uint32   `json:"size"`
	Flags           Flags    `json:"flags"`
	HasAttachments  bool     `json:"hasAttachments"`
	Priority        Priority `json:"priority"`
	InReplyTo       *string  `json:"inReplyTo"`
	References      []string `json:"references,omitempty"`
	ListUnsubscribe bool     `json:"listUnsubscribe"`
	// Snooze: snoozed until a time, or back from snooze. Filled from the
	// store on the way out; what a stored summary says here is ignored.
	Snooze *SnoozeMark `json:"snooze,omitzero"`
}

// SnoozeMark is on a message LowMail snoozed: waiting in the Snoozed folder
// until Until, or Back in its folder since then.
type SnoozeMark struct {
	// Until is the wake time, in milliseconds since the epoch.
	Until int64 `json:"until"`
	Back  bool  `json:"back"`
}

// Sort is the order of a message list. Its zero value is not the default:
// DefaultSort (newest first) is.
type Sort struct {
	Field      SortField `json:"field"`
	Descending bool      `json:"descending"`
}

// DefaultSort is newest first.
func DefaultSort() Sort { return Sort{Field: SortDate, Descending: true} }

func (s *Sort) UnmarshalJSON(b []byte) error {
	type plain Sort
	v := plain(DefaultSort())
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = Sort(v)
	return nil
}

// Filter is what the message list shows. Empty means every message.
type Filter struct {
	Text       string      `json:"text"`
	Scope      SearchScope `json:"scope"`
	Unread     bool        `json:"unread"`
	Flagged    bool        `json:"flagged"`
	Answered   bool        `json:"answered"`
	Unanswered bool        `json:"unanswered"`
	// Since and Before are dates as YYYY-MM-DD, inclusive.
	Since  *string `json:"since"`
	Before *string `json:"before"`
	// Larger is a size in bytes.
	Larger *uint32 `json:"larger"`
	// Query holds the operators typed in the search box (from:ana -is:read),
	// parsed by the interface; ANDed with the fields above.
	Query *Query `json:"query"`
}

// IsEmpty reports a filter that lets every message through.
func (f *Filter) IsEmpty() bool {
	return strings.TrimSpace(f.Text) == "" && !f.Unread && !f.Flagged && !f.Answered && !f.Unanswered &&
		f.Since == nil && f.Before == nil && f.Larger == nil && f.Query == nil
}

// QueryKind is the operator or the test of a Query.
type QueryKind string

const (
	QueryAnd QueryKind = "and"
	QueryOr  QueryKind = "or"
	QueryNot QueryKind = "not"
	// QueryText: words without an operator, matched in the filter's scope.
	QueryText    QueryKind = "text"
	QueryFrom    QueryKind = "from"
	QueryTo      QueryKind = "to"
	QueryCc      QueryKind = "cc"
	QuerySubject QueryKind = "subject"
	QueryBody    QueryKind = "body"
	// QueryHasAttachment: has files attached (the paperclip of the list).
	QueryHasAttachment QueryKind = "hasAttachment"
	QueryUnread        QueryKind = "unread"
	QueryRead          QueryKind = "read"
	QueryFlagged       QueryKind = "flagged"
	QueryUnflagged     QueryKind = "unflagged"
	QueryAnswered      QueryKind = "answered"
	QueryUnanswered    QueryKind = "unanswered"
	// QueryBefore, QueryAfter and QueryOn compare a date as YYYY-MM-DD;
	// before is exclusive, after inclusive.
	QueryBefore QueryKind = "before"
	QueryAfter  QueryKind = "after"
	QueryOn     QueryKind = "on"
	// QueryLarger and QuerySmaller compare the size in bytes.
	QueryLarger  QueryKind = "larger"
	QuerySmaller QueryKind = "smaller"
	// QueryKeyword: has the IMAP keyword Value (a label, label:<name>).
	QueryKeyword QueryKind = "keyword"
)

// Query is a search expression: any combination of terms with AND, OR and
// NOT, built by src/lib/search-query.ts from the text of the search box.
// Kind says which of the other fields it uses.
type Query struct {
	Kind QueryKind
	// Terms of QueryAnd and QueryOr.
	Terms []Query
	// Term of QueryNot.
	Term *Query
	// Value of the text tests and QueryKeyword.
	Value string
	// Date of QueryBefore, QueryAfter and QueryOn.
	Date string
	// Bytes of QueryLarger and QuerySmaller.
	Bytes uint64
}

type queryJSON struct {
	Kind  QueryKind `json:"kind"`
	Terms *[]Query  `json:"terms,omitzero"`
	Term  *Query    `json:"term,omitzero"`
	Value *string   `json:"value,omitzero"`
	Date  *string   `json:"date,omitzero"`
	Bytes *uint64   `json:"bytes,omitzero"`
}

func (q Query) MarshalJSON() ([]byte, error) {
	out := queryJSON{Kind: q.Kind}
	switch q.Kind {
	case QueryAnd, QueryOr:
		out.Terms = &q.Terms
	case QueryNot:
		out.Term = q.Term
	case QueryText, QueryFrom, QueryTo, QueryCc, QuerySubject, QueryBody, QueryKeyword:
		out.Value = &q.Value
	case QueryBefore, QueryAfter, QueryOn:
		out.Date = &q.Date
	case QueryLarger, QuerySmaller:
		out.Bytes = &q.Bytes
	}
	return json.Marshal(out)
}

func (q *Query) UnmarshalJSON(b []byte) error {
	var in queryJSON
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	missing := func(field string) error {
		return apperr.NewInvalid("Invalid data.").WithDetail("search term without " + field)
	}
	out := Query{Kind: in.Kind}
	switch in.Kind {
	case QueryAnd, QueryOr:
		if in.Terms == nil {
			return missing("terms")
		}
		out.Terms = *in.Terms
	case QueryNot:
		if in.Term == nil {
			return missing("term")
		}
		out.Term = in.Term
	case QueryText, QueryFrom, QueryTo, QueryCc, QuerySubject, QueryBody, QueryKeyword:
		if in.Value == nil {
			return missing("value")
		}
		out.Value = *in.Value
	case QueryBefore, QueryAfter, QueryOn:
		if in.Date == nil {
			return missing("date")
		}
		out.Date = *in.Date
	case QueryLarger, QuerySmaller:
		if in.Bytes == nil {
			return missing("bytes")
		}
		out.Bytes = *in.Bytes
	case QueryHasAttachment, QueryUnread, QueryRead, QueryFlagged, QueryUnflagged, QueryAnswered, QueryUnanswered:
	default:
		return unknown(string(in.Kind))
	}
	*q = out
	return nil
}

// LabelColors are the colours a label can have (tokens --lm-label-<colour>
// in the interface).
var LabelColors = [...]string{"slate", "crimson", "amber", "emerald", "cyan", "ocean", "violet", "rose"}

// Label is an IMAP keyword with a name and a colour, kept in the store so
// renaming never touches the messages.
type Label struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Keyword on the server ($label_work); set by the engine.
	Keyword string `json:"keyword"`
	// Color is one of LabelColors.
	Color string `json:"color"`
}

// LabelState is the labels of an account and whether the server takes new
// keywords (\* in PERMANENTFLAGS).
type LabelState struct {
	Labels    []Label `json:"labels"`
	CanCreate bool    `json:"canCreate"`
}

// ScheduledItem is a message scheduled to be sent at a date and time.
type ScheduledItem struct {
	ID string `json:"id"`
	// SendAt is when it goes out, in milliseconds since the epoch.
	SendAt  int64        `json:"sendAt"`
	Status  OutboxStatus `json:"status"`
	Subject string       `json:"subject"`
	// Recipients are every one of them (To, Cc and Bcc).
	Recipients []Address `json:"recipients"`
	// Files is the number of attached files.
	Files uint32        `json:"files"`
	Error *apperr.Error `json:"error,omitzero"`
}

// SavedSearch is a search the user named, shown under the folders.
type SavedSearch struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Query is the text of the search box, operators included.
	Query string      `json:"query"`
	Scope SearchScope `json:"scope"`
}

// MessagePage is a page of the message list.
type MessagePage struct {
	Folder      string `json:"folder"`
	UIDValidity uint32 `json:"uidValidity"`
	// Total is how many messages match the filter.
	Total  uint32           `json:"total"`
	Offset uint32           `json:"offset"`
	Items  []MessageSummary `json:"items"`
	// UIDs is every one matching the filter, in list order, so the interface
	// can select all and move through the list without loading every row.
	UIDs []uint32 `json:"uids"`
	// Threads, when grouped by conversation (messages.list with group): the
	// UIDs of each conversation, conversations and their messages in list
	// order; UIDs is these lists one after another.
	Threads *[][]uint32 `json:"threads,omitzero"`
	// Cached: built from the local copy, not from the server: what was saved
	// last time, shown while the server's answer comes.
	Cached bool `json:"cached,omitzero"`
	// Offline: the server could not be reached; the page is the saved mail.
	Offline bool `json:"offline,omitzero"`
}

// GroupedResults are search results of every folder grouped by
// conversation: Threads holds indexes into Items, in the order of each
// conversation's first message there.
type GroupedResults struct {
	Items   []MessageSummary `json:"items"`
	Threads [][]uint32       `json:"threads"`
}

// AttachmentInfo is a file in a message.
type AttachmentInfo struct {
	// Part is the index of the part inside the message; stable for the same
	// message.
	Part        string `json:"part"`
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Size        uint64 `json:"size"`
	// Inline: shown inside the body (cid: image) rather than as a file.
	Inline    bool    `json:"inline"`
	ContentID *string `json:"contentId,omitzero"`
}

// Message is a whole message, ready to show.
type Message struct {
	MessageSummary
	ReplyTo []Address `json:"replyTo"`
	Bcc     []Address `json:"bcc"`
	// HTML is the sanitized document for a sandboxed frame, when the message
	// has HTML or its text was converted to it.
	HTML *string `json:"html"`
	Text *string `json:"text"`
	// RemoteContent: the original has remote images or styles that were
	// blocked.
	RemoteContent bool             `json:"remoteContent"`
	Attachments   []AttachmentInfo `json:"attachments"`
	// ReceiptTo (Disposition-Notification-To): the sender asked for a read
	// receipt.
	ReceiptTo *Address `json:"receiptTo"`
	// Unsubscribe is the List-Unsubscribe value (<mailto:...>, <https://...>).
	Unsubscribe *string `json:"unsubscribe"`
	// UnsubscribePost: one-click unsubscribe (RFC 8058) is offered,
	// List-Unsubscribe-Post: List-Unsubscribe=One-Click.
	UnsubscribePost bool `json:"unsubscribePost"`
	// UnsubscribeInfo is how unsubscribing works for this message, when it
	// offers it.
	UnsubscribeInfo *UnsubscribeInfo `json:"unsubscribeInfo"`
	// Headers in order, decoded, as [name, value], for the "all headers" view.
	Headers [][2]string `json:"headers"`
	// Trust: who vouches for the sender, spoofing hints, deceptive links,
	// trackers.
	Trust Trust `json:"trust"`
	// Invites are the calendar invitations, cancellations and answers in the
	// message.
	Invites []Invite `json:"invites,omitempty"`
	// PGP: encrypted, decrypted, signed.
	PGP *PGPInfo `json:"pgp,omitzero"`
}

// UnsubscribeInfo is how to leave the mailing list a message came from.
type UnsubscribeInfo struct {
	Method UnsubscribeMethod `json:"method"`
	// Target is the host the request goes to, or the address the e-mail goes
	// to.
	Target string `json:"target"`
	// URL is the page to open, for UnsubscribeBrowser.
	URL *string `json:"url"`
	// Subject of the e-mail, for UnsubscribeMail. The message chose it, so
	// the interface shows it before anything is sent.
	Subject *string `json:"subject"`
	// Body of the e-mail, for UnsubscribeMail (may be empty).
	Body *string `json:"body"`
	// Alternatives are the other ways the message offers, best first, for
	// when the chosen one fails (a refused one-click, a failed e-mail).
	Alternatives []UnsubscribeOption `json:"alternatives"`
	// List is list:<List-Id>, else from:<sender's address>.
	List string `json:"list"`
	// UnsubscribedAt is when the user unsubscribed from this list, in
	// milliseconds since the epoch.
	UnsubscribedAt *int64 `json:"unsubscribedAt"`
}

// UnsubscribeOption is one way to unsubscribe, with what the interface shows
// before using it. The fields are those of UnsubscribeInfo.
type UnsubscribeOption struct {
	Method  UnsubscribeMethod `json:"method"`
	Target  string            `json:"target"`
	URL     *string           `json:"url"`
	Subject *string           `json:"subject"`
	Body    *string           `json:"body"`
}

// UnsubscribeResult is what messages.unsubscribe did.
type UnsubscribeResult struct {
	Method UnsubscribeMethod `json:"method"`
	Target string            `json:"target"`
	// URL is the page the interface opens, for UnsubscribeBrowser.
	URL *string `json:"url"`
	// UnsubscribedAt is set when the engine unsubscribed (one-click or
	// e-mail).
	UnsubscribedAt *int64 `json:"unsubscribedAt"`
}

// MessageRef names a message on the server.
type MessageRef struct {
	Folder string `json:"folder"`
	UID    uint32 `json:"uid"`
}

// SourceKind is where the bytes of an attachment being sent come from.
type SourceKind string

const (
	// SourceUpload is a file uploaded during this session.
	SourceUpload SourceKind = "upload"
	// SourcePart is a part of a message on the server (forwarding, reopening
	// a draft).
	SourcePart SourceKind = "part"
	// SourceMessage is a whole message attached as message/rfc822.
	SourceMessage SourceKind = "message"
)

func (k *SourceKind) UnmarshalText(b []byte) (err error) {
	*k, err = parseName(b, SourceUpload, SourcePart, SourceMessage)
	return err
}

// AttachmentSource says where an attachment comes from. Source says which of
// the other fields it uses.
type AttachmentSource struct {
	Source SourceKind `json:"source"`
	// ID of the upload.
	ID string `json:"id,omitempty"`
	// Folder and UID of the message, for SourcePart and SourceMessage.
	Folder string `json:"folder,omitempty"`
	UID    uint32 `json:"uid,omitzero"`
	// Part of the message, for SourcePart.
	Part string `json:"part,omitempty"`
}

// DraftAttachment is a file of a message being written.
type DraftAttachment struct {
	AttachmentSource
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Size        uint64 `json:"size"`
	// Inline image referenced from the HTML as cid:<content id>.
	Inline    bool    `json:"inline"`
	ContentID *string `json:"contentId"`
}

// Draft is a message being written, saved as a draft or sent.
type Draft struct {
	Mode       ComposeMode `json:"mode"`
	IdentityID *string     `json:"identityId"`
	From       *Address    `json:"from"`
	To         []Address   `json:"to"`
	Cc         []Address   `json:"cc"`
	Bcc        []Address   `json:"bcc"`
	ReplyTo    []Address   `json:"replyTo"`
	Subject    string      `json:"subject"`
	// HTML body; nil sends plain text only.
	HTML *string `json:"html"`
	// Text body. Derived from HTML when it is empty and HTML is set.
	Text        string            `json:"text"`
	Attachments []DraftAttachment `json:"attachments"`
	// Source is the message this one answers or forwards.
	Source         *MessageRef `json:"source"`
	InReplyTo      *string     `json:"inReplyTo"`
	References     []string    `json:"references"`
	Priority       Priority    `json:"priority"`
	RequestReceipt bool        `json:"requestReceipt"`
	// DraftRef is the saved draft this replaces, removed after saving or
	// sending.
	DraftRef *MessageRef `json:"draftRef"`
	// MessageID is kept across saves of the same draft.
	MessageID *string `json:"messageId"`
	// FollowUp is "remind me if nobody replies", recorded once sent.
	FollowUp *FollowUpAsk `json:"followUp,omitzero"`
	// PGP: sign and/or encrypt with OpenPGP.
	PGP DraftPGP `json:"pgp"`
}

// Identity is a sender the user writes as.
type Identity struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Email   string  `json:"email"`
	ReplyTo *string `json:"replyTo"`
	Bcc     *string `json:"bcc"`
	// Signature is HTML.
	Signature string `json:"signature"`
	IsDefault bool   `json:"isDefault"`
}

// Contact is an entry of the address book.
type Contact struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Emails       []string `json:"emails"`
	Phones       []string `json:"phones"`
	Organization string   `json:"organization"`
	JobTitle     string   `json:"jobTitle"`
	Notes        string   `json:"notes"`
	Birthday     *string  `json:"birthday"`
	Groups       []string `json:"groups"`
	// Collected: added automatically from sent messages, not by the user.
	Collected bool  `json:"collected"`
	UpdatedAt int64 `json:"updatedAt"`
}

// Quota of a mailbox, in bytes.
type Quota struct {
	Used  uint64 `json:"used"`
	Limit uint64 `json:"limit"`
}

// Upload is a file waiting to be attached.
type Upload struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Size        uint64 `json:"size"`
}

// SendResult is what sending a message did.
type SendResult struct {
	MessageID string `json:"messageId"`
	// Saved: a copy was saved in Sent.
	Saved    bool     `json:"saved"`
	Warnings []string `json:"warnings,omitempty"`
}

// OutboxItem is a message in the outbox.
type OutboxItem struct {
	ID string `json:"id"`
	// SendAt is when it goes out, in milliseconds since the epoch.
	SendAt int64 `json:"sendAt"`
	// WaitMs is the milliseconds left until SendAt when this was written, so
	// a page whose clock differs from the engine's can still count down.
	WaitMs  uint64       `json:"waitMs"`
	Status  OutboxStatus `json:"status"`
	Subject string       `json:"subject"`
	// Recipients are every one of them (To, Cc and Bcc).
	Recipients []Address     `json:"recipients"`
	Error      *apperr.Error `json:"error,omitzero"`
	// SavedInDrafts: after a failure, a copy was saved in Drafts.
	SavedInDrafts bool `json:"savedInDrafts"`
}

// FolderCount is the counters of a folder.
type FolderCount struct {
	Path   string `json:"path"`
	Total  uint32 `json:"total"`
	Unread uint32 `json:"unread"`
}

// ResolvedAttachment is a file ready to be put into a message.
type ResolvedAttachment struct {
	Filename    string
	ContentType string
	Bytes       []byte
	Inline      bool
	ContentID   *string
}

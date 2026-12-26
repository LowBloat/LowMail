// Package compose writes messages: replies and forwards with quotes, drafts,
// and the MIME message that is sent and saved.
package compose

import (
	"encoding/base64"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/envelope"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/sanitize"
)

// DraftHeader holds what a reopened draft needs (identity, original message).
const DraftHeader = "X-LowMail-Draft"

// DraftMeta is what DraftHeader holds.
type DraftMeta struct {
	IdentityID     *string           `json:"identityId"`
	Source         *model.MessageRef `json:"source"`
	Mode           model.ComposeMode `json:"mode"`
	HTML           bool              `json:"html"`
	RequestReceipt bool              `json:"requestReceipt"`
	// FollowUp is "remind me if nobody replies", kept with the draft.
	FollowUp *model.FollowUpAsk `json:"followUp,omitzero"`
	// PGP: sign and/or encrypt, kept with the draft.
	PGP model.DraftPGP `json:"pgp,omitzero"`
}

// DraftMetaOf is the metadata LowMail stored in a saved draft; nil when there
// is none that can be read.
func DraftMetaOf(message *model.Message) *DraftMeta {
	for _, h := range message.Headers {
		if netx.LowerASCII(h[0]) != netx.LowerASCII(DraftHeader) {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(h[1]), ""))
		if err != nil {
			return nil
		}
		var meta DraftMeta
		if json.Unmarshal(b, &meta) != nil {
			return nil
		}
		return &meta
	}
	return nil
}

// QuoteStyle is how quotes are introduced, in the reader's language and time
// zone. DefaultQuoteStyle has the values of fields missing in JSON.
type QuoteStyle struct {
	Locale string `json:"locale"`
	// TZOffsetMinutes is east of UTC.
	TZOffsetMinutes int32 `json:"tzOffsetMinutes"`
	// ReplyOnTop puts the reply above the quote, not below it.
	ReplyOnTop bool `json:"replyOnTop"`
	// RemoteImages keeps remote images of the original in the quote (the
	// reader allowed them); otherwise they are left out, so replying fires no
	// tracker. It is for whoever reads the original.
	RemoteImages bool `json:"remoteImages"`
}

// DefaultQuoteStyle is for a reader whose settings are not known.
func DefaultQuoteStyle() QuoteStyle { return QuoteStyle{Locale: "pt-BR", ReplyOnTop: true} }

func (s *QuoteStyle) UnmarshalJSON(b []byte) error {
	type plain QuoteStyle
	v := plain(DefaultQuoteStyle())
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = QuoteStyle(v)
	return nil
}

// words introduce a quote in one language.
type words struct {
	on, wrote, forwarded, from, date, subject, to, cc string
	dateLayout                                        string
}

var (
	portuguese = words{
		on:         "Em",
		wrote:      "escreveu",
		forwarded:  "---------- Mensagem encaminhada ----------",
		from:       "De",
		date:       "Data",
		subject:    "Assunto",
		to:         "Para",
		cc:         "Cc",
		dateLayout: "02/01/2006 15:04",
	}
	english = words{
		on:         "On",
		wrote:      "wrote",
		forwarded:  "---------- Forwarded message ----------",
		from:       "From",
		date:       "Date",
		subject:    "Subject",
		to:         "To",
		cc:         "Cc",
		dateLayout: "Jan 2, 2006, 15:04",
	}
	vietnamese = words{
		on:         "Vào",
		wrote:      "đã viết",
		forwarded:  "---------- Thư được chuyển tiếp ----------",
		from:       "Từ",
		date:       "Ngày",
		subject:    "Chủ đề",
		to:         "Đến",
		cc:         "Cc",
		dateLayout: "02/01/2006 15:04",
	}
)

func (s QuoteStyle) words() words {
	switch locale := netx.LowerASCII(s.Locale); {
	case strings.HasPrefix(locale, "pt"):
		return portuguese
	case strings.HasPrefix(locale, "vi"):
		return vietnamese
	}
	return english
}

func (s QuoteStyle) formatDate(ms int64) string {
	const day = 24 * 60
	offset := int(s.TZOffsetMinutes)
	if offset <= -day || offset >= day {
		offset = 0
	}
	return time.UnixMilli(ms).In(time.FixedZone("", offset*60)).Format(s.words().dateLayout)
}

// subjectPrefixes are what mail programs put before the subject of a reply or
// forward, Outlook in Portuguese (RES:, ENC:) and others too.
var subjectPrefixes = []string{"re:", "res:", "fwd:", "fw:", "enc:", "tr:", "aw:", "wg:", "rif:"}

// PrefixedSubject is a subject with one "Re:" or "Fwd:" prefix, whatever the
// original carried.
func PrefixedSubject(subject, prefix string) string {
	rest := strings.TrimSpace(subject)
	for found := true; found; {
		found = false
		for _, p := range subjectPrefixes {
			if len(rest) >= len(p) && netx.LowerASCII(rest[:len(p)]) == p {
				rest, found = strings.TrimSpace(rest[len(p):]), true
				break
			}
		}
	}
	return prefix + " " + rest
}

func sameEmail(a, b string) bool { return netx.LowerASCII(a) == netx.LowerASCII(b) }

// emailSet has e-mail addresses without regard to letter case.
type emailSet map[string]struct{}

// add says whether the address was not there yet.
func (s emailSet) add(email string) bool {
	n := len(s)
	s[netx.LowerASCII(email)] = struct{}{}
	return len(s) > n
}

func identityOf(email string, identities []model.Identity) *model.Identity {
	for i := range identities {
		if sameEmail(identities[i].Email, email) {
			return &identities[i]
		}
	}
	return nil
}

// PickIdentity is the identity a reply should come from: the one the original
// was sent to. nil without identities.
func PickIdentity(original *model.Message, identities []model.Identity) *model.Identity {
	// From is for messages in Sent: the sender is one of us.
	for _, a := range slices.Concat(original.To, original.Cc, original.Bcc, original.From) {
		if identity := identityOf(a.Email, identities); identity != nil {
			return identity
		}
	}
	if i := slices.IndexFunc(identities, func(i model.Identity) bool { return i.IsDefault }); i >= 0 {
		return &identities[i]
	}
	if len(identities) > 0 {
		return &identities[0]
	}
	return nil
}

// Prepare is a reply, reply-all, forward or "edit as new" draft for original.
func Prepare(mode model.ComposeMode, original *model.Message, source model.MessageRef, identities []model.Identity, style QuoteStyle, html bool) model.Draft {
	draft := model.Draft{Mode: mode, Source: &source}
	if identity := PickIdentity(original, identities); identity != nil {
		draft.IdentityID = &identity.ID
		draft.From = new(model.NewAddress(identity.Name, identity.Email))
	}
	switch mode {
	case model.ComposeReply, model.ComposeReplyAll:
		reply(&draft, original, identities)
		draft.HTML, draft.Text = quoteReply(original, style, html)
	case model.ComposeForward, model.ComposeForwardAttachment:
		draft.Subject = PrefixedSubject(original.Subject, "Fwd:")
		if original.MessageID != nil {
			draft.References = []string{*original.MessageID}
		}
		if mode == model.ComposeForward {
			draft.HTML, draft.Text = quoteForward(original, style, html)
		} else if html {
			draft.HTML = new("<p><br></p>")
		}
	default:
		reopen(&draft, original, identities, html)
	}
	return draft
}

// reply fills in the recipients, subject and thread of a reply.
func reply(draft *model.Draft, original *model.Message, identities []model.Identity) {
	mine := func(a model.Address) bool { return identityOf(a.Email, identities) != nil }
	sentByMe := slices.ContainsFunc(original.From, mine)
	switch {
	case sentByMe:
		draft.To = slices.Clone(original.To)
	case len(original.ReplyTo) > 0:
		draft.To = slices.Clone(original.ReplyTo)
	default:
		draft.To = slices.Clone(original.From)
	}
	if draft.Mode == model.ComposeReplyAll {
		others := slices.Concat(original.To, original.Cc)
		if !sentByMe {
			others = append(others, original.From...)
		}
		seen := make(emailSet)
		for _, a := range draft.To {
			seen.add(a.Email)
		}
		for _, a := range others {
			if !mine(a) && seen.add(a.Email) {
				draft.Cc = append(draft.Cc, a)
			}
		}
	}
	draft.Subject = PrefixedSubject(original.Subject, "Re:")
	draft.InReplyTo = original.MessageID
	draft.References = slices.Clone(original.References)
	if len(draft.References) == 0 && original.InReplyTo != nil {
		draft.References = []string{*original.InReplyTo}
	}
	if original.MessageID != nil {
		draft.References = append(draft.References, *original.MessageID)
	}
}

func textOf(original *model.Message) string {
	if original.Text != nil {
		return *original.Text
	}
	return sanitize.HTMLToText(model.Str(original.HTML))
}

// quoteReply is the body of a reply: HTML, or text when html is false.
func quoteReply(original *model.Message, style QuoteStyle, html bool) (*string, string) {
	w := style.words()
	sender := ""
	if len(original.From) > 0 {
		sender = envelope.FormatAddress(original.From[0])
	}
	header := w.on + " " + style.formatDate(original.Date) + ", " + sender + " " + w.wrote + ":"
	if html {
		quote := `<div class="lm-quote-header">` + sanitize.Escape(header) +
			`</div><blockquote type="cite" style="margin:0 0 0 .8ex;border-left:2px solid #a9b1a5;padding-left:1ex">` +
			model.Str(original.HTML) + "</blockquote>"
		if style.ReplyOnTop {
			return new("<p><br></p><p><br></p>" + quote), ""
		}
		return new(quote + "<p><br></p>"), ""
	}
	quote := header + "\n" + quoteText(textOf(original))
	if style.ReplyOnTop {
		return nil, "\n\n" + quote
	}
	return nil, quote + "\n\n"
}

// quoteText puts ">" before every line. A bare CR ends a line too: it would
// end one in the reply, and what follows would seem to be the user's words.
func quoteText(text string) string {
	var out strings.Builder
	for line := range strings.Lines(newlines.Replace(text)) {
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		out.WriteByte('>')
		if !strings.HasPrefix(line, ">") {
			out.WriteByte(' ')
		}
		out.WriteString(strings.TrimSuffix(line, "\n"))
	}
	return out.String()
}

// quoteForward is the body of a forward: HTML, or text when html is false.
func quoteForward(original *model.Message, style QuoteStyle, html bool) (*string, string) {
	w := style.words()
	rows := [][2]string{
		{w.from, addressLine(original.From)},
		{w.date, style.formatDate(original.Date)},
		{w.subject, original.Subject},
		{w.to, addressLine(original.To)},
	}
	if len(original.Cc) > 0 {
		rows = append(rows, [2]string{w.cc, addressLine(original.Cc)})
	}
	var b strings.Builder
	if html {
		b.WriteString(`<p><br></p><p><br></p><div class="lm-forward">` + sanitize.Escape(w.forwarded) + "<br>")
		for _, row := range rows {
			b.WriteString("<b>" + sanitize.Escape(row[0]) + ":</b> " + sanitize.Escape(row[1]) + "<br>")
		}
		b.WriteString("<br></div>" + model.Str(original.HTML))
		return new(b.String()), ""
	}
	b.WriteString("\n\n" + w.forwarded + "\n")
	for _, row := range rows {
		b.WriteString(row[0] + ": " + row[1] + "\n")
	}
	b.WriteString("\n" + textOf(original))
	return nil, b.String()
}

func addressLine(list []model.Address) string {
	formatted := make([]string, len(list))
	for i, a := range list {
		formatted[i] = envelope.FormatAddress(a)
	}
	return strings.Join(formatted, ", ")
}

// reopen fills in a message to be written on: a saved draft, or any message
// as a new one.
func reopen(draft *model.Draft, original *model.Message, identities []model.Identity, html bool) {
	draft.To = slices.Clone(original.To)
	draft.Cc = slices.Clone(original.Cc)
	draft.Bcc = slices.Clone(original.Bcc)
	draft.ReplyTo = slices.Clone(original.ReplyTo)
	draft.Subject = original.Subject
	draft.Priority = original.Priority
	draft.Source = nil
	if html && original.HTML != nil {
		draft.HTML = original.HTML
	} else {
		draft.Text = textOf(original)
		if html {
			draft.HTML = new(sanitize.TextToHTML(draft.Text))
		}
	}
	if draft.Mode != model.ComposeDraft {
		return
	}
	draft.InReplyTo = original.InReplyTo
	draft.References = slices.Clone(original.References)
	draft.MessageID = original.MessageID
	draft.RequestReceipt = original.ReceiptTo != nil
	if meta := DraftMetaOf(original); meta != nil {
		if meta.IdentityID != nil {
			draft.IdentityID = meta.IdentityID
		}
		draft.Source = meta.Source
		// Sending a reopened reply still marks the original as answered.
		draft.Mode = meta.Mode
		if !meta.HTML {
			draft.HTML, draft.Text = nil, textOf(original)
		}
		draft.RequestReceipt = meta.RequestReceipt
		draft.FollowUp = meta.FollowUp
		draft.PGP = meta.PGP
	}
	// The sender saved in the draft wins over the guessed identity.
	if len(original.From) > 0 {
		draft.From = &original.From[0]
		if identity := identityOf(draft.From.Email, identities); identity != nil {
			draft.IdentityID = &identity.ID
		}
	}
}

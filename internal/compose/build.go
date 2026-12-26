package compose

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"golang.org/x/net/idna"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/sanitize"
)

// Built is a message ready to be sent or saved.
type Built struct {
	// MessageID is without angle brackets.
	MessageID string
	Raw       []byte
}

// Build makes the MIME message of a draft. attachments are its files. The
// copies kept in Sent and Drafts have the Bcc field, the one handed to the
// SMTP server has not. meta, for a draft to be saved, may be nil.
//
// Nothing in the draft can add a header field or end a part, whoever wrote
// it: line breaks and other control characters in header fields become
// spaces.
func Build(draft *model.Draft, from model.Address, attachments []model.ResolvedAttachment, includeBcc bool, meta *DraftMeta) (Built, error) {
	domain := domainOf(from.Email)
	messageID, ok := cleanID(model.Str(draft.MessageID))
	if !ok || strings.Contains(messageID, " ") {
		messageID = uuid.NewString() + "@" + domain
	}
	out := new(bytes.Buffer)
	writeHead(out, from, draft.Subject, messageID)
	addressField(out, "To", draft.To)
	addressField(out, "Cc", draft.Cc)
	if includeBcc {
		addressField(out, "Bcc", draft.Bcc)
	}
	replyTo := slices.Clone(draft.ReplyTo)
	for i := range replyTo {
		replyTo[i].Email = asciiDomain(replyTo[i].Email)
	}
	addressField(out, "Reply-To", replyTo)
	if id, ok := cleanID(model.Str(draft.InReplyTo)); ok {
		idField(out, "In-Reply-To", id)
	}
	var references []string
	for _, r := range draft.References {
		if id, ok := cleanID(r); ok {
			references = append(references, id)
		}
	}
	if len(references) > 0 {
		idField(out, "References", references...)
	}
	switch draft.Priority {
	case model.PriorityHigh:
		out.WriteString("X-Priority: 1 (Highest)\r\nImportance: high\r\n")
	case model.PriorityLow:
		out.WriteString("X-Priority: 5 (Lowest)\r\nImportance: low\r\n")
	}
	if draft.RequestReceipt {
		addressField(out, "Disposition-Notification-To", []model.Address{from})
	}
	if meta != nil {
		value, err := meta.header()
		if err != nil {
			return Built{}, apperr.New(apperr.Internal, "Could not build the message.").WithDetail(err.Error())
		}
		field(out, DraftHeader, func(w *fieldWriter) { w.plain(value) })
	}
	return finish(out, messageID, bodyOf(draft, attachments, domain)), nil
}

// bodyOf is the text of the draft, plain and HTML, with its images and files.
func bodyOf(draft *model.Draft, attachments []model.ResolvedAttachment, domain string) *part {
	var html string
	var images, files []*part
	if draft.HTML != nil {
		html, images = extractDataImages(*draft.HTML, domain)
	}
	for _, a := range attachments {
		contentType, params := mediaType(a.ContentType)
		p := &part{contentType: contentType, params: params, body: a.Bytes, raw: contentType == "message/rfc822"}
		if id := model.Str(a.ContentID); a.Inline && strings.Contains(html, id) {
			if clean, ok := cleanID(id); ok && clean == id {
				p.disposition, p.contentID = "inline", id
				images = append(images, p)
				continue
			}
		}
		p.disposition, p.filename = "attachment", oneLine(a.Filename)
		p.params = append(p.params, param{"name", p.filename})
		files = append(files, p)
	}

	text := draft.Text
	if draft.HTML != nil && strings.TrimSpace(text) == "" {
		text = sanitize.HTMLToText(html)
	}
	body := textPart("text/plain", newlines.Replace(text), utf8Charset)
	if draft.HTML != nil {
		document := `<!DOCTYPE html><html><head><meta charset="utf-8"></head><body>` + newlines.Replace(html) + "</body></html>"
		shown := textPart("text/html", document, utf8Charset)
		if len(images) > 0 {
			shown = multipart("related", append([]*part{shown}, images...)...)
		}
		body = multipart("alternative", body, shown)
	}
	if len(files) > 0 {
		body = multipart("mixed", append([]*part{body}, files...)...)
	}
	return body
}

var newlines = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// InviteReply is an answer to a calendar invitation (iMIP, RFC 6047).
type InviteReply struct {
	From, To model.Address
	Subject  string
	Text     string
	// Calendar is the iTIP REPLY.
	Calendar string
	// InReplyTo is the Message-ID of the invitation, "" when it has none.
	InReplyTo string
}

// BuildInviteReply makes the message of an answer.
func BuildInviteReply(r InviteReply) Built {
	messageID := uuid.NewString() + "@" + domainOf(r.From.Email)
	out := new(bytes.Buffer)
	writeHead(out, r.From, r.Subject, messageID)
	addressField(out, "To", []model.Address{r.To})
	if id, ok := cleanID(r.InReplyTo); ok {
		idField(out, "In-Reply-To", id)
		idField(out, "References", id)
	}
	return finish(out, messageID, multipart("alternative",
		textPart("text/plain", newlines.Replace(r.Text), utf8Charset),
		textPart("text/calendar", r.Calendar, param{"method", "REPLY"}, utf8Charset)))
}

// BuildReceipt makes the read receipt for a message (RFC 8098).
func BuildReceipt(message *model.Message, from, to model.Address) Built {
	domain := domainOf(from.Email)
	messageID := uuid.NewString() + "@" + domain
	out := new(bytes.Buffer)
	writeHead(out, from, "Read: "+message.Subject, messageID)
	addressField(out, "To", []model.Address{{Email: to.Email}})
	email := addrSpec(from.Email)
	text := "This is a receipt for the message you sent to " + email + ".\n" +
		"It was displayed on " + time.Now().UTC().Format(dateLayout) + ".\n"
	report := "Reporting-UA: " + domain + "; LowMail\nFinal-Recipient: rfc822;" + email + "\n"
	if id, ok := cleanID(model.Str(message.MessageID)); ok {
		report += "Original-Message-ID: <" + id + ">\n"
	}
	report += "Disposition: manual-action/MDN-sent-manually; displayed\n"
	body := multipart("report", textPart("text/plain", text, utf8Charset),
		&part{contentType: "message/disposition-notification", body: []byte(report), raw: true})
	body.params = []param{{"report-type", "disposition-notification"}}
	return finish(out, messageID, body)
}

// dateLayout is the date of RFC 5322.
const dateLayout = "Mon, 2 Jan 2006 15:04:05 -0700"

func writeHead(out *bytes.Buffer, from model.Address, subject, messageID string) {
	addressField(out, "From", []model.Address{from})
	field(out, "Subject", func(w *fieldWriter) { w.text(oneLine(subject)) })
	idField(out, "Message-ID", messageID)
	out.WriteString("Date: " + time.Now().UTC().Format(dateLayout) + "\r\n")
	out.WriteString("User-Agent: " + netx.UserAgent + "\r\n")
}

func finish(out *bytes.Buffer, messageID string, body *part) Built {
	out.WriteString("MIME-Version: 1.0\r\n")
	body.write(out)
	return Built{MessageID: messageID, Raw: out.Bytes()}
}

// addressField writes a field with addresses, nothing when there are none.
func addressField(out *bytes.Buffer, name string, list []model.Address) {
	if len(list) > 0 {
		field(out, name, func(w *fieldWriter) { w.mailboxes(list) })
	}
}

func idField(out *bytes.Buffer, name string, ids ...string) {
	field(out, name, func(w *fieldWriter) { w.ids(ids) })
}

// oneLine is header text without control characters: a line break would add
// header fields, and servers refuse messages for others.
func oneLine(s string) string {
	return strings.Map(func(c rune) rune {
		if c < ' ' && c != '\t' || c == 0x7f {
			return ' '
		}
		return c
	}, s)
}

// addrSpec is an e-mail address as it goes between angle brackets.
func addrSpec(email string) string {
	return strings.Map(func(c rune) rune {
		if c < ' ' || c == 0x7f || c == '<' || c == '>' {
			return -1
		}
		return c
	}, strings.TrimSpace(email))
}

// cleanID is a message id or Content-ID without angle brackets, false when it
// cannot go in a header field: ids come from the messages of others.
func cleanID(id string) (string, bool) {
	id = strings.Trim(id, "<> \t\r\n")
	ok := id != "" && len(id) <= maxUnbroken && isASCII(id) && !strings.ContainsFunc(id, func(c rune) bool {
		return c < ' ' || c == '<' || c == '>'
	})
	return id, ok
}

// domainOf is the domain of the ids of a message from this address.
func domainOf(email string) string {
	domain := email[strings.LastIndexByte(email, '@')+1:]
	if ascii, err := idna.Lookup.ToASCII(strings.TrimSpace(domain)); err == nil {
		domain = ascii
	}
	if domain == "" || strings.ContainsFunc(domain, func(c rune) bool {
		return !(c < 0x80 && isAlphanumeric(byte(c))) && !strings.ContainsRune("-._:[]", c)
	}) {
		return "lowmail.local"
	}
	return domain
}

// asciiDomain writes an international domain as xn--. The server is asked
// for UTF-8 in header fields only when a sender or recipient needs it, and
// an address to reply to is neither.
func asciiDomain(email string) string {
	local, domain, ok := strings.Cut(email, "@")
	if !ok || isASCII(email) {
		return email
	}
	if ascii, err := idna.Lookup.ToASCII(domain); err == nil {
		return local + "@" + ascii
	}
	return email
}

// mediaType takes apart a content type that came with a file: from another
// message, a web page or a browser. What cannot be one is unknown data; so
// is a multipart, which cannot be without its boundary.
func mediaType(contentType string) (string, []param) {
	const unknown = "application/octet-stream"
	ct := mailparse.ParseContentType([]byte(contentType))
	if ct == nil || !isToken(ct.Type) || !isToken(ct.Subtype) || ct.Type == "multipart" {
		return unknown, nil
	}
	var params []param
	for _, p := range ct.Params {
		if p.Name != "name" && p.Name != "filename" && p.Name != "boundary" && isToken(p.Name) && len(params) < 8 {
			params = append(params, param{p.Name, p.Value})
		}
	}
	return ct.Type + "/" + ct.Subtype, params
}

// isToken says whether s can be a type or the name of a parameter (RFC 2045
// section 5.1, with the length of RFC 6838 section 4.2).
func isToken(s string) bool {
	return s != "" && len(s) <= 127 && !strings.ContainsFunc(s, func(c rune) bool {
		return c <= ' ' || c >= 0x7f || strings.ContainsRune(`()<>@,;:\"/[]?=*'%`, c)
	})
}

// extractDataImages takes the images pasted into the HTML as data: addresses
// out of it, into parts it shows by their Content-ID: mail programs do not
// show data: addresses.
func extractDataImages(html, domain string) (string, []*part) {
	const scheme, encoding = "data:image/", ";base64,"
	var out strings.Builder
	var images []*part
	for {
		at := strings.Index(html, scheme)
		if at < 0 {
			break
		}
		end := -1
		if at > 0 && isSource(html[:at-1]) && (html[at-1] == '"' || html[at-1] == '\'') {
			if end = strings.IndexByte(html[at:], html[at-1]); end < 0 {
				break
			}
			end += at
		}
		if end < 0 {
			out.WriteString(html[:at+len(scheme)])
			html = html[at+len(scheme):]
			continue
		}
		contentType, data, ok := strings.Cut(html[at+len("data:"):end], encoding)
		image, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
		if ok && err == nil {
			p := &part{body: image, disposition: "inline", contentID: strings.ReplaceAll(uuid.NewString(), "-", "") + "@" + domain}
			p.contentType, p.params = mediaType(contentType)
			images = append(images, p)
			out.WriteString(html[:at] + "cid:" + p.contentID)
		} else {
			out.WriteString(html[:end])
		}
		html = html[end:]
	}
	out.WriteString(html)
	return out.String(), images
}

// isSource says whether html ends with "src=".
func isSource(html string) bool {
	html = strings.TrimRightFunc(html, unicode.IsSpace)
	return len(html) >= 4 && netx.LowerASCII(html[len(html)-4:]) == "src="
}

// EnvelopeRecipients are the addresses a draft goes to, each once.
func EnvelopeRecipients(draft *model.Draft) []string {
	var out []string
	seen := make(emailSet)
	for _, a := range slices.Concat(draft.To, draft.Cc, draft.Bcc) {
		if seen.add(a.Email) {
			out = append(out, a.Email)
		}
	}
	return out
}

// header is the metadata as the value of DraftHeader. One that is too long
// for a line has spaces.
func (m *DraftMeta) header() (string, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	value := base64.StdEncoding.EncodeToString(b)
	for i := maxUnbroken; i < len(value); i += maxUnbroken + 1 {
		value = value[:i] + " " + value[i:]
	}
	return value, nil
}

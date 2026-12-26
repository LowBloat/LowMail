// Package message reads whole messages: as the reading pane shows them, and
// single parts for downloads.
package message

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/calendar"
	"github.com/LowBloat/LowMail/internal/envelope"
	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/sanitize"
	"github.com/LowBloat/LowMail/internal/trust"
	"github.com/LowBloat/LowMail/internal/unsubscribe"
)

// maxBody is how many bytes of the text of a message are read: cleaning
// hostile HTML takes seconds for each megabyte, and nobody reads that much.
// See cut for what counts.
const maxBody = 8 << 20

// ReadOptions is what reading a message depends on besides its bytes.
type ReadOptions struct {
	// AllowRemote keeps remote images and styles.
	AllowRemote bool
	// Trust is what the reader knows, for the trust signals.
	Trust trust.Context
}

func read(raw []byte) (*mailparse.Message, error) {
	msg, ok := mailparse.Parse(raw)
	if !ok {
		return nil, apperr.NewInvalid("The message could not be read.")
	}
	return msg, nil
}

// Parse is the reading-pane view of a message. Its PGP is left for the
// caller.
func Parse(raw []byte, folder string, uid uint32, flags model.Flags, opts ReadOptions) (*model.Message, error) {
	msg, err := read(raw)
	if err != nil {
		return nil, err
	}
	headers := msg.Headers()
	m := &model.Message{
		MessageSummary:  envelope.Summary(headers),
		ReplyTo:         envelope.Addresses(headers.ReplyTo()),
		Bcc:             envelope.Addresses(headers.Bcc()),
		Unsubscribe:     rawHeader(headers, "List-Unsubscribe"),
		UnsubscribePost: unsubscribe.IsOneClick(model.Str(rawHeader(headers, "List-Unsubscribe-Post"))),
		Invites:         calendar.InvitesIn(msg),
	}
	m.UID, m.Folder, m.Size, m.Flags = uid, folder, uint32(len(raw)), flags

	body, hasHTML, files := htmlOf(msg, opts.AllowRemote)
	m.HTML = visible(body.HTML)
	m.Text = visible(textOf(msg))
	if m.HTML == nil && !hasHTML && m.Text != nil {
		m.HTML = visible(sanitize.Sanitize(sanitize.TextToHTML(*m.Text), nil, opts.AllowRemote).HTML)
	}
	m.RemoteContent = body.Remote

	// Phones send sound, films and photos in the middle of the text. What the
	// page does not show there is offered as a file.
	files = slices.DeleteFunc(files, func(p *mailparse.Part) bool { return slices.Contains(msg.Attachments(), p) })
	files = slices.Concat(msg.Attachments(), files)
	slices.SortStableFunc(files, func(a, b *mailparse.Part) int { return a.ID() - b.ID() })
	for _, part := range files {
		contentType, id := contentTypeOf(part), contentID(part)
		inline := (body.UsedCIDs[id] || part.InHTMLBody() && strings.HasPrefix(contentType, "image/")) && shownEverywhere(contentType)
		m.Attachments = append(m.Attachments, model.AttachmentInfo{
			Part:        strconv.Itoa(part.ID()),
			Filename:    fileName(part, numberOf(msg, part)),
			ContentType: contentType,
			Size:        uint64(part.DecodedLen()),
			Inline:      inline,
			ContentID:   model.Text(id),
		})
		m.HasAttachments = m.HasAttachments || !inline
	}

	if to := envelope.Addresses(headers.Addresses("Disposition-Notification-To")); len(to) > 0 {
		m.ReceiptTo = &to[0]
	}
	listID := model.Str(rawHeader(headers, "List-Id"))
	m.UnsubscribeInfo = unsubscribe.Info(model.Str(m.Unsubscribe), m.UnsubscribePost, listID, m.From)

	sender := trust.Sender{
		ReplyTo:     m.ReplyTo,
		ListDomains: trust.ListDomains(listID, model.Str(rawHeader(headers, "List-Post"))),
	}
	if len(m.From) > 0 {
		sender.From = &m.From[0]
	}
	for _, h := range headers {
		m.Headers = append(m.Headers, [2]string{h.Name, envelope.DisplayValue(h)})
		if h.Is("Authentication-Results") {
			sender.AuthResults = append(sender.AuthResults, envelope.Unfold(h.Raw()))
		}
	}
	m.Trust = trust.Assess(sender, opts.Trust)
	m.Trust.Trackers = body.Trackers
	m.Trust.BlockedImages = body.BlockedImages
	m.Trust.LinkMismatches = body.LinkMismatches
	return m, nil
}

// ShowText is a text that is all of a message, as Parse shows it: as much of
// it as is read, and its HTML view; both nil when there is nothing to see. It
// is for text that only the caller has, such as a decrypted block.
func ShowText(text string, allowRemote bool) (shown, html *string) {
	left := maxBody
	if shown = visible(cut(text, false, &left)); shown == nil {
		return nil, nil
	}
	return shown, visible(sanitize.Sanitize(sanitize.TextToHTML(*shown), nil, allowRemote).HTML)
}

func rawHeader(headers mailparse.Headers, name string) *string {
	value, ok := envelope.RawHeader(headers, name)
	if !ok {
		return nil
	}
	return &value
}

// visible is nil for a body with nothing to see.
func visible(body string) *string {
	if strings.TrimSpace(body) == "" {
		return nil
	}
	return &body
}

// htmlOf is the HTML view of a message, clean: its HTML parts as they are,
// its text parts converted, its images in place. hasHTML says that it has
// HTML of its own, and files are the parts that belong in it but are not, or
// not in every browser, to be seen there.
func htmlOf(msg *mailparse.Message, allowRemote bool) (body sanitize.Result, hasHTML bool, files []*mailparse.Part) {
	images := newImages()
	cids := make(map[string]string)
	for _, part := range msg.AllParts() {
		if id := contentID(part); id != "" {
			if address, ok := images.add(part); ok {
				cids[id] = address
			}
		}
	}
	var html strings.Builder
	left := maxBody
	for _, part := range msg.HTMLBody() {
		switch part.Kind() {
		case mailparse.KindHTML:
			hasHTML = true
			html.WriteString(readText(part, &left))
		case mailparse.KindText:
			html.WriteString(sanitize.TextToHTML(readText(part, &left)))
		case mailparse.KindBinary, mailparse.KindInlineBinary:
			address, ok := images.add(part)
			if ok {
				html.WriteString(`<p><img src="` + address + `" style="max-width:100%"></p>`)
			}
			if !ok || !shownEverywhere(contentTypeOf(part)) {
				files = append(files, part)
			}
		}
	}
	body = sanitize.Sanitize(html.String(), cids, allowRemote)
	body.HTML = images.place(body.HTML)
	return body, hasHTML, files
}

// textOf is the plain text view of a message.
func textOf(msg *mailparse.Message) string {
	var text strings.Builder
	left := maxBody
	for _, part := range msg.TextBody() {
		var piece string
		switch part.Kind() {
		case mailparse.KindText:
			piece = readText(part, &left)
		case mailparse.KindHTML:
			piece = sanitize.HTMLToText(readText(part, &left))
		}
		text.WriteString(piece)
		if piece != "" && !strings.HasSuffix(piece, "\n") {
			text.WriteByte('\n')
		}
	}
	return text.String()
}

// readText is the text of a part, as much as left allows.
func readText(part *mailparse.Part, left *int) string {
	text, _ := part.Text()
	return cut(text, part.Kind() == mailparse.KindHTML, left)
}

// cut is the start of a text that is worth at most left bytes, and takes
// them off left. In plain text the marks of quotes and links count for the
// tags they become: a few megabytes of ">" would make gigabytes of HTML.
// The data of images written into HTML counts for nothing, for it is not
// text and a photo has megabytes.
func cut(text string, html bool, left *int) string {
	const quote, link, image = 40, 60, ";base64,"
	for i := 0; i < len(text); {
		n, worth := 1, 1
		switch c := text[i]; {
		case html:
			if c == ';' && strings.HasPrefix(text[i:], image) {
				worth = len(image)
				n = worth + base64Len(text[i+worth:])
			}
		case c == '>':
			worth = quote
		case c == '@', c == ':' && strings.HasPrefix(text[i:], "://"):
			worth = link
		}
		if worth > *left {
			*left = 0
			for i > 0 && !utf8.RuneStart(text[i]) {
				i--
			}
			return text[:i]
		}
		*left -= worth
		i += n
	}
	return text
}

// base64Len is how many characters of base64 text begins with.
func base64Len(text string) int {
	for i := range len(text) {
		c := text[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=') {
			return i
		}
	}
	return len(text)
}

func contentID(part *mailparse.Part) string { return strings.Trim(part.ContentID(), "<>") }

func contentTypeOf(part *mailparse.Part) string {
	if ct := part.ContentType(); ct != nil {
		if ct.Subtype == "" {
			return ct.Type + "/octet-stream"
		}
		return ct.Type + "/" + ct.Subtype
	}
	switch part.Kind() {
	case mailparse.KindHTML:
		return "text/html"
	case mailparse.KindText:
		return "text/plain"
	case mailparse.KindMessage:
		return "message/rfc822"
	}
	return "application/octet-stream"
}

// extensions are for files that come without a name.
var extensions = map[string]string{
	"image/png":       "png",
	"image/jpeg":      "jpg",
	"image/jpg":       "jpg",
	"image/gif":       "gif",
	"image/webp":      "webp",
	"image/svg+xml":   "svg",
	"application/pdf": "pdf",
	"text/plain":      "txt",
	"text/html":       "html",
	"text/calendar":   "ics",
	"text/vcard":      "vcf",
	"text/x-vcard":    "vcf",
	"message/rfc822":  "eml",
	"application/zip": "zip",
}

// fileName names the attachment at index, for people: it has no slashes, but
// it is not checked against what a file system takes.
func fileName(part *mailparse.Part, index int) string {
	if name := strings.TrimSpace(replaceAny(part.FileName(), "/\\\x00")); name != "" {
		return name
	}
	if nested := part.Nested(); part.Kind() == mailparse.KindMessage && nested != nil {
		subject := strings.TrimSpace(replaceAny(nested.Headers().Subject(), `/\:*?"<>|`))
		if subject == "" {
			subject = "message"
		}
		return subject + ".eml"
	}
	extension, ok := extensions[contentTypeOf(part)]
	if !ok {
		extension = "bin"
	}
	return "attachment-" + strconv.Itoa(index+1) + "." + extension
}

// replaceAny writes "_" for each of these characters in s.
func replaceAny(s, chars string) string {
	return strings.Map(func(c rune) rune {
		if strings.ContainsRune(chars, c) {
			return '_'
		}
		return c
	}, s)
}

// File is one part of a message, decoded.
type File struct {
	Name        string
	ContentType string
	Data        []byte
}

// numberOf is the place of a part among the attachments, for the name of one
// that has none.
func numberOf(msg *mailparse.Message, part *mailparse.Part) int {
	return max(slices.Index(msg.Attachments(), part), 0)
}

// ExtractPart is a part for download, by the Part of its AttachmentInfo. An
// attached message is the original .eml. Data may share memory with raw.
func ExtractPart(raw []byte, id string) (*File, error) {
	msg, err := read(raw)
	if err != nil {
		return nil, err
	}
	n, err := strconv.ParseUint(id, 10, 32)
	if err != nil {
		return nil, apperr.NewInvalid("Invalid attachment.")
	}
	part := msg.Part(int(n))
	if part == nil {
		return nil, apperr.NewNotFound("The attachment no longer exists.")
	}
	return &File{Name: fileName(part, numberOf(msg, part)), ContentType: contentTypeOf(part), Data: part.Decoded()}, nil
}

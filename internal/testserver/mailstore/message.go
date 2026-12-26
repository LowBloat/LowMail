package mailstore

import (
	"strings"
	"sync"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// MessageData is a message as it came in, with what FETCH, SEARCH and SORT
// need from it again and again. It never changes, so that connections can
// share it; what is computed from the message is computed on first use.
type MessageData struct {
	// Raw is the message. Do not change it.
	Raw []byte

	metaOnce sync.Once
	meta     Meta
	textOnce sync.Once
	text     string
}

// NewMessageData takes over raw: the caller must not change it any more.
func NewMessageData(raw []byte) *MessageData { return &MessageData{Raw: raw} }

// SentDate is what the Date field says.
type SentDate struct {
	// Unix is the time in seconds since the epoch.
	Unix int64
	// Day is the date in the time zone of the field.
	Day wire.Date
}

// Meta is what the header fields and the structure of a message give.
type Meta struct {
	HeaderLen int
	// Envelope, BodyStructure and Body are the values of the FETCH items of
	// these names, as they go over the wire.
	Envelope, BodyStructure, Body []byte
	// Sent is nil without a Date field that makes sense.
	Sent *SentDate
	// Decoded values, for SEARCH.
	Subject, From, To, Cc, Bcc string
	// Sort keys of RFC 5256, in lower case: the part before the "@" of the
	// first address, and the subject without "Re:" and the like.
	SortFrom, SortTo, SortCc, BaseSubject string
}

// Meta has the derived data of the message. It is shared: only read it.
func (d *MessageData) Meta() *Meta {
	d.metaOnce.Do(func() { d.meta = computeMeta(d.Raw) })
	return &d.meta
}

// Header is the header with the blank line that ends it.
func (d *MessageData) Header() []byte { return d.Raw[:d.Meta().HeaderLen] }

// Text is everything after the header.
func (d *MessageData) Text() []byte { return d.Raw[d.Meta().HeaderLen:] }

// BodyText is the text of all text parts, those of attached messages
// included: decoded, in lower case and without the markup of HTML.
func (d *MessageData) BodyText() string {
	d.textOnce.Do(func() {
		msg, ok := mailparse.Parse(d.Raw)
		if !ok {
			d.text = Lower(wire.Text(d.Text()))
			return
		}
		var out strings.Builder
		for _, part := range msg.AllParts() {
			text, ok := part.Text()
			if !ok {
				continue
			}
			if part.Kind() == mailparse.KindHTML {
				text = mailparse.HTMLToText(text)
			}
			out.WriteString(text)
			out.WriteByte('\n')
		}
		d.text = Lower(out.String())
	})
	return d.text
}

// Lower makes text lower case for a search that ignores the letter case. Both
// the text and what is searched in it have to go through it: strings.ToLower
// gives other results for some letters (İ, Σ at the end of a word).
func Lower(text string) string { return cases.Lower(language.Und).String(text) }

func computeMeta(raw []byte) Meta {
	meta := Meta{HeaderLen: HeaderEnd(raw)}
	meta.Envelope = appendEnvelope(nil, raw[:meta.HeaderLen])
	msg, ok := mailparse.Parse(raw)
	if !ok {
		meta.BodyStructure = appendFallbackStructure(nil, len(raw)-meta.HeaderLen)
		meta.Body = meta.BodyStructure
		return meta
	}
	meta.BodyStructure = appendBodyStructure(nil, msg.Root(), true)
	meta.Body = appendBodyStructure(nil, msg.Root(), false)

	headers := msg.Headers()
	meta.Subject = headers.Subject()
	meta.BaseSubject = Lower(mailparse.ThreadName(meta.Subject))
	meta.From, meta.SortFrom = searchAndSortKey(headers.From())
	meta.To, meta.SortTo = searchAndSortKey(headers.To())
	meta.Cc, meta.SortCc = searchAndSortKey(headers.Cc())
	meta.Bcc, _ = searchAndSortKey(headers.Bcc())
	if date, ok := headers.Date(); ok && date.Valid() {
		if day, ok := wire.NewDate(date.Year, time.Month(date.Month), date.Day); ok {
			meta.Sent = &SentDate{Unix: date.UnixMilli() / 1000, Day: day}
		}
	}
	return meta
}

// searchAndSortKey is the list as text, `Name <address>, <address>`, and the
// local part of its first address.
func searchAndSortKey(list mailparse.AddressList) (text, sortKey string) {
	mailboxes := list.Mailboxes()
	if len(mailboxes) == 0 {
		return "", ""
	}
	var out strings.Builder
	for i, m := range mailboxes {
		if i > 0 {
			out.WriteString(", ")
		}
		if m.Name != "" {
			out.WriteString(m.Name)
			out.WriteByte(' ')
		}
		out.WriteString("<" + m.Address + ">")
	}
	local, _, _ := strings.Cut(mailboxes[0].Address, "@")
	return out.String(), Lower(local)
}

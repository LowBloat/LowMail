// Package envelope reads what a message list shows from the header fields of
// a message, without the reader for whole messages.
package envelope

import (
	"strings"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
)

// Fetched is what the server tells about a message next to its header
// fields.
type Fetched struct {
	Folder string
	UID    uint32
	Size   uint32
	// InternalDate is when the message arrived, in milliseconds since the
	// epoch: it stands in for a missing Date field.
	InternalDate   *int64
	Flags          model.Flags
	HasAttachments bool
}

// SummaryFromHeaders is a list row from the header fields fetched with the
// list. Without any field it has only what the server told.
func SummaryFromHeaders(header []byte, fetched Fetched) model.MessageSummary {
	var headers mailparse.Headers
	if message, ok := mailparse.ParseHeaders(header); ok {
		headers = message.Headers()
	}
	s := Summary(headers)
	s.UID = fetched.UID
	s.Folder = fetched.Folder
	s.Size = fetched.Size
	s.Flags = fetched.Flags
	s.HasAttachments = fetched.HasAttachments
	if _, ok := headers.Date(); !ok && fetched.InternalDate != nil {
		s.Date = *fetched.InternalDate
	}
	return s
}

// Summary is the part of a list row that the header fields give: UID,
// Folder, Size, Flags and HasAttachments are left for the caller. Date is 0
// when the message has none.
func Summary(headers mailparse.Headers) model.MessageSummary {
	s := model.MessageSummary{
		MessageID:       model.Text(headers.MessageID()),
		Subject:         Unfold(headers.Subject()),
		From:            Addresses(headers.From()),
		To:              Addresses(headers.To()),
		Cc:              Addresses(headers.Cc()),
		Priority:        priority(headers),
		References:      trimIDs(headers.References()),
		ListUnsubscribe: headers.Has("List-Unsubscribe"),
	}
	if date, ok := headers.Date(); ok {
		s.Date = date.UnixMilli()
	}
	if ids := trimIDs(headers.InReplyTo()); len(ids) > 0 {
		s.InReplyTo = &ids[0]
	}
	return s
}

func trimIDs(ids []string) []string {
	for i, id := range ids {
		ids[i] = strings.Trim(id, "<>")
	}
	return ids
}

func priority(headers mailparse.Headers) model.Priority {
	if value, ok := RawHeader(headers, "X-Priority"); ok && value != "" {
		switch value[0] {
		case '1', '2':
			return model.PriorityHigh
		case '4', '5':
			return model.PriorityLow
		}
	}
	for _, name := range []string{"Importance", "Priority"} {
		value, _ := RawHeader(headers, name)
		value = strings.Map(lowerASCII, value)
		// "non-urgent" is a value of RFC 2156, and has "urgent" in it.
		if strings.Contains(value, "low") || strings.Contains(value, "non-urgent") {
			return model.PriorityLow
		}
		if strings.Contains(value, "high") || strings.Contains(value, "urgent") {
			return model.PriorityHigh
		}
	}
	return model.PriorityNormal
}

func lowerASCII(c rune) rune {
	if c >= 'A' && c <= 'Z' {
		return c | 0x20
	}
	return c
}

// RawHeader is the value of a field as it is written, in one line, without
// decoding it; false when the field is missing. When it is repeated the last
// one counts.
func RawHeader(headers mailparse.Headers, name string) (string, bool) {
	h, ok := headers.Get(name)
	if !ok {
		return "", false
	}
	return Unfold(h.Raw()), true
}

// Unfold joins the lines of a value with single spaces.
func Unfold(value string) string {
	if !strings.ContainsAny(value, "\r\n") {
		return strings.TrimSpace(value)
	}
	lines := strings.FieldsFunc(value, func(c rune) bool { return c == '\r' || c == '\n' })
	kept := lines[:0]
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, " ")
}

// DisplayValue is the value of a field for people to read: text decoded,
// addresses as FormatAddress writes them, and all else as RawHeader.
func DisplayValue(h mailparse.Header) string {
	switch h.Form() {
	case mailparse.FormText:
		return Unfold(h.Text())
	case mailparse.FormAddresses:
		if list := h.Addresses(); len(list) > 0 {
			var texts []string
			for _, a := range Addresses(list) {
				texts = append(texts, FormatAddress(a))
			}
			return strings.Join(texts, ", ")
		}
	}
	return Unfold(h.Raw())
}

// Subject is the subject of a raw message, for naming downloads.
func Subject(raw []byte) string {
	message, ok := mailparse.ParseHeaders(raw)
	if !ok {
		return ""
	}
	return Unfold(message.Headers().Subject())
}

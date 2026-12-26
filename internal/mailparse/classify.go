package mailparse

import "strings"

type mimeType uint8

const (
	mimeOther mimeType = iota
	mimeMixed
	mimeAlternative
	mimeRelated
	mimeDigest
	mimePlain
	mimeHTML
	// mimeText is text that is no message body (text/calendar...).
	mimeText
	// mimeMedia is an image, sound or video.
	mimeMedia
	mimeMessage
)

// mimeClass is what the Content-Type of a part means for the structure of
// the message.
type mimeClass struct {
	mime      mimeType
	multipart bool
	text      bool
	// inline is set for what a mail reader can show in the text.
	inline bool
}

func classify(ct *ContentType, parent mimeType) mimeClass {
	if ct == nil {
		if parent == mimeDigest {
			return mimeClass{mime: mimeMessage}
		}
		return mimeClass{mime: mimePlain, text: true, inline: true}
	}
	switch ct.Type {
	case "multipart":
		c := mimeClass{multipart: true}
		switch ct.Subtype {
		case "mixed":
			c.mime = mimeMixed
		case "alternative":
			c.mime = mimeAlternative
		case "related":
			c.mime = mimeRelated
		case "digest":
			c.mime = mimeDigest
		}
		return c
	case "text":
		switch ct.Subtype {
		case "plain":
			return mimeClass{mime: mimePlain, text: true, inline: true}
		case "html":
			return mimeClass{mime: mimeHTML, text: true, inline: true}
		}
		return mimeClass{mime: mimeText, text: true}
	case "image", "audio", "video":
		return mimeClass{mime: mimeMedia, inline: true}
	case "message":
		if ct.Subtype == "rfc822" || ct.Subtype == "global" {
			return mimeClass{mime: mimeMessage}
		}
	}
	return mimeClass{}
}

// brokenMultipart is the class of a multipart whose parts cannot be found:
// its body is offered as text.
var brokenMultipart = mimeClass{mime: mimeText, text: true}

func (c mimeClass) isTextBody() bool { return c.mime == mimePlain || c.mime == mimeHTML }

func (c mimeClass) kind() Kind {
	switch {
	case c.multipart:
		return KindMultipart
	case c.mime == mimeHTML:
		return KindHTML
	case c.text:
		return KindText
	}
	return KindBinary
}

type dispositionType uint8

const (
	noDisposition dispositionType = iota
	dispositionInline
	dispositionAttachment
	otherDisposition
)

func dispositionOf(d *ContentType) dispositionType {
	switch {
	case d == nil:
		return noDisposition
	case strings.EqualFold(d.Type, "inline"):
		return dispositionInline
	case strings.EqualFold(d.Type, "attachment"):
		return dispositionAttachment
	}
	return otherDisposition
}

type leaf struct {
	class       mimeClass
	disposition dispositionType
	// named is set for a text body with a file name.
	named bool
}

// container is the state of the message or multipart whose parts are being
// sorted into the bodies and the attachments, by the algorithm of RFC 8621
// section 4.1.4.
type container struct {
	mime          mimeType
	inAlternative bool
	parts         int
	// textCount and htmlCount are how long the bodies of the message were
	// when a multipart started.
	textCount, htmlCount int
	needText, needHTML   bool
}

func messageContainer() container {
	return container{mime: mimeMessage, needText: true, needHTML: true}
}

func (c *container) multipart(mime mimeType, m *Message) container {
	return container{
		mime:          mime,
		inAlternative: c.inAlternative || mime == mimeAlternative,
		textCount:     m.textCount,
		htmlCount:     m.htmlCount,
		needText:      c.needText,
		needHTML:      c.needHTML,
	}
}

// place says what the part that was counted last is and in which lists it
// goes.
func (c *container) place(l leaf) (Kind, roles) {
	kind := l.class.kind()
	if kind == KindBinary && (l.disposition == dispositionInline ||
		l.disposition == noDisposition && c.mime == mimeRelated && c.parts > 1) {
		kind = KindInlineBinary
	}
	return kind, c.lists(l)
}

func (c *container) lists(l leaf) roles {
	first := c.parts == 1
	media := l.class.mime == mimeMedia
	inline := l.class.inline && l.disposition != dispositionAttachment &&
		(first || c.mime != mimeRelated && (media || !l.named))
	if !inline {
		return roleAttachment
	}
	if c.mime == mimeAlternative {
		switch {
		case l.class.mime == mimePlain:
			return rolesIf(c.needText, false)
		case l.class.mime == mimeHTML:
			return rolesIf(false, c.needHTML)
		}
		return roleAttachment
	}
	if c.inAlternative {
		switch l.class.mime {
		case mimePlain:
			c.needHTML = false
		case mimeHTML:
			c.needText = false
		}
	}
	add := rolesIf(c.needText, c.needHTML)
	if media && add != roleText|roleHTML {
		add |= roleAttachment
	}
	return add
}

func rolesIf(text, html bool) roles {
	var r roles
	if text {
		r |= roleText
	}
	if html {
		r |= roleHTML
	}
	return r
}

// sharesAlternative says that the container is a multipart/alternative that
// stands for both bodies.
func (c *container) sharesAlternative() bool {
	return c.mime == mimeAlternative && c.needText && c.needHTML
}

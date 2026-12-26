package seed

import (
	"encoding/base64"
	"fmt"
	"mime/quotedprintable"
	"strings"
)

// The functions here write MIME by hand, so that the test server does not
// depend on the code it is there to test.

// crlf writes the line breaks as CRLF.
func crlf(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// encodedWords writes text as RFC 2047 encoded words of at most 75
// characters, one on each line.
func encodedWords(text string) string {
	const start, end = "=?UTF-8?Q?", "?="
	var words []string
	var word string
	for _, char := range text {
		var encoded string
		for _, b := range []byte(string(char)) {
			switch {
			case b == ' ':
				encoded += "_"
			case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9', strings.IndexByte(".,-!*+/", b) >= 0:
				encoded += string(rune(b))
			default:
				encoded += fmt.Sprintf("=%02X", b)
			}
		}
		if len(start)+len(word)+len(encoded)+len(end) > 75 {
			words = append(words, start+word+end)
			word = ""
		}
		word += encoded
	}
	if word != "" {
		words = append(words, start+word+end)
	}
	return strings.Join(words, "\r\n ")
}

// subjectField folds an ASCII subject at its spaces and encodes any other.
func subjectField(subject string) string {
	const name = "Subject:"
	if !isASCII(subject) {
		return name + " " + encodedWords(subject) + "\r\n"
	}
	out, line := name, len(name)
	for word := range strings.SplitSeq(subject, " ") {
		if line+1+len(word) > 76 && line > len(name) {
			out += "\r\n"
			line = 0
		}
		out += " " + word
		line += 1 + len(word)
	}
	return out + "\r\n"
}

// addr is "Name <email>", with the name quoted or encoded if it has to be.
func addr(name, email string) string {
	switch {
	case name == "":
		return email
	case !isASCII(name):
		name = encodedWords(name)
	case strings.ContainsAny(name, `,.;:@<>()[]"`):
		name = `"` + strings.ReplaceAll(name, `"`, `\"`) + `"`
	}
	return name + " <" + email + ">"
}

func quotedPrintable(text string) string {
	var out strings.Builder
	w := quotedprintable.NewWriter(&out)
	// A strings.Builder takes everything.
	_, _ = w.Write([]byte(text))
	_ = w.Close()
	return out.String()
}

func base64Lines(data string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(data))
	var lines []string
	for len(encoded) > 76 {
		lines = append(lines, encoded[:76])
		encoded = encoded[76:]
	}
	return strings.Join(append(lines, encoded), "\r\n")
}

// A part is a string from its field Content-Type on, without a line break at
// the end. The body of a message is one too.

// text8Bit is a text in UTF-8 as it is.
func text8Bit(text string) string {
	return "Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n" + crlf(text)
}

func textQP(text string) string {
	return "Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" + quotedPrintable(text)
}

func html(page string) string {
	return "Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" + quotedPrintable(page)
}

func attachment(contentType, filename, data string) string {
	return file(contentType, "attachment", filename, "", data)
}

// file is a part with a name. extra are more header fields.
func file(contentType, disposition, filename, extra, data string) string {
	return "Content-Type: " + contentType + `; name="` + filename + "\"\r\n" +
		"Content-Disposition: " + disposition + `; filename="` + filename + "\"\r\n" +
		extra +
		"Content-Transfer-Encoding: base64\r\n\r\n" + base64Lines(data)
}

func multipart(subtype, boundary string, parts ...string) string {
	out := "Content-Type: multipart/" + subtype + `; boundary="` + boundary + "\"\r\n\r\nThis is a multi-part message in MIME format.\r\n"
	for _, part := range parts {
		out += "\r\n--" + boundary + "\r\n" + part
	}
	return out + "\r\n--" + boundary + "--\r\n"
}

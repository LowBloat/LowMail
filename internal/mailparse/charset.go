package mailparse

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/ianaindex"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

// decodeCharset converts text in the charset with this label to UTF-8. What
// cannot be converted becomes U+FFFD. Text without a label, or with one that
// is not known, is read as UTF-8.
func decodeCharset(label string, text []byte) string {
	decode := lookupCharset(label)
	if decode == nil {
		return lossy(text)
	}
	return decode(text)
}

// mailCharsets are labels seen in mail that are not in the list the web has,
// or that mean something else here. They are in lower case, with "-" for
// "_".
var mailCharsets = func() map[string]func([]byte) string {
	table := map[string]func([]byte) string{}
	add := func(decode func([]byte) string, labels ...string) {
		for _, label := range labels {
			table[label] = decode
		}
	}
	add(decodeUTF7, "utf-7", "csutf7", "unicode-1-1-utf-7")
	add(decodeUTF16, "utf-16", "csutf16", "unicode", "csunicode", "unicodefeff", "ucs-2", "iso-10646-ucs-2")
	add(decodeUTF16LE, "utf-16le", "csutf16le")
	add(decodeUTF16BE, "utf-16be", "csutf16be", "unicodefffe")
	add(decoder(charmap.Windows1252), "ansi-x3.4-1968", "cp819", "ibm819")
	add(decoder(charmap.CodePage850), "ibm850", "cp850", "850", "cspc850multilingual")
	add(decoder(charmap.ISO8859_7), "elot-928", "sun-eu-greek")
	add(decoder(charmap.ISO8859_15), "latin-9", "l9")
	add(decoder(charmap.ISO8859_16), "latin10", "l10", "csiso885916")
	add(decoder(charmap.Windows874), "cstis620")
	add(decoder(charmap.Macintosh), "mac")
	add(decoder(japanese.ShiftJIS), "cp932", "ms932", "ms-kanji")
	add(decoder(japanese.EUCJP), "extended-unix-code-packed-format-for-japanese")
	add(decoder(korean.EUCKR), "cp949", "uhc", "x-windows-949", "ks-c-5601-1987", "ks-c-5601-1989", "ksc-5601")
	// GB18030 has all of GB 2312 and GBK, and what is sent with those names
	// often needs it.
	add(decoder(simplifiedchinese.GB18030), "gb2312", "gb-2312", "gb-2312-80", "csgb2312", "chinese",
		"gbk", "x-gbk", "cp936", "ms936", "windows-936")
	add(decoder(simplifiedchinese.HZGB2312), "hz-gb-2312")
	// The web hides these from pages; a message is better shown as it is.
	add(nil, "replacement", "x-user-defined", "iso-2022-kr", "csiso2022kr", "iso-2022-cn", "iso-2022-cn-ext")
	return table
}()

// lookupCharset finds the decoder for a label, nil for UTF-8 and for what is
// not known.
func lookupCharset(label string) func([]byte) string {
	label = strings.ToLower(strings.TrimSpace(label))
	if label == "" || label == "utf-8" || len(label) > 64 {
		return nil
	}
	dashed := strings.ReplaceAll(label, "_", "-")
	if strings.HasPrefix(dashed, "iso-8859-") {
		// "ISO_8859-1:1987" is the name in the register of IANA.
		dashed, _, _ = strings.Cut(dashed, ":")
	}
	if decode, ok := mailCharsets[dashed]; ok {
		return decode
	}
	if e, err := htmlindex.Get(label); err == nil {
		return decoder(e)
	}
	if e, err := htmlindex.Get(dashed); err == nil {
		return decoder(e)
	}
	for _, name := range []string{label, dashed} {
		if e, err := ianaindex.IANA.Encoding(name); err == nil && e != nil {
			return decoder(e)
		}
	}
	return nil
}

func decoder(e encoding.Encoding) func([]byte) string {
	if e == unicode.UTF8 {
		return nil
	}
	if table, ok := e.(*charmap.Charmap); ok {
		return func(text []byte) string { return fromTable(table, text) }
	}
	return func(text []byte) string {
		out, _ := e.NewDecoder().Bytes(text)
		return string(out)
	}
}

// fromTable decodes a charset with one byte for each character. The bytes of
// the C1 controls are those where the charset has nothing there, as in
// browsers; x/text has them so in some of its tables only.
func fromTable(table *charmap.Charmap, text []byte) string {
	var out strings.Builder
	out.Grow(len(text) + len(text)/8)
	for _, b := range text {
		c := table.DecodeByte(b)
		if c == utf8.RuneError && b >= 0x80 && b < 0xa0 {
			c = rune(b)
		}
		out.WriteRune(c)
	}
	return out.String()
}

// decodeUTF8 is UTF-8 with U+FFFD for each sequence that is not valid,
// whatever its length, as browsers do it.
func decodeUTF8(text []byte) string {
	out, _ := unicode.UTF8.NewDecoder().Bytes(text)
	return string(out)
}

func decodeUTF16(text []byte) string {
	if len(text) >= 2 && text[0] == 0xfe && text[1] == 0xff {
		return decodeUTF16BE(text[2:])
	}
	if len(text) >= 2 && text[0] == 0xff && text[1] == 0xfe {
		text = text[2:]
	}
	return decodeUTF16LE(text)
}

func decodeUTF16LE(text []byte) string { return fromUTF16(text, 0) }

func decodeUTF16BE(text []byte) string { return fromUTF16(text, 1) }

// fromUTF16 decodes UTF-16; low is where the low byte of each unit is.
func fromUTF16(text []byte, low int) string {
	units := make([]uint16, 0, len(text)/2+1)
	for i := 0; i+1 < len(text); i += 2 {
		units = append(units, uint16(text[i+1-low])<<8|uint16(text[i+low]))
	}
	// Half a unit at the end is one more error, or part of the one that half
	// a surrogate pair already is.
	if n := len(units); len(text)%2 != 0 && (n == 0 || units[n-1]&0xfc00 != 0xd800) {
		units = append(units, utf8.RuneError)
	}
	return string(utf16.Decode(units))
}

// decodeUTF7 decodes RFC 2152, which x/text does not have. Text that ends
// inside of a base64 run loses that run.
func decodeUTF7(text []byte) string {
	out := make([]rune, 0, len(text))
	for i := 0; i < len(text); i++ {
		if text[i] != '+' {
			out = append(out, rune(text[i]))
			continue
		}
		start := i + 1
		for i = start; i < len(text) && base64Values[text[i]] < 64; i++ {
		}
		if i == len(text) {
			break
		}
		run, _ := decodeBase64(text[start:i], false)
		switch {
		case len(run) >= 2:
			run = run[:len(run)/2*2]
			out = append(out, []rune(decodeUTF16BE(run))...)
		case i > start:
			out = append(out, utf8.RuneError)
		default:
			// "+-" is a plus sign.
			out = append(out, '+')
		}
		if text[i] != '-' {
			out = append(out, rune(text[i]))
		}
	}
	return string(out)
}

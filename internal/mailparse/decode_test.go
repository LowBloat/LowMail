package mailparse

import (
	"encoding/base64"
	"math/rand/v2"
	"mime/quotedprintable"
	"strings"
	"testing"
)

func TestDecodeBase64(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"SGVsbG8=":               "Hello",
		"SGVsbG8":                "Hello",
		"SGVs\r\nbG8=\r\n":       "Hello",
		" S G V s b G 8 = ":      "Hello",
		"SGVsbG8=SGVsbG8=":       "HelloHello",
		"SGk=\r\nSGk=\r\n":       "HiHi",
		"SGVsbG8=\r\n-- \r\nads": "Hello" + "i\xdb",
		"S*G!V\x00s\xffbG8=":     "Hello",
		"A":                      "",
		"====":                   "",
		"SGVsbA==":               "Hell",
	} {
		if got := string(EncodingBase64.Decode([]byte(in))); got != want {
			t.Errorf("base64 %q = %q, want %q", in, got, want)
		}
		if got := EncodingBase64.decodedLen([]byte(in)); got != len(want) {
			t.Errorf("base64 %q: length %d, want %d", in, got, len(want))
		}
	}
}

func TestDecodeQuotedPrintable(t *testing.T) {
	for in, want := range map[string]string{
		"":                      "",
		"plain":                 "plain",
		"caf=C3=A9 =c3=a9":      "café é",
		"soft=\r\nbreak":        "softbreak",
		"soft=  \t\r\nbreak":    "softbreak",
		"soft=\nbreak":          "softbreak",
		"at the end=":           "at the end",
		"at the end=  ":         "at the end",
		"trailing  \r\nblanks ": "trailing\r\nblanks",
		"kept=20\r\nblank=09":   "kept \r\nblank\t",
		"a\r\nb\nc":             "a\r\nb\nc",
		"broken =zz =4":         "broken =zz =4",
		"a=b c":                 "a=b c",
		"1+1=2":                 "1+1=2",
	} {
		if got := string(EncodingQuotedPrintable.Decode([]byte(in))); got != want {
			t.Errorf("quoted-printable %q = %q, want %q", in, got, want)
		}
	}
}

func TestDecodeRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for size := range 200 {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(rng.Uint32())
		}
		encoded := base64.StdEncoding.EncodeToString(data)
		for i := 76; i < len(encoded); i += 78 {
			encoded = encoded[:i] + "\r\n" + encoded[i:]
		}
		if got := EncodingBase64.Decode([]byte(encoded)); string(got) != string(data) {
			t.Fatalf("base64 of %d bytes", size)
		}
		var qp strings.Builder
		w := quotedprintable.NewWriter(&qp)
		w.Binary = true
		w.Write(data)
		w.Close()
		if got := EncodingQuotedPrintable.Decode([]byte(qp.String())); string(got) != string(data) {
			t.Fatalf("quoted-printable of %q\n got %q", data, got)
		}
	}
}

func TestParseEncoding(t *testing.T) {
	for value, want := range map[string]Encoding{
		" base64\r\n":       EncodingBase64,
		"BASE64 (by hand)":  EncodingBase64,
		" Quoted-Printable": EncodingQuotedPrintable,
		"7bit":              EncodingNone,
		"8bit":              EncodingNone,
		"binary":            EncodingNone,
		"":                  EncodingNone,
		"x-uuencode":        EncodingNone,
		"\"base64\"":        EncodingNone,
	} {
		if got := parseEncoding([]byte(value)); got != want {
			t.Errorf("parseEncoding(%q) = %d, want %d", value, got, want)
		}
	}
	if got := string(EncodingNone.Decode([]byte("a=41 "))); got != "a=41 " {
		t.Errorf("got %q", got)
	}
}

func TestDecodeCharset(t *testing.T) {
	for _, tt := range []struct{ label, text, want string }{
		{"", "é", "é"},
		{"utf-8", "é\xff", "é\uFFFD"},
		{"UTF8", "\xef\xbb\xbfa", "\uFEFFa"},
		{"unknown-8bit", "é\xe9", "é\uFFFD"},
		{"us-ascii", "a\xe9", "aé"},
		{"iso-8859-1", "\xe9\x93x\x94", "é“x”"},
		{" ISO_8859-1 ", "\xe9", "é"},
		{"ISO_8859-1:1987", "\xe9", "é"},
		{"iso-8859-2", "\xb1\x85", "ą\u0085"},
		{"iso-8859-15", "\xa4", "€"},
		{"windows-1252", "\x80\x81", "€\u0081"},
		{"cp1252", "\x80", "€"},
		{"windows_1251", "\xcf\xf0", "Пр"},
		{"koi8-r", "\xf0\xd2", "Пр"},
		{"ibm850", "\x82", "é"},
		{"cp437", "\x82", "é"},
		{"macintosh", "\x8e", "é"},
		{"tis-620", "\xa1", "ก"},
		{"gb2312", "\xc4\xe3\xba\xc3", "你好"},
		{"gb18030", "\x81\x30\x84\x35", "£"},
		{"big5", "\xa7\x41", "你"},
		{"shift_jis", "\x93\xfa\x96\x7b", "日本"},
		{"euc-jp", "\xc6\xfc\xcb\xdc", "日本"},
		{"iso-2022-jp", "\x1b$BF|K\\\x1b(B", "日本"},
		{"euc-kr", "\xc7\xd1", "한"},
		{"ks_c_5601-1987", "\xc7\xd1", "한"},
		{"hz-gb-2312", "~{Dc:C~}", "你好"},
		{"replacement", "é", "é"},
		{"utf-16", "\xfe\xff\x00a\x20\xac", "a€"},
		{"utf-16", "\xff\xfea\x00\xac\x20", "a€"},
		{"utf-16", "a\x00", "a"},
		{"utf-16be", "\xd8\x3d\xde\x00", "😀"},
		{"utf-16le", "\x3d\xd8", "\uFFFD"},
		{"utf-16le", "a\x00b", "a\uFFFD"},
		{"utf-7", "Fr+APY-sche", "Frösche"},
		{"utf-7", "+AOk- +AOk +-", "é é +"},
		{"UTF-7", "+2D3eAA-!", "😀!"},
		{"utf-7", "+A-", "\uFFFD"},
		{"utf-7", "cut +AO", "cut "},
		{strings.Repeat("x", 10_000), "é", "é"},
	} {
		if got := decodeCharset(tt.label, []byte(tt.text)); got != tt.want {
			t.Errorf("decodeCharset(%.20q, %q) = %+q, want %+q", tt.label, tt.text, got, tt.want)
		}
	}
}

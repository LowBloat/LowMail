package imap

import (
	"reflect"
	"testing"

	"github.com/LowBloat/LowMail/internal/model"
)

func TestFlagsOf(t *testing.T) {
	names := []string{
		`\Seen`, `\ANSWERED`, `\Flagged`, `\Deleted`, `\Draft`, `\Recent`, `\X-Unknown`, "$Forwarded", "Junk", "$NotJunk", "NonJunk", "NotJunk",
		"$label_Work", "OIB-Seen-[Gmail]/All", "$\u212Aeyword", "",
	}
	want := model.Flags{
		Seen: true, Answered: true, Flagged: true, Deleted: true, Draft: true, Forwarded: true, Junk: true,
		Keywords: []string{"$label_Work", "OIB-Seen-[Gmail]/All", "$\u212Aeyword"},
	}
	if got := flagsOf(names); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	if got := flagsOf([]string{"$JUNK"}); !got.Junk {
		t.Error("$JUNK")
	}
	// The long s is no s.
	if got := flagsOf([]string{"\\\u017Feen"}); got.Seen {
		t.Error("long s")
	}
}

const (
	textPart = `("text" "plain" ("charset" "utf-8") NIL NIL "7bit" 5 1 NIL NIL NIL NIL)`
	htmlPart = `("text" "html" ("charset" "utf-8") NIL NIL "quoted-printable" 50 7 NIL ("INLINE" NIL) NIL)`
	pdfPart  = `("application" "pdf" ("name" "a.pdf") NIL NIL "base64" 38838 NIL ("attachment" ("filename" "a.pdf")) NIL NIL)`
	logoPart = `("image" "gif" ("name" "l.gif") "<l@x>" NIL "base64" 64 NIL ("inline" ("filename" "l.gif")) NIL NIL)`
)

func TestHasAttachments(t *testing.T) {
	cases := []struct {
		name, structure string
		want            bool
	}{
		{"plain text", textPart, false},
		{"text sent as a file, alone", `("text" "csv" NIL NIL NIL "7bit" 5 1 NIL ("attachment" ("filename" "a.csv")) NIL NIL)`, false},
		{"alternative", `(` + textPart + htmlPart + ` "alternative" ("boundary" "x") NIL NIL NIL)`, false},
		{"a file", `(` + textPart + pdfPart + ` "mixed" ("boundary" "x") NIL NIL NIL)`, true},
		{"only a file", pdfPart, true},
		{"file without a disposition", `(` + textPart + `("application" "pdf" ("name" "a.pdf") NIL NIL "base64" 5 NIL NIL NIL NIL) "mixed")`, true},
		{"text file", `(` + textPart + `("text" "csv" NIL NIL NIL "7bit" 5 1 NIL ("attachment" NIL) NIL NIL) "mixed")`, true},
		{"text with a file name", `(` + textPart + `("text" "x-log" NIL NIL NIL "7bit" 5 1 NIL ("inline" ("FILENAME" "a.log")) NIL NIL) "mixed")`, true},
		{"footer of a mailing list", `(` + textPart + textPart + ` "mixed" ("boundary" "x") NIL NIL NIL)`, false},
		{"image in the text, Outlook", `((` + textPart + htmlPart + ` "ALTERNATIVE" ("BOUNDARY" "2__") NIL NIL)` + logoPart +
			` "RELATED" ("BOUNDARY" "1__") NIL NIL)`, false},
		{"image in the text and a file, Lotus Notes", `(((` + textPart + htmlPart + ` "ALTERNATIVE" ("BOUNDARY" "2__") NIL NIL)` + logoPart +
			` "RELATED" ("BOUNDARY" "1__") NIL NIL)` + pdfPart + ` "MIXED" ("BOUNDARY" "0__") NIL NIL)`, true},
		{"image in the text, without a disposition", `(` + htmlPart +
			`("image" "png" NIL "<i@x>" NIL "base64" 64 NIL NIL NIL NIL) "related" NIL NIL NIL NIL)`, false},
		{"image in the text, without an id", `(` + htmlPart + `("image" "png" NIL NIL NIL "base64" 64 NIL ("inline" NIL) NIL NIL) "related")`, false},
		{"file in a related", `(` + htmlPart + `("application" "zip" NIL NIL NIL "base64" 64 NIL NIL NIL NIL) "related")`, true},
		{"alternative within a related", `(` + htmlPart + `(` + textPart + logoPart + ` "alternative") "related")`, false},
		{"image with an id next to the text, Apple Mail", `(` + textPart + logoPart + ` "mixed")`, false},
		{"image with an empty id", `(` + textPart + `("image" "gif" NIL "" NIL "base64" 64 NIL ("inline" NIL) NIL NIL) "mixed")`, true},
		{"message", `(` + textPart + `("message" "rfc822" NIL NIL NIL "7bit" 500 ("d" "s" NIL NIL NIL NIL NIL NIL NIL "<i>") ` + textPart +
			` 12 NIL NIL NIL NIL) "mixed")`, true},
		{"message without its structure", `("MESSAGE" "RFC822" NIL NIL NIL "7bit" 500 NIL NIL NIL NIL)`, true},
		{"delivery report", `(` + textPart + `("message" "delivery-status" NIL NIL NIL "7bit" 50 NIL NIL NIL NIL) "report" ("report-type" "delivery-status"))`, true},
		{"signed", `(` + textPart + `("application" "pgp-signature" ("name" "signature.asc") NIL NIL "7bit" 50 NIL NIL NIL NIL) "signed")`, false},
		{"signed, with a file", `((` + textPart + pdfPart + ` "mixed")("application" "pgp-signature" NIL NIL NIL "7bit" 50) "SIGNED")`, true},
		{"encrypted", `(("application" "pgp-encrypted" NIL NIL NIL "7bit" 5)("application" "octet-stream" NIL NIL NIL "7bit" 50 NIL ("inline" ("filename" "e.asc"))) "encrypted")`, false},
		{"no encoding, iCloud", `(("text" "plain" ("CHARSET" "UTF-8") NIL NIL NIL 1694 51 NIL NIL NIL NIL)("text" "html" ("CHARSET" "UTF-8") NIL NIL "quoted-printable" 5750 77 NIL NIL NIL NIL) "alternative" ("BOUNDARY" "94eb") NIL NIL NIL)`, false},
		{"no extension data, Courier", `(("TEXT" "PLAIN" ("CHARSET" "us-ascii") NIL NIL "7BIT" 5 1)("TEXT" "HTML" NIL NIL NIL "7BIT" 5 1) "ALTERNATIVE")`, false},
		{"text without its lines", `("text" "plain" NIL NIL NIL "7bit" 5 NIL NIL NIL NIL)`, false},
		{"text without its lines, a file", `(` + textPart + `("text" "plain" NIL NIL NIL "7bit" 5 NIL ("attachment" NIL)) "mixed")`, true},
		{"disposition without its list", `(` + textPart + `("text" "plain" NIL NIL NIL "7bit" 5 1 NIL "attachment") "mixed")`, true},
		{"file name in Latin-1", "(" + textPart + "(\"image\" \"png\" (\"name\" {8}\r\nG\xf6r\xfcnt\xfc1) \"<p@x>\" NIL \"base64\" 15440 NIL NIL NIL NIL) \"mixed\")", true},
		{"multipart without parts, Exchange", `("MIXED" ("BOUNDARY" "x") NIL NIL)`, false},
		{"multipart without parts", `(NIL "mixed" ("boundary" "x") NIL NIL)`, false},
		{"nothing", `()`, false},
		{"short", `("application")`, true},
	}
	for _, c := range cases {
		r, err := parseResponse([]byte("* 1 FETCH (BODYSTRUCTURE " + c.structure + " UID 5)"))
		d, ok := r.(*fetchData)
		if err != nil || !ok || d.uid != 5 || d.files == nil {
			t.Errorf("%s: %#v, %v", c.name, r, err)
		} else if *d.files != c.want {
			t.Errorf("%s: %v", c.name, *d.files)
		}
	}
	r, err := parseResponse([]byte("* 1 FETCH (BODYSTRUCTURE NIL UID 5)"))
	if d, ok := r.(*fetchData); err != nil || !ok || d.files != nil {
		t.Errorf("no structure: %#v, %v", r, err)
	}
}

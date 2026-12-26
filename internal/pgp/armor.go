package pgp

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp/armor"
)

const (
	typeMessage   = "PGP MESSAGE"
	typePublic    = "PGP PUBLIC KEY BLOCK"
	typeSecret    = "PGP PRIVATE KEY BLOCK"
	typeSignature = "PGP SIGNATURE"
)

var (
	errNoArmor     = errors.New("not enough bytes in buffer: armor header")
	errArmorCut    = errors.New("not enough bytes in buffer: armor footer")
	errArmorBase64 = errors.New("the armor is not valid base64")
)

func errBlockType(kind string) error { return errors.New("unexpected block type: " + kind) }

// dearmor finds the first armored block in text and gives its type, what it
// holds and the text after it. go-crypto's own reader has limits that real
// mail does not keep to (long lines), and takes a block without its end for a
// whole one. The checksum is not looked at, as RFC 9580 section 6.1 wants.
func dearmor(text []byte) (kind string, data, rest []byte, err error) {
	line := func() (string, bool) {
		if len(text) == 0 {
			return "", false
		}
		l, after, _ := bytes.Cut(text, []byte("\n"))
		text = after
		return string(bytes.TrimSpace(l)), true
	}
	for {
		l, ok := line()
		if !ok {
			return "", nil, nil, errNoArmor
		}
		if after, found := strings.CutPrefix(l, "-----BEGIN PGP "); found && strings.HasSuffix(after, "-----") {
			kind = "PGP " + strings.TrimSuffix(after, "-----")
			break
		}
	}
	var body strings.Builder
	headers := true
	for {
		here := text
		l, ok := line()
		switch {
		case !ok:
			return kind, nil, nil, errArmorCut
		case strings.HasPrefix(l, "-----BEGIN "):
			// The end is missing; the next block may be a good one.
			return kind, nil, here, errArmorCut
		case strings.HasPrefix(l, "-----"):
			if !strings.HasPrefix(l, "-----END ") {
				return kind, nil, text, errArmorCut
			}
			data, err := base64.StdEncoding.DecodeString(body.String())
			if err != nil {
				return kind, nil, text, errArmorBase64
			}
			return kind, data, text, nil
		case headers && strings.Contains(l, ":"):
		case headers && l == "":
			headers = false
		case len(l) == 5 && l[0] == '=':
			// The checksum.
		default:
			// Some programs forget the blank line after the headers.
			headers = false
			body.WriteString(l)
		}
	}
}

// enarmor writes data as an armored block with LF line breaks.
func enarmor(kind string, data []byte) (string, error) {
	var out strings.Builder
	w, err := armor.Encode(&out, kind, nil)
	if err != nil {
		return "", err
	}
	if _, err := w.Write(data); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	return out.String() + "\n", nil
}

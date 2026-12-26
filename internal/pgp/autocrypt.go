package pgp

import (
	"encoding/base64"
	"strings"
	"unicode"

	"github.com/LowBloat/LowMail/internal/netx"
)

// Autocrypt is one Autocrypt header (Level 1): the sender's key travels with
// every message.
type Autocrypt struct {
	// Addr in lower case.
	Addr          string
	PreferEncrypt bool
	// KeyData is the key in binary form.
	KeyData []byte
}

// ParseAutocrypt reads the value of an Autocrypt header; false when it is not
// valid. Unknown attributes that do not begin with "_" make the whole header
// invalid, as the specification says.
func ParseAutocrypt(value string) (Autocrypt, bool) {
	var a Autocrypt
	for attribute := range strings.SplitSeq(value, ";") {
		if attribute = strings.TrimSpace(attribute); attribute == "" {
			continue
		}
		name, v, ok := strings.Cut(attribute, "=")
		if !ok {
			return Autocrypt{}, false
		}
		name, v = netx.LowerASCII(strings.TrimSpace(name)), strings.TrimSpace(v)
		switch {
		case name == "addr":
			a.Addr = netx.LowerASCII(strings.Trim(v, "<>"))
		case name == "prefer-encrypt":
			a.PreferEncrypt = netx.LowerASCII(v) == "mutual"
		case name == "keydata":
			data, err := base64.StdEncoding.Strict().DecodeString(strings.Map(func(r rune) rune {
				if unicode.IsSpace(r) {
					return -1
				}
				return r
			}, v))
			if err != nil {
				return Autocrypt{}, false
			}
			a.KeyData = data
		case !strings.HasPrefix(name, "_"):
			return Autocrypt{}, false
		}
	}
	if !strings.Contains(a.Addr, "@") || len(a.KeyData) == 0 {
		return Autocrypt{}, false
	}
	return a, true
}

// PickAutocrypt gives the valid header among the values of a message's
// Autocrypt headers, if it is for the address the message is from. When
// several are valid none counts, as the specification says.
func PickAutocrypt(values []string, from string) (Autocrypt, bool) {
	var picked Autocrypt
	valid := 0
	for _, value := range values {
		if a, ok := ParseAutocrypt(value); ok {
			picked = a
			valid++
		}
	}
	if valid != 1 || picked.Addr != netx.LowerASCII(strings.TrimSpace(from)) {
		return Autocrypt{}, false
	}
	return picked, true
}

// AutocryptHeader is the complete header field, folded, with its line break.
// keyData is what PublicKey.Minimal gives.
func AutocryptHeader(addr string, preferEncrypt bool, keyData []byte) string {
	var out strings.Builder
	out.WriteString("Autocrypt: addr=" + strings.TrimSpace(addr) + "; ")
	if preferEncrypt {
		out.WriteString("prefer-encrypt=mutual; ")
	}
	out.WriteString("keydata=")
	for data := base64.StdEncoding.EncodeToString(keyData); data != ""; {
		n := min(72, len(data))
		out.WriteString("\r\n " + data[:n])
		data = data[n:]
	}
	out.WriteString("\r\n")
	return out.String()
}

package envelope

import (
	"strings"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
)

// Addresses are the mailboxes of a list that have an e-mail address, those
// inside of groups included. It is never nil: the interface expects a list.
func Addresses(list mailparse.AddressList) []model.Address {
	addresses := []model.Address{}
	for _, m := range list.Mailboxes() {
		email := strings.TrimSpace(m.Address)
		if email == "" {
			continue
		}
		// Some programs quote a name twice.
		name := strings.Trim(strings.TrimSpace(m.Name), `"`)
		addresses = append(addresses, model.NewAddress(name, email))
	}
	return addresses
}

// ParseAddress reads the first address in the value of a field, as in
// "Ana <ana@example.com>" or only the e-mail address.
func ParseAddress(value string) (model.Address, bool) {
	addresses := Addresses(mailparse.ParseAddresses([]byte(value)))
	if len(addresses) == 0 {
		return model.Address{}, false
	}
	return addresses[0], true
}

// FormatAddress writes an address for people to read. It is not quoted or
// encoded as a header field needs it.
func FormatAddress(a model.Address) string {
	if a.Name == nil || *a.Name == "" {
		return a.Email
	}
	return *a.Name + " <" + a.Email + ">"
}

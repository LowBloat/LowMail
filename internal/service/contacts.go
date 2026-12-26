package service

import (
	"context"
	"encoding/json/jsontext"
	"slices"
	"strings"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/vcard"
)

const (
	// maxListed is the most contacts the interface gets at once.
	maxListed = 5000
	// allContacts is for work on the whole address book.
	allContacts = 100_000
)

// dispatchContacts answers the contacts.* methods. What changes here goes to
// the CardDAV server, if there is one (davTouch).
func (c *Client) dispatchContacts(_ context.Context, method string, raw jsontext.Value) (any, error) {
	switch method {
	case "contacts.list":
		return answer(raw, func(p struct {
			Query            string `json:"query" default:""`
			IncludeCollected bool   `json:"includeCollected" default:"false"`
		}) ([]model.Contact, error) {
			return c.store.Contacts(c.owner, p.Query, p.IncludeCollected, maxListed)
		})
	case "contacts.get":
		return answer(raw, func(p idParams) (*model.Contact, error) { return c.store.Contact(c.owner, p.ID) })
	case "contacts.save":
		return answer(raw, func(p struct {
			Contact model.Contact `json:"contact"`
		}) (model.Contact, error) {
			saved, err := c.store.SaveContact(c.owner, p.Contact)
			if err == nil {
				c.davTouch()
			}
			return saved, err
		})
	case "contacts.delete":
		return perform(raw, func(p struct {
			IDs []string `json:"ids"`
		}) error {
			err := c.store.DeleteContacts(c.owner, p.IDs)
			if err == nil {
				c.davTouch()
			}
			return err
		})
	case "contacts.groups":
		return result(c.store.ContactGroups(c.owner))
	case "contacts.groupMembers":
		return answer(raw, func(p struct {
			Group string `json:"group"`
		}) ([]model.Address, error) {
			return c.groupMembers(p.Group)
		})
	case "contacts.import":
		return answer(raw, func(p struct {
			Text  string  `json:"text"`
			Group *string `json:"group"`
		}) (importResult, error) {
			return c.importContacts(p.Text, model.Str(p.Group))
		})
	case "contacts.export":
		type export struct {
			VCard string `json:"vcard"`
		}
		return answer(raw, func(p struct {
			IDs *[]string `json:"ids"`
		}) (export, error) {
			contacts, err := c.store.Contacts(c.owner, "", false, allContacts)
			if p.IDs != nil {
				contacts = slices.DeleteFunc(contacts, func(x model.Contact) bool { return !slices.Contains(*p.IDs, x.ID) })
			}
			return export{vcard.Export(contacts)}, err
		})
	}
	return nil, unknownMethod(method)
}

// suggest completes a recipient: contact groups first, as group:<name>
// (picking one adds its members), then people.
func (c *Client) suggest(query string) ([]model.Address, error) {
	var out []model.Address
	if q := strings.ToLower(strings.TrimSpace(query)); q != "" {
		groups, err := c.store.ContactGroups(c.owner)
		if err != nil {
			return nil, err
		}
		for _, g := range groups {
			if len(out) < 3 && strings.Contains(strings.ToLower(g), q) {
				out = append(out, model.NewAddress(g, "group:"+g))
			}
		}
	}
	people, err := c.store.Suggest(c.owner, query, 12)
	return append(out, people...), err
}

func (c *Client) groupMembers(group string) ([]model.Address, error) {
	contacts, err := c.store.Contacts(c.owner, "", false, allContacts)
	var members []model.Address
	for _, x := range contacts {
		if slices.Contains(x.Groups, group) && len(x.Emails) > 0 {
			members = append(members, model.NewAddress(x.Name, x.Emails[0]))
		}
	}
	return members, err
}

type importResult struct {
	Added   int `json:"added"`
	Skipped int `json:"skipped"`
}

// importContacts adds the contacts of a vCard or CSV file, to a group when it
// is not blank. Those with an address already in the address book are
// skipped.
func (c *Client) importContacts(text, group string) (importResult, error) {
	text = strings.TrimLeft(text, "\uFEFF")
	read := vcard.ImportCSV
	if strings.HasPrefix(netx.LowerASCII(strings.TrimSpace(text)), "begin:vcard") {
		read = vcard.Import
	}
	existing, err := c.store.Contacts(c.owner, "", false, allContacts)
	if err != nil {
		return importResult{}, err
	}
	known := map[string]bool{}
	for _, x := range existing {
		for _, email := range x.Emails {
			known[netx.LowerASCII(email)] = true
		}
	}
	group = strings.TrimSpace(group)
	var done importResult
	for _, x := range read(text) {
		if slices.ContainsFunc(x.Emails, func(email string) bool { return known[netx.LowerASCII(email)] }) {
			done.Skipped++
			continue
		}
		if group != "" && !slices.Contains(x.Groups, group) {
			x.Groups = append(x.Groups, group)
		}
		x.Emails = slices.DeleteFunc(x.Emails, func(email string) bool { return address.Validate(email) != nil })
		if _, err := c.store.SaveContact(c.owner, x); err != nil {
			done.Skipped++
			continue
		}
		done.Added++
	}
	if done.Added > 0 {
		c.davTouch()
	}
	return done, nil
}

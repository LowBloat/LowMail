package vcard

import (
	"slices"
	"strings"

	"github.com/LowBloat/LowMail/internal/model"
)

// The columns of the exports of Roundcube, Gmail and Outlook, in English and
// Portuguese, and those of lists written in Vietnamese, in lower case.
var (
	nameColumns  = []string{"name", "display name", "nome", "nome de exibição", "full name", "họ và tên", "họ tên", "tên hiển thị"}
	firstColumns = []string{"first name", "given name", "nome próprio", "primeiro nome"}
	lastColumns  = []string{"last name", "family name", "sobrenome"}
	emailColumns = []string{
		"e-mail", "email", "e-mail address", "email address", "e-mail 2 address", "e-mail 3 address", "email 2",
		"email 3", "e-mail 1 - value", "e-mail 2 - value", "endereço de email", "endereço de e-mail",
		"địa chỉ email", "địa chỉ e-mail",
	}
	phoneColumns = []string{
		"phone", "telefone", "mobile phone", "business phone", "home phone", "phone 1 - value", "phone 2 - value",
		"celular", "điện thoại", "số điện thoại", "điện thoại di động", "di động",
	}
	organizationColumns = []string{"company", "organization", "organization 1 - name", "empresa", "organização", "công ty", "tổ chức"}
	notesColumns        = []string{"notes", "notas", "observações", "ghi chú"}
)

// ImportCSV reads the contacts of a CSV export by the names of its columns.
func ImportCSV(text string) []model.Contact {
	rows := csvRows(text)
	if len(rows) == 0 {
		return nil
	}
	header := rows[0]
	for i, name := range header {
		header[i] = lower(strings.TrimSpace(name))
	}
	var contacts []model.Contact
	for _, row := range rows[1:] {
		// The values of a row in the columns with these names.
		all := func(names []string) []string {
			var values []string
			for i, value := range row[:min(len(row), len(header))] {
				if value = strings.TrimSpace(value); value != "" && slices.Contains(names, header[i]) {
					values = append(values, value)
				}
			}
			return values
		}
		first := func(names []string) string {
			if values := all(names); len(values) > 0 {
				return values[0]
			}
			return ""
		}
		c := model.Contact{
			Name:         first(nameColumns),
			Phones:       all(phoneColumns),
			Organization: first(organizationColumns),
			Notes:        first(notesColumns),
		}
		// A field may have very many of them.
		seen := map[string]bool{}
		for _, value := range all(emailColumns) {
			// Gmail puts several in one field (a ::: b).
			for _, email := range strings.FieldsFunc(value, func(c rune) bool { return c == ':' || c == ';' || c == ',' }) {
				email = strings.TrimSpace(email)
				if strings.Contains(email, "@") && !seen[email] {
					seen[email] = true
					c.Emails = append(c.Emails, email)
				}
			}
		}
		if c.Name == "" {
			c.Name = strings.TrimSpace(first(firstColumns) + " " + first(lastColumns))
		}
		if c.Name != "" || len(c.Emails) > 0 {
			contacts = append(contacts, c)
		}
	}
	return contacts
}

// csvRows reads the rows that are not empty. The separator is a semicolon
// when the first line has more of them than commas, as Excel writes it where
// numbers have a decimal comma.
func csvRows(text string) [][]string {
	line, _, _ := strings.Cut(text, "\n")
	separator := byte(',')
	if strings.Count(line, ";") > strings.Count(line, ",") {
		separator = ';'
	}
	text = strings.TrimLeft(text, "\uFEFF")
	var rows [][]string
	var row []string
	var field []byte
	endField := func() {
		row = append(row, string(field))
		field = field[:0]
	}
	endRow := func() {
		endField()
		if slices.ContainsFunc(row, func(f string) bool { return f != "" }) {
			rows = append(rows, row)
		}
		row = nil
	}
	quoted := false
	for i := 0; i < len(text); i++ {
		next := byte(0)
		if i+1 < len(text) {
			next = text[i+1]
		}
		switch c := text[i]; {
		case c == '"' && quoted && next == '"':
			field = append(field, c)
			i++
		case c == '"':
			quoted = !quoted
		case quoted:
			field = append(field, c)
		case c == separator:
			endField()
		case c == '\r' || c == '\n':
			if c == '\r' && next == '\n' {
				i++
			}
			endRow()
		default:
			field = append(field, c)
		}
	}
	endRow()
	return rows
}

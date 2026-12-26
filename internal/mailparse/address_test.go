package mailparse

import (
	"reflect"
	"testing"
)

func box(name, address string) Address { return Address{Name: name, Address: address} }

func group(name string, members ...Address) Address {
	return Address{Name: name, Group: true, Members: members}
}

func TestParseAddresses(t *testing.T) {
	for _, tt := range []struct {
		value string
		want  AddressList
	}{
		{"", nil},
		{" , ,\r\n", nil},
		{" ana@x.example\r\n", AddressList{box("", "ana@x.example")}},
		{"<ana@x>", AddressList{box("", "ana@x")}},
		{"Ana <ana@x>, Bia Sá <bia@x>", AddressList{box("Ana", "ana@x"), box("Bia Sá", "bia@x")}},
		{"\"Silva, Ana\" <ana@x>", AddressList{box("Silva, Ana", "ana@x")}},
		{`"A \"B\" C" <a@x>`, AddressList{box(`A "B" C`, "a@x")}},
		{"Ana\r\n Silva\r\n\t<ana@x>", AddressList{box("Ana Silva", "ana@x")}},
		{"ana@x (Ana)", AddressList{box("Ana", "ana@x")}},
		{"Ana (work) <ana@x>", AddressList{box("Ana (work)", "ana@x")}},
		{"=?utf-8?q?Jo=C3=A3o?= Silva <j@x>", AddressList{box("João Silva", "j@x")}},
		{"\"=?utf-8?q?Jo=C3=A3o?=\" <j@x>", AddressList{box("João", "j@x")}},
		// A comma that is encoded separates nothing.
		{"=?utf-8?q?Silva=2C_Ana?= <ana@x>", AddressList{box("Silva, Ana", "ana@x")}},
		// Nothing is read backwards.
		{"Bank\u202e <\u202emoc.knab@x>", AddressList{box("Bank", "moc.knab@x")}},
		{"=?utf-8?q?A=E2=81=A7B?= <a@x>", AddressList{box("AB", "a@x")}},
		// Only a name, no name, no end.
		{"Undisclosed", AddressList{box("Undisclosed", "")}},
		{"Ana <ana@x", AddressList{box("Ana", "ana@x")}},
		{"Ana <>", AddressList{box("Ana", "")}},
		// Groups.
		{"team: ana@x, Bia <bia@x>;", AddressList{group("team", box("", "ana@x"), box("Bia", "bia@x"))}},
		{"undisclosed-recipients:;", AddressList{group("undisclosed-recipients")}},
		{"team: ana@x; , bia@x", AddressList{group("team", box("", "ana@x")), box("", "bia@x")}},
		{"team: ana@x", AddressList{group("team", box("", "ana@x"))}},
		// Semicolons as Outlook writes them.
		{"ana@x; bia@x", AddressList{box("", "ana@x"), box("", "bia@x")}},
		// The next field is not part of the value.
		{" ana@x\r\nBcc: bia@x\r\n", AddressList{box("", "ana@x")}},
	} {
		if got := ParseAddresses([]byte(tt.value)); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ParseAddresses(%q)\n got %+v\nwant %+v", tt.value, got, tt.want)
		}
	}
}

func TestMailboxes(t *testing.T) {
	list := ParseAddresses([]byte("ana@x, team: bia@x, caio@x;, empty:;, davi@x"))
	want := []Address{box("", "ana@x"), box("", "bia@x"), box("", "caio@x"), box("", "davi@x")}
	if got := list.Mailboxes(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

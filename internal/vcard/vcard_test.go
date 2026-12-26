package vcard

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/model"
)

// card is a vCard with these lines.
func card(lines ...string) string {
	return "BEGIN:VCARD\r\n" + strings.Join(append(lines, "END:VCARD", ""), "\r\n")
}

func only(t *testing.T, text string) model.Contact {
	t.Helper()
	contacts := Import(text)
	if len(contacts) != 1 {
		t.Fatalf("%d contacts in %q", len(contacts), text)
	}
	return contacts[0]
}

func TestExport(t *testing.T) {
	ana := model.Contact{
		ID: "1", Name: "Ana Maria; Souza", Emails: []string{"ana@example.com", "ana2@example.com"}, Phones: []string{"+55 11 99999-0000"},
		Organization: "LowBloat, Inc", JobTitle: `CEO\CTO`, Birthday: model.Ptr("1990-01-02"), Notes: "Linha 1\nLinha 2 " + strings.Repeat("ção", 30),
		Groups: []string{"Trabalho", "Amigos, da escola"},
	}
	bare := model.Contact{ID: "2", Emails: []string{"bob@example.com"}, Birthday: model.Ptr("")}
	text := Export([]model.Contact{ana, bare, {ID: "3", Name: "Zé"}})
	want := card(
		"VERSION:3.0", `FN:Ana Maria\; Souza`, `N:Souza;Ana Maria\;;;;`, "EMAIL;TYPE=INTERNET,PREF:ana@example.com",
		"EMAIL;TYPE=INTERNET:ana2@example.com", "TEL:+55 11 99999-0000", `ORG:LowBloat\, Inc`, `TITLE:CEO\\CTO`, "BDAY:1990-01-02",
		`NOTE:Linha 1\nLinha 2 `+strings.Repeat("ção", 10)+"ç\r\n ão"+strings.Repeat("ção", 14)+"\r\n "+strings.Repeat("ção", 5),
		`CATEGORIES:Trabalho,Amigos\, da escola`, "UID:1",
	) + card("VERSION:3.0", "FN:bob@example.com", "N:bob@example.com;;;;", "EMAIL;TYPE=INTERNET,PREF:bob@example.com", "UID:2") +
		card("VERSION:3.0", "FN:Zé", "N:Zé;;;;", "UID:3")
	if text != want {
		t.Errorf("\n got %q\nwant %q", text, want)
	}
	for line := range strings.SplitSeq(text, "\r\n") {
		if len(line) > foldAt {
			t.Errorf("a line of %d octets: %q", len(line), line)
		}
	}
	back := Import(text)
	ana.ID = ""
	if len(back) != 3 || !reflect.DeepEqual(back[0], ana) {
		t.Errorf("%+v", back)
	}
}

func TestImport(t *testing.T) {
	for _, c := range []struct {
		name string
		text string
		want model.Contact
	}{
		{
			"2.1 with quoted-printable",
			card("VERSION:2.1", "N;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:Concei=C3=A7=C3=A3o;Jo=C3=A3o;;;", "EMAIL;INTERNET:joao@example.com",
				"NOTE;ENCODING=quoted-printable:a=", "=3Db=", "", "TEL:1="),
			model.Contact{Name: "João Conceição", Emails: []string{"joao@example.com"}, Notes: "a=b", Phones: []string{"1="}},
		},
		{
			"broken quoted-printable",
			card("FN;QUOTED-PRINTABLE:a=zz=E7=E3o=20=4", "TEL:1"),
			model.Contact{Name: "a=zz\uFFFD\uFFFDo =4", Phones: []string{"1"}},
		},
		{
			"4.0 with groups, tel: addresses and structured values",
			card("VERSION:4.0", "item1.EMAIL;PREF=1: ana@example.com ", "item1.X-ABLABEL:Work", "TEL;VALUE=uri:tel:+1-201-555-0123", `ORG:ACME\; Co;;R&D`,
				"TITLE:Boss", "BDAY: 19900102 ", `CATEGORIES:a\,b, ,c`, "EMAIL:", `FN:Ana\`, "N:Ignored;Too;;;", "PHOTO:x"),
			model.Contact{
				Name: "Ana", Emails: []string{"ana@example.com"}, Phones: []string{"+1-201-555-0123"}, Organization: "ACME; Co, R&D",
				JobTitle: "Boss", Birthday: model.Ptr("19900102"), Groups: []string{"a,b", "c"},
			},
		},
		{"folded lines", "BEGIN:VCARD\nFN:An\n a \n\tSouza\nEND:VCARD", model.Contact{Name: "Ana Souza"}},
		{"only an address", card("EMAIL:a@b"), model.Contact{Name: "a@b", Emails: []string{"a@b"}}},
		{"N without a first name", card(`N:So\;uza`), model.Contact{Name: "So;uza"}},
		{"a byte order mark", "\uFEFF" + card("FN:Ana"), model.Contact{Name: "Ana"}},
		{"letter case", "begin:vcard\nfn:Ana\nend:vcard", model.Contact{Name: "Ana"}},
		{"a card in a card", "BEGIN:VCARD\nFN:X\n" + card("END:VEVENT", "FN:Ana", "junk"), model.Contact{Name: "Ana"}},
	} {
		if got := only(t, c.text); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
	for _, none := range []string{"", card(), card("TEL:1"), "FN:Ana", "BEGIN:VCARD\nFN:Ana", "END:VCARD"} {
		if got := Import(none); got != nil {
			t.Errorf("%q: %+v", none, got)
		}
	}
}

func TestLongLines(t *testing.T) {
	// Lines put together from very many pieces take time for their length
	// only.
	const n = 200_000
	folded := only(t, "BEGIN:VCARD\nFN:"+strings.Repeat("\n a", n)+"\nEND:VCARD")
	soft := only(t, "BEGIN:VCARD\nFN;QUOTED-PRINTABLE:=\n"+strings.Repeat("a=\n", n)+"\nEND:VCARD")
	if len(folded.Name) != n || len(soft.Name) != n {
		t.Errorf("%d, %d", len(folded.Name), len(soft.Name))
	}
	if got := Import(strings.Repeat("a=\n", n)); got != nil {
		t.Error("no card")
	}
	// And so does a field with very many addresses.
	var addresses strings.Builder
	for i := range n {
		addresses.WriteString(strconv.Itoa(i%(n/2)) + "@x;")
	}
	got := ImportCSV("email\n" + addresses.String())
	if len(got) != 1 || len(got[0].Emails) != n/2 {
		t.Fatalf("%d contacts", len(got))
	}
	// And a card.
	raw := WriteCard("", "1", &got[0])
	if WriteCard(raw, "1", &got[0]) != raw {
		t.Error("a card that did not change is another one")
	}
}

func TestSyncFields(t *testing.T) {
	// The store of LowMail 0.3 has these.
	for _, c := range []struct {
		contact model.Contact
		want    string
	}{
		{model.Contact{ID: "1", UpdatedAt: 7}, `["",[],[],"","","","",[]]`},
		{
			model.Contact{
				Name: " Ana <\"Ná\"> & \\ ", Emails: []string{" ANA@Example.com", "ΟΔΟΣ@x.gr"}, Phones: []string{" 1 ", ""}, Organization: "A\tB",
				JobTitle: "a\u2028\x7f", Notes: " a\r\n\f\x01\b \n", Birthday: model.Ptr(" 1990-01-02 "), Groups: []string{" Work ", "é"},
			},
			`["Ana <\"Ná\"> & \\",["ana@example.com","οδος@x.gr"],["1",""],"A\tB","a` + "\u2028\x7f" +
				`"," a\r\n\f\u0001\b","1990-01-02",[" Work ","é"]]`,
		},
	} {
		if got := SyncFields(&c.contact); got != c.want {
			t.Errorf("\n got %s\nwant %s", got, c.want)
		}
	}
}

func TestCardsKeepWhatTheContactDoesNotHold(t *testing.T) {
	raw := card("VERSION:3.0", "UID:srv-1", "FN:Ana Souza", "N:Souza;Ana;;;", "EMAIL;TYPE=WORK:ana@example.com", "TEL;TYPE=CELL:+55 11 9999",
		`ADR;TYPE=HOME:;;Rua A\, 1;São Paulo;;;BR`, "PHOTO;VALUE=uri:https://example.com/a.jpg", "REV:2020-01-01T00:00:00Z")
	c := only(t, raw)
	// Unchanged: the same lines come back, but for the revision.
	same := WriteCard(raw, "ignored", &c)
	if want := strings.Replace(raw, "REV:2020-01-01T00:00:00Z\r\n", "", 1); same != want {
		t.Errorf("\n got %q\nwant %q", same, want)
	}
	// Changed: new values in, removed ones out, the rest kept.
	c.Name = "Ana S. Souza"
	c.Emails = []string{" ANA@example.com", "ana@new.example", ""}
	c.Phones = nil
	c.Groups = []string{"Clientes"}
	c.Notes = "nova"
	want := card("VERSION:3.0", "UID:srv-1", "EMAIL;TYPE=WORK:ana@example.com", `ADR;TYPE=HOME:;;Rua A\, 1;São Paulo;;;BR`,
		"PHOTO;VALUE=uri:https://example.com/a.jpg", "FN:Ana S. Souza", "N:Souza;Ana S.;;;", "EMAIL;TYPE=INTERNET:ana@new.example", "NOTE:nova",
		"CATEGORIES:Clientes")
	if got := WriteCard(raw, "ignored", &c); got != want {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
	// Every field that a card may have too much or too little of.
	c = model.Contact{Name: "Ana", Emails: []string{"b@x"}, Phones: []string{" 2 ", "1"}, Organization: "O", JobTitle: "T", Birthday: model.Ptr("2000-01-01")}
	raw = "\uFEFF" + card("VERSION:4.0", "FN:Ana", "EMAIL:a@x", "EMAIL:b@x", "EMAIL;PREF=1:B@x", "TEL:tel:1", "TEL;X=1:1", "ORG:P", "TITLE:U", "BDAY:1999", "NOTE:n",
		"CATEGORIES:g", "no colon")
	want = card("VERSION:4.0", "FN:Ana", "EMAIL:b@x", "TEL:tel:1", "UID:id\\;1", "N:Ana;;;;", "TEL;VALUE=text:2", "ORG:O", "TITLE:T", "BDAY:2000-01-01")
	if got := WriteCard(raw, "id;1", &c); got != want {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
	// New cards get the contact's id. A birthday cannot bring lines of its
	// own.
	c.Birthday = model.Ptr("2000\r\nEND:VCARD")
	want = card("VERSION:3.0", "UID:id-1", "FN:Ana", "N:Ana;;;;", "EMAIL;TYPE=INTERNET:b@x", "TEL:2", "TEL:1", "ORG:O", "TITLE:T")
	for _, raw := range []string{"", "junk", "END:VCARD\nBEGIN:VCARD"} {
		if got := WriteCard(raw, "id-1", &c); got != want {
			t.Errorf("\n got %q\nwant %q", got, want)
		}
	}
}

func TestCSV(t *testing.T) {
	contact := func(name string, emails ...string) model.Contact { return model.Contact{Name: name, Emails: emails} }
	acme := contact("Ana Souza", "ana@example.com")
	acme.Organization = "ACME"
	vietnamese := model.Contact{Name: "Nguyễn Văn An", Emails: []string{"an@x"}, Phones: []string{"1"}, Organization: "ACME", Notes: "khách"}
	full := contact("Ana", "a@x", "b@x", "c@x")
	full.Phones, full.Notes = []string{"1", "2"}, "say \"hi\",\nthen; go"
	for _, c := range []struct {
		name string
		text string
		want []model.Contact
	}{
		{
			"Outlook", "First Name,Last Name,E-mail Address,Company\nAna,Souza,ana@example.com,ACME\n,,bob@example.com,\n",
			[]model.Contact{acme, contact("", "bob@example.com")},
		},
		{
			"Gmail and quotes",
			"\uFEFF NAME ,E-mail 1 - Value,E-mail 2 - Value,Phone 1 - Value,Celular,Observações\r\n\r\nAna,a@x ::: b@x,\"c@x, a@x\",1,2,\"say \"\"hi\"\",\nthen; go\"",
			[]model.Contact{full},
		},
		{"semicolons, short and long rows", "Nome;Endereço de E-mail;x,y\rAna;a@x;;;\rZé\r;;z\r", []model.Contact{contact("Ana", "a@x"), contact("Zé")}},
		{"no addresses", "name,email\nAna,none\n,none\n", []model.Contact{contact("Ana")}},
		{"Vietnamese", "Họ và tên,Địa chỉ email,Số điện thoại,Công ty,Ghi chú\nNguyễn Văn An,an@x,1,ACME,khách\n", []model.Contact{vietnamese}},
		{"other columns", "a,b\nc,d\n", nil},
		{"only a header", "name,email", nil},
		{"nothing", "\r\n,,\n", nil},
	} {
		if got := ImportCSV(c.text); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
}

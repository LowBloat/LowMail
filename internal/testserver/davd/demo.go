package davd

import (
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// Seed makes a calendar and an address book for every user. With demo, those
// of the first user have events around now and contacts.
func Seed(dav *Store, users []mailstore.User, now time.Time, demo bool) {
	for i, u := range users {
		if i > 0 || !demo {
			dav.AddCollection(u.Email, true, "calendario", "Calendário", "#3E63DDFF")
			dav.AddCollection(u.Email, false, "contatos", "Contatos", "")
			continue
		}
		work := dav.AddCollection(u.Email, true, "trabalho", "Trabalho", "#E5484DFF")
		personal := dav.AddCollection(u.Email, true, "pessoal", "Pessoal", "#30A46CFF")
		book := dav.AddCollection(u.Email, false, "contatos", "Contatos", "")
		seedEvents(dav, work, personal, wire.Lower(u.Email), now)
		seedCards(dav, book)
	}
}

const saoPaulo = `BEGIN:VTIMEZONE
TZID:America/Sao_Paulo
BEGIN:STANDARD
TZOFFSETFROM:-0300
TZOFFSETTO:-0300
TZNAME:-03
DTSTART:19700101T000000
END:STANDARD
END:VTIMEZONE
`

func seedEvents(dav *Store, work, personal, user string, now time.Time) {
	stamp := now.UTC().Format("20060102T150405Z")
	local := now.In(time.FixedZone("", -3*60*60))
	day := func(n int) string { return local.AddDate(0, 0, n).Format("20060102") }
	put := func(path, zone, uid, properties string) {
		dav.Put(path, crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//LowMail demo//EN\n"+zone+
			"BEGIN:VEVENT\nUID:"+uid+"\nDTSTAMP:"+stamp+"\n"+properties+"END:VEVENT\nEND:VCALENDAR\n"))
	}
	put(work+"planejamento.ics", saoPaulo, "planejamento.seed@lowmail.test",
		"DTSTART;TZID=America/Sao_Paulo:"+day(0)+"T150000\n"+
			"DTEND;TZID=America/Sao_Paulo:"+day(0)+"T160000\n"+
			"SUMMARY:Reunião de planejamento\nLOCATION:Sala 2\nDESCRIPTION:Prioridades da semana.\n")
	put(work+"one-on-one.ics", saoPaulo, "one-on-one.seed@lowmail.test",
		"DTSTART;TZID=America/Sao_Paulo:"+day(-14)+"T100000\nDURATION:PT30M\nRRULE:FREQ=WEEKLY\n"+
			"SUMMARY:1:1 com Carlos\n"+
			"ORGANIZER;CN=Carlos Pereira:mailto:carlos@acme.com.br\n"+
			"ATTENDEE;CN=Carlos Pereira;PARTSTAT=ACCEPTED:mailto:carlos@acme.com.br\n"+
			"ATTENDEE;PARTSTAT=ACCEPTED:mailto:"+user+"\n")
	// The mail of the demo has the cancellation of this one.
	put(work+"fornecedores.ics", "", "fornecedores.seed@acme.com.br",
		"SEQUENCE:0\nDTSTART:"+day(5)+"T150000Z\nDTEND:"+day(5)+"T163000Z\n"+
			"SUMMARY:Almoço com fornecedores\n"+
			"ORGANIZER;CN=Pedro Almeida:mailto:pedro.almeida@acme.com.br\n"+
			"ATTENDEE;PARTSTAT=ACCEPTED:mailto:"+user+"\n")
	put(personal+"aniversario.ics", "", "aniversario.seed@lowmail.test",
		"DTSTART;VALUE=DATE:"+day(2)+"\nDTEND;VALUE=DATE:"+day(3)+"\nSUMMARY:Aniversário da Ana\nTRANSP:TRANSPARENT\n")
	put(personal+"dentista.ics", saoPaulo, "dentista.seed@lowmail.test",
		"DTSTART;TZID=America/Sao_Paulo:"+day(7)+"T090000\n"+
			"DTEND;TZID=America/Sao_Paulo:"+day(7)+"T100000\nSUMMARY:Dentista\n")
}

func seedCards(dav *Store, book string) {
	for _, card := range []struct{ uid, properties string }{
		{"mariana-costa", "FN:Mariana Costa\nN:Costa;Mariana;;;\nEMAIL;TYPE=WORK:mariana.costa@acme.com.br\n" +
			"TEL;TYPE=CELL:+55 11 98888-1000\nORG:Acme\nTITLE:Gerente de produto\n"},
		{"pedro-almeida", "FN:Pedro Almeida\nN:Almeida;Pedro;;;\nEMAIL;TYPE=WORK:pedro.almeida@acme.com.br\n" +
			"ORG:Acme\nCATEGORIES:Fornecedores\n"},
		{"emily-chen", "FN:Emily Chen\nN:Chen;Emily;;;\nEMAIL;TYPE=WORK:emily.chen@fabrikam.example\n" +
			"ORG:Fabrikam\nADR;TYPE=WORK:;;5th Avenue\\, 100;New York;NY;;USA\n"},
		{"sarah-johnson", "FN:Sarah Johnson\nN:Johnson;Sarah;;;\nEMAIL:sarah@northwind.example\n" +
			"TEL:+1 555 0100\nORG:Northwind\n"},
	} {
		dav.Put(book+card.uid+".vcf", crlf("BEGIN:VCARD\nVERSION:3.0\nUID:"+card.uid+"\n"+card.properties+"END:VCARD\n"))
	}
}

func crlf(text string) string { return strings.ReplaceAll(text, "\n", "\r\n") }

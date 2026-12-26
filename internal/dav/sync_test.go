package dav

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

func card(uid, name, email, extra string) string {
	return "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:" + uid + "\r\nFN:" + name + "\r\nEMAIL:" + email + "\r\n" + extra + "END:VCARD\r\n"
}

const homeAddress = "ADR;TYPE=HOME:;;Rua A;Recife;;;BR\r\n"

func TestContactsSyncBothWays(t *testing.T) {
	s := newServer(t)
	d := newDevice(t, s)

	// Before the first sync: two contacts here, two cards there (one of them
	// the same person, by address).
	ana := d.save(&model.Contact{Name: "Ana Local", Emails: []string{"ana@example.com"}, Phones: []string{"+55 11 1111"}})
	d.save(&model.Contact{Name: "Carla", Emails: []string{"carla@example.com"}})
	s.put(bookPath+"bruno.vcf", card("bruno", "Bruno Lima", "bruno@example.com", homeAddress))
	s.put(bookPath+"ana.vcf", card("ana", "Ana Souza", "Ana@example.com", "TITLE:Engenheira\r\n"))
	if report := d.syncCards(); report != (CardReport{Changed: true}) {
		t.Fatal(report)
	}
	equal(t, d.names(), []string{"Ana Souza", "Bruno Lima", "Carla"}, "contacts")
	// Joined: the server's name, both sides' details.
	joined := d.contact("Ana Souza")
	if joined.ID != ana.ID || joined.JobTitle != "Engenheira" || !slices.Equal(joined.Phones, ana.Phones) || len(joined.Emails) != 1 {
		t.Fatalf("joined: %+v", joined)
	}
	// Uploaded: Carla is new there, Ana's phone went into her card.
	if path, _ := s.find("FN:Carla"); path == "" {
		t.Fatal("Carla was not uploaded")
	}
	if _, body := s.find("UID:ana"); !strings.Contains(body, "+55 11 1111") {
		t.Fatalf("Ana's card: %s", body)
	}

	// The uploads come back once, as nothing new; then nothing is asked for.
	puts := s.count("PUT")
	for range 2 {
		if report := d.syncCards(); report != (CardReport{}) {
			t.Fatal(report)
		}
	}
	if s.count("PUT") != puts {
		t.Fatal("written again")
	}
	reports := s.count("sync-collection") + s.count("addressbook-multiget")
	d.syncCards()
	if n := s.count("sync-collection") + s.count("addressbook-multiget"); n != reports {
		t.Fatalf("%d reports for an unchanged address book", n-reports)
	}

	// Changed there: changed here.
	s.put(bookPath+"bruno.vcf", card("bruno", "Bruno A. Lima", "bruno@example.com", homeAddress))
	if report := d.syncCards(); report != (CardReport{Changed: true}) {
		t.Fatal(report)
	}
	equal(t, d.names(), []string{"Ana Souza", "Bruno A. Lima", "Carla"}, "contacts")

	// Changed here: written there, keeping what LowMail does not show.
	bruno := d.contact("Bruno A. Lima")
	bruno.Notes = "Prefere WhatsApp"
	d.save(bruno)
	d.syncCards()
	if _, body := s.find("UID:bruno"); !strings.Contains(body, "NOTE:Prefere WhatsApp") || !strings.Contains(body, strings.TrimSpace(homeAddress)) {
		t.Fatalf("Bruno's card: %s", body)
	}

	// Changed on both sides: the server wins, the local edit stays as a copy.
	bruno = d.contact("Bruno A. Lima")
	bruno.Name = "Bruno (meu)"
	d.save(bruno)
	s.put(bookPath+"bruno.vcf", card("bruno", "Bruno Lima Filho", "bruno@example.com", ""))
	if report := d.syncCards(); report.Conflicts != 1 {
		t.Fatal(report)
	}
	equal(t, d.names(), []string{"Ana Souza", "Bruno (meu)", "Bruno Lima Filho", "Carla"}, "contacts")
	if path, _ := s.find("FN:Bruno (meu)"); path == "" {
		t.Fatal("the copy was not uploaded")
	}

	// Deleted there: deleted here; deleted here: deleted there.
	s.remove(bookPath + "bruno.vcf")
	if err := d.Store.DeleteContacts(owner, []string{d.contact("Carla").ID}); err != nil {
		t.Fatal(err)
	}
	d.syncCards()
	equal(t, d.names(), []string{"Ana Souza", "Bruno (meu)"}, "contacts")
	if path, _ := s.find("FN:Carla"); path != "" {
		t.Fatal("Carla's card is still there")
	}

	// Without sync-collection, and with tokens the server forgot: the same
	// changes come through ETags.
	s.set(func() { s.noSync = true })
	s.put(bookPath+"dora.vcf", card("dora", "Dora", "dora@example.com", ""))
	d.syncCards()
	d.contact("Dora")
	lists := s.count("PROPFIND")
	d.syncCards()
	if n := s.count("PROPFIND") - lists; n != 5 {
		t.Fatalf("%d PROPFINDs with the same getctag, want the 5 that find the collection", n)
	}
	s.set(func() { s.noSync = false })
	d.syncCards()
	s.remove(bookPath + "dora.vcf")
	s.set(func() { s.forgotten = len(s.changes) })
	d.syncCards()
	equal(t, d.names(), []string{"Ana Souza", "Bruno (meu)"}, "contacts")

	// Different fields changed on each side: still a conflict (the card is
	// the unit).
	joined = d.contact("Ana Souza")
	joined.Organization = "Acme"
	d.save(joined)
	path, body := s.find("UID:ana")
	s.put(path, strings.Replace(body, "TITLE:Engenheira", "TITLE:Diretora", 1))
	if report := d.syncCards(); report.Conflicts != 1 {
		t.Fatal(report)
	}
	var anas []string
	for _, c := range d.contacts() {
		if c.Name == "Ana Souza" {
			anas = append(anas, c.JobTitle+"/"+c.Organization)
		}
	}
	slices.Sort(anas)
	equal(t, anas, []string{"Diretora/", "Engenheira/Acme"}, "both")
}

func TestContactsDeletedOnOneSideAndChangedOnTheOther(t *testing.T) {
	s := newServer(t)
	d := newDevice(t, s)
	s.put(bookPath+"a.vcf", card("a", "Ana", "ana@example.com", ""))
	s.put(bookPath+"b.vcf", card("b", "Bia", "bia@example.com", ""))
	d.syncCards()

	// Deleted here, changed there: it comes back.
	if err := d.Store.DeleteContacts(owner, []string{d.contact("Ana").ID}); err != nil {
		t.Fatal(err)
	}
	s.put(bookPath+"a.vcf", card("a", "Ana B.", "ana@example.com", ""))
	// Changed here, deleted there: kept, and uploaded again.
	bia := d.contact("Bia")
	bia.Notes = "note"
	d.save(bia)
	s.remove(bookPath + "b.vcf")
	if report := d.syncCards(); report != (CardReport{Changed: true, Conflicts: 1}) {
		t.Fatal(report)
	}
	equal(t, d.names(), []string{"Ana B.", "Bia"}, "contacts")
	if path, body := s.find("FN:Bia"); path == "" || path == bookPath+"b.vcf" || !strings.Contains(body, "NOTE:note") {
		t.Fatalf("Bia's card %s: %s", path, body)
	}
}

func TestACardChangedDuringTheSync(t *testing.T) {
	s := newServer(t)
	d := newDevice(t, s)
	s.put(bookPath+"a.vcf", card("a", "Ana", "ana@example.com", ""))
	d.syncCards()
	ana := d.contact("Ana")
	ana.Notes = "mine"
	d.save(ana)
	// Another device writes after the changes were asked for, before the PUT.
	s.set(func() {
		s.intercept = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPut {
				s.intercept = nil
				s.write(r.URL.Path, card("a", "Ana Theirs", "ana@example.com", ""))
			}
			return false
		}
	})
	if report := d.syncCards(); report.Conflicts != 1 {
		t.Fatal(report)
	}
	equal(t, d.names(), []string{"Ana", "Ana Theirs"}, "contacts")
	if _, body := s.find("NOTE:mine"); body == "" {
		t.Fatal("the local edit was lost")
	}
}

func TestACardDeletedDuringTheSync(t *testing.T) {
	s := newServer(t)
	d := newDevice(t, s)
	s.put(bookPath+"a.vcf", card("a", "Ana", "ana@example.com", ""))
	s.put(bookPath+"b.vcf", card("b", "Bia", "bia@example.com", ""))
	d.syncCards()
	ana := d.contact("Ana")
	ana.Notes = "mine"
	d.save(ana)
	if err := d.Store.DeleteContacts(owner, []string{d.contact("Bia").ID}); err != nil {
		t.Fatal(err)
	}
	s.set(func() {
		s.intercept = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPut && r.Method != http.MethodDelete || s.objects[r.URL.Path] == nil {
				return false
			}
			s.write(r.URL.Path, "")
			w.WriteHeader(http.StatusNotFound)
			return true
		}
	})
	// One is uploaded again, the other is gone as it should be.
	if report := d.syncCards(); report != (CardReport{Changed: true}) {
		t.Fatal(report)
	}
	equal(t, d.names(), []string{"Ana"}, "contacts")
	if path, body := s.find("FN:Ana"); path == "" || !strings.Contains(body, "NOTE:mine") || len(s.objects) != 1 {
		t.Fatalf("%d cards; Ana's: %s", len(s.objects), body)
	}
	if report := d.syncCards(); report != (CardReport{}) {
		t.Fatal(report)
	}
}

func TestALostAnswerMakesNoSecondCard(t *testing.T) {
	s := newServer(t)
	d := newDevice(t, s)
	// No address to recognise it by.
	d.save(&model.Contact{Name: "Oficina", Phones: []string{"123"}})
	s.set(func() {
		s.intercept = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPut {
				return false
			}
			s.intercept = nil
			s.write(r.URL.Path, card("x", "Oficina", "", "TEL:123\r\n"))
			panic(http.ErrAbortHandler)
		}
	})
	if _, err := d.Cards(t.Context(), d.collection(false)); err == nil {
		t.Fatal("no error for a lost answer")
	}
	for range 2 {
		d.syncCards()
	}
	equal(t, d.names(), []string{"Oficina"}, "contacts")
	if n := len(s.objects); n != 1 {
		t.Fatalf("%d cards", n)
	}
}

// The card is its own contact's, not another one's with the same address.
func TestALostAnswerWithASharedAddress(t *testing.T) {
	s := newServer(t)
	d := newDevice(t, s)
	d.save(&model.Contact{Name: "Oficina", Emails: []string{"info@example.com"}})
	s.set(func() {
		s.intercept = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPut {
				return false
			}
			s.intercept = nil
			s.write(r.URL.Path, card("x", "Oficina", "info@example.com", ""))
			panic(http.ErrAbortHandler)
		}
	})
	if _, err := d.Cards(t.Context(), d.collection(false)); err == nil {
		t.Fatal("no error for a lost answer")
	}
	d.save(&model.Contact{Name: "Ana", Emails: []string{"info@example.com"}})
	for range 2 {
		if report := d.syncCards(); report.Conflicts != 0 {
			t.Fatalf("%+v", report)
		}
	}
	equal(t, d.names(), []string{"Ana", "Oficina"}, "contacts")
	if n := len(s.objects); n != 2 {
		t.Fatalf("%d cards", n)
	}
}

func TestReadOnlyAndUnusableCards(t *testing.T) {
	s := newServer(t)
	s.readOnly = true
	s.objects[bookPath+"ok.vcf"] = &stored{card("ok", strings.Repeat("é", 600), "not an address", ""), `"1"`}
	s.objects[bookPath+"nobody.vcf"] = &stored{card("nobody", "", "", "TEL:1\r\n"), `"1"`}
	s.objects[bookPath+"junk.vcf"] = &stored{"junk", `"1"`}
	d := newDevice(t, s)
	d.save(&model.Contact{Name: "Mine"})
	if _, err := d.Store.SaveContact(owner, model.Contact{Name: "Collected", Emails: []string{"c@example.com"}, Collected: true}); err != nil {
		t.Fatal(err)
	}
	if !d.collection(false).ReadOnly {
		t.Fatal("not read-only")
	}
	d.syncCards()
	equal(t, d.names(), []string{"Mine", strings.Repeat("é", 500)}, "contacts")
	if n := s.count("PUT"); n != 0 {
		t.Fatalf("%d writes to a read-only address book", n)
	}
	// Collected addresses are never uploaded.
	s.set(func() { s.readOnly = false })
	d.syncCards()
	if path, _ := s.find("Collected"); path != "" || s.count("PUT") != 1 {
		t.Fatalf("%d writes, %q", s.count("PUT"), path)
	}
}

func TestOneRefusedCardDoesNotStopTheOthers(t *testing.T) {
	s := newServer(t)
	d := newDevice(t, s)
	refused := d.save(&model.Contact{Name: "Aaa"})
	d.save(&model.Contact{Name: "Bbb"})
	s.set(func() {
		s.intercept = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPut || !strings.Contains(r.URL.Path, refused.ID) {
				return false
			}
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return true
		}
	})
	report, err := d.Cards(t.Context(), d.collection(false))
	wantError(t, err, apperr.TooLarge, "too large")
	if !report.Changed {
		t.Fatal("the report must tell what was done before the error")
	}
	if path, _ := s.find("FN:Bbb"); path == "" {
		t.Fatal("the other contact was not uploaded")
	}
}

func event(uid, summary string, start time.Time, extra string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTART:" + stamp(start) + "\r\nDTEND:" + stamp(start.Add(time.Hour)) +
		"\r\nSUMMARY:" + summary + "\r\n" + extra + "END:VEVENT\r\nEND:VCALENDAR\r\n"
}

func TestCalendarsSync(t *testing.T) {
	s := newServer(t)
	d := newDevice(t, s)
	soon := d.now.AddDate(0, 0, 2)
	s.put(calendarPath+"a.ics", event("a", "Planejamento", soon, ""))
	s.put(calendarPath+"weekly.ics", event("weekly", "Semanal", d.now.AddDate(0, 0, -60), "RRULE:FREQ=WEEKLY\r\n"))
	s.put(calendarPath+"far.ics", event("far", "Daqui a dois anos", d.now.AddDate(0, 0, 800), ""))
	s.put(calendarPath+"old.ics", event("old", "Passado", d.now.AddDate(0, 0, -100), ""))
	if !d.syncCalendar() {
		t.Fatal("nothing changed")
	}
	equal(t, d.titles(14), []string{"Planejamento", "Semanal", "Semanal"}, "events")
	// Outside the kept window; a series without end is kept whole.
	if got := d.titles(1000); slices.Contains(got, "Daqui a dois anos") || len(got) < 100 {
		t.Fatalf("events: %q", got)
	}
	queries := s.count("calendar-query")
	if d.syncCalendar() || s.count("calendar-query") != queries {
		t.Fatal("asked again for an unchanged calendar")
	}

	// Changed, deleted and new there, some of it outside the window.
	s.put(calendarPath+"a.ics", event("a", "Planejamento (sala 3)", soon, ""))
	s.remove(calendarPath + "weekly.ics")
	s.put(calendarPath+"old2.ics", event("old2", "Passado", d.now.AddDate(0, 0, -100), ""))
	if !d.syncCalendar() {
		t.Fatal("nothing changed")
	}
	equal(t, d.titles(1000), []string{"Planejamento (sala 3)"}, "events")
	if s.count("calendar-query") != queries {
		t.Fatal("sync-collection was not used")
	}
	// Moved out of the window.
	s.put(calendarPath+"a.ics", event("a", "Planejamento", d.now.AddDate(3, 0, 0), ""))
	if !d.syncCalendar() || len(d.titles(2000)) != 0 {
		t.Fatalf("events: %q", d.titles(2000))
	}

	// A day later the window is compared whole again: it moved.
	d.now = d.now.AddDate(0, 0, 500)
	if !d.syncCalendar() || s.count("calendar-query") != queries+1 {
		t.Fatal("the window was not compared")
	}
	equal(t, d.titles(365), []string{"Daqui a dois anos"}, "events")

	// Without sync-collection.
	s.set(func() { s.noSync = true })
	s.remove(calendarPath + "far.ics")
	s.put(calendarPath+"new.ics", event("new", "Novo", d.now.AddDate(0, 0, 1), ""))
	d.syncCalendar()
	equal(t, d.titles(365), []string{"Novo"}, "events")
}

func TestChangesInPages(t *testing.T) {
	s := newServer(t)
	d := newDevice(t, s)
	d.syncCalendar()
	s.set(func() { s.pageSize = 7 })
	for i := range 60 {
		s.put(fmt.Sprintf("%s%d.ics", calendarPath, i), event(fmt.Sprint(i), "x", d.now.AddDate(0, 0, 1), ""))
	}
	// The last page counts: written, then deleted.
	s.remove(calendarPath + "0.ics")
	d.syncCalendar()
	if n := len(d.titles(7)); n != 59 {
		t.Fatalf("%d events, want 59", n)
	}
	if n := s.count("sync-collection"); n != 9 {
		t.Fatalf("%d pages, want 9", n)
	}
	if n := s.count("calendar-multiget"); n != 2 {
		t.Fatalf("%d batches, want 2", n)
	}
}

func TestSyncWithoutETags(t *testing.T) {
	s := newServer(t)
	s.noETags = true
	d := newDevice(t, s)
	s.put(calendarPath+"a.ics", event("a", "Um", d.now, ""))
	s.put(bookPath+"a.vcf", card("a", "Ana", "ana@example.com", ""))
	d.save(&model.Contact{Name: "Mine"})
	d.syncCalendar()
	d.syncCards()
	s.put(calendarPath+"a.ics", event("a", "Dois", d.now, ""))
	s.put(bookPath+"a.vcf", card("a", "Ana B.", "ana@example.com", ""))
	d.syncCalendar()
	d.syncCards()
	equal(t, d.titles(1), []string{"Dois"}, "events")
	equal(t, d.names(), []string{"Ana B.", "Mine"}, "contacts")
	// Written without If-Match.
	ana := d.contact("Ana B.")
	ana.Notes = "note"
	d.save(ana)
	d.syncCards()
	if _, body := s.find("NOTE:note"); body == "" {
		t.Fatal("not written")
	}
}

func TestSyncErrors(t *testing.T) {
	s := newServer(t)
	d := newDevice(t, s)
	s.put(calendarPath+"a.ics", event("a", "Um", d.now, ""))
	cal := d.collection(true)
	answerWith := func(method string, status int, body string) {
		s.set(func() {
			s.intercept = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != method {
					return false
				}
				w.WriteHeader(status)
				w.Write([]byte(body))
				return true
			}
		})
	}
	check := func(kind apperr.Kind, text string) {
		t.Helper()
		changed, err := d.Calendar(t.Context(), cal, d.now)
		wantError(t, err, kind, text)
		if changed {
			t.Fatal("changed")
		}
	}
	answerWith("REPORT", http.StatusInternalServerError, "")
	check(apperr.Network, "HTTP 500 for the calendar at "+calendarPath)
	answerWith("REPORT", http.StatusMultiStatus, "<html><body>Login</body></html>")
	check(apperr.Server, "unexpected answer")
	answerWith("REPORT", http.StatusMultiStatus,
		`<multistatus xmlns="DAV:"><response><href>https://evil.example.org/a.ics</href></response></multistatus>`)
	check(apperr.Server, "another site")
	answerWith("REPORT", http.StatusUnauthorized, "")
	check(apperr.Invalid, "did not accept your user name and password")
	// Nothing was marked as seen.
	s.set(func() { s.intercept = nil })
	d.syncCalendar()
	equal(t, d.titles(1), []string{"Um"}, "events")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.Cards(ctx, d.collection(false)); err == nil {
		t.Fatal("a cancelled sync went on")
	}
}

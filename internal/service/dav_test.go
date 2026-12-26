package service

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/calendar"
	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// davSignIn is an account on a server of its own, which the admin offers for
// calendars too (a private address is fine for that one). Nothing syncs by
// itself: the tests do it when they want.
func davSignIn(t *testing.T, email string) (*Client, *testserver.Server) {
	t.Helper()
	server := startServer(t)
	c := open(t, options(t, server, email))
	c.dav.policy = dav.Policy{ServerURL: davURL(server)}
	return c, server
}

func davURL(server *testserver.Server) string { return fmt.Sprintf("http://%s/", server.DAVAddr()) }

// davSyncNow syncs, which has to work.
func davSyncNow(t *testing.T, c *Client) dav.Status {
	t.Helper()
	status := must(c.davSync(t.Context()))(t)
	if status.Error != nil {
		t.Fatalf("sync failed: %s", describe(status.Error))
	}
	return status
}

func davContacts(t *testing.T, c *Client) []model.Contact {
	t.Helper()
	return must(c.store.Contacts(c.owner, "", false, 1000))(t)
}

// davContact is the contact with a name, nil when there is none.
func davContact(t *testing.T, c *Client, name string) *model.Contact {
	t.Helper()
	for _, x := range davContacts(t, c) {
		if x.Name == name {
			return &x
		}
	}
	return nil
}

func davSave(t *testing.T, c *Client, contact model.Contact) model.Contact {
	t.Helper()
	return must(c.store.SaveContact(c.owner, contact))(t)
}

func davCard(uid, name, email, more string) string {
	return "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:" + uid + "\r\nFN:" + name + "\r\nEMAIL:" + email + "\r\n" + more + "END:VCARD\r\n"
}

func davPut(t *testing.T, server *testserver.Server, path, body string) {
	t.Helper()
	if _, ok := server.DAVPut(path, body); !ok {
		t.Fatalf("no collection for %s", path)
	}
}

// davFind is the object in a collection of the server whose text has part.
func davFind(server *testserver.Server, collection, part string) (path, body string) {
	for _, path := range server.DAVList(collection) {
		if body, _, ok := server.DAVGet(path); ok && strings.Contains(body, part) {
			return path, body
		}
	}
	return "", ""
}

func TestDAVContactsSyncBothWays(t *testing.T) {
	c, server := davSignIn(t, bob)
	book := server.DAVCollection(bob, false, "contatos")

	// Before the first sync: two contacts here, and two cards there, one of
	// them the same person, by address.
	ana := davSave(t, c, model.Contact{Name: "Ana Local", Emails: []string{"ana@example.com"}, Phones: []string{"+55 11 1111"}})
	davSave(t, c, model.Contact{Name: "Carla", Emails: []string{"carla@example.com"}})
	const home = "ADR;TYPE=HOME:;;Rua A;Recife;;;BR\r\n"
	davPut(t, server, book+"bruno.vcf", davCard("bruno", "Bruno Lima", "bruno@example.com", home))
	davPut(t, server, book+"ana.vcf", davCard("ana", "Ana Souza", "ana@example.com", "TITLE:Engenheira\r\n"))

	status := davSyncNow(t, c)
	if !status.Enabled || !status.Connected || status.Cards != 3 || status.LastSync == nil || status.Syncing {
		t.Errorf("status %+v", status)
	}
	if want := "http://" + server.DAVAddr().String() + book; model.Str(status.LinkedBook) != want || len(status.AddressBooks) != 1 || status.AddressBooks[0].Href != want {
		t.Errorf("address book %q, want %s", model.Str(status.LinkedBook), want)
	}
	// Joined: one Ana, with the server's name and the details of both.
	joined := davContact(t, c, "Ana Souza")
	if joined == nil || joined.ID != ana.ID || joined.JobTitle != "Engenheira" || !slices.Equal(joined.Phones, []string{"+55 11 1111"}) || len(davContacts(t, c)) != 3 {
		t.Fatalf("contacts %+v", davContacts(t, c))
	}
	// Uploaded: Carla is new there, and Ana's phone went into her card.
	if path, _ := davFind(server, book, "FN:Carla"); path == "" {
		t.Error("Carla was not uploaded")
	}
	if _, body := davFind(server, book, "UID:ana"); !strings.Contains(body, "+55 11 1111") {
		t.Errorf("Ana's card %s", body)
	}

	// Nothing changed: nothing written.
	puts := server.DAVRequests("PUT")
	davSyncNow(t, c)
	if n := server.DAVRequests("PUT"); n != puts {
		t.Errorf("%d writes for nothing", n-puts)
	}

	// Changed there: changed here.
	davPut(t, server, book+"bruno.vcf", davCard("bruno", "Bruno A. Lima", "bruno@example.com", home))
	if status := davSyncNow(t, c); status.Conflicts != 0 || davContact(t, c, "Bruno A. Lima") == nil || davContact(t, c, "Bruno Lima") != nil {
		t.Errorf("%d conflicts, contacts %+v", status.Conflicts, davContacts(t, c))
	}

	// Changed here: written there, with what LowMail does not show.
	bruno := davContact(t, c, "Bruno A. Lima")
	bruno.Notes = "Prefere WhatsApp"
	davSave(t, c, *bruno)
	davSyncNow(t, c)
	if _, body := davFind(server, book, "UID:bruno"); !strings.Contains(body, "NOTE:Prefere WhatsApp") || !strings.Contains(body, strings.TrimSpace(home)) {
		t.Errorf("Bruno's card %s", body)
	}

	// Changed on both sides: the server wins, and the edit stays as a copy.
	bruno = davContact(t, c, "Bruno A. Lima")
	bruno.Name = "Bruno (meu)"
	davSave(t, c, *bruno)
	davPut(t, server, book+"bruno.vcf", davCard("bruno", "Bruno Lima Filho", "bruno@example.com", ""))
	if status := davSyncNow(t, c); status.Conflicts != 1 || davContact(t, c, "Bruno Lima Filho") == nil || davContact(t, c, "Bruno (meu)") == nil {
		t.Errorf("%d conflicts, contacts %+v", status.Conflicts, davContacts(t, c))
	}
	if path, _ := davFind(server, book, "FN:Bruno (meu)"); path == "" {
		t.Error("the copy was not uploaded")
	}

	// Deleted there and deleted here.
	server.DAVDelete(book + "bruno.vcf")
	if err := c.store.DeleteContacts(bob, []string{davContact(t, c, "Carla").ID}); err != nil {
		t.Fatal(err)
	}
	davSyncNow(t, c)
	if path, _ := davFind(server, book, "FN:Carla"); path != "" || davContact(t, c, "Bruno Lima Filho") != nil || davContact(t, c, "Bruno (meu)") == nil {
		t.Errorf("Carla's card %q, contacts %+v", path, davContacts(t, c))
	}

	// Without sync-collection, and with tokens the server forgot: the same
	// changes come by comparing ETags.
	server.DAVSetSyncCollection(false)
	davPut(t, server, book+"dora.vcf", davCard("dora", "Dora", "dora@example.com", ""))
	davSyncNow(t, c)
	if davContact(t, c, "Dora") == nil {
		t.Error("Dora did not come")
	}
	server.DAVSetSyncCollection(true)
	server.DAVForgetSyncTokens()
	server.DAVDelete(book + "dora.vcf")
	davSyncNow(t, c)
	if davContact(t, c, "Dora") != nil {
		t.Error("Dora stayed")
	}

	// Different fields changed on each side are a conflict too.
	edited := davContact(t, c, "Ana Souza")
	edited.Organization = "Acme"
	davSave(t, c, *edited)
	path, body := davFind(server, book, "UID:ana")
	davPut(t, server, path, strings.Replace(body, "TITLE:Engenheira", "TITLE:Diretora", 1))
	var anas []string
	status = davSyncNow(t, c)
	for _, x := range davContacts(t, c) {
		if x.Name == "Ana Souza" {
			anas = append(anas, x.JobTitle+"/"+x.Organization)
		}
	}
	slices.Sort(anas)
	if status.Conflicts != 1 || !slices.Equal(anas, []string{"Diretora/", "Engenheira/Acme"}) {
		t.Errorf("%d conflicts, %q", status.Conflicts, anas)
	}

	// Turning it off keeps the contacts and forgets the links.
	before := len(davContacts(t, c))
	status = must(c.davConfigure(t.Context(), dav.Settings{Enabled: model.Ptr(false)}))(t)
	if status.Enabled || status.Connected || status.Cards != 0 || len(status.AddressBooks) != 0 || status.LastSync != nil {
		t.Errorf("status %+v", status)
	}
	if after := len(davContacts(t, c)); after != before {
		t.Errorf("%d contacts, %d before", after, before)
	}
	wantError(t, rpcError(t, c, "dav.sync", `{}`), apperr.Unsupported, "Calendars and contacts are turned off.")
}

func davEvent(uid, summary string, start time.Time, more string) string {
	const layout = "20060102T150405Z"
	start = start.UTC()
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:" + start.Format(layout) + "\r\nDTSTART:" + start.Format(layout) +
		"\r\nDTEND:" + start.Add(time.Hour).Format(layout) + "\r\nSUMMARY:" + summary + "\r\n" + more + "END:VEVENT\r\nEND:VCALENDAR\r\n"
}

const davDay = 24 * time.Hour

// davAgenda asks for days of events over RPC.
func davAgenda(t *testing.T, c *Client, from time.Time, days int) []dav.Occurrence {
	t.Helper()
	answer := rpc[struct {
		Events []dav.Occurrence `json:"events"`
		Status dav.Status       `json:"status"`
	}](t, c, "agenda.events", fmt.Sprintf(`{"from":%d,"to":%d}`, from.UnixMilli(), from.Add(time.Duration(days)*davDay).UnixMilli()))
	if !answer.Status.Available {
		t.Error("the agenda came without the status")
	}
	return answer.Events
}

func davTitles(events []dav.Occurrence) []string {
	var titles []string
	for _, e := range events {
		titles = append(titles, e.Summary)
	}
	return titles
}

// davSaveEvent saves an event over RPC and returns its address.
func davSaveEvent(t *testing.T, c *Client, params map[string]any) string {
	t.Helper()
	return rpc[struct {
		Href string `json:"href"`
	}](t, c, "agenda.save", string(must(json.Marshal(params))(t))).Href
}

func davPath(t *testing.T, href string) string {
	t.Helper()
	return must(url.Parse(href))(t).Path
}

func TestDAVAgenda(t *testing.T) {
	c, server := davSignIn(t, bob)
	cal := server.DAVCollection(bob, true, "calendario")
	now := time.Now().UTC()
	soon := now.Add(2 * davDay)
	davPut(t, server, cal+"a.ics", davEvent("a", "Planejamento", soon, ""))
	davPut(t, server, cal+"weekly.ics", davEvent("weekly", "Semanal", now.Add(-60*davDay), "RRULE:FREQ=WEEKLY\r\n"))
	davPut(t, server, cal+"far.ics", davEvent("far", "Daqui a dois anos", now.Add(800*davDay), ""))

	davSyncNow(t, c)
	events := davAgenda(t, c, now, 14)
	weekly := func(e dav.Occurrence) bool { return e.Summary == "Semanal" && e.Recurring }
	if titles := davTitles(events); !slices.Contains(titles, "Planejamento") || !slices.ContainsFunc(events, weekly) || len(titles) != 3 {
		t.Errorf("events %q", titles)
	}
	if !slices.IsSortedFunc(events, func(a, b dav.Occurrence) int { return strings.Compare(a.Start.Local, b.Start.Local) }) {
		t.Error("not in order")
	}
	// Outside of the time that is kept, but a series is kept whole.
	if later := davTitles(davAgenda(t, c, now.Add(790*davDay), 20)); slices.Contains(later, "Daqui a dois anos") || !slices.Contains(later, "Semanal") {
		t.Errorf("events in two years: %q", later)
	}

	// Changed and deleted there.
	davPut(t, server, cal+"a.ics", davEvent("a", "Planejamento (sala 3)", soon, ""))
	server.DAVDelete(cal + "weekly.ics")
	davSyncNow(t, c)
	if titles := davTitles(davAgenda(t, c, now, 14)); !slices.Equal(titles, []string{"Planejamento (sala 3)"}) {
		t.Errorf("events %q", titles)
	}

	// Created, changed and deleted here.
	at := now.Add(3 * davDay).Truncate(time.Hour)
	start, end := at.Format(time.RFC3339), at.Add(time.Hour).Format(time.RFC3339)
	input := func(summary, location string) map[string]any {
		return map[string]any{"summary": summary, "location": location, "allDay": false, "start": start, "end": end}
	}
	changes, cancel := c.Subscribe()
	defer cancel()
	href := davSaveEvent(t, c, map[string]any{"event": input("Dentista", "Centro")})
	waitEvent(t, changes, func(e model.EventDavChanged) bool { return e.Calendar && !e.Contacts })
	path := davPath(t, href)
	if body, _, _ := server.DAVGet(path); !strings.Contains(body, "SUMMARY:Dentista") || !strings.Contains(body, "LOCATION:Centro") {
		t.Errorf("on the server %q", body)
	}
	mine := func(e dav.Occurrence) bool { return e.Href == href }
	if events := davAgenda(t, c, now, 14); !slices.ContainsFunc(events, mine) {
		t.Errorf("not in the agenda: %q", davTitles(events))
	}
	davSaveEvent(t, c, map[string]any{"href": href, "event": input("Dentista (retorno)", "")})
	body, _, _ := server.DAVGet(path)
	if !strings.Contains(body, "SUMMARY:Dentista (retorno)") || !strings.Contains(body, "SEQUENCE:1") || strings.Contains(body, "LOCATION") {
		t.Errorf("changed to %s", body)
	}
	// Changed there meanwhile: the write is refused, nothing is lost, and a
	// sync is on its way.
	davPut(t, server, path, strings.Replace(body, "Dentista (retorno)", "Dentista (remarcado)", 1))
	params := string(must(json.Marshal(map[string]any{"href": href, "event": input("Outro", "")}))(t))
	wantError(t, rpcError(t, c, "agenda.save", params), apperr.Invalid, "It changed on the server in the meantime.")
	if body, _, _ := server.DAVGet(path); !strings.Contains(body, "Dentista (remarcado)") {
		t.Errorf("overwritten: %s", body)
	}
	if len(c.dav.wake) != 1 {
		t.Error("nobody brings the change")
	}
	davSyncNow(t, c)
	rpc[any](t, c, "agenda.delete", fmt.Sprintf(`{"href":%q}`, href))
	if _, _, there := server.DAVGet(path); there || slices.ContainsFunc(davAgenda(t, c, now, 14), mine) {
		t.Error("not deleted")
	}
	// Deleting it again is fine; changing it is not.
	rpc[any](t, c, "agenda.delete", fmt.Sprintf(`{"href":%q}`, href))
	wantError(t, rpcError(t, c, "agenda.save", params), apperr.NotFound, "This event is no longer in the calendar.")

	// A whole day.
	day := now.Add(4 * davDay).Format(time.DateOnly)
	davSaveEvent(t, c, map[string]any{"event": map[string]any{"summary": "Feriado", "allDay": true, "start": day, "end": day}})
	events = davAgenda(t, c, now, 14)
	if i := slices.IndexFunc(events, func(e dav.Occurrence) bool { return e.Summary == "Feriado" }); i < 0 || !events[i].AllDay || events[i].Start.Local != day {
		t.Errorf("events %+v", events)
	}

	// A hidden calendar leaves the Agenda, and then the store.
	settings := must(c.davStatus())(t).Settings
	settings.HiddenCalendars = []string{"http://" + server.DAVAddr().String() + cal}
	if status := must(c.davConfigure(t.Context(), settings))(t); len(status.Calendars) != 1 || status.Calendars[0].Shown {
		t.Errorf("calendars %+v", status.Calendars)
	}
	if events := davAgenda(t, c, now, 14); len(events) > 0 {
		t.Errorf("hidden, but there is %q", davTitles(events))
	}
	davSyncNow(t, c)
	if rows := must(c.store.DAVEventsBetween(bob, 0, 1<<62))(t); len(rows) > 0 {
		t.Errorf("%d events kept", len(rows))
	}
	wantError(t, rpcError(t, c, "agenda.save", string(must(json.Marshal(map[string]any{"event": input("x", "")}))(t))), apperr.NotFound, "There is no calendar to add events to.")
}

func TestDAVAgendaRange(t *testing.T) {
	c, _ := davSignIn(t, bob)
	for _, r := range [][2]int64{{0, 0}, {1, 0}, {0, 400*24*3600*1000 + 1}, {-9e18, 9e18}, {-1 << 63, 1<<63 - 1}} {
		_, err := c.agendaEvents(r[0], r[1])
		wantError(t, err, apperr.Invalid, "Ask for at most 400 days of events.")
	}
	for _, r := range [][2]int64{{0, 400 * 24 * 3600 * 1000}, {-1 << 63, -1<<63 + 1}, {1<<63 - 2, 1<<63 - 1}} {
		if events, err := c.agendaEvents(r[0], r[1]); err != nil || len(events) > 0 {
			t.Errorf("%d: %v, %d events", r, err, len(events))
		}
	}
}

func TestDAVWhereEventsGo(t *testing.T) {
	c, server := davSignIn(t, bob)
	first := "http://" + server.DAVAddr().String() + server.DAVCollection(bob, true, "calendario")
	second := "http://" + server.DAVAddr().String() + server.DAVAddCollection(bob, true, "outro", "Outro")
	closed := server.DAVAddCollection(bob, true, "feriados", "Feriados")
	server.DAVSetReadonly(closed, true)
	davPut(t, server, closed+"natal.ics", davEvent("natal", "Natal", time.Now().Add(davDay), ""))
	closed = "http://" + server.DAVAddr().String() + closed
	davSyncNow(t, c)

	day := time.Now().Add(3 * davDay).Format(time.DateOnly)
	input := dav.EventInput{Summary: "x", AllDay: true, Start: day, End: day}
	goes := func(settings dav.Settings, wanted *string) string {
		t.Helper()
		must(c.davConfigure(t.Context(), settings))(t)
		href := must(c.agendaSave(t.Context(), wanted, nil, input))(t)
		return href[:strings.LastIndexByte(href, '/')+1]
	}
	if got := goes(dav.Settings{}, nil); got != first {
		t.Errorf("by default in %s", got)
	}
	if got := goes(dav.Settings{DefaultCalendar: &second}, nil); got != second {
		t.Errorf("with a default in %s", got)
	}
	if got := goes(dav.Settings{DefaultCalendar: &second}, &first); got != first {
		t.Errorf("when asked for in %s", got)
	}
	if got := goes(dav.Settings{DefaultCalendar: &second, HiddenCalendars: []string{second}}, nil); got != first {
		t.Errorf("with the default hidden in %s", got)
	}
	if got := goes(dav.Settings{DefaultCalendar: &closed}, nil); got != first {
		t.Errorf("with a default nobody can write to in %s", got)
	}
	for _, wanted := range []string{closed, "http://elsewhere.example/"} {
		_, err := c.agendaSave(t.Context(), &wanted, nil, input)
		wantError(t, err, apperr.Invalid, "This calendar cannot be written to. Choose another one.")
	}
	natal := closed + "natal.ics"
	_, err := c.agendaSave(t.Context(), nil, &natal, input)
	wantError(t, err, apperr.Invalid, "This calendar is read-only.")
	wantError(t, c.agendaDelete(t.Context(), natal), apperr.Invalid, "This calendar is read-only.")
}

// davInvite is an invitation of the demo mail, by its Message-ID.
func davInvite(t *testing.T, c *Client, messageID string) (inviteRef, model.Invite) {
	t.Helper()
	page := must(c.list(t.Context(), listQuery{folder: "INBOX", limit: 500, sort: model.DefaultSort(), filter: &model.Filter{}}))(t)
	i := slices.IndexFunc(page.Items, func(m model.MessageSummary) bool { return model.Str(m.MessageID) == messageID })
	if i < 0 {
		t.Fatalf("no message %s", messageID)
	}
	m := must(c.message(t.Context(), "INBOX", page.Items[i].UID, reading{}))(t)
	if len(m.Invites) == 0 {
		t.Fatalf("no invitation in %s", messageID)
	}
	return inviteRef{Folder: "INBOX", UID: m.UID, Part: m.Invites[0].Part, EventUID: m.Invites[0].UID}, m.Invites[0]
}

func TestDAVInvitations(t *testing.T) {
	c, server := davSignIn(t, alice)
	davSyncNow(t, c)
	there := func(uid string) bool {
		for _, slug := range []string{"trabalho", "pessoal"} {
			if path, _ := davFind(server, server.DAVCollection(alice, true, slug), "UID:"+uid); path != "" {
				return true
			}
		}
		return false
	}
	respond := func(ref inviteRef, status model.PartStat) *dav.CalendarOutcome {
		t.Helper()
		params := fmt.Sprintf(`{"folder":%q,"uid":%d,"part":%q,"eventUid":%q,"status":%q}`, ref.Folder, ref.UID, ref.Part, ref.EventUID, status)
		answer := rpc[inviteAnswered](t, c, "calendar.respond", params)
		if answer.Status != status || answer.Calendar == nil {
			t.Fatalf("answered %+v", answer)
		}
		return answer.Calendar
	}

	// Accepted: in the calendar, with the answer and without METHOD.
	const roadmap = "roadmap-q1.seed@acme.com.br"
	request, invite := davInvite(t, c, "invite-request.seed@lowmail.test")
	if invite.InCalendar || there(roadmap) {
		t.Error("in the calendar before the answer")
	}
	if outcome := respond(request, model.PartAccepted); outcome.Type != "saved" || model.Str(outcome.Calendar) == "" {
		t.Errorf("outcome %+v", outcome)
	}
	if _, invite := davInvite(t, c, "invite-request.seed@lowmail.test"); !there(roadmap) || !invite.InCalendar {
		t.Error("not in the calendar")
	}
	rows := must(c.store.DAVEventsByUID(alice, roadmap))(t)
	if text := strings.ReplaceAll(rows[0].Data, "\r\n ", ""); strings.Contains(text, "METHOD:") || !strings.Contains(text, "PARTSTAT=ACCEPTED:mailto:alice@lowmail.test") {
		t.Errorf("saved %s", text)
	}
	// Answered again: the same object.
	respond(request, model.PartTentative)
	if rows := must(c.store.DAVEventsByUID(alice, roadmap))(t); len(rows) != 1 || !strings.Contains(strings.ReplaceAll(rows[0].Data, "\r\n ", ""), "PARTSTAT=TENTATIVE") {
		t.Errorf("%d objects: %+v", len(rows), rows)
	}

	// Declined: out of it, and nothing to do the next time.
	if outcome := respond(request, model.PartDeclined); outcome.Type != "removed" || there(roadmap) {
		t.Errorf("outcome %+v", outcome)
	}
	if outcome := respond(request, model.PartDeclined); outcome.Type != "unchanged" {
		t.Errorf("outcome %+v", outcome)
	}

	// Cancelled by its organizer: removed when the user asks.
	const suppliers = "fornecedores.seed@acme.com.br"
	cancelled, invite := davInvite(t, c, "invite-cancel.seed@lowmail.test")
	if !invite.InCalendar || !there(suppliers) {
		t.Error("the cancelled event is not there")
	}
	params := string(must(json.Marshal(cancelled))(t))
	if outcome := rpc[dav.CalendarOutcome](t, c, "calendar.removeEvent", params); outcome.Type != "removed" || there(suppliers) {
		t.Errorf("outcome %+v", outcome)
	}
	if outcome := rpc[dav.CalendarOutcome](t, c, "calendar.removeEvent", params); outcome.Type != "unchanged" {
		t.Errorf("outcome %+v", outcome)
	}
	// A cancellation from someone else does not remove an event.
	davPut(t, server, server.DAVCollection(alice, true, "trabalho")+"other.ics",
		davEvent(suppliers, "Outro", time.Now().Add(3*davDay), "ORGANIZER:mailto:someone@else.example\r\n"))
	davSyncNow(t, c)
	wantError(t, rpcError(t, c, "calendar.removeEvent", params), apperr.Invalid, "This cancellation is not from the event's organizer.")
	if !there(suppliers) {
		t.Error("removed the event of someone else")
	}

	// An event sent to add (PUBLISH). Invitations are answered instead.
	publish, _ := davInvite(t, c, "invite-allday.seed@lowmail.test")
	if outcome := rpc[dav.CalendarOutcome](t, c, "calendar.addEvent", string(must(json.Marshal(publish))(t))); outcome.Type != "saved" || !there("recesso.seed@acme.com.br") {
		t.Errorf("outcome %+v", outcome)
	}
	params = string(must(json.Marshal(request))(t))
	wantError(t, rpcError(t, c, "calendar.addEvent", params), apperr.Invalid, "Answer this invitation to add it to your calendar.")
	wantError(t, rpcError(t, c, "calendar.removeEvent", params), apperr.Invalid, "Only cancelled events are removed from here.")
	request.EventUID = "gone"
	wantError(t, rpcError(t, c, "calendar.addEvent", string(must(json.Marshal(request))(t))), apperr.NotFound, "The invitation is no longer in this message.")

	// With calendars off, answering is all there is.
	must(c.davConfigure(t.Context(), dav.Settings{Enabled: model.Ptr(false)}))(t)
	if outcome := c.davFileInvite(t.Context(), &calendar.Component{Name: "VCALENDAR"}, model.PartAccepted); outcome != nil {
		t.Errorf("outcome %+v", outcome)
	}
}

// Occurrences of a series change and go without the series.
func TestDAVInvitedOccurrences(t *testing.T) {
	c, server := davSignIn(t, alice)
	at := time.Now().UTC().Truncate(time.Hour).Add(davDay)
	const layout = "20060102T150405Z"
	parse := func(text string) *calendar.Component { return calendar.Parse(text)[0] }
	file := func(text string, status model.PartStat) dav.CalendarOutcome {
		t.Helper()
		outcome := c.davFileInvite(t.Context(), parse(text), status)
		if outcome == nil {
			t.Fatal("calendars are off")
		}
		return *outcome
	}
	occurrence := func(week int) string {
		return "RECURRENCE-ID:" + at.Add(time.Duration(week)*7*davDay).Format(layout) + "\r\n"
	}

	// Nothing was synced yet: the calendars are listed first. The name of the
	// object is taken.
	const uid = "series-1@acme.example"
	calendarPath := server.DAVCollection(alice, true, "pessoal")
	for _, slug := range []string{"pessoal", "trabalho"} {
		davPut(t, server, server.DAVCollection(alice, true, slug)+dav.FileName(uid)+".ics", davEvent("another", "Outro", at, ""))
	}
	const attendee = "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:Alice@LowMail.test\r\n"
	if outcome := file(davEvent(uid, "Série", at, attendee+"RRULE:FREQ=WEEKLY;COUNT=4\r\n"), model.PartAccepted); outcome.Type != "saved" {
		t.Fatalf("outcome %+v", outcome)
	}
	if body, _, _ := server.DAVGet(calendarPath + dav.FileName(uid) + ".ics"); !strings.Contains(body, "UID:another") {
		t.Error("overwrote another event")
	}
	titles := func() []string { return davTitles(davAgenda(t, c, at.Add(-time.Hour), 60)) }
	count := func(title string) (n int) {
		for _, x := range titles() {
			if x == title {
				n++
			}
		}
		return n
	}
	if count("Série") != 4 {
		t.Errorf("events %q", titles())
	}
	// One is moved to another title, one is declined.
	if outcome := file(davEvent(uid, "Série (sala 2)", at.Add(7*davDay), attendee+occurrence(1)), model.PartAccepted); outcome.Type != "saved" || count("Série") != 3 || count("Série (sala 2)") != 1 {
		t.Errorf("outcome %+v, events %q", outcome, titles())
	}
	if outcome := file(davEvent(uid, "Série", at.Add(14*davDay), attendee+occurrence(2)), model.PartDeclined); outcome.Type != "removed" || count("Série") != 2 || count("Série (sala 2)") != 1 {
		t.Errorf("outcome %+v, events %q", outcome, titles())
	}
	if outcome := file(davEvent(uid, "Série", at, attendee), model.PartDeclined); outcome.Type != "removed" || count("Série") != 0 {
		t.Errorf("outcome %+v, events %q", outcome, titles())
	}
	if outcome := file("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n", model.PartAccepted); outcome.Type != "failed" || model.Str(outcome.Message) != "This event has no identifier." {
		t.Errorf("outcome %+v", outcome)
	}
}

func TestDAVErrorsAreInTheStatus(t *testing.T) {
	c, server := davSignIn(t, bob)
	davSyncNow(t, c)
	davSave(t, c, model.Contact{Name: "Ana", Emails: []string{"ana@example.com"}})
	if status := must(c.davStatus())(t); !status.Connected || len(status.Calendars) == 0 {
		t.Fatalf("status %+v", status)
	}

	// Another user name is another account: what was kept goes.
	settings := must(c.davStatus())(t).Settings
	settings.Username = " " + alice + " "
	must(c.davConfigure(t.Context(), settings))(t)
	changes, cancel := c.Subscribe()
	defer cancel()
	status := must(c.davSync(t.Context()))(t)
	waitEvent[model.EventDavChanged](t, changes, nil)
	if status.Error == nil || status.Error.Kind != apperr.Invalid || status.Connected || status.LastSync != nil || len(status.Calendars) > 0 || status.Settings.Username != alice {
		t.Errorf("status %+v", status)
	}
	if status := must(c.davStatus())(t); status.Error == nil {
		t.Error("the error was not kept")
	}
	if davContact(t, c, "Ana") == nil {
		t.Error("the contacts went")
	}
	// And back.
	settings.Username = ""
	must(c.davConfigure(t.Context(), settings))(t)
	davSyncNow(t, c)

	// The users of a web server may not name private addresses themselves.
	_, err := c.davConfigure(t.Context(), dav.Settings{URL: davURL(server)})
	wantError(t, err, apperr.Invalid, "")
	if got := must(c.davStatus())(t).Settings.URL; got != "" {
		t.Errorf("saved %q", got)
	}
	c.dav.policy.AllowPrivate = true
	if got := must(c.davConfigure(t.Context(), dav.Settings{URL: "  " + davURL(server) + "?x=1"}))(t).Settings.URL; got != davURL(server) {
		t.Errorf("saved %q", got)
	}
	davSyncNow(t, c)
}

func TestDAVSettings(t *testing.T) {
	c, _ := signIn(t)
	if status := rpc[dav.Status](t, c, "dav.status", `{}`); status.Available || status.Enabled || status.DefaultUsername != alice {
		t.Errorf("status %+v", status)
	}
	for _, method := range []string{"dav.configure", "dav.sync", "agenda.events", "agenda.save", "agenda.delete"} {
		wantError(t, rpcError(t, c, method, `{}`), apperr.Unsupported, "Calendars and contacts are not available on this server.")
	}

	c.dav.policy = dav.Policy{}
	status := rpc[dav.Status](t, c, "dav.configure", `{"settings":{"username":"  `+strings.Repeat("é", 400)+`"}}`)
	if !status.Available || status.Enabled || status.Settings.Username != strings.Repeat("é", 320) || status.ServerURL != nil {
		t.Errorf("status %+v", status)
	}
	many := make([]string, 300)
	status = rpc[dav.Status](t, c, "dav.configure", string(must(json.Marshal(map[string]any{"settings": dav.Settings{HiddenCalendars: many}}))(t)))
	if len(status.Settings.HiddenCalendars) != 200 {
		t.Errorf("%d hidden calendars", len(status.Settings.HiddenCalendars))
	}
	if events := davAgenda(t, c, time.Now(), 30); len(events) > 0 {
		t.Errorf("events %+v", events)
	}
	wantError(t, rpcError(t, c, "agenda.delete", `{"href":"x"}`), apperr.Unsupported, "Calendars and contacts are turned off. Turn them on in Settings.")
	wantError(t, rpcError(t, c, "dav.nothing", `{}`), apperr.NotFound, "Unknown method: dav.nothing")
	if c.inCalendar("") || c.inCalendar("x") {
		t.Error("an event that nobody has")
	}
	// What an older version kept, and what cannot be read.
	must(0, c.store.SetValue(alice, davKey, "what"))(t)
	if status := must(c.davStatus())(t); status.Settings.URL != "" || status.Enabled {
		t.Errorf("status %+v", status)
	}
}

// davProxy stands between the client and the DAV server and can hold requests.
type davProxy struct {
	*httptest.Server
	mu sync.Mutex
	// hold is asked for every request; true: it waits until the client gives
	// up or release.
	hold    func(r *http.Request) bool
	held    chan *http.Request
	release chan struct{}
	once    sync.Once
	// seen are the Authorization headers.
	seen []string
}

func newDAVProxy(t *testing.T, to string) *davProxy {
	t.Helper()
	p := &davProxy{held: make(chan *http.Request, 100), release: make(chan struct{})}
	target := must(url.Parse(to))(t)
	forward := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Header.Get("Authorization"))
		hold := p.hold != nil && p.hold(r)
		p.mu.Unlock()
		if hold {
			// Only with the body read does the server see the client leave.
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			p.held <- r
			select {
			case <-r.Context().Done():
				return
			case <-p.release:
			}
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		p.let()
		p.Close()
	})
	return p
}

// davReceive waits for a value, but not forever.
func davReceive[T any](t *testing.T, from <-chan T) (v T) {
	t.Helper()
	select {
	case v = <-from:
	case <-time.After(10 * time.Second):
		t.Error("nothing came")
	}
	return v
}

// let sends on what is held, and holds nothing more.
func (p *davProxy) let() {
	p.holding(nil)
	p.once.Do(func() { close(p.release) })
}

func (p *davProxy) holding(hold func(r *http.Request) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hold = hold
}

func isCardUpload(r *http.Request) bool {
	return r.Method == "PUT" && strings.Contains(r.URL.Path, "addressbooks")
}

func TestDAVTurnedOffDuringASync(t *testing.T) {
	c, server := davSignIn(t, bob)
	proxy := newDAVProxy(t, davURL(server))
	c.dav.policy.ServerURL = proxy.URL + "/"
	book := server.DAVCollection(bob, false, "contatos")
	for _, name := range []string{"ana", "bruno", "carla"} {
		davPut(t, server, book+name+".vcf", davCard(name, name, name+"@example.com", ""))
	}
	davSyncNow(t, c)

	// Stopped in the middle of the upload of a change, with others to come.
	proxy.holding(isCardUpload)
	for _, x := range davContacts(t, c) {
		x.Notes = "x"
		davSave(t, c, x)
	}
	stopped := make(chan dav.Status, 1)
	go func() {
		status, _ := c.davSync(context.Background())
		stopped <- status
	}()
	davReceive(t, proxy.held)
	if !must(c.davStatus())(t).Syncing {
		t.Error("the status does not say that a sync is under way")
	}
	// Another session of the account turns it off.
	other := &Client{owner: c.owner, store: c.store, pool: c.pool, bus: c.bus}
	other.dav.policy = c.dav.policy
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	status := must(other.davConfigure(ctx, dav.Settings{Enabled: model.Ptr(false)}))(t)
	if status.Enabled || status.Connected || status.Error != nil || status.Cards != 0 || len(status.Calendars) > 0 {
		t.Errorf("status %+v", status)
	}
	if status := davReceive(t, stopped); status.Enabled || status.Error != nil || status.Syncing {
		t.Errorf("the sync says %+v", status)
	}
	proxy.holding(nil)
	// One that was waiting for its turn finds it off.
	if status := must(c.davSync(t.Context()))(t); status.Error != nil || status.Connected {
		t.Errorf("status %+v", status)
	}
	if cards := server.DAVList(book); len(cards) != 3 || len(davContacts(t, c)) != 3 {
		t.Errorf("%d cards, %d contacts", len(cards), len(davContacts(t, c)))
	}
	// On again, everyone finds their card.
	must(c.davConfigure(t.Context(), dav.Settings{}))(t)
	davSyncNow(t, c)
	if cards := server.DAVList(book); len(cards) != 3 || len(davContacts(t, c)) != 3 {
		t.Errorf("%d cards, %d contacts", len(cards), len(davContacts(t, c)))
	}
}

// Who turns it off may leave before the write under way is done.
func TestDAVTurnedOffByACallerThatLeaves(t *testing.T) {
	c, server := davSignIn(t, bob)
	davPut(t, server, server.DAVCollection(bob, false, "contatos")+"ana.vcf", davCard("ana", "Ana", "ana@example.com", ""))
	davSyncNow(t, c)
	written := must(c.davTurn(t.Context()))(t)
	ctx, cancel := context.WithCancel(t.Context())
	off := make(chan error, 1)
	go func() {
		_, err := c.davConfigure(ctx, dav.Settings{Enabled: model.Ptr(false)})
		off <- err
	}()
	waitFor(t, "the new settings", func() bool { return !c.davEnabled() })
	cancel()
	written()
	if err := davReceive(t, off); err != nil {
		t.Error(describe(err))
	}
	if status := must(c.davStatus())(t); status.Connected || status.Cards > 0 || len(status.Calendars) > 0 {
		t.Errorf("kept %+v", status)
	}
}

// The Agenda hears of events that go without a write or a sync of theirs.
func TestDAVTellsThatEventsWent(t *testing.T) {
	c, server := davSignIn(t, bob)
	davSyncNow(t, c)
	changes, cancel := c.Subscribe()
	defer cancel()

	// A calendar that the server does not have any more.
	const old = "http://127.0.0.1/old/"
	calendars := []store.CollectionRow{{Href: old, Kind: store.DAVCalendar, Name: "Old"}}
	for _, row := range must(c.store.DAVCollections(bob))(t) {
		if row.Kind == store.DAVCalendar {
			calendars = append(calendars, row)
		}
	}
	must(c.store.SetDAVCollections(bob, store.DAVCalendar, calendars))(t)
	must(0, c.store.PutDAVEvent(bob, dav.EventRow(old, old+"a.ics", nil, davEvent("a", "Old", time.Now().Add(davDay), ""))))(t)
	davSyncNow(t, c)
	if e := waitEvent[model.EventDavChanged](t, changes, nil); !e.Calendar || c.inCalendar("a") {
		t.Errorf("%+v, the event is there: %v", e, c.inCalendar("a"))
	}
	davSyncNow(t, c)
	if e := waitEvent[model.EventDavChanged](t, changes, nil); e.Calendar || e.Contacts {
		t.Errorf("nothing happened, but %+v", e)
	}

	// Another account on the server, that does not let us in.
	davPut(t, server, server.DAVCollection(bob, true, "calendario")+"b.ics", davEvent("b", "Mine", time.Now().Add(davDay), ""))
	davSyncNow(t, c)
	waitEvent(t, changes, func(e model.EventDavChanged) bool { return e.Calendar })
	must(c.davConfigure(t.Context(), dav.Settings{Username: alice}))(t)
	if status := must(c.davSync(t.Context()))(t); status.Error == nil {
		t.Error("let in with the wrong password")
	}
	if e := waitEvent[model.EventDavChanged](t, changes, nil); !e.Calendar || c.inCalendar("b") {
		t.Errorf("%+v, the event is there: %v", e, c.inCalendar("b"))
	}
}

func TestDAVOneAtATime(t *testing.T) {
	c, server := davSignIn(t, bob)
	proxy := newDAVProxy(t, davURL(server))
	c.dav.policy.ServerURL = proxy.URL + "/"
	davSyncNow(t, c)
	davSave(t, c, model.Contact{Name: "Ana", Emails: []string{"ana@example.com"}})
	proxy.holding(isCardUpload)
	synced := make(chan dav.Status, 1)
	go func() {
		status, _ := c.davSync(context.Background())
		synced <- status
	}()
	davReceive(t, proxy.held)

	day := time.Now().Add(davDay).Format(time.DateOnly)
	input := dav.EventInput{Summary: "Feriado", AllDay: true, Start: day, End: day}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.agendaSave(ctx, nil, nil, input); err == nil || server.DAVRequests("PUT") > 0 {
		t.Errorf("wrote during a sync: %v", err)
	}
	saved := make(chan error, 1)
	go func() {
		_, err := c.agendaSave(context.Background(), nil, nil, input)
		saved <- err
	}()
	proxy.let()
	if status := davReceive(t, synced); status.Error != nil {
		t.Errorf("sync: %s", describe(status.Error))
	}
	if err := davReceive(t, saved); err != nil {
		t.Error(describe(err))
	}
}

func TestDAVInterruptedSyncIsNoError(t *testing.T) {
	c, server := davSignIn(t, bob)
	proxy := newDAVProxy(t, davURL(server))
	c.dav.policy.ServerURL = proxy.URL + "/"
	proxy.holding(func(r *http.Request) bool { return r.Method == "PROPFIND" })
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		davReceive(t, proxy.held)
		cancel()
	}()
	status, err := c.davSync(ctx)
	if err != nil || status.Error != nil || status.LastSync != nil {
		t.Errorf("%v, status %+v", err, status)
	}
}

// An access token opens the mailbox: it goes to servers that somebody named,
// and to no other.
func TestDAVTokens(t *testing.T) {
	server := startServer(t, func(config *testserver.Config) { config.OAuth = model.Ptr(testserver.DefaultOAuthConfig()) })
	token := server.IssueToken(alice, time.Hour)
	c := open(t, options(t, server, alice, func(o *Options) {
		o.Credentials = oauth.WithTokens(oauth.NewTokenSource(oauth.Provider{}, "refresh", &oauth.Grant{AccessToken: token, ExpiresIn: time.Hour}, nil))
	}))
	c.dav.policy = dav.Policy{AllowPrivate: true}
	must(0, c.store.SetValue(alice, davKey, dav.Settings{Enabled: model.Ptr(true)}))(t)
	proxy := newDAVProxy(t, davURL(server))
	// Nobody named a server; not even the one that the domain led to while the
	// account signed in with a password gets the token.
	for _, found := range []dav.State{{}, {Key: "||", Base: model.Ptr(proxy.URL + "/"), CalendarHome: model.Ptr(proxy.URL + "/dav/calendars/" + alice + "/")}} {
		must(0, c.store.SetValue(alice, davStateKey, found))(t)
		status := must(c.davSync(t.Context()))(t)
		if status.Error == nil || status.Error.Kind != apperr.NotFound || status.Error.Message != "No calendar and contacts server was found. Enter its address in Settings." {
			t.Errorf("error %+v", status.Error)
		}
	}
	proxy.mu.Lock()
	if len(proxy.seen) > 0 {
		t.Errorf("the server that was found got %q", proxy.seen)
	}
	proxy.mu.Unlock()

	c.dav.policy.ServerURL = proxy.URL + "/"
	must(c.davSync(t.Context()))(t)
	proxy.mu.Lock()
	defer proxy.mu.Unlock()
	if len(proxy.seen) == 0 || proxy.seen[0] != "Bearer "+token {
		t.Errorf("signed in with %q", proxy.seen)
	}
}

func TestDAVSyncsByItself(t *testing.T) {
	server := startServer(t)
	c := open(t, options(t, server, bob, func(o *Options) { o.DAV = dav.Policy{ServerURL: davURL(server)} }))
	changes, cancel := c.Subscribe()
	defer cancel()
	// The first sync waits a moment for the changes that follow a change.
	rpc[model.Contact](t, c, "contacts.save", `{"contact":{"name":"Ana","emails":["ana@example.com"]}}`)
	waitEvent(t, changes, func(e model.EventDavChanged) bool { return e.Contacts })
	if path, _ := davFind(server, server.DAVCollection(bob, false, "contatos"), "FN:Ana"); path == "" {
		t.Error("not uploaded")
	}
	c.Close()
	noGoroutines(t)
}

func TestDAVWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Client{dav: davState{wake: scheduled.NewWake()}}
		ctx, cancel := context.WithCancel(t.Context())
		waits := func(want time.Duration, more bool) {
			t.Helper()
			start := time.Now()
			if got := c.davWait(ctx, davEvery); got != more || time.Since(start) != want {
				t.Errorf("%v after %v, want %v after %v", got, time.Since(start), more, want)
			}
		}
		waits(davEvery, true)
		c.dav.wake.Notify()
		waits(davDebounce, true)
		time.AfterFunc(time.Minute, c.dav.wake.Notify)
		waits(time.Minute+davDebounce, true)
		time.AfterFunc(time.Minute, cancel)
		waits(time.Minute, false)
		c.dav.wake.Notify()
		waits(0, false)
	})
}

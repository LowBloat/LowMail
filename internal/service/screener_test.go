package service

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
)

func TestScreenerRule(t *testing.T) {
	const sender = "x@example.com"
	for _, test := range []struct {
		name    string
		enabled bool
		facts   senderFacts
		want    verdict
	}{
		{"a stranger waits", true, senderFacts{sender: sender}, toScreener},
		{"known", true, senderFacts{sender: sender, known: true}, keepInInbox},
		{"a mailing list", true, senderFacts{sender: sender, list: true}, keepInInbox},
		{"a reply to the user", true, senderFacts{sender: sender, replyToMine: true}, keepInInbox},
		{"blocked, even when known", true, senderFacts{sender: sender, blocked: true, known: true}, toJunk},
		{"blocked, with the screener off", false, senderFacts{sender: sender, blocked: true}, toJunk},
		{"off", false, senderFacts{sender: sender}, keepInInbox},
		{"nobody to decide on", true, senderFacts{}, keepInInbox},
	} {
		if got := test.facts.decide(test.enabled); got != test.want {
			t.Errorf("%s: %d, want %d", test.name, got, test.want)
		}
	}
}

func TestScreenerReadsHeaders(t *testing.T) {
	read := func(header string, flags ...string) arrival {
		return readArrival(&imap.MessageHeaders{UID: 7, Flags: flags, Header: []byte(header)})
	}
	a := read("From: \"Ana Souza\" <Ana@Example.com>\r\nList-Id: <news.example.com>\r\nIn-Reply-To: <a@x>\r\nReferences: <r1@x> <a@x>\r\n\r\n")
	if a.uid != 7 || a.from == nil || a.from.Email != "Ana@Example.com" || !a.list || a.notJunk {
		t.Errorf("%+v", a)
	}
	if !slices.Equal(a.refs, []string{"a@x", "r1@x", "a@x"}) {
		t.Errorf("answers %q", a.refs)
	}
	for header, list := range map[string]bool{
		"From: x@y.com\r\nPrecedence: list\r\n\r\n":                     true,
		"From: x@y.com\r\nprecedence:  List \r\n\r\n":                   true,
		"From: x@y.com\r\nPrecedence: bulk\r\n\r\n":                     false,
		"From: x@y.com\r\nList-Post: <mailto:all@y.com>\r\n\r\n":        true,
		"From: x@y.com\r\nLi\u017ft-Id: <a header that is not>\r\n\r\n": false,
	} {
		if a := read(header); a.list != list || len(a.refs) != 0 {
			t.Errorf("%q: %+v", header, a)
		}
	}
	for _, header := range []string{"Subject: no sender\r\n\r\n", "From: nobody\r\n\r\n", ""} {
		if a := read(header); a.from != nil {
			t.Errorf("%q has the sender %v", header, a.from)
		}
	}
	for _, flag := range []string{"$NotJunk", "NonJunk", "notjunk"} {
		if a := read("From: x@y.com\r\n\r\n", `\Seen`, flag); a.notJunk != (flag != "NonJunk") {
			t.Errorf("%s: %+v", flag, a)
		}
	}
}

func TestScreenerListsAndMark(t *testing.T) {
	s := screenerState{
		Mark:    &[2]uint32{1, 10},
		Blocked: []screenedSender{{Email: "x@y.com"}},
		Allowed: []screenedSender{{Email: "A@b.com"}},
	}
	if !s.active() {
		t.Error("with someone blocked there is something to do")
	}
	s.forget("a@b.com")
	if len(s.Allowed) != 0 || s.Mark == nil {
		t.Errorf("%+v", s)
	}
	// Nothing left to do: a later start must not sweep what came meanwhile.
	s.forget("x@y.com")
	if s.active() || s.Mark != nil {
		t.Errorf("%+v", s)
	}

	if email, err := senderAddress(" Ana@X.com "); email != "ana@x.com" || err != nil {
		t.Errorf("%q, %v", email, err)
	}
	// The Kelvin sign is not a k: that would be somebody else's address.
	if email, _ := senderAddress("ban\u212a@x.com"); email != "ban\u212a@x.com" {
		t.Errorf("%q", email)
	}
	for _, email := range []string{"nope", "", "  "} {
		_, err := senderAddress(email)
		wantError(t, err, apperr.Invalid, "Invalid e-mail address.")
	}
}

func TestScreenerLeavesMailPutBack(t *testing.T) {
	const hour = int64(time.Hour / time.Millisecond)
	last := new(10 * hour)
	for _, test := range []struct {
		name string
		arrival
		screenedAt *int64
		want       bool
	}{
		{"delivered since", arrival{at: new(11 * hour)}, last, false},
		{"delivered just before, or the clocks differ", arrival{at: new(10*hour - hour/2)}, last, false},
		{"moved in from another folder", arrival{at: new(2 * hour)}, last, true},
		{"not junk, says the user", arrival{at: new(11 * hour), notJunk: true}, last, true},
		{"the server gives no date", arrival{}, last, false},
		{"never screened before", arrival{at: new(int64)}, nil, false},
	} {
		if got := test.placedByUser(test.screenedAt); got != test.want {
			t.Errorf("%s: %v", test.name, got)
		}
	}
}

func TestScreenerGroups(t *testing.T) {
	message := func(uid uint32, date int64, seen bool, from ...model.Address) model.MessageSummary {
		return model.MessageSummary{UID: uid, Date: date, From: from, Flags: model.Flags{Seen: seen}}
	}
	items := []model.MessageSummary{
		message(20, 50, false, model.NewAddress("", "Ana@x.com")),
		message(19, 70, true, model.NewAddress("Bob", "bob@x.com")),
		message(18, 60, true, model.NewAddress("Ana Souza", "ana@X.com")),
		message(17, 99, false),
	}
	for uid := uint32(16); uid > 0; uid-- {
		items = append(items, message(uid, int64(uid), false, model.NewAddress("Many", "many@x.com")))
	}
	groups := groupBySender(items)
	if len(groups) != 3 {
		t.Fatalf("%d senders", len(groups))
	}
	bob, ana, many := groups[0], groups[1], groups[2]
	if bob.Sender.Email != "bob@x.com" || bob.Count != 1 || bob.Unread != 0 {
		t.Errorf("%+v", bob)
	}
	if ana.Sender.Email != "Ana@x.com" || model.Str(ana.Sender.Name) != "Ana Souza" || ana.Count != 2 || ana.Unread != 1 ||
		ana.Latest != 60 || ana.Messages[0].UID != 18 || ana.Messages[1].UID != 20 {
		t.Errorf("%+v", ana)
	}
	if many.Count != 16 || many.Unread != 16 || len(many.Messages) != maxPerSender || many.Messages[0].UID != 16 {
		t.Errorf("%+v", many)
	}
}

// strangerMail is a message to alice, delivered as if it came now.
func strangerMail(from, subject, id string, fields ...string) []byte {
	return []byte("From: " + from + "\r\nTo: " + alice + "\r\nSubject: " + subject + "\r\nMessage-ID: <" + id + ">\r\n" +
		"Date: Mon, 26 Oct 2026 10:00:00 -0300\r\n" + strings.Join(append(fields, ""), "\r\n") +
		"Content-Type: text/plain; charset=utf-8\r\n\r\nOi!\r\n")
}

// subjectsIn asks the server for the subjects of the messages in a folder,
// the newest first.
func subjectsIn(t *testing.T, c *Client, folder string) []string {
	t.Helper()
	page := must(c.list(t.Context(), listQuery{folder: folder, limit: maxPage, sort: model.DefaultSort(), filter: &model.Filter{}}))(t)
	var subjects []string
	for _, m := range page.Items {
		subjects = append(subjects, m.Subject)
	}
	return subjects
}

func waitSubject(t *testing.T, c *Client, folder, subject string, present bool) {
	t.Helper()
	waitFor(t, fmt.Sprintf("%q in %s: %v", subject, folder, present), func() bool {
		return slices.Contains(subjectsIn(t, c, folder), subject) == present
	})
}

// screening starts watching and returns once the watcher waits for new mail:
// what is delivered from then on is announced.
func screening(t *testing.T, c *Client) (events <-chan model.MailEvent) {
	t.Helper()
	must(c.listFolders(t.Context(), false))(t)
	events, cancel := c.Subscribe()
	t.Cleanup(cancel)
	c.StartWatching()
	// The first counters come last before that.
	waitEvent[model.EventCounts](t, events, nil)
	return events
}

func TestScreenerMovesFirstTimeSenders(t *testing.T) {
	c, server := signIn(t)
	inbox := subjectsIn(t, c, "INBOX")
	settings := rpc[screenerSettings](t, c, "screener.setEnabled", `{"enabled": true}`)
	if !settings.Enabled || model.Str(settings.Folder) != "Screener" || len(settings.Allowed)+len(settings.Blocked) != 0 {
		t.Errorf("%+v", settings)
	}
	if now := subjectsIn(t, c, "INBOX"); !slices.Equal(now, inbox) {
		t.Errorf("turning it on moved messages: %d, there were %d", len(now), len(inbox))
	}
	if waiting := subjectsIn(t, c, "Screener"); len(waiting) != 0 {
		t.Errorf("screened %q", waiting)
	}
	if groups := rpc[[]senderGroup](t, c, "screener.list", `{}`); groups == nil || len(groups) != 0 {
		t.Errorf("groups %v, want an empty list", groups)
	}

	events := screening(t, c)
	const stranger = "Olá, tudo bem?"
	server.Deliver(alice, "INBOX", strangerMail("Estranho <Stranger@Example.net>", stranger, "s1@example.net"))
	// Someone with mail in the inbox, a list, and a reply to a sent message.
	server.Deliver(alice, "INBOX", strangerMail("Mariana Costa <mariana.costa@acme.com.br>", "Pauta de sexta", "k1@acme.com.br"))
	server.Deliver(alice, "INBOX", strangerMail("Digest <digest@lists.example>", "Resumo da lista", "l1@lists.example", "List-Id: <digest.lists.example>"))
	server.Deliver(alice, "INBOX", strangerMail("Assistente <assistant@northwind.example>", "Re: Partnership proposal follow-up",
		"r1@northwind.example", "In-Reply-To: <sent1.seed@lowmail.test>"))
	// Notifications for those three, and none for the first.
	stay := map[string]bool{"Pauta de sexta": true, "Resumo da lista": true, "Re: Partnership proposal follow-up": true}
	for expected := maps.Clone(stay); len(expected) > 0; {
		for _, m := range waitEvent[model.EventNewMail](t, events, nil).Latest {
			if !stay[m.Subject] {
				t.Errorf("a notification for %q", m.Subject)
			}
			delete(expected, m.Subject)
		}
	}
	now := subjectsIn(t, c, "INBOX")
	for subject := range stay {
		if !slices.Contains(now, subject) {
			t.Errorf("%q left the inbox", subject)
		}
	}
	if waiting := subjectsIn(t, c, "Screener"); slices.Contains(now, stranger) || !slices.Equal(waiting, []string{stranger}) {
		t.Errorf("screened %q", waiting)
	}

	groups := rpc[[]senderGroup](t, c, "screener.list", `{}`)
	if len(groups) != 1 || groups[0].Sender.Email != "Stranger@Example.net" || groups[0].Count != 1 || groups[0].Unread != 1 ||
		len(groups[0].Messages) != 1 || groups[0].Messages[0].Subject != stranger {
		t.Fatalf("%+v", groups)
	}

	// Allow, undo, allow again: later mail stays in the inbox.
	decision := rpc[jsontext.Value](t, c, "screener.decide", `{"email": "stranger@example.net", "verdict": "allow"}`)
	if d := through[screenerDecision](t, decision); d.Email != "stranger@example.net" || d.Moved == nil || d.Moved.Folder != "INBOX" || len(d.Moved.UIDs) != 1 {
		t.Fatalf("%s", decision)
	}
	waitSubject(t, c, "INBOX", stranger, true)
	rpc[any](t, c, "screener.undo", string(decision))
	waitSubject(t, c, "Screener", stranger, true)
	if s := rpc[screenerSettings](t, c, "screener.get", `{}`); len(s.Allowed) != 0 {
		t.Errorf("still allowed after undo: %+v", s)
	}
	rpc[any](t, c, "screener.decide", `{"email": "stranger@example.net", "verdict": "allow"}`)
	waitSubject(t, c, "INBOX", stranger, true)
	server.Deliver(alice, "INBOX", strangerMail("Estranho <stranger@example.net>", "De novo", "s2@example.net"))
	// The next stranger comes after it: once that is screened, it stayed.
	server.Deliver(alice, "INBOX", strangerMail("Promo <promo@spam.example>", "Ganhe já", "p1@spam.example"))
	waitSubject(t, c, "Screener", "Ganhe já", true)
	waitSubject(t, c, "INBOX", "De novo", true)

	// Block: to Junk, and later mail too.
	blocked := rpc[screenerDecision](t, c, "screener.decide", `{"email": "promo@spam.example", "verdict": "block"}`)
	if blocked.Moved == nil || blocked.Moved.Folder != "Junk" {
		t.Errorf("%+v", blocked)
	}
	waitSubject(t, c, "Junk", "Ganhe já", true)
	server.Deliver(alice, "INBOX", strangerMail("Promo <promo@spam.example>", "Última chance", "p2@spam.example"))
	waitSubject(t, c, "Junk", "Última chance", true)
	if waiting := subjectsIn(t, c, "Screener"); len(waiting) != 0 {
		t.Errorf("screened %q", waiting)
	}
	settings = rpc[screenerSettings](t, c, "screener.get", `{}`)
	if len(settings.Allowed) != 1 || settings.Allowed[0].Email != "stranger@example.net" || model.Str(settings.Allowed[0].Name) != "Estranho" ||
		len(settings.Blocked) != 1 || settings.Blocked[0].Email != "promo@spam.example" {
		t.Errorf("%+v", settings)
	}

	c.Close()

	// Mail that arrives while nobody is signed in is screened at sign-in.
	server.Deliver(alice, "INBOX", strangerMail("Late <late@example.org>", "Cheguei tarde", "late@example.org"))
	again := open(t, options(t, server, alice, func(o *Options) { o.Store = c.Store() }))
	arrived := screening(t, again)
	waitSubject(t, again, "Screener", "Cheguei tarde", true)
	waitSubject(t, again, "INBOX", "Cheguei tarde", false)
	// Turned off, nothing moves; the lists can be edited.
	rpc[any](t, again, "screener.setEnabled", `{"enabled": false}`)
	if left := rpc[screenerSettings](t, again, "screener.forget", `{"email": "Promo@spam.example"}`); left.Enabled || len(left.Blocked) != 0 {
		t.Errorf("%+v", left)
	}
	if again.screenerState().Mark != nil {
		t.Error("the mark stays with nothing to do")
	}
	server.Deliver(alice, "INBOX", strangerMail("Outro <outro@example.org>", "Sem triagem", "o1@example.org"))
	waitEvent(t, arrived, func(e model.EventNewMail) bool { return len(e.Latest) > 0 && e.Latest[0].Subject == "Sem triagem" })
	if waiting := subjectsIn(t, again, "Screener"); len(waiting) != 1 {
		t.Errorf("screened %q", waiting)
	}
}

// The state is the one of earlier versions, field by field.
func TestScreenerSavedState(t *testing.T) {
	c, _ := signIn(t)
	if s := rpc[jsontext.Value](t, c, "screener.get", `{}`); string(s) != `{"enabled":false,"folder":null,"allowed":[],"blocked":[]}` {
		t.Errorf("at first: %s", s)
	}
	const saved = `{"enabled":true,"folder":"Screener","allowed":[{"email":"a@x.com","name":"Ana","at":5}],` +
		`"blocked":[{"email":"b@x.com","at":6}],"mark":[7,42],"screenedAt":1000}`
	if err := c.store.SetValue(c.owner, screenerKey, jsontext.Value(saved)); err != nil {
		t.Fatal(err)
	}
	if err := c.updateScreener(func(*screenerState) {}); err != nil {
		t.Fatal(err)
	}
	if now, _, err := c.store.Value[jsontext.Value](c.owner, screenerKey); err != nil || string(now) != saved {
		t.Errorf("%s, %v", now, err)
	}
	want := `{"enabled":true,"folder":"Screener","allowed":[{"email":"a@x.com","name":"Ana","at":5}],"blocked":[{"email":"b@x.com","at":6}]}`
	if s := rpc[jsontext.Value](t, c, "screener.get", `{}`); string(s) != want {
		t.Errorf("%s", s)
	}
	for method, params := range map[string]string{
		"screener.decide": `{"email": "a@x.com", "verdict": "maybe"}`, "screener.setEnabled": `{}`, "screener.forget": `{}`,
	} {
		wantError(t, rpcError(t, c, method, params), apperr.Invalid, "Invalid request.")
	}
	wantError(t, rpcError(t, c, "screener.decide", `{"email": "nobody", "verdict": "allow"}`), apperr.Invalid, "Invalid e-mail address.")
	wantError(t, rpcError(t, c, "screener.nope", `{}`), apperr.NotFound, "Unknown method: screener.nope")
}

func TestScreenerSinceTheMark(t *testing.T) {
	c, server := signIn(t)
	rpc[any](t, c, "screener.setEnabled", `{"enabled": true}`)
	mark := func() [2]uint32 {
		t.Helper()
		m := c.screenerState().Mark
		if m == nil {
			t.Fatal("no mark")
		}
		return *m
	}
	start := mark()
	validity, next := start[0], start[1]

	first := server.Deliver(alice, "INBOX", strangerMail("a@new.example", "Primeira", "1@new.example"))
	kept := server.Deliver(alice, "INBOX", strangerMail("b@new.example", "Não é spam", "2@new.example"), "$NotJunk")
	c.screenSinceMark(t.Context(), validity, kept+1)
	if got := subjectsIn(t, c, "Screener"); first != next || !slices.Equal(got, []string{"Primeira"}) {
		t.Errorf("screened %q", got)
	}
	if mark() != [2]uint32{validity, kept + 1} {
		t.Errorf("mark %v", mark())
	}
	// Nothing new: the newest message, known by now, is not looked at again.
	c.screenSinceMark(t.Context(), validity, kept+1)
	// An older view of the folder does not move the mark back.
	c.advanceMark(validity, next)
	if mark() != [2]uint32{validity, kept + 1} {
		t.Errorf("mark %v", mark())
	}

	// With the inbox numbered anew, screening starts with the next message.
	stays := server.Deliver(alice, "INBOX", strangerMail("c@new.example", "Durante a mudança", "3@new.example"))
	c.screenSinceMark(t.Context(), validity+1, stays+1)
	if mark() != [2]uint32{validity + 1, stays + 1} {
		t.Errorf("mark %v", mark())
	}
	if got := subjectsIn(t, c, "Screener"); len(got) != 1 {
		t.Errorf("screened %q", got)
	}

	// Without the server the message waits for the next time.
	server.Shutdown()
	if gone := c.screenArrived(t.Context(), validity+1, []uint32{stays + 1}); len(gone) != 0 || mark() != [2]uint32{validity + 1, stays + 1} {
		t.Errorf("gone %v, mark %v", gone, mark())
	}
	c.screenSinceMark(t.Context(), validity+1, stays+5)
	if mark() != [2]uint32{validity + 1, stays + 1} {
		t.Errorf("mark %v", mark())
	}
}

// Some servers do not give the next UID when the inbox is selected.
func TestScreenerMarkWithoutUIDNext(t *testing.T) {
	server := startServer(t)
	at := editingProxy(t, server.IMAPAddr(), func(line string) string { return line }, func(line string) string {
		if strings.HasPrefix(line, "* OK [UIDNEXT ") {
			return ""
		}
		return line
	})
	c := open(t, options(t, server, alice, func(o *Options) { o.Account.IMAP = at }))
	rpc[any](t, c, "screener.setEnabled", `{"enabled": true}`)
	mark := *c.screenerState().Mark
	first := server.Deliver(alice, "INBOX", strangerMail("a@new.example", "Primeira", "1@new.example"))
	if mark[1] != first {
		t.Errorf("the mark is %d, want %d", mark[1], first)
	}
	c.screenSinceMark(t.Context(), mark[0], first+1)
	if got := subjectsIn(t, c, "Screener"); !slices.Equal(got, []string{"Primeira"}) {
		t.Errorf("screened %q", got)
	}

	// A mark of 0, from an earlier version, is none: the inbox is not swept.
	must(0, c.updateScreener(func(s *screenerState) { s.Mark[1] = 0 }))(t)
	stays := server.Deliver(alice, "INBOX", strangerMail("b@new.example", "Segunda", "2@new.example"))
	c.screenSinceMark(t.Context(), mark[0], stays+1)
	if got := subjectsIn(t, c, "Screener"); len(got) != 1 || c.screenerState().Mark[1] != stays+1 {
		t.Errorf("screened %q, mark %v", got, *c.screenerState().Mark)
	}
}

// Without MOVE a message is copied and then deleted: whoever closes in the
// middle would leave it in both folders.
func TestScreenerEndsItsMoves(t *testing.T) {
	server := startServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	at := editingProxy(t, server.IMAPAddr(), func(line string) string {
		if strings.Contains(line, " UID COPY ") {
			cancel()
		}
		return line
	}, func(line string) string {
		if strings.Contains(line, "CAPABILITY") {
			return strings.ReplaceAll(line, " MOVE", "")
		}
		return line
	})
	c := open(t, options(t, server, alice, func(o *Options) { o.Account.IMAP = at }))
	rpc[any](t, c, "screener.setEnabled", `{"enabled": true}`)
	uid := server.Deliver(alice, "INBOX", strangerMail("a@new.example", "Primeira", "1@new.example"))
	gone := c.screenArrived(ctx, c.screenerState().Mark[0], []uint32{uid})
	if ctx.Err() == nil {
		t.Fatal("nothing was copied")
	}
	if !slices.Equal(gone, []uint32{uid}) || c.screenerState().Mark[1] != uid+1 {
		t.Errorf("gone %v, mark %v", gone, *c.screenerState().Mark)
	}
	if got := subjectsIn(t, c, "Screener"); !slices.Equal(got, []string{"Primeira"}) || slices.Contains(subjectsIn(t, c, "INBOX"), "Primeira") {
		t.Errorf("screened %q, or it is in the inbox too", got)
	}

	// A move that did not begin waits for the next time.
	uid = server.Deliver(alice, "INBOX", strangerMail("b@new.example", "Segunda", "2@new.example"))
	if gone := c.screenArrived(ctx, c.screenerState().Mark[0], []uint32{uid}); len(gone) != 0 || c.screenerState().Mark[1] != uid {
		t.Errorf("gone %v, mark %v", gone, *c.screenerState().Mark)
	}
}

func TestScreenerBlocksWhileOff(t *testing.T) {
	c, server := signIn(t)
	state := c.screenerState()
	if decision := rpc[screenerDecision](t, c, "screener.decide", `{"email": " Spam@Bad.example ", "verdict": "block"}`); decision.Email != "spam@bad.example" || decision.Moved != nil {
		t.Errorf("%+v", decision)
	}
	if state.active() || !c.screenerState().active() {
		t.Error("blocking someone gives the screener something to do")
	}
	spam := server.Deliver(alice, "INBOX", strangerMail("Spam <spam@bad.example>", "Oferta", "1@bad.example"))
	other := server.Deliver(alice, "INBOX", strangerMail("New <new@good.example>", "Prazer", "1@good.example"))
	if gone := c.screenArrived(t.Context(), 1, []uint32{spam, other}); !slices.Equal(gone, []uint32{spam}) {
		t.Errorf("gone %v, want %d", gone, spam)
	}
	if !slices.Contains(subjectsIn(t, c, "Junk"), "Oferta") || !slices.Contains(subjectsIn(t, c, "INBOX"), "Prazer") {
		t.Error("the blocked sender goes to Junk, and nobody else")
	}
	if slices.Contains(folderNames(t, c), screenerName) {
		t.Error("a Screener folder nobody asked for")
	}
}

func TestScreenerDecidesAboutOneSender(t *testing.T) {
	c, server := signIn(t)
	rpc[any](t, c, "screener.setEnabled", `{"enabled": true}`)
	// The first address is a part of the second.
	var uids []uint32
	for _, m := range [][2]string{{"Ana <ana@new.example>", "Da Ana"}, {"Mariana <mariana@new.example>", "Da Mariana"}, {"ANA@new.example", "Da Ana de novo"}} {
		uids = append(uids, server.Deliver(alice, "INBOX", strangerMail(m[0], m[1], fmt.Sprintf("%d@new.example", len(uids)))))
	}
	if gone := c.screenArrived(t.Context(), c.screenerState().Mark[0], uids); !slices.Equal(gone, uids) {
		t.Fatalf("gone %v, want %v", gone, uids)
	}
	decision := rpc[jsontext.Value](t, c, "screener.decide", `{"email": "ana@new.example", "verdict": "block"}`)
	if d := through[screenerDecision](t, decision); d.Moved == nil || len(d.Moved.UIDs) != 2 {
		t.Errorf("%s", decision)
	}
	if left := subjectsIn(t, c, "Screener"); !slices.Equal(left, []string{"Da Mariana"}) {
		t.Errorf("left %q", left)
	}
	if blocked := c.screenerState().Blocked; len(blocked) != 1 || model.Str(blocked[0].Name) != "Ana" {
		t.Errorf("%+v", blocked)
	}
	// Taken back, they are not junk either.
	rpc[any](t, c, "screener.undo", string(decision))
	page := must(c.list(t.Context(), listQuery{folder: "Screener", limit: 10, sort: model.DefaultSort(), filter: &model.Filter{}}))(t)
	for _, m := range page.Items {
		if m.Flags.Junk {
			t.Errorf("%q is still marked as junk", m.Subject)
		}
	}
	if len(page.Items) != 3 || len(c.screenerState().Blocked) != 0 {
		t.Errorf("%d messages, blocked %+v", len(page.Items), c.screenerState().Blocked)
	}
	// Without messages to move back, only the sender is forgotten.
	rpc[any](t, c, "screener.undo", `{"email": "ana@new.example", "moved": null}`)

	// The folder is made again when somebody deleted it.
	must(0, c.deleteFolder(t.Context(), "Screener"))(t)
	if groups := rpc[[]senderGroup](t, c, "screener.list", `{}`); len(groups) != 0 {
		t.Errorf("%+v", groups)
	}
	uid := server.Deliver(alice, "INBOX", strangerMail("z@new.example", "Outra vez", "z@new.example"))
	c.screenArrived(t.Context(), c.screenerState().Mark[0], []uint32{uid})
	if got := subjectsIn(t, c, "Screener"); !slices.Equal(got, []string{"Outra vez"}) {
		t.Errorf("screened %q", got)
	}
}

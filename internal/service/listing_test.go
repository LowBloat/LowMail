package service

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// mailQuery is the newest messages of a folder.
func mailQuery(folder string, limit uint32) listQuery {
	return listQuery{folder: folder, limit: limit, sort: model.DefaultSort(), filter: &model.Filter{}}
}

func mailPage(t *testing.T, c *Client, folder string, limit uint32) *model.MessagePage {
	t.Helper()
	return must(c.list(t.Context(), mailQuery(folder, limit)))(t)
}

// mailUIDs are the messages that f picks, in the order of their UIDs.
func mailUIDs(items []model.MessageSummary, f func(m *model.MessageSummary) bool) []uint32 {
	var uids []uint32
	for i := range items {
		if f(&items[i]) {
			uids = append(uids, items[i].UID)
		}
	}
	slices.Sort(uids)
	return uids
}

func anyMail(*model.MessageSummary) bool { return true }

func TestList(t *testing.T) {
	for name, change := range map[string]func(*Options){"without a copy": func(*Options) {}, "with one": withCopy("")} {
		t.Run(name, func(t *testing.T) {
			c, server := signIn(t, change)
			page := mailPage(t, c, "INBOX", 20)
			if page.Total < 50 || len(page.UIDs) != int(page.Total) || len(page.Items) != 20 || page.Threads != nil || page.Cached || page.Offline {
				t.Fatalf("%d of %d messages, %d UIDs", len(page.Items), page.Total, len(page.UIDs))
			}
			for i, m := range page.Items {
				if m.UID != page.UIDs[i] || m.Folder != "INBOX" || len(m.From) == 0 {
					t.Errorf("row %d is %+v", i, m)
				}
				if i > 0 && page.Items[i-1].Date < m.Date {
					t.Errorf("%q is newer than the one before", m.Subject)
				}
			}
			// The pages after it, and past the end.
			q := mailQuery("INBOX", 20)
			q.offset = 10
			if next := must(c.list(t.Context(), q))(t); next.Offset != 10 || next.Items[0].UID != page.UIDs[10] {
				t.Errorf("the page from 10 begins with %d", next.Items[0].UID)
			}
			q.offset = 4_000_000_000
			if past := must(c.list(t.Context(), q))(t); len(past.Items) != 0 || past.Total != page.Total {
				t.Errorf("%d messages past the end", len(past.Items))
			}
			if one := mailPage(t, c, "INBOX", 0); len(one.Items) != 1 {
				t.Errorf("a page of 0 has %d", len(one.Items))
			}

			q = mailQuery("INBOX", 500)
			q.sort = model.Sort{Field: model.SortSubject}
			if by := must(c.list(t.Context(), q))(t); len(by.Items) != int(page.Total) {
				t.Errorf("%d by subject", len(by.Items))
			}
			q.sort = model.DefaultSort()
			q.filter = &model.Filter{Text: "relatório", Scope: model.ScopeEverything}
			if found := must(c.list(t.Context(), q))(t); found.Total == 0 {
				t.Error("no message has relatório")
			}
			answered, unanswered := q, q
			answered.filter, unanswered.filter = &model.Filter{Answered: true}, &model.Filter{Unanswered: true}
			a, u := must(c.list(t.Context(), answered))(t), must(c.list(t.Context(), unanswered))(t)
			if u.Total == 0 || a.Total+u.Total != page.Total {
				t.Errorf("%d answered and %d not, of %d", a.Total, u.Total, page.Total)
			}

			wantError(t, errorOf(c.list(t.Context(), mailQuery("Nowhere", 5))), apperr.NotFound, "The folder does not exist.")

			// What arrives and what goes shows in the next answer.
			late := server.Deliver(alice, "INBOX", []byte("From: a@example.com\r\nSubject: late\r\nDate: Fri, 1 Jan 2999 00:00:00 +0000\r\n\r\nx\r\n"))
			if page := mailPage(t, c, "INBOX", 3); page.UIDs[0] != late || page.Items[0].Subject != "late" {
				t.Errorf("the newest is %q", page.Items[0].Subject)
			}
		})
	}
}

// One connection keeps the folder selected; what arrives there must show.
func TestReusedConnectionSeesNewMessages(t *testing.T) {
	c, server := signIn(t, func(o *Options) { o.PoolSize = 1 })
	before := mailPage(t, c, "Trash", 10).Total
	server.Deliver(alice, "Trash", []byte("From: a@example.com\r\nSubject: late\r\n\r\nx\r\n"))
	if after := mailPage(t, c, "Trash", 10).Total; after != before+1 {
		t.Errorf("%d messages, then %d", before, after)
	}
	if err := c.emptyFolder(t.Context(), "Trash"); err != nil {
		t.Fatal(err)
	}
	if left := mailPage(t, c, "Trash", 10).Total; left != 0 {
		t.Errorf("%d left", left)
	}
}

func TestSummaries(t *testing.T) {
	c, _ := signIn(t)
	uids := mailPage(t, c, "INBOX", 3).UIDs[:3]
	want := []uint32{uids[2], uids[0]}
	got := must(c.summaries(t.Context(), "INBOX", []uint32{uids[2], 4_000_000_000, uids[0]}))(t)
	if len(got) != 2 || got[0].UID != want[0] || got[1].UID != want[1] {
		t.Errorf("got %+v, want %d", got, want)
	}
	if none := must(c.summaries(t.Context(), "INBOX", nil))(t); len(none) != 0 {
		t.Errorf("%d for nothing", len(none))
	}
}

// The copy answers at once, and in place of a server that is gone.
func TestListFromTheCopy(t *testing.T) {
	c, server := signIn(t, withCopy(""))
	q := mailQuery("INBOX", 20)
	if page := c.listCached(q, false); page != nil {
		t.Errorf("%d messages before the first list", page.Total)
	}
	must(c.listFolders(t.Context(), false))(t)
	page := must(c.list(t.Context(), q))(t)
	cached := c.listCached(q, false)
	if cached == nil || !cached.Cached || cached.Offline || len(cached.Items) != 20 || cached.UIDs[0] != page.UIDs[0] {
		t.Fatalf("cached: %+v", cached)
	}
	// As much as the server would answer, and nothing for a mistake.
	if one := c.listCached(mailQuery("INBOX", 0), false); len(one.Items) != 1 {
		t.Errorf("a page of 0 has %d", len(one.Items))
	}
	bad := q
	bad.filter = &model.Filter{Query: &model.Query{Kind: model.QueryBefore, Date: "31/02/2026"}}
	if page := c.listCached(bad, false); page != nil {
		t.Errorf("a wrong date found %d", page.Total)
	}

	server.Shutdown()
	offline := must(c.list(t.Context(), q))(t)
	if !offline.Offline || offline.Cached || len(offline.Items) != 20 || offline.UIDs[0] != page.UIDs[0] {
		t.Errorf("offline: cached %v, offline %v, %d rows", offline.Cached, offline.Offline, len(offline.Items))
	}
	if page := c.listCached(q, false); page == nil || page.Cached || !page.Offline {
		t.Errorf("then the first answer is %+v", page)
	}
	if found := must(c.searchAll(t.Context(), &model.Filter{}))(t); len(found) == 0 {
		t.Error("the search finds nothing in the copy")
	}
	if rows := must(c.summaries(t.Context(), "INBOX", page.UIDs[:2]))(t); len(rows) != 2 {
		t.Errorf("%d rows", len(rows))
	}
	if folders := must(c.listFolders(t.Context(), true))(t); len(folders) == 0 {
		t.Error("no folders")
	}
}

func TestSearchOperators(t *testing.T) {
	c, _ := signIn(t)
	all := mailPage(t, c, "INBOX", maxPage)
	if len(all.Items) != int(all.Total) {
		t.Fatalf("%d of %d messages in one page", len(all.Items), all.Total)
	}
	search := func(q model.Query, sort model.Sort) *model.MessagePage {
		t.Helper()
		return must(c.list(t.Context(), listQuery{folder: "INBOX", limit: maxPage, sort: sort, filter: &model.Filter{Query: &q}}))(t)
	}
	not := func(q model.Query) model.Query { return model.Query{Kind: model.QueryNot, Term: &q} }
	and := func(q ...model.Query) model.Query { return model.Query{Kind: model.QueryAnd, Terms: q} }
	or := func(q ...model.Query) model.Query { return model.Query{Kind: model.QueryOr, Terms: q} }
	is := func(kind model.QueryKind) model.Query { return model.Query{Kind: kind} }

	files := func(m *model.MessageSummary) bool { return m.HasAttachments }
	flagged := func(m *model.MessageSummary) bool { return m.Flags.Flagged }
	unread := func(m *model.MessageSummary) bool { return !m.Flags.Seen }
	answered := func(m *model.MessageSummary) bool { return m.Flags.Answered }
	no := func(f func(*model.MessageSummary) bool) func(*model.MessageSummary) bool {
		return func(m *model.MessageSummary) bool { return !f(m) }
	}
	// FROM looks for the text in the whole header, name included.
	from := func(text string) func(m *model.MessageSummary) bool {
		return func(m *model.MessageSummary) bool {
			return slices.ContainsFunc(m.From, func(a model.Address) bool {
				return strings.Contains(strings.ToLower(model.Str(a.Name)+" "+a.Email), text)
			})
		}
	}
	first := strings.ToLower(all.Items[0].From[0].Email)
	i := slices.IndexFunc(all.Items, func(m model.MessageSummary) bool { return !from(first)(&m) })
	other := strings.ToLower(all.Items[i].From[0].Email)
	fromFirst, fromOther := model.Query{Kind: model.QueryFrom, Value: first}, model.Query{Kind: model.QueryFrom, Value: other}
	sizes := make([]uint32, 0, len(all.Items))
	for _, m := range all.Items {
		sizes = append(sizes, m.Size)
	}
	slices.Sort(sizes)
	middle := sizes[len(sizes)/2]

	for name, c := range map[string]struct {
		q    model.Query
		want func(m *model.MessageSummary) bool
	}{
		"files":            {is(model.QueryHasAttachment), files},
		"no files":         {not(is(model.QueryHasAttachment)), no(files)},
		"files or star":    {or(is(model.QueryHasAttachment), is(model.QueryFlagged)), func(m *model.MessageSummary) bool { return files(m) || flagged(m) }},
		"unread files":     {and(is(model.QueryHasAttachment), not(is(model.QueryRead))), func(m *model.MessageSummary) bool { return files(m) && unread(m) }},
		"unread":           {is(model.QueryUnread), unread},
		"read":             {is(model.QueryRead), no(unread)},
		"star":             {is(model.QueryFlagged), flagged},
		"no star":          {is(model.QueryUnflagged), no(flagged)},
		"answered":         {is(model.QueryAnswered), answered},
		"unanswered":       {is(model.QueryUnanswered), no(answered)},
		"sender":           {fromFirst, from(first)},
		"another sender":   {not(fromFirst), no(from(first))},
		"one of two":       {or(fromFirst, fromOther), func(m *model.MessageSummary) bool { return from(first)(m) || from(other)(m) }},
		"one of two, read": {and(or(fromFirst, fromOther), not(is(model.QueryUnread))), func(m *model.MessageSummary) bool { return (from(first)(m) || from(other)(m)) && !unread(m) }},
		"larger":           {model.Query{Kind: model.QueryLarger, Bytes: uint64(middle)}, func(m *model.MessageSummary) bool { return m.Size > middle }},
		"smaller":          {model.Query{Kind: model.QuerySmaller, Bytes: uint64(middle)}, func(m *model.MessageSummary) bool { return m.Size < middle }},
		"before 2999":      {model.Query{Kind: model.QueryBefore, Date: "2999-01-01"}, anyMail},
		"after 2999":       {model.Query{Kind: model.QueryAfter, Date: "2999-01-01"}, no(anyMail)},
	} {
		// Twice: what the first search learns of the attachments is kept.
		for range 2 {
			if got, want := mailUIDs(search(c.q, model.DefaultSort()).Items, anyMail), mailUIDs(all.Items, c.want); !slices.Equal(got, want) {
				t.Errorf("%s: %d, want %d", name, got, want)
			}
		}
	}
	// Files outside multipart/mixed: Apple Mail's, and an image on its own.
	for _, subject := range []string{"Orçamento no corpo do e-mail", "Foto do quadro"} {
		if i := slices.IndexFunc(all.Items, func(m model.MessageSummary) bool { return m.Subject == subject }); i < 0 || !all.Items[i].HasAttachments {
			t.Errorf("%q has no files", subject)
		}
	}
	for _, descending := range []bool{true, false} {
		found := search(is(model.QueryRead), model.Sort{Field: model.SortSize, Descending: descending}).Items
		if !slices.IsSortedFunc(found, func(a, b model.MessageSummary) int {
			if descending {
				a, b = b, a
			}
			return cmp.Compare(a.Size, b.Size)
		}) {
			t.Error("a search is not in the order asked for")
		}
	}

	// A day splits the folder.
	day := time.UnixMilli(all.Items[len(all.Items)/2].Date).UTC().Format(time.DateOnly)
	before := search(model.Query{Kind: model.QueryBefore, Date: day}, model.DefaultSort()).UIDs
	after := search(model.Query{Kind: model.QueryAfter, Date: day}, model.DefaultSort()).UIDs
	both := slices.Sorted(slices.Values(slices.Concat(before, after)))
	if !slices.Equal(both, mailUIDs(all.Items, anyMail)) {
		t.Errorf("%d before %s and %d after, of %d", len(before), day, len(after), all.Total)
	}
	for _, uid := range search(model.Query{Kind: model.QueryOn, Date: day}, model.DefaultSort()).UIDs {
		if !slices.Contains(after, uid) {
			t.Errorf("%d is on %s, but not after", uid, day)
		}
	}

	// Two words with an accent, together.
	i = slices.IndexFunc(all.Items, func(m model.MessageSummary) bool { return strings.Contains(m.Subject, "Migração do") })
	if i < 0 {
		t.Fatal("no Migração do")
	}
	hits := search(model.Query{Kind: model.QuerySubject, Value: "Migração do"}, model.DefaultSort())
	if hits.Total == 0 || slices.ContainsFunc(hits.Items, func(m model.MessageSummary) bool { return !strings.Contains(m.Subject, "Migração do") }) {
		t.Errorf("%d have the phrase", hits.Total)
	}

	// Every folder, the newest first.
	everywhere := func(q model.Query) []model.MessageSummary {
		t.Helper()
		return must(c.searchAll(t.Context(), &model.Filter{Query: &q}))(t)
	}
	found := everywhere(is(model.QueryHasAttachment))
	inHere := slices.DeleteFunc(slices.Clone(found), func(m model.MessageSummary) bool { return m.Folder != "INBOX" })
	if !slices.Equal(mailUIDs(inHere, anyMail), mailUIDs(all.Items, files)) || len(inHere) == len(found) {
		t.Errorf("%d with files in every folder, %d in the inbox", len(found), len(inHere))
	}
	if !slices.IsSortedFunc(found, func(a, b model.MessageSummary) int { return cmp.Compare(b.Date, a.Date) }) {
		t.Error("not the newest first")
	}

	bad := &model.Filter{Query: &model.Query{Kind: model.QueryBefore, Date: "31/02/2026"}}
	wantError(t, errorOf(c.searchAll(t.Context(), bad)), apperr.Invalid, "")
	wantError(t, errorOf(c.list(t.Context(), listQuery{folder: "INBOX", limit: 5, sort: model.DefaultSort(), filter: bad})), apperr.Invalid, "")
}

func TestSearchAllHasALimit(t *testing.T) {
	server := startServer(t, func(c *testserver.Config) { c.SeedDemoData = false })
	c := open(t, options(t, server, alice))
	for i := range maxFound + 20 {
		folder := []string{"INBOX", "Other"}[i%2]
		date := time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC).Format(time.RFC1123Z)
		server.Deliver(alice, folder, fmt.Appendf(nil, "From: a@example.com\r\nSubject: %d\r\nDate: %s\r\n\r\nneedle\r\n", i, date))
	}
	found := must(c.searchAll(t.Context(), &model.Filter{Text: "needle", Scope: model.ScopeEverything}))(t)
	if len(found) != maxFound || found[0].Subject != "319" || found[maxFound-1].Subject != "20" {
		t.Errorf("%d found, from %q to %q", len(found), found[0].Subject, found[len(found)-1].Subject)
	}
}

func TestConversationsInTheList(t *testing.T) {
	server := startServer(t)
	account := options(t, server, alice)
	byServer := open(t, account)
	// The same account grouped here, without the server's THREAD.
	byEngine := open(t, options(t, server, alice))
	byEngine.noServerThreads = true
	withRows := open(t, options(t, server, alice, withCopy("")))
	withRows.noServerThreads = true
	clients := map[string]*Client{"server": byServer, "engine": byEngine, "copy": withRows}

	flat := mailPage(t, byServer, "INBOX", maxPage)
	at := func(uid uint32) int { return slices.Index(flat.UIDs, uid) }
	var migration []uint32 // four messages linked by References
	for _, m := range flat.Items {
		if strings.Contains(m.Subject, "Migração do servidor") {
			migration = append(migration, m.UID)
		}
	}
	if len(migration) != 4 {
		t.Fatalf("%d messages in the conversation of the demo", len(migration))
	}
	conversationOf := func(threads [][]uint32, uid uint32) []uint32 {
		i := slices.IndexFunc(threads, func(list []uint32) bool { return slices.Contains(list, uid) })
		if i < 0 {
			t.Fatalf("%d is in no conversation", uid)
		}
		return threads[i]
	}

	q := mailQuery("INBOX", maxPage)
	for name, c := range clients {
		page := must(c.listConversations(t.Context(), q))(t)
		if page.Threads == nil {
			t.Fatalf("%s: not grouped", name)
		}
		threads := *page.Threads
		if !slices.Equal(page.UIDs, slices.Concat(threads...)) || page.Total != flat.Total ||
			!slices.Equal(slices.Sorted(slices.Values(page.UIDs)), slices.Sorted(slices.Values(flat.UIDs))) {
			t.Errorf("%s: not every message once", name)
		}
		if len(threads) >= len(flat.UIDs) {
			t.Errorf("%s: %d conversations of %d messages", name, len(threads), len(flat.UIDs))
		}
		if !slices.IsSortedFunc(threads, func(a, b []uint32) int { return cmp.Compare(at(a[0]), at(b[0])) }) {
			t.Errorf("%s: a conversation is not where its newest message is", name)
		}
		for _, thread := range threads {
			if !slices.IsSortedFunc(thread, func(a, b uint32) int { return cmp.Compare(at(a), at(b)) }) {
				t.Errorf("%s: %d is not in the order of the list", name, thread)
			}
		}
		if got := conversationOf(threads, migration[0]); !slices.Equal(got, migration) {
			t.Errorf("%s: %d, want %d", name, got, migration)
		}
		for i, m := range page.Items {
			if m.UID != page.UIDs[i] {
				t.Errorf("%s: row %d is %d, not %d", name, i, m.UID, page.UIDs[i])
			}
		}
	}

	// New mail joins its conversation: by References, and by its subject when
	// the sender's program does not write any.
	now := time.Now().UTC().Format(time.RFC1123Z)
	deliver := func(id, extra string) uint32 {
		return server.Deliver(alice, "INBOX", []byte("From: Carlos Pereira <carlos.pereira@acme.com.br>\r\nTo: "+alice+
			"\r\nSubject: Re: Migração do servidor de e-mail\r\nDate: "+now+"\r\nMessage-ID: <"+id+">\r\n"+extra+"\r\nMais uma coisa.\r\n"))
	}
	late := deliver("late@acme.com.br", "In-Reply-To: <migracao-4.seed@acme.com.br>\r\nReferences: <migracao-1.seed@acme.com.br> <migracao-4.seed@acme.com.br>\r\n")
	orphan := deliver("orphan@acme.com.br", "")
	for name, c := range clients {
		page := must(c.listConversations(t.Context(), mailQuery("INBOX", 50)))(t)
		got := conversationOf(*page.Threads, migration[0])
		if len(got) != 6 || !slices.Contains(got, late) || !slices.Contains(got, orphan) || !slices.Equal((*page.Threads)[0], got) {
			t.Errorf("%s: %d after %d and %d arrived", name, got, late, orphan)
		}
	}
	if cached := withRows.listCached(mailQuery("INBOX", 50), true); cached == nil || !slices.Contains((*cached.Threads)[0], late) {
		t.Errorf("the copy groups them as %+v", cached)
	}

	// A search is grouped among what it found.
	q.filter = &model.Filter{Unread: true}
	unread := must(byServer.list(t.Context(), q))(t)
	page := must(byServer.listConversations(t.Context(), q))(t)
	if !slices.Equal(slices.Sorted(slices.Values(page.UIDs)), slices.Sorted(slices.Values(unread.UIDs))) {
		t.Errorf("unread: %d, grouped %d", unread.UIDs, page.UIDs)
	}

	// Through the API: threads only when asked for, and in a search of every
	// folder as places in the list.
	type answer struct {
		Items   []model.MessageSummary `json:"items"`
		Threads *[][]int               `json:"threads"`
		UIDs    []uint32               `json:"uids"`
		Total   int                    `json:"total"`
	}
	grouped := rpc[answer](t, byServer, "messages.list", `{"folder":"INBOX","group":true,"limit":5}`)
	if grouped.Threads == nil || len(grouped.UIDs) != grouped.Total {
		t.Errorf("grouped: %+v", grouped)
	}
	if plain := rpc[map[string]any](t, byServer, "messages.list", `{"folder":"INBOX","limit":5}`); plain["threads"] != nil {
		t.Errorf("threads: %v", plain["threads"])
	}
	found := rpc[answer](t, byServer, "messages.searchAll", `{"filter":{"text":"Migração do servidor"},"group":true}`)
	if found.Threads == nil || len(slices.Concat(*found.Threads...)) != len(found.Items) {
		t.Fatalf("found: %+v", found)
	}
	folders := map[string]bool{}
	for _, i := range (*found.Threads)[0] {
		folders[found.Items[i].Folder] = true
	}
	if !folders["INBOX"] || !folders["Sent"] {
		t.Errorf("the first conversation is in %v", folders)
	}
	if plain := rpc[[]model.MessageSummary](t, byServer, "messages.searchAll", `{"filter":{"text":"Migração do servidor"}}`); len(plain) != len(found.Items) {
		t.Errorf("%d not grouped, %d grouped", len(plain), len(found.Items))
	}
}

func TestSavedSearches(t *testing.T) {
	c, _ := signIn(t)
	list := rpc[model.MessagePage](t, c, "messages.list", `{"folder":"INBOX","limit":500,"filter":{"query":{"kind":"and","terms":[
		{"kind":"hasAttachment"},{"kind":"not","term":{"kind":"larger","bytes":100000000}}]}}}`)
	if len(list.Items) == 0 || len(mailUIDs(list.Items, func(m *model.MessageSummary) bool { return !m.HasAttachments })) > 0 {
		t.Errorf("%d with files", len(list.Items))
	}
	if saved := rpc[[]model.SavedSearch](t, c, "searches.list", `{}`); len(saved) != 0 {
		t.Errorf("saved: %+v", saved)
	}
	first := rpc[model.SavedSearch](t, c, "searches.save", `{"search":{"name":"Anexos","query":"has:attachment in:all","scope":"everything"}}`)
	if e := rpcError(t, c, "searches.save", `{"search":{"name":"anexos","query":"x"}}`); e.Kind != apperr.Invalid {
		t.Errorf("the same name again: %v", e)
	}
	rpc[any](t, c, "searches.save", fmt.Sprintf(`{"search":{"id":%q,"name":"Com anexos","query":"has:attachment in:all","scope":"everything"}}`, first.ID))
	if saved := rpc[[]model.SavedSearch](t, c, "searches.list", `{}`); len(saved) != 1 || saved[0].Name != "Com anexos" || saved[0].Scope != model.ScopeEverything {
		t.Errorf("saved: %+v", saved)
	}
	rpc[any](t, c, "searches.delete", fmt.Sprintf(`{"id":%q}`, first.ID))
	if saved := rpc[[]model.SavedSearch](t, c, "searches.list", `{}`); len(saved) != 0 {
		t.Errorf("saved: %+v", saved)
	}
}

func TestListOverRPC(t *testing.T) {
	c, _ := signIn(t)
	if folders := rpc[[]map[string]any](t, c, "folders.list", `{}`); len(folders) <= 5 {
		t.Errorf("%d folders", len(folders))
	}
	page := rpc[map[string]any](t, c, "messages.list", `{"folder":"INBOX","limit":5}`)
	if items, _ := page["items"].([]any); len(items) != 5 {
		t.Errorf("%d messages", len(items))
	}
	if quota := rpc[map[string]float64](t, c, "quota.get", `{}`); quota["limit"] <= 0 {
		t.Errorf("quota %v", quota)
	}
}

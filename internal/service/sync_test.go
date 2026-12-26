package service

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// newestFirst is a page of a folder as it opens.
func newestFirst(folder string, limit uint32) listQuery {
	return listQuery{folder: folder, limit: limit, sort: model.DefaultSort(), filter: &model.Filter{}}
}

func listOf(t *testing.T, c *Client, folder string, limit uint32) *model.MessagePage {
	t.Helper()
	page := must(c.list(t.Context(), newestFirst(folder, limit)))(t)
	if page.Cached {
		t.Fatalf("the server's list of %s is marked as cached", folder)
	}
	return page
}

// otherDevice is another client of alice, without a copy.
func otherDevice(t *testing.T, server *testserver.Server) *Client {
	t.Helper()
	return open(t, options(t, server, alice, func(o *Options) { o.PoolSize = 1 }))
}

func rowOf(items []model.MessageSummary, uid uint32) *model.MessageSummary {
	if i := slices.IndexFunc(items, func(m model.MessageSummary) bool { return m.UID == uid }); i >= 0 {
		return &items[i]
	}
	return nil
}

func uidsOfRows(items []model.MessageSummary) []uint32 {
	var out []uint32
	for _, m := range items {
		out = append(out, m.UID)
	}
	return out
}

// keptIn are the UIDs of a folder in the copy, whatever its UIDVALIDITY.
func keptIn(t *testing.T, c *Client, folder string) (cache.FolderState, []uint32) {
	t.Helper()
	state, ok, err := c.local().FolderState(folder)
	if err != nil || !ok {
		t.Fatalf("%s is not in the copy: %v", folder, err)
	}
	return state, must(c.local().UIDs(folder, state.UIDValidity))(t)
}

func TestCopyFollowsFlagsRemovalsAndUIDValidity(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	c, server := signIn(t, withCopy(dir))
	highest := func() uint64 {
		t.Helper()
		modSeq, ok := server.HighestModSeq(alice, "INBOX")
		if !ok {
			t.Fatal("no inbox")
		}
		return modSeq
	}
	page := listOf(t, c, "INBOX", 30)
	if page.Offline || len(page.Items) != 30 {
		t.Fatalf("%d rows, offline %v", len(page.Items), page.Offline)
	}
	first, kept := keptIn(t, c, "INBOX")
	if first.UIDValidity != page.UIDValidity || first.ModSeq != highest() || len(kept) != 30 {
		t.Errorf("%d kept, state %+v, server at %d", len(kept), first, highest())
	}

	// The copy answers at once with the same rows. (Messages of the same
	// second may be in another order than the server's.)
	cached := c.listCached(newestFirst("INBOX", 30), false)
	if cached == nil || !cached.Cached || cached.Offline || cached.Total != 30 || cached.UIDValidity != page.UIDValidity {
		t.Fatalf("cached page %+v", cached)
	}
	if !slices.Equal(sortedUIDs(uidsOfRows(cached.Items)), sortedUIDs(uidsOfRows(page.Items))) {
		t.Error("the copy has other rows than the server")
	}

	// Another device flags one message and deletes another.
	other := otherDevice(t, server)
	flagged, gone := page.Items[2], page.Items[5].UID
	change := flagChange{Flagged: model.Ptr(!flagged.Flags.Flagged)}
	if err := other.setFlags(ctx, "INBOX", []uint32{flagged.UID}, change); err != nil {
		t.Fatal(err)
	}
	must(other.deleteMessages(ctx, "INBOX", []uint32{gone}, true))(t)

	// The copy shows the old state until the server is asked.
	stale := c.listCached(newestFirst("INBOX", 30), false)
	if m := rowOf(stale.Items, flagged.UID); m == nil || m.Flags.Flagged != flagged.Flags.Flagged || rowOf(stale.Items, gone) == nil {
		t.Error("the copy knows more than it was told")
	}
	fresh := listOf(t, c, "INBOX", 30)
	if m := rowOf(fresh.Items, flagged.UID); m == nil || m.Flags.Flagged == flagged.Flags.Flagged {
		t.Errorf("flag not followed: %+v", m)
	}
	if rowOf(fresh.Items, gone) != nil || slices.Contains(fresh.UIDs, gone) {
		t.Error("a deleted message is still listed")
	}
	state, kept := keptIn(t, c, "INBOX")
	if slices.Contains(kept, gone) {
		t.Error("a deleted message is still kept")
	}
	rows, _ := c.summariesFromCopy("INBOX", []uint32{flagged.UID})
	if len(rows) != 1 || rows[0].Flags.Flagged == flagged.Flags.Flagged {
		t.Errorf("the copy has the old flags: %+v", rows)
	}
	// The mark moved on, at most to the server's: a folder that stays
	// selected does not hear of HIGHESTMODSEQ again, and a lower mark is safe.
	if state.ModSeq <= first.ModSeq || state.ModSeq > highest() {
		t.Errorf("mark %d, was %d, server at %d", state.ModSeq, first.ModSeq, highest())
	}

	// A new sign-in with the same copy: the SELECT brings what changed while
	// it was away.
	c.Close()
	read, goneToo := page.Items[7].UID, page.Items[8].UID
	if err := other.setFlags(ctx, "INBOX", []uint32{read}, flagChange{Seen: model.Ptr(true), Flagged: model.Ptr(true)}); err != nil {
		t.Fatal(err)
	}
	must(other.deleteMessages(ctx, "INBOX", []uint32{goneToo}, true))(t)
	c = open(t, options(t, server, alice, withCopy(dir)))
	if _, kept := keptIn(t, c, "INBOX"); !slices.Contains(kept, goneToo) {
		t.Error("the copy did not survive the sign-out")
	}
	again := listOf(t, c, "INBOX", 30)
	if m := rowOf(again.Items, read); m == nil || !m.Flags.Seen || !m.Flags.Flagged {
		t.Errorf("missed the flags set meanwhile: %+v", m)
	}
	if state, kept := keptIn(t, c, "INBOX"); slices.Contains(kept, goneToo) || state.ModSeq != highest() {
		t.Errorf("state %+v, server at %d", state, highest())
	}

	// A new UIDVALIDITY: every row of the folder goes.
	validity := server.ResetUIDValidity(alice, "INBOX")
	listOf(t, c, "Sent", 10)
	reset := listOf(t, c, "INBOX", 10)
	if reset.UIDValidity != validity || validity == page.UIDValidity {
		t.Errorf("UIDVALIDITY %d, server %d, before %d", reset.UIDValidity, validity, page.UIDValidity)
	}
	if state, kept := keptIn(t, c, "INBOX"); state.UIDValidity != validity || len(kept) != 10 {
		t.Errorf("state %+v, %d kept", state, len(kept))
	}
	cached = c.listCached(newestFirst("INBOX", 50), false)
	if cached.UIDValidity != validity || cached.Total != 10 {
		t.Errorf("cached: UIDVALIDITY %d, %d messages", cached.UIDValidity, cached.Total)
	}
}

// A folder that stays selected learns of removed messages too, and of the
// newest one in particular, which "1:*" does not name any more.
func TestCopyForgetsRemovedNewest(t *testing.T) {
	ctx := t.Context()
	c, server := signIn(t, withCopy(""), func(o *Options) { o.PoolSize = 1 })
	other := otherDevice(t, server)
	page := listOf(t, c, "INBOX", 20)
	uids := sortedUIDs(uidsOfRows(page.Items))
	for range 3 {
		newest := uids[len(uids)-1]
		uids = uids[:len(uids)-1]
		// Removed and then something else changed, so the mark goes past it.
		must(other.deleteMessages(ctx, "INBOX", []uint32{newest}, true))(t)
		if err := other.setFlags(ctx, "INBOX", uids[:1], flagChange{Flagged: model.Ptr(len(uids)%2 == 0)}); err != nil {
			t.Fatal(err)
		}
		// Not a list, which would compare every UID.
		must(c.summaries(ctx, "INBOX", uids[:2]))(t)
		if _, kept := keptIn(t, c, "INBOX"); !slices.Equal(kept, uids) {
			t.Fatalf("removed %d, kept %v, want %v", newest, kept, uids)
		}
	}
}

func TestCopyWithoutCondstore(t *testing.T) {
	ctx := t.Context()
	server := startServer(t)
	server.SetCondstore(false)
	dir := t.TempDir()
	c := open(t, options(t, server, alice, withCopy(dir)))
	page := listOf(t, c, "INBOX", 20)
	if state, _ := keptIn(t, c, "INBOX"); state.ModSeq != 0 {
		t.Errorf("a mark without CONDSTORE: %+v", state)
	}
	other := otherDevice(t, server)
	set := func(c *Client, uid uint32, change flagChange) {
		t.Helper()
		if err := c.setFlags(ctx, "INBOX", []uint32{uid}, change); err != nil {
			t.Fatal(err)
		}
	}
	changed, gone := page.Items[1], page.Items[3].UID
	set(other, changed.UID, flagChange{Seen: model.Ptr(!changed.Flags.Seen)})
	must(other.deleteMessages(ctx, "INBOX", []uint32{gone}, true))(t)

	// The rows shown get their flags again, and the full list drops the
	// message that is gone.
	fresh := listOf(t, c, "INBOX", 20)
	if m := rowOf(fresh.Items, changed.UID); m == nil || m.Flags.Seen == changed.Flags.Seen || rowOf(fresh.Items, gone) != nil {
		t.Error("the list is not up to date")
	}
	if _, kept := keptIn(t, c, "INBOX"); slices.Contains(kept, gone) {
		t.Error("a deleted message is still kept")
	}
	// Rows scrolled into view too, gone or not.
	set(other, changed.UID, flagChange{Flagged: model.Ptr(true)})
	goneToo := page.Items[6].UID
	must(other.deleteMessages(ctx, "INBOX", []uint32{goneToo}, true))(t)
	rows := must(c.summaries(ctx, "INBOX", []uint32{goneToo, changed.UID, changed.UID}))(t)
	if len(rows) != 1 || !rows[0].Flags.Flagged {
		t.Errorf("rows %+v", rows)
	}
	if _, kept := keptIn(t, c, "INBOX"); slices.Contains(kept, goneToo) {
		t.Error("a message found gone is still kept")
	}

	// The user's own changes reach the copy at once.
	set(c, changed.UID, flagChange{Flagged: model.Ptr(false)})
	if m := rowOf(c.listCached(newestFirst("INBOX", 20), false).Items, changed.UID); m == nil || m.Flags.Flagged {
		t.Errorf("the copy has the old flags: %+v", m)
	}
	moved := page.Items[4].UID
	must(c.archive(ctx, "INBOX", []uint32{moved}))(t)
	if _, kept := keptIn(t, c, "INBOX"); slices.Contains(kept, moved) {
		t.Error("an archived message is still kept")
	}

	// The server learns CONDSTORE: before there is a mark, every row is
	// checked, not only those shown.
	c.Close()
	late, lost := page.Items[9], page.Items[10].UID
	set(other, late.UID, flagChange{Flagged: model.Ptr(!late.Flags.Flagged)})
	must(other.deleteMessages(ctx, "INBOX", []uint32{lost}, true))(t)
	server.SetCondstore(true)
	c = open(t, options(t, server, alice, withCopy(dir)))
	must(c.summaries(ctx, "INBOX", []uint32{changed.UID}))(t)
	state, kept := keptIn(t, c, "INBOX")
	if highest, _ := server.HighestModSeq(alice, "INBOX"); state.ModSeq != highest || slices.Contains(kept, lost) {
		t.Errorf("state %+v, server at %d", state, highest)
	}
	if rows, _ := c.summariesFromCopy("INBOX", []uint32{late.UID}); len(rows) != 1 || rows[0].Flags.Flagged == late.Flags.Flagged {
		t.Errorf("a row not shown kept its old flags: %+v", rows)
	}
}

// CONDSTORE alone tells which flags changed, and nothing of what was removed.
func TestCopyWithoutQResync(t *testing.T) {
	ctx := t.Context()
	server := startServer(t)
	at := editingProxy(t, server.IMAPAddr(), func(line string) string { return line },
		func(line string) string { return strings.Replace(line, " QRESYNC", "", 1) })
	c := open(t, options(t, server, alice, withCopy(""), func(o *Options) { o.Account.IMAP = at }))
	uids := sortedUIDs(uidsOfRows(listOf(t, c, inbox, 20).Items))
	if state, _ := keptIn(t, c, inbox); state.ModSeq == 0 {
		t.Fatal("no mark")
	}
	other := otherDevice(t, server)
	for _, i := range []int{len(uids) - 1, 3} {
		if err := other.setFlags(ctx, inbox, uids[1:2], flagChange{Flagged: model.Ptr(i == 3)}); err != nil {
			t.Fatal(err)
		}
		must(other.deleteMessages(ctx, inbox, uids[i:i+1], true))(t)
		uids = slices.Delete(uids, i, i+1)
		rows := must(c.summaries(ctx, inbox, uids[1:2]))(t)
		if len(rows) != 1 || rows[0].Flags.Flagged != (i == 3) {
			t.Errorf("%+v", rows)
		}
		if _, kept := keptIn(t, c, inbox); !slices.Equal(kept, uids) {
			t.Errorf("kept %v, want %v", kept, uids)
		}
	}
}

// A server that rebuilt its index counts from the start again, with the same
// UIDs: what changed before it reaches the old mark is not missed.
func TestCopyWhenTheServerCountsAgain(t *testing.T) {
	ctx := t.Context()
	server := startServer(t)
	dir := t.TempDir()
	c := open(t, options(t, server, alice, withCopy(dir)))
	page := listOf(t, c, inbox, 20)
	c.Close()
	other := otherDevice(t, server)
	changed, gone := page.Items[2], page.Items[5].UID
	if err := other.setFlags(ctx, inbox, []uint32{changed.UID}, flagChange{Flagged: model.Ptr(!changed.Flags.Flagged)}); err != nil {
		t.Fatal(err)
	}
	must(other.deleteMessages(ctx, inbox, []uint32{gone}, true))(t)

	since := regexp.MustCompile(`(QRESYNC \(\d+|CHANGEDSINCE) \d+`)
	highest := regexp.MustCompile(`\[HIGHESTMODSEQ \d+\]`)
	at := editingProxy(t, server.IMAPAddr(),
		// Nothing changed after a time that has not come yet.
		func(line string) string { return since.ReplaceAllString(line, "$1 999999999") },
		func(line string) string { return highest.ReplaceAllString(line, "[HIGHESTMODSEQ 2]") })
	c = open(t, options(t, server, alice, withCopy(dir), func(o *Options) { o.Account.IMAP = at }))
	rows := must(c.summaries(ctx, inbox, []uint32{changed.UID, gone}))(t)
	if len(rows) != 1 || rows[0].Flags.Flagged == changed.Flags.Flagged {
		t.Errorf("rows %+v", rows)
	}
	if state, kept := keptIn(t, c, inbox); state.ModSeq != 2 || slices.Contains(kept, gone) || len(kept) != 19 {
		t.Errorf("state %+v, %d kept", state, len(kept))
	}
}

// A server that cannot remember names every UID that is free.
func TestRemoveVanished(t *testing.T) {
	local := must(cache.Open("", 50))(t)
	defer local.Close()
	sel := imap.Selected{Path: "INBOX", UIDValidity: 7}
	var items []model.MessageSummary
	for uid := range uint32(10) {
		items = append(items, model.MessageSummary{Folder: sel.Path, UID: 1000 * (uid + 1)})
	}
	if err := local.PutSummaries(sel.Path, sel.UIDValidity, items); err != nil {
		t.Fatal(err)
	}
	var free []uint32
	for uid := uint32(1); uid < 9000; uid++ {
		if uid != 5000 {
			free = append(free, uid)
		}
	}
	if err := removeVanished(local, sel, free); err != nil {
		t.Fatal(err)
	}
	if kept := must(local.UIDs(sel.Path, sel.UIDValidity))(t); !slices.Equal(kept, []uint32{5000, 9000, 10000}) {
		t.Errorf("kept %v", kept)
	}
	if err := removeVanished(local, sel, []uint32{9000, 1}); err != nil {
		t.Fatal(err)
	}
	if kept := must(local.UIDs(sel.Path, sel.UIDValidity))(t); !slices.Equal(kept, []uint32{5000, 10000}) {
		t.Errorf("kept %v", kept)
	}
}

func words(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func longWord(t *testing.T, text string, size int, wanted func(string) bool) string {
	t.Helper()
	for _, word := range words(text) {
		if len([]rune(word)) >= size && (wanted == nil || wanted(word)) {
			return word
		}
	}
	t.Fatalf("no word of %d letters in %q", size, text)
	return ""
}

func TestCopySearchAndTurningItOff(t *testing.T) {
	ctx := t.Context()
	c, _ := signIn(t, withCopy(""))
	page := listOf(t, c, "INBOX", 60)
	cached := func(filter model.Filter) *model.MessagePage {
		q := newestFirst("INBOX", 50)
		q.filter = &filter
		return c.listCached(q, false)
	}

	// Subjects and people are found as soon as the rows are kept.
	i := slices.IndexFunc(page.Items, func(m model.MessageSummary) bool {
		return slices.ContainsFunc(words(m.Subject), func(w string) bool { return len(w) >= 6 })
	})
	target := page.Items[i]
	word := longWord(t, target.Subject, 6, nil)
	if found := cached(model.Filter{Text: word, Scope: model.ScopeSubject}); !slices.Contains(found.UIDs, target.UID) {
		t.Errorf("%q does not find %q", word, target.Subject)
	}
	sender, _, _ := strings.Cut(target.From[0].Email, "@")
	found := cached(model.Filter{Query: &model.Query{Kind: model.QueryFrom, Value: sender}})
	if !slices.Contains(found.UIDs, target.UID) {
		t.Errorf("from:%s does not find its message", sender)
	}
	for _, m := range found.Items {
		if !strings.Contains(strings.ToLower(m.From[0].Email+" "+model.Str(m.From[0].Name)), strings.ToLower(sender)) {
			t.Errorf("from:%s finds %+v", sender, m.From)
		}
	}
	if cached(model.Filter{Query: &model.Query{Kind: model.QueryKeyword, Value: "x) OR (ALL"}}) != nil {
		t.Error("a bad query got a page")
	}

	// The text of a message only once it was read.
	m := must(c.message(ctx, "INBOX", target.UID, reading{}))(t)
	inBody := longWord(t, model.Str(m.Text), 7, func(w string) bool {
		return !strings.Contains(strings.ToLower(target.Subject), strings.ToLower(w))
	})
	hits, ok := c.searchCopy(&model.Filter{Text: inBody, Scope: model.ScopeBody}, maxFound)
	if !ok || rowOf(hits, target.UID) == nil {
		t.Errorf("%q does not find the message with it: %+v", inBody, hits)
	}

	// As the interface asks for it: the copy first, then the server.
	must(c.listFolders(ctx, false))(t)
	search := fmt.Sprintf(`{"filter": {"text": %q}, "cached": true`, word)
	if hits := rpc[[]model.MessageSummary](t, c, "messages.searchAll", search+"}"); rowOf(hits, target.UID) == nil {
		t.Errorf("%d results without the message", len(hits))
	}
	if g := rpc[model.GroupedResults](t, c, "messages.searchAll", search+`, "group": true}`); len(g.Threads) == 0 || rowOf(g.Items, target.UID) == nil {
		t.Errorf("grouped %+v", g.Threads)
	}
	unread := rpc[model.MessagePage](t, c, "messages.list", `{"folder": "INBOX", "filter": {"unread": true}, "cached": true}`)
	if !unread.Cached || len(unread.Items) == 0 || slices.ContainsFunc(unread.Items, func(m model.MessageSummary) bool { return m.Flags.Seen }) {
		t.Errorf("%d unread, cached %v", len(unread.Items), unread.Cached)
	}
	if grouped := rpc[model.MessagePage](t, c, "messages.list", `{"folder": "INBOX", "group": true, "cached": true}`); grouped.Threads == nil {
		t.Error("not grouped")
	}
	isNull := func(what, params string) {
		t.Helper()
		if v := rpc[jsontext.Value](t, c, "messages.list", params); string(v) != "null" {
			t.Errorf("%s: %s", what, v)
		}
	}
	isNull("a folder that is not kept", `{"folder": "Nowhere", "cached": true}`)

	status := rpc[cache.Status](t, c, "cache.status", "{}")
	if !status.Available || !status.Enabled || status.Messages < 60 || status.Bodies != 1 {
		t.Errorf("status %+v", status)
	}
	if s := rpc[cache.Status](t, c, "cache.configure", `{"maxMb": 1}`); s.MaxMB != cache.MinMaxMB {
		t.Errorf("limit %d", s.MaxMB)
	}
	if s := rpc[cache.Status](t, c, "cache.clear", "{}"); s.Messages != 0 {
		t.Errorf("%d messages after clearing", s.Messages)
	}
	isNull("a copy that was cleared", `{"folder": "INBOX", "cached": true}`)
	if s := rpc[cache.Status](t, c, "cache.configure", `{"enabled": false}`); s.Enabled || c.local() != nil {
		t.Errorf("status %+v", s)
	}
	isNull("a copy that is off", `{"folder": "INBOX", "cached": true}`)
	if v := rpc[jsontext.Value](t, c, "messages.searchAll", `{"filter": {}, "cached": true}`); string(v) != "null" {
		t.Errorf("a search without a copy: %s", v)
	}
	// Everything works as before without it.
	if page := listOf(t, c, "INBOX", 10); len(page.Items) != 10 {
		t.Errorf("%d rows", len(page.Items))
	}
	if s := rpc[cache.Status](t, c, "cache.configure", `{"enabled": true}`); !s.Enabled {
		t.Errorf("status %+v", s)
	}
	listOf(t, c, "INBOX", 10)
	if _, kept := keptIn(t, c, "INBOX"); len(kept) != 10 {
		t.Errorf("%d kept", len(kept))
	}
}

func TestCopyAnswersOffline(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	server := startServer(t)
	o := options(t, server, alice, withCopy(dir))
	c := open(t, o)
	must(c.listFolders(ctx, true))(t)
	page := listOf(t, c, "INBOX", 20)
	grouped := must(c.listConversations(ctx, newestFirst("INBOX", 20)))(t)
	opened := page.Items[slices.IndexFunc(page.Items, func(m model.MessageSummary) bool { return !m.Flags.Seen })].UID
	read := must(c.message(ctx, "INBOX", opened, reading{}))(t)
	events, cancel := c.Subscribe()
	defer cancel()

	server.Shutdown()

	offline := must(c.list(ctx, newestFirst("INBOX", 20)))(t)
	if !offline.Offline || offline.Cached || len(offline.Items) != 20 || !c.isOffline() {
		t.Errorf("%d rows, offline %v, cached %v", len(offline.Items), offline.Offline, offline.Cached)
	}
	if e := waitEvent[model.EventConnection](t, events, nil); e.Online {
		t.Error("online")
	}
	// Answered at once now.
	started := time.Now()
	if page := must(c.list(ctx, newestFirst("INBOX", 20)))(t); !page.Offline || time.Since(started) > time.Second {
		t.Errorf("offline %v after %v", page.Offline, time.Since(started))
	}
	if page := c.listCached(newestFirst("INBOX", 20), false); page == nil || !page.Offline || page.Cached {
		t.Errorf("the cached page does not say that it is offline")
	}
	if folders := must(c.listFolders(ctx, true))(t); len(folders) == 0 {
		t.Error("no folders")
	}
	together := must(c.listConversations(ctx, newestFirst("INBOX", 20)))(t)
	if !together.Offline || together.Threads == nil || len(*together.Threads) > len(*grouped.Threads) || len(together.Items) != 20 ||
		!slices.Equal(slices.Concat(*together.Threads...), together.UIDs) {
		t.Errorf("%d rows, threads %v", len(together.Items), together.Threads)
	}
	again := must(c.message(ctx, "INBOX", opened, reading{markSeen: true}))(t)
	if model.Str(again.Text) != model.Str(read.Text) || again.Flags.Seen {
		t.Errorf("read offline: seen %v, text %q", again.Flags.Seen, model.Str(again.Text))
	}
	if rows := must(c.summaries(ctx, "INBOX", page.UIDs[:5]))(t); !slices.Equal(uidsOfRows(rows), page.UIDs[:5]) {
		t.Errorf("rows %v", uidsOfRows(rows))
	}
	word := longWord(t, page.Items[0].Subject, 4, nil)
	if found := must(c.searchAll(ctx, &model.Filter{Text: word}))(t); rowOf(found, page.Items[0].UID) == nil {
		t.Errorf("%q finds %v", word, uidsOfRows(found))
	}
	// A message never opened is not there, and changes need the server.
	never := page.Items[slices.IndexFunc(page.Items, func(m model.MessageSummary) bool { return m.UID != opened })].UID
	_, err := c.message(ctx, "INBOX", never, reading{})
	wantError(t, err, apperr.Network, "")
	wantError(t, c.setFlags(ctx, "INBOX", []uint32{opened}, flagChange{Flagged: model.Ptr(true)}), apperr.Network, "")
	if !rpc[cache.Status](t, c, "cache.status", "{}").Offline {
		t.Error("the status does not say that it is offline")
	}

	// Signing in while the server is away opens from the copy.
	c.Close()
	o.Store = newStore(t)
	o.Account.IMAP = unreachable(t)
	back := open(t, o)
	if !back.isOffline() {
		t.Error("online with nobody there")
	}
	if page := must(back.list(ctx, newestFirst("INBOX", 20)))(t); !page.Offline || len(page.Items) != 20 {
		t.Errorf("%d rows, offline %v", len(page.Items), page.Offline)
	}
}

// Conversations are grouped without asking the server for what the copy has.
func TestCopyKnowsConversations(t *testing.T) {
	c, _ := signIn(t, withCopy(""))
	c.noServerThreads = true
	page := listOf(t, c, "INBOX", maxPage)
	if left := c.linksFromCopy("INBOX", page.UIDValidity, append(slices.Clone(page.UIDs), 999999)); !slices.Equal(left, []uint32{999999}) {
		t.Errorf("the copy lacks the links of %v", left)
	}
	if left := c.threads.Missing("INBOX", page.UIDValidity, page.UIDs); len(left) > 0 {
		t.Errorf("not told: %v", left)
	}
	// From the kept rows, before the folder was ever grouped, and after.
	before := c.listCached(newestFirst("INBOX", maxPage), true)
	must(c.listConversations(t.Context(), newestFirst("INBOX", maxPage)))(t)
	after := c.listCached(newestFirst("INBOX", maxPage), true)
	if len(*before.Threads) == int(before.Total) || fmt.Sprint(*before.Threads) != fmt.Sprint(*after.Threads) {
		t.Errorf("before\n%v\nafter\n%v", *before.Threads, *after.Threads)
	}
	if other := c.linksFromCopy("Nowhere", 1, []uint32{1}); len(other) != 1 {
		t.Error("links of a folder nobody has")
	}
}

func TestCopyKeepsNoTextOfEncryptedMail(t *testing.T) {
	c, _ := signIn(t, withCopy(""))
	uid := listOf(t, c, "INBOX", 1).Items[0].UID
	finds := func(word string) bool {
		t.Helper()
		found, ok := c.searchCopy(&model.Filter{Text: word, Scope: model.ScopeBody}, 10)
		return ok && rowOf(found, uid) != nil
	}
	m := &model.Message{MessageSummary: model.MessageSummary{Folder: "INBOX", UID: uid}}
	c.keepText(m)
	if c.local().HasText("INBOX", uid) {
		t.Error("text of a message that has none")
	}
	m.HTML = model.Ptr("<p>Oi, <b>jabuticaba</b></p>")
	c.keepText(m)
	if !finds("jabuticaba") || finds("b") {
		t.Error("the HTML is not kept as text")
	}
	m.Text = model.Ptr("pitanga")
	c.keepText(m)
	if finds("pitanga") {
		t.Error("kept twice: a message does not change")
	}
	m.PGP = &model.PGPInfo{Encrypted: true}
	c.keepText(m)
	if finds("jabuticaba") || finds("pitanga") {
		t.Error("the text of an encrypted message can be found")
	}
	c.keepText(m)
	if c.local().HasText("INBOX", uid) {
		t.Error("the text of an encrypted message was kept")
	}
	// A folder the copy does not know, and no copy at all.
	m.Folder, m.PGP = "Nowhere", nil
	c.keepText(m)
	must(c.configureCache(model.Ptr(false), nil))(t)
	c.keepText(m)
}

func TestCopyWipedWhenAWebSessionEnds(t *testing.T) {
	dir := t.TempDir()
	c, _ := signIn(t, withCopy(dir), func(o *Options) { o.Cache.WipeOnClose, o.Cache.OfflineStart = true, false })
	page := listOf(t, c, "INBOX", 10)
	must(c.message(t.Context(), "INBOX", page.Items[0].UID, reading{}))(t)
	file := cache.FileFor(dir, alice)
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if left, _ := os.ReadDir(dir); c.local() != nil || len(left) > 0 {
		t.Errorf("signed out, but there is %v", left)
	}
}

// A copy that fails, or goes away in the middle of a request, never fails
// what the user asked.
func TestCopyThatFails(t *testing.T) {
	ctx := t.Context()
	c, _ := signIn(t, withCopy(""))
	page := listOf(t, c, "INBOX", 10)
	uids := uidsOfRows(page.Items)
	local := c.local()
	must(c.withConn(ctx, once, func(ctx context.Context, conn *imap.Conn) ([]model.MessageSummary, error) {
		sel, current, err := c.openFolder(ctx, conn, local, "INBOX")
		if err != nil || !current {
			t.Errorf("current %v, %v", current, err)
		}
		if err := local.Close(); err != nil {
			t.Error(err)
		}
		rows, err := c.rows(ctx, conn, local, "INBOX", sel, current, uids)
		if !slices.Equal(uidsOfRows(rows), uids) {
			t.Errorf("rows %v", uidsOfRows(rows))
		}
		return rows, err
	}))(t)
	// Closed, but still in its place.
	if again := listOf(t, c, "INBOX", 10); !slices.Equal(again.UIDs, page.UIDs) || len(again.Items) != 10 {
		t.Error("another list without the copy")
	}
	if c.listCached(newestFirst("INBOX", 10), true) != nil {
		t.Error("a page from a closed copy")
	}
	if _, ok := c.searchCopy(&model.Filter{}, 10); ok {
		t.Error("results from a closed copy")
	}
	if _, ok := c.summariesFromCopy("INBOX", uids); ok {
		t.Error("rows from a closed copy")
	}
	if _, _, ok := c.rawFromCopy("INBOX", uids[0]); ok {
		t.Error("a message from a closed copy")
	}
	must(c.message(ctx, "INBOX", uids[0], reading{}))(t)
}

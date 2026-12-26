package imap

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/threads"
)

const listFetch = "(UID FLAGS INTERNALDATE RFC822.SIZE BODYSTRUCTURE BODY.PEEK[HEADER.FIELDS (DATE FROM TO CC SUBJECT MESSAGE-ID " +
	"IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE)])"

func literal(s string) string { return fmt.Sprintf("{%d}\r\n%s", len(s), s) }

func TestFetchSummaries(t *testing.T) {
	header := "Subject: Ol\xc3\xa1\r\nFrom: Ana <ana@x.org>\r\nMessage-ID: <1@x>\r\n\r\n"
	client, server := pipe(t)
	c := newConn(client)
	c.inbox(3)
	go func() {
		readLine(t, server, "A0001 UID FETCH 5,9:10 "+listFetch+"\r\n")
		// The flags of a message change while its data is on the way, a
		// message nobody asked for too, and one is split in two.
		fmt.Fprint(server, "* 1 FETCH (UID 5 FLAGS (\\Seen) INTERNALDATE \"06-May-2023 18:48:30 +0200\" RFC822.SIZE 1234 BODYSTRUCTURE "+
			"("+textPart+pdfPart+" \"mixed\") BODY[HEADER.FIELDS (DATE FROM)] "+literal(header)+")\r\n"+
			"* 1 FETCH (UID 5 FLAGS (\\Seen \\Flagged))\r\n"+
			"* 7 FETCH (UID 77 FLAGS (\\Seen))\r\n"+
			"* 2 FETCH (UID 9 FLAGS () RFC822.SIZE 7)\r\n"+
			"* 2 FETCH (UID 9 BODYSTRUCTURE "+textPart+" BODY[HEADER.FIELDS (DATE)] "+literal("Subject: b\r\n\r\n")+")\r\n"+
			"* 4 EXISTS\r\n"+
			"A0001 OK Fetch completed (0.001 + 0.000 secs).\r\n")
	}()
	got, err := c.FetchSummaries(t.Context(), "INBOX", []uint32{9, 5, 10})
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
	if m := got[0]; m.UID != 9 || m.Subject != "b" || m.Size != 7 || m.HasAttachments || m.Folder != "INBOX" {
		t.Errorf("%+v", m)
	}
	if m := got[1]; m.UID != 5 || m.Subject != "Olá" || m.Size != 1234 || !m.HasAttachments || !m.Flags.Flagged || m.Date != 1683391710000 ||
		len(m.From) != 1 || m.From[0].Email != "ana@x.org" {
		t.Errorf("%+v", m)
	}
	if c.selected.Exists != 4 {
		t.Error(c.selected.Exists)
	}
	for uid, want := range map[uint32]bool{5: true, 9: false} {
		if files, known := c.verdicts.get("INBOX", 7, uid); !known || files != want {
			t.Errorf("verdict of %d: %v, %v", uid, files, known)
		}
	}
	if got, err := c.FetchSummaries(t.Context(), "INBOX", nil); err != nil || got == nil || len(got) != 0 {
		t.Errorf("nothing asked: %v, %v", got, err)
	}
}

func TestFetchInChunks(t *testing.T) {
	var uids []uint32
	for uid := range uint32(1001) {
		uids = append(uids, uid+1)
	}
	c := script(t, "", `
		C: A0001 UID STORE 1:500 +FLAGS.SILENT (\Seen $x)
		S: A0001 OK
		C: A0002 UID STORE 1:500 -FLAGS.SILENT (\Flagged)
		S: A0002 OK
		C: A0003 UID STORE 501:1000 +FLAGS.SILENT (\Seen $x)
		S: A0003 OK
		C: A0004 UID STORE 501:1000 -FLAGS.SILENT (\Flagged)
		S: A0004 OK
		C: A0005 UID STORE 1001 +FLAGS.SILENT (\Seen $x)
		S: A0005 OK
		C: A0006 UID STORE 1001 -FLAGS.SILENT (\Flagged)
		S: A0006 OK
	`)
	if err := c.StoreFlags(t.Context(), uids, []string{`\Seen`, "$x"}, []string{`\Flagged`}); err != nil {
		t.Error(err)
	}
}

func TestFetchRaw(t *testing.T) {
	c := script(t, "", `
		C: A0001 UID FETCH 5 (UID FLAGS BODY.PEEK[])
		S: * 1 FETCH (UID 5 FLAGS (\Answered) BODY[] {14}
		S: Subject: x
		S: 
		S:  UID 5)
		S: A0001 OK done
		C: A0002 UID FETCH 6 (UID FLAGS BODY.PEEK[])
		S: * 1 FETCH (UID 5 BODY[] "other")
		S: A0002 OK done
		C: A0003 UID FETCH 7 (UID FLAGS BODY.PEEK[])
		S: A0003 NO [EXPUNGEISSUED] Some of the requested messages no longer exist.
		C: A0004 UID FETCH 8 (UID FLAGS BODY.PEEK[])
		S: A0004 BAD What?
		C: A0005 UID FETCH 9 (UID FLAGS BODY.PEEK[])
		S: * 1 FETCH (UID 9 BODY[] "ok")
		S: A0005 NO Some of the requested messages no longer exist.
	`)
	ctx := t.Context()
	raw, flags, err := c.FetchRaw(ctx, 5)
	if err != nil || string(raw) != "Subject: x\r\n\r\n" || !flags.Answered {
		t.Errorf("%q, %+v, %v", raw, flags, err)
	}
	for _, uid := range []uint32{6, 7} {
		_, _, err = c.FetchRaw(ctx, uid)
		wantError(t, err, apperr.NotFound, "The message no longer exists. It may have been moved or deleted.", "")
	}
	_, _, err = c.FetchRaw(ctx, 8)
	wantError(t, err, apperr.Server, "The server rejected the command.", "What?")
	if raw, _, err := c.FetchRaw(ctx, 9); err != nil || string(raw) != "ok" {
		t.Errorf("%q, %v", raw, err)
	}
}

func TestFetchHeaders(t *testing.T) {
	c := script(t, "", `
		C: A0001 UID FETCH 1:* (UID FLAGS INTERNALDATE BODY.PEEK[HEADER.FIELDS (FROM)])
		S: * 1 FETCH (UID 5 FLAGS ($notjunk) INTERNALDATE "06-May-2023 18:48:30 +0200" BODY[HEADER.FIELDS (FROM)] {11}
		S: From: a@b
		S: )
		S: A0001 OK done
		C: A0002 UID FETCH 5,7 (UID FLAGS INTERNALDATE BODY.PEEK[HEADER.FIELDS (FROM LIST-ID)])
		S: * 1 FETCH (UID 7 FLAGS ())
		S: A0002 OK done
	`).inbox(3)
	got, err := c.FetchAllHeaders(t.Context(), "FROM")
	if err != nil || len(got) != 1 || got[0].UID != 5 || string(got[0].Header) != "From: a@b\r\n" || *got[0].Arrived != 1683391710000 ||
		!got[0].HasFlag("$NotJunk") || got[0].HasFlag("NotJunk") {
		t.Errorf("%+v, %v", got, err)
	}
	got, err = c.FetchHeaders(t.Context(), []uint32{7, 5}, "FROM LIST-ID")
	if err != nil || len(got) != 1 || got[0].UID != 7 || got[0].Header != nil || got[0].Arrived != nil {
		t.Errorf("%+v, %v", got, err)
	}
	if got, err := c.inbox(0).FetchAllHeaders(t.Context(), "FROM"); err != nil || got != nil {
		t.Errorf("empty folder: %v, %v", got, err)
	}
}

func TestSortedUIDs(t *testing.T) {
	ctx := t.Context()
	c := script(t, "SORT LITERAL+", `
		C: A0001 UID SORT (REVERSE DATE) UTF-8 UNDELETED
		S: * SORT 5 3 9
		S: A0001 OK done
		C: A0002 UID SORT (SUBJECT) UTF-8 UNDELETED UNSEEN
		S: A0002 NO [BADCHARSET (US-ASCII)] no
		C: A0003 UID SORT (SUBJECT) US-ASCII UNDELETED UNSEEN
		S: * SORT 1
		S: * SORT 2
		S: A0003 OK done
		C: A0004 UID SORT (SIZE) UTF-8 UNDELETED BODY {3+}
		C: çx
		S: A0004 BAD no
		C: A0005 UID SEARCH CHARSET UTF-8 UNDELETED BODY {3+}
		C: çx
		S: A0005 NO no
		C: A0006 UID SEARCH UNDELETED BODY {3+}
		C: çx
		S: * SEARCH 5 9 3
		S: A0006 OK done
	`)
	got, err := c.SortedUIDs(ctx, model.DefaultSort(), &model.Filter{})
	if err != nil || !slices.Equal(got, []uint32{5, 3, 9}) {
		t.Error(got, err)
	}
	got, err = c.SortedUIDs(ctx, model.Sort{Field: model.SortSubject}, &model.Filter{Unread: true})
	if err != nil || !slices.Equal(got, []uint32{1, 2}) {
		t.Error(got, err)
	}
	got, err = c.SortedUIDs(ctx, model.Sort{Field: model.SortSize}, &model.Filter{Text: "çx", Scope: model.ScopeBody})
	if err != nil || !slices.Equal(got, []uint32{3, 5, 9}) {
		t.Error(got, err)
	}
	for field, want := range map[model.SortField]string{
		model.SortDate: "DATE", model.SortArrival: "ARRIVAL", model.SortFrom: "FROM", model.SortTo: "TO", model.SortSubject: "SUBJECT", model.SortSize: "SIZE",
	} {
		if got := sortKey(field); got != want {
			t.Errorf("%s: %s", field, got)
		}
	}
}

func TestNewestUIDs(t *testing.T) {
	c := script(t, "", `
		C: A0001 UID SEARCH UNDELETED FLAGGED
		S: * SEARCH 5 9 3
		S: A0001 OK done
		C: A0002 UID SEARCH UNDELETED
		S: * SEARCH 5 9 3
		S: A0002 OK done
		C: A0003 UID SEARCH UNDELETED
		S: A0003 NO not now
	`)
	ctx := t.Context()
	if got, err := c.NewestUIDs(ctx, &model.Filter{Flagged: true}, 2); err != nil || !slices.Equal(got, []uint32{9, 5}) {
		t.Error(got, err)
	}
	// Without SORT, by arrival.
	if got, err := c.SortedUIDs(ctx, model.DefaultSort(), &model.Filter{}); err != nil || !slices.Equal(got, []uint32{9, 5, 3}) {
		t.Error(got, err)
	}
	_, err := c.NewestUIDs(ctx, &model.Filter{}, 2)
	wantError(t, err, apperr.Server, "The server refused the operation.", "not now")
	_, err = c.NewestUIDs(ctx, query(on(model.QueryOn, "never")), 2)
	wantError(t, err, apperr.Invalid, "Invalid date in the search: never", "")
}

// has:attachment on its own: the candidates are checked once.
func TestSearchAttachments(t *testing.T) {
	c := script(t, "", `
		C: A0001 UID SEARCH UNDELETED (`+attachmentCandidates+`)
		S: * SEARCH 3 5 7 9
		S: A0001 OK done
		C: A0002 UID FETCH 3,5,7,9 (UID BODYSTRUCTURE)
		S: * 1 FETCH (UID 3 BODYSTRUCTURE (`+textPart+pdfPart+` "mixed"))
		S: * 2 FETCH (UID 5 BODYSTRUCTURE (`+textPart+htmlPart+` "alternative"))
		S: * 3 FETCH (UID 7 BODYSTRUCTURE (`+textPart+pdfPart+` "mixed"))
		S: A0002 OK done
		C: A0003 UID SEARCH UNDELETED (`+attachmentCandidates+`)
		S: * SEARCH 3 5 7
		S: A0003 OK done
	`).inbox(9)
	filter := query(is(model.QueryHasAttachment))
	if got, err := c.NewestUIDs(t.Context(), filter, 10); err != nil || !slices.Equal(got, []uint32{7, 3}) {
		t.Error(got, err)
	}
	if got, err := c.NewestUIDs(t.Context(), filter, 1); err != nil || !slices.Equal(got, []uint32{7}) {
		t.Error("remembered:", got, err)
	}
}

// Inside OR and NOT, a message may match with files or without.
func TestSearchAttachmentsNested(t *testing.T) {
	filter := query(or(is(model.QueryHasAttachment), is(model.QueryFlagged)))
	with, without := "UNDELETED OR ("+attachmentCandidates+") FLAGGED", "UNDELETED OR NOT ALL FLAGGED"
	c := script(t, "", `
		C: A0001 UID SEARCH OR (`+with+`) (`+without+`)
		S: * SEARCH 1 2 3 4 5
		S: A0001 OK done
		C: A0002 UID SEARCH `+with+`
		S: * SEARCH 1 2 3
		S: A0002 OK done
		C: A0003 UID SEARCH `+without+`
		S: * SEARCH 1 4
		S: A0003 OK done
		C: A0004 UID FETCH 2:4 (UID BODYSTRUCTURE)
		S: * 2 FETCH (UID 2 BODYSTRUCTURE (`+textPart+pdfPart+` "mixed"))
		S: * 3 FETCH (UID 3 BODYSTRUCTURE `+textPart+`)
		S: * 4 FETCH (UID 4 BODYSTRUCTURE `+textPart+`)
		S: A0004 OK done
	`).inbox(9)
	got, err := c.SortedUIDs(t.Context(), model.Sort{Field: model.SortDate}, filter)
	if err != nil || !slices.Equal(got, []uint32{1, 2, 4}) {
		t.Error(got, err)
	}
}

// Past the budget the content type decides.
func TestSearchAttachmentsBudget(t *testing.T) {
	client, server := pipe(t)
	c := newConn(client)
	c.inbox(9)
	var candidates []candidate
	for uid := range uint32(maxChecks + chunkSize + 1) {
		candidates = append(candidates, candidate{uid + 1, []need{withFiles, withoutFiles, always, never}[uid%4]})
	}
	go func() {
		for i := range maxChecks / chunkSize {
			// Half of the messages depend on files.
			first := i*chunkSize*2 + 1
			var set []uint32
			for uid := first; uid < first+chunkSize*2; uid += 4 {
				set = append(set, uint32(uid), uint32(uid+1))
			}
			if i*chunkSize*2 >= len(candidates) {
				return
			}
			set = slices.DeleteFunc(set, func(uid uint32) bool { return int(uid) > len(candidates) })
			readLine(t, server, fmt.Sprintf("A%04d UID FETCH %s (UID BODYSTRUCTURE)\r\n", i+1, uidSet(set)))
			var answer strings.Builder
			for _, uid := range set {
				fmt.Fprintf(&answer, "* 1 FETCH (UID %d BODYSTRUCTURE %s)\r\n", uid, pdfPart)
			}
			fmt.Fprintf(server, "%sA%04d OK done\r\n", answer.String(), i+1)
		}
	}()
	got, err := c.checkFiles(t.Context(), candidates, math.MaxInt)
	if err != nil || len(got) != 2*(len(candidates)/4)+1 {
		t.Error(len(got), err)
	}
	for _, uid := range got {
		if n := candidates[uid-1].need; n != withFiles && n != always {
			t.Fatalf("%d: %v", uid, n)
		}
	}
	// What each need comes to.
	for _, m := range []struct {
		need                    need
		files, known, attempted bool
		want                    bool
	}{
		{always, false, false, false, true}, {never, true, true, true, false},
		{withFiles, true, true, false, true}, {withFiles, false, true, false, false},
		{withoutFiles, true, true, false, false}, {withoutFiles, false, true, false, true},
		{withFiles, false, false, true, false}, {withoutFiles, false, false, true, false},
		{withFiles, false, false, false, true}, {withoutFiles, false, false, false, false},
	} {
		if got := (candidate{need: m.need}).matches(m.files, m.known, m.attempted); got != m.want {
			t.Errorf("%+v: %v", m, got)
		}
	}
}

func TestMoveAndCopy(t *testing.T) {
	ctx := t.Context()
	c := script(t, "MOVE UIDPLUS", `
		C: A0001 UID MOVE 4:5 "Arquivo \"x\""
		S: * OK [COPYUID 432432 4:5 1202:1203] Moved UIDs.
		S: * 2 EXPUNGE
		S: * 2 EXPUNGE
		S: A0001 OK Done
		C: A0002 UID COPY 6 "Sent"
		S: A0002 OK [COPYUID 1 6 9] Done
		C: A0003 UID COPY 6 "Sent"
		S: A0003 OK Done
		C: A0004 UID MOVE 6 "gone"
		S: A0004 NO [TRYCREATE] No such folder
	`).inbox(5)
	if got, err := c.MoveUIDs(ctx, []uint32{5, 4}, `Arquivo "x"`); err != nil || !slices.Equal(got, []uint32{1202, 1203}) || c.selected.Exists != 3 {
		t.Error(got, err, c.selected)
	}
	if got, err := c.CopyUIDs(ctx, []uint32{6}, "Sent"); err != nil || !slices.Equal(got, []uint32{9}) {
		t.Error(got, err)
	}
	if got, err := c.CopyUIDs(ctx, []uint32{6}, "Sent"); err != nil || got != nil {
		t.Error("without COPYUID:", got, err)
	}
	_, err := c.MoveUIDs(ctx, []uint32{6}, "gone")
	wantError(t, err, apperr.Server, "The server refused the operation.", "No such folder")

	// Without MOVE, with UIDPLUS.
	c = script(t, "UIDPLUS", `
		C: A0001 UID COPY 4 "Trash"
		S: A0001 OK [COPYUID 1 4 7] Done
		C: A0002 UID STORE 4 +FLAGS.SILENT (\Deleted)
		S: A0002 OK
		C: A0003 UID EXPUNGE 4
		S: * 1 EXPUNGE
		S: A0003 OK
	`).inbox(5)
	if got, err := c.MoveUIDs(ctx, []uint32{4}, "Trash"); err != nil || !slices.Equal(got, []uint32{7}) {
		t.Error(got, err)
	}
}

// EXPUNGE would also remove what other clients flagged.
func TestDeleteWithoutUIDPlus(t *testing.T) {
	c := script(t, "", `
		C: A0001 UID STORE 4,6 +FLAGS.SILENT (\Deleted)
		S: A0001 OK
		C: A0002 UID SEARCH DELETED
		S: * SEARCH 1 2 4 6
		S: A0002 OK
		C: A0003 UID STORE 1:2 -FLAGS.SILENT (\Deleted)
		S: A0003 OK
		C: A0004 EXPUNGE
		S: * 4 EXPUNGE
		S: A0004 NO only some
		C: A0005 UID STORE 1:2 +FLAGS.SILENT (\Deleted)
		S: A0005 NO
		C: A0006 UID STORE 4 +FLAGS.SILENT (\Deleted)
		S: A0006 OK
		C: A0007 UID SEARCH DELETED
		S: * SEARCH 4
		S: A0007 OK
		C: A0008 EXPUNGE
		S: A0008 OK
	`).inbox(9)
	wantError(t, c.DeleteUIDs(t.Context(), []uint32{4, 6}), apperr.Server, "The server refused the operation.", "only some")
	if err := c.DeleteUIDs(t.Context(), []uint32{4}); err != nil {
		t.Error(err)
	}
}

func TestWholeFolder(t *testing.T) {
	c := script(t, "", `
		C: A0001 UID STORE 1:* +FLAGS.SILENT (\Seen)
		S: A0001 OK
		C: A0002 UID STORE 1:* +FLAGS.SILENT (\Deleted)
		S: A0002 OK
		C: A0003 EXPUNGE
		S: * 1 EXPUNGE
		S: * 1 EXPUNGE
		S: A0003 OK
	`).inbox(2)
	ctx := t.Context()
	if err := c.StoreFlagsAll(ctx, `\Seen`); err != nil {
		t.Error(err)
	}
	// Nothing is sent for a folder without messages.
	for range 2 {
		if err := c.DeleteAll(ctx); err != nil || c.selected.Exists != 0 {
			t.Error(err, c.selected)
		}
	}
	if err := c.StoreFlagsAll(ctx, `\Seen`); err != nil {
		t.Error(err)
	}
	if got, err := c.AllUIDs(ctx); err != nil || got != nil {
		t.Error(got, err)
	}
}

func TestSearchByMessageID(t *testing.T) {
	c := script(t, "LITERAL+", `
		C: A0001 UID SEARCH UNDELETED (OR HEADER Message-ID "<a@x>" HEADER References "<a@x>")
		S: * SEARCH 4
		S: A0001 OK
		C: A0002 UID SEARCH UNDELETED (OR (OR (OR HEADER Message-ID "<a>" HEADER References "<a>") (OR HEADER Message-ID "<b\"c>" HEADER References "<b\"c>")) (OR HEADER Message-ID "<é>" HEADER References "<é>"))
		S: * SEARCH
		S: A0002 OK
		C: A0003 UID SEARCH HEADER Message-ID "<a@x>"
		S: * SEARCH 4 9 7
		S: A0003 OK
		C: A0004 UID SEARCH HEADER Message-ID "<a@x>"
		S: * SEARCH
		S: A0004 OK
	`)
	ctx := t.Context()
	if got, err := c.RelatedUIDs(ctx, []string{"a@x"}); err != nil || !slices.Equal(got, []uint32{4}) {
		t.Error(got, err)
	}
	if got, err := c.RelatedUIDs(ctx, []string{"<a>", `b"c`, "é"}); err != nil || got != nil {
		t.Error(got, err)
	}
	if got, err := c.RelatedUIDs(ctx, nil); err != nil || got != nil {
		t.Error(got, err)
	}
	if uid, found, err := c.FindByMessageID(ctx, "<a@x>"); err != nil || !found || uid != 9 {
		t.Error(uid, found, err)
	}
	if uid, found, err := c.FindByMessageID(ctx, "a@x"); err != nil || found || uid != 0 {
		t.Error(uid, found, err)
	}
	// Twenty ids at most.
	client, server := pipe(t)
	c = newConn(client)
	go func() {
		line := make([]byte, 64<<10)
		n, _ := server.Read(line)
		if got := strings.Count(string(line[:n]), "Message-ID"); got != 20 {
			t.Errorf("%d ids", got)
		}
		fmt.Fprint(server, "A0001 OK\r\n")
	}()
	if _, err := c.RelatedUIDs(ctx, strings.Split(strings.Repeat("x,", 29)+"x", ",")); err != nil {
		t.Error(err)
	}
}

func TestThreadReferences(t *testing.T) {
	c := script(t, "", `
		C: A0001 UID THREAD REFERENCES UTF-8 ALL
		S: * OK Working {5}
		S: * 12 EXISTS
		S: * THREAD (1 2 (3)(4 5))(6)
		S: A0001 OK Thread completed.
		C: A0002 UID THREAD REFERENCES UTF-8 ALL
		S: * THREAD
		S: A0002 OK
		C: A0003 UID THREAD REFERENCES UTF-8 ALL
		S: A0003 OK
		C: A0004 UID THREAD REFERENCES UTF-8 ALL
		S: * THREAD (1 (2
		S: A0004 OK
		C: A0005 UID THREAD REFERENCES UTF-8 ALL
		S: A0005 NO no
	`).inbox(3)
	ctx := t.Context()
	if got, err := c.ThreadReferences(ctx); err != nil || !reflect.DeepEqual(got, [][]uint32{{1, 2, 3, 4, 5}, {6}}) || c.selected.Exists != 12 {
		t.Error(got, err)
	}
	if got, err := c.ThreadReferences(ctx); err != nil || len(got) != 0 {
		t.Error(got, err)
	}
	_, err := c.ThreadReferences(ctx)
	wantError(t, err, apperr.Server, "The server sent no thread list.", "")
	_, err = c.ThreadReferences(ctx)
	wantError(t, err, apperr.Server, "The server's thread list is not valid.", "")
	_, err = c.ThreadReferences(ctx)
	wantError(t, err, apperr.Server, "The server refused the operation.", "no")
}

func TestThreadLinks(t *testing.T) {
	client, server := pipe(t)
	c := newConn(client)
	go func() {
		readLine(t, server, "A0001 UID FETCH 4:5 (UID INTERNALDATE BODY.PEEK[HEADER.FIELDS (DATE SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES)])\r\n")
		fmt.Fprint(server, "* 1 FETCH (UID 5 INTERNALDATE \"06-May-2023 18:48:30 +0200\" BODY[HEADER.FIELDS (DATE)] "+
			literal("Subject: Re: a\r\nMessage-ID: <b>\r\nIn-Reply-To: <a>\r\n\r\n")+")\r\nA0001 OK\r\n")
	}()
	got, err := c.ThreadLinks(t.Context(), []uint32{4, 5})
	want := threads.NewLinks("b", "a", nil, "Re: a", 1683391710000)
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[5], want) {
		t.Errorf("%+v, %v, want %+v", got, err, want)
	}
}

func TestVerdicts(t *testing.T) {
	var v verdicts
	check := func(folder string, validity, uid uint32, wantFiles, wantKnown bool) {
		t.Helper()
		if files, known := v.get(folder, validity, uid); files != wantFiles || known != wantKnown {
			t.Errorf("%s %d %d: %v, %v", folder, validity, uid, files, known)
		}
	}
	v.put("INBOX", 7, map[uint32]bool{1: true})
	v.put("INBOX", 7, map[uint32]bool{2: false})
	v.put("INBOX", 7, map[uint32]bool{2: false})
	check("INBOX", 7, 1, true, true)
	check("INBOX", 7, 2, false, true)
	check("INBOX", 7, 3, false, false)
	if v.count != 2 {
		t.Error(v.count)
	}
	// Another UIDVALIDITY: the old verdicts no longer apply.
	check("INBOX", 8, 1, false, false)
	v.put("INBOX", 8, map[uint32]bool{5: true})
	check("INBOX", 7, 1, false, false)
	check("INBOX", 8, 5, true, true)
	if v.count != 1 {
		t.Error(v.count)
	}
	// Servers without UIDVALIDITY are not remembered.
	v.put("Sent", 0, map[uint32]bool{1: true})
	check("Sent", 0, 1, false, false)
	// Bounded.
	many := map[uint32]bool{}
	for uid := range uint32(maxVerdicts + 10) {
		many[uid] = false
	}
	v.put("Big", 1, many)
	if v.count > maxVerdicts || v.count != len(v.folders["Big"].files) {
		t.Error(v.count)
	}
}

package imap

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

func TestCaps(t *testing.T) {
	c := newCaps([]string{"IMAP4REV1", "AUTH=PLAIN", "IDLE"})
	if !c.Has("idle") || !c.Has("AUTH=Plain") || c.Has("MOVE") || (Caps{}).Has("IDLE") {
		t.Error("Has")
	}
	if got := c.List(); !slices.Equal(got, []string{"AUTH=PLAIN", "IDLE", "IMAP4REV1"}) {
		t.Error(got)
	}
}

func TestQuote(t *testing.T) {
	if got := Quote(`a "b" \c`); got != `"a \"b\" \\c"` {
		t.Error(got)
	}
}

func TestUIDSet(t *testing.T) {
	for want, uids := range map[string][]uint32{
		"":                        nil,
		"7":                       {7},
		"1:4,7,9:12":              {12, 1, 2, 3, 4, 7, 9, 10, 11, 1},
		"4294967294:4294967295":   {4294967295, 4294967294},
		"1,3,5:6":                 {6, 5, 3, 1},
		"1,4294967294:4294967295": {1, 4294967295, 4294967294},
	} {
		if got := uidSet(uids); got != want {
			t.Errorf("%v: %s, want %s", uids, got, want)
		}
	}
}

func TestCheckCommand(t *testing.T) {
	for _, ok := range []string{
		"NOOP", `SELECT "a \" b"`, "UID SEARCH SUBJECT {3+}\r\na\nb UNSEEN", "SEARCH (BODY {2+}\r\n\r\n) BODY {0+}\r\n", `SELECT "café {3+}"`,
	} {
		if err := checkCommand(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"SELECT \"a\r\nA1 DELETE x\"", "SELECT \"a\nb\"", "SELECT \"a\x00\"", "SELECT \"a\\\r\nb\"", "SELECT \"a {3+}\r\nabc\"", "NOOP\r\nNOOP",
		"SEARCH BODY {3}\r\nabc", "SEARCH BODY {4+}\r\nabc", "SEARCH BODY {x+}\r\nabc", "\r\n", "a\r",
	} {
		if err := checkCommand(bad); !apperr.Is(err, apperr.Invalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	wantError(t, checkCommand("a\nb"), apperr.Invalid, "Invalid characters in the request.", `invalid character in input: '\n'`)
}

// A command with a line break in a name stays home, and the connection goes
// on.
func TestNamesCannotAddCommands(t *testing.T) {
	c := script(t, "", `
		C: A0001 NOOP
		S: A0001 OK done
	`)
	ctx := t.Context()
	name := "x\"\r\nA0002 DELETE \"INBOX"
	for what, err := range map[string]error{
		"select": second(c.Select(ctx, name)), "create": c.CreateFolder(ctx, name), "status": second(c.StatusCounts(ctx, name)),
		"append": second(c.Append(ctx, name, nil, nil)), "copy": second(c.CopyUIDs(ctx, []uint32{1}, name)),
	} {
		if !apperr.Is(err, apperr.Invalid) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := c.Noop(ctx); err != nil {
		t.Error(err)
	}
}

func second[T any](_ T, err error) error { return err }

func TestCommandErrors(t *testing.T) {
	c := script(t, "", `
		C: A0001 CREATE "a"
		S: * OK [ALERT] Working
		S: A0001 NO [ALREADYEXISTS] Mailbox exists
		C: A0002 CREATE "b"
		S: A9999 OK somebody else's
		S: A0002 BAD [PARSE] What?
		C: A0003 UID STORE 1 +FLAGS.SILENT (\Seen)
		S: A0003 BAD What?
		C: A0004 NOOP
		S: A0004 BAD What?
		C: A0005 NOOP
		S: * BYE Too long idle
		close
	`)
	ctx := t.Context()
	wantError(t, c.CreateFolder(ctx, "a"), apperr.Server, "The server refused the operation.", "[ALREADYEXISTS] Mailbox exists")
	wantError(t, c.CreateFolder(ctx, "b"), apperr.Server, "The server rejected the command.", "What?")
	wantError(t, c.StoreFlags(ctx, []uint32{1}, []string{`\Seen`}, nil), apperr.Server, "The server refused the operation.", "What?")
	if err := c.Noop(ctx); err != nil || c.closed {
		t.Error("NOOP refused:", err)
	}
	wantError(t, c.Noop(ctx), apperr.Network, "The server closed the connection.", "Too long idle")
	if !c.closed {
		t.Error("still open")
	}
	if err := c.Noop(ctx); !apperr.IsConnection(err) {
		t.Error("after the end:", err)
	}
	c.Logout()
	c.Close()
}

func TestMalformedAnswer(t *testing.T) {
	c := script(t, "", `
		C: A0001 UID SEARCH ALL
		S: * SEARCH 1 2 abc
		S: A0001 OK done
	`)
	_, err := c.AllUIDs(t.Context())
	wantError(t, err, apperr.Network, "Unexpected answer from the server.", "malformed SEARCH response")
	if !c.closed {
		t.Error("still open")
	}
}

// More messages than there are anywhere are not written out in memory.
func TestHostileSearch(t *testing.T) {
	c := script(t, "", `
		C: A0001 UID SEARCH ALL
		`+strings.Repeat("S: * ESEARCH UID ALL 1:9000000\n", 100)+`
		S: A0001 OK done
	`)
	_, err := c.AllUIDs(t.Context())
	wantError(t, err, apperr.Network, "Unexpected answer from the server.", "malformed SEARCH response")
	if !c.closed {
		t.Error("still open")
	}
}

// Once a command is interrupted its answer could be taken for that of the
// next one.
func TestInterruptedCommandClosesTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		silent := `
			C: A0001 NOOP
			S: * 3 EXISTS
		`
		// Cancelled.
		c := script(t, "", silent)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		start := time.Now()
		wantError(t, c.Noop(ctx), apperr.Network, "Connection to the server failed.", "context canceled")
		if took := time.Since(start); took != time.Second || !c.closed {
			t.Errorf("after %s, closed: %v", took, c.closed)
		}
		// Its deadline passes.
		c = script(t, "", silent)
		ctx, cancel = context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		start = time.Now()
		if err := c.Noop(ctx); !apperr.Is(err, apperr.Network) || err.Error() != "The server did not answer in time." {
			t.Error(err)
		}
		if took := time.Since(start); took != 2*time.Second || !c.closed {
			t.Errorf("after %s, closed: %v", took, c.closed)
		}
		// Without a deadline, a command still does not wait forever.
		c = script(t, "", silent)
		start = time.Now()
		if err := c.Noop(t.Context()); !apperr.Is(err, apperr.Network) || err.Error() != "The server did not answer in time." {
			t.Error(err)
		}
		if took := time.Since(start); took != CommandTimeout || !c.closed {
			t.Errorf("after %s, closed: %v", took, c.closed)
		}
	})
}

// A context that ended before a command does not cost the connection.
func TestContextEndedBefore(t *testing.T) {
	c := script(t, "", "C: A0001 NOOP\nS: A0001 OK done\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Noop(ctx); !apperr.Is(err, apperr.Network) || c.closed {
		t.Error(err)
	}
	if err := c.Noop(t.Context()); err != nil {
		t.Error(err)
	}
}

// A context that ends just as its command does never harms the next one.
func TestContextEndingWithTheCommand(t *testing.T) {
	good := 0
	for i := range 300 {
		client, server := pipe(t)
		c := newConn(client)
		go func() {
			if _, err := io.ReadFull(server, make([]byte, len("A0001 NOOP\r\n"))); err == nil {
				io.WriteString(server, "A0001 OK done\r\n")
			}
		}()
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			time.Sleep(time.Duration(i%30) * time.Microsecond)
			cancel()
		}()
		if err := c.Noop(ctx); err != nil {
			// Unless it ended before there was a command.
			if c.tags > 0 && !c.closed {
				t.Fatal("interrupted, but still open")
			}
			continue
		}
		good++
		<-ctx.Done()
		// Nothing may be waiting to strike at the next read: it only ends
		// at its own deadline.
		start := time.Now()
		if err := c.sock.SetDeadline(start.Add(time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.receive(); err == nil || time.Since(start) < time.Millisecond {
			t.Fatalf("round %d: interrupted after the command: %v", i, err)
		}
	}
	if good == 0 {
		t.Skip("no command finished in time")
	}
}

func TestLogout(t *testing.T) {
	c := script(t, "", `
		C: A0001 LOGOUT
		S: * BYE see you
		S: A0001 OK done
	`)
	c.Logout()
	c.Logout()
	synctest.Test(t, func(t *testing.T) {
		c := script(t, "", "C: A0001 LOGOUT")
		start := time.Now()
		c.Logout()
		if took := time.Since(start); took != 3*time.Second {
			t.Errorf("a silent server: %s", took)
		}
	})
}

func TestSelect(t *testing.T) {
	// Dovecot.
	c := script(t, "", `
		C: A0001 SELECT "INBOX"
		S: * FLAGS (\Answered \Flagged \Deleted \Seen \Draft $Forwarded)
		S: * OK [PERMANENTFLAGS (\Answered \Flagged \Deleted \Seen \Draft $Forwarded \*)] Flags permitted.
		S: * 172 EXISTS
		S: * 1 RECENT
		S: * OK [UNSEEN 12] First unseen.
		S: * OK [UIDVALIDITY 3857529045] UIDs valid
		S: * OK [UIDNEXT 4392] Predicted next UID
		S: * OK [HIGHESTMODSEQ 5125] Highest
		S: A0001 OK [READ-WRITE] Select completed (0.001 + 0.000 secs).
		C: A0002 NOOP
		S: * 172 EXPUNGE
		S: * 3 EXPUNGE
		S: * 175 EXISTS
		S: * 1 FETCH (FLAGS (\Seen))
		S: * VANISHED 9,20:21
		S: * VANISHED (EARLIER) 1:50
		S: A0002 OK
		C: A0003 SELECT "gone"
		S: A0003 NO [NONEXISTENT] Unknown Mailbox: gone
		C: A0004 SELECT "INBOX"
		S: * 0 EXISTS
		S: * NO Disk space is low
		S: A0004 OK [READ-ONLY] done
		C: A0005 NOOP
		S: * 9 EXPUNGE
		S: A0005 BAD what
	`)
	ctx := t.Context()
	want := Selected{Path: "INBOX", UIDValidity: 3857529045, Exists: 172, UIDNext: 4392, NewKeywords: true}
	if got, err := c.Select(ctx, "INBOX"); err != nil || got != want || !c.IsSelected("INBOX") {
		t.Errorf("%+v, %v", got, err)
	}
	want.Exists = 172
	if got, err := c.Select(ctx, "INBOX"); err != nil || got != want {
		t.Errorf("again: %+v, %v", got, err)
	}
	_, err := c.Select(ctx, "gone")
	wantError(t, err, apperr.NotFound, "The folder does not exist.", "[NONEXISTENT] Unknown Mailbox: gone")
	if c.IsSelected("INBOX") || c.IsSelected("gone") {
		t.Error("a folder is selected after a refusal")
	}
	// A server with no more than it must say.
	want = Selected{Path: "INBOX", NewKeywords: true, ReadOnly: true}
	if got, err := c.Select(ctx, "INBOX"); err != nil || got != want {
		t.Errorf("little: %+v, %v", got, err)
	}
	if got, err := c.Select(ctx, "INBOX"); err != nil || got != want {
		t.Errorf("little, again: %+v, %v", got, err)
	}
}

func TestSelectWithoutNewKeywords(t *testing.T) {
	for flags, want := range map[string]bool{`(\Seen \Deleted)`: false, `()`: false, `(\Seen \*)`: true, `(OIB-Seen-[Gmail]/All \* )`: true} {
		c := script(t, "", `
			C: A0001 SELECT "x"
			S: * OK [PERMANENTFLAGS `+flags+`] Limited
			S: A0001 OK done
		`)
		if got, err := c.Select(t.Context(), "x"); err != nil || got.NewKeywords != want {
			t.Errorf("%s: %+v, %v", flags, got, err)
		}
	}
}

func TestSelectQResync(t *testing.T) {
	c := script(t, "ENABLE CONDSTORE QRESYNC", `
		C: A0001 ENABLE QRESYNC
		S: * ENABLED CONDSTORE QRESYNC
		S: A0001 OK done
		C: A0002 SELECT "INBOX" (QRESYNC (67890007 20050715194045000))
		S: * VANISHED 5
		S: * 4 EXISTS
		S: * OK [CLOSED] Previous mailbox closed.
		S: * 10003 EXISTS
		S: * OK [UIDVALIDITY 67890007] UIDVALIDITY
		S: * OK [UIDNEXT 600] Predicted next UID
		S: * OK [HIGHESTMODSEQ 20050715194045319] Highest mailbox mod-sequence
		S: * OK [PERMANENTFLAGS (\Answered \Flagged \Draft \Deleted \Seen \*)]
		S: * VANISHED (EARLIER) 41,43:45
		S: * 49 FETCH (UID 117 FLAGS (\Seen \Answered) MODSEQ (20050715194045001))
		S: * 50 FETCH (FLAGS (\Seen))
		S: A0002 OK [READ-WRITE] mailbox selected
		C: A0003 SELECT "gone" (QRESYNC (1 2))
		S: A0003 NO no such folder
	`)
	ctx := t.Context()
	if err := c.enableModSeq(ctx); err != nil || !c.QResync() || !c.CondStore() {
		t.Fatal(err)
	}
	c.inbox(10)
	got, changes, err := c.SelectQResync(ctx, "INBOX", 67890007, 20050715194045000)
	want := Selected{Path: "INBOX", UIDValidity: 67890007, Exists: 10003, UIDNext: 600, NewKeywords: true, HighestModSeq: 20050715194045319}
	if err != nil || got != want {
		t.Errorf("%+v, %v", got, err)
	}
	if !changes.VanishedKnown || !slices.Equal(changes.Vanished, []uint32{41, 43, 44, 45}) {
		t.Errorf("%+v", changes)
	}
	if len(changes.Changed) != 1 || changes.Changed[0].UID != 117 || changes.Changed[0].ModSeq != 20050715194045001 ||
		!changes.Changed[0].Flags.Seen || !changes.Changed[0].Flags.Answered {
		t.Errorf("%+v", changes.Changed)
	}
	_, _, err = c.SelectQResync(ctx, "gone", 1, 2)
	wantError(t, err, apperr.NotFound, "The folder does not exist.", "no such folder")
}

func TestEnableModSeq(t *testing.T) {
	for _, c := range []struct {
		caps, transcript   string
		condStore, qResync bool
	}{
		{"CONDSTORE QRESYNC", "", false, false},
		{"ENABLE", "", false, false},
		{"ENABLE CONDSTORE", "C: A0001 ENABLE CONDSTORE\nS: * ENABLED CONDSTORE\nS: A0001 OK", true, false},
		// RFC 7162 says CONDSTORE comes with QRESYNC; the server need not.
		{"ENABLE CONDSTORE QRESYNC", "C: A0001 ENABLE QRESYNC\nS: * ENABLED QRESYNC\nS: A0001 OK", true, true},
		{"ENABLE CONDSTORE QRESYNC", "C: A0001 ENABLE QRESYNC\nS: * ENABLED\nS: A0001 OK", false, false},
		{"ENABLE CONDSTORE QRESYNC", "C: A0001 ENABLE QRESYNC\nS: A0001 BAD what", false, false},
	} {
		conn := script(t, c.caps, c.transcript)
		if err := conn.enableModSeq(t.Context()); err != nil || conn.condStore != c.condStore || conn.qResync != c.qResync {
			t.Errorf("%+v: %v, %v, %v", c, err, conn.condStore, conn.qResync)
		}
	}
}

func TestChangedSince(t *testing.T) {
	ctx := t.Context()
	c := script(t, "", `
		C: A0001 UID FETCH 1:4294967295 (UID FLAGS) (CHANGEDSINCE 7 VANISHED)
		S: * VANISHED (EARLIER) 300:303,405
		S: * VANISHED 9
		S: * 1 FETCH (UID 404 MODSEQ (65402) FLAGS (\Seen))
		S: * 2 FETCH (UID 406 MODSEQ (75403) FLAGS (\Deleted $label_x))
		S: A0001 OK FETCH completed
		C: A0002 UID FETCH 1:4294967295 (UID FLAGS) (CHANGEDSINCE 8 VANISHED)
		S: * VANISHED (EARLIER) 1:4294967295
		S: A0002 OK FETCH completed
	`).inbox(10)
	c.qResync, c.condStore = true, true
	got, err := c.ChangedSince(ctx, 7)
	if err != nil || !got.VanishedKnown || !slices.Equal(got.Vanished, []uint32{300, 301, 302, 303, 405, 9}) || len(got.Changed) != 2 ||
		got.Changed[1].Flags.Keywords[0] != "$label_x" {
		t.Errorf("%+v, %v", got, err)
	}
	if c.selected.Exists != 9 {
		t.Error(c.selected.Exists)
	}
	// The whole range there is: as good as not telling.
	if got, err := c.ChangedSince(ctx, 8); err != nil || got.VanishedKnown || got.Vanished != nil {
		t.Errorf("%+v, %v", got, err)
	}

	// CONDSTORE alone cannot tell what was removed.
	c = script(t, "", `
		C: A0001 UID FETCH 1:* (UID FLAGS) (CHANGEDSINCE 7)
		S: A0001 OK FETCH completed
	`).inbox(10)
	c.condStore = true
	if got, err := c.ChangedSince(ctx, 7); err != nil || got.VanishedKnown || len(got.Changed) != 0 {
		t.Errorf("%+v, %v", got, err)
	}
	c = script(t, "", "").inbox(0)
	if got, err := c.ChangedSince(ctx, 7); err != nil || got.VanishedKnown {
		t.Errorf("empty folder: %+v, %v", got, err)
	}
}

func TestFetchFlags(t *testing.T) {
	ctx := t.Context()
	c := script(t, "", `
		C: A0001 UID FETCH 1:* (UID FLAGS)
		S: * 1 FETCH (UID 4 FLAGS (\Seen))
		S: * 2 FETCH (FLAGS (\Seen))
		S: * 3 FETCH (UID 5 FLAGS ())
		S: * 1 FETCH (UID 4 FLAGS (\Flagged))
		S: A0001 OK done
		C: A0002 UID FETCH 4:5,9 (UID FLAGS)
		S: * 1 FETCH (UID 4 FLAGS (\Seen))
		S: A0002 OK done
		C: A0003 UID FETCH 4 (UID FLAGS)
		S: A0003 NO not now
	`).inbox(3)
	got, err := c.AllFlags(ctx)
	if err != nil || len(got) != 2 || got[4].Seen || !got[4].Flagged || got[5].Seen {
		t.Errorf("%+v, %v", got, err)
	}
	got, err = c.FetchFlags(ctx, []uint32{9, 4, 5})
	if err != nil || len(got) != 1 || !got[4].Seen {
		t.Errorf("%+v, %v", got, err)
	}
	_, err = c.FetchFlags(ctx, []uint32{4})
	wantError(t, err, apperr.Server, "The server refused the operation.", "not now")
	c.inbox(0)
	if got, err := c.AllFlags(ctx); err != nil || got == nil || len(got) != 0 {
		t.Errorf("empty folder: %v, %v", got, err)
	}
	if got, err := c.FetchFlags(ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("no messages: %v, %v", got, err)
	}
}

func TestAppend(t *testing.T) {
	ctx := t.Context()
	message := []byte("Subject: x\r\n\r\nhi\r\n")
	c := script(t, "LITERAL+ UIDPLUS", `
		C: A0001 APPEND "Drafts" (\Seen \Draft) {18+}
		C: Subject: x
		C: 
		C: hi
		C: 
		S: * 5 EXISTS
		S: A0001 OK [APPENDUID 38505 3955] APPEND completed
		C: A0002 APPEND "Drafts" {18+}
		C: Subject: x
		C: 
		C: hi
		C: 
		S: A0002 OK done
		C: A0003 APPEND "Drafts" {18+}
		C: Subject: x
		C: 
		C: hi
		C: 
		S: A0003 NO [OVERQUOTA] Not enough disk quota
	`)
	got, err := c.Append(ctx, "Drafts", []string{`\Seen`, `\Draft`}, message)
	if err != nil || got == nil || *got != (Appended{38505, 3955}) {
		t.Errorf("%+v, %v", got, err)
	}
	if got, err := c.Append(ctx, "Drafts", nil, message); err != nil || got != nil {
		t.Errorf("without UIDPLUS: %+v, %v", got, err)
	}
	_, err = c.Append(ctx, "Drafts", nil, message)
	wantError(t, err, apperr.TooLarge, "The mailbox is full.", "[OVERQUOTA] Not enough disk quota")

	c = script(t, "", `
		C: A0001 APPEND "a" {18}
		S: * 1 EXISTS
		S: + Ready for literal data
		C: Subject: x
		C: 
		C: hi
		C: 
		S: A0001 NO Not today
		C: A0002 APPEND "b" {18}
		S: A0002 NO [TRYCREATE] No such folder
		C: A0003 APPEND "c" {18}
		S: A0003 NO Quota exceeded
	`)
	_, err = c.Append(ctx, "a", nil, message)
	wantError(t, err, apperr.Server, "The server did not accept the message.", "Not today")
	_, err = c.Append(ctx, "b", nil, message)
	wantError(t, err, apperr.Server, "The server did not accept the message.", "No such folder")
	_, err = c.Append(ctx, "c", nil, message)
	wantError(t, err, apperr.TooLarge, "The mailbox is full.", "Quota exceeded")

	// LITERAL- is for short ones.
	c = script(t, "LITERAL-", `
		C: A0001 APPEND "a" {18+}
		C: Subject: x
		C: 
		C: hi
		C: 
		S: A0001 OK done
		C: A0002 APPEND "a" {4097}
		S: A0002 NO too long
	`)
	if _, err := c.Append(ctx, "a", nil, message); err != nil {
		t.Error(err)
	}
	_, err = c.Append(ctx, "a", nil, make([]byte, 4097))
	wantError(t, err, apperr.Server, "The server did not accept the message.", "too long")
}

func TestQuota(t *testing.T) {
	c := script(t, "QUOTA", `
		C: A0001 GETQUOTAROOT "INBOX"
		S: * QUOTAROOT "INBOX" "User quota"
		S: * QUOTA "User quota" (STORAGE 10 512 MESSAGE 4 1000)
		S: * QUOTA "Other" (STORAGE 1 2)
		S: A0001 OK done
		C: A0002 GETQUOTAROOT "INBOX"
		S: * QUOTAROOT "INBOX"
		S: A0002 OK done
		C: A0003 GETQUOTAROOT "INBOX"
		S: A0003 NO no quota here
		C: A0004 GETQUOTAROOT "INBOX"
		S: * QUOTA "" (STORAGE 1 18446744073709551615)
		S: A0004 OK
	`)
	ctx := t.Context()
	if got, err := c.Quota(ctx); err != nil || got == nil || *got != (model.Quota{Used: 10240, Limit: 524288}) {
		t.Errorf("%+v, %v", got, err)
	}
	for range 2 {
		if got, err := c.Quota(ctx); err != nil || got != nil {
			t.Errorf("%+v, %v", got, err)
		}
	}
	if got, err := c.Quota(ctx); err != nil || got.Limit < 1<<60 {
		t.Errorf("no limit: %+v, %v", got, err)
	}
	if got, err := script(t, "", "").Quota(ctx); err != nil || got != nil {
		t.Errorf("no QUOTA: %+v, %v", got, err)
	}
}

package smtpd

import (
	"io"
	"net"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

func TestParsePath(t *testing.T) {
	for _, tt := range []struct {
		arg, prefix, want string
		ok                bool
	}{
		{"FROM:<a@b.c> SIZE=100", "FROM:", "a@b.c", true},
		{"from: <>", "FROM:", "", true},
		{"FROM:< a@b >", "FROM:", "a@b", true},
		{"TO:x@y", "TO:", "x@y", true},
		{"TO: x@y NOTIFY=NEVER", "TO:", "x@y", true},
		{"TO:<x@y", "TO:", "", false},
		{"TO: ", "TO:", "", false},
		{"TO", "TO:", "", false},
		{"FROM:<x@y>", "TO:", "", false},
	} {
		if got, ok := parsePath(tt.arg, tt.prefix); ok != tt.ok || ok && got != tt.want {
			t.Errorf("%q: got %q, %t", tt.arg, got, ok)
		}
	}
}

// dialog sends everything at once and returns what the server says until it
// closes the connection, or until it waits for more.
func dialog(t *testing.T, store *mailstore.Store, lines ...string) string {
	t.Helper()
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		Handle(t.Context(), server, store)
	}()
	go func() { _, _ = io.WriteString(client, strings.Join(lines, "\r\n")+"\r\n") }()
	_ = client.SetReadDeadline(time.Now().Add(10 * time.Second))
	out, err := io.ReadAll(client)
	if err != nil {
		t.Fatalf("after %q: %v", out, err)
	}
	return strings.TrimPrefix(string(out), "220 lowmail.test ESMTP LowMail Test\r\n")
}

func newStore() *mailstore.Store {
	return mailstore.New([]mailstore.User{{Email: "ana@x", Password: "a"}, {Email: "Bia@x", Password: "b"}})
}

func auth(user, password string) string {
	return "AUTH PLAIN " + wire.EncodeBase64([]byte("\x00"+user+"\x00"+password))
}

func TestCommands(t *testing.T) {
	const bye = "221 2.0.0 lowmail.test closing connection\r\n"
	const accepted = "235 2.7.0 Authentication successful\r\n"
	const refused = "535 5.7.8 Authentication credentials invalid\r\n"
	const cancelled = "501 5.7.0 Authentication cancelled\r\n"
	const ok = "250 2.1.0 OK\r\n"
	login := auth("ANA@x", "a")
	b64 := func(s string) string { return wire.EncodeBase64([]byte(s)) }
	for _, tt := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"EHLO", []string{"ehlo  me "}, "250-lowmail.test Hello me\r\n250-AUTH PLAIN LOGIN XOAUTH2 OAUTHBEARER\r\n250-SIZE 52428800\r\n" +
			"250-8BITMIME\r\n250-SMTPUTF8\r\n250 ENHANCEDSTATUSCODES\r\n"},
		{"others", []string{"HELO me", " NOOP ", " NOOP", "NOOP x", "HELP", "vrfy x", "STARTTLS", "BDAT 1", "nope", ""},
			"250 lowmail.test\r\n500 5.5.2 Command not recognized\r\n500 5.5.2 Command not recognized\r\n250 2.0.0 OK\r\n214 2.0.0 See RFC 5321\r\n" +
				"252 2.5.0 Cannot VRFY user\r\n502 5.5.1 Command not implemented\r\n502 5.5.1 Command not implemented\r\n" +
				"500 5.5.2 Command not recognized\r\n500 5.5.2 Command not recognized\r\n"},
		{"AUTH refused", []string{"AUTH", "AUTH CRAM-MD5", "AUTH PLAIN =", "AUTH PLAIN !", auth("ana@x", "b"), auth("eve@x", "a"), "AUTH XOAUTH2 ="},
			"504 5.5.4 Unrecognized authentication type\r\n504 5.5.4 Unrecognized authentication type\r\n" + strings.Repeat(refused, 5)},
		{"AUTH cancelled", []string{"AUTH PLAIN", "*", "AUTH LOGIN", "*", "AUTH LOGIN " + b64("ana@x"), "*", "AUTH OAUTHBEARER", "*"},
			"334 \r\n" + cancelled + "334 VXNlcm5hbWU6\r\n" + cancelled + "334 UGFzc3dvcmQ6\r\n" + cancelled + "334 \r\n" + cancelled},
		{"AUTH LOGIN", []string{"auth login", b64("ana@x"), b64("b"), "auth login !", b64("a"), "AUTH LOGIN " + b64("ana@x"), b64("a"), "AUTH LOGIN"},
			"334 VXNlcm5hbWU6\r\n334 UGFzc3dvcmQ6\r\n" + refused + "334 UGFzc3dvcmQ6\r\n" + refused + "334 UGFzc3dvcmQ6\r\n" + accepted +
				"503 5.5.1 Already authenticated\r\n"},
		{"order", []string{"MAIL FROM:<a@b>", "RCPT TO:<a@b>", "DATA", login, "RCPT TO:<a@b>", "MAIL FROM:<>", "MAIL FROM:<>", "DATA", "RSET", "DATA"},
			"530 5.7.0 Authentication required\r\n503 5.5.1 Need MAIL command\r\n503 5.5.1 Need MAIL command\r\n" + accepted +
				"503 5.5.1 Need MAIL command\r\n" + ok + "503 5.5.1 Nested MAIL command\r\n503 5.5.1 Need RCPT command\r\n250 2.0.0 OK\r\n503 5.5.1 Need MAIL command\r\n"},
		{"EHLO ends the transaction", []string{login, "MAIL FROM:<a@b>", "HELO me", "MAIL FROM:<a@b>"}, accepted + ok + "250 lowmail.test\r\n" + ok},
		{"parameters", []string{login, "MAIL a@b", "MAIL FROM:<a@b> BODY=8BITMIME size=52428801", "MAIL FROM:a@b SIZE=52428800", "RCPT <a@b>", "RCPT TO:<>", "RCPT TO:<a@b"},
			accepted + "501 5.5.4 Syntax: MAIL FROM:<address>\r\n552 5.3.4 Message size exceeds fixed maximum message size\r\n" + ok +
				strings.Repeat("501 5.5.4 Syntax: RCPT TO:<address>\r\n", 3)},
	} {
		if got := dialog(t, newStore(), append(tt.lines, "QUIT")...); got != tt.want+bye {
			t.Errorf("%s:\ngot  %q\nwant %q", tt.name, got, tt.want+bye)
		}
	}
	if got := dialog(t, newStore(), strings.Repeat("x", 2*maxLine)); got != "500 5.5.2 Line too long\r\n" {
		t.Errorf("a long line: %q", got)
	}
}

func TestTooManyRecipients(t *testing.T) {
	lines := []string{auth("ana@x", "a"), "MAIL FROM:<ana@x>"}
	lines = append(lines, slices.Repeat([]string{"RCPT TO:<eve@y>"}, maxRecipients+1)...)
	got := dialog(t, newStore(), append(lines, "QUIT")...)
	if strings.Count(got, "250 2.1.5 OK\r\n") != maxRecipients || strings.Count(got, "452 4.5.3 Too many recipients\r\n") != 1 {
		t.Errorf("got %q", got)
	}
}

func TestDelivery(t *testing.T) {
	store := newStore()
	changed := store.Changed()
	got := dialog(t, store, "HELO there", auth("ana@x", "a"), "MAIL FROM:<ana@x>",
		"RCPT TO:<eve@y>", "RCPT TO:<BIA@X>", "RCPT TO:<bia@x>", "RCPT TO:<Eve@y>",
		"DATA", "Subject: one", "", "..", ".hidden", "two\nthree", ".", "NOOP", "DATA", "QUIT")
	id := regexp.MustCompile(`250 2\.0\.0 OK: queued as (LM[0-9A-F]{8}1)\r\n250 2\.0\.0 OK\r\n503 `).FindStringSubmatch(got)
	if id == nil {
		t.Fatalf("got %q", got)
	}
	select {
	case <-changed:
	default:
		t.Error("the IMAP sessions were not told")
	}
	state := store.Lock()
	defer store.Unlock()
	const body = "Subject: one\r\n\r\n.\r\nhidden\r\ntwo\r\nthree\r\n"
	if len(state.Outbound) != 1 || state.Outbound[0].From != "ana@x" || !slices.Equal(state.Outbound[0].Rcpt, []string{"eve@y", "Eve@y"}) ||
		string(state.Outbound[0].Raw) != body {
		t.Errorf("outbound %q", state.Outbound)
	}
	if n := len(state.Mailbox("ana@x", "INBOX").Messages); n != 0 {
		t.Errorf("Ana got %d messages", n)
	}
	inbox := state.Mailbox("bia@x", "INBOX").Messages
	if len(inbox) != 1 || !inbox[0].Recent || inbox[0].Flags != nil || time.Since(inbox[0].InternalDate) > time.Minute {
		t.Fatalf("Bia got %+v", inbox)
	}
	raw := string(inbox[0].Data.Raw)
	trace := regexp.MustCompile(`^Return-Path: <ana@x>\r\nReceived: from there by lowmail\.test \(LowMail Test\) with ESMTP id ` + id[1] +
		`\r\n for <BIA@X>; [A-Z][a-z]{2}, [1-9]\d? [A-Z][a-z]{2} \d{4} \d\d:\d\d:\d\d [+-]\d{4}\r\n`).FindString(raw)
	if trace == "" || raw != trace+body {
		t.Errorf("raw %q", raw)
	}
}

func TestDeliveryWithoutHelo(t *testing.T) {
	store := newStore()
	dialog(t, store, auth("ana@x", "a"), "MAIL FROM:<>", "RCPT TO:<ana@x>", "DATA", ".", "QUIT")
	state := store.Lock()
	defer store.Unlock()
	inbox := state.Mailbox("ana@x", "INBOX").Messages
	if len(inbox) != 1 || !strings.HasPrefix(string(inbox[0].Data.Raw), "Return-Path: <>\r\nReceived: from unknown by ") || state.Outbound != nil {
		t.Errorf("got %+v and %+v", inbox, state.Outbound)
	}
}

// A message over the limit is read up to its end, and the session goes on.
func TestTooLargeAMessage(t *testing.T) {
	store := newStore()
	line := strings.Repeat("x", 1<<20)
	lines := []string{auth("ana@x", "a"), "MAIL FROM:<ana@x>", "RCPT TO:<ana@x>", "DATA"}
	lines = append(lines, slices.Repeat([]string{line}, maxSize/len(line)+1)...)
	got := dialog(t, store, append(lines, ".", "DATA", "QUIT")...)
	if !strings.Contains(got, "354 End data with <CR><LF>.<CR><LF>\r\n552 5.3.4 Message size exceeds fixed maximum message size\r\n503 5.5.1 Need MAIL command\r\n") {
		t.Errorf("got %q", got)
	}
	state := store.Lock()
	defer store.Unlock()
	if len(state.Mailbox("ana@x", "INBOX").Messages) != 0 {
		t.Error("the message was delivered")
	}
}

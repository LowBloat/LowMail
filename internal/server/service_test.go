package server

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver"
)

// The webmail with the real engine and the mail server for the tests.

const alice = "alice@lowmail.test"

// draft is a new message to a remote address.
func (b *browser) draft(subject string) object {
	b.t.Helper()
	r := b.post("/api/rpc/compose.prepare", object{"mode": "new"})
	if r.status != 200 {
		b.t.Fatalf("%d %s", r.status, r.body)
	}
	d := object{}
	decodeInto(b.t, r.body, &d)
	d["to"], d["subject"], d["html"] = []object{{"email": "carol@example.com"}}, subject, "<p>Oi</p>"
	return d
}

func (b *browser) call(method string, params any) reply {
	b.t.Helper()
	r := b.post("/api/rpc/"+method, params)
	if r.status != 200 {
		b.t.Fatalf("%s: %d %s", method, r.status, r.body)
	}
	return r
}

// sent counts the messages with this subject that the mail server relayed.
func sent(mail *testserver.Server, subject string) (n int) {
	for _, m := range mail.Outbound() {
		if bytes.Contains(m.Raw, []byte("Subject: "+subject)) {
			n++
		}
	}
	return n
}

// hold signs in and holds a message for 30 seconds.
func hold(t *testing.T, e *webmail, mail *testserver.Server, subject string) *browser {
	t.Helper()
	b := e.as("alice")
	r := b.call("messages.sendLater", object{"draft": b.draft(subject), "saveCopy": true, "delaySeconds": 30})
	if r.json("status") != "waiting" || sent(mail, subject) != 0 {
		t.Fatal(r.body)
	}
	return b
}

func TestHeldMessageGoesOutOnSignOut(t *testing.T) {
	e, mail := startReal(t)
	b := hold(t, e, mail, "Saindo")
	b.post("/api/logout", nil).want(t, 200, "{}")
	if sent(mail, "Saindo") != 1 {
		t.Error("signing out sends what was held")
	}
}

func TestHeldMessageGoesOutWhenTheSessionExpires(t *testing.T) {
	e, mail := startReal(t)
	hold(t, e, mail, "Expirou")
	time.Sleep(20 * time.Millisecond)
	e.sessions.reap(time.Millisecond)
	if e.sessions.count() != 0 || sent(mail, "Expirou") != 1 {
		t.Error("an expired session sends what was held")
	}
}

func TestHeldMessageGoesOutOnShutdownWithATabOpen(t *testing.T) {
	e, mail := startReal(t)
	b := hold(t, e, mail, "Desligando")
	next, closeStream := b.stream()
	defer closeStream()
	e.stop()
	select {
	case err := <-e.served:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the open tab holds the end back")
	}
	if sent(mail, "Desligando") != 1 {
		t.Error("shutting down sends what was held")
	}
	// The tab heard about it before its stream ended.
	heard := ""
	for !strings.HasPrefix(heard, "end") && !strings.Contains(heard, "outboxSent") {
		heard = next()
	}
	if !strings.Contains(heard, "outboxSent") {
		t.Error("the tab did not hear about it")
	}
}

// schedule signs in and schedules a message for an hour from now.
func schedule(t *testing.T, e *webmail, subject string) (*browser, string) {
	t.Helper()
	b := e.as("alice")
	r := b.call("scheduled.create", object{"draft": b.draft(subject), "saveCopy": true, "sendAt": time.Now().Add(time.Hour).UnixMilli()})
	return b, r.json("id")
}

func TestScheduledMessageWaitsForASession(t *testing.T) {
	e, mail := startReal(t)
	b, id := schedule(t, e, "Agendada na web")
	// Signing out does not send it (unlike a held message): it waits.
	b.post("/api/logout", nil).want(t, 200, "{}")
	// Its time passes while the user is away: still nothing.
	if _, err := e.store.Reschedule(alice, id, time.Now().Add(-time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if sent(mail, "Agendada na web") != 0 {
		t.Error("no session, no sending")
	}
	// The next sign-in sends it.
	b.login("alice", "alice")
	eventually(t, "the message to go", func() bool { return sent(mail, "Agendada na web") == 1 })
	eventually(t, "the list to be empty", func() bool { return b.call("scheduled.list", object{}).body == "[]" })
}

func TestScheduledMessageGoesOnceWithTwoSessions(t *testing.T) {
	e, mail := startReal(t)
	a, id := schedule(t, e, "Duas sessoes")
	b := e.as("alice")
	if r := b.call("scheduled.list", object{}); strings.Count(r.body, `"sendAt"`) != 1 {
		t.Errorf("every session sees the list: %s", r.body)
	}
	// Due now: each session's client looks; the store lets one send it.
	b.call("scheduled.reschedule", object{"id": id, "sendAt": time.Now().Add(-time.Millisecond).UnixMilli()})
	eventually(t, "the message to go", func() bool { return sent(mail, "Duas sessoes") > 0 })
	// Signing one out leaves the other working; nothing goes twice.
	a.post("/api/logout", nil).want(t, 200, "{}")
	time.Sleep(300 * time.Millisecond)
	if n := sent(mail, "Duas sessoes"); n != 1 {
		t.Errorf("sent %d times", n)
	}
	b.call("scheduled.list", object{}).want(t, 200, "[]")
}

func TestUploadSendAndDownload(t *testing.T) {
	e, _ := startReal(t)
	b := e.as("alice")
	body, contentType := form([3]string{"nota fiscal.txt", "text/plain", "conteudo"})
	r := b.do("POST", "/api/upload", body, contentType, "X-LowMail: 1")
	var up struct {
		Uploads []object `json:"uploads"`
	}
	decodeInto(t, r.body, &up)
	if r.status != 200 || len(up.Uploads) != 1 || up.Uploads[0]["filename"] != "nota fiscal.txt" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	d := b.draft("Pela web")
	up.Uploads[0]["source"] = "upload"
	d["attachments"] = up.Uploads
	if r := b.call("compose.send", object{"draft": d}); r.json("saved") != "true" {
		t.Error(r.body)
	}

	// The attachment of the copy, as a download and as a preview.
	var page struct {
		Items []struct {
			UID uint32 `json:"uid"`
		} `json:"items"`
	}
	decodeInto(t, b.call("messages.list", object{"folder": "Sent", "limit": 1}).body, &page)
	var message struct {
		Attachments []struct {
			Part string `json:"part"`
		} `json:"attachments"`
	}
	if len(page.Items) != 1 {
		t.Fatal("no copy in Sent")
	}
	uid := page.Items[0].UID
	decodeInto(t, b.call("messages.get", object{"folder": "Sent", "uid": uid}).body, &message)
	if len(message.Attachments) != 1 {
		t.Fatal("no attachment")
	}
	path := "/api/download/attachment?folder=Sent&uid=" + itoa(uid) + "&part=" + message.Attachments[0].Part
	r = b.get(path)
	r.want(t, 200, "conteudo")
	if got := r.header.Get("Content-Disposition"); got != `attachment; filename="nota fiscal.txt"; filename*=UTF-8''nota%20fiscal%2Etxt` {
		t.Error(got)
	}
	if got := b.get(path + "&inline=1").header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Error(got)
	}
	r = b.get("/api/download/message?folder=Sent&uid=" + itoa(uid))
	if got := r.header.Get("Content-Disposition"); !strings.HasPrefix(got, `attachment; filename="Pela web.eml";`) {
		t.Error(got)
	}
	// A session of the engine: folders with their roles, and no such method.
	if r := b.call("folders.list", object{}); !strings.Contains(r.body, `"role":"sent"`) {
		t.Error(r.body)
	}
	if r := b.post("/api/rpc/no.such", object{}); r.status != 404 {
		t.Errorf("%d %s", r.status, r.body)
	}
	if r := e.browser().login("alice", "wrong"); r.status != 401 || r.json("kind") != "auth" {
		t.Errorf("%d %s", r.status, r.body)
	}
}

func TestCheckAgainstTheMailServer(t *testing.T) {
	needService(t)
	config := testConfig(t)
	mail := startMail(t, &config, false)
	var out strings.Builder
	if !Check(t.Context(), &out, config, "alice", "alice", "carol@example.com") {
		t.Error("a check failed")
	}
	for _, step := range []string{"IMAP sign-in", "folders", "inbox list", "read newest message", "conversation", "search", "search in every folder",
		"sort by subject, unread only", "quota", "folder create/rename/delete", "draft save/reopen/discard", "filters (ManageSieve)", "SMTP sign-in", "send"} {
		if !strings.Contains(out.String(), "  [ ok ] "+step+": ") {
			t.Errorf("no %s", step)
		}
	}
	if t.Failed() {
		t.Log(out.String())
	}
	if sent(mail, "LowMail check ") != 1 {
		t.Error("no message was sent")
	}
	out.Reset()
	if Check(t.Context(), &out, config, "alice", "wrong", "") || !strings.Contains(out.String(), "\nStopped: nothing else can be checked without IMAP.") {
		t.Error(out.String())
	}
}

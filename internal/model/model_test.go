package model

import (
	"encoding/json/v2"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
)

func encode(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The JSON the interface, the database and the Rust builds agreed on.
func TestJSONShape(t *testing.T) {
	for _, c := range []struct {
		value any
		want  string
	}{
		{Address{Email: "a@b.c"}, `{"email":"a@b.c"}`},
		{NewAddress(" ", "a@b.c"), `{"email":"a@b.c"}`},
		{NewAddress("Ana", "a@b.c"), `{"name":"Ana","email":"a@b.c"}`},
		{Folder{Path: "INBOX", Role: RoleInbox},
			`{"path":"INBOX","name":"","displayPath":"","parent":null,"delimiter":null,"depth":0,"role":"inbox","subscribed":false,"selectable":false,"canHaveChildren":false,"total":0,"unread":0}`},
		{Folder{}.Role, `null`},
		{MessagePage{}, `{"folder":"","uidValidity":0,"total":0,"offset":0,"items":[],"uids":[]}`},
		{MessagePage{Threads: &[][]uint32{{1, 2}}, Cached: true},
			`{"folder":"","uidValidity":0,"total":0,"offset":0,"items":[],"uids":[],"threads":[[1,2]],"cached":true}`},
		{MessageSummary{}, `{"uid":0,"folder":"","messageId":null,"subject":"","from":[],"to":[],"cc":[],"date":0,"size":0,"flags":{"seen":false,"flagged":false,"answered":false,"forwarded":false,"draft":false,"deleted":false,"junk":false},"hasAttachments":false,"priority":"normal","inReplyTo":null,"listUnsubscribe":false}`},
		{DraftAttachment{AttachmentSource: AttachmentSource{Source: SourcePart, Folder: "INBOX", UID: 3, Part: "2"}},
			`{"source":"part","folder":"INBOX","uid":3,"part":"2","filename":"","contentType":"","size":0,"inline":false,"contentId":null}`},
		{EventConnection{}, `{"type":"connection","online":false}`},
		{MailEvent(EventOutboxFailed{ID: "1", Error: apperr.NewServer("no")}),
			`{"type":"outboxFailed","id":"1","subject":"","error":{"kind":"server","message":"no"},"savedInDrafts":false}`},
		{[]TrustWarning{{Kind: WarnNotAuthenticated}, {Kind: WarnLookalike, Domain: "a", Imitates: "b"}},
			`[{"kind":"notAuthenticated"},{"kind":"lookalike","domain":"a","imitates":"b"}]`},
		{Query{Kind: QueryAnd}, `{"kind":"and","terms":[]}`},
		{Query{Kind: QueryNot, Term: &Query{Kind: QueryFrom}}, `{"kind":"not","term":{"kind":"from","value":""}}`},
		{Query{Kind: QueryUnread}, `{"kind":"unread"}`},
	} {
		if got := encode(t, c.value); got != c.want {
			t.Errorf("%T\n got %s\nwant %s", c.value, got, c.want)
		}
	}
}

func TestMessageFlattensItsSummary(t *testing.T) {
	var m Message
	m.UID, m.Folder, m.Headers = 7, "INBOX", [][2]string{{"Subject", "x"}}
	var got map[string]any
	if err := json.Unmarshal([]byte(encode(t, m)), &got); err != nil {
		t.Fatal(err)
	}
	if got["uid"] != 7.0 || got["html"] != nil || got["trust"] == nil {
		t.Errorf("got %v", got)
	}
	if _, ok := got["pgp"]; ok {
		t.Error("pgp is absent when there is none")
	}
	if _, ok := got["invites"]; ok {
		t.Error("invites are absent when there are none")
	}
}

func TestDefaults(t *testing.T) {
	var a AccountConfig
	if err := json.Unmarshal([]byte(`{"id":"1","email":"a@b.c","username":"a","imap":{"host":"h","port":993},"smtp":{"host":"h","port":587,"security":"startTls"}}`), &a); err != nil {
		t.Fatal(err)
	}
	if !a.SMTPAuth || a.IMAP.Security != SecurityTLS || a.SMTP.Security != SecurityStartTLS || a.Sieve != nil {
		t.Errorf("got %+v", a)
	}
	var s Sort
	if err := json.Unmarshal([]byte(`{"field":"size"}`), &s); err != nil || !s.Descending || s.Field != SortSize {
		t.Errorf("got %+v (%v)", s, err)
	}
	var d Draft
	if err := json.Unmarshal([]byte(`{"from":null,"mode":"replyAll","attachments":[{"source":"upload","id":"u","filename":"f","contentType":"text/plain"}]}`), &d); err != nil {
		t.Fatal(err)
	}
	if d.Mode != ComposeReplyAll || d.Attachments[0].Source != SourceUpload || d.Attachments[0].ID != "u" {
		t.Errorf("got %+v", d)
	}
}

func TestInvalidValuesAreRefused(t *testing.T) {
	for _, c := range []struct {
		into any
		json string
	}{
		{new(Security), `"ssl"`},
		{new(Query), `{"kind":"nope"}`},
		{new(Query), `{"kind":"from"}`},
		{new(FolderRole), `"nope"`},
		{new(SourceKind), `"disk"`},
	} {
		if err := json.Unmarshal([]byte(c.json), c.into); err == nil {
			t.Errorf("%T took %s", c.into, c.json)
		}
	}
	var q Query
	in := `{"kind":"or","terms":[{"kind":"larger","bytes":10},{"kind":"not","term":{"kind":"on","date":"2026-01-02"}}]}`
	if err := json.Unmarshal([]byte(in), &q); err != nil || encode(t, q) != in {
		t.Errorf("round trip: %s (%v)", encode(t, q), err)
	}
}

func TestFollowUpDue(t *testing.T) {
	if _, ok := (FollowUpAsk{}).Due(5); ok {
		t.Error("asks for nothing")
	}
	if at, _ := (FollowUpAsk{AfterMs: Ptr[int64](-3)}).Due(5); at != 5 {
		t.Errorf("got %d", at)
	}
	if at, _ := (FollowUpAsk{At: Ptr[int64](9), AfterMs: Ptr[int64](1)}).Due(5); at != 9 {
		t.Errorf("got %d", at)
	}
}

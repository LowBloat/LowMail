package service

import (
	"encoding/json/jsontext"
	"reflect"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

func TestParams(t *testing.T) {
	type nested struct {
		messageParams
		Name    string         `json:"name"`
		Note    *string        `json:"note"`
		Any     jsontext.Value `json:"any"`
		Move    jsontext.Value `json:"move" default:""`
		Copy    bool           `json:"copy" default:"true"`
		Limit   uint32         `json:"limit" default:"100"`
		Sort    model.Sort     `json:"sort" default:"{}"`
		Words   []string       `json:"words" default:""`
		Message *[]string      `json:"list"`
	}
	least := `"folder":"INBOX","uid":7,"name":"x","any":null`
	want := nested{messageParams: messageParams{"INBOX", 7}, Name: "x", Any: jsontext.Value("null"), Copy: true, Limit: 100, Sort: model.DefaultSort()}
	for _, text := range []string{`{` + least + `}`, `{` + least + `,"note":null,"unknown":{"a":[1]},"FOLDER":3}`} {
		got, err := params[nested](jsontext.Value(text))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v", text, got, err)
		}
	}
	got, err := params[nested](jsontext.Value(`{` + least + `,"note":"n","move":"","copy":false,"limit":0,"sort":{"field":"size","descending":false},"words":["a"],"list":[]}`))
	if err != nil || *got.Note != "n" || string(got.Move) != `""` || got.Copy || got.Limit != 0 || got.Sort.Field != model.SortSize || len(got.Words) != 1 || got.Message == nil {
		t.Errorf("%+v, %v", got, err)
	}

	for text, detail := range map[string]string{
		``:                                     "missing field `folder`",
		`null`:                                 "missing field `folder`",
		`{"uid":7,"name":"x","any":1}`:         "missing field `folder`",
		`{"folder":"a","uid":7,"name":"x"}`:    "missing field `any`",
		`{` + least + `,"copy":null}`:          "`copy` is null",
		`{` + least + `,"words":null}`:         "`words` is null",
		`{` + least + `,"limit":-1}`:           "/limit",
		`{` + least + `,"limit":1.5}`:          "/limit",
		`{` + least + `,"note":3}`:             "unexpected number at /note",
		`{` + least + `,"words":["a",{}]}`:     "/words/1",
		`{` + least + `,"sort":{"field":"x"}}`: "/sort",
		`[1]`:                                  "unexpected",
		`{"folder":`:                           "EOF",
	} {
		got, err := params[nested](jsontext.Value(text))
		if err == nil || !reflect.DeepEqual(got, nested{}) {
			t.Errorf("%s: %+v, %v", text, got, err)
			continue
		}
		if e := apperr.From(err); e.Kind != apperr.Invalid || e.Message != "Invalid request." || !strings.Contains(e.Detail, detail) || strings.Contains(e.Detail, "Go ") {
			t.Errorf("%s: %s, want %q", text, describe(err), detail)
		}
	}
	if _, err := params[struct{}](nil); err != nil {
		t.Error(err)
	}
}

func TestDispatch(t *testing.T) {
	c, _ := signIn(t)
	if info := rpc[AccountInfo](t, c, "account.info", `null`); info.Email != alice {
		t.Errorf("info %+v", info)
	}
	for _, method := range []string{"", "folders", "folders.x", "messages.x", "compose.x", "scheduled.x", "labels.x", "contacts.x", "calendar.x", "x.y", "Account.info"} {
		if e := rpcError(t, c, method, `{}`); e.Kind != apperr.NotFound || e.Message != "Unknown method: "+method {
			t.Errorf("%q: %+v", method, e)
		}
	}

	if got := rpc[jsontext.Value](t, c, "settings.get", ``); string(got) != `{}` {
		t.Errorf("settings %s", got)
	}
	if got := rpc[jsontext.Value](t, c, "settings.set", `{"settings":{"theme":"dark","n":[1,null]}}`); string(got) != `null` {
		t.Errorf("a method without a result answers %s", got)
	}
	if got := rpc[jsontext.Value](t, c, "settings.get", `{}`); string(got) != `{"theme":"dark","n":[1,null]}` {
		t.Errorf("settings %s", got)
	}
	if e := rpcError(t, c, "settings.set", `{}`); e.Detail != "missing field `settings`" {
		t.Errorf("%+v", e)
	}

	up := must(c.AddUpload("a.txt", "", []byte("x")))(t)
	rpc[any](t, c, "uploads.delete", `{"id":"`+up.ID+`"}`)
	if _, _, ok := c.uploads.get(up.ID); ok {
		t.Error("the upload is still there")
	}

	for params, want := range map[string]string{
		`{"sendAt":1}`:                       "missing field `draft`",
		`{"draft":{"subject":3},"sendAt":1}`: "/draft/subject",
	} {
		if e := rpcError(t, c, "messages.sendLater", params); e.Message != "Invalid request." || !strings.Contains(e.Detail, want) {
			t.Errorf("%s: %+v", params, e)
		}
	}
	for _, params := range []string{`{"draft":{}}`, `{"message":{}}`} {
		if e := rpcError(t, c, "messages.sendLater", params); e.Message != "Say when to send the message." {
			t.Errorf("%s: %+v", params, e)
		}
	}
	if e := rpcError(t, c, "folders.rename", `{"path":"a","name":"b","parent":3}`); e.Message != "Invalid request." {
		t.Errorf("%+v", e)
	}
	if got := rpc[jsontext.Value](t, c, "messages.outbox", `{}`); string(got) != `[]` {
		t.Errorf("outbox %s", got)
	}
	// Without a copy there is nothing to answer at once.
	for method, params := range map[string]string{
		"messages.list":      `{"folder":"INBOX","cached":true}`,
		"messages.searchAll": `{"filter":{"text":"a"},"cached":true,"group":true}`,
	} {
		if got := rpc[jsontext.Value](t, c, method, params); string(got) != `null` {
			t.Errorf("%s: %s", method, got)
		}
	}
	if e := rpcError(t, c, "messages.searchAll", `{"filter":{"query":{"kind":"on","date":"soon"}},"cached":true}`); e.Kind != apperr.Invalid {
		t.Errorf("%+v", e)
	}
}

func TestContactsOverRPC(t *testing.T) {
	c, _ := signIn(t)
	type list = []model.Contact
	ana := rpc[model.Contact](t, c, "contacts.save", `{"contact":{"name":"Ana","emails":["ana@example.com"],"groups":["Família"]}}`)
	if ana.ID == "" {
		t.Errorf("saved %+v", ana)
	}
	if got := rpc[*model.Contact](t, c, "contacts.get", `{"id":"`+ana.ID+`"}`); got == nil || got.Name != "Ana" {
		t.Errorf("got %+v", got)
	}

	card := func(name, email string) string {
		return `BEGIN:VCARD\r\nVERSION:3.0\r\nFN:` + name + `\r\nEMAIL:` + email + `\r\nEND:VCARD\r\n`
	}
	cards := "\uFEFF" + card("Ana B", "ANA@example.com") + card("Rui", "rui@example.com")
	if got := rpc[importResult](t, c, "contacts.import", `{"text":"`+cards+`","group":" Trabalho "}`); got != (importResult{Added: 1, Skipped: 1}) {
		t.Errorf("imported %+v", got)
	}
	if got := rpc[importResult](t, c, "contacts.import", `{"text":"Name,E-mail\nEva,eva@example.com\n"}`); got.Added != 1 {
		t.Errorf("imported %+v", got)
	}
	if got := rpc[[]string](t, c, "contacts.groups", ``); len(got) != 2 {
		t.Errorf("groups %q", got)
	}
	if got := rpc[[]model.Address](t, c, "contacts.groupMembers", `{"group":"Trabalho"}`); len(got) != 1 || got[0].Email != "rui@example.com" || *got[0].Name != "Rui" {
		t.Errorf("members %+v", got)
	}
	got := rpc[[]model.Address](t, c, "compose.suggest", `{"query":" FAM"}`)
	if len(got) != 1 || got[0].Email != "group:Família" {
		t.Errorf("suggested %+v", got)
	}
	if got := rpc[[]model.Address](t, c, "compose.suggest", `{"query":"rui"}`); len(got) != 1 || got[0].Email != "rui@example.com" {
		t.Errorf("suggested %+v", got)
	}
	export := rpc[struct {
		VCard string `json:"vcard"`
	}](t, c, "contacts.export", `{"ids":["`+ana.ID+`"]}`)
	if !strings.Contains(export.VCard, "ana@example.com") || strings.Contains(export.VCard, "rui@example.com") {
		t.Errorf("exported %s", export.VCard)
	}
	rpc[any](t, c, "contacts.delete", `{"ids":["`+ana.ID+`"]}`)
	if got := rpc[list](t, c, "contacts.list", `{}`); len(got) != 2 {
		t.Errorf("contacts %+v", got)
	}
}

// The methods for folders and messages, as the interface sees their answers.
func TestMailOverRPC(t *testing.T) {
	c, server := signIn(t)
	for _, step := range []struct{ method, params, want string }{
		{"folders.create", `{"name":"Notas"}`, `{"path":"Notas"}`},
		{"folders.create", `{"name":"2026","parent":"Notas"}`, `{"path":"Notas/2026"}`},
		{"folders.rename", `{"path":"Notas/2026","name":"2027"}`, `{"path":"Notas/2027"}`},
		{"folders.rename", `{"path":"Notas/2027","name":"2027","parent":null}`, `{"path":"2027"}`},
		{"folders.rename", `{"path":"2027","name":"2027","parent":"Notas"}`, `{"path":"Notas/2027"}`},
		{"folders.subscribe", `{"path":"Notas","subscribed":false}`, `null`},
		{"folders.counts", `{"paths":["Notas","Nowhere"]}`, `[{"path":"Notas","total":0,"unread":0}]`},
		{"messages.summaries", `{"folder":"INBOX","uids":[]}`, `[]`},
		{"messages.summaries", `{"folder":"INBOX","uids":[4000000]}`, `[]`},
	} {
		if got := rpc[jsontext.Value](t, c, step.method, step.params); string(got) != step.want {
			t.Errorf("%s %s: %s", step.method, step.params, got)
		}
	}

	if got := rpc[jsontext.Value](t, c, "messages.list", `{"folder":"Notas"}`); !strings.HasSuffix(string(got), `,"total":0,"offset":0,"items":[],"uids":[]}`) {
		t.Errorf("an empty page: %s", got)
	}

	// U+FFFD once for each sequence that breaks off, as browsers do it.
	uid := server.Deliver(alice, "Notas", []byte("Subject: x\r\n\r\n\xe2\x82 \xf0\x9f\x98\xc0\xaf \xed\xa0\x80 é\r\n"))
	at := func(folder string, uids ...uint32) string {
		return `{"folder":"` + folder + `","uids":` + jsonText(t, uids) + `,`
	}
	source := rpc[map[string]string](t, c, "messages.source", `{"folder":"Notas","uid":`+jsonText(t, uid)+`}`)
	if want := "Subject: x\r\n\r\n\uFFFD \uFFFD\uFFFD\uFFFD \uFFFD\uFFFD\uFFFD é\r\n"; source["source"] != want {
		t.Errorf("source %q, want %q", source["source"], want)
	}
	copied := rpc[moved](t, c, "messages.copy", at("Notas", uid)+`"dest":"Notas/2027"}`)
	junk := rpc[moved](t, c, "messages.junk", at("Notas/2027", copied.UIDs...)+`"junk":true}`)
	back := rpc[moved](t, c, "messages.junk", at("Junk", junk.UIDs...)+`"junk":false}`)
	if copied.Folder != "Notas/2027" || junk.Folder != "Junk" || back.Folder != "INBOX" || len(back.UIDs) != 1 {
		t.Fatalf("%+v, %+v, %+v", copied, junk, back)
	}
	rpc[any](t, c, "messages.flags", at("INBOX", back.UIDs...)+`"change":{"flagged":true}}`)
	archived := rpc[moved](t, c, "messages.archive", at("INBOX", back.UIDs...)+`"x":0}`)
	if got := rpc[[]model.MessageSummary](t, c, "messages.summaries", at("Archive", archived.UIDs...)+`"x":0}`); len(got) != 1 || !got[0].Flags.Flagged {
		t.Errorf("archived %+v: %+v", archived, got)
	}
	if got := rpc[*moved](t, c, "messages.delete", at("Archive", archived.UIDs...)+`"x":0}`); got == nil || got.Folder != "Trash" {
		t.Errorf("deleted: %+v", got)
	} else if gone := rpc[jsontext.Value](t, c, "messages.delete", at("Trash", got.UIDs...)+`"x":0}`); string(gone) != `null` {
		t.Errorf("deleted for good: %s", gone)
	}
	rpc[any](t, c, "folders.markRead", `{"path":"Notas"}`)
	if got := rpc[[]model.FolderCount](t, c, "folders.counts", `{"paths":["Notas"]}`); got[0].Total != 1 || got[0].Unread != 0 {
		t.Errorf("read: %+v", got)
	}
	rpc[any](t, c, "folders.empty", `{"path":"Notas"}`)
	if got := rpc[[]model.FolderCount](t, c, "folders.counts", `{"paths":["Notas"]}`); got[0].Total != 0 {
		t.Errorf("emptied: %+v", got)
	}
	rpc[any](t, c, "folders.delete", `{"path":"Notas"}`)
	for _, f := range rpc[[]model.Folder](t, c, "folders.list", `{"counts":false}`) {
		if strings.HasPrefix(f.Path, "Notas") {
			t.Errorf("%q is still there", f.Path)
		}
	}
}

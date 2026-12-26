package server

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/webui"
)

var milliseconds = regexp.MustCompile(`\(\d+ ms\)`)

func TestCheckReport(t *testing.T) {
	config := testConfig(t)
	startMail(t, &config, false)
	var calls []string
	run := func(password, sendTo string, answers map[string]any) (bool, string) {
		t.Helper()
		calls = nil
		var out strings.Builder
		e := &webmail{t: t}
		ok := check(t.Context(), &out, config, "alice", password, sendTo, func(ctx context.Context, o service.Options) (mailClient, error) {
			client, err := e.fakeSignIn(ctx, o)
			if err != nil {
				return nil, err
			}
			fake := client.(*fakeClient)
			fake.answers = map[string]any{}
			for method, answer := range answers {
				fake.answers[method] = func(params string) any {
					calls = append(calls, method+" "+params)
					return answer
				}
				if _, ok := answer.(error); ok {
					fake.answers[method] = answer
				}
			}
			t.Cleanup(func() {
				if !fake.closed.Load() {
					t.Error("the client stays open")
				}
			})
			return client, nil
		})
		text := milliseconds.ReplaceAllString(out.String(), "(N ms)")
		_, text, _ = strings.Cut(text, "\n\n")
		return ok, text
	}

	draft := model.Draft{Subject: "LowMail check draft (removed automatically)", DraftRef: &model.MessageRef{Folder: "Drafts", UID: 3}}
	good := map[string]any{
		"folders.list":         []model.Folder{{Path: "INBOX", DisplayPath: "INBOX", Role: model.RoleInbox}, {DisplayPath: "Enviados", Role: model.RoleSent}},
		"messages.list":        model.MessagePage{Total: 70, Items: []model.MessageSummary{{UID: 7, Subject: "Um relatório"}}},
		"messages.get":         object{"subject": "Um relatório", "html": "<p>", "attachments": []object{{"inline": true}, {"inline": false}}, "remoteContent": true},
		"messages.thread":      []model.MessageSummary{{UID: 7}, {UID: 8}},
		"messages.searchAll":   []model.MessageSummary{{UID: 7}},
		"quota.get":            &model.Quota{Used: 5 << 20, Limit: 100 << 20},
		"folders.create":       object{"path": "Test"},
		"folders.rename":       object{"path": "Test renamed"},
		"folders.delete":       nil,
		"compose.prepare":      draft,
		"compose.saveDraft":    draft,
		"compose.discardDraft": nil,
		"compose.send":         model.SendResult{Saved: true},
		"filters.get":          object{"filters": object{"rules": []object{{}, {}}, "vacation": object{"enabled": true}}, "foreignScript": "roundcube"},
	}
	ok, text := run("alice", "carol@example.com", good)
	text = regexp.MustCompile(`LowMail check \d+`).ReplaceAllString(text, "LowMail check N")
	const report = `  [ ok ] IMAP sign-in: accepted (N ms)
         capabilities: 
  [warn] capabilities: IDLE missing (LowMail works without it, more slowly or with fallbacks)
  [warn] capabilities: SORT missing (LowMail works without it, more slowly or with fallbacks)
  [warn] capabilities: UIDPLUS missing (LowMail works without it, more slowly or with fallbacks)
  [warn] capabilities: MOVE missing (LowMail works without it, more slowly or with fallbacks)
  [warn] capabilities: SPECIAL-USE missing (LowMail works without it, more slowly or with fallbacks)
  [ ok ] folders: 2 folders; inbox=INBOX, sent=Enviados (N ms)
  [warn] folders: no drafts folder found; LowMail creates it when first needed
  [warn] folders: no trash folder found; LowMail creates it when first needed
  [warn] folders: no junk folder found; LowMail creates it when first needed
  [ ok ] inbox list: 70 messages, first 1 loaded (N ms)
  [ ok ] read newest message: "Um relatório", 1 attachment(s), html: true, remote content blocked: true (N ms)
  [ ok ] conversation: 2 related message(s) (N ms)
  [ ok ] search: "relatório": 70 result(s) (N ms)
  [ ok ] search in every folder: 1 result(s) (N ms)
  [ ok ] sort by subject, unread only: 70 message(s) (N ms)
  [ ok ] quota: 5 MB of 100 MB (N ms)
  [ ok ] folder create/rename/delete: "LowMail check N" (N ms)
  [ ok ] draft save/reopen/discard: in Drafts (N ms)
  [ ok ] filters (ManageSieve): 2 LowMail rule(s), vacation on, other active script: roundcube (N ms)
  [ ok ] SMTP sign-in: accepted (N ms)
  [ ok ] send: to carol@example.com, copy saved in Sent (N ms)

All checks passed (8 warning(s)).
`
	if !ok || text != report {
		t.Errorf("%t %s", ok, text)
	}
	all := strings.Join(calls, "\n")
	for _, call := range []string{
		`folders.delete {"path":"Test renamed"}`, `compose.discardDraft {"folder":"Drafts","uid":3}`, `compose.prepare {"mode":"draft","source":{"folder":"Drafts","uid":3}}`,
	} {
		if !strings.Contains(all, call) {
			t.Errorf("no %s in %s", call, all)
		}
	}

	// What fails is said, and undone.
	bad := map[string]any{}
	for method, answer := range good {
		bad[method] = answer
	}
	broken := apperr.New(apperr.Server, "Refused.").WithDetail("NO")
	bad["folders.rename"], bad["filters.get"], bad["quota.get"] = broken, broken, nil
	bad["messages.list"] = model.MessagePage{}
	saved := draft
	saved.Subject = "other"
	bad["compose.saveDraft"] = saved
	ok, text = run("alice", "", bad)
	for _, line := range []string{
		"  [warn] inbox: empty: reading and search were not checked\n", "  [ ok ] quota: not reported by the server (N ms)\n",
		"  [FAIL] folder rename: Refused. (server) — NO\n", "  [warn] draft: reopened draft differs\n",
		"  [FAIL] filters (ManageSieve; set LOWMAIL_SIEVE=false if the server has none): Refused. (server) — NO\n",
		"\n2 check(s) failed, 10 warning(s). Run with LOWMAIL_LOG=debug for the protocol details.\n",
	} {
		if !strings.Contains(text, line) {
			t.Errorf("no %q in %s", line, text)
		}
	}
	if all := strings.Join(calls, "\n"); ok || !strings.Contains(all, `folders.delete {"path":"Test"}`) || !strings.Contains(all, "compose.discardDraft") {
		t.Errorf("%t %s", ok, all)
	}

	ok, text = run("wrong", "", good)
	if want := "  [FAIL] IMAP sign-in: Wrong user name or password. (auth) — no\n\nStopped: nothing else can be checked without IMAP.\n"; ok || text != want {
		t.Errorf("%t %s", ok, text)
	}
}

func TestCheckHead(t *testing.T) {
	config := testConfig(t)
	config.IMAP = ServerTemplate{"imap.{domain}", 993, model.SecurityTLS}
	config.SMTP = ServerTemplate{"smtp", 25, model.SecurityNone}
	config.Sieve, config.AcceptInvalidCerts, config.LoginLocalPart = nil, true, true
	var out strings.Builder
	e := &webmail{t: t}
	check(t.Context(), &out, config, "alice", "x", "", e.fakeSignIn)
	const head = ` check for alice@lowmail.test
  IMAP  imap.lowmail.test:993 tls (any certificate)
  SMTP  smtp:25 none (any certificate)
  Sieve off
  login name: alice

`
	if !strings.HasPrefix(out.String(), "LowMail "+webui.Version()+head) {
		t.Error(out.String())
	}
}

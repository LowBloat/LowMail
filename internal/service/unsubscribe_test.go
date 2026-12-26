package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// fromList delivers a message of a mailing list to alice.
func fromList(server *testserver.Server, subject string, headers ...string) uint32 {
	return server.Deliver(alice, "INBOX", []byte("From: Lista Rust <rust@lists.example>\r\nTo: "+alice+"\r\nSubject: "+subject+
		"\r\nDate: Mon, 2 Mar 2026 10:00:00 -0300\r\n"+strings.Join(append(headers, ""), "\r\n")+"\r\nOi\r\n"))
}

func unsubscribeInfo(t *testing.T, c *Client, uid uint32) *model.UnsubscribeInfo {
	t.Helper()
	info := must(c.message(t.Context(), "INBOX", uid, reading{}))(t).UnsubscribeInfo
	if info == nil {
		t.Fatal("no way to unsubscribe")
	}
	return info
}

func unsubscribeFrom(t *testing.T, c *Client, uid uint32, more string) model.UnsubscribeResult {
	t.Helper()
	return rpc[model.UnsubscribeResult](t, c, "messages.unsubscribe", fmt.Sprintf(`{"folder":"INBOX","uid":%d%s}`, uid, more))
}

const oneClickPost = "List-Unsubscribe-Post: List-Unsubscribe=One-Click"

func TestUnsubscribeByMail(t *testing.T) {
	c, server := signIn(t)
	headers := []string{
		"List-Id: Rust <rust.lists.example>",
		"List-Unsubscribe: <mailto:leave%2Brust@lists.example?subject=bye%20now&body=remove%20alice>, <https://lists.example/rust/u>",
	}
	uid := fromList(server, "Lista 1", headers...)
	// Without List-Unsubscribe-Post the e-mail goes before the page, and the
	// user sees it first.
	info := unsubscribeInfo(t, c, uid)
	if info.Method != model.UnsubscribeMail || info.Target != "leave+rust@lists.example" || info.List != "list:rust.lists.example" ||
		model.Str(info.Subject) != "bye now" || model.Str(info.Body) != "remove alice" || info.UnsubscribedAt != nil {
		t.Errorf("%+v", info)
	}
	before := len(server.Outbound())
	result := unsubscribeFrom(t, c, uid, "")
	if result.Method != model.UnsubscribeMail || result.Target != "leave+rust@lists.example" || result.URL != nil || result.UnsubscribedAt == nil {
		t.Errorf("%+v", result)
	}
	out := server.Outbound()[before:]
	if len(out) != 1 || out[0].From != alice || !slices.Equal(out[0].Rcpt, []string{"leave+rust@lists.example"}) {
		t.Fatalf("sent %+v", out)
	}
	if raw := string(out[0].Raw); !strings.Contains(raw, "Subject: bye now") || !strings.Contains(raw, "remove alice") || !strings.Contains(raw, "leave+rust@lists.example") {
		t.Errorf("sent %s", raw)
	}
	if n := len(withSubject(t, c, "Sent", "bye now")); n != 1 {
		t.Errorf("%d copies in Sent", n)
	}
	if people := must(c.store.Suggest(c.owner, "leave", 5))(t); len(people) != 0 {
		t.Errorf("the list was collected: %+v", people)
	}

	// The next message of the list knows; another list of the sender is not it.
	if at := unsubscribeInfo(t, c, fromList(server, "Lista 2", headers...)).UnsubscribedAt; at == nil || *at != *result.UnsubscribedAt {
		t.Errorf("unsubscribed at %v, then %v", *result.UnsubscribedAt, at)
	}
	other := fromList(server, "Lista Go", "List-Id: Go <go.lists.example>", "List-Unsubscribe: <mailto:leave@lists.example?subject=sair%20do%20go>")
	if at := unsubscribeInfo(t, c, other).UnsubscribedAt; at != nil {
		t.Errorf("another list: %d", *at)
	}
	// "Keep a copy in Sent" is off.
	unsubscribeFrom(t, c, other, `,"saveCopy":false`)
	if n := len(withSubject(t, c, "Sent", "sair do go")); n != 0 || len(server.Outbound()) != before+2 {
		t.Errorf("%d copies nobody asked for, %d sent", n, len(server.Outbound())-before)
	}
}

func TestUnsubscribeWithOneClick(t *testing.T) {
	c, server := signIn(t)
	var mu sync.Mutex
	var seen []string
	answers := []int{http.StatusOK, http.StatusInternalServerError}
	web := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.Method+" "+r.RequestURI+" "+string(body))
		w.WriteHeader(answers[len(seen)-1])
	}))
	defer web.Close()
	c.guard = netx.Guard{AllowPrivate: true, AcceptInvalidCerts: true}
	at := must(url.Parse(web.URL))(t)
	page := "https://localhost:" + at.Port() + "/u/1?t=abc"
	offers := "List-Unsubscribe: <mailto:sair@lists.example>, <" + page + ">"

	weekly := []string{"List-Id: Semanal <semanal.local.example>", offers, oneClickPost}
	uid := fromList(server, "Semanal", weekly...)
	info := unsubscribeInfo(t, c, uid)
	if info.Method != model.UnsubscribeOneClick || info.Target != "localhost" || len(info.Alternatives) != 2 ||
		info.Alternatives[0].Method != model.UnsubscribeMail || info.Alternatives[1].Method != model.UnsubscribeBrowser {
		t.Errorf("%+v", info)
	}
	before := len(server.Outbound())
	result := unsubscribeFrom(t, c, uid, "")
	if result.Method != model.UnsubscribeOneClick || result.Target != "localhost" || result.UnsubscribedAt == nil || len(server.Outbound()) != before {
		t.Errorf("%+v", result)
	}
	if at := unsubscribeInfo(t, c, fromList(server, "Semanal 2", weekly...)).UnsubscribedAt; at == nil || *at != *result.UnsubscribedAt {
		t.Errorf("then %v", at)
	}

	// The sender refuses: nothing is remembered, and the other ways are left.
	uid = fromList(server, "Diario", "List-Id: Diario <diario.local.example>", offers, oneClickPost)
	if e := rpcError(t, c, "messages.unsubscribe", fmt.Sprintf(`{"folder":"INBOX","uid":%d}`, uid)); e.Kind != apperr.Server {
		t.Errorf("refused: %v", e)
	}
	if at := unsubscribeInfo(t, c, uid).UnsubscribedAt; at != nil {
		t.Errorf("remembered at %d", *at)
	}
	mu.Lock()
	if want := "POST /u/1?t=abc List-Unsubscribe=One-Click"; !slices.Equal(seen, []string{want, want}) {
		t.Errorf("the sender got %q", seen)
	}
	mu.Unlock()
	if r := unsubscribeFrom(t, c, uid, `,"method":"browser"`); r.Method != model.UnsubscribeBrowser || model.Str(r.URL) != page || r.UnsubscribedAt != nil {
		t.Errorf("the page: %+v", r)
	}
	r := unsubscribeFrom(t, c, uid, `,"method":"mail"`)
	if at := unsubscribeInfo(t, c, uid).UnsubscribedAt; r.Method != model.UnsubscribeMail || r.Target != "sair@lists.example" || at == nil || *at != *r.UnsubscribedAt {
		t.Errorf("the e-mail: %+v, remembered at %v", r, at)
	}

	pageOnly := fromList(server, "Pagina", "List-Unsubscribe: <https://pages.example/u>")
	e := rpcError(t, c, "messages.unsubscribe", fmt.Sprintf(`{"folder":"INBOX","uid":%d,"method":"mail"}`, pageOnly))
	if e.Kind != apperr.Invalid || e.Message != "This message does not offer that way to unsubscribe." {
		t.Errorf("a way that is not offered: %v", e)
	}
}

// A message does not get requests sent to the network of the server that
// LowMail runs on, and pages are for the browser.
func TestUnsubscribeRefusals(t *testing.T) {
	c, server := signIn(t)
	before := len(server.Outbound())
	for _, target := range []string{"https://127.0.0.1:9/u", "https://localhost:9/u", "https://[::1]/u", "https://169.254.169.254/latest/meta-data"} {
		uid := fromList(server, "Um clique", "List-Unsubscribe: <"+target+">, <mailto:leave@lists.example>", oneClickPost)
		if info := unsubscribeInfo(t, c, uid); info.Method != model.UnsubscribeOneClick {
			t.Errorf("%s: %+v", target, info)
		}
		if e := rpcError(t, c, "messages.unsubscribe", fmt.Sprintf(`{"folder":"INBOX","uid":%d}`, uid)); e.Kind != apperr.Invalid {
			t.Errorf("%s: %v", target, e)
		}
		if at := unsubscribeInfo(t, c, uid).UnsubscribedAt; at != nil {
			t.Errorf("%s: remembered", target)
		}
	}
	if n := len(server.Outbound()); n != before {
		t.Errorf("%d e-mails in place of it", n-before)
	}
	page := "https://eventos-tech.example/preferencias?u=alice"
	uid := fromList(server, "Agenda", "List-Unsubscribe: <"+page+">")
	if r := unsubscribeFrom(t, c, uid, ""); r.Method != model.UnsubscribeBrowser || model.Str(r.URL) != page || r.Target != "eventos-tech.example" || r.UnsubscribedAt != nil {
		t.Errorf("a page: %+v", r)
	}
	if at := unsubscribeInfo(t, c, uid).UnsubscribedAt; at != nil {
		t.Error("a page was remembered")
	}
	e := rpcError(t, c, "messages.unsubscribe", fmt.Sprintf(`{"folder":"INBOX","uid":%d}`, fromList(server, "Sem lista")))
	if e.Kind != apperr.Invalid || e.Message != "This message does not say how to unsubscribe." {
		t.Errorf("no list: %v", e)
	}
}

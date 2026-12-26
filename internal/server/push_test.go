package server

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/server/push/pushtest"
)

func TestSubscribingABrowser(t *testing.T) {
	e := start(t)
	if r := e.browser().get("/api/push/key"); r.status != 401 {
		t.Errorf("%d: the key is for signed-in users", r.status)
	}
	alice := e.as("alice")
	client := e.last()
	key := alice.get("/api/push/key")
	if key.status != 200 || key.body != `{"publicKey":"`+e.push.PublicKey()+`"}` {
		t.Errorf("%d %s", key.status, key.body)
	}
	const endpoint = "https://push.example.net/send/alice-laptop"
	keys := pushtest.NewBrowser()
	body := object{"endpoint": endpoint, "expirationTime": nil, "keys": object{"p256dh": keys.P256DH(), "auth": keys.AuthKey()},
		"strings": object{"one": "Nova mensagem", "many": "{n} novas", "noSubject": "-"}}
	status := func(b *browser, subscribed string) {
		t.Helper()
		b.post("/api/push/status", object{"endpoint": endpoint}).want(t, 200, `{"subscribed":`+subscribed+`,"publicKey":"`+e.push.PublicKey()+`"}`)
	}

	// State-changing calls need the CSRF header.
	if r := alice.do("POST", "/api/push/subscribe", body, "Content-Type: application/json"); r.status != 403 {
		t.Errorf("%d", r.status)
	}
	if client.watching.Load() {
		t.Error("watched without a subscription")
	}
	alice.post("/api/push/subscribe", body).want(t, 200, "{}")
	status(alice, "true")
	if !client.watching.Load() {
		t.Error("new mail is watched for from now on")
	}
	// Subscribing again (a reload) keeps one subscription.
	alice.post("/api/push/subscribe", body).want(t, 200, "{}")
	if n := e.push.Count("alice@lowmail.test"); n != 1 {
		t.Errorf("%d subscriptions", n)
	}
	// The next session is watched from its start.
	e.as("alice")
	eventually(t, "the inbox to be watched", e.last().watching.Load)

	// Bob signs in on the same browser and turns them on: they are his now.
	bob := e.as("bob")
	status(bob, "false")
	bob.post("/api/push/subscribe", body).want(t, 200, "{}")
	status(alice, "false")
	bob.post("/api/push/unsubscribe", object{"endpoint": endpoint}).want(t, 200, "{}")
	status(bob, "false")

	// Push services are servers; the keys must be real.
	body["endpoint"] = "ftp://push.example.net/x"
	alice.post("/api/push/subscribe", body).want(t, 400, `{"kind":"invalid","message":"This browser's push address is not valid."}`)
	body["endpoint"], body["keys"] = endpoint, object{"p256dh": "BAAA", "auth": keys.AuthKey()}
	alice.post("/api/push/subscribe", body).want(t, 400, `{"kind":"invalid","message":"This browser's push keys are not valid."}`)
}

func TestPushesTurnedOff(t *testing.T) {
	e := start(t, func(c *Config) { c.WebPush = false })
	b := e.as("alice")
	if r := b.get("/api/config"); r.json("push") != "false" {
		t.Error(r.body)
	}
	const off = `{"kind":"unsupported","message":"Notifications with the tab closed are off on this server."}`
	b.get("/api/push/key").want(t, 501, off)
	b.post("/api/push/status", object{"endpoint": "x"}).want(t, 501, off)
}

// New mail reaches a push service, encrypted for the browser.
func TestNewMailIsPushed(t *testing.T) {
	e, mail := startReal(t)
	received := make(chan []byte, 8)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
		received <- body
	}))
	defer service.Close()

	alice := e.as("alice")
	keys := pushtest.NewBrowser()
	alice.post("/api/push/subscribe", object{"endpoint": service.URL + "/push/alice-phone", "keys": object{"p256dh": keys.P256DH(), "auth": keys.AuthKey()},
		"strings": object{"one": "Nova mensagem", "many": "{n} mensagens novas", "noSubject": "(sem assunto)"}}).want(t, 200, "{}")
	// The watcher starts with the subscription (no tab, no event stream).
	time.Sleep(500 * time.Millisecond)

	deliver := func(from, subject string) {
		mail.Deliver("alice@lowmail.test", "INBOX", []byte("From: "+from+" <"+strings.ToLower(from)+"@example.com>\r\nTo: alice@lowmail.test\r\nSubject: "+
			subject+"\r\nMessage-ID: <"+subject+"@example.com>\r\n\r\nOi!\r\n"))
	}
	next := func() (n struct {
		Title, Body, Folder, Account string
		UID                          uint32
	}) {
		t.Helper()
		select {
		case body := <-received:
			plain, err := keys.Decrypt(body)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(plain, &n, json.MatchCaseInsensitiveNames(true)); err != nil {
				t.Fatal(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("no push")
		}
		return n
	}
	deliver("Carol", "Proposta")
	if n := next(); n.Title != "Carol" || n.Body != "Proposta" || n.Folder != "INBOX" || n.Account != "alice@lowmail.test" || n.UID == 0 {
		t.Errorf("%+v", n)
	}
	// With previews off, only "New message" leaves the server.
	if r := alice.post("/api/rpc/settings.set", object{"settings": object{"pushPreview": false}}); r.status != 200 {
		t.Errorf("%d %s", r.status, r.body)
	}
	deliver("Dora", "Segredo")
	if n := next(); n.Title != "Nova mensagem" || n.Body != "" {
		t.Errorf("%+v", n)
	}
	// Signing out ends the session: nothing is watched or pushed any more.
	alice.post("/api/logout", nil).want(t, 200, "{}")
	deliver("Eva", "Depois")
	select {
	case <-received:
		t.Error("a push after the session ended")
	case <-time.After(2 * time.Second):
	}
}

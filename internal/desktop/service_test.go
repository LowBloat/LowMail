package desktop

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// The app on the real engine, with the test server.
func TestWithMailServer(t *testing.T) {
	config := testserver.DefaultConfig()
	config.IMAPPort, config.SMTPPort, config.SievePort, config.DAVPort = 0, 0, 0, 0
	server, err := testserver.Start(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Shutdown)

	a := newTestApp(t)
	engine := newApp("1.2.3", a.folders)
	a.App.signIn, a.App.testAccount = engine.signIn, engine.testAccount
	account := fmt.Sprintf(`{"email":%[1]q,"username":%[1]q,"name":"Alice","imap":{"host":"127.0.0.1","port":%[2]d,"security":"none"},`+
		`"smtp":{"host":"127.0.0.1","port":%[3]d,"security":"none"},"sieve":{"host":"127.0.0.1","port":%[4]d,"security":"none"}}`,
		alice, server.IMAPAddr().Port(), server.SMTPAddr().Port(), server.SieveAddr().Port())

	if _, err := a.App.signIn(t.Context(), service.Options{Store: a.store}); isStub(err) {
		t.Skip("internal/service does not sign in yet")
	}
	if _, err := a.call("account_test", `{"account":`+account+`,"password":"wrong"}`); err == nil || err.Kind != apperr.Auth {
		t.Errorf("a wrong password: %+v", err)
	}
	a.mustCall("account_test", `{"account":`+account+`,"password":"alice"}`)
	var saved model.AccountConfig
	if err := json.Unmarshal([]byte(a.mustCall("account_save", `{"account":`+account+`,"password":"alice"}`)), &saved); err != nil {
		t.Fatal(err)
	}
	ofAccount := `{"accountId":"` + saved.ID + `"`
	t.Cleanup(func() { a.dropClient(saved.ID) })

	if got := a.mustCall("rpc", ofAccount+`,"method":"folders.list","params":{}}`); !strings.Contains(got, `"INBOX"`) {
		t.Errorf("folders %s", got)
	}
	a.mustCall("watch", ofAccount+`}`)
	deliver := func() uint32 {
		return server.Deliver(alice, "INBOX", []byte("From: bob@lowmail.test\r\nSubject: =?utf-8?q?Ol=C3=A1?=\r\nMIME-Version: 1.0\r\n"+
			"Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nOi\r\n"+
			"--b\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=nota.txt\r\n\r\nconteudo\r\n--b--\r\n"))
	}
	uid := deliver()
	arrived := `mail-event {"accountId":"` + saved.ID + `","event":{"type":"newMail"`
	// What was there when the watch began is not new, and nothing tells when
	// that is: mail comes again until one is announced.
	again := time.NewTicker(time.Second)
	defer again.Stop()
	for timeout := time.After(20 * time.Second); ; {
		var event string
		select {
		case event = <-a.native.events:
		case <-again.C:
			deliver()
		case <-timeout:
			t.Fatal("the new message was not announced")
		}
		if strings.HasPrefix(event, arrived) {
			break
		}
	}
	message := fmt.Sprintf(`%s,"folder":"INBOX","uid":%d`, ofAccount, uid)
	if got := a.mustCall("message_save", message+`}`); got != "true" {
		t.Errorf("message saved: %s", got)
	}
	opened := fmt.Sprintf(`%s,"method":"messages.get","params":{"folder":"INBOX","uid":%d}}`, ofAccount, uid)
	var got struct {
		Attachments []struct {
			Part string `json:"part"`
		} `json:"attachments"`
	}
	if err := json.Unmarshal([]byte(a.mustCall("rpc", opened)), &got); err != nil || len(got.Attachments) != 1 {
		t.Fatalf("attachments %+v, %v", got, err)
	}
	a.mustCall("attachment_open", message+`,"part":"`+got.Attachments[0].Part+`"}`)
	calls := a.native.recorded()
	i := slices.IndexFunc(calls, func(call string) bool { return strings.HasPrefix(call, "open file ") })
	if i < 0 {
		t.Fatalf("calls %q", calls)
	}
	path, _ := strings.CutPrefix(calls[i], "open file ")
	if data, err := os.ReadFile(path); err != nil || strings.TrimSpace(string(data)) != "conteudo" {
		t.Errorf("opened %q: %q, %v", path, data, err)
	}
	a.mustCall("upload", ofAccount+`,"filename":"a.txt","contentType":"text/plain","data":"eA=="}`)
	a.Quit()
}

func isStub(err error) bool { return err != nil && err.Error() == "Not implemented." }

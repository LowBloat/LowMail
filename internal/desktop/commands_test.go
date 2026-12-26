package desktop

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/oauth"
)

// What the interface calls (src/lib) and what the app did before.
var allCommands = strings.Fields(`
	rpc accounts_list account_save account_delete account_test account_discover account_connect account_has_password
	oauth_providers oauth_sign_in oauth_cancel account_oauth watch upload upload_pick attachment_save attachment_open
	message_save text_save window_painted startup_urls outbox_close outbox_open open_external app_version legacy_storage
	update_policy update_check update_download update_install update_cancel desktop_settings set_close_to_tray
	set_autostart set_tray_language set_tray_unread set_app_menu notify notifications_allowed`)

func TestEveryCommandExists(t *testing.T) {
	a := newTestApp(t)
	for _, name := range allCommands {
		if a.service.commands[name] == nil {
			t.Errorf("%s is missing", name)
		}
	}
	for name := range a.service.commands {
		if !slices.Contains(allCommands, name) {
			t.Errorf("%s is not in the list", name)
		}
	}
	if _, err := a.call("format_disk", "{}"); err == nil || err.Kind != apperr.Invalid || !strings.Contains(err.Message, "format_disk") {
		t.Errorf("an unknown command: %+v", err)
	}
}

func TestArguments(t *testing.T) {
	a := newTestApp(t)
	for _, tt := range []struct{ command, args, detail string }{
		{"account_delete", "", `"id" is missing`},
		{"account_delete", "null", `"id" is missing`},
		{"account_delete", `{"id":null}`, `"id" is missing`},
		{"account_delete", `{"ID":"x"}`, `"id" is missing`},
		{"account_delete", `["x"]`, "an object is expected"},
		{"account_delete", `{"id":7}`, "string"},
		{"account_delete", `{"id":`, ""},
		{"set_close_to_tray", `{"on":"yes"}`, "bool"},
		{"attachment_save", `{"accountId":"a","folder":"INBOX","uid":-1,"part":"2"}`, "uint32"},
		{"attachment_open", `{"accountId":"a","folder":"INBOX","uid":1}`, `"part" is missing`},
		{"upload", `{"accountId":"a","filename":"x","data":"%%"}`, "base64"},
		{"account_save", `{"password":"x"}`, `"account" is missing`},
		{"account_save", `{"account":{"email":"a@b.example","imap":{"security":"none at all"}}}`, "none at all"},
		{"oauth_sign_in", `{"request":{}}`, `"provider" is missing`},
		{"open_external", `{}`, `"url" is missing`},
	} {
		_, err := a.call(tt.command, tt.args)
		if err == nil || err.Kind != apperr.Invalid || !strings.Contains(err.Detail, tt.detail) {
			t.Errorf("%s %s: %+v", tt.command, tt.args, err)
		}
	}
}

func TestResultsAndErrors(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	rpc := func(method string) string {
		return `{"accountId":"` + id + `","method":"` + method + `","params":{"a":[1]}}`
	}
	result := a.mustCall("rpc", rpc("list"))
	for _, want := range []string{`"method":"list"`, `"params":{"a":[1]}`, `"none":[]`} {
		if !strings.Contains(result, want) {
			t.Errorf("result %s has no %s", result, want)
		}
	}
	if got := a.mustCall("rpc", `{"accountId":"`+id+`","method":"x"}`); !strings.Contains(got, `"params":{}`) {
		t.Errorf("without parameters: %s", got)
	}
	want := apperr.Error{Kind: apperr.Auth, Message: "Revoked.", Detail: "why", Code: oauth.CodeRevoked}
	if _, err := a.call("rpc", rpc("refuse")); err == nil || *err != want {
		t.Errorf("the engine's error: %+v", err)
	}
	if _, err := a.call("rpc", rpc("fail")); err == nil || err.Kind != apperr.Internal || err.Detail != "plain" {
		t.Errorf("another error: %+v", err)
	}
	if _, err := a.call("rpc", rpc("panic")); err == nil || err.Kind != apperr.Internal || !strings.Contains(err.Detail, "broken message") {
		t.Errorf("a panic: %+v", err)
	}

	// The same JSON is the text of the error and its cause.
	_, err := a.service.Invoke(t.Context(), "rpc", []byte(rpc("refuse")))
	if got := string(MarshalError(err)); got != err.Error() || got != `{"kind":"auth","message":"Revoked.","detail":"why","code":"oauthRevoked"}` {
		t.Errorf("marshalled %s", got)
	}
	if got := MarshalError(errors.New("Wails' own")); got != nil {
		t.Errorf("marshalled %s", got)
	}
}

func TestSimpleCommands(t *testing.T) {
	a := newTestApp(t)
	for command, want := range map[string]string{
		"app_version":           `"1.2.3"`,
		"legacy_storage":        `{}`,
		"notifications_allowed": `true`,
		"update_check":          `null`,
		"update_policy":         `{"channel":"portable","canInstall":false,"target":null}`,
	} {
		if got := a.mustCall(command, ""); got != want {
			t.Errorf("%s: %s", command, got)
		}
	}
	a.mustCall("notify", `{"title":"New","body":"Oi","tag":"lowmail-new"}`)
	a.mustCall("open_external", `{"url":"https://example.com/"}`)
	a.mustCall("set_app_menu", `{"about":{"id":"about","label":"About LowMail"},"menus":[{"label":"File","entries":[{"separator":true},{"id":"file/New","label":"New","accelerator":"CmdOrCtrl+N"}]}]}`)
	want := []string{"notify New/Oi/lowmail-new", "open https://example.com/", "menu bar About LowMail"}
	if got := a.native.recorded(); !slices.Equal(got, want) {
		t.Errorf("calls %q", got)
	}
	a.openURL = func(string) error { return apperr.NewInvalid("LowMail opens only links.").WithCode("linkRefused") }
	if _, err := a.call("open_external", `{"url":"file:///etc/passwd"}`); err == nil || err.Code != "linkRefused" {
		t.Errorf("a refused link: %+v", err)
	}
}

func TestOnAndroid(t *testing.T) {
	a := newTestApp(t)
	a.mobile = true
	a.service = NewService(a.App)
	for _, command := range []string{"set_autostart", "set_tray_unread", "desktop_settings", "update_install"} {
		if _, err := a.call(command, "{}"); err == nil || err.Kind != apperr.Unsupported {
			t.Errorf("%s: %+v", command, err)
		}
	}
	if got := a.mustCall("update_check", ""); got != "null" {
		t.Errorf("update_check: %s", got)
	}
	if a.startsInTray([]string{"--autostart"}) {
		t.Error("starts in a tray that is not there")
	}
}

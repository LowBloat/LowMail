package ai

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/store"
)

// memoryKeys are kept apart, like the desktop's credential store.
type memoryKeys map[string]string

func (k memoryKeys) Get(owner string) (string, bool) { key, ok := k[owner]; return key, ok }
func (k memoryKeys) Set(owner, key string) error     { k[owner] = key; return nil }
func (k memoryKeys) Forget(owner string) error       { delete(k, owner); return nil }

const owner = "ana@example.com"

func memory(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Memory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func on(provider Choice, base, model, key string) SaveRequest {
	return SaveRequest{Settings: Settings{Enabled: true, Provider: provider, BaseURL: base, Model: model}, APIKey: key}
}

func save(t *testing.T, s *store.Store, p Policy, r SaveRequest) View {
	t.Helper()
	v, err := Save(s, owner, p, r)
	if err != nil {
		t.Fatalf("%v: %v", r, err)
	}
	return v
}

func refused(t *testing.T, s *store.Store, p Policy, r SaveRequest, message string) {
	t.Helper()
	if _, err := Save(s, owner, p, r); err == nil || err.Error() != message {
		t.Fatalf("%v: %v, want %q", r, err, message)
	}
}

func endpoint(t *testing.T, s *store.Store, p Policy) *Endpoint {
	t.Helper()
	e, err := EndpointFor(s, owner, p)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestTheKeyNeverLeavesTheEngine(t *testing.T) {
	s, web := memory(t), Policy{}
	refused(t, s, web, on(ChooseAnthropic, "", "", ""), "Enter the API key of your Anthropic account.")
	v := save(t, s, web, on(ChooseAnthropic, "", "", " sk-ant-secret-0001 "))
	const want = `{"available":true,"enabled":true,"provider":"anthropic","model":"","baseUrl":"","keySaved":true,"server":null,"allowPrivate":false,"defaultModel":"claude-opus-5-5"}`
	if b, _ := json.Marshal(v); string(b) != want {
		t.Errorf("%s, want %s", b, want)
	}
	if kept, _, _ := s.Value[map[string]any](owner, "ai"); len(kept) != 4 || strings.Contains(fmt.Sprint(kept), "secret") {
		t.Errorf("kept %v", kept)
	}
	if e := endpoint(t, s, web); e.APIKey != "sk-ant-secret-0001" || e.Model != DefaultModel || e.BaseURL.String() != AnthropicURL+"/" {
		t.Errorf("%v", e)
	}
	// Saving again without a key keeps it; changing the model keeps it.
	if v = save(t, s, web, on(ChooseAnthropic, "", " claude-sonnet-5-5", "")); !v.KeySaved || endpoint(t, s, web).Model != "claude-sonnet-5-5" {
		t.Errorf("%+v", v)
	}
	// Removing it while on is refused for Anthropic; off it works.
	refused(t, s, web, SaveRequest{Settings: Settings{Enabled: true}, RemoveKey: true}, "Enter the API key of your Anthropic account.")
	if v = save(t, s, web, SaveRequest{RemoveKey: true}); v.KeySaved {
		t.Errorf("%+v", v)
	}
	if _, err := EndpointFor(s, owner, web); err == nil || err.Error() != "Turn the AI assistant on in Settings first." {
		t.Errorf("%v", err)
	}
	const noKey = "That does not look like an API key."
	refused(t, s, web, SaveRequest{APIKey: "has space"}, noKey)
	refused(t, s, web, SaveRequest{APIKey: "a\x00b"}, noKey)
	refused(t, s, web, SaveRequest{APIKey: strings.Repeat("k", 1001)}, noKey)
	refused(t, s, web, on(ChooseAnthropic, "", "a\nb", "k"), "Enter a valid model name.")
	refused(t, s, web, on(ChooseAnthropic, "", strings.Repeat("m", 201), "k"), "Enter a valid model name.")
}

func TestAKeyGoesOnlyWhereItWasSavedFor(t *testing.T) {
	s, web := memory(t), Policy{}
	save(t, s, web, on(ChooseAnthropic, "", "", "sk-ant-mine"))
	// Pointing the assistant somewhere else does not take the key along.
	v := save(t, s, web, on(ChooseOpenAI, "https://llm.example.net/v1", "m", ""))
	if v.KeySaved || endpoint(t, s, web).APIKey != "" {
		t.Errorf("%+v", v)
	}
	const noKey = "Enter the API key of your Anthropic account."
	refused(t, s, web, on(ChooseAnthropic, "", "", ""), noKey)
	// Nor does a gateway address for the same provider.
	save(t, s, web, on(ChooseAnthropic, "", "", "sk-ant-mine"))
	refused(t, s, web, on(ChooseAnthropic, "https://gw.example.net", "", ""), noKey)
	if e := endpoint(t, s, web); e.APIKey != "sk-ant-mine" {
		t.Errorf("%v", e)
	}
	// The server's provider leaves the key as it is, for coming back.
	policy := Policy{Shared: &SharedProvider{APIKey: "admin"}}
	if v = save(t, s, policy, on(ChooseServer, "", "", "")); v.KeySaved || endpoint(t, s, policy).APIKey != "admin" {
		t.Errorf("%+v", v)
	}
	if v = save(t, s, policy, on(ChooseAnthropic, "", "", "")); !v.KeySaved || endpoint(t, s, policy).APIKey != "sk-ant-mine" {
		t.Errorf("%+v", v)
	}
}

func TestAddressesFollowTheShell(t *testing.T) {
	keys := memoryKeys{}
	s, web, desktop := memory(t), Policy{}, Policy{AllowPrivate: true, Keys: keys}
	local := on(ChooseOpenAI, "http://localhost:11434/v1/", "llama3.1", "")
	refused(t, s, web, local, "The AI provider's address must start with https://.")
	refused(t, s, web, on(ChooseOpenAI, "https://10.1.2.3/v1", "m", ""), "This server only lets the AI assistant reach public addresses.")
	if v := save(t, s, desktop, local); v.BaseURL != "http://localhost:11434/v1" || !v.AllowPrivate || v.KeySaved {
		t.Errorf("%+v", v)
	}
	if e := endpoint(t, s, desktop); e.Kind != OpenAI || e.APIKey != "" || !e.AllowPrivate {
		t.Errorf("%v", e)
	}
	refused(t, s, desktop, on(ChooseOpenAI, "", "m", ""), "Enter the address of the OpenAI-compatible endpoint.")
	refused(t, s, desktop, on(ChooseOpenAI, "https://x.example/v1", "", ""), "Enter the model's name.")
	// The desktop keeps keys in its own store, not in the database.
	save(t, s, desktop, on(ChooseOpenAI, "https://x.example/v1", "m", "desk-key-1"))
	if endpoint(t, s, desktop).APIKey != "desk-key-1" || !maps.Equal(keys, memoryKeys{owner: "desk-key-1"}) {
		t.Errorf("%v", keys)
	}
	if _, ok, _ := s.Value[string](owner, "aiKey"); ok {
		t.Error("the key is in the database")
	}
	// Another address: the key is forgotten there too.
	if save(t, s, desktop, on(ChooseOpenAI, "https://y.example/v1", "m", "")); len(keys) > 0 {
		t.Errorf("%v", keys)
	}
}

func TestTheServersProvider(t *testing.T) {
	s := memory(t)
	refused(t, s, Policy{}, on(ChooseServer, "", "", ""), "This server offers no AI provider.")
	policy := Policy{Shared: &SharedProvider{Kind: OpenAI, BaseURL: "http://10.0.0.5:8000/v1", Model: "qwen", APIKey: "admin-key-77"}}
	v := save(t, s, policy, on(ChooseServer, "", "", ""))
	const want = `{"available":true,"enabled":true,"provider":"server","model":"","baseUrl":"","keySaved":false,"server":{"provider":"openai","model":"qwen"},"allowPrivate":false,"defaultModel":"claude-opus-5-5"}`
	if b, _ := json.Marshal(v); string(b) != want {
		t.Errorf("%s, want %s", b, want)
	}
	if e := endpoint(t, s, policy); e.APIKey != "admin-key-77" || e.Model != "qwen" || !e.AllowPrivate {
		t.Errorf("%v", e)
	}
	if _, err := EndpointFor(s, owner, Policy{}); err == nil || err.Error() != "This server no longer offers an AI provider." {
		t.Errorf("%v", err)
	}
	off := Policy{Off: true}
	if Get(s, owner, off).Available {
		t.Error("available when off")
	}
	refused(t, s, off, SaveRequest{}, "The AI assistant is off on this server.")
	if _, err := EndpointFor(s, owner, off); !apperr.Is(err, apperr.Unsupported) {
		t.Errorf("%v", err)
	}
}

func TestSettingsOf030(t *testing.T) {
	s := memory(t)
	for key, value := range map[string]any{
		"ai":       map[string]any{"enabled": true, "provider": "openai", "model": "m", "baseUrl": "https://x.example/v1"},
		"aiKeyFor": "openai https://x.example/v1", "aiKey": "old-key",
	} {
		if err := s.SetValue(owner, key, value); err != nil {
			t.Fatal(err)
		}
	}
	if e := endpoint(t, s, Policy{}); e.Kind != OpenAI || e.APIKey != "old-key" || e.Model != "m" || e.BaseURL.String() != "https://x.example/v1" {
		t.Errorf("%v", e)
	}
}

func TestSaveRequestJSON(t *testing.T) {
	var r SaveRequest
	if err := json.Unmarshal([]byte(`{"settings":{"enabled":true,"provider":"openai"},"apiKey":null}`), &r); err != nil || r != on(ChooseOpenAI, "", "", "") {
		t.Errorf("%v, %v", r, err)
	}
	if err := json.Unmarshal([]byte(`{"settings":{},"apiKey":"k","removeKey":true}`), &r); err != nil || r != (SaveRequest{APIKey: "k", RemoveKey: true}) {
		t.Errorf("%v, %v", r, err)
	}
	for _, bad := range []string{`{}`, `{"settings":{"provider":"other"}}`, `{"settings":{"enabled":1}}`} {
		if err := json.Unmarshal([]byte(bad), &r); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}

func TestKeysStayHidden(t *testing.T) {
	const key = "sk-ant-very-secret"
	base, _ := CheckURL(AnthropicURL, false)
	shared := &SharedProvider{APIKey: key}
	for _, v := range []any{
		Endpoint{BaseURL: base, APIKey: key}, &Endpoint{BaseURL: base, APIKey: key}, *shared, shared,
		Policy{Shared: shared}, &Policy{Shared: shared}, SaveRequest{APIKey: key}, struct{ E *Endpoint }{&Endpoint{APIKey: key}},
	} {
		b, _ := json.Marshal(v)
		for _, text := range []string{fmt.Sprintf("%v", v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", v), fmt.Sprintf("%s", v), string(b)} {
			if strings.Contains(text, "very-secret") {
				t.Errorf("%T shows the key: %s", v, text)
			}
		}
	}
	err := statusError(401, "", []byte(`{"error":{"message":"Incorrect API key provided: `+key+`"}}`), key)
	if e := apperr.From(err); e.Detail != "HTTP 401: Incorrect API key provided: [key]" {
		t.Errorf("%q", e.Detail)
	}
	if got := scrub(strings.Repeat("x", 390)+key, key); strings.Contains(got, "sk-ant") {
		t.Errorf("%s", got)
	}
}

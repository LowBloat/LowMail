package ai

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// seen is a request as the provider got it.
type seen struct {
	path   string
	header http.Header
	body   string
}

// stub answers every request with a status and the pieces of a body one
// after another; with hold, the answer does not end until the client goes.
func stub(t *testing.T, status int, header map[string]string, pieces []string, hold bool) (string, <-chan seen) {
	t.Helper()
	requests := make(chan seen, 10)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- seen{r.URL.RequestURI(), r.Header, string(body)}
		for name, value := range header {
			w.Header().Set(name, value)
		}
		w.WriteHeader(status)
		w.(http.Flusher).Flush()
		for _, p := range pieces {
			io.WriteString(w, p)
			w.(http.Flusher).Flush()
		}
		if hold {
			<-r.Context().Done()
		}
	}))
	t.Cleanup(s.Close)
	return s.URL, requests
}

var eventStream = map[string]string{"Content-Type": "text/event-stream; charset=utf-8"}

func sse(events ...string) (out []string) {
	for _, e := range events {
		out = append(out, "data: "+e+"\n\n")
	}
	return out
}

func textEvent(text string) string {
	b, _ := json.Marshal(text)
	return `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + string(b) + `}}`
}

func to(t *testing.T, kind ProviderKind, base, key, model string) *Endpoint {
	t.Helper()
	u, err := CheckURL(base, true)
	if err != nil {
		t.Fatal(err)
	}
	return &Endpoint{Kind: kind, BaseURL: u, Model: model, APIKey: key, AllowPrivate: true}
}

func collect(t *testing.T, e *Endpoint) (Outcome, string, error) {
	t.Helper()
	var text strings.Builder
	out, err := Complete(t.Context(), e, Request{System: "sys", User: "hello <b>"}, func(piece string) bool {
		text.WriteString(piece)
		return true
	})
	return out, text.String(), err
}

func wantError(t *testing.T, err error, kind apperr.Kind, message, detail string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want %q", message)
	}
	if e := apperr.From(err); e.Kind != kind || e.Message != message || !strings.Contains(e.Detail, detail) {
		t.Fatalf("got %s %q %q, want %s %q %q", e.Kind, e.Message, e.Detail, kind, message, detail)
	}
}

func TestAnthropic(t *testing.T) {
	pieces := append([]string{"event: message_start\n"}, sse(
		`{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5"}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		textEvent("- Ana asks "), textEvent("for the report."),
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}`,
		`{"type":"message_stop"}`)...)
	base, requests := stub(t, 200, eventStream, pieces, true) // the end of the message ends it
	out, text, err := collect(t, to(t, Anthropic, base, "sk-ant-test-123", "claude-opus-5-5"))
	if err != nil || out.Cut || text != "- Ana asks for the report." {
		t.Errorf("%q, %+v, %v", text, out, err)
	}
	s := <-requests
	const body = `{"fallbacks":"default","max_tokens":16000,"messages":[{"content":"hello <b>","role":"user"}],"model":"claude-opus-5-5",` +
		`"output_config":{"effort":"low"},"stream":true,"system":[{"cache_control":{"type":"ephemeral"},"text":"sys","type":"text"}]}`
	if s.path != "/v1/messages" || s.body != body {
		t.Errorf("%s %s\nwant %s", s.path, s.body, body)
	}
	for name, want := range map[string]string{
		"X-Api-Key": "sk-ant-test-123", "Anthropic-Version": "2026-10-21", "Anthropic-Beta": "server-side-fallback-2026-07-01",
		"Content-Type": "application/json", "Accept": "text/event-stream", "Authorization": "", "Cookie": "", "Referer": "", "Accept-Encoding": "",
	} {
		if got := s.header.Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if agent := s.header.Get("User-Agent"); !strings.HasPrefix(agent, "LowMail/") {
		t.Errorf("User-Agent %q", agent)
	}
	b, _ := json.Marshal(requestBody(Anthropic, "claude-haiku-4-5", Request{}))
	if strings.Contains(string(b), "effort") || strings.Contains(string(b), "fallbacks") {
		t.Errorf("%s", b)
	}
}

func TestOpenAI(t *testing.T) {
	pieces := sse(
		`{"id":"c1","error":null,"choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"content":"Olá, "},"finish_reason":null}]}`,
		`not JSON`, `[]`, `{"choices":[]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"content":"Ana."},"finish_reason":"length"}]}`,
		`[DONE]`)
	base, requests := stub(t, 200, eventStream, pieces, false)
	out, text, err := collect(t, to(t, OpenAI, base+"/v1/?api-version=2", "local-key", "llama3.1"))
	if err != nil || !out.Cut || text != "Olá, Ana." {
		t.Errorf("%q, %+v, %v", text, out, err)
	}
	s := <-requests
	const body = `{"messages":[{"content":"sys","role":"system"},{"content":"hello <b>","role":"user"}],"model":"llama3.1","stream":true}`
	if s.path != "/v1/chat/completions?api-version=2" || s.body != body || s.header.Get("Authorization") != "Bearer local-key" || s.header.Get("X-Api-Key") != "" {
		t.Errorf("%+v", s)
	}
	// Local servers take no key.
	base, requests = stub(t, 200, eventStream, sse("[DONE]"), false)
	if _, _, err = collect(t, to(t, OpenAI, base+"/v1", "", "llama3.1")); err != nil {
		t.Error(err)
	}
	if s = <-requests; s.header.Get("Authorization") != "" {
		t.Errorf("%+v", s)
	}
}

func TestEventsSplitAnywhere(t *testing.T) {
	stream := ": ping\r\n\r\nevent: x\nid: 1\ndata: " + textEvent("café") + "\r\n\r\ndata:{\"type\":\ndata: \"message_delta\",\ndata:\"delta\":{\"stop_reason\":\"max_tokens\"}}\n\n" +
		"data: " + textEvent(" two") + "\n\ndata\n\n\ndata: {\"type\":\"message_stop\"}\n\ndata: " + textEvent("after the end") + "\n\n"
	read := func(r io.Reader) (string, answer, error) {
		var text strings.Builder
		a := answer{room: maxOutput, sink: func(s string) bool { text.WriteString(s); return true }}
		err := a.readEvents(r)
		return text.String(), a, err
	}
	readers := []io.Reader{strings.NewReader(stream), iotest.OneByteReader(strings.NewReader(stream)), iotest.DataErrReader(strings.NewReader(stream))}
	for i := range stream {
		readers = append(readers, io.MultiReader(strings.NewReader(stream[:i]), strings.NewReader(stream[i:])))
	}
	for i, r := range readers {
		if text, a, err := read(r); err != nil || text != "café two" || !a.cut || !a.done {
			t.Fatalf("reader %d: %q, %+v, %v", i, text, a, err)
		}
	}
	// The last event may lack its blank line, or even the end of its line.
	for _, end := range []string{"", "\n", "\r\n"} {
		if text, a, err := read(strings.NewReader("data: " + textEvent("x") + "\n\ndata: {\"type\":\"message_stop\"}" + end)); err != nil || text != "x" || !a.done {
			t.Errorf("%q: %q, %v", end, text, err)
		}
	}
	_, _, err := read(strings.NewReader("data: " + strings.Repeat("x", maxLine)))
	wantError(t, err, apperr.Server, "The AI provider's answer could not be read.", "line too long")
}

func TestAnswersThatAreNotStreamed(t *testing.T) {
	asJSON := map[string]string{"Content-Type": "application/json"}
	for _, c := range []struct {
		kind ProviderKind
		body string
		want string
		cut  bool
	}{
		{OpenAI, `{"choices":[{"message":{"role":"assistant","content":"whole"},"finish_reason":"stop"}],"error":null}`, "whole", false},
		{OpenAI, `{"choices":[{"message":{"role":"assistant","content":"Oi"},"finish_reason":"length"}]}`, "Oi", true},
		{Anthropic, `{"content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"Hi"},{"type":"text","text":"!"}],"stop_reason":"end_turn"}`, "Hi!", false},
		{Anthropic, `{}`, "", false},
	} {
		base, _ := stub(t, 200, asJSON, []string{c.body}, false)
		if out, text, err := collect(t, to(t, c.kind, base, "", "m")); err != nil || text != c.want || out.Cut != c.cut {
			t.Errorf("%s: %q, %+v, %v", c.body, text, out, err)
		}
	}
	base, _ := stub(t, 200, asJSON, []string{`<html>`}, false)
	_, _, err := collect(t, to(t, OpenAI, base, "", "m"))
	wantError(t, err, apperr.Server, "The AI provider's answer could not be read.", "")
	base, _ = stub(t, 200, asJSON, []string{`{"error":{"type":"overloaded_error","message":"x"}}`}, false)
	_, _, err = collect(t, to(t, Anthropic, base, "", "m"))
	wantError(t, err, apperr.Network, "The AI provider is busy or unavailable. Try again later.", "overloaded_error: x")
}

func TestStatusErrors(t *testing.T) {
	const wrong = "sk-wrong-key-999"
	for _, c := range []struct {
		status  int
		body    string
		kind    apperr.Kind
		message string
		detail  string
	}{
		{429, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`, apperr.Server, "The AI provider's rate limit was reached. Try again in a moment.", "HTTP 429: slow down (retry after 7 s)"},
		{401, `{"error":{"message":"Incorrect API key provided: ` + wrong + `"}}`, apperr.Invalid, "The AI provider did not accept the API key.", "HTTP 401: Incorrect API key provided: [key] (retry after 7 s)"},
		{403, "", apperr.Invalid, "The AI provider did not accept the API key.", "HTTP 403 (retry"},
		{404, `{"error":"model not found"}`, apperr.Invalid, "The AI provider does not know this model or address.", "HTTP 404: model not found (retry"},
		{408, "", apperr.Network, "The AI provider did not answer in time.", "HTTP 408"},
		{422, "[]", apperr.Invalid, "The AI provider refused the request.", "HTTP 422"},
		{302, "", apperr.Network, "The AI provider is busy or unavailable. Try again later.", "HTTP 302"},
		{500, strings.Repeat("x", 100_000), apperr.Network, "The AI provider is busy or unavailable. Try again later.", "HTTP 500"},
	} {
		base, _ := stub(t, c.status, map[string]string{"Retry-After": "7", "Location": "/elsewhere"}, []string{c.body}, false)
		_, _, err := collect(t, to(t, OpenAI, base, wrong, "m"))
		wantError(t, err, c.kind, c.message, c.detail)
	}
	// The error can be sent to the interface whatever the provider answers.
	base, _ := stub(t, 503, map[string]string{"Retry-After": "\xff\xfe7"}, []string{"{\"error\":\"\xff\"}"}, false)
	_, _, err := collect(t, to(t, OpenAI, base, "", "m"))
	if b, bad := json.Marshal(apperr.From(err)); bad != nil || !strings.Contains(string(b), `"detail":"HTTP 503: `+"\uFFFD (retry after \uFFFD7 s)\"") {
		t.Errorf("%s, %v", b, bad)
	}
}

func TestErrorsInTheStream(t *testing.T) {
	for _, c := range []struct {
		kind    ProviderKind
		event   string
		want    apperr.Kind
		message string
		detail  string
	}{
		{Anthropic, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, apperr.Network, "The AI provider is busy or unavailable. Try again later.", "overloaded_error: Overloaded"},
		{Anthropic, `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`, apperr.Server, "The AI provider's rate limit was reached. Try again in a moment.", "rate_limit_error: slow"},
		{Anthropic, `{"type":"error","error":{"message":"bad key k-123456"}}`, apperr.Server, "The AI provider stopped with an error.", "error: bad key [key]"},
		{Anthropic, `{"type":"message_delta","delta":{"stop_reason":"refusal"}}`, apperr.Server, "The AI provider declined to answer this request.", ""},
		{OpenAI, `{"choices":[{"finish_reason":"content_filter"}]}`, apperr.Server, "The AI provider declined to answer this request.", ""},
		{OpenAI, `{"error":{"message":"model not found","type":"invalid_request_error"}}`, apperr.Server, "The AI provider stopped with an error.", "invalid_request_error: model not found"},
		{OpenAI, `{"error":"no"}`, apperr.Server, "The AI provider stopped with an error.", "error: no"},
	} {
		first := textEvent("par")
		if c.kind == OpenAI {
			first = `{"choices":[{"delta":{"content":"par"}}]}`
		}
		base, _ := stub(t, 200, eventStream, sse(first, c.event), true)
		_, text, err := collect(t, to(t, c.kind, base, "k-123456", "m"))
		wantError(t, err, c.want, c.message, c.detail)
		if text != "par" {
			t.Errorf("text %q", text)
		}
	}
	// The connection closes before the end.
	base, _ := stub(t, 200, eventStream, sse(textEvent("half")), false)
	_, text, err := collect(t, to(t, Anthropic, base, "k-123456", "m"))
	wantError(t, err, apperr.Network, "The AI provider's answer was cut off.", "")
	if text != "half" {
		t.Errorf("text %q", text)
	}
}

func TestStopsWhenTold(t *testing.T) {
	base, _ := stub(t, 200, eventStream, sse(textEvent("first"), textEvent("second")), true)
	e := to(t, Anthropic, base, "k", "m")
	pieces := 0
	if _, err := Complete(t.Context(), e, Request{}, func(string) bool { pieces++; return false }); err != nil || pieces != 1 {
		t.Errorf("%d pieces, %v", pieces, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := Complete(ctx, e, Request{}, func(string) bool { cancel(); return true })
	if !apperr.Is(err, apperr.Network) {
		t.Errorf("%v", err)
	}
}

func TestSilence(t *testing.T) {
	e := to(t, Anthropic, "http://localhost", "k", "m")
	for _, c := range []struct {
		pieces  []string
		message string
	}{{sse(textEvent("first")), "The AI provider stopped answering."}, {nil, "The AI provider stopped answering."}} {
		base, _ := stub(t, 200, eventStream, c.pieces, true)
		e.BaseURL, _ = CheckURL(base, true)
		_, err := complete(t.Context(), e, Request{}, func(string) bool { return true }, 100*time.Millisecond, time.Minute)
		wantError(t, err, apperr.Network, c.message, "")
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer s.Close()
	e.BaseURL, _ = CheckURL(s.URL, true)
	_, err := complete(t.Context(), e, Request{}, func(string) bool { return true }, 100*time.Millisecond, time.Minute)
	wantError(t, err, apperr.Network, "The AI provider did not answer in time.", "")
	// One that never ends, though it never pauses.
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for r.Context().Err() == nil {
			io.WriteString(w, ": ping\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(5 * time.Millisecond)
		}
	}))
	defer s.Close()
	e.BaseURL, _ = CheckURL(s.URL, true)
	_, err = complete(t.Context(), e, Request{}, func(string) bool { return true }, time.Minute, 100*time.Millisecond)
	wantError(t, err, apperr.Network, "The AI provider took too long.", "")
}

func TestLongAnswersAreCut(t *testing.T) {
	piece := strings.Repeat("é", 1000)
	base, _ := stub(t, 200, eventStream, sse(slices.Repeat([]string{textEvent("x" + piece)}, 40)...), true)
	out, text, err := collect(t, to(t, Anthropic, base, "k", "m"))
	if err != nil || !out.Cut || len(text) > maxOutput || len(text) < maxOutput-2 || !strings.HasPrefix(strings.Repeat("x"+piece, 40), text) {
		t.Errorf("%d bytes, %+v, %v", len(text), out, err)
	}
	r := &patientReader{ctx: t.Context(), r: strings.NewReader(strings.Repeat("x", 100)), left: 99, wait: func() {}}
	_, err = io.ReadAll(r)
	wantError(t, err, apperr.Server, "The AI provider's answer is too long.", "")
}

func TestPrivateAddressesAreRefusedOnTheWeb(t *testing.T) {
	var reached atomic.Bool
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	s.StartTLS()
	defer s.Close()
	e := to(t, Anthropic, s.URL, "k-123456", "claude-opus-5-5")
	e.AllowPrivate = false
	_, _, err := collect(t, e)
	wantError(t, err, apperr.Invalid, "This server only lets the AI assistant reach public addresses.", "")
	// A name with a loopback address is refused when connecting.
	e.BaseURL, _ = CheckURL("https://localhost:"+e.BaseURL.Port(), false)
	_, _, err = collect(t, e)
	wantError(t, err, apperr.Network, "Could not reach the AI provider.", "private, loopback and link-local addresses are not allowed")
	if reached.Load() {
		t.Error("the local server was reached")
	}
}

func TestAddresses(t *testing.T) {
	const bad = "Enter the provider's address, like https://api.example.com/v1."
	const private = "This server only lets the AI assistant reach public addresses."
	for _, c := range []struct {
		text    string
		private bool
		want    string // the address, or the error
	}{
		{"https://api.anthropic.com/", false, "https://api.anthropic.com/"},
		{" https://Example.com:443/v1//#frag ", false, "https://example.com/v1"},
		{"https://example.com/a%2Fb/", false, "https://example.com/a%2Fb"},
		{"http://localhost:11434/v1", true, "http://localhost:11434/v1"},
		{"http://example.com/v1", false, "The AI provider's address must start with https://."},
		{"https://127.0.0.1/v1", false, private},
		{"https://2130706433/v1", false, private},
		{"https://[::1]/v1", false, private},
		{"https://10.0.0.2/v1", false, private},
		{"https://user:pw@example.com/v1", true, "Put the API key in its own field, not in the address."},
		{"ftp://example.com", true, bad}, {"localhost:11434/v1", true, bad}, {"", true, bad}, {"https://", true, bad}, {"example.com", true, bad},
	} {
		u, err := CheckURL(c.text, c.private)
		got := ""
		if u != nil {
			got = u.String()
		}
		if err != nil && err.Error() != c.want || err == nil && got != c.want {
			t.Errorf("%q: %s, %v, want %s", c.text, got, err, c.want)
		}
	}
	for base, want := range map[string]string{
		"http://localhost:11434/v1": "http://localhost:11434/v1/chat/completions",
		"https://api.anthropic.com": "https://api.anthropic.com/chat/completions",
		"https://x.example/a%2Fb?k": "https://x.example/a%2Fb/chat/completions?k",
	} {
		u, _ := CheckURL(base, true)
		if got := join(u, "chat/completions").String(); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

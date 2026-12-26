package ai

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/netx"
)

const (
	AnthropicURL = "https://api.anthropic.com"
	// DefaultModel is Anthropic's when the settings name none.
	DefaultModel = "claude-opus-5-5"

	anthropicVersion = "2026-10-21"
	// fallbackBeta turns on server-side refusal fallbacks (fallbacks:
	// "default"), for the models that take them.
	fallbackBeta   = "server-side-fallback-2026-07-01"
	connectTimeout = 15 * time.Second
	// idleTimeout is the longest wait for the answer to start and for each
	// next piece of it.
	idleTimeout = 90 * time.Second
	// totalTimeout is for the whole of one request.
	totalTimeout = 300 * time.Second
	// maxTokens are the output tokens asked for (thinking included); answers
	// are short, the cap only keeps a runaway answer bounded.
	maxTokens = 16000
	// maxOutput is the longest answer kept, in bytes: the rest is dropped and
	// the answer marked cut.
	maxOutput = 64 << 10
	// maxRaw are the bytes read from one answer (events, JSON, thinking
	// blocks...).
	maxRaw = 16 << 20
)

// ProviderKind is the protocol a provider speaks.
type ProviderKind uint8

const (
	// Anthropic's Messages API.
	Anthropic ProviderKind = iota
	// OpenAI's chat completions API, which most local model servers speak
	// too (Ollama, llama.cpp, vLLM...).
	OpenAI
)

var providerNames = []string{"anthropic", "openai"}

func (k ProviderKind) String() string                { return enumName(providerNames, k) }
func (k ProviderKind) MarshalText() ([]byte, error)  { return []byte(k.String()), nil }
func (k *ProviderKind) UnmarshalText(b []byte) error { return setEnum(k, providerNames, b) }

// Endpoint is where requests go.
type Endpoint struct {
	Kind ProviderKind
	// BaseURL without the path of the request: https://api.anthropic.com,
	// http://localhost:11434/v1. From CheckURL.
	BaseURL *url.URL
	Model   string
	APIKey  string `json:"-"`
	// AllowPrivate: it may be a private or loopback address and plain http.
	AllowPrivate bool
}

// String hides the key.
func (e Endpoint) String() string {
	var base string
	if e.BaseURL != nil {
		base = e.BaseURL.String()
	}
	return fmt.Sprintf("Endpoint{%s %q %q APIKey:%s}", e.Kind, base, e.Model, hidden(e.APIKey))
}

func (e Endpoint) GoString() string { return e.String() }

// Request is one question: the instructions, and the user's turn (data and
// the task).
type Request struct {
	System string
	User   string
}

// CheckURL reads an address typed in the settings: https (or http where
// private addresses are allowed), no credentials, and no private IP address
// unless allowed. Host names are checked when connecting.
func CheckURL(text string, allowPrivate bool) (*url.URL, error) {
	bad := apperr.NewInvalid("Enter the provider's address, like https://api.example.com/v1.")
	u, err := netx.ParseURL(strings.TrimSpace(text))
	if err != nil {
		return nil, bad
	}
	switch {
	case u.Scheme == "http" && !allowPrivate:
		return nil, apperr.NewInvalid("The AI provider's address must start with https://.")
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, bad
	case u.User != nil:
		return nil, apperr.NewInvalid("Put the API key in its own field, not in the address.")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !allowPrivate && !netx.IsPublicIP(ip) {
		return nil, apperr.NewInvalid("This server only lets the AI assistant reach public addresses.")
	}
	u.Fragment, u.RawFragment = "", ""
	setPath(u, cmp.Or(strings.TrimRight(u.EscapedPath(), "/"), "/"))
	return u, nil
}

// join is base with path after its own (.../v1 and chat/completions).
func join(base *url.URL, path string) *url.URL {
	u := *base
	setPath(&u, strings.TrimRight(base.EscapedPath(), "/")+"/"+path)
	return &u
}

func setPath(u *url.URL, escaped string) {
	u.RawPath = escaped
	u.Path, _ = url.PathUnescape(escaped)
}

// takesEffort are the models that take output_config.effort (the others
// reject it).
func takesEffort(model string) bool {
	return slices.ContainsFunc([]string{
		"claude-opus-5", "claude-sonnet-5", "claude-haiku-5", "claude-fable-", "claude-mythos-",
		"claude-opus-4-6", "claude-opus-4-7", "claude-opus-4-8", "claude-sonnet-4-6",
	}, func(prefix string) bool { return strings.HasPrefix(model, prefix) })
}

// takesFallbacks are the models with server-side refusal fallbacks.
func takesFallbacks(model string) bool {
	switch model {
	case "claude-opus-5-5", "claude-opus-5", "claude-sonnet-5-5", "claude-fable-5-2", "claude-fable-5-1":
		return true
	}
	return false
}

type (
	anthropicBody struct {
		Fallbacks    string        `json:"fallbacks,omitempty"`
		MaxTokens    int           `json:"max_tokens"`
		Messages     []chatMessage `json:"messages"`
		Model        string        `json:"model"`
		OutputConfig *outputConfig `json:"output_config,omitzero"`
		Stream       bool          `json:"stream"`
		System       []systemBlock `json:"system"`
	}
	openAIBody struct {
		Messages []chatMessage `json:"messages"`
		Model    string        `json:"model"`
		Stream   bool          `json:"stream"`
	}
	chatMessage struct {
		Content string `json:"content"`
		Role    string `json:"role"`
	}
	outputConfig struct {
		Effort string `json:"effort"`
	}
	systemBlock struct {
		CacheControl cacheControl `json:"cache_control"`
		Text         string       `json:"text"`
		Type         string       `json:"type"`
	}
	cacheControl struct {
		Type string `json:"type"`
	}
)

func requestBody(kind ProviderKind, model string, r Request) any {
	if kind == OpenAI {
		return openAIBody{Messages: []chatMessage{{r.System, "system"}, {r.User, "user"}}, Model: model, Stream: true}
	}
	body := anthropicBody{
		MaxTokens: maxTokens,
		Messages:  []chatMessage{{r.User, "user"}},
		Model:     model,
		Stream:    true,
		// The instructions are the same for every request of a task: cached
		// once they are long enough to be (short ones are silently not).
		System: []systemBlock{{cacheControl{"ephemeral"}, r.System, "text"}},
	}
	if takesEffort(model) {
		// Summaries and rewrites are simple tasks: low effort answers sooner.
		body.OutputConfig = &outputConfig{"low"}
	}
	if takesFallbacks(model) {
		body.Fallbacks = "default"
	}
	return body
}

// Outcome is how an answer ended.
type Outcome struct {
	// Cut: the answer stopped at a length limit, the provider's or ours.
	Cut bool
}

// Complete sends a request and hands every piece of the answer to sink as it
// arrives, 64 KB at most; sink returns false to stop reading (cancelled, or
// enough), which is no error. It gives up after five minutes.
//
// Requests carry no cookies, go through no proxy, follow no redirects and,
// unless the endpoint allows it (the desktop, or an address the server's
// admin chose), never reach private, loopback or link-local addresses, so a
// user of the web server cannot point it at the server's own network.
func Complete(ctx context.Context, e *Endpoint, r Request, sink func(piece string) bool) (Outcome, error) {
	return complete(ctx, e, r, sink, idleTimeout, totalTimeout)
}

var (
	errTotal = apperr.New(apperr.Network, "The AI provider took too long.")
	// errIdle and errSilent: no answer began, or it stopped half-way.
	errIdle   = apperr.New(apperr.Network, "The AI provider did not answer in time.")
	errSilent = apperr.New(apperr.Network, "The AI provider stopped answering.")
)

func complete(ctx context.Context, e *Endpoint, r Request, sink func(string) bool, idle, total time.Duration) (Outcome, error) {
	ctx, stop := context.WithTimeoutCause(ctx, total, errTotal)
	defer stop()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := time.AfterFunc(idle, func() { cancel(errIdle) })
	defer watchdog.Stop()

	req, err := newRequest(ctx, e, r)
	if err != nil {
		return Outcome{}, err
	}
	client := netx.NewHTTPClient(netx.HTTPOptions{
		ConnectTimeout: connectTimeout, UserAgent: netx.UserAgent, AllowPrivate: e.AllowPrivate,
	})
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return Outcome{}, requestError(ctx, err, e.APIKey)
	}
	defer resp.Body.Close()
	body := &patientReader{ctx: ctx, r: resp.Body, key: e.APIKey, left: maxRaw, wait: func() { watchdog.Reset(idle) }}
	if resp.StatusCode/100 != 2 {
		text, _ := io.ReadAll(io.LimitReader(body, 16<<10))
		return Outcome{}, statusError(resp.StatusCode, resp.Header.Get("Retry-After"), text, e.APIKey)
	}
	a := answer{decoder: decoder{kind: e.Kind, key: e.APIKey}, sink: sink, room: maxOutput}
	if strings.HasPrefix(netx.LowerASCII(resp.Header.Get("Content-Type")), "text/event-stream") {
		err = a.readEvents(body)
	} else {
		err = a.readWhole(body)
	}
	return Outcome{Cut: a.cut}, err
}

func newRequest(ctx context.Context, e *Endpoint, r Request) (*http.Request, error) {
	path := "v1/messages"
	if e.Kind == OpenAI {
		path = "chat/completions"
	}
	u := join(e.BaseURL, path)
	if _, err := CheckURL(u.String(), e.AllowPrivate); err != nil {
		return nil, err
	}
	body, err := json.Marshal(requestBody(e.Kind, e.Model, r))
	if err != nil {
		return nil, apperr.NewInternal("Could not prepare the AI request.").WithDetail(err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, apperr.NewInternal("Could not prepare the AI request.").WithDetail(err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	switch {
	case e.Kind == Anthropic:
		req.Header.Set("X-Api-Key", e.APIKey)
		req.Header.Set("Anthropic-Version", anthropicVersion)
		if takesFallbacks(e.Model) {
			req.Header.Set("Anthropic-Beta", fallbackBeta)
		}
	case e.APIKey != "":
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	return req, nil
}

// patientReader reads an answer: each piece may take a while, all of them
// together maxRaw bytes. Its errors are ready for the interface.
type patientReader struct {
	ctx  context.Context
	r    io.Reader
	key  string
	left int
	wait func() // begins the wait for the next piece
}

func (p *patientReader) Read(b []byte) (int, error) {
	p.wait()
	n, err := p.r.Read(b)
	if p.left -= n; p.left < 0 {
		return 0, apperr.NewServer("The AI provider's answer is too long.")
	}
	if err != nil && err != io.EOF {
		if err = requestError(p.ctx, err, p.key); err == errIdle {
			err = errSilent
		}
	}
	return n, err
}

// scrub removes the key from text that came back from the provider (some
// echo part of a wrong key in their error message), and keeps its start.
// Headers can have any byte, but an error must be good JSON.
func scrub(text, key string) string {
	if len(key) >= 6 {
		text = strings.ReplaceAll(text, key, "[key]")
	}
	text, _ = clip(strings.ToValidUTF8(text, "\uFFFD"), 400)
	return text
}

// requestError is why a request got no answer, or not all of it.
func requestError(ctx context.Context, err error, key string) error {
	if cause, ok := errors.AsType[*apperr.Error](context.Cause(ctx)); ok {
		return cause
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return apperr.From(ctx.Err())
	}
	message := "Could not reach the AI provider."
	if netx.IsTimeout(err) {
		message = errIdle.Message
	}
	return apperr.New(apperr.Network, message).WithDetail(scrub(err.Error(), key))
}

func statusError(status int, retryAfter string, body []byte, key string) error {
	var e *apperr.Error
	switch {
	case status == 401 || status == 403:
		e = apperr.NewInvalid("The AI provider did not accept the API key.")
	case status == 404:
		e = apperr.NewInvalid("The AI provider does not know this model or address.")
	case status == 408 || status == 504:
		e = errIdle
	case status == 429:
		e = errRateLimit
	case status >= 400 && status < 500:
		e = apperr.NewInvalid("The AI provider refused the request.")
	default:
		e = errBusy
	}
	detail := fmt.Sprintf("HTTP %d", status)
	if v, ok := parse(body); ok {
		if message := errorMessage(v.get("error")); message != "" {
			detail += ": " + scrub(message, key)
		}
	}
	if retryAfter != "" {
		detail += " (retry after " + scrub(retryAfter, key) + " s)"
	}
	return e.WithDetail(detail)
}

var (
	errRateLimit = apperr.NewServer("The AI provider's rate limit was reached. Try again in a moment.")
	errBusy      = apperr.New(apperr.Network, "The AI provider is busy or unavailable. Try again later.")
	errRefused   = apperr.NewServer("The AI provider declined to answer this request.")
	errUnread    = apperr.NewServer("The AI provider's answer could not be read.")
)

// streamError is an error event inside the stream (overloaded_error,
// rate_limit_error...).
func streamError(kind, message, key string) error {
	e := apperr.NewServer("The AI provider stopped with an error.")
	switch kind {
	case "rate_limit_error":
		e = errRateLimit
	case "overloaded_error", "api_error", "server_error":
		e = errBusy
	case "":
		kind = "error"
	}
	return e.WithDetail(scrub(kind+": "+message, key))
}

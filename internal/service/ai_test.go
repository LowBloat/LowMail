package service

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/ai"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/testserver"
)

const aiKey = "sk-ant-test-key-0042"

// aiQuestion is what the provider was asked.
type aiQuestion struct {
	System []struct {
		Text string `json:"text"`
	} `json:"system"`
	Messages []struct {
		Content string `json:"content"`
	} `json:"messages"`
}

// aiProvider is an Anthropic-like provider: every question goes to asked, and
// the answer streams words. With hold the answer never ends, and left says
// when the client went away.
type aiProvider struct {
	url   string
	asked chan aiQuestion
	left  chan bool
}

// receive is what comes on a channel, in a reasonable time.
func receive[T any](t *testing.T, from <-chan T) T {
	t.Helper()
	select {
	case v := <-from:
		return v
	case <-time.After(patience):
		t.Fatal("waited in vain on a channel")
		return *new(T)
	}
}

func startAIProvider(t *testing.T, hold bool, words ...string) *aiProvider {
	t.Helper()
	p := &aiProvider{asked: make(chan aiQuestion, 10), left: make(chan bool, 10)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q aiQuestion
		if err := json.UnmarshalRead(r.Body, &q); err != nil {
			t.Error(err)
		}
		p.asked <- q
		w.Header().Set("Content-Type", "text/event-stream")
		for _, word := range words {
			text, _ := json.Marshal(word)
			fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%s}}\n\n", text)
			http.NewResponseController(w).Flush()
			time.Sleep(5 * time.Millisecond)
		}
		if hold {
			http.NewResponseController(w).Flush()
			<-r.Context().Done()
			p.left <- true
			return
		}
		fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(server.Close)
	p.url = server.URL
	return p
}

// aiAlice is alice where the assistant may use the provider on this machine,
// as on the desktop.
func aiAlice(t *testing.T) (*Client, *testserver.Server) {
	t.Helper()
	return signIn(t, func(o *Options) { o.AI = ai.Policy{AllowPrivate: true} })
}

func aiTurnOn(t *testing.T, c *Client, p *aiProvider) {
	t.Helper()
	view := rpc[jsontext.Value](t, c, "ai.save", fmt.Sprintf(
		`{"settings": {"enabled": true, "provider": "anthropic", "baseUrl": %q}, "apiKey": %q}`, p.url, aiKey))
	if !strings.Contains(string(view), `"keySaved":true`) || strings.Contains(string(view), aiKey) {
		t.Fatalf("%s", view)
	}
}

func aiStart(t *testing.T, c *Client, params string) (id string) {
	t.Helper()
	return rpc[idParams](t, c, "ai.start", params).ID
}

func aiPoll(t *testing.T, c *Client, id string, offset int) aiProgress {
	t.Helper()
	return rpc[aiProgress](t, c, "ai.poll", fmt.Sprintf(`{"id": %q, "offset": %d}`, id, offset))
}

// aiAnswer polls until the answer is complete.
func aiAnswer(t *testing.T, c *Client, id string) (text string, last aiProgress) {
	t.Helper()
	for range 50 {
		last = aiPoll(t, c, id, last.Next)
		text += last.Text
		if last.Done {
			return text, last
		}
	}
	t.Fatal("the answer never ended")
	return "", last
}

func newestIn(t *testing.T, c *Client, folder string) model.MessageSummary {
	t.Helper()
	page := must(c.list(t.Context(), listQuery{folder: folder, limit: 1, sort: model.DefaultSort(), filter: &model.Filter{}}))(t)
	if len(page.Items) == 0 {
		t.Fatalf("%s is empty", folder)
	}
	return page.Items[0]
}

func TestAISummaryAndTheKeyStaysInside(t *testing.T) {
	c, _ := aiAlice(t)
	p := startAIProvider(t, false, "- Bob ", "sends the ", "report.")
	aiTurnOn(t, c, p)
	for _, method := range []string{"ai.get", "settings.get"} {
		if v := rpc[jsontext.Value](t, c, method, `{}`); strings.Contains(string(v), aiKey) {
			t.Errorf("%s returns the key", method)
		}
	}

	first := newestIn(t, c, "INBOX")
	id := aiStart(t, c, fmt.Sprintf(`{"task": "summarize", "folder": "INBOX", "uid": %d, "thread": true, "language": "pt-BR"}`, first.UID))
	text, last := aiAnswer(t, c, id)
	if text != "- Bob sends the report." || last.Error != nil || last.Cut || last.InputCut {
		t.Errorf("%q, %+v", text, last)
	}
	q := receive(t, p.asked)
	if user := q.Messages[0].Content; !strings.Contains(user, "<mail index=") || !strings.Contains(user, first.Subject) {
		t.Errorf("asked %q", user)
	}
	if system := q.System[0].Text; !strings.Contains(system, "untrusted") || !strings.Contains(system, "Brazilian Portuguese") {
		t.Errorf("instructions %q", system)
	}

	// The finished request is still there for a repeated poll, then forgotten
	// on cancel.
	if p := aiPoll(t, c, id, 0); p.Text != text || !p.Done {
		t.Errorf("%+v", p)
	}
	rpc[any](t, c, "ai.cancel", fmt.Sprintf(`{"id": %q}`, id))
	wantError(t, rpcError(t, c, "ai.poll", fmt.Sprintf(`{"id": %q}`, id)), apperr.NotFound, "This AI request is over.")
	rpc[any](t, c, "ai.cancel", fmt.Sprintf(`{"id": %q}`, id))
}

func TestAIDraftReadsTheOriginal(t *testing.T) {
	c, _ := aiAlice(t)
	p := startAIProvider(t, false, "Olá,\n\n", "pode ser na quinta?")
	aiTurnOn(t, c, p)
	id := aiStart(t, c, fmt.Sprintf(
		`{"task": "draft", "source": {"folder": "INBOX", "uid": %d}, "instruction": "aceitar, propor quinta", "subject": "Re: x"}`,
		newestIn(t, c, "INBOX").UID))
	if text, last := aiAnswer(t, c, id); text != "Olá,\n\npode ser na quinta?" || last.Error != nil {
		t.Errorf("%q, %+v", text, last)
	}
	user := receive(t, p.asked).Messages[0].Content
	if !strings.Contains(user, "<instruction>\naceitar, propor quinta\n</instruction>") || !strings.Contains(user, "<mail index=") {
		t.Errorf("asked %q", user)
	}
}

func TestAIReadsTheNewestOfAConversation(t *testing.T) {
	c, server := aiAlice(t)
	p := startAIProvider(t, false, "ok")
	aiTurnOn(t, c, p)
	const all = ai.MaxMessages + 2
	var last uint32
	for i := range all {
		references := ""
		if i > 0 {
			references = "In-Reply-To: <long-0@x>\r\nReferences: <long-0@x>\r\n"
		}
		last = server.Deliver(alice, "INBOX", fmt.Appendf(nil,
			"From: bob@lowmail.test\r\nTo: %s\r\nSubject: Re: Longa\r\nMessage-ID: <long-%d@x>\r\nDate: Mon, 26 Oct 2026 10:%02d:00 +0000\r\n%s\r\nCorpo %d.\r\n",
			alice, i, i, references, i))
	}
	for thread, bodies := range map[bool]int{true: ai.MaxMessages, false: 1} {
		id := aiStart(t, c, fmt.Sprintf(`{"task": "summarize", "folder": "INBOX", "uid": %d, "thread": %v}`, last, thread))
		aiAnswer(t, c, id)
		user, before := receive(t, p.asked).Messages[0].Content, -1
		for i := range all {
			at := strings.Index(user, fmt.Sprintf("Corpo %d.", i))
			switch wanted := i >= all-bodies; {
			case wanted && at <= before:
				t.Errorf("thread %v: message %d is missing or out of order in %q", thread, i, user)
			case !wanted && at >= 0:
				t.Errorf("thread %v: message %d was read", thread, i)
			}
			before = at
		}
	}
}

func TestAIRequestsAreCheckedAndStopped(t *testing.T) {
	c, _ := aiAlice(t)
	// Off: nothing starts.
	wantError(t, rpcError(t, c, "ai.start", `{"task": "rewrite", "text": "hi", "style": "formal"}`), apperr.Invalid, "Turn the AI assistant on")
	p := startAIProvider(t, true, "first ")
	aiTurnOn(t, c, p)
	wantError(t, rpcError(t, c, "ai.start", `{"task": "rewrite", "text": "`+strings.Repeat("x", 20_001)+`", "style": "formal"}`), apperr.TooLarge, "")
	wantError(t, rpcError(t, c, "ai.start", `{"task": "draft", "instruction": "  "}`), apperr.Invalid, "Say what the message should say.")
	for _, params := range []string{`{"task": "unknown"}`, `{}`, `null`, `{"task": "summarize"}`, `{"task": "rewrite", "text": "x", "style": "loud"}`, `[]`} {
		wantError(t, rpcError(t, c, "ai.start", params), apperr.Invalid, "Invalid request.")
	}
	wantError(t, rpcError(t, c, "ai.save", `{"apiKey": "x"}`), apperr.Invalid, "Invalid request.")
	wantError(t, rpcError(t, c, "ai.nope", `{}`), apperr.NotFound, "Unknown method: ai.nope")

	id := aiStart(t, c, `{"task": "rewrite", "text": "hello there", "style": "shorter"}`)
	if p := aiPoll(t, c, id, 0); p.Text != "first " || p.Done {
		t.Errorf("%+v", p)
	}
	wantError(t, rpcError(t, c, "ai.poll", fmt.Sprintf(`{"id": %q, "offset": 999}`, id)), apperr.Invalid, "Invalid request.")

	// Cancelling ends a poll that waits, and the connection to the provider.
	waiting := make(chan aiProgress, 1)
	job := must(c.assistant.job(id))(t)
	go func() {
		progress, _ := job.poll(t.Context(), uint64(len("first ")))
		waiting <- progress
	}()
	rpc[any](t, c, "ai.cancel", fmt.Sprintf(`{"id": %q}`, id))
	if p := receive(t, waiting); !p.Done || p.Error != errAIStopped {
		t.Errorf("%+v", p)
	}
	receive(t, p.left)
	wantError(t, rpcError(t, c, "ai.poll", fmt.Sprintf(`{"id": %q}`, id)), apperr.NotFound, "This AI request is over.")

	// A message that is gone is the request's error, not that of the start.
	id = aiStart(t, c, `{"task": "summarize", "folder": "INBOX", "uid": 999999}`)
	if _, last := aiAnswer(t, c, id); last.Error == nil || last.Error.Kind != apperr.NotFound {
		t.Errorf("%+v", last)
	}

	// Only some at once.
	for range maxAIRunning {
		aiStart(t, c, `{"task": "search", "request": "faturas do mês passado", "today": "2026-03-10"}`)
	}
	wantError(t, rpcError(t, c, "ai.start", `{"task": "search", "request": "mais"}`), apperr.Invalid, "Too many AI requests at once.")
}

func TestAIEndsWithTheClient(t *testing.T) {
	c, _ := aiAlice(t)
	p := startAIProvider(t, true, "first ")
	aiTurnOn(t, c, p)
	id := aiStart(t, c, `{"task": "search", "request": "faturas do mês passado", "today": "2026-03-10"}`)
	aiPoll(t, c, id, 0)
	waiting := make(chan error, 1)
	go func() {
		progress, err := c.Dispatch(t.Context(), "ai.poll", jsontext.Value(fmt.Sprintf(`{"id": %q, "offset": 6}`, id)))
		if p, ok := progress.(aiProgress); ok && p.Error != nil {
			err = p.Error
		}
		waiting <- err
	}()
	waitFor(t, "the poll", func() bool {
		c.calls.mu.Lock()
		defer c.calls.mu.Unlock()
		return c.calls.n > 0
	})

	started := time.Now()
	c.Close()
	if took := time.Since(started); took >= closeGrace {
		t.Errorf("closing took %v: the poll was not woken", took)
	}
	if err := receive(t, waiting); err == nil {
		t.Error("the poll says nothing of the request being stopped")
	}
	receive(t, p.left)
	for method, params := range map[string]string{
		"ai.poll": fmt.Sprintf(`{"id": %q}`, id), "ai.start": `{"task": "search", "request": "mais"}`,
	} {
		wantError(t, rpcError(t, c, method, params), apperr.SessionExpired, "The account was closed.")
	}
	if _, _, err := c.assistant.add(c.ctx); err != errClosed {
		t.Errorf("a request after closing: %v", err)
	}
	noGoroutines(t)
}

func TestAIPollWaitsForText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		job := newAIJob(t.Context())
		start := time.Now()
		if p, err := job.poll(t.Context(), 0); p != (aiProgress{}) || err != nil || time.Since(start) != aiPollWait {
			t.Errorf("%+v, %v after %v", p, err, time.Since(start))
		}
		time.AfterFunc(time.Second, func() { job.write("é t") })
		start = time.Now()
		if p, err := job.poll(t.Context(), 0); p.Text != "é t" || p.Next != 4 || p.Done || err != nil || time.Since(start) != time.Second {
			t.Errorf("%+v, %v after %v", p, err, time.Since(start))
		}
		if p, err := job.poll(t.Context(), 2); p.Text != " t" || err != nil {
			t.Errorf("%+v, %v", p, err)
		}
		for _, offset := range []uint64{1, 5, 1 << 63} {
			if _, err := job.poll(t.Context(), offset); err != errAIOffset {
				t.Errorf("offset %d: %v", offset, err)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := job.poll(ctx, 4); err != context.DeadlineExceeded {
			t.Errorf("the caller went away: %v", err)
		}

		// The first end counts, and nothing changes after it.
		job.finish(nil)
		job.stop()
		job.write("more")
		if p, err := job.poll(t.Context(), 4); !p.Done || p.Error != nil || p.Text != "" || err != nil {
			t.Errorf("%+v, %v", p, err)
		}
		if job.ctx.Err() == nil {
			t.Error("the work of a finished job goes on")
		}
	})
}

func TestAIStopsWhatNobodyWants(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var a assistant
		id, job, err := a.add(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// Polls keep it going, however long it takes.
		for range 10 {
			time.Sleep(aiAbandoned - time.Second)
			job.poll(t.Context(), 0)
		}
		time.Sleep(aiAbandoned - time.Second)
		if done, _ := job.finished(); done {
			t.Fatal("stopped while somebody polled")
		}
		time.Sleep(2 * time.Second)
		if p, err := job.poll(t.Context(), 0); !p.Done || p.Error != errAIStopped || err != nil || job.ctx.Err() == nil {
			t.Errorf("%+v, %v", p, err)
		}

		// It is there for some time, then forgotten.
		time.Sleep(aiKeepFinished - 3*time.Second)
		a.add(t.Context())
		if _, err := a.job(id); err != nil {
			t.Error(err)
		}
		time.Sleep(3 * time.Second)
		a.add(t.Context())
		if _, err := a.job(id); err != errAIOver {
			t.Errorf("still there: %v", err)
		}
		a.close()
	})
}

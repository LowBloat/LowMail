package service

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/LowBloat/LowMail/internal/ai"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

// The AI assistant's requests (package ai has the settings, the texts and the
// providers). Answers stream through a long poll that works the same in both
// shells: ai.start returns an id at once, ai.poll waits for text past an
// offset and returns it with the next offset, until it is done. ai.cancel
// stops a request, and one that nobody polls for stops by itself (the tab
// closed). Nothing the model writes is acted on here: the interface shows it
// as text for the user to review, insert or run.

const (
	// aiPollWait is how long one ai.poll waits for more text.
	aiPollWait = 20 * time.Second
	// aiAbandoned: a request that nobody polled for this long is stopped.
	aiAbandoned = time.Minute
	// aiKeepFinished is how long a finished request can still be polled for.
	aiKeepFinished = 2 * time.Minute
	// maxAIRunning is how many requests of an account run at once.
	maxAIRunning = 4
)

var (
	errAIStopped = apperr.NewInvalid("The AI request was stopped.")
	errAIOver    = apperr.NewNotFound("This AI request is over.")
	// errAIOffset: offsets only ever come from an earlier poll, so anything
	// else is wrong.
	errAIOffset = apperr.NewInvalid("Invalid request.")
)

// assistant is the AI assistant's requests under way. The interface starts
// one (ai.start), then asks for what it wrote so far (ai.poll).
type assistant struct {
	policy ai.Policy

	mu     sync.Mutex
	jobs   map[string]*aiJob
	closed bool // no new jobs
}

// close stops every request and refuses new ones.
func (a *assistant) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	for _, job := range a.jobs {
		job.stop()
	}
	clear(a.jobs)
}

// add keeps a new request, whose work ends with ctx, and forgets those that
// finished some time ago. It fails when too many are running.
func (a *assistant) add(ctx context.Context) (id string, job *aiJob, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return "", nil, errClosed
	}
	running := 0
	for id, job := range a.jobs {
		switch finished, at := job.finished(); {
		case !finished:
			running++
		case time.Since(at) >= aiKeepFinished:
			delete(a.jobs, id)
		}
	}
	if running >= maxAIRunning {
		return "", nil, apperr.NewInvalid("Too many AI requests at once. Wait for one to finish.")
	}
	if a.jobs == nil {
		a.jobs = map[string]*aiJob{}
	}
	id, job = uuid.NewString(), newAIJob(ctx)
	a.jobs[id] = job
	return id, job, nil
}

func (a *assistant) job(id string) (*aiJob, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if job := a.jobs[id]; job != nil {
		return job, nil
	}
	return nil, errAIOver
}

// cancel stops a request and forgets it; one already gone is fine.
func (a *assistant) cancel(id string) {
	a.mu.Lock()
	job := a.jobs[id]
	delete(a.jobs, id)
	a.mu.Unlock()
	if job != nil {
		job.stop()
	}
}

// aiJob is one request. It runs in a goroutine of the client (runAI), in ctx.
type aiJob struct {
	ctx    context.Context
	cancel context.CancelFunc
	// abandoned stops the job when nobody polls.
	abandoned *time.Timer

	mu   sync.Mutex
	text []byte
	// cut: the answer stopped at a length limit; inputCut: part of the mail
	// was left out (too long).
	cut, inputCut bool
	done          bool
	err           *apperr.Error
	doneAt        time.Time
	// changed closes at the next change of the above.
	changed chan struct{}
}

func newAIJob(ctx context.Context) *aiJob {
	job := &aiJob{changed: make(chan struct{})}
	job.ctx, job.cancel = context.WithCancel(ctx)
	job.abandoned = time.AfterFunc(aiAbandoned, job.stop)
	return job
}

// update changes what the job has produced, unless it is over, and wakes
// those who wait for it.
func (j *aiJob) update(change func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.done {
		return
	}
	change()
	close(j.changed)
	j.changed = make(chan struct{})
}

func (j *aiJob) write(piece string) { j.update(func() { j.text = append(j.text, piece...) }) }

// finish ends the job, with an error or nil; the first call counts.
func (j *aiJob) finish(err error) {
	j.update(func() { j.done, j.err, j.doneAt = true, apperr.From(err), time.Now() })
	j.cancel()
}

// stop ends the job and its connection to the provider.
func (j *aiJob) stop() { j.finish(errAIStopped) }

func (j *aiJob) finished() (done bool, at time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.done, j.doneAt
}

// polled says that somebody still wants the answer.
func (j *aiJob) polled() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.done {
		j.abandoned.Reset(aiAbandoned)
	}
}

// aiProgress is what ai.poll answers.
type aiProgress struct {
	// Text is what comes after the offset asked for, and Next the offset to
	// ask for next.
	Text     string        `json:"text"`
	Next     int           `json:"next"`
	Done     bool          `json:"done"`
	Error    *apperr.Error `json:"error,omitzero"`
	Cut      bool          `json:"cut"`
	InputCut bool          `json:"inputCut"`
}

// since is what the job has beyond offset, and the channel that closes when
// there is more.
func (j *aiJob) since(offset uint64) (p aiProgress, changed <-chan struct{}, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if size := uint64(len(j.text)); offset > size || offset < size && !utf8.RuneStart(j.text[offset]) {
		return p, nil, errAIOffset
	}
	return aiProgress{
		Text: string(j.text[offset:]), Next: len(j.text),
		Done: j.done, Error: j.err, Cut: j.cut, InputCut: j.inputCut,
	}, j.changed, nil
}

// poll waits for text beyond offset, or for the end, for aiPollWait at most.
func (j *aiJob) poll(ctx context.Context, offset uint64) (aiProgress, error) {
	j.polled()
	defer j.polled()
	timeout := time.NewTimer(aiPollWait)
	defer timeout.Stop()
	for {
		p, changed, err := j.since(offset)
		if err != nil || p.Text != "" || p.Done {
			return p, err
		}
		select {
		case <-changed:
		case <-timeout.C:
			return p, nil
		case <-ctx.Done():
			return aiProgress{}, ctx.Err()
		}
	}
}

// startAI starts a request and returns its id, for ai.poll.
func (c *Client) startAI(task ai.Task) (string, error) {
	if err := task.Check(); err != nil {
		return "", err
	}
	endpoint, err := ai.EndpointFor(c.store, c.owner, c.assistant.policy)
	if err != nil {
		return "", err
	}
	id, job, err := c.assistant.add(c.ctx)
	if err != nil {
		return "", err
	}
	if !c.spawn(func(context.Context) { c.runAI(job, endpoint, &task) }) {
		c.assistant.cancel(id)
		return "", errClosed
	}
	return id, nil
}

// runAI reads the mail that the task needs, asks the provider and hands the
// answer to the job as it comes.
func (c *Client) runAI(job *aiJob, endpoint *ai.Endpoint, task *ai.Task) {
	mails, err := c.aiMail(job.ctx, task)
	if err != nil {
		job.finish(err)
		return
	}
	request, cut := task.Build(mails)
	job.update(func() { job.inputCut = cut })
	outcome, err := ai.Complete(job.ctx, endpoint, request, func(piece string) bool {
		job.write(piece)
		return true
	})
	if err != nil && job.ctx.Err() == nil {
		e := apperr.From(err)
		slog.Debug("AI request failed", "kind", e.Kind, "message", e.Message, "detail", e.Detail)
	}
	job.update(func() { job.cut = outcome.Cut })
	job.finish(err)
}

// aiMail is the messages that a task reads, the oldest first. Encrypted ones
// are never decrypted for it.
func (c *Client) aiMail(ctx context.Context, task *ai.Task) ([]ai.MailText, error) {
	ref, thread, ok := task.Mail()
	if !ok {
		return nil, nil
	}
	message, err := c.message(ctx, ref.Folder, ref.UID, reading{})
	if err != nil {
		return nil, err
	}
	var conversation []model.MessageSummary
	if thread {
		// Without the others the message has to do.
		conversation, _ = c.conversation(ctx, ref.Folder, ref.UID)
	}
	if len(conversation) < 2 {
		return []ai.MailText{ai.TextOf(message)}, nil
	}
	var mails []ai.MailText
	for _, m := range conversation[max(0, len(conversation)-ai.MaxMessages):] {
		if m.Folder == ref.Folder && m.UID == ref.UID {
			mails = append(mails, ai.TextOf(message))
		} else if other, err := c.message(ctx, m.Folder, m.UID, reading{}); err == nil {
			mails = append(mails, ai.TextOf(other))
		}
	}
	return mails, nil
}

// decodeAI reads parameters that check for themselves what they need, unlike
// those of params.
func decodeAI[T any](raw jsontext.Value) (p T, err error) {
	if len(raw) == 0 {
		raw = jsontext.Value("{}")
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, badParams(err)
	}
	return p, nil
}

// dispatchAI answers the ai.* methods.
func (c *Client) dispatchAI(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	switch method {
	case "ai.get":
		return ai.Get(c.store, c.owner, c.assistant.policy), nil
	case "ai.save":
		request, err := decodeAI[ai.SaveRequest](raw)
		if err != nil {
			return nil, err
		}
		return result(ai.Save(c.store, c.owner, c.assistant.policy, request))
	case "ai.start":
		task, err := decodeAI[ai.Task](raw)
		if err != nil {
			return nil, err
		}
		id, err := c.startAI(task)
		return result(idParams{id}, err)
	case "ai.poll":
		return answer(raw, func(p struct {
			idParams
			Offset uint64 `json:"offset" default:"0"`
		}) (aiProgress, error) {
			job, err := c.assistant.job(p.ID)
			if err != nil {
				return aiProgress{}, err
			}
			return job.poll(ctx, p.Offset)
		})
	case "ai.cancel":
		return perform(raw, func(p idParams) error {
			c.assistant.cancel(p.ID)
			return nil
		})
	}
	return nil, unknownMethod(method)
}

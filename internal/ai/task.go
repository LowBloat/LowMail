package ai

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

// TaskKind is what the user wants of the assistant.
type TaskKind string

const (
	// Summarize a message, or its whole conversation.
	Summarize TaskKind = "summarize"
	// DraftMessage writes a reply (to Source) or a new message, from the
	// user's instruction.
	DraftMessage TaskKind = "draft"
	// Rewrite text of the user in another style.
	Rewrite TaskKind = "rewrite"
	// Search turns a description into search operators.
	Search TaskKind = "search"
)

// Style is how to rewrite.
type Style string

const (
	Shorter  Style = "shorter"
	Formal   Style = "formal"
	Friendly Style = "friendly"
	Grammar  Style = "grammar"
)

// Task are the parameters of ai.start. Each kind has fields of its own.
type Task struct {
	Kind TaskKind `json:"task"`

	// Of Summarize. Thread asks for the whole conversation, Language is the
	// interface's (pt-BR).
	Folder   string `json:"folder"`
	UID      uint32 `json:"uid"`
	Thread   bool   `json:"thread"`
	Language string `json:"language"`

	// Of DraftMessage. Draft is what the user already wrote.
	Source      *model.MessageRef `json:"source"`
	Instruction string            `json:"instruction"`
	Draft       string            `json:"draft"`
	Subject     string            `json:"subject"`

	// Of Rewrite.
	Text  string `json:"text"`
	Style Style  `json:"style"`

	// Of Search. Today is the user's date (YYYY-MM-DD).
	Request string   `json:"request"`
	Today   string   `json:"today"`
	Folders []string `json:"folders"`
	Labels  []string `json:"labels"`
}

// UnmarshalJSON refuses a task without what its kind needs.
func (t *Task) UnmarshalJSON(b []byte) error {
	type plain Task
	v := struct {
		plain
		Folder      *string `json:"folder"`
		UID         *uint32 `json:"uid"`
		Instruction *string `json:"instruction"`
		Text        *string `json:"text"`
		Request     *string `json:"request"`
	}{}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	out := Task(v.plain)
	missing := false
	switch out.Kind {
	case Summarize:
		if missing = v.Folder == nil || v.UID == nil; !missing {
			out.Folder, out.UID = *v.Folder, *v.UID
		}
	case DraftMessage:
		missing = v.Instruction == nil
		out.Instruction = model.Str(v.Instruction)
	case Rewrite:
		missing = v.Text == nil
		out.Text = model.Str(v.Text)
		switch out.Style {
		case Shorter, Formal, Friendly, Grammar:
		default:
			return fmt.Errorf("unknown style %q", out.Style)
		}
	case Search:
		missing = v.Request == nil
		out.Request = model.Str(v.Request)
	default:
		return fmt.Errorf("unknown task %q", out.Kind)
	}
	if missing {
		return fmt.Errorf("the task %q lacks a parameter", out.Kind)
	}
	*t = out
	return nil
}

// Check refuses what makes no sense to ask, or is too long.
func (t *Task) Check() error {
	empty := func(s string) bool { return strings.TrimSpace(s) == "" }
	long := func(s string, limit int) bool { return utf8.RuneCountInString(s) > limit }
	switch t.Kind {
	case DraftMessage:
		if empty(t.Instruction) {
			return apperr.NewInvalid("Say what the message should say.")
		}
		if long(t.Instruction, maxInstruction) {
			return apperr.NewInvalid("The instruction is too long.")
		}
	case Rewrite:
		if empty(t.Text) {
			return apperr.NewInvalid("Select the text to rewrite.")
		}
		if long(t.Text, maxText) {
			return apperr.New(apperr.TooLarge, "Select less text to rewrite (at most 20 000 characters).")
		}
	case Search:
		if empty(t.Request) {
			return apperr.NewInvalid("Describe the mail you are looking for.")
		}
		if long(t.Request, maxInstruction) {
			return apperr.NewInvalid("The description is too long.")
		}
	}
	return nil
}

// Mail is the message a task reads, and whether it reads the conversation
// around it too (its newest MaxMessages); ok is false when it reads none.
func (t *Task) Mail() (message model.MessageRef, thread, ok bool) {
	switch {
	case t.Kind == Summarize:
		return model.MessageRef{Folder: t.Folder, UID: t.UID}, t.Thread, true
	case t.Kind == DraftMessage && t.Source != nil:
		// The conversation gives the context of the reply.
		return *t.Source, true, true
	}
	return model.MessageRef{}, false, false
}

// Build is the question for the model, with the messages the task reads (see
// Mail), oldest first. cut: part of the mail was left out (too long).
func (t *Task) Build(mails []MailText) (r Request, cut bool) {
	switch t.Kind {
	case Summarize:
		return summarize(mails, t.Language)
	case DraftMessage:
		return draft(mails, t.Instruction, t.Draft, t.Subject)
	case Rewrite:
		return rewrite(t.Text, t.Style), false
	}
	return search(t.Request, t.Today, t.Folders, t.Labels), false
}

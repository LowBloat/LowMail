// Package sieve keeps the account's server-side filters and vacation reply
// over ManageSieve (RFC 5804). LowMail keeps its rules as JSON inside the
// script it writes, so the rules can be edited again; scripts written by
// other tools are shown as text.
package sieve

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"

	"github.com/LowBloat/LowMail/internal/model"
)

// Field is the part of a message a condition looks at.
type Field string

const (
	FieldFrom Field = "from"
	FieldTo   Field = "to"
	FieldCc   Field = "cc"
	// FieldRecipient is To or Cc.
	FieldRecipient Field = "recipient"
	FieldSubject   Field = "subject"
	FieldBody      Field = "body"
	// FieldHeader is any header, named in Condition.Header.
	FieldHeader Field = "header"
	FieldSize   Field = "size"
)

func (f *Field) UnmarshalText(b []byte) error {
	return setName(f, b, FieldFrom, FieldTo, FieldCc, FieldRecipient, FieldSubject, FieldBody, FieldHeader, FieldSize)
}

// Op is how a condition compares.
type Op string

const (
	OpContains    Op = "contains"
	OpNotContains Op = "notContains"
	OpIs          Op = "is"
	OpIsNot       Op = "isNot"
	OpStartsWith  Op = "startsWith"
	OpEndsWith    Op = "endsWith"
	// OpOver and OpUnder compare the size, in KB.
	OpOver  Op = "over"
	OpUnder Op = "under"
)

func (o *Op) UnmarshalText(b []byte) error {
	return setName(o, b, OpContains, OpNotContains, OpIs, OpIsNot, OpStartsWith, OpEndsWith, OpOver, OpUnder)
}

func setName[T ~string](to *T, name []byte, known ...T) error {
	if !slices.Contains(known, T(name)) {
		return fmt.Errorf("unknown value %q", name)
	}
	*to = T(name)
	return nil
}

// Condition is one test of a rule.
type Condition struct {
	Field  Field  `json:"field"`
	Header string `json:"header"`
	Op     Op     `json:"op"`
	Value  string `json:"value"`
}

func (c *Condition) UnmarshalJSON(b []byte) error {
	type plain Condition
	var v plain
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if v.Field == "" || v.Op == "" {
		return errors.New("a condition needs a field and an op")
	}
	*c = Condition(v)
	return nil
}

// ActionType is what an Action does.
type ActionType string

const (
	ActionMove     ActionType = "move"
	ActionCopy     ActionType = "copy"
	ActionMarkRead ActionType = "markRead"
	ActionFlag     ActionType = "flag"
	ActionForward  ActionType = "forward"
	ActionDiscard  ActionType = "discard"
	ActionReject   ActionType = "reject"
)

// Action is what a rule does with the messages that match. JSON has the
// fields of its type only.
type Action struct {
	Type ActionType
	// Folder of ActionMove and ActionCopy, as IMAP lists it (modified
	// UTF-7).
	Folder string
	// To and Keep (a copy in the mailbox) of ActionForward.
	To   string
	Keep bool
	// Message of ActionReject.
	Message string
}

type actionJSON struct {
	Type    ActionType `json:"type"`
	Folder  *string    `json:"folder,omitzero"`
	To      *string    `json:"to,omitzero"`
	Keep    *bool      `json:"keep,omitzero"`
	Message *string    `json:"message,omitzero"`
}

func (a Action) MarshalJSONTo(enc *jsontext.Encoder) error {
	v := actionJSON{Type: a.Type}
	switch a.Type {
	case ActionMove, ActionCopy:
		v.Folder = &a.Folder
	case ActionForward:
		v.To, v.Keep = &a.To, &a.Keep
	case ActionReject:
		v.Message = &a.Message
	case ActionMarkRead, ActionFlag, ActionDiscard:
	default:
		return fmt.Errorf("unknown action %q", a.Type)
	}
	return json.MarshalEncode(enc, v)
}

func (a *Action) UnmarshalJSON(b []byte) error {
	var v actionJSON
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	argument := new("")
	switch v.Type {
	case ActionMove, ActionCopy:
		argument = v.Folder
	case ActionForward:
		argument = v.To
	case ActionReject:
		argument = v.Message
	case ActionMarkRead, ActionFlag, ActionDiscard:
	default:
		return fmt.Errorf("unknown action %q", v.Type)
	}
	if argument == nil {
		return fmt.Errorf("the action %q lacks its argument", v.Type)
	}
	*a = Action{
		Type: v.Type, Folder: model.Str(v.Folder), To: model.Str(v.To),
		Keep: v.Keep != nil && *v.Keep, Message: model.Str(v.Message),
	}
	return nil
}

// Rule is a filter: what to do with the messages that match.
type Rule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// MatchAll: all conditions must match, or any of them.
	MatchAll   bool        `json:"matchAll"`
	Conditions []Condition `json:"conditions"`
	Actions    []Action    `json:"actions"`
	// Stop: the following rules are not evaluated.
	Stop bool `json:"stop"`
}

// UnmarshalJSON takes a missing switch for one that is on.
func (r *Rule) UnmarshalJSON(b []byte) error {
	type plain Rule
	v := struct {
		plain
		Name *string `json:"name"`
	}{plain: plain{Enabled: true, MatchAll: true, Stop: true}}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if v.Name == nil {
		return errors.New("a rule needs a name")
	}
	*r = Rule(v.plain)
	r.Name = *v.Name
	return nil
}

// Vacation is the automatic reply while the user is away.
type Vacation struct {
	Enabled bool   `json:"enabled"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
	// Days between two replies to the same person.
	Days uint32 `json:"days"`
	// Start and End are dates (YYYY-MM-DD), inclusive.
	Start *string `json:"start"`
	End   *string `json:"end"`
	// Addresses of the account that receive replies (besides the login).
	Addresses []string `json:"addresses"`
}

func (v *Vacation) UnmarshalJSON(b []byte) error {
	type plain Vacation
	in := struct {
		plain
		Enabled *bool `json:"enabled"`
	}{plain: plain{Days: 1}}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	if in.Enabled == nil {
		return errors.New("a vacation reply needs enabled")
	}
	*v = Vacation(in.plain)
	v.Enabled = *in.Enabled
	return nil
}

// Filters are the rules, in order, and the vacation reply.
type Filters struct {
	Rules    []Rule   `json:"rules"`
	Vacation Vacation `json:"vacation"`
}

// NoFilters is what an account without a script of LowMail has.
func NoFilters() Filters { return Filters{Vacation: Vacation{Days: 1}} }

func (f *Filters) UnmarshalJSON(b []byte) error {
	type plain Filters
	v := plain(NoFilters())
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*f = Filters(v)
	return nil
}

// State is what the settings screen shows.
type State struct {
	Filters Filters `json:"filters"`
	// ForeignScript is the name of the active script when LowMail did not
	// write it, and ForeignContent its text, when it could be read.
	ForeignScript  *string `json:"foreignScript"`
	ForeignContent *string `json:"foreignContent"`
	// Extensions of Sieve that the server supports.
	Extensions []string `json:"extensions"`
}

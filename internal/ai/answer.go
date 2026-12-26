package ai

import (
	"bufio"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// maxLine: a line of an event stream longer than this is not a provider
// talking.
const maxLine = 1 << 20

// answer hands the text of a provider's answer to sink.
type answer struct {
	decoder
	sink func(string) bool
	room int // bytes of text left of maxOutput
}

// add reports whether to go on reading.
func (a *answer) add(text string) bool {
	if text == "" {
		return true
	}
	if len(text) > a.room {
		a.cut = true
		if text = prefix(text, a.room); text != "" {
			a.sink(text)
		}
		return false
	}
	a.room -= len(text)
	return a.sink(text)
}

// readEvents reads server-sent events: lines of "field: value", ended by a
// blank one.
func (a *answer) readEvents(r io.Reader) error {
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, maxLine)
	var data []string
	// end is the end of an event; false when there is nothing more to read.
	end := func() (bool, error) {
		if data == nil {
			return true, nil
		}
		text, err := a.event(strings.Join(data, "\n"))
		data = nil
		return err == nil && a.add(text) && !a.done, err
	}
	for lines.Scan() {
		line := strings.ToValidUTF8(lines.Text(), "\uFFFD")
		if line == "" {
			if more, err := end(); !more {
				return err
			}
			continue
		}
		if field, value, _ := strings.Cut(line, ":"); field == "data" {
			data = append(data, strings.TrimPrefix(value, " "))
		}
	}
	switch err := lines.Err(); {
	case err == bufio.ErrTooLong:
		return errUnread.WithDetail("line too long")
	case err != nil:
		return err
	}
	// The stream may end without a blank line.
	if more, err := end(); !more {
		return err
	}
	if !a.cut {
		return apperr.New(apperr.Network, "The AI provider's answer was cut off.")
	}
	return nil
}

// readWhole reads an answer in one piece, from a server that ignored
// "stream": true.
func (a *answer) readWhole(r io.Reader) error {
	body, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	text, err := a.whole(body)
	if err == nil {
		a.add(text)
	}
	return err
}

// decoder reads the JSON of one provider's answers.
type decoder struct {
	kind ProviderKind
	key  string
	done bool
	cut  bool
}

// event is the text one event of the stream adds.
func (d *decoder) event(data string) (string, error) {
	if d.kind == OpenAI {
		return d.openAI(data)
	}
	v, ok := parse([]byte(data))
	if !ok {
		return "", nil
	}
	switch v.text("type") {
	case "content_block_delta":
		if delta := v.get("delta"); delta.text("type") == "text_delta" {
			return delta.text("text"), nil
		}
	case "message_delta":
		return "", d.stopped(v.get("delta").text("stop_reason"))
	case "message_stop":
		d.done = true
	case "error":
		return "", d.failed(v.get("error"))
	}
	return "", nil
}

func (d *decoder) openAI(data string) (string, error) {
	if strings.TrimSpace(data) == "[DONE]" {
		d.done = true
		return "", nil
	}
	v, ok := parse([]byte(data))
	if !ok {
		return "", nil
	}
	if e := v.get("error"); e.v != nil {
		return "", d.failed(e)
	}
	choice := v.get("choices").first()
	if err := d.stopped(choice.text("finish_reason")); err != nil {
		return "", err
	}
	return choice.get("delta").text("content"), nil
}

// whole is the text of an answer in one piece.
func (d *decoder) whole(body []byte) (string, error) {
	v, ok := parse(body)
	if !ok {
		return "", errUnread
	}
	if e := v.get("error"); e.v != nil {
		return "", d.failed(e)
	}
	d.done = true
	if d.kind == OpenAI {
		choice := v.get("choices").first()
		return choice.get("message").text("content"), d.stopped(choice.text("finish_reason"))
	}
	var text strings.Builder
	for _, block := range v.get("content").list() {
		if block.text("type") == "text" {
			text.WriteString(block.text("text"))
		}
	}
	return text.String(), d.stopped(v.text("stop_reason"))
}

// stopped notes why the model stopped, in either provider's words.
func (d *decoder) stopped(reason string) error {
	switch reason {
	case "max_tokens", "length":
		d.cut = true
	case "refusal", "content_filter":
		return errRefused
	}
	return nil
}

func (d *decoder) failed(e value) error { return streamError(e.text("type"), errorMessage(e), d.key) }

// errorMessage is the provider's own message in the error of an answer.
func errorMessage(e value) string {
	if s, ok := e.v.(string); ok {
		return s
	}
	return e.text("message")
}

// value is JSON of any shape; what is not there, or is something else, is
// empty.
type value struct{ v any }

func parse(b []byte) (value, bool) {
	var v any
	err := json.Unmarshal(b, &v, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	return value{v}, err == nil
}

func (v value) get(name string) value {
	o, _ := v.v.(map[string]any)
	return value{o[name]}
}

func (v value) list() []value {
	items, _ := v.v.([]any)
	out := make([]value, len(items))
	for i, item := range items {
		out[i] = value{item}
	}
	return out
}

func (v value) first() value {
	if items := v.list(); len(items) > 0 {
		return items[0]
	}
	return value{}
}

func (v value) text(name string) string {
	s, _ := v.get(name).v.(string)
	return s
}

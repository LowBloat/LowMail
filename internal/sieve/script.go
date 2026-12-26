package sieve

import (
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/utf7"
)

// metaPrefix begins the line of a script that has the rules as JSON, in
// base64.
const metaPrefix = "# lowmail:"

var escapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func quote(s string) string { return `"` + escapes.Replace(s) + `"` }

func quoteList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = quote(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// generator collects a script and the extensions it needs. The text for the
// same rules must not change from one version to another: it is on the
// users' servers.
type generator struct {
	needs []string
	body  strings.Builder
}

func (g *generator) need(extensions ...string) { g.needs = append(g.needs, extensions...) }

// Generate writes the Sieve script for filters, with the rules embedded for
// editing.
func Generate(filters *Filters) (string, error) {
	meta, err := json.Marshal(filters)
	if err != nil {
		return "", apperr.InvalidData(err)
	}
	var g generator
	if filters.Vacation.Enabled {
		g.vacation(&filters.Vacation)
	}
	for i := range filters.Rules {
		if filters.Rules[i].Enabled {
			g.rule(&filters.Rules[i])
		}
	}
	script := "# Filters and vacation reply managed by LowMail.\n" +
		"# Edits made here by hand are replaced the next time LowMail saves.\n" +
		metaPrefix + base64.StdEncoding.EncodeToString(meta) + "\n"
	if len(g.needs) > 0 {
		slices.Sort(g.needs)
		script += "require " + quoteList(slices.Compact(g.needs)) + ";\n"
	}
	return script + "\n" + g.body.String(), nil
}

func (g *generator) vacation(v *Vacation) {
	g.need("vacation")
	var dates []string
	date := func(op string, day *string) {
		if day != nil && *day != "" {
			g.need("date", "relational")
			dates = append(dates, fmt.Sprintf(`currentdate :value "%s" "date" %s`, op, quote(*day)))
		}
	}
	date("ge", v.Start)
	date("le", v.End)
	command := fmt.Sprintf("vacation :days %d", max(v.Days, 1))
	if subject := strings.TrimSpace(v.Subject); subject != "" {
		command += " :subject " + quote(subject)
	}
	var addresses []string
	for _, a := range v.Addresses {
		if a = strings.TrimSpace(a); a != "" {
			addresses = append(addresses, a)
		}
	}
	if len(addresses) > 0 {
		command += " :addresses " + quoteList(addresses)
	}
	command += " " + quote(strings.ReplaceAll(v.Body, "\r\n", "\n")) + ";"
	g.body.WriteString("# Vacation reply\n")
	if len(dates) == 0 {
		g.body.WriteString(command + "\n")
	} else {
		fmt.Fprintf(&g.body, "if allof (%s) {\n    %s\n}\n", strings.Join(dates, ", "), command)
	}
}

// Check refuses rules that would be for more messages than was asked for, and
// could discard them, because a condition tests nothing (see test) and is left
// out: any condition of a rule that needs them all, or all of them.
func (f *Filters) Check() error {
	const detail = "a size must be a number of KB, a header needs its name"
	useful := func(c Condition) bool {
		_, ok := new(generator).test(c)
		return ok
	}
	useless := func(c Condition) bool { return !useful(c) }
	for i := range f.Rules {
		r := &f.Rules[i]
		switch {
		case !r.Enabled || !slices.ContainsFunc(r.Conditions, useless):
		case !slices.ContainsFunc(r.Conditions, useful):
			return apperr.NewInvalid("The filter \"" + r.Name + "\" has no condition that can be tested.").WithDetail(detail)
		case r.MatchAll:
			return apperr.NewInvalid("The filter \"" + r.Name + "\" has a condition that cannot be tested.").WithDetail(detail)
		}
	}
	return nil
}

func (g *generator) rule(r *Rule) {
	var tests []string
	for _, c := range r.Conditions {
		if test, ok := g.test(c); ok {
			tests = append(tests, test)
		}
	}
	actions := g.actions(r)
	if len(actions) == 0 {
		return
	}
	test := "true"
	switch {
	case len(tests) == 1:
		test = tests[0]
	case len(tests) > 1 && r.MatchAll:
		test = "allof (" + strings.Join(tests, ", ") + ")"
	case len(tests) > 1:
		test = "anyof (" + strings.Join(tests, ", ") + ")"
	}
	fmt.Fprintf(&g.body, "# rule: %s\nif %s {\n", strings.ReplaceAll(r.Name, "\n", " "), test)
	for _, action := range actions {
		g.body.WriteString("    " + action + "\n")
	}
	g.body.WriteString("}\n")
}

func (g *generator) actions(r *Rule) []string {
	var flags, out []string // flags are set before the message is filed
	for _, a := range r.Actions {
		switch a.Type {
		case ActionMove:
			g.need("fileinto")
			out = append(out, "fileinto "+quote(utf7.Decode(a.Folder))+";")
		case ActionCopy:
			g.need("fileinto", "copy")
			out = append(out, "fileinto :copy "+quote(utf7.Decode(a.Folder))+";")
		case ActionMarkRead:
			g.need("imap4flags")
			flags = slices.Insert(flags, 0, `addflag "\\Seen";`)
		case ActionFlag:
			g.need("imap4flags")
			flags = slices.Insert(flags, 0, `addflag "\\Flagged";`)
		case ActionForward:
			redirect := "redirect "
			if a.Keep {
				g.need("copy")
				redirect += ":copy "
			}
			out = append(out, redirect+quote(strings.TrimSpace(a.To))+";")
		case ActionDiscard:
			out = append(out, "discard;")
		case ActionReject:
			g.need("reject")
			out = append(out, "reject "+quote(a.Message)+";")
		}
	}
	out = append(flags, out...)
	if len(out) > 0 && r.Stop {
		out = append(out, "stop;")
	}
	return out
}

// test is false for a condition that tests nothing (a size that is no
// number, a header without a name).
func (g *generator) test(c Condition) (string, bool) {
	// Sieve reads this as a backslash and then any text, so "50*" does not
	// find a plain asterisk; it stays, with the scripts that have it.
	wildcards := strings.NewReplacer("*", `\\*`, "?", `\\?`)
	matcher, value, not := "", c.Value, ""
	switch c.Op {
	case OpContains:
		matcher = ":contains"
	case OpNotContains:
		matcher, not = ":contains", "not "
	case OpIs:
		matcher = ":is"
	case OpIsNot:
		matcher, not = ":is", "not "
	case OpStartsWith:
		matcher, value = ":matches", wildcards.Replace(value)+"*"
	case OpEndsWith:
		matcher, value = ":matches", "*"+wildcards.Replace(value)
	case OpOver, OpUnder:
		kb, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(value), "+"), 10, 64)
		return fmt.Sprintf("size :%s %dK", c.Op, kb), err == nil
	}
	var header string
	switch c.Field {
	case FieldFrom, FieldTo, FieldCc:
		header = `"` + string(c.Field) + `"`
	case FieldRecipient:
		header = `["to", "cc"]`
	case FieldSubject:
		header = `"subject"`
	case FieldHeader:
		name := strings.TrimSpace(c.Header)
		if name == "" {
			return "", false
		}
		header = quote(name)
	case FieldBody:
		g.need("body")
		return not + "body :text " + matcher + " " + quote(value), true
	case FieldSize:
		return "", false
	}
	// The address test ignores display names, which "contains" is to match
	// too.
	test := "header"
	if matcher != ":contains" && c.Field != FieldSubject && c.Field != FieldHeader {
		test = "address"
	}
	return fmt.Sprintf("%s%s %s %s %s", not, test, matcher, header, quote(value)), true
}

// ParseMeta reads the rules embedded in a script written by LowMail; false
// for other scripts.
func ParseMeta(script string) (Filters, bool) {
	for line := range strings.Lines(script) {
		meta, ok := strings.CutPrefix(line, metaPrefix)
		if !ok {
			continue
		}
		var f Filters
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(meta))
		if err != nil || json.Unmarshal(b, &f) != nil {
			return Filters{}, false
		}
		return f, true
	}
	return Filters{}, false
}

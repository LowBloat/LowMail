package sieve

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/model"
)

func newsletters() *Filters {
	return &Filters{
		Rules: []Rule{{
			ID: "r1", Name: "Newsletters", Enabled: true,
			Conditions: []Condition{
				{Field: FieldFrom, Op: OpContains, Value: "news@"},
				{Field: FieldSubject, Op: OpStartsWith, Value: "[Promo]"},
			},
			Actions: []Action{{Type: ActionMove, Folder: "Projetos/Relat&APM-rios"}, {Type: ActionMarkRead}},
			Stop:    true,
		}},
		Vacation: Vacation{Enabled: true, Subject: "Férias", Body: "Volto dia 10.\n\"Até\"", Days: 3, Start: new("2026-01-02")},
	}
}

func TestGeneratesAndReadsBack(t *testing.T) {
	script, err := Generate(newsletters())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`require ["date", "fileinto", "imap4flags", "relational", "vacation"];`,
		`fileinto "Projetos/Relatórios";`,
		`addflag "\\Seen";`,
		`if anyof (header :contains "from" "news@", header :matches "subject" "[Promo]*")`,
		"vacation :days 3 :subject \"Férias\" \"Volto dia 10.\n\\\"Até\\\"\";",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("%s\nlacks %s", script, want)
		}
	}
	back, ok := ParseMeta(script)
	if !ok || back.Rules[0].Name != "Newsletters" || !back.Vacation.Enabled {
		t.Errorf("read back %+v, %v", back, ok)
	}
	if again, _ := Generate(&back); again != script {
		t.Errorf("written again:\n%s\nwas:\n%s", again, script)
	}
}

// The scripts of version 0.3.0, byte for byte.
func TestScriptOf030(t *testing.T) {
	const want = "# Filters and vacation reply managed by LowMail.\n" +
		"# Edits made here by hand are replaced the next time LowMail saves.\n" +
		"# lowmail:eyJydWxlcyI6W3siaWQiOiJyMSIsIm5hbWUiOiJOZXdzbGV0dGVycyIsImVuYWJsZWQiOnRydWUsIm1hdGNoQWxsIjpmYWxzZSwiY29uZGl0aW9ucyI6W3siZmllbGQiOiJmcm9tIiwiaGVhZGVyIjoiIiwib3AiOiJjb250YWlucyIsInZhbHVlIjoibmV3c0AifSx7ImZpZWxkIjoic3ViamVjdCIsImhlYWRlciI6IiIsIm9wIjoic3RhcnRzV2l0aCIsInZhbHVlIjoiW1Byb21vXSJ9XSwiYWN0aW9ucyI6W3sidHlwZSI6Im1vdmUiLCJmb2xkZXIiOiJQcm9qZXRvcy9SZWxhdCZBUE0tcmlvcyJ9LHsidHlwZSI6Im1hcmtSZWFkIn1dLCJzdG9wIjp0cnVlfV0sInZhY2F0aW9uIjp7ImVuYWJsZWQiOnRydWUsInN1YmplY3QiOiJGw6lyaWFzIiwiYm9keSI6IlZvbHRvIGRpYSAxMC5cblwiQXTDqVwiIiwiZGF5cyI6Mywic3RhcnQiOiIyMDI2LTAxLTAyIiwiZW5kIjpudWxsLCJhZGRyZXNzZXMiOltdfX0=\n" +
		`require ["date", "fileinto", "imap4flags", "relational", "vacation"];` + "\n\n" +
		"# Vacation reply\n" +
		`if allof (currentdate :value "ge" "date" "2026-01-02") {` + "\n" +
		`    vacation :days 3 :subject "Férias" "Volto dia 10.` + "\n" + `\"Até\"";` + "\n}\n" +
		"# rule: Newsletters\n" +
		`if anyof (header :contains "from" "news@", header :matches "subject" "[Promo]*") {` + "\n" +
		`    addflag "\\Seen";` + "\n" +
		`    fileinto "Projetos/Relatórios";` + "\n    stop;\n}\n"
	got, err := Generate(newsletters())
	if err != nil || got != want {
		t.Errorf("%v\n%s\nwant\n%s", err, got, want)
	}
	if got, _ := Generate(new(NoFilters())); got != strings.Join(strings.SplitAfter(want, "\n")[:2], "")+
		"# lowmail:eyJydWxlcyI6W10sInZhY2F0aW9uIjp7ImVuYWJsZWQiOmZhbHNlLCJzdWJqZWN0IjoiIiwiYm9keSI6IiIsImRheXMiOjEsInN0YXJ0IjpudWxsLCJlbmQiOm51bGwsImFkZHJlc3NlcyI6W119fQ==\n\n" {
		t.Errorf("no filters: %s", got)
	}
}

func TestConditions(t *testing.T) {
	for _, c := range []struct {
		c    Condition
		want string
	}{
		{Condition{Field: FieldFrom, Op: OpContains, Value: `a"b\c`}, `header :contains "from" "a\"b\\c"`},
		{Condition{Field: FieldTo, Op: OpNotContains, Value: "x"}, `not header :contains "to" "x"`},
		{Condition{Field: FieldCc, Op: OpIs, Value: "x@y"}, `address :is "cc" "x@y"`},
		{Condition{Field: FieldRecipient, Op: OpIsNot, Value: "x@y"}, `not address :is ["to", "cc"] "x@y"`},
		{Condition{Field: FieldRecipient, Op: OpContains, Value: "x"}, `header :contains ["to", "cc"] "x"`},
		{Condition{Field: FieldSubject, Op: OpIs, Value: "x"}, `header :is "subject" "x"`},
		{Condition{Field: FieldSubject, Op: OpEndsWith, Value: "a*b?"}, `header :matches "subject" "*a\\\\*b\\\\?"`},
		{Condition{Field: FieldBody, Op: OpNotContains, Value: "x"}, `not body :text :contains "x"`},
		{Condition{Field: FieldHeader, Header: " List-Id ", Op: OpContains, Value: "x"}, `header :contains "List-Id" "x"`},
		{Condition{Field: FieldHeader, Header: " ", Op: OpContains, Value: "x"}, ""},
		{Condition{Field: FieldSize, Op: OpOver, Value: " 0500 "}, "size :over 500K"},
		{Condition{Field: FieldSize, Op: OpUnder, Value: "+5"}, "size :under 5K"},
		{Condition{Field: FieldSize, Op: OpUnder, Value: "-5"}, ""},
		{Condition{Field: FieldSize, Op: OpIs, Value: "5"}, ""},
	} {
		if got, ok := new(generator).test(c.c); ok != (c.want != "") || ok && got != c.want {
			t.Errorf("%+v: %s, %v, want %s", c.c, got, ok, c.want)
		}
	}
}

// A rule whose conditions were dropped would be for more messages, or for all.
func TestCheck(t *testing.T) {
	useless := []Condition{{Field: FieldSize, Op: OpOver, Value: "big"}, {Field: FieldHeader, Op: OpIs, Value: "x"}}
	for _, c := range []struct {
		rule Rule
		ok   bool
	}{
		{Rule{Enabled: true, Conditions: useless}, false},
		{Rule{Enabled: false, Conditions: useless}, true},
		{Rule{Enabled: true}, true}, // it was asked for
		{Rule{Enabled: true, Conditions: append(useless, Condition{Field: FieldFrom, Op: OpIs, Value: "x@y"})}, true},
		{Rule{Enabled: true, MatchAll: true, Conditions: append(useless, Condition{Field: FieldFrom, Op: OpIs, Value: "x@y"})}, false},
		{Rule{Enabled: false, MatchAll: true, Conditions: append(useless, Condition{Field: FieldFrom, Op: OpIs, Value: "x@y"})}, true},
	} {
		if err := (&Filters{Rules: []Rule{newsletters().Rules[0], c.rule}}).Check(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.rule, err)
		}
	}
}

func TestActions(t *testing.T) {
	var g generator
	got := g.actions(&Rule{Stop: true, Actions: []Action{
		{Type: ActionCopy, Folder: "A"}, {Type: ActionMarkRead}, {Type: ActionForward, To: " x@y "}, {Type: ActionFlag},
		{Type: ActionForward, To: "x@y", Keep: true}, {Type: ActionReject, Message: "no\nthanks"}, {Type: ActionDiscard},
	}})
	want := []string{
		`addflag "\\Flagged";`, `addflag "\\Seen";`, `fileinto :copy "A";`, `redirect "x@y";`, `redirect :copy "x@y";`,
		"reject \"no\nthanks\";", "discard;", "stop;",
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if got := g.actions(&Rule{Stop: true}); len(got) > 0 {
		t.Errorf("nothing to do, but %q", got)
	}
}

func TestDisabledRulesStayInTheScript(t *testing.T) {
	f := NoFilters()
	f.Rules = []Rule{{Name: "a\nb", Actions: []Action{{Type: ActionDiscard}}}}
	script, _ := Generate(&f)
	if strings.Contains(script, "discard") {
		t.Errorf("a disabled rule works:\n%s", script)
	}
	if back, ok := ParseMeta(strings.ReplaceAll(script, "\n", "\r\n")); !ok || back.Rules[0].Name != "a\nb" || back.Rules[0].Enabled {
		t.Errorf("read back %+v, %v", back, ok)
	}
	for _, other := range []string{"", "keep;", "# lowmail:%%%", "# lowmail:bm8=", " # lowmail:e30="} {
		if _, ok := ParseMeta(other); ok {
			t.Errorf("%q has rules", other)
		}
	}
}

func TestJSON(t *testing.T) {
	const all = `{"rules":[{"id":"r","name":"n","enabled":false,"matchAll":false,"conditions":[{"field":"size","header":"","op":"over","value":"9"}],` +
		`"actions":[{"type":"move","folder":"A"},{"type":"copy","folder":"B"},{"type":"markRead"},{"type":"flag"},{"type":"forward","to":"x@y","keep":false},` +
		`{"type":"discard"},{"type":"reject","message":""}],"stop":false}],` +
		`"vacation":{"enabled":true,"subject":"s","body":"<b>&","days":7,"start":null,"end":"2026-02-03","addresses":["a@b"]}}`
	var f Filters
	if err := json.Unmarshal([]byte(all), &f); err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(f); err != nil || string(b) != all {
		t.Errorf("%s, %v, want %s", b, err, all)
	}
	// What a client may leave out.
	const few = `{"rules":[{"name":"n","conditions":[{"field":"from","op":"is"}],"actions":[{"type":"forward","to":"x"}]}],"vacation":{"enabled":false}}`
	const full = `{"rules":[{"id":"","name":"n","enabled":true,"matchAll":true,"conditions":[{"field":"from","header":"","op":"is","value":""}],` +
		`"actions":[{"type":"forward","to":"x","keep":false}],"stop":true}],` +
		`"vacation":{"enabled":false,"subject":"","body":"","days":1,"start":null,"end":null,"addresses":[]}}`
	f = Filters{}
	if err := json.Unmarshal([]byte(few), &f); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(f); string(b) != full {
		t.Errorf("%s, want %s", b, full)
	}
	if err := json.Unmarshal([]byte(`{}`), &f); err != nil || f.Vacation.Days != 1 {
		t.Errorf("%+v, %v", f, err)
	}
	for _, bad := range []string{
		`{"rules":[{}]}`, `{"vacation":{}}`, `{"vacation":{"enabled":true,"days":-1}}`,
		`{"rules":[{"name":"n","conditions":[{"op":"is"}]}]}`, `{"rules":[{"name":"n","conditions":[{"field":"from"}]}]}`,
		`{"rules":[{"name":"n","conditions":[{"field":"From","op":"is"}]}]}`, `{"rules":[{"name":"n","conditions":[{"field":"from","op":"like"}]}]}`,
		`{"rules":[{"name":"n","actions":[{}]}]}`, `{"rules":[{"name":"n","actions":[{"type":"explode"}]}]}`,
		`{"rules":[{"name":"n","actions":[{"type":"move"}]}]}`, `{"rules":[{"name":"n","actions":[{"type":"forward"}]}]}`,
		`{"rules":[{"name":"n","actions":[{"type":"reject"}]}]}`,
	} {
		if err := json.Unmarshal([]byte(bad), &f); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
	if b, _ := json.Marshal(State{Filters: NoFilters(), ForeignScript: model.Ptr("x")}); string(b) !=
		`{"filters":{"rules":[],"vacation":{"enabled":false,"subject":"","body":"","days":1,"start":null,"end":null,"addresses":[]}},`+
			`"foreignScript":"x","foreignContent":null,"extensions":[]}` {
		t.Errorf("state %s", b)
	}
}

func TestResponseStrings(t *testing.T) {
	for line, want := range map[string][]string{
		`"SIEVE" "fileinto vacation"`: {"SIEVE", "fileinto vacation"},
		`"my \"script\"" ACTIVE`:      {`my "script"`, "ACTIVE"},
		`(QUOTA/MAXSIZE) ""`:          {"(QUOTA/MAXSIZE)", ""},
		`a"b\\"c`:                     {"a", `b\`, "c"},
		`"open`:                       {"open"},
		"  ":                          nil,
	} {
		if got := parseStrings(line); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
	for line, want := range map[string]int{"{12}": 12, `x "y" {0+}`: 0, "OK": -1, "{12} ": -1, "{x}": -1, "{99999999999}": -1, "}": -1, "": -1} {
		if got, ok := literalSize(line); ok != (want >= 0) || ok && got != want {
			t.Errorf("%q: %d, %v", line, got, ok)
		}
	}
}

package labels

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

func TestKeywordsAreSafeAtoms(t *testing.T) {
	for _, c := range []struct {
		name  string
		taken []string
		want  string
	}{
		{"Trabalho", nil, "$label_trabalho"},
		{"  Ação Urgente!! ", nil, "$label_acao_urgente"},
		{"a (b) {c} %d* \"e\" \\f ]g", nil, "$label_a_b_c_d_e_f_g"},
		{"Trabalho", []string{"$LABEL_trabalho", "$label_trabalho_2"}, "$label_trabalho_3"},
		{"İzmir ñandú 2026", nil, "$label_i_zmir_nandu_2026"},
		// The Kelvin sign: its lower case is k, but k in upper case is not it.
		{"\u212A", []string{"$label_\u212A"}, "$label_k"},
		{strings.Repeat("x", 200), nil, "$label_" + strings.Repeat("x", 37)},
		// Cut right after a separator.
		{strings.Repeat("x", 36) + " yz", nil, "$label_" + strings.Repeat("x", 36)},
	} {
		got := KeywordFor(c.name, c.taken)
		if got != c.want || !ValidKeyword(got) || len(got) > maxKeyword {
			t.Errorf("KeywordFor(%q) = %q, want %q", c.name, got, c.want)
		}
	}
	emoji := KeywordFor("🔥🔥", nil)
	if !strings.HasPrefix(emoji, Prefix) || len(emoji) != len(Prefix)+8 || !ValidKeyword(emoji) {
		t.Errorf("a name without letters: %q", emoji)
	}
	for _, bad := range []string{"", "\\Seen", "a b", "a(b", "a]b", "a*", "a%", "a\"b", "a{1}", "é", "a\x7f", strings.Repeat("a", 129)} {
		if ValidKeyword(bad) {
			t.Errorf("%q is not a keyword", bad)
		}
	}
}

func TestPrepareKeepsTheKeywordOnRename(t *testing.T) {
	label := func(name, color string) model.Label {
		return model.Label{Name: name, Keyword: "ignored", Color: color}
	}
	work, err := Prepare(label(" Work ", "ocean"), nil)
	if err != nil || work.Name != "Work" || work.Keyword != "$label_work" || work.Color != "ocean" || work.ID == "" {
		t.Fatalf("%+v, %v", work, err)
	}
	all := []model.Label{work}
	for message, l := range map[string]model.Label{
		"A label with this name already exists.": label("work", "ocean"),
		"Give the label a name.":                 label(" ", "ocean"),
		"Unknown colour.":                        label("X", "pink"),
		"The name is too long.":                  label(strings.Repeat("é", MaxName+1), "ocean"),
	} {
		if _, err := Prepare(l, all); !apperr.Is(err, apperr.Invalid) || err.Error() != message {
			t.Errorf("%q: %v", message, err)
		}
	}
	// Names are compared in the lower case of Unicode.
	for name, taken := range map[string]string{"ΟΔΟΣ": "οδος", "İzmir": "i\u0307ZMIR", "AÇÃO": "ação"} {
		if _, err := Prepare(label(name, ""), []model.Label{{ID: "1", Name: taken}}); err == nil {
			t.Errorf("%s is %s", name, taken)
		}
	}
	if _, err := Prepare(label("İzmir", ""), []model.Label{{ID: "1", Name: "izmir"}}); err != nil {
		t.Error("i without its dot is another letter:", err)
	}
	renamed, err := Prepare(model.Label{ID: work.ID, Name: "Job", Keyword: "$evil(", Color: "rose"}, all)
	if want := (model.Label{ID: work.ID, Name: "Job", Keyword: "$label_work", Color: "rose"}); err != nil || renamed != want {
		t.Errorf("renamed: %+v, %v", renamed, err)
	}
	home, err := Prepare(label("Casa", ""), all)
	if err != nil || home.Color != model.LabelColors[0] {
		t.Errorf("default colour: %+v, %v", home, err)
	}
	// An id that is not there any more makes a new label.
	again, err := Prepare(model.Label{ID: "gone", Name: "Old"}, all)
	if err != nil || again.ID == "gone" || again.Keyword != "$label_old" {
		t.Errorf("unknown id: %+v, %v", again, err)
	}
	for i := len(all); i < MaxLabels; i++ {
		all = append(all, model.Label{ID: fmt.Sprint(i), Name: fmt.Sprint("l", i)})
	}
	if _, err := Prepare(label("One more", ""), all); err == nil || err.Error() != "Keep at most 100 labels." {
		t.Errorf("too many: %v", err)
	}
	if _, err := Prepare(model.Label{ID: work.ID, Name: "Work"}, all); err != nil {
		t.Errorf("renaming when full: %v", err)
	}
}

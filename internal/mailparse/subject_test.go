package mailparse

import "testing"

func TestThreadName(t *testing.T) {
	for in, want := range map[string]string{
		"":                             "",
		"Lunch":                        "Lunch",
		" Lunch ":                      "Lunch",
		"Re: Lunch":                    "Lunch",
		"RE:re: Fwd: Lunch":            "Lunch",
		"Re : Lunch":                   "Lunch",
		"Re[2]: Lunch":                 "Lunch",
		"Re: [list] Lunch":             "Lunch",
		"[list] Re: Lunch":             "Lunch",
		"[list]":                       "[list]",
		"Lunch (fwd)":                  "Lunch",
		"Lunch (fwd) (FW)":             "Lunch",
		"[Fwd: Lunch]":                 "Lunch",
		"[Fwd: Re: Lunch]":             "Lunch",
		"Enc: RES: Almoço":             "Almoço",
		"AW: WG: Essen":                "Essen",
		"podaj dalej: Obiad":           "Obiad",
		"回复: 午餐":                       "午餐",
		"İLT: Yemek":                   "Yemek",
		"Lunch: when?":                 "Lunch: when?",
		"http://x.example":             "http://x.example",
		"a (b)":                        "a (b)",
		"Re:":                          "",
		"Re: ":                         "",
		"Something long: with a colon": "Something long: with a colon",
	} {
		if got := ThreadName(in); got != want {
			t.Errorf("ThreadName(%q) = %q, want %q", in, got, want)
		}
	}
}

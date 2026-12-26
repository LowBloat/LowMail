package utf7

import (
	"testing"
	"unicode/utf8"
)

func TestRoundTrips(t *testing.T) {
	for _, name := range []string{
		"INBOX", "Relatórios", "Itens Enviados", "A & B", "日本語", "Ünïcödé/Sub", "😀 fun", "Lixo Eletrônico", "", "&&", "-é-", "tab\there", "a\u007fb",
	} {
		if got := Decode(Encode(name)); got != name {
			t.Errorf("%q became %q", name, got)
		}
	}
}

func TestKnownValues(t *testing.T) {
	for name, want := range map[string]string{"Relatórios": "Relat&APM-rios", "A & B": "A &- B", "😀": "&2D3eAA-", "éé": "&AOkA6Q-"} {
		if got := Encode(name); got != want {
			t.Errorf("%q: got %q, want %q", name, got, want)
		}
	}
	for encoded, want := range map[string]string{
		"~peter/mail/&U,BTFw-/&ZeVnLIqe-": "~peter/mail/台北/日本語",
		// Invalid ones stay as they are.
		"a&b":         "a&b",
		"&APM":        "&APM",
		"&A/M-":       "&A/M-",
		"&AP-":        "&AP-",
		"&2D0-x":      "&2D0-x",
		"&3gA-":       "&3gA-",
		"&2D0AQQ-":    "&2D0AQQ-",
		"&AP\r\nM-":   "&AP\r\nM-",
		"&APM=-":      "&APM=-",
		"&é-":         "&é-",
		"&APMé-":      "&APMé-",
		"x&-y":        "x&y",
		"&-&-":        "&&",
		"é":           "é",
		"&APMAA-":     "&APMAA-",
		"&APN-rest":   "órest",
		"&APMA-":      "&APMA-",
		"&AOkA6QDpA-": "ééé",
		"&APM-&APM-!": "óó!",
	} {
		if got := Decode(encoded); got != want {
			t.Errorf("%q: got %q, want %q", encoded, got, want)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add("~peter/mail/&U,BTFw-/&ZeVnLIqe-")
	f.Add("&2D0-&-&")
	f.Fuzz(func(t *testing.T, name string) {
		Decode(name)
		if utf8.ValidString(name) && Decode(Encode(name)) != name {
			t.Errorf("%q does not survive", name)
		}
	})
}

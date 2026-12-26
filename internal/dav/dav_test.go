package dav

import (
	"encoding/json/v2"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

func TestPolicy(t *testing.T) {
	on, off := Settings{Enabled: model.Ptr(true)}, Settings{Enabled: model.Ptr(false)}
	offered := Policy{ServerURL: "https://dav.example.com/"}
	for _, c := range []struct {
		name     string
		policy   Policy
		settings Settings
		want     bool
	}{
		{"nothing set", Policy{}, Settings{}, false},
		{"turned on", Policy{}, on, true},
		{"offered", offered, Settings{}, true},
		{"offered, turned off", offered, off, false},
		{"not here", Policy{Off: true, ServerURL: offered.ServerURL}, on, false},
	} {
		if got := c.policy.Enabled(c.settings); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// The interface and the store read these.
func TestJSON(t *testing.T) {
	const settings = `{"enabled":null,"url":"","username":"","addressBook":null,"hiddenCalendars":[],"defaultCalendar":null}`
	for _, c := range []struct {
		value any
		want  string
	}{
		{Settings{}, settings},
		{State{LastSync: model.Ptr[int64](7), Error: apperr.NewServer("no")},
			`{"key":"","base":null,"calendarHome":null,"addressbookHome":null,"book":null,"lastSync":7,"error":{"kind":"server","message":"no"},"conflicts":0}`},
		{Status{Calendars: []CollectionView{{Href: "h", Name: "n", Color: model.Ptr("#112233"), ReadOnly: true, Shown: true}}},
			`{"available":false,"enabled":false,"settings":` + settings + `,"defaultUsername":"","serverUrl":null,"allowPrivate":false,"connected":false,` +
				`"addressBooks":[],"calendars":[{"href":"h","name":"n","color":"#112233","readonly":true,"shown":true}],` +
				`"linkedBook":null,"lastSync":null,"syncing":false,"error":null,"conflicts":0,"cards":0}`},
		{Saved("Work"), `{"type":"saved","calendar":"Work"}`},
		{Removed, `{"type":"removed"}`},
		{Unchanged, `{"type":"unchanged"}`},
		{Failed("why"), `{"type":"failed","message":"why"}`},
	} {
		if got, err := json.Marshal(c.value); err != nil || string(got) != c.want {
			t.Errorf("%T: %v\n got %s\nwant %s", c.value, err, got, c.want)
		}
	}
	var in EventInput
	if err := json.Unmarshal([]byte(`{"summary":"x","location":null,"start":"a","end":"b"}`), &in); err != nil || in != (EventInput{Summary: "x", Start: "a", End: "b"}) {
		t.Errorf("%+v, %v", in, err)
	}
}

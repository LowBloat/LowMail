package service

import (
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

// labelled are the UIDs of the messages in a folder with a keyword, as the
// server finds them.
func labelled(t *testing.T, c *Client, folder, keyword string) []uint32 {
	t.Helper()
	q := newestFirst(folder, 50)
	q.filter = &model.Filter{Query: &model.Query{Kind: model.QueryKeyword, Value: keyword}}
	return sortedUIDs(must(c.list(t.Context(), q))(t).UIDs)
}

func TestLabelsAreKeywordsOnTheServer(t *testing.T) {
	ctx := t.Context()
	c, server := signIn(t)
	if v := rpc[jsontext.Value](t, c, "labels.list", "{}"); string(v) != `{"labels":[],"canCreate":true}` {
		t.Errorf("%s", v)
	}
	work := rpc[model.Label](t, c, "labels.save", `{"label": {"id": "", "name": "Trabalho Ágil", "color": "ocean"}}`)
	if work.Keyword != "$label_trabalho_agil" || work.Color != "ocean" || work.ID == "" {
		t.Errorf("%+v", work)
	}
	if err := rpcError(t, c, "labels.save", `{"label": {"id": "", "name": "trabalho ágil"}}`); err.Kind != apperr.Invalid {
		t.Errorf("a name twice: %s", describe(err))
	}

	uids := sortedUIDs(uidsOfRows(listOf(t, c, inbox, 2).Items))
	change := func(uids []uint32, what, keyword string) string {
		return fmt.Sprintf(`{"folder": "INBOX", "uids": %s, %q: [%q]}`, asJSON(t, uids), what, keyword)
	}
	rpc[any](t, c, "messages.labels", change(uids, "add", work.Keyword))
	for _, m := range must(c.summaries(ctx, inbox, uids))(t) {
		if !slices.Contains(m.Flags.Keywords, work.Keyword) {
			t.Errorf("%+v", m.Flags)
		}
	}
	if found := labelled(t, c, inbox, work.Keyword); !slices.Equal(found, uids) {
		t.Errorf("found %v, want %v", found, uids)
	}
	// Only labels that exist are added, and only keywords are removed.
	for params, text := range map[string]string{
		change(uids, "add", "$label_other"): "Unknown label: $label_other",
		change(uids, "remove", "a b)"):      "Not a keyword: a b)",
		change(uids, "remove", `\Seen`):     `Not a keyword: \Seen`,
	} {
		if err := rpcError(t, c, "messages.labels", params); err.Kind != apperr.Invalid || err.Message != text {
			t.Errorf("%s: %s", params, describe(err))
		}
	}
	q := newestFirst(inbox, 10)
	q.filter = &model.Filter{Query: &model.Query{Kind: model.QueryKeyword, Value: "x) OR (ALL"}}
	if _, err := c.list(ctx, q); err == nil {
		t.Error("searched for something that is no keyword")
	}
	// Nothing to do, whatever the folder.
	if err := c.setLabels(ctx, "Nowhere", nil, []string{work.Keyword}, nil); err != nil {
		t.Error(err)
	}
	if err := c.setLabels(ctx, "Nowhere", uids, nil, nil); err != nil {
		t.Error(err)
	}

	// A new name keeps the keyword, so the messages keep the label.
	renamed := rpc[model.Label](t, c, "labels.save", fmt.Sprintf(`{"label": {"id": %q, "name": "Projetos", "color": "crimson"}}`, work.ID))
	if renamed.Keyword != work.Keyword || renamed.Name != "Projetos" || renamed.Color != "crimson" {
		t.Errorf("%+v", renamed)
	}
	if state := must(c.labels(ctx))(t); !slices.Equal(state.Labels, []model.Label{renamed}) {
		t.Errorf("%+v", state)
	}

	// Off one message by hand; deleting the label takes it off all others.
	rpc[any](t, c, "messages.labels", change(uids[:1], "remove", work.Keyword))
	if found := labelled(t, c, inbox, work.Keyword); !slices.Equal(found, uids[1:]) {
		t.Errorf("found %v, want %v", found, uids[1:])
	}
	project := uidsOfRows(listOf(t, c, "Projetos", 1).Items)
	if err := c.setLabels(ctx, "Projetos", project, []string{work.Keyword}, nil); err != nil {
		t.Fatal(err)
	}
	events, cancel := c.Subscribe()
	defer cancel()
	rpc[any](t, c, "labels.delete", fmt.Sprintf(`{"id": %q}`, renamed.ID))
	changed := []string{
		waitEvent[model.EventFolderChanged](t, events, nil).Folder,
		waitEvent[model.EventFolderChanged](t, events, nil).Folder,
	}
	if slices.Sort(changed); !slices.Equal(changed, []string{"INBOX", "Projetos"}) {
		t.Errorf("changed %q", changed)
	}
	if len(labelled(t, c, inbox, work.Keyword))+len(labelled(t, c, "Projetos", work.Keyword)) > 0 {
		t.Error("messages keep the label")
	}
	if state := must(c.labels(ctx))(t); len(state.Labels) != 0 {
		t.Errorf("%+v", state)
	}
	// Deleted already.
	rpc[any](t, c, "labels.delete", fmt.Sprintf(`{"id": %q}`, renamed.ID))

	// A server that takes no new keywords, which it says with SELECT.
	old := must(c.saveLabel(ctx, model.Label{Name: "Antiga"}))(t)
	server.LockKeywords(true)
	c.Close()
	c = open(t, options(t, server, alice, func(o *Options) { o.Store = c.Store() }))
	if must(c.labels(ctx))(t).CanCreate {
		t.Error("labels can be created")
	}
	_, err := c.saveLabel(ctx, model.Label{Name: "Nova"})
	wantError(t, err, apperr.Unsupported, "This server does not keep new keywords on messages, so labels cannot be created.")
	old.Name = "Velha"
	if saved := must(c.saveLabel(ctx, old))(t); saved.Name != "Velha" || saved.Keyword != old.Keyword {
		t.Errorf("%+v", saved)
	}
	// The server refuses the keyword, which the user hears.
	if err := c.setLabels(ctx, inbox, uids, []string{old.Keyword}, nil); err == nil {
		t.Error("a label nobody keeps")
	}
}

// The label is gone even when the server cannot be asked to clean up.
func TestLabelDeletedWithoutServer(t *testing.T) {
	c, server := signIn(t)
	label := must(c.saveLabel(t.Context(), model.Label{Name: "Longe"}))(t)
	server.Shutdown()
	if err := c.deleteLabel(t.Context(), label.ID); !apperr.IsConnection(err) {
		t.Errorf("%v", err)
	}
	if left := must(c.Store().Labels(alice))(t); len(left) != 0 {
		t.Errorf("%+v", left)
	}
}

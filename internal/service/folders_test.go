package service

import (
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/testserver"
)

func mailPaths(folders []model.Folder) []string {
	var paths []string
	for i := range folders {
		paths = append(paths, folders[i].Path)
	}
	return paths
}

func TestFolders(t *testing.T) {
	c, _ := signIn(t)
	folders := must(c.listFolders(t.Context(), true))(t)
	list := imap.FolderList{Folders: folders}
	for role, path := range map[model.FolderRole]string{
		model.RoleInbox: "INBOX", model.RoleSent: "Sent", model.RoleTrash: "Trash", model.RoleDrafts: "Drafts",
	} {
		if f, _ := list.ByRole(role); f.Path != path {
			t.Errorf("%s is %q, want %q", role, f.Path, path)
		}
	}
	i := slices.IndexFunc(folders, func(f model.Folder) bool { return f.DisplayPath == "Projetos/Relatórios" })
	if i < 0 || folders[i].Depth != 1 {
		t.Errorf("no Projetos/Relatórios below another folder: %q", mailPaths(folders))
	}
	if in, _ := list.Get("INBOX"); in.Total < 50 || in.Unread == 0 {
		t.Errorf("the inbox has %d messages, %d unread", in.Total, in.Unread)
	}

	counts := must(c.folderCounts(t.Context(), []string{"INBOX", "Nowhere", "Sent"}))(t)
	if len(counts) != 2 || counts[0].Path != "INBOX" || counts[1].Path != "Sent" {
		t.Errorf("counts %+v", counts)
	}
	if q := must(c.quota(t.Context()))(t); q == nil || q.Limit == 0 {
		t.Errorf("quota %+v", q)
	}
}

func TestFolderManagement(t *testing.T) {
	c, _ := signIn(t)
	ctx := t.Context()
	path := must(c.createFolder(ctx, nil, " Notas fiscais "))(t)
	child := must(c.createFolder(ctx, &path, "2026"))(t)
	if path != "Notas fiscais" || child != "Notas fiscais/2026" {
		t.Fatalf("made %q and %q", path, child)
	}
	if got := must(c.renameFolder(ctx, path, "Notas fiscais", nil))(t); got != path {
		t.Errorf("renamed to the same name: %q", got)
	}
	renamed := must(c.renameFolder(ctx, path, "Faturas", nil))(t)
	if got := mailPaths(must(c.listFolders(ctx, false))(t)); !slices.Contains(got, "Faturas/2026") || slices.Contains(got, path) {
		t.Errorf("the folder in it did not follow the rename: %q", got)
	}
	// Into another folder, and back to the top.
	inside := must(c.renameFolder(ctx, renamed, "Faturas", new("Projetos")))(t)
	if inside != "Projetos/Faturas" {
		t.Errorf("moved to %q", inside)
	}
	if got := must(c.renameFolder(ctx, inside, "Notas", nil))(t); got != "Projetos/Notas" {
		t.Errorf("a rename moved it to %q", got)
	}
	top := must(c.renameFolder(ctx, "Projetos/Notas", "Notas", new("")))(t)
	if top != "Notas" {
		t.Errorf("moved to the top: %q", top)
	}

	for name, err := range map[string]error{
		"A folder with this name already exists.": errorOf(c.createFolder(ctx, nil, "Projetos")),
		"Enter a folder name.":                    errorOf(c.createFolder(ctx, nil, " ")),
		`Folder names cannot contain "/".`:        errorOf(c.createFolder(ctx, nil, "a/b")),
		"The inbox cannot be renamed.":            errorOf(c.renameFolder(ctx, "INBOX", "x", nil)),
		"The inbox cannot be deleted.":            c.deleteFolder(ctx, "INBOX"),
		"A folder cannot be moved into itself.":   errorOf(c.renameFolder(ctx, "Notas", "x", new("Notas/2026"))),
	} {
		wantError(t, err, apperr.Invalid, name)
	}
	wantError(t, errorOf(c.renameFolder(ctx, "Notas", "Notas", new("Notas"))), apperr.Invalid, "into itself")
	wantError(t, errorOf(c.renameFolder(ctx, "Notas", "Projetos", nil)), apperr.Invalid, "already exists")
	wantError(t, errorOf(c.renameFolder(ctx, "Nowhere", "x", nil)), apperr.NotFound, "The folder does not exist.")
	wantError(t, c.deleteFolder(ctx, "Nowhere"), apperr.NotFound, "The folder does not exist.")

	if err := c.deleteFolder(ctx, top); err != nil {
		t.Fatal(describe(err))
	}
	for _, p := range mailPaths(must(c.listFolders(ctx, false))(t)) {
		if strings.HasPrefix(p, top) {
			t.Errorf("%q is still there", p)
		}
	}
}

// errorOf is the error of a call that also returns something.
func errorOf[T any](_ T, err error) error { return err }

// A list asked for before a folder was made, which arrives after it.
func TestFolderListFromBeforeAChange(t *testing.T) {
	c, _ := signIn(t)
	keep := c.folders.asking()
	old := must(c.askFolders(t.Context(), false))(t)
	path := must(c.createFolder(t.Context(), nil, "Notas"))(t)
	keep(old)
	if _, err := c.renameFolder(t.Context(), path, "Faturas", nil); err != nil {
		t.Error(describe(err))
	}
}

func TestSubscribe(t *testing.T) {
	c, _ := signIn(t)
	subscribed := func() bool {
		list := must(c.folderList(t.Context()))(t)
		f, _ := list.Get("Projetos")
		return f.Subscribed
	}
	was := subscribed()
	if err := c.subscribeFolder(t.Context(), "Projetos", !was); err != nil {
		t.Fatal(err)
	}
	if subscribed() == was {
		t.Error("nothing changed")
	}
}

func TestEmptyFolderAndMarkRead(t *testing.T) {
	for name, change := range map[string]func(*Options){"without a copy": func(*Options) {}, "with one": withCopy("")} {
		t.Run(name, func(t *testing.T) {
			c, _ := signIn(t, change)
			events, stop := c.Subscribe()
			defer stop()
			if err := c.markFolderRead(t.Context(), "INBOX"); err != nil {
				t.Fatal(err)
			}
			unread := listQuery{folder: "INBOX", limit: 10, sort: model.DefaultSort(), filter: &model.Filter{Unread: true}}
			if page := must(c.list(t.Context(), unread))(t); page.Total != 0 {
				t.Errorf("%d are unread", page.Total)
			}
			if page := mailPage(t, c, "Projetos", 10); page.Total == 0 {
				t.Fatal("nothing to delete")
			}
			if err := c.emptyFolder(t.Context(), "Projetos"); err != nil {
				t.Fatal(err)
			}
			waitEvent(t, events, func(e model.EventFolderChanged) bool { return e.Folder == "Projetos" })
			if page := mailPage(t, c, "Projetos", 10); page.Total != 0 || len(page.Items) != 0 {
				t.Errorf("%d left", page.Total)
			}
		})
	}
}

// Bob has none of the special folders.
func TestEnsureRole(t *testing.T) {
	c := open(t, options(t, startServer(t, func(c *testserver.Config) { c.SeedDemoData = false }), bob))
	for role, want := range map[model.FolderRole]string{
		model.RoleInbox: "INBOX", model.RoleSnoozed: "Snoozed", model.RoleArchive: "Archive",
	} {
		before := folderNames(t, c)
		if got := must(c.ensureRole(t.Context(), role))(t); got != want {
			t.Errorf("%s is %q", role, got)
		}
		if after := folderNames(t, c); !slices.Contains(after, want) {
			t.Errorf("%q became %q", before, after)
		}
		if got := must(c.ensureRole(t.Context(), role))(t); got != want {
			t.Errorf("then %s is %q", role, got)
		}
	}
}

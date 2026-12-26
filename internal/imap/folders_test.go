package imap

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/utf7"
)

// outline is a folder list in one line per folder: indented by its depth,
// what is shown, the role and the counters.
func outline(folders []model.Folder) string {
	var out strings.Builder
	for _, f := range folders {
		fmt.Fprintf(&out, "%s%s", strings.Repeat("  ", f.Depth), f.DisplayPath)
		if f.Role != "" {
			fmt.Fprintf(&out, " [%s]", f.Role)
		}
		if f.Total > 0 {
			fmt.Fprintf(&out, " %d/%d", f.Unread, f.Total)
		}
		if !f.Selectable {
			out.WriteString(" noselect")
		}
		if !f.CanHaveChildren {
			out.WriteString(" noinferiors")
		}
		if f.Subscribed {
			out.WriteString(" *")
		}
		out.WriteString("\n")
	}
	return out.String()
}

func TestTreeStripsTheInboxPrefixAndFindsRoles(t *testing.T) {
	var raw []listData
	for _, path := range []string{"INBOX", "INBOX.Sent", "INBOX.Lixeira", "INBOX.Projetos", "INBOX.Projetos.Relat&APM-rios"} {
		raw = append(raw, listData{delimiter: ".", path: path})
	}
	folders := buildTree(raw, "INBOX.", ".", nil, nil)
	want := `INBOX [inbox] *
Sent [sent]
Lixeira [trash]
Projetos
  Projetos.Relatórios
`
	if got := outline(folders); got != want {
		t.Errorf("got\n%s", got)
	}
	if p := folders[4].Parent; p == nil || *p != "INBOX.Projetos" || folders[4].Name != "Relatórios" {
		t.Errorf("%+v", folders[4])
	}
}

func TestRolesByVietnameseNames(t *testing.T) {
	var raw []listData
	for _, path := range []string{"INBOX", "Mục đã Gửi", "Thư nháp", "Thùng rác", "Thư rác", "LƯU TRỮ", "Dự án"} {
		raw = append(raw, listData{delimiter: "/", path: utf7.Encode(path)})
	}
	want := `INBOX [inbox] *
Thư nháp [drafts]
Mục đã Gửi [sent]
LƯU TRỮ [archive]
Thư rác [junk]
Thùng rác [trash]
Dự án
`
	if got := outline(buildTree(raw, "", "/", nil, nil)); got != want {
		t.Errorf("got\n%s", got)
	}
}

func TestListFolders(t *testing.T) {
	cases := []struct {
		name, caps string
		counts     bool
		transcript string
		delimiter  string
		prefix     string
		want       string
	}{
		{"Dovecot", "SPECIAL-USE LIST-EXTENDED LIST-STATUS", true, `
			C: A0001 LIST "" "*" RETURN (SUBSCRIBED SPECIAL-USE STATUS (MESSAGES UNSEEN))
			S: * LIST (\HasNoChildren \Subscribed \Trash) "/" Trash
			S: * STATUS Trash (MESSAGES 3 UNSEEN 1)
			S: * LIST (\HasNoChildren \Subscribed \Sent) "/" "Sent Messages"
			S: * STATUS "Sent Messages" (MESSAGES 9 UNSEEN 0)
			S: * LIST (\HasNoChildren) "/" Sent
			S: * LIST (\NonExistent \HasChildren) "/" Lists
			S: * LIST (\HasNoChildren \Subscribed) "/" Lists/go
			S: * LIST (\HasNoChildren \Subscribed) "/" INBOX
			S: * STATUS INBOX (MESSAGES 172 UNSEEN 12)
			S: A0001 OK List completed (0.003 + 0.000 + 0.002 secs).
		`, "/", "", `INBOX [inbox] 12/172 *
Sent Messages [sent] 0/9 *
Trash [trash] 1/3 *
Lists/go *
Sent
`},
		{"Gmail", "SPECIAL-USE", false, `
			C: A0001 LIST "" "*"
			S: * LIST (\HasNoChildren) "/" "INBOX"
			S: * LIST (\HasChildren \Noselect) "/" "[Gmail]"
			S: * LIST (\All \HasNoChildren) "/" "[Gmail]/All Mail"
			S: * LIST (\Drafts \HasNoChildren) "/" "[Gmail]/Drafts"
			S: * LIST (\HasNoChildren \Sent) "/" "[Gmail]/Sent Mail"
			S: * LIST (\HasNoChildren \Junk) "/" "[Gmail]/Spam"
			S: * LIST (\Flagged \HasNoChildren) "/" "[Gmail]/Starred"
			S: * LIST (\HasNoChildren \Trash) "/" "[Gmail]/Trash"
			S: A0001 OK Success
			C: A0002 LSUB "" "*"
			S: * LSUB (\HasNoChildren) "/" "INBOX"
			S: * LSUB (\HasNoChildren \Trash) "/" "[Gmail]/Trash"
			S: A0002 OK Success
		`, "/", "", `INBOX [inbox] *
[Gmail] noselect
  [Gmail]/Drafts [drafts]
  [Gmail]/Sent Mail [sent]
  [Gmail]/Spam [junk]
  [Gmail]/Trash [trash] *
  [Gmail]/All Mail
  [Gmail]/Starred
`},
		{"Courier, with the counters asked one by one", "CHILDREN", true, `
			C: A0001 LIST "" "*"
			S: * LIST (\Unmarked \HasChildren) "." "INBOX"
			S: * LIST (\HasNoChildren) "." "INBOX.Rascunhos"
			S: * LIST (\Noselect \HasNoChildren) "." "INBOX.Velho"
			S: * LIST (\Marked \NoInferiors) "." "INBOX.Itens Enviados"
			S: * LIST (\HasNoChildren) "." "INBOX.Trash"
			S: A0001 OK LIST completed
			C: A0002 LSUB "" "*"
			S: A0002 NO LSUB is not available
			C: A0003 STATUS "INBOX" (MESSAGES UNSEEN)
			S: * STATUS "INBOX" (MESSAGES 4 UNSEEN 2)
			S: A0003 OK STATUS Completed.
			C: A0004 STATUS "INBOX.Rascunhos" (MESSAGES UNSEEN)
			S: A0004 NO not this one
			C: A0005 STATUS "INBOX.Itens Enviados" (MESSAGES UNSEEN)
			S: * STATUS "INBOX.Itens Enviados" (MESSAGES 7 UNSEEN 0)
			S: A0005 OK STATUS Completed.
			C: A0006 STATUS "INBOX.Trash" (MESSAGES UNSEEN)
			S: A0006 OK STATUS Completed.
		`, ".", "INBOX.", `INBOX [inbox] 2/4 *
Rascunhos [drafts]
Itens Enviados [sent] 0/7 noinferiors
Trash [trash]
Velho noselect
`},
		{"a server that says little", "", false, `
			C: A0001 LIST "" "*"
			S: * LIST () NIL Junk E-mail
			S: * LIST () NIL ""
			S: * LIST () NIL Junk E-mail
			S: A0001 OK
			C: A0002 LSUB "" "*"
			S: A0002 OK
		`, "", "", `INBOX [inbox] *
Junk E-mail [junk]
`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := script(t, c.caps, c.transcript).ListFolders(t.Context(), c.counts)
			if err != nil {
				t.Fatal(err)
			}
			if out := outline(got.Folders); out != c.want {
				t.Errorf("got\n%s\nwant\n%s", out, c.want)
			}
			if got.Delimiter != c.delimiter || got.Prefix != c.prefix {
				t.Errorf("delimiter %q, prefix %q", got.Delimiter, got.Prefix)
			}
		})
	}
}

func TestListFoldersRefused(t *testing.T) {
	c := script(t, "", `
		C: A0001 LIST "" "*"
		S: A0001 NO not now
		C: A0002 LIST "" "*"
		S: A0002 OK
		C: A0003 LSUB "" "*"
		close
	`)
	_, err := c.ListFolders(t.Context(), false)
	wantError(t, err, apperr.Server, "The server refused the operation.", "not now")
	// A connection lost in the middle is no list with holes.
	_, err = c.ListFolders(t.Context(), true)
	wantError(t, err, apperr.Network, "The server closed the connection.", "")
}

func TestTreeOrder(t *testing.T) {
	list := func(path string, attrs ...string) listData { return listData{attrs: attrs, delimiter: "/", path: path} }
	raw := []listData{
		list("zeta"), list("Alfa"), list("Alfa/b"), list("Alfa/A"), list("orphan/child"), list("Alfa/A/deep"),
		// By name, the least deep one; a server's own choice wins.
		list("Old/Trash"), list("Lixeira"), list("Spam"), list("Junk mail", `\JUNK`), list("Adiados"), list("Archive", `\NOSELECT`),
		list("INBOX/Drafts"), list("INBOX"), list("/odd//name/"),
	}
	want := `INBOX [inbox] *
  INBOX/Drafts [drafts]
Junk mail [junk]
Lixeira [trash]
Adiados [snoozed]
Alfa
  Alfa/A
    Alfa/A/deep
  Alfa/b
Archive noselect
orphan/child
odd/name
Spam
Old/Trash
zeta
`
	got := buildTree(raw, "", "/", nil, nil)
	if out := outline(got); out != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	for _, f := range got {
		if f.Path == "orphan/child" && (f.Parent != nil || f.Name != "child") {
			t.Errorf("%+v", f)
		}
	}
}

func TestFolderList(t *testing.T) {
	l := &FolderList{Folders: []model.Folder{{Path: "a", Role: model.RoleSent}, {Path: "b"}}}
	if f, ok := l.ByRole(model.RoleSent); !ok || f.Path != "a" {
		t.Error("ByRole")
	}
	if _, ok := l.ByRole(model.RoleTrash); ok {
		t.Error("ByRole finds what is not there")
	}
	if f, ok := l.Get("b"); !ok || f.Path != "b" {
		t.Error("Get")
	}
	if _, ok := l.Get("c"); ok {
		t.Error("Get finds what is not there")
	}
}

func TestChildPath(t *testing.T) {
	courier := &FolderList{Delimiter: ".", Prefix: "INBOX."}
	for _, c := range []struct {
		list         *FolderList
		parent, name string
		want, error  string
	}{
		{courier, "", " Relatórios ", "INBOX.Relat&APM-rios", ""},
		{courier, "INBOX.Projetos", "2026", "INBOX.Projetos.2026", ""},
		{courier, "", "a.b", "", `Folder names cannot contain ".".`},
		{courier, "", "  ", "", "Enter a folder name."},
		{&FolderList{}, "a", "b", "a/b", ""},
		{&FolderList{}, "", "b/c", "", `Folder names cannot contain "/".`},
	} {
		got, err := ChildPath(c.list, c.parent, c.name)
		if got != c.want || c.error == "" && err != nil || c.error != "" && (!apperr.Is(err, apperr.Invalid) || err.Error() != c.error) {
			t.Errorf("%q in %q: %q, %v", c.name, c.parent, got, err)
		}
	}
}

func TestCounts(t *testing.T) {
	c := script(t, "", `
		C: A0001 NOOP
		S: * 5 EXISTS
		S: A0001 OK
		C: A0002 STATUS "INBOX" (MESSAGES UNSEEN)
		S: * STATUS INBOX (UNSEEN 2 MESSAGES 5)
		S: A0002 OK
		C: A0003 STATUS "gone" (MESSAGES UNSEEN)
		S: A0003 NO no such folder
		C: A0004 STATUS "b" (MESSAGES UNSEEN)
		S: * STATUS "b" (MESSAGES 1 UNSEEN 1)
		S: A0004 OK
		C: A0005 STATUS "c" (MESSAGES UNSEEN)
		S: A0005 OK
		C: A0006 STATUS "a" (MESSAGES UNSEEN)
		close
	`).inbox(3)
	ctx := t.Context()
	got, err := c.Counts(ctx, []string{"INBOX", "gone", "b"})
	want := []model.FolderCount{{Path: "INBOX", Total: 5, Unread: 2}, {Path: "b", Total: 1, Unread: 1}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
	_, err = c.StatusCounts(ctx, "c")
	wantError(t, err, apperr.Server, "The server did not report the folder status.", "")
	_, err = c.Counts(ctx, []string{"a", "b"})
	wantError(t, err, apperr.Network, "The server closed the connection.", "")
}

func TestManageFolders(t *testing.T) {
	c := script(t, "UNSELECT", `
		C: A0001 CREATE "a \"b\""
		S: A0001 OK
		C: A0002 SUBSCRIBE "a \"b\""
		S: A0002 NO no subscriptions
		C: A0003 UNSELECT
		S: A0003 OK
		C: A0004 RENAME "INBOX" "old"
		S: A0004 OK
		C: A0005 UNSUBSCRIBE "INBOX"
		S: A0005 NO
		C: A0006 SUBSCRIBE "old"
		S: A0006 OK
		C: A0007 UNSUBSCRIBE "old"
		S: A0007 NO not subscribed
		C: A0008 DELETE "old"
		S: A0008 NO Mailbox has children
		C: A0009 SUBSCRIBE "x"
		S: A0009 OK
		C: A0010 UNSUBSCRIBE "x"
		S: A0010 BAD what
	`).inbox(3)
	ctx := t.Context()
	if err := c.CreateFolder(ctx, `a "b"`); err != nil {
		t.Error(err)
	}
	if err := c.RenameFolder(ctx, "INBOX", "old"); err != nil || c.IsSelected("INBOX") {
		t.Error(err)
	}
	wantError(t, c.DeleteFolder(ctx, "old"), apperr.Server, "The server refused the operation.", "Mailbox has children")
	if err := c.SetSubscribed(ctx, "x", true); err != nil {
		t.Error(err)
	}
	wantError(t, c.SetSubscribed(ctx, "x", false), apperr.Server, "The server rejected the command.", "what")

	// Without UNSELECT.
	c = script(t, "", `
		C: A0001 EXAMINE INBOX
		S: * 3 EXISTS
		S: A0001 OK
		C: A0002 UNSUBSCRIBE "x"
		S: A0002 OK
		C: A0003 DELETE "x"
		S: A0003 OK
	`)
	c.selected = &Selected{Path: "x"}
	if err := c.DeleteFolder(ctx, "x"); err != nil || c.selected != nil {
		t.Error(err)
	}
}

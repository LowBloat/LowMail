package imap

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/utf7"
)

// FolderList is the folders of an account, in the order they are shown.
type FolderList struct {
	Folders []model.Folder
	// Delimiter is empty when the server has no hierarchy.
	Delimiter string
	// Prefix is the personal namespace, such as "INBOX." on Courier-style
	// servers.
	Prefix string
}

// ByRole is the folder with a special use.
func (l *FolderList) ByRole(role model.FolderRole) (model.Folder, bool) {
	return l.find(func(f *model.Folder) bool { return f.Role == role })
}

// Get is the folder with a path.
func (l *FolderList) Get(path string) (model.Folder, bool) {
	return l.find(func(f *model.Folder) bool { return f.Path == path })
}

func (l *FolderList) find(match func(*model.Folder) bool) (model.Folder, bool) {
	for i := range l.Folders {
		if match(&l.Folders[i]) {
			return l.Folders[i], true
		}
	}
	return model.Folder{}, false
}

// ListFolders lists the account's folders, with the number of messages in
// each when counts.
func (c *Conn) ListFolders(ctx context.Context, counts bool) (*FolderList, error) {
	command := `LIST "" "*"`
	countsInList := counts && c.caps.Has("LIST-STATUS")
	extended := true
	switch {
	case countsInList:
		command += " RETURN (SUBSCRIBED SPECIAL-USE STATUS (MESSAGES UNSEEN))"
	case c.caps.Has("SPECIAL-USE") && c.caps.Has("LIST-EXTENDED"):
		command += " RETURN (SUBSCRIBED SPECIAL-USE)"
	default:
		extended = false
	}
	var raw []listData
	listed := map[string]bool{}
	subscribed := map[string]bool{}
	numbers := map[string]folderData{}
	err := c.run(ctx, command, func(r response) {
		switch d := r.(type) {
		case listData:
			if d.path == "" || listed[d.path] {
				return
			}
			listed[d.path] = true
			raw = append(raw, d)
			if extended && slices.Contains(d.attrs, `\SUBSCRIBED`) {
				subscribed[d.path] = true
			}
		case folderData:
			numbers[d.path] = d
		}
	})
	if err != nil {
		return nil, err
	}
	if !extended {
		err := c.run(ctx, `LSUB "" "*"`, func(r response) {
			if d, ok := r.(listData); ok {
				subscribed[d.path] = true
			}
		})
		if err := ignoreRefusal(err); err != nil {
			return nil, err
		}
	}
	if !listed["INBOX"] {
		raw = append(raw, listData{path: "INBOX"})
	}
	if counts && !countsInList {
		for _, f := range raw {
			if slices.Contains(f.attrs, `\NOSELECT`) || slices.Contains(f.attrs, `\NONEXISTENT`) {
				continue
			}
			d, err := c.status(ctx, f.path)
			if err == nil {
				numbers[f.path] = d
			} else if err := ignoreRefusal(err); err != nil {
				return nil, err
			}
		}
	}
	list := &FolderList{}
	for _, f := range raw {
		if list.Delimiter = f.delimiter; list.Delimiter != "" {
			break
		}
	}
	list.Prefix = personalPrefix(raw, list.Delimiter)
	list.Folders = buildTree(raw, list.Prefix, list.Delimiter, subscribed, numbers)
	return list, nil
}

// StatusCounts are the messages and the unread ones of a folder.
func (c *Conn) StatusCounts(ctx context.Context, path string) (model.FolderCount, error) {
	d, err := c.status(ctx, path)
	return model.FolderCount{Path: path, Total: d.messages, Unread: d.unseen}, err
}

func (c *Conn) status(ctx context.Context, path string) (folderData, error) {
	// Dovecot answers STATUS on the selected folder from this session's
	// view, which misses what other connections added until a NOOP.
	if c.IsSelected(path) {
		if err := c.Noop(ctx); err != nil {
			return folderData{}, err
		}
	}
	var answer *folderData
	err := c.run(ctx, "STATUS "+Quote(path)+" (MESSAGES UNSEEN)", func(r response) {
		if d, ok := r.(folderData); ok {
			answer = &d
		}
	})
	if err != nil {
		return folderData{}, err
	}
	if answer == nil {
		return folderData{}, apperr.NewServer("The server did not report the folder status.")
	}
	return *answer, nil
}

// Counts is StatusCounts for several folders, without those the server
// refuses to count.
func (c *Conn) Counts(ctx context.Context, paths []string) ([]model.FolderCount, error) {
	out := make([]model.FolderCount, 0, len(paths))
	for _, path := range paths {
		count, err := c.StatusCounts(ctx, path)
		if err == nil {
			out = append(out, count)
		} else if err := ignoreRefusal(err); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// CreateFolder creates a folder and subscribes to it.
func (c *Conn) CreateFolder(ctx context.Context, path string) error {
	if err := c.manage(ctx, "CREATE", path); err != nil {
		return err
	}
	_ = c.manage(ctx, "SUBSCRIBE", path)
	return nil
}

// RenameFolder renames a folder and moves the subscription along.
func (c *Conn) RenameFolder(ctx context.Context, from, to string) error {
	if c.IsSelected(from) {
		if err := c.unselect(ctx); err != nil {
			return err
		}
	}
	if err := c.manage(ctx, "RENAME", from, to); err != nil {
		return err
	}
	_ = c.manage(ctx, "UNSUBSCRIBE", from)
	_ = c.manage(ctx, "SUBSCRIBE", to)
	return nil
}

// DeleteFolder deletes a folder and its subscription.
func (c *Conn) DeleteFolder(ctx context.Context, path string) error {
	if c.IsSelected(path) {
		if err := c.unselect(ctx); err != nil {
			return err
		}
	}
	if err := ignoreRefusal(c.manage(ctx, "UNSUBSCRIBE", path)); err != nil {
		return err
	}
	return c.manage(ctx, "DELETE", path)
}

// SetSubscribed subscribes to a folder or takes the subscription back.
func (c *Conn) SetSubscribed(ctx context.Context, path string, subscribed bool) error {
	if subscribed {
		return c.manage(ctx, "SUBSCRIBE", path)
	}
	return c.manage(ctx, "UNSUBSCRIBE", path)
}

// manage runs a command whose arguments are folder names.
func (c *Conn) manage(ctx context.Context, command string, paths ...string) error {
	for _, path := range paths {
		command += " " + Quote(path)
	}
	done, err := c.exec(ctx, command, nil)
	switch {
	case err != nil:
		return err
	case done.word == "bad":
		return rejected(done)
	case done.word != "ok":
		return refused(done)
	}
	return nil
}

// personalPrefix is "INBOX." when every other folder lives under INBOX, as
// on Courier and cPanel servers (their personal namespace). Such folders are
// shown at the top level, like the other clients do.
func personalPrefix(raw []listData, delimiter string) string {
	if delimiter == "" {
		return ""
	}
	prefix := "INBOX" + delimiter
	others := false
	for _, f := range raw {
		if f.path == "INBOX" {
			continue
		}
		if !strings.HasPrefix(f.path, prefix) {
			return ""
		}
		others = true
	}
	if !others {
		return ""
	}
	return prefix
}

// roleNames are well-known names for servers without SPECIAL-USE, in English,
// Portuguese and Vietnamese.
var roleNames = map[string]model.FolderRole{
	"sent": model.RoleSent, "sent items": model.RoleSent, "sent messages": model.RoleSent, "sent mail": model.RoleSent,
	"enviados": model.RoleSent, "itens enviados": model.RoleSent, "enviadas": model.RoleSent, "mensagens enviadas": model.RoleSent,
	"đã gửi": model.RoleSent, "thư đã gửi": model.RoleSent, "mục đã gửi": model.RoleSent,

	"drafts": model.RoleDrafts, "draft": model.RoleDrafts, "rascunhos": model.RoleDrafts, "rascunho": model.RoleDrafts,
	"thư nháp": model.RoleDrafts, "bản nháp": model.RoleDrafts, "nháp": model.RoleDrafts,

	"trash": model.RoleTrash, "deleted items": model.RoleTrash, "deleted messages": model.RoleTrash, "bin": model.RoleTrash,
	"lixeira": model.RoleTrash, "itens excluídos": model.RoleTrash, "itens excluidos": model.RoleTrash,
	"excluídos": model.RoleTrash, "excluidos": model.RoleTrash,
	"thùng rác": model.RoleTrash, "mục đã xóa": model.RoleTrash, "mục đã xoá": model.RoleTrash,
	"các mục đã xóa": model.RoleTrash, "thư đã xóa": model.RoleTrash, "thư đã xoá": model.RoleTrash,

	"junk": model.RoleJunk, "spam": model.RoleJunk, "junk e-mail": model.RoleJunk, "junk email": model.RoleJunk,
	"lixo eletrônico": model.RoleJunk, "lixo eletronico": model.RoleJunk, "bulk mail": model.RoleJunk,
	"thư rác": model.RoleJunk, "email rác": model.RoleJunk,

	"archive": model.RoleArchive, "archives": model.RoleArchive, "arquivo": model.RoleArchive, "arquivos": model.RoleArchive,
	"arquivados": model.RoleArchive, "lưu trữ": model.RoleArchive, "thư lưu trữ": model.RoleArchive,

	"snoozed": model.RoleSnoozed, "snooze": model.RoleSnoozed, "adiados": model.RoleSnoozed, "adiadas": model.RoleSnoozed,
}

func roleByName(name string) model.FolderRole {
	return roleNames[strings.ToLower(strings.TrimSpace(name))]
}

// roleOf is the special use the server gives a folder (RFC 6154).
func roleOf(f listData) model.FolderRole {
	if f.path == "INBOX" {
		return model.RoleInbox
	}
	role := model.RoleNone
	for _, attr := range f.attrs {
		switch attr {
		case `\SENT`:
			role = model.RoleSent
		case `\DRAFTS`:
			role = model.RoleDrafts
		case `\TRASH`:
			role = model.RoleTrash
		case `\JUNK`:
			role = model.RoleJunk
		case `\ARCHIVE`:
			role = model.RoleArchive
		}
	}
	return role
}

// roleOrder is the order special folders are shown in, before the others.
var roleOrder = []model.FolderRole{
	model.RoleInbox, model.RoleDrafts, model.RoleSent, model.RoleArchive, model.RoleJunk, model.RoleTrash, model.RoleSnoozed, model.RoleNone,
}

// buildTree makes the folders to show from those the server listed, each
// once: parents before their children, special ones first, then by name.
func buildTree(raw []listData, prefix, delimiter string, subscribed map[string]bool, numbers map[string]folderData) []model.Folder {
	if delimiter == "" {
		delimiter = "/"
	}
	listed := make(map[string]bool, len(raw))
	for _, f := range raw {
		listed[f.path] = true
	}
	folders := make([]model.Folder, 0, len(raw))
	for _, f := range raw {
		if !slices.Contains(f.attrs, `\NONEXISTENT`) {
			folder := makeFolder(f, prefix, delimiter, listed)
			folder.Subscribed = f.path == "INBOX" || subscribed[f.path]
			folder.Total, folder.Unread = numbers[f.path].messages, numbers[f.path].unseen
			folders = append(folders, folder)
		}
	}
	nameRoles(folders)

	shown := make(map[string]bool, len(folders))
	for _, f := range folders {
		shown[f.Path] = true
	}
	children := map[string][]model.Folder{}
	for _, f := range folders {
		// A folder whose parent is not shown goes to the top level, whose
		// "parent" has no name.
		parent := ""
		if f.Parent != nil && shown[*f.Parent] {
			parent = *f.Parent
		} else {
			f.Parent = nil
		}
		children[parent] = append(children[parent], f)
	}
	out := make([]model.Folder, 0, len(folders))
	var add func(parent string, depth int)
	add = func(parent string, depth int) {
		list := children[parent]
		slices.SortStableFunc(list, func(a, b model.Folder) int {
			return cmp.Or(
				cmp.Compare(slices.Index(roleOrder, a.Role), slices.Index(roleOrder, b.Role)),
				strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			)
		})
		for _, f := range list {
			f.Depth = depth
			out = append(out, f)
			add(f.Path, depth+1)
		}
	}
	add("", 0)
	return out
}

// makeFolder splits a path into what is shown. listed has every path the
// server named.
func makeFolder(f listData, prefix, delimiter string, listed map[string]bool) model.Folder {
	// Without the personal prefix: INBOX.Sent reads Sent.
	visible := f.path
	if f.path != "INBOX" {
		visible = strings.TrimPrefix(visible, prefix)
	}
	segments := slices.DeleteFunc(strings.Split(visible, delimiter), func(s string) bool { return s == "" })
	decoded := make([]string, len(segments))
	for i, s := range segments {
		decoded[i] = utf7.Decode(s)
	}
	folder := model.Folder{
		Path:            f.path,
		DisplayPath:     strings.Join(decoded, delimiter),
		Role:            roleOf(f),
		Selectable:      !slices.Contains(f.attrs, `\NOSELECT`),
		CanHaveChildren: !slices.Contains(f.attrs, `\NOINFERIORS`),
	}
	if len(decoded) > 0 {
		folder.Name = decoded[len(decoded)-1]
	}
	if f.path == "INBOX" {
		folder.Name = "INBOX"
	}
	if f.delimiter != "" {
		folder.Delimiter = &f.delimiter
	}
	if len(segments) > 1 {
		parent := strings.Join(segments[:len(segments)-1], delimiter)
		if listed[prefix+parent] {
			parent = prefix + parent
		}
		folder.Parent = &parent
		folder.Depth = len(segments) - 1
	}
	return folder
}

// nameRoles gives the roles the server gave to no folder by the names of the
// folders, the least deep first.
func nameRoles(folders []model.Folder) {
	for _, role := range roleOrder[1 : len(roleOrder)-1] {
		if slices.ContainsFunc(folders, func(f model.Folder) bool { return f.Role == role }) {
			continue
		}
		var best *model.Folder
		for i := range folders {
			f := &folders[i]
			if f.Role == model.RoleNone && f.Selectable && roleByName(f.Name) == role && (best == nil || f.Depth < best.Depth) {
				best = f
			}
		}
		if best != nil {
			best.Role = role
		}
	}
}

// ChildPath is the server's path for a new folder with a name, as shown,
// under parent ("" for the top level).
func ChildPath(list *FolderList, parent, name string) (string, error) {
	name = strings.TrimSpace(name)
	delimiter := list.Delimiter
	if delimiter == "" {
		delimiter = "/"
	}
	switch {
	case name == "":
		return "", apperr.NewInvalid("Enter a folder name.")
	case strings.Contains(name, delimiter):
		return "", apperr.NewInvalid(`Folder names cannot contain "` + delimiter + `".`)
	case parent != "":
		return parent + delimiter + utf7.Encode(name), nil
	}
	return list.Prefix + utf7.Encode(name), nil
}

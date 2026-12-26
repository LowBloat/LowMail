package service

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
)

// lastFolders is the folder list as last seen. The zero value is ready to use.
type lastFolders struct {
	mu   sync.Mutex
	list *imap.FolderList
	// changes counts the changes made to the folders here.
	changes int
}

// Load returns the list, which is shared and must not be changed; nil when it
// is not known.
func (l *lastFolders) Load() *imap.FolderList {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.list
}

// Store keeps list. Whoever changes a folder on the server stores nil.
func (l *lastFolders) Store(list *imap.FolderList) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = list
	if list == nil {
		l.changes++
	}
}

// asking is for a list that is about to be asked for: keep stores it, unless
// a folder changed meanwhile, which the answer may not know about.
func (l *lastFolders) asking() (keep func(list *imap.FolderList)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	before := l.changes
	return func(list *imap.FolderList) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.changes == before {
			l.list = list
		}
	}
}

// listFolders asks for the folders, with their counters when counts is set
// (slower on servers without LIST-STATUS). It also remembers the list for
// folderList, and keeps it in the local copy, which answers when the server
// cannot be reached.
func (c *Client) listFolders(ctx context.Context, counts bool) ([]model.Folder, error) {
	keep := c.folders.asking()
	list, err := c.orCopy(ctx, func() (*imap.FolderList, error) {
		list, err := c.askFolders(ctx, counts)
		if err == nil {
			c.saveFolders(list)
		}
		return list, err
	}, c.savedFolders)
	if err != nil {
		return nil, err
	}
	keep(list)
	return list.Folders, nil
}

func (c *Client) askFolders(ctx context.Context, counts bool) (*imap.FolderList, error) {
	return c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) (*imap.FolderList, error) {
		return conn.ListFolders(ctx, counts)
	})
}

// folderList is the folder list as last seen (c.folders), else asked for,
// without counters. It is shared: it must not be changed.
func (c *Client) folderList(ctx context.Context) (*imap.FolderList, error) {
	if list := c.folders.Load(); list != nil {
		return list, nil
	}
	keep := c.folders.asking()
	list, err := c.askFolders(ctx, false)
	if err != nil {
		return nil, err
	}
	keep(list)
	return list, nil
}

// rolePath is the folder with a special use; false when there is none.
func (c *Client) rolePath(ctx context.Context, role model.FolderRole) (path string, ok bool, err error) {
	list, err := c.folderList(ctx)
	if err != nil {
		return "", false, err
	}
	folder, ok := list.ByRole(role)
	return folder.Path, ok, nil
}

// roleNames are the folders made for a special use that has none yet.
var roleNames = map[model.FolderRole]string{
	model.RoleSent:    "Sent",
	model.RoleDrafts:  "Drafts",
	model.RoleTrash:   "Trash",
	model.RoleJunk:    "Junk",
	model.RoleArchive: "Archive",
	model.RoleSnoozed: "Snoozed",
}

// ensureRole is rolePath, but creates the folder when there is none.
func (c *Client) ensureRole(ctx context.Context, role model.FolderRole) (path string, err error) {
	if path, ok, err := c.rolePath(ctx, role); ok || err != nil {
		return path, err
	}
	if role == model.RoleInbox {
		return inbox, nil
	}
	list, err := c.folderList(ctx)
	if err != nil {
		return "", err
	}
	path, err = imap.ChildPath(list, "", roleNames[role])
	if err != nil {
		return "", err
	}
	if _, exists := list.Get(path); exists {
		return path, nil
	}
	err = c.makeFolder(ctx, path)
	if apperr.Is(err, apperr.Server) {
		// Two messages sent at once both look for Sent: the other one may have
		// made it meanwhile.
		if list, _ := c.folderList(ctx); list != nil {
			if _, exists := list.Get(path); exists {
				return path, nil
			}
		}
	}
	return path, err
}

// inbox is the path of the inbox, on every server.
const inbox = "INBOX"

var errFolderExists = apperr.NewInvalid("A folder with this name already exists.")

// makeFolder creates a folder on the server.
func (c *Client) makeFolder(ctx context.Context, path string) error {
	err := c.doConn(ctx, once, func(ctx context.Context, conn *imap.Conn) error { return conn.CreateFolder(ctx, path) })
	c.folders.Store(nil)
	return err
}

// createFolder makes a folder in parent (nil or "": at the top) and returns
// its path.
func (c *Client) createFolder(ctx context.Context, parent *string, name string) (path string, err error) {
	list, err := c.folderList(ctx)
	if err != nil {
		return "", err
	}
	path, err = imap.ChildPath(list, model.Str(parent), name)
	if err != nil {
		return "", err
	}
	if _, exists := list.Get(path); exists {
		return "", errFolderExists
	}
	return path, c.makeFolder(ctx, path)
}

// existing is the folder with a path, as the list last seen has it.
func existing(list *imap.FolderList, path string) (model.Folder, error) {
	folder, ok := list.Get(path)
	if !ok {
		return folder, apperr.NewNotFound("The folder does not exist.")
	}
	return folder, nil
}

// inside is what the paths of the folders in path begin with.
func inside(list *imap.FolderList, path string) string { return path + cmp.Or(list.Delimiter, "/") }

// renameFolder renames a folder, and moves it into parent: nil leaves it
// where it is, "" moves it to the top. It returns the new path.
func (c *Client) renameFolder(ctx context.Context, path, name string, parent *string) (newPath string, err error) {
	list, err := c.folderList(ctx)
	if err != nil {
		return "", err
	}
	folder, err := existing(list, path)
	if err != nil {
		return "", err
	}
	if folder.Role == model.RoleInbox {
		return "", apperr.NewInvalid("The inbox cannot be renamed.")
	}
	if parent == nil {
		parent = folder.Parent
	}
	into := model.Str(parent)
	if into == path || strings.HasPrefix(into, inside(list, path)) {
		return "", apperr.NewInvalid("A folder cannot be moved into itself.")
	}
	newPath, err = imap.ChildPath(list, into, name)
	if err != nil || newPath == path {
		return newPath, err
	}
	if _, exists := list.Get(newPath); exists {
		return "", errFolderExists
	}
	err = c.doConn(ctx, once, func(ctx context.Context, conn *imap.Conn) error { return conn.RenameFolder(ctx, path, newPath) })
	c.folders.Store(nil)
	if err != nil {
		return "", err
	}
	c.raws.forgetFolder(path)
	c.copyForget(path, list)
	return newPath, nil
}

// deleteFolder deletes a folder and those in it.
func (c *Client) deleteFolder(ctx context.Context, path string) error {
	list, err := c.folderList(ctx)
	if err != nil {
		return err
	}
	folder, err := existing(list, path)
	if err != nil {
		return err
	}
	if folder.Role == model.RoleInbox {
		return apperr.NewInvalid("The inbox cannot be deleted.")
	}
	doomed := []string{path}
	for i := range list.Folders {
		if p := list.Folders[i].Path; strings.HasPrefix(p, inside(list, path)) {
			doomed = append(doomed, p)
		}
	}
	// The deepest first: a server may refuse a folder with others in it.
	depth := func(path string) int { return strings.Count(path, cmp.Or(list.Delimiter, "/")) }
	slices.SortStableFunc(doomed, func(a, b string) int { return cmp.Compare(depth(b), depth(a)) })
	err = c.doConn(ctx, once, func(ctx context.Context, conn *imap.Conn) error {
		for _, p := range doomed {
			if err := conn.DeleteFolder(ctx, p); err != nil {
				return err
			}
		}
		return nil
	})
	// Some may be gone even when one was refused.
	c.folders.Store(nil)
	if err != nil {
		return err
	}
	c.raws.forgetFolder(path)
	c.copyForget(path, list)
	return nil
}

func (c *Client) subscribeFolder(ctx context.Context, path string, subscribed bool) error {
	err := c.doConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) error {
		return conn.SetSubscribed(ctx, path, subscribed)
	})
	if err == nil {
		c.folders.Store(nil)
	}
	return err
}

// emptyFolder deletes every message of a folder for good.
func (c *Client) emptyFolder(ctx context.Context, path string) error {
	err := c.inFolder(ctx, once, path, func(ctx context.Context, conn *imap.Conn) error { return conn.DeleteAll(ctx) })
	if err != nil {
		return err
	}
	c.raws.forgetFolder(path)
	c.copyForget(path, nil)
	c.emit(model.EventFolderChanged{Folder: path})
	return nil
}

func (c *Client) markFolderRead(ctx context.Context, path string) error {
	return c.inFolder(ctx, twice, path, func(ctx context.Context, conn *imap.Conn) error { return conn.StoreFlagsAll(ctx, `\Seen`) })
}

// inFolder is doConn with a folder selected.
func (c *Client) inFolder(ctx context.Context, times attempts, folder string, work func(ctx context.Context, conn *imap.Conn) error) error {
	return c.doConn(ctx, times, func(ctx context.Context, conn *imap.Conn) error {
		if _, err := conn.Select(ctx, folder); err != nil {
			return err
		}
		return work(ctx, conn)
	})
}

// folderCounts are the counters of these folders; those that cannot be asked
// for are left out.
func (c *Client) folderCounts(ctx context.Context, paths []string) ([]model.FolderCount, error) {
	return c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) ([]model.FolderCount, error) {
		return conn.Counts(ctx, paths)
	})
}

// quota of the mailbox; nil when the server does not tell.
func (c *Client) quota(ctx context.Context) (*model.Quota, error) {
	return c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) (*model.Quota, error) { return conn.Quota(ctx) })
}

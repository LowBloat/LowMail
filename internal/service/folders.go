package service

import (
	"context"

	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
)

// listFolders asks for the folders, with their counters when counts is set
// (slower on servers without LIST-STATUS). It also remembers the list for
// folderList, and keeps it in the local copy, which answers when the server
// cannot be reached.
func (c *Client) listFolders(ctx context.Context, counts bool) ([]model.Folder, error) {
	return nil, errMissing
}

// folderList is the folder list as last seen (c.folders), else asked for,
// without counters. It is shared: it must not be changed. Whoever changes a
// folder on the server stores nil in c.folders.
func (c *Client) folderList(ctx context.Context) (*imap.FolderList, error) {
	return nil, errMissing
}

// rolePath is the folder with a special use; false when there is none.
func (c *Client) rolePath(ctx context.Context, role model.FolderRole) (path string, ok bool, err error) {
	return "", false, errMissing
}

// ensureRole is rolePath, but creates the folder when there is none.
func (c *Client) ensureRole(ctx context.Context, role model.FolderRole) (path string, err error) {
	return "", errMissing
}

// createFolder makes a folder in parent (nil or "": at the top) and returns
// its path.
func (c *Client) createFolder(ctx context.Context, parent *string, name string) (path string, err error) {
	return "", errMissing
}

// renameFolder renames a folder, and moves it into parent: nil leaves it
// where it is, "" moves it to the top. It returns the new path.
func (c *Client) renameFolder(ctx context.Context, path, name string, parent *string) (newPath string, err error) {
	return "", errMissing
}

func (c *Client) deleteFolder(ctx context.Context, path string) error { return errMissing }

func (c *Client) subscribeFolder(ctx context.Context, path string, subscribed bool) error {
	return errMissing
}

// emptyFolder deletes every message of a folder for good.
func (c *Client) emptyFolder(ctx context.Context, path string) error { return errMissing }

func (c *Client) markFolderRead(ctx context.Context, path string) error { return errMissing }

// folderCounts are the counters of these folders; those that cannot be asked
// for are left out.
func (c *Client) folderCounts(ctx context.Context, paths []string) ([]model.FolderCount, error) {
	return nil, errMissing
}

// quota of the mailbox; nil when the server does not tell.
func (c *Client) quota(ctx context.Context) (*model.Quota, error) { return nil, errMissing }

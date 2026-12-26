package service

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store"
)

// The local copy of the mail (package cache) in the client: folders brought
// up to date by mod-sequence (CONDSTORE and QRESYNC, RFC 7162) when the
// server offers it, summaries and bodies answered from the copy, lists and
// searches from the copy first (Cached) or when the server cannot be reached
// (Offline).
//
// The copy follows one rule: a folder's mark M (cache.FolderState.ModSeq)
// means that every change with a mod-sequence up to M is in its rows. Rows
// are written from the server only in turn (lockCopy), so a slower answer
// never overwrites a newer one after the mark moved past it. Without
// CONDSTORE there is no mark: the flags of the rows that a page shows are
// fetched again, and the full UID list of an unfiltered list removes the
// messages gone.

const (
	// offlineFor is how long requests answer from the copy without trying the
	// server after it could not be reached (the inbox watch tries meanwhile).
	offlineFor = 20 * time.Second
	// cacheKey has the user's choices in the store.
	cacheKey = "cache"
	// foldersKey has the folder list in the copy.
	foldersKey = "folders"
	// wholeFolder: above this many kept messages, the first full check of a
	// folder's flags asks for every message's at once instead of by UID.
	wholeFolder = 5000
)

// localCopy is the copy of the mail on this machine, and whether the server
// can be reached.
type localCopy struct {
	// policy is what the shell allows; nil: no copy at all.
	policy *cache.Policy
	// turn has a value in it while rows are written from the server; see
	// lockCopy.
	turn chan struct{}
	// changing is held while the copy is opened or dropped, which closed says
	// is over.
	changing sync.Mutex
	closed   bool

	mu    sync.Mutex
	cache *cache.Cache // nil: off
	// offline: the server could not be reached the last time it was asked.
	offline bool
	// offlineUntil is until when requests answer from the copy without trying
	// the server.
	offlineUntil time.Time
}

func (l *localCopy) open(policy *cache.Policy, local *cache.Cache, offline bool) {
	if policy != nil {
		p := *policy
		l.policy = &p
	}
	l.turn = make(chan struct{}, 1)
	l.cache = local
	if offline {
		l.offline, l.offlineUntil = true, time.Now().Add(offlineFor)
	}
}

// swap puts local in place and returns what was there.
func (l *localCopy) swap(local *cache.Cache) (old *cache.Cache) {
	l.mu.Lock()
	defer l.mu.Unlock()
	old, l.cache = l.cache, local
	return old
}

// savedFolders is the folder list in the copy.
type savedFolders struct {
	Folders   []model.Folder `json:"folders"`
	Delimiter *string        `json:"delimiter"`
	Prefix    string         `json:"prefix"`
}

func cacheSettings(db *store.Store, owner string) cache.Settings {
	settings, _, err := db.Value[cache.Settings](owner, cacheKey)
	keep(err)
	return settings
}

// cacheWanted reports whether the account keeps a copy: the shell allows it,
// and the user did not turn it off.
func cacheWanted(db *store.Store, owner string, policy cache.Policy) bool {
	if on := cacheSettings(db, owner).Enabled; on != nil {
		return *on
	}
	return policy.DefaultOn
}

// openCache opens the account's copy; nil, which is logged, when it fails.
func openCache(db *store.Store, owner string, policy cache.Policy) *cache.Cache {
	path := ""
	if policy.Dir != "" {
		path = cache.FileFor(policy.Dir, owner)
	}
	local, err := cache.Open(path, cacheSettings(db, owner).Limit())
	if err != nil {
		slog.Warn("the mail cache could not be opened", "error", err)
		return nil
	}
	return local
}

// keep logs an error of the copy: it never fails what the user asked.
func keep(err error) {
	if err != nil {
		slog.Warn("mail cache", "error", err)
	}
}

// hasFolders reports whether the copy has a folder list, without which it
// cannot open offline.
func hasFolders(local *cache.Cache) bool {
	_, ok := local.Value[savedFolders](foldersKey)
	return ok
}

// local is the account's copy; nil when it is off. It may be closed at any
// time, and then answers with errors.
func (c *Client) local() *cache.Cache {
	c.copy.mu.Lock()
	defer c.copy.mu.Unlock()
	return c.copy.cache
}

// offlineNow reports that the server could not be reached a moment ago:
// answer from the copy without waiting for it again.
func (c *Client) offlineNow() bool {
	c.copy.mu.Lock()
	defer c.copy.mu.Unlock()
	return c.copy.cache != nil && time.Now().Before(c.copy.offlineUntil)
}

// isOffline reports that the server could not be reached the last time it was
// asked.
func (c *Client) isOffline() bool {
	c.copy.mu.Lock()
	defer c.copy.mu.Unlock()
	return c.copy.offline
}

// setReachable records whether the server answers; the interface hears of
// every change.
func (c *Client) setReachable(reachable bool) {
	c.copy.mu.Lock()
	defer c.copy.mu.Unlock()
	if reachable {
		c.copy.offlineUntil = time.Time{}
	}
	if c.copy.offline == reachable {
		c.copy.offline = !reachable
		c.emit(model.EventConnection{Online: reachable})
	}
}

// fallsBack reports whether err means that the server cannot be reached, so
// the copy answers instead. A certificate or password problem is never hidden
// this way, and a caller that went away (ctx) says nothing about the server.
func (c *Client) fallsBack(ctx context.Context, err error) bool {
	if !apperr.Is(err, apperr.Network) || ctx.Err() != nil || c.local() == nil {
		return false
	}
	c.copy.mu.Lock()
	c.copy.offlineUntil = time.Now().Add(offlineFor)
	c.copy.mu.Unlock()
	c.setReachable(false)
	return true
}

// answered records that the server did: the account is reachable again.
func (c *Client) answered() {
	if c.local() != nil {
		c.setReachable(true)
	}
}

// orCopy asks the server, unless it was found unreachable a moment ago and
// the copy has the answer (copied returns false when not); when the server
// cannot be reached, the copy answers if it can.
func (c *Client) orCopy[T any](ctx context.Context, server func() (T, error), copied func() (T, bool)) (T, error) {
	if c.offlineNow() {
		if found, ok := copied(); ok {
			return found, nil
		}
	}
	found, err := server()
	if err == nil {
		c.answered()
		return found, nil
	}
	if c.fallsBack(ctx, err) {
		if found, ok := copied(); ok {
			return found, nil
		}
	}
	return *new(T), err
}

// lockCopy waits for the turn to write rows of the copy from the server,
// which is needed from before the folder is selected until its rows are kept.
// Take it before a connection of the pool, never on one: two calls would wait
// for each other. Nothing is held when local is nil.
func (c *Client) lockCopy(ctx context.Context, local *cache.Cache) (unlock func(), err error) {
	if local == nil {
		return func() {}, nil
	}
	select {
	case c.copy.turn <- struct{}{}:
		return func() { <-c.copy.turn }, nil
	case <-ctx.Done():
		return nil, apperr.From(ctx.Err())
	}
}

// openFolder selects folder, bringing its copy up to date when there is one.
// current: the kept flags of the folder are the server's now; when not,
// callers check those of the rows they show (rows does).
func (c *Client) openFolder(ctx context.Context, conn *imap.Conn, local *cache.Cache, folder string) (sel imap.Selected, current bool, err error) {
	return sel, false, errMissing
}

// rows are the summaries of uids, in that order, of the folder that
// openFolder selected (sel, current); messages gone are left out.
func (c *Client) rows(ctx context.Context, conn *imap.Conn, local *cache.Cache, folder string, sel imap.Selected, current bool, uids []uint32) ([]model.MessageSummary, error) {
	return nil, errMissing
}

// linksFromCopy adds the conversation links that the copy has of missing
// messages to c.threads, and returns those it does not have.
func (c *Client) linksFromCopy(folder string, validity uint32, missing []uint32) []uint32 {
	return missing
}

// pageFromCopy is a page of folder from the copy alone: Offline when the
// server cannot be reached, else Cached. False when the folder is not kept.
func (c *Client) pageFromCopy(q listQuery, grouped, offline bool) (*model.MessagePage, bool) {
	return nil, false
}

// summariesFromCopy are the kept summaries of uids.
func (c *Client) summariesFromCopy(folder string, uids []uint32) ([]model.MessageSummary, bool) {
	return nil, false
}

// searchCopy searches every kept folder in the copy; false without one.
func (c *Client) searchCopy(filter *model.Filter, limit int) ([]model.MessageSummary, bool) {
	return nil, false
}

// rawFromCopy is a saved message and its last known flags.
func (c *Client) rawFromCopy(folder string, uid uint32) (raw []byte, flags model.Flags, ok bool) {
	return nil, flags, false
}

// keepBody keeps a message that was just read.
func (c *Client) keepBody(folder string, validity, uid uint32, raw []byte) {
	if local := c.local(); local != nil {
		keep(local.PutBody(folder, validity, uid, raw))
	}
}

// keepText puts the text of a message just read in the search index; that of
// an encrypted one never.
func (c *Client) keepText(message *model.Message) {}

// copyFlagsChanged, copyRemoved and copyForget repeat in the copy what the
// user changed on the server.
func (c *Client) copyFlagsChanged(folder string, uids []uint32, change flagChange) {
	if local := c.local(); local != nil {
		keep(local.ChangeFlags(folder, uids, change.apply))
	}
}

func (c *Client) copyRemoved(folder string, uids []uint32) {
	if local := c.local(); local != nil {
		keep(local.Remove(folder, uids))
	}
}

// copyForget forgets folder and those under it in list, which may be nil (it
// was renamed, deleted or emptied).
func (c *Client) copyForget(folder string, list *imap.FolderList) {
	local := c.local()
	if local == nil {
		return
	}
	doomed := []string{folder}
	if list != nil {
		delimiter := list.Delimiter
		if delimiter == "" {
			delimiter = "/"
		}
		for i := range list.Folders {
			if path := list.Folders[i].Path; strings.HasPrefix(path, folder+delimiter) {
				doomed = append(doomed, path)
			}
		}
	}
	keep(local.ForgetFolders(doomed...))
}

func (c *Client) saveFolders(list *imap.FolderList) {
	if local := c.local(); local != nil {
		keep(local.SetValue(foldersKey, savedFolders{list.Folders, model.Text(list.Delimiter), list.Prefix}))
	}
}

// savedFolders is the folder list kept in the copy.
func (c *Client) savedFolders() (*imap.FolderList, bool) {
	local := c.local()
	if local == nil {
		return nil, false
	}
	saved, ok := local.Value[savedFolders](foldersKey)
	if !ok {
		return nil, false
	}
	return &imap.FolderList{Folders: saved.Folders, Delimiter: model.Str(saved.Delimiter), Prefix: saved.Prefix}, true
}

func (c *Client) cacheStatus() cache.Status {
	local := c.local()
	status := cache.Status{
		Available: c.copy.policy != nil,
		Enabled:   local != nil,
		MaxMB:     cacheSettings(c.store, c.owner).Limit(),
		Offline:   c.isOffline(),
	}
	if status.Available {
		status.WipedOnClose = c.copy.policy.WipeOnClose
	}
	if local != nil {
		usage, err := local.Usage()
		keep(err)
		status.Usage = usage
	}
	return status
}

// configureCache turns the copy on or off (off deletes it) and sets its size
// limit; nil leaves a choice as it is.
func (c *Client) configureCache(enabled *bool, maxMB *uint32) (cache.Status, error) {
	if c.copy.policy == nil {
		return cache.Status{}, apperr.NewUnsupported("Keeping a copy of the mail is turned off on this server.")
	}
	c.copy.changing.Lock()
	defer c.copy.changing.Unlock()
	if c.copy.closed {
		return cache.Status{}, errClosed
	}
	settings := cacheSettings(c.store, c.owner)
	if enabled != nil {
		settings.Enabled = enabled
	}
	if maxMB != nil {
		settings.MaxMB = maxMB
		settings.MaxMB = new(settings.Limit())
	}
	if err := c.store.SetValue(c.owner, cacheKey, settings); err != nil {
		return cache.Status{}, err
	}
	if cacheWanted(c.store, c.owner, *c.copy.policy) {
		local := c.local()
		if local == nil {
			local = openCache(c.store, c.owner, *c.copy.policy)
			c.copy.swap(local)
		}
		if local != nil {
			local.SetMaxMB(settings.Limit())
		}
	} else {
		c.dropCopy()
	}
	c.pool.SetModSeq(c.local() != nil)
	return c.cacheStatus(), nil
}

// clearCache empties the copy, which fills again as mail is read.
func (c *Client) clearCache() (cache.Status, error) {
	if local := c.local(); local != nil {
		if err := local.Clear(); err != nil {
			return cache.Status{}, err
		}
	}
	return c.cacheStatus(), nil
}

// dropCopy empties and closes the copy and deletes its files. Called with
// copy.changing held.
func (c *Client) dropCopy() {
	local := c.copy.swap(nil)
	if local == nil {
		return
	}
	c.copy.mu.Lock()
	c.copy.offline, c.copy.offlineUntil = false, time.Time{}
	c.copy.mu.Unlock()
	// First, in case another session has the file open and it stays.
	keep(local.Clear())
	keep(local.Close())
	if dir := c.copy.policy.Dir; dir != "" {
		cache.RemoveFiles(dir, c.owner)
	}
}

// closeCopy ends the use of the copy. That of a web session does not outlive
// it.
func (c *Client) closeCopy() {
	c.copy.changing.Lock()
	defer c.copy.changing.Unlock()
	c.copy.closed = true
	if c.copy.policy != nil && c.copy.policy.WipeOnClose {
		c.dropCopy()
	} else if local := c.copy.swap(nil); local != nil {
		keep(local.Close())
	}
}

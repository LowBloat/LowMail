package service

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/sanitize"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/threads"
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
	// manyRemoved: above this many UIDs that a server says were removed, look
	// first which of them the copy has.
	manyRemoved = 1000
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
		slog.Warn("the mail cache could not be opened", "error", reason(err))
		return nil
	}
	return local
}

// keep logs an error of the copy: it never fails what the user asked.
func keep(err error) {
	if err != nil {
		slog.Warn("mail cache", "error", reason(err))
	}
}

// reason is what err says to a log: what the system or the server said, which
// the user's text leaves out.
func reason(err error) string { return cmp.Or(apperr.From(err).Detail, err.Error()) }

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
// for each other. Nor may a call that has it take it again. Nothing is held
// when local is nil.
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

// openFolder selects folder, bringing its copy up to date when there is one:
// with QRESYNC in the SELECT itself, else with FETCH (CHANGEDSINCE) and, when
// that does not tell what was removed, the list of UIDs. current: the kept
// flags of the folder are the server's now; when not, callers check those of
// the rows they show (rows does).
func (c *Client) openFolder(ctx context.Context, conn *imap.Conn, local *cache.Cache, folder string) (sel imap.Selected, current bool, err error) {
	var state cache.FolderState
	var known bool
	if local != nil {
		if state, known, err = local.FolderState(folder); err != nil {
			keep(err)
			local = nil
		}
	}
	var changes *imap.Changes
	fresh := !conn.IsSelected(folder)
	if known && state.ModSeq > 0 && conn.QResync() && fresh {
		var early imap.Changes
		sel, early, err = conn.SelectQResync(ctx, folder, state.UIDValidity, state.ModSeq)
		changes = &early
	} else {
		sel, err = conn.Select(ctx, folder)
	}
	if err != nil || local == nil || sel.UIDValidity == 0 {
		return sel, false, err
	}
	if !known || state.UIDValidity != sel.UIDValidity {
		// New to the copy, or every UID means another message now.
		state, changes = cache.FolderState{UIDValidity: sel.UIDValidity}, nil
		if err := local.ResetFolder(folder, sel.UIDValidity); err != nil {
			keep(err)
			return sel, false, nil
		}
	}
	if sel.HighestModSeq == 0 {
		return sel, false, nil
	}
	if fresh && sel.HighestModSeq < state.ModSeq {
		// The server counts from the start again, as after its index was
		// rebuilt: it no longer knows the time of the mark.
		state.ModSeq = 0
		if err := local.SetModSeq(folder, sel.UIDValidity, 0); err != nil {
			keep(err)
			return sel, false, nil
		}
	}
	if state.ModSeq == 0 {
		current, err = firstMark(ctx, conn, local, sel)
	} else {
		current, err = catchUp(ctx, conn, local, sel, state.ModSeq, changes)
	}
	return sel, current, err
}

// firstMark gives the selected folder its mark, for which it checks the flags
// of all of its kept rows. False: the copy could not be written.
func firstMark(ctx context.Context, conn *imap.Conn, local *cache.Cache, sel imap.Selected) (bool, error) {
	kept, err := local.UIDs(sel.Path, sel.UIDValidity)
	if err != nil {
		keep(err)
		return false, nil
	}
	if len(kept) > 0 {
		var flags map[uint32]model.Flags
		if len(kept) > wholeFolder {
			flags, err = conn.AllFlags(ctx)
		} else {
			flags, err = conn.FetchFlags(ctx, kept)
		}
		if err != nil {
			return false, err
		}
		if err := keepFlags(local, sel, kept, flags); err != nil {
			keep(err)
			return false, nil
		}
	}
	if err := local.SetModSeq(sel.Path, sel.UIDValidity, sel.HighestModSeq); err != nil {
		keep(err)
		return false, nil
	}
	return true, nil
}

// keepFlags writes what the server said of the flags of some kept messages:
// those it did not mention are gone.
func keepFlags(local *cache.Cache, sel imap.Selected, uids []uint32, flags map[uint32]model.Flags) error {
	present := make(map[uint32]model.Flags, len(uids))
	var gone []uint32
	for _, uid := range uids {
		if f, ok := flags[uid]; ok {
			present[uid] = f
		} else {
			gone = append(gone, uid)
		}
	}
	return errors.Join(local.Remove(sel.Path, gone), local.SetFlags(sel.Path, sel.UIDValidity, present))
}

// catchUp brings the rows of the selected folder from mark to now. changes
// are those that came with the SELECT; nil: ask for them. False: the copy
// could not be written, and the mark stays where it is.
func catchUp(ctx context.Context, conn *imap.Conn, local *cache.Cache, sel imap.Selected, mark uint64, changes *imap.Changes) (bool, error) {
	if changes == nil {
		found, err := conn.ChangedSince(ctx, mark)
		if err != nil {
			return false, err
		}
		changes = &found
	}
	// The HIGHESTMODSEQ of an earlier SELECT on this connection is older than
	// the answer, so it is a safe mark too.
	mark = max(mark, sel.HighestModSeq)
	flags := make(map[uint32]model.Flags, len(changes.Changed))
	for _, m := range changes.Changed {
		flags[m.UID] = m.Flags
		mark = max(mark, m.ModSeq)
	}
	err := local.SetFlags(sel.Path, sel.UIDValidity, flags)
	if changes.VanishedKnown {
		err = errors.Join(err, removeVanished(local, sel, changes.Vanished))
	} else {
		all, failed := conn.AllUIDs(ctx)
		if failed != nil {
			return false, failed
		}
		err = errors.Join(err, local.Retain(sel.Path, sel.UIDValidity, all))
	}
	if err == nil {
		err = local.SetModSeq(sel.Path, sel.UIDValidity, mark)
	}
	keep(err)
	return err == nil, nil
}

// removeVanished removes messages from the copy. A server that does not
// remember what it removed names every UID that is free, which can be
// millions.
func removeVanished(local *cache.Cache, sel imap.Selected, uids []uint32) error {
	if len(uids) > manyRemoved {
		kept, err := local.UIDs(sel.Path, sel.UIDValidity)
		if err != nil {
			return err
		}
		ours := make(map[uint32]bool, len(kept))
		for _, uid := range kept {
			ours[uid] = true
		}
		uids = slices.DeleteFunc(uids, func(uid uint32) bool { return !ours[uid] })
	}
	return local.Remove(sel.Path, uids)
}

// rows are the summaries of uids, in that order, of the folder that
// openFolder selected (sel, current); messages gone are left out. Those kept
// come from the copy, the others are fetched and kept.
func (c *Client) rows(ctx context.Context, conn *imap.Conn, local *cache.Cache, folder string, sel imap.Selected, current bool, uids []uint32) ([]model.MessageSummary, error) {
	if local == nil || sel.UIDValidity == 0 {
		return conn.FetchSummaries(ctx, folder, uids)
	}
	found, err := local.Summaries(folder, sel.UIDValidity, uids)
	keep(err)
	if !current && len(found) > 0 {
		kept := slices.Sorted(maps.Keys(found))
		flags, err := conn.FetchFlags(ctx, kept)
		if err != nil {
			return nil, err
		}
		for uid, m := range found {
			if f, ok := flags[uid]; ok {
				m.Flags = f
				found[uid] = m
			} else {
				delete(found, uid)
			}
		}
		keep(keepFlags(local, sel, kept, flags))
	}
	var missing []uint32
	for _, uid := range uids {
		if _, ok := found[uid]; !ok {
			missing = append(missing, uid)
		}
	}
	if len(missing) > 0 {
		fetched, err := conn.FetchSummaries(ctx, folder, missing)
		if err != nil {
			return nil, err
		}
		keep(local.PutSummaries(folder, sel.UIDValidity, fetched))
		for _, m := range fetched {
			found[m.UID] = m
		}
	}
	return inOrder(found, uids), nil
}

// inOrder takes the messages of uids out of found, once each and in that
// order.
func inOrder(found map[uint32]model.MessageSummary, uids []uint32) []model.MessageSummary {
	out := make([]model.MessageSummary, 0, len(found))
	for _, uid := range uids {
		if m, ok := found[uid]; ok {
			out = append(out, m)
			delete(found, uid)
		}
	}
	return out
}

// linksFromCopy adds the conversation links that the copy has of missing
// messages to c.threads, and returns those it does not have.
func (c *Client) linksFromCopy(folder string, validity uint32, missing []uint32) []uint32 {
	local := c.local()
	if local == nil || len(missing) == 0 {
		return missing
	}
	found, err := local.Summaries(folder, validity, missing)
	keep(err)
	links := make(map[uint32]threads.Links, len(found))
	for uid, m := range found {
		links[uid] = threads.LinksOf(&m)
	}
	c.threads.AddLinks(folder, validity, links)
	return slices.DeleteFunc(missing, func(uid uint32) bool {
		_, ok := links[uid]
		return ok
	})
}

// pageFromCopy is a page of folder from the copy alone: Offline when the
// server cannot be reached, else Cached. False when the folder is not kept.
func (c *Client) pageFromCopy(q listQuery, grouped, offline bool) (*model.MessagePage, bool) {
	local := c.local()
	if local == nil {
		return nil, false
	}
	validity, uids, ok, err := local.List(q.folder, q.sort, q.filter)
	if err != nil || !ok {
		keep(err)
		return nil, false
	}
	page := &model.MessagePage{Folder: q.folder, UIDValidity: validity, Offset: q.offset, Cached: !offline, Offline: offline}
	if grouped {
		groups := c.conversationsFromCopy(local, q.folder, validity, uids)
		page.Threads = &groups
		uids = slices.Concat(groups...)
	}
	page.UIDs, page.Total = uids, uint32(len(uids))
	uids = shown(uids, q)
	found, err := local.Summaries(q.folder, validity, uids)
	keep(err)
	page.Items = inOrder(found, uids)
	c.markSnoozed(page.Items)
	return page, true
}

// conversationsFromCopy groups the messages of order: as c.threads does when
// it knows them all, else from the kept summaries.
func (c *Client) conversationsFromCopy(local *cache.Cache, folder string, validity uint32, order []uint32) [][]uint32 {
	if found, ok := c.threads.Ready(folder, validity, order); ok {
		return found
	}
	found, err := local.Summaries(folder, validity, order)
	keep(err)
	items := inOrder(found, order)
	groups := threads.GroupSummaries(items)
	for _, group := range groups {
		for i, item := range group {
			group[i] = items[item].UID
		}
	}
	return groups
}

// summariesFromCopy are the kept summaries of uids.
func (c *Client) summariesFromCopy(folder string, uids []uint32) ([]model.MessageSummary, bool) {
	local := c.local()
	if local == nil {
		return nil, false
	}
	state, ok, err := local.FolderState(folder)
	if err != nil || !ok {
		keep(err)
		return nil, false
	}
	found, err := local.Summaries(folder, state.UIDValidity, uids)
	if err != nil {
		keep(err)
		return nil, false
	}
	items := inOrder(found, uids)
	c.markSnoozed(items)
	return items, true
}

// searchCopy searches every kept folder of the folder list in the copy; false
// without one.
func (c *Client) searchCopy(filter *model.Filter, limit int) ([]model.MessageSummary, bool) {
	local := c.local()
	if local == nil {
		return nil, false
	}
	var items []model.MessageSummary
	var err error
	if list, ok := c.savedFolders(); ok {
		var folders []string
		for i := range list.Folders {
			if f := &list.Folders[i]; f.Selectable {
				folders = append(folders, f.Path)
			}
		}
		items, err = local.Search(folders, filter, limit)
	} else {
		items, err = local.SearchAll(filter, limit)
	}
	if err != nil {
		keep(err)
		return nil, false
	}
	c.markSnoozed(items)
	return items, true
}

// rawFromCopy is a saved message and its last known flags.
func (c *Client) rawFromCopy(folder string, uid uint32) (raw []byte, flags model.Flags, ok bool) {
	local := c.local()
	if local == nil {
		return nil, flags, false
	}
	state, ok, err := local.FolderState(folder)
	if err == nil && ok {
		raw, ok, err = local.Body(folder, state.UIDValidity, uid)
	}
	if err != nil || !ok {
		keep(err)
		return nil, flags, false
	}
	found, err := local.Summaries(folder, state.UIDValidity, []uint32{uid})
	keep(err)
	return raw, found[uid].Flags, true
}

// keepBody keeps a message that was just read.
func (c *Client) keepBody(folder string, validity, uid uint32, raw []byte) {
	if local := c.local(); local != nil {
		keep(local.PutBody(folder, validity, uid, raw))
	}
}

// keepText puts the text of a message just read in the search index. That of
// an encrypted one never: it would be the very text the encryption protects,
// and whatever was kept before goes.
func (c *Client) keepText(message *model.Message) {
	local := c.local()
	if local == nil {
		return
	}
	encrypted := message.PGP != nil && message.PGP.Encrypted
	if has := local.HasText(message.Folder, message.UID); has != encrypted {
		return // It is kept already; or it is not, and must not be.
	}
	text := ""
	switch {
	case encrypted:
	case message.Text != nil:
		text = *message.Text
	case message.HTML != nil:
		text = sanitize.HTMLToText(*message.HTML)
	default:
		return
	}
	state, ok, err := local.FolderState(message.Folder)
	if err == nil && ok {
		err = local.SetText(message.Folder, state.UIDValidity, message.UID, text)
	}
	keep(err)
}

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

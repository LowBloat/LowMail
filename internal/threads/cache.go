package threads

import (
	"maps"
	"slices"
	"sync"
)

// maxLinks are the links kept for every folder together; beyond that the
// cache starts over.
const maxLinks = 500_000

// folder is one folder's conversations, for one UIDVALIDITY.
type folder struct {
	validity uint32
	// grouped: threadOf holds the server's threads or a grouping made here.
	grouped bool
	// links of every message fetched so far, when the engine groups.
	links map[uint32]Links
	// threadOf gives a message's conversation id, a UID of the conversation.
	threadOf map[uint32]uint32
	// serverRefused: the server refused THREAD here; group in the engine.
	serverRefused bool
}

// Cache holds the conversations of an account's folders. The zero value is
// ready to use, from any number of goroutines.
type Cache struct {
	mu      sync.Mutex
	folders map[string]*folder
}

func (c *Cache) folder(path string, validity uint32) *folder {
	f := c.folders[path]
	if f == nil || f.validity != validity {
		f = &folder{validity: validity, links: map[uint32]Links{}, threadOf: map[uint32]uint32{}}
		if c.folders == nil {
			c.folders = map[string]*folder{}
		}
		c.folders[path] = f
	}
	return f
}

// known is the conversations of order as far as they are known: a message
// still unknown (gone before its headers came) stands alone.
func (f *folder) known(order []uint32) [][]uint32 {
	return Conversations(order, func(uid uint32) (uint32, bool) {
		id, ok := f.threadOf[uid]
		return id, ok
	})
}

// Ready is the conversations of order when every message of it is known.
func (c *Cache) Ready(path string, validity uint32, order []uint32) ([][]uint32, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.folder(path, validity)
	if !f.grouped {
		return nil, false
	}
	for _, uid := range order {
		if _, ok := f.threadOf[uid]; !ok {
			return nil, false
		}
	}
	return f.known(order), true
}

// TryServer reports whether to ask the server to group the folder (when it
// offers THREAD): it did not refuse it here.
func (c *Cache) TryServer(path string, validity uint32) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.folder(path, validity).serverRefused
}

// ServerRefused records that the server refused THREAD in the folder.
func (c *Cache) ServerRefused(path string, validity uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.folder(path, validity).serverRefused = true
}

// SetServer keeps the server's threads (lists of UIDs) and returns the
// conversations of order; a message the answer missed stands alone.
func (c *Cache) SetServer(path string, validity uint32, threads [][]uint32, order []uint32) [][]uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.folder(path, validity)
	f.grouped = true
	clear(f.links)
	clear(f.threadOf)
	for _, thread := range threads {
		if len(thread) == 0 {
			continue
		}
		id := slices.Min(thread)
		for _, uid := range thread {
			f.threadOf[uid] = id
		}
	}
	return f.known(order)
}

// Missing lists the messages of all (every UID of the folder) whose links
// are not known.
func (c *Cache) Missing(path string, validity uint32, all []uint32) []uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.folder(path, validity)
	out := []uint32{}
	for _, uid := range all {
		if _, ok := f.links[uid]; !ok {
			out = append(out, uid)
		}
	}
	return out
}

// AddLinks keeps the links of messages of the folder, by UID.
func (c *Cache) AddLinks(path string, validity uint32, links map[uint32]Links) {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := len(links)
	for _, f := range c.folders {
		total += len(f.links)
	}
	if total > maxLinks {
		// Start over, keeping only this folder.
		maps.DeleteFunc(c.folders, func(p string, _ *folder) bool { return p != path })
	}
	maps.Copy(c.folder(path, validity).links, links)
}

// Regroup groups the folder from the links of the messages in all (links of
// messages gone from the folder are dropped) and returns the conversations
// of order.
func (c *Cache) Regroup(path string, validity uint32, all, order []uint32) [][]uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.folder(path, validity)
	present := make(map[uint32]bool, len(all))
	for _, uid := range all {
		present[uid] = true
	}
	maps.DeleteFunc(f.links, func(uid uint32, _ Links) bool { return !present[uid] })
	uids := slices.Sorted(maps.Keys(f.links))
	items := make([]Links, len(uids))
	for i, uid := range uids {
		items[i] = f.links[uid]
	}
	clear(f.threadOf)
	for i, leader := range Group(items) {
		f.threadOf[uids[i]] = uids[leader]
	}
	f.grouped = true
	return f.known(order)
}

// Package davd is the CalDAV and CardDAV server of the test server, over
// plain HTTP/1.1: enough of RFC 4918, 4791, 6352 and 6578 for the
// synchronisation of LowMail and its tests.
//
// For a user u, who signs in with the address and the password of the mail
// account (Basic authentication):
//
//   - /.well-known/caldav and /.well-known/carddav redirect to /dav/
//   - /dav/ has the current-user-principal
//   - /dav/principals/u/ has the calendar-home-set and addressbook-home-set
//   - /dav/calendars/u/<slug>/ and /dav/addressbooks/u/<slug>/ hold the
//     objects (.ics, .vcf)
//
// There is PROPFIND (depth 0 and 1), REPORT with sync-collection,
// calendar-query (which compares the times only roughly), calendar-multiget
// and addressbook-multiget, and GET, PUT and DELETE with strong ETags,
// If-Match and "If-None-Match: *". There are no locks, access lists or
// scheduling.
package davd

import (
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// Store has the calendars and address books of every user.
type Store struct {
	mu sync.Mutex
	// collections are by path.
	collections map[string]*collection
	// noSyncCollection leaves out the property sync-token and refuses the
	// report sync-collection, so that clients compare ETags.
	noSyncCollection bool
	// requests counts by method.
	requests map[string]int
}

// collection is a calendar or an address book.
type collection struct {
	calendar    bool
	name, color string
	readonly    bool
	// rev goes up with every change; it is the ctag and the sync token.
	rev uint64
	// minRev is the oldest sync token accepted.
	minRev  uint64
	objects map[string]object
	removed []removal
}

type object struct {
	body, etag string
	rev        uint64
}

// removal is an object that is gone, for sync-collection.
type removal struct {
	name string
	rev  uint64
}

func (c *collection) put(name, body string) (etag string) {
	c.rev++
	hash := fnv.New32a()
	_, _ = io.WriteString(hash, body)
	etag = fmt.Sprintf(`"%d-%08x"`, c.rev, hash.Sum32())
	c.objects[name] = object{body: body, etag: etag, rev: c.rev}
	return etag
}

func (c *collection) remove(name string) bool {
	if _, ok := c.objects[name]; !ok {
		return false
	}
	delete(c.objects, name)
	c.rev++
	c.removed = append(c.removed, removal{name, c.rev})
	return true
}

func (c *collection) names() []string { return slices.Sorted(maps.Keys(c.objects)) }

// NewStore is a store without any collection.
func NewStore() *Store {
	return &Store{collections: map[string]*collection{}, requests: map[string]int{}}
}

// homePath is where the calendars, or else the address books, of a user are.
func homePath(user string, calendar bool) string {
	kind := "addressbooks"
	if calendar {
		kind = "calendars"
	}
	return "/dav/" + kind + "/" + wire.Lower(user) + "/"
}

// CollectionPath is where the calendar, or else the address book, of a user
// is: "/dav/calendars/<user>/<slug>/".
func CollectionPath(user string, calendar bool, slug string) string {
	return homePath(user, calendar) + slug + "/"
}

// splitPath takes the path of an object apart into that of its collection and
// the name. The name of a collection is "".
func splitPath(path string) (collection, name string) {
	i := strings.LastIndexByte(path, '/') + 1
	return path[:i], path[i:]
}

// AddCollection makes a calendar or an address book, if it is missing, and
// returns its path. The color may be "".
func (s *Store) AddCollection(user string, calendar bool, slug, name, color string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := CollectionPath(user, calendar, slug)
	if s.collections[path] == nil {
		s.collections[path] = &collection{calendar: calendar, name: name, color: color, rev: 1, objects: map[string]object{}}
	}
	return path
}

// Put writes an object in a collection that exists, and returns its ETag.
func (s *Store) Put(path, body string) (etag string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	coll, name := splitPath(path)
	c := s.collections[coll]
	if c == nil || name == "" {
		return "", false
	}
	return c.put(name, body), true
}

// Delete is false when there is no object at the path.
func (s *Store) Delete(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	coll, name := splitPath(path)
	c := s.collections[coll]
	return c != nil && c.remove(name)
}

// Get reads an object.
func (s *Store) Get(path string) (body, etag string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	coll, name := splitPath(path)
	c := s.collections[coll]
	if c == nil {
		return "", "", false
	}
	o, ok := c.objects[name]
	return o.body, o.etag, ok
}

// List are the paths of the objects in a collection, in order.
func (s *Store) List(collection string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.collections[collection]
	if c == nil {
		return nil
	}
	paths := c.names()
	for i, name := range paths {
		paths[i] = collection + name
	}
	return paths
}

// SetSyncCollection offers the report sync-collection (RFC 6578), which is
// the default, or behaves like a server that only has ctags and ETags.
func (s *Store) SetSyncCollection(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noSyncCollection = !on
}

// SetReadonly makes a collection read-only, or writable again.
func (s *Store) SetReadonly(collection string, readonly bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.collections[collection]; c != nil {
		c.readonly = readonly
	}
}

// ForgetTokens refuses every sync token handed out so far.
func (s *Store) ForgetTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.collections {
		c.rev++
		c.minRev = c.rev
	}
}

// Requests is how many requests with the method have been answered.
func (s *Store) Requests(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[method]
}

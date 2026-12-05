package rbac

import (
	"container/list"
	"sync"
	"time"
)

// The caches of Spec 8.4 "Caches" (EE-175, U-54): in the memory of each API
// replica, never shared and never written to disk.

// namespace is one cache of Spec 8.4.
type namespace uint8

const (
	nsScope    namespace = iota + 1 // rbac: the scope of a token on one org or repo
	nsIdentity                      // rbac-identity: the platform user of a token
	nsRefused                       // the refused-token cache of Plumbline
)

// cacheKey is the key of an entry. U-54 rule: the key is the SHA-256 of the
// token; the cache never keeps the token itself. obj is "orgs" for the
// organization scopes of the token and "r:<org>/<repo>" in lower case
// (names compare case-insensitively on GitHub, Spec 7.2 rule 6) for a
// repository scope; "" for the identity namespaces.
type cacheKey struct {
	ns  namespace
	sum [32]byte
	obj string
}

type cacheEntry struct {
	key     cacheKey
	value   any
	at      time.Time // the time of the platform answer
	expires time.Time
}

// lru is one bounded cache for the three namespaces: rbac.cacheMaxEntries
// limits the entries of the replica, and the cache removes the least
// recently used entry (Spec 8.4).
//
// Design choice: one bound for all namespaces together, the reading of
// "limits the entries of each replica".
type lru struct {
	mu    sync.Mutex
	max   int
	ll    *list.List // front: most recently used
	items map[cacheKey]*list.Element
}

func newLRU(max int) *lru {
	return &lru{max: max, ll: list.New(), items: map[cacheKey]*list.Element{}}
}

// get returns the entry of k if it has not expired at now.
func (c *lru) get(k cacheKey, now time.Time) (cacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[k]
	if !ok {
		return cacheEntry{}, false
	}
	e := el.Value.(*cacheEntry)
	if !now.Before(e.expires) {
		c.ll.Remove(el)
		delete(c.items, k)
		return cacheEntry{}, false
	}
	c.ll.MoveToFront(el)
	return *e, true
}

// put stores value under k, answered at now and valid for ttl. A ttl of 0
// or less keeps nothing (a cache turned off by rbac.cacheTtl, Spec 8.4) and
// removes an older entry of k, so the entry takes no slot of the bound.
func (c *lru) put(k cacheKey, value any, now time.Time, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ttl <= 0 {
		if el, ok := c.items[k]; ok {
			c.ll.Remove(el)
			delete(c.items, k)
		}
		return
	}
	e := &cacheEntry{key: k, value: value, at: now, expires: now.Add(ttl)}
	if el, ok := c.items[k]; ok {
		el.Value = e
		c.ll.MoveToFront(el)
		return
	}
	c.items[k] = c.ll.PushFront(e)
	for c.ll.Len() > c.max {
		last := c.ll.Back()
		c.ll.Remove(last)
		delete(c.items, last.Value.(*cacheEntry).key)
	}
}

func (c *lru) delete(k cacheKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[k]; ok {
		c.ll.Remove(el)
		delete(c.items, k)
	}
}

func (c *lru) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// keys returns the keys of all entries (tests).
func (c *lru) keys() []cacheKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]cacheKey, 0, len(c.items))
	for k := range c.items {
		out = append(out, k)
	}
	return out
}

package mcproxy

import (
	"container/list"
	"sync"
	"time"
)

// The bounds of the response store (Spec 6.12 "Single flight and the
// response store": an LRU of at most 4096 entries and 32 MiB, initial).
const (
	StoreMaxEntries = 4096
	StoreMaxBytes   = 32 << 20
)

// store is the in-memory LRU of 200 answers with a TTL
// (depot.mergeConfidence.responseCacheTTL > 0). It stores no negative
// entry.
type store struct {
	ttl        time.Duration
	maxEntries int
	maxBytes   int
	now        func() time.Time

	mu    sync.Mutex
	ll    *list.List // front: the most recently used
	items map[string]*list.Element
	bytes int
}

type storeEntry struct {
	key     string
	ans     answer
	expires time.Time
}

func newStore(ttl time.Duration, now func() time.Time) *store {
	return &store{ttl: ttl, maxEntries: StoreMaxEntries, maxBytes: StoreMaxBytes, now: now,
		ll: list.New(), items: map[string]*list.Element{}}
}

// size counts the key, the body and the Content-Type of an entry: the
// values that it keeps. MaxHeaderBytes bounds the Content-Type.
func (e *storeEntry) size() int { return len(e.key) + len(e.ans.body) + len(e.ans.contentType) }

// get returns the stored answer of key if it has not expired.
func (s *store) get(key string) (answer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.items[key]
	if !ok {
		return answer{}, false
	}
	e := el.Value.(*storeEntry)
	if !s.now().Before(e.expires) {
		s.remove(el)
		return answer{}, false
	}
	s.ll.MoveToFront(el)
	return e.ans, true
}

// put stores a 200 answer without its Retry-After: a stored answer keeps
// the status, the Content-Type and the body (Spec 6.12 "Single flight and
// the response store"). Another status is never stored. a is a copy: the answer of the
// call itself keeps its Retry-After.
func (s *store) put(key string, a answer) {
	if a.status != 200 || a.code != "" {
		return
	}
	a.retryAfter = ""
	e := &storeEntry{key: key, ans: a, expires: s.now().Add(s.ttl)}
	if e.size() > s.maxBytes {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.items[key]; ok {
		s.remove(el)
	}
	s.items[key] = s.ll.PushFront(e)
	s.bytes += e.size()
	for s.ll.Len() > s.maxEntries || s.bytes > s.maxBytes {
		s.remove(s.ll.Back())
	}
}

func (s *store) remove(el *list.Element) {
	e := el.Value.(*storeEntry)
	s.ll.Remove(el)
	delete(s.items, e.key)
	s.bytes -= e.size()
}

// len returns the number of entries (tests).
func (s *store) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ll.Len()
}

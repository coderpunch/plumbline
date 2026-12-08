package httpcache

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// ErrNotFound is the error of Get for a key without an entry.
var ErrNotFound = errors.New("httpcache: no entry")

// ErrAboveStoreLimit is the error of Commit for a body above the store
// limit depot.http.cacheMaxBytes: the LRU cannot make room for it.
var ErrAboveStoreLimit = errors.New("httpcache: the body is above the store limit")

// SweepEvery is the period of the sweep that deletes the entries after their
// stale-if-error time (Spec 6.6 "Storage and eviction": each 10 min, initial).
const SweepEvery = 10 * time.Minute

// tmpDir is the directory of the temporary files under the cache directory.
// The files of the entries are under directories of two hex digits, so the
// name cannot clash.
const tmpDir = "tmp"

// metaSuffix ends the name of a metadata file; the body file has no suffix.
const metaSuffix = ".json"

// HostUse is the entry count and the stored bytes of one host.
type HostUse struct {
	Entries int64
	Bytes   int64
}

// DiskStore is the Store of one replica on its PVC (Spec 6.6 "Storage and
// eviction"): one body file and one metadata file for each entry, named by
// the hex SHA-256 of the key under a directory with its first two hex
// digits. It keeps an index in memory, loaded from the metadata files at
// start, and deletes the least recently used entries when the store is over
// its limit.
type DiskStore struct {
	dir      string
	maxBytes int64
	log      *slog.Logger
	// OnEvict is called with the number of entries that the LRU deleted
	// (plumbline_depot_http_evictions_total); OnBytes with the stored bytes
	// after each change (plumbline_depot_http_cache_bytes). Optional.
	OnEvict func(n int)
	OnBytes func(total int64)

	loaded atomic.Bool

	mu      sync.Mutex
	items   map[string]*item
	byURL   map[string]map[string]struct{}
	hosts   map[string]*HostUse
	lru     *list.List // front: most recently used
	total   int64
	failing func() error // test hook: an error for each temporary file write
}

type item struct {
	e    Entry
	host string
	// finalURL is the URL of the last request of the redirect chain without
	// its query: the URL of the entry for an answer without a redirect
	// (Spec 6.6 "Storage and eviction", "Redirects").
	finalURL string
	el       *list.Element
}

// metaFile is the metadata file of one entry (Spec 6.6: the key, the
// original URL, the status, the stored headers Content-Type, ETag and
// Last-Modified, the store time, the fresh time, the stale-if-error time,
// the size and the SHA-256 of the body). FinalURL is the final URL of the
// redirect chain without its query (Spec 6.6 "Storage and eviction": the
// hop of a revalidation that gets the stored validators, Spec 6.6
// "Redirects"); empty in a file without it, and then a revalidation sends
// no validators.
type metaFile struct {
	Key               string            `json:"key"`
	URL               string            `json:"url"`
	Status            int               `json:"status"`
	Header            map[string]string `json:"header,omitempty"`
	StoredAt          time.Time         `json:"storedAt"`
	FreshUntil        time.Time         `json:"freshUntil"`
	StaleIfErrorUntil time.Time         `json:"staleIfErrorUntil"`
	Size              int64             `json:"size"`
	SHA256            string            `json:"sha256"`
	FinalURL          string            `json:"finalUrl,omitempty"`
}

// storedHeaders are the only response headers that an entry keeps (Spec 6.6).
var storedHeaders = []string{"Content-Type", "ETag", "Last-Modified"}

// OpenStore prepares the store in dir with the limit maxBytes
// (depot.http.cacheMaxBytes): it creates the directory and removes the
// temporary files of an earlier process. Load reads the index.
func OpenStore(dir string, maxBytes int64, log *slog.Logger) (*DiskStore, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if err := os.RemoveAll(filepath.Join(dir, tmpDir)); err != nil {
		return nil, fmt.Errorf("httpcache: removing the temporary files: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, tmpDir), 0o750); err != nil {
		return nil, fmt.Errorf("httpcache: the cache directory: %w", err)
	}
	return &DiskStore{
		dir: dir, maxBytes: maxBytes, log: log,
		items: map[string]*item{}, byURL: map[string]map[string]struct{}{},
		hosts: map[string]*HostUse{}, lru: list.New(),
	}, nil
}

// Load reads the index from the metadata files (Spec 6.6: "At start,
// depot-http loads the index from the metadata files"). It deletes a
// metadata file that does not decode and an entry whose body file is
// missing or has another size. It also deletes each other file in the
// directories of two hex digits that is not a file of a loaded entry: a
// body file without metadata stays after a process kill between the two
// renames of Commit or the two deletions of removeLocked, and the store
// limit does not count it (Spec 6.6 "Storage and eviction"). An entry that a request stored during the load
// stays. Loaded is true after it.
func (s *DiskStore) Load() error {
	var others []string
	err := filepath.WalkDir(s.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == tmpDir && filepath.Dir(path) == s.dir {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, metaSuffix) {
			if d.Type().IsRegular() && s.entryDir(filepath.Dir(path)) {
				others = append(others, path)
			}
			return nil
		}
		e, finalURL, err := readMeta(path)
		if err != nil || s.path(e.Key)+metaSuffix != path {
			s.log.Warn("removing a bad metadata file of the store", "file", filepath.Base(path))
			_ = os.Remove(path)
			return nil
		}
		st, err := os.Stat(s.path(e.Key))
		if err != nil || st.Size() != e.Size {
			_ = os.Remove(path)
			_ = os.Remove(s.path(e.Key))
			return nil
		}
		s.mu.Lock()
		if _, ok := s.items[e.Key]; !ok {
			s.insertLocked(e, finalURL)
		}
		s.mu.Unlock()
		return nil
	})
	if err != nil {
		return fmt.Errorf("httpcache: loading the index: %w", err)
	}
	s.mu.Lock()
	// Under the lock: Commit renames the files of an entry and indexes it
	// under the same lock, so a file of a loaded or a newly stored entry is
	// in the index here.
	known := make(map[string]bool, len(s.items))
	for k := range s.items {
		known[s.path(k)] = true
	}
	for _, p := range others {
		if !known[p] {
			s.log.Warn("removing a body file without metadata from the store", "file", filepath.Base(p))
			_ = os.Remove(p)
		}
	}
	n := s.evictLocked()
	s.mu.Unlock()
	s.afterChange(n)
	s.loaded.Store(true)
	return nil
}

// entryDir reports whether dir is a directory of entry files: a name of two
// lowercase hex digits directly under the store directory.
func (s *DiskStore) entryDir(dir string) bool {
	name := filepath.Base(dir)
	if filepath.Dir(dir) != filepath.Clean(s.dir) || len(name) != 2 {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil && strings.ToLower(name) == name
}

// Loaded reports whether the index is loaded (readiness, Spec 6.6).
func (s *DiskStore) Loaded() bool { return s.loaded.Load() }

// MaxBytes is the store limit depot.http.cacheMaxBytes; 0 is no limit.
func (s *DiskStore) MaxBytes() int64 { return s.maxBytes }

// Writable checks that the store directory is writable (readiness, Spec
// 6.6, Spec 10.1.4 "the cache volume is mounted and writable"): it creates
// and removes one empty file.
//
// A full disk is not a store that is not writable: Spec 6.9 (row
// "depot-http disk full or write error") serves without a store with no
// effect on jobs, so readiness stays (review finding m2r5-failure-FP5-01).
// Design choice: the probe writes no data, so it needs no free data block;
// an ENOSPC or EDQUOT of the create (no free inode or directory block) also
// counts as writable. A read-only mount (EROFS), a refused permission or a
// missing directory stays not writable.
func (s *DiskStore) Writable() error {
	f, err := os.CreateTemp(filepath.Join(s.dir, tmpDir), "probe-*")
	if err != nil {
		if diskFull(err) {
			return nil
		}
		return err
	}
	name := f.Name()
	return errors.Join(f.Close(), os.Remove(name))
}

// diskFull reports whether err says that the file system or the quota has
// no space left.
func diskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

func readMeta(path string) (Entry, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Entry{}, "", err
	}
	var m metaFile
	if err := json.Unmarshal(b, &m); err != nil {
		return Entry{}, "", err
	}
	sum, err := hex.DecodeString(m.SHA256)
	if err != nil || len(sum) != sha256.Size || m.Key == "" || m.Size < 0 {
		return Entry{}, "", errors.New("bad metadata")
	}
	e := Entry{Key: m.Key, URL: m.URL, Status: m.Status, Header: http.Header{}, StoredAt: m.StoredAt,
		FreshUntil: m.FreshUntil, StaleIfErrorUntil: m.StaleIfErrorUntil, Size: m.Size}
	copy(e.SHA256[:], sum)
	for _, k := range storedHeaders {
		if v := m.Header[k]; v != "" {
			e.Header.Set(k, v)
		}
	}
	return e, m.FinalURL, nil
}

// path returns the body file of key: <dir>/<hh>/<sha256 of the key>.
func (s *DiskStore) path(key string) string {
	sum := sha256.Sum256([]byte(key))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(s.dir, h[:2], h)
}

// Get returns the entry of key and its body, and marks it as used. The
// caller closes the body.
func (s *DiskStore) Get(_ context.Context, key string) (*Entry, io.ReadSeekCloser, error) {
	s.mu.Lock()
	it, ok := s.items[key]
	if !ok {
		s.mu.Unlock()
		return nil, nil, ErrNotFound
	}
	s.lru.MoveToFront(it.el)
	e := cloneEntry(it.e)
	f, err := os.Open(s.path(key))
	if err != nil {
		s.removeLocked(it)
		s.mu.Unlock()
		s.afterChange(0)
		return nil, nil, ErrNotFound
	}
	s.mu.Unlock()
	return &e, f, nil
}

// Peek returns the entry of key without its body and without a change of
// the LRU order.
func (s *DiskStore) Peek(key string) (*Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[key]
	if !ok {
		return nil, false
	}
	e := cloneEntry(it.e)
	return &e, true
}

// FinalURL returns the final URL of the redirect chain of the entry of key,
// without its query: the URL whose request gets the stored validators at a
// revalidation (Spec 6.6 "Redirects"). It is "" for a missing entry and for
// an entry whose metadata has no final URL.
func (s *DiskStore) FinalURL(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if it, ok := s.items[key]; ok {
		return it.finalURL
	}
	return ""
}

// HasVariants reports whether the stored entries of normalizedURL have a
// varyHash (Spec 6.4): the last stored answer named Accept in Vary.
func (s *DiskStore) HasVariants(normalizedURL string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.byURL[normalizedURL] {
		if !strings.HasSuffix(k, ":") {
			return true
		}
	}
	return false
}

func cloneEntry(e Entry) Entry {
	e.Header = e.Header.Clone()
	if e.Header == nil {
		e.Header = http.Header{}
	}
	return e
}

// Temp is a temporary body file of the store: Spec 6.6 step 7, "A 200 goes
// to a temporary file. After the full body is on disk, depot-http renames
// the file into the store."
type Temp struct {
	f      *os.File
	h      hash.Hash
	n      int64
	fail   func() error
	closed bool
}

// Write writes to the file and to the hash.
func (t *Temp) Write(p []byte) (int, error) {
	if t.fail != nil {
		if err := t.fail(); err != nil {
			return 0, err
		}
	}
	n, err := t.f.Write(p)
	t.h.Write(p[:n])
	t.n += int64(n)
	return n, err
}

// Size is the number of bytes written.
func (t *Temp) Size() int64 { return t.n }

// File returns the open file, for a leader that sends the written part to
// its client (Spec 6.6 "Single flight").
func (t *Temp) File() *os.File { return t.f }

// Name is the path of the file.
func (t *Temp) Name() string { return t.f.Name() }

// Remove closes and removes the file. After a successful Commit the file is
// in the store and Remove does nothing.
func (t *Temp) Remove() {
	if !t.closed {
		_ = t.f.Close()
		t.closed = true
	}
	_ = os.Remove(t.f.Name())
}

// NewTemp creates a temporary body file.
func (s *DiskStore) NewTemp() (*Temp, error) {
	f, err := os.CreateTemp(filepath.Join(s.dir, tmpDir), "body-*")
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	fail := s.failing
	s.mu.Unlock()
	return &Temp{f: f, h: sha256.New(), fail: fail}, nil
}

// Commit renames the temporary file into the store as the body of e and
// writes its metadata file. finalURL is the URL of the last request of the
// redirect chain without its query (e.URL without its query when there was
// no redirect). It sets e.Size and e.SHA256. The stored headers
// of e are cut to Content-Type, ETag and Last-Modified. A stored entry of
// the same key is replaced. The other entries of the URL whose key has the
// other vary form go (Spec 6.4: the response Vary decides the key). After
// the commit, the LRU deletes the least recently used entries while the
// store is over its limit.
//
// After an error the temporary file stays, closed, so the caller can still
// send the body to its client (Spec 6.6: after a disk write failure
// depot-http serves the answer without a store); the caller then calls
// Remove.
func (s *DiskStore) Commit(e *Entry, t *Temp, finalURL string) error {
	serr := t.f.Sync()
	cerr := t.f.Close()
	t.closed = true
	if err := errors.Join(serr, cerr); err != nil {
		return err
	}
	// Spec 6.6 "Storage and eviction": the LRU deletes entries to make room.
	// An entry above the whole limit would delete each other entry and
	// then itself; it is refused before the renames, and the caller serves
	// the body without a store (Spec 6.9).
	if s.maxBytes > 0 && t.n > s.maxBytes {
		return ErrAboveStoreLimit
	}
	e.Size = t.n
	copy(e.SHA256[:], t.h.Sum(nil))
	e.Header = keepHeaders(e.Header)
	m := toMeta(e)
	m.FinalURL = finalURL
	meta, err := json.Marshal(m)
	if err != nil {
		return err
	}
	body := s.path(e.Key)
	if err := os.MkdirAll(filepath.Dir(body), 0o750); err != nil {
		return err
	}
	s.mu.Lock()
	fail := s.failing
	s.mu.Unlock()
	mt, err := s.writeTempMeta(meta, fail)
	if err != nil {
		return err
	}
	// The renames run under the lock, so two commits of one key cannot mix
	// the body of one with the metadata of the other.
	s.mu.Lock()
	if err := os.Rename(t.f.Name(), body); err != nil {
		s.mu.Unlock()
		_ = os.Remove(mt)
		return err
	}
	if err := os.Rename(mt, body+metaSuffix); err != nil {
		// The body is in place but has no metadata: Load would skip it;
		// move it back so the caller can still read it.
		_ = os.Rename(body, t.f.Name())
		s.mu.Unlock()
		_ = os.Remove(mt)
		return err
	}
	if old, ok := s.items[e.Key]; ok {
		s.unindexLocked(old)
	}
	variant := !strings.HasSuffix(e.Key, ":")
	for k := range s.byURL[e.URL] {
		if k != e.Key && !strings.HasSuffix(k, ":") != variant {
			s.removeLocked(s.items[k])
		}
	}
	s.insertLocked(cloneEntry(*e), finalURL)
	n := s.evictLocked()
	s.mu.Unlock()
	s.afterChange(n)
	return nil
}

// writeTempMeta writes meta to a temporary metadata file. fail is the test
// hook of SetWriteFailure.
func (s *DiskStore) writeTempMeta(meta []byte, fail func() error) (string, error) {
	if fail != nil {
		if err := fail(); err != nil {
			return "", err
		}
	}
	f, err := os.CreateTemp(filepath.Join(s.dir, tmpDir), "meta-*")
	if err != nil {
		return "", err
	}
	_, werr := f.Write(meta)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// Put stores body as the entry e (the Store interface): a temporary file,
// then Commit. The entry has no redirect: its final URL is e.URL.
func (s *DiskStore) Put(_ context.Context, e *Entry, body io.Reader) error {
	t, err := s.NewTemp()
	if err != nil {
		return err
	}
	if _, err := io.Copy(t, body); err != nil {
		t.Remove()
		return err
	}
	if err := s.Commit(e, t, withoutQuery(e.URL)); err != nil {
		t.Remove()
		return err
	}
	return nil
}

// Refresh sets the fresh time and the stale-if-error time of a stored entry
// after a 304, and the validators that the 304 sent (Spec 6.6 step 6).
func (s *DiskStore) Refresh(key string, fresh, staleIfError time.Time, h http.Header) (*Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[key]
	if !ok {
		return nil, ErrNotFound
	}
	e := cloneEntry(it.e)
	e.FreshUntil, e.StaleIfErrorUntil = fresh, staleIfError
	for _, k := range []string{"ETag", "Last-Modified"} {
		if v := h.Get(k); v != "" {
			e.Header.Set(k, v)
		}
	}
	m := toMeta(&e)
	m.FinalURL = it.finalURL
	meta, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	mt, err := s.writeTempMeta(meta, s.failing)
	if err != nil {
		return nil, err
	}
	if err := os.Rename(mt, s.path(key)+metaSuffix); err != nil {
		_ = os.Remove(mt)
		return nil, err
	}
	it.e = e
	s.lru.MoveToFront(it.el)
	out := cloneEntry(e)
	return &out, nil
}

// Delete removes the entry of key. A missing entry is no error.
func (s *DiskStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	if it, ok := s.items[key]; ok {
		s.removeLocked(it)
	}
	s.mu.Unlock()
	s.afterChange(0)
	return nil
}

// DeleteURL removes each entry of normalizedURL: each varyHash variant
// (Spec 6.6 "Admin API and deletion"). It returns the number of entries.
func (s *DiskStore) DeleteURL(_ context.Context, normalizedURL string) (int, error) {
	s.mu.Lock()
	n := 0
	for k := range s.byURL[normalizedURL] {
		s.removeLocked(s.items[k])
		n++
	}
	s.mu.Unlock()
	s.afterChange(0)
	return n, nil
}

// DeleteHost removes each entry of host (Spec 6.6). It returns the number
// of entries.
func (s *DiskStore) DeleteHost(_ context.Context, host string) (int, error) {
	s.mu.Lock()
	var del []*item
	for _, it := range s.items {
		if it.host == host {
			del = append(del, it)
		}
	}
	for _, it := range del {
		s.removeLocked(it)
	}
	s.mu.Unlock()
	s.afterChange(0)
	return len(del), nil
}

// Sweep removes each entry whose stale-if-error time is before now (Spec
// 6.6 "Storage and eviction"). It returns the number of entries.
func (s *DiskStore) Sweep(now time.Time) int {
	s.mu.Lock()
	var del []*item
	for _, it := range s.items {
		if it.e.StaleIfErrorUntil.Before(now) {
			del = append(del, it)
		}
	}
	for _, it := range del {
		s.removeLocked(it)
	}
	s.mu.Unlock()
	s.afterChange(0)
	return len(del)
}

// Usage returns the entry count and the stored bytes of each host, and the
// stored bytes of the store.
func (s *DiskStore) Usage() (map[string]HostUse, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]HostUse, len(s.hosts))
	for h, u := range s.hosts {
		out[h] = *u
	}
	return out, s.total
}

// SetWriteFailure makes each later temporary file write, of a body and of
// a metadata file (Commit, Refresh), fail with the error of fail (nil turns
// it off). Tests use it for the disk write failure of Spec 6.6 and Spec 6.9.
func (s *DiskStore) SetWriteFailure(fail func() error) {
	s.mu.Lock()
	s.failing = fail
	s.mu.Unlock()
}

func (s *DiskStore) insertLocked(e Entry, finalURL string) {
	it := &item{e: e, host: hostOfURL(e.URL), finalURL: finalURL}
	it.el = s.lru.PushFront(it)
	s.items[e.Key] = it
	if s.byURL[e.URL] == nil {
		s.byURL[e.URL] = map[string]struct{}{}
	}
	s.byURL[e.URL][e.Key] = struct{}{}
	u := s.hosts[it.host]
	if u == nil {
		u = &HostUse{}
		s.hosts[it.host] = u
	}
	u.Entries++
	u.Bytes += e.Size
	s.total += e.Size
}

// unindexLocked removes it from the index; the files stay.
func (s *DiskStore) unindexLocked(it *item) {
	s.lru.Remove(it.el)
	delete(s.items, it.e.Key)
	if keys := s.byURL[it.e.URL]; keys != nil {
		delete(keys, it.e.Key)
		if len(keys) == 0 {
			delete(s.byURL, it.e.URL)
		}
	}
	if u := s.hosts[it.host]; u != nil {
		u.Entries--
		u.Bytes -= it.e.Size
		if u.Entries <= 0 {
			delete(s.hosts, it.host)
		}
	}
	s.total -= it.e.Size
}

// removeLocked removes it from the index and deletes its files. A reader
// with an open body keeps its copy until it closes it.
func (s *DiskStore) removeLocked(it *item) {
	if it == nil {
		return
	}
	s.unindexLocked(it)
	p := s.path(it.e.Key)
	_ = os.Remove(p + metaSuffix)
	_ = os.Remove(p)
}

// evictLocked deletes the least recently used entries while the store is
// over its limit (Spec 6.6). It returns the number of entries.
func (s *DiskStore) evictLocked() int {
	n := 0
	for s.maxBytes > 0 && s.total > s.maxBytes {
		el := s.lru.Back()
		if el == nil {
			break
		}
		s.removeLocked(el.Value.(*item))
		n++
	}
	return n
}

func (s *DiskStore) afterChange(evicted int) {
	if evicted > 0 && s.OnEvict != nil {
		s.OnEvict(evicted)
	}
	if s.OnBytes != nil {
		s.mu.Lock()
		t := s.total
		s.mu.Unlock()
		s.OnBytes(t)
	}
}

func keepHeaders(h http.Header) http.Header {
	out := http.Header{}
	for _, k := range storedHeaders {
		if v := h.Get(k); v != "" {
			out.Set(k, v)
		}
	}
	return out
}

func toMeta(e *Entry) metaFile {
	m := metaFile{Key: e.Key, URL: e.URL, Status: e.Status, StoredAt: e.StoredAt.UTC(),
		FreshUntil: e.FreshUntil.UTC(), StaleIfErrorUntil: e.StaleIfErrorUntil.UTC(), Size: e.Size,
		SHA256: hex.EncodeToString(e.SHA256[:]), Header: map[string]string{}}
	for _, k := range storedHeaders {
		if v := e.Header.Get(k); v != "" {
			m.Header[k] = v
		}
	}
	return m
}

var _ Store = (*DiskStore)(nil)

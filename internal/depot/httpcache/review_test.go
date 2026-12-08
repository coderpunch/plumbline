package httpcache

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	osvLatest  = "/renovatebot/osv-offline/releases/latest/download/osv-offline.zip"
	osvTag     = "/renovatebot/osv-offline/releases/download/v1.7.0/osv-offline.zip"
	osvAsset   = "/github-production-release-asset/1"
	osvLastMod = "Wed, 02 Dec 2026 10:00:00 GMT"
)

// osvChain is an upstream of the two-hop OSV chain of Spec 6.6
// "Redirects". Each redirect to release-assets carries another signature
// query, as a signed GitHub URL does. firstHop304 makes the first hop answer
// 304 (a redirecting host that answers a conditional request itself).
type osvChain struct {
	mu          sync.Mutex
	validators  map[string][]string // path -> "etag|modified" of each request
	firstHop304 atomic.Bool
	sig         atomic.Int64
}

func (c *osvChain) handler(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.validators[r.URL.Path] = append(c.validators[r.URL.Path], r.Header.Get("If-None-Match")+"|"+r.Header.Get("If-Modified-Since"))
	c.mu.Unlock()
	switch {
	case r.Host == "github.com" && r.URL.Path == osvLatest:
		if c.firstHop304.Load() {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		http.Redirect(w, r, "https://github.com"+osvTag, http.StatusFound)
	case r.Host == "github.com" && r.URL.Path == osvTag:
		http.Redirect(w, r, fmt.Sprintf("https://release-assets.githubusercontent.com%s?X-Amz-Signature=sig%d", osvAsset, c.sig.Add(1)), http.StatusFound)
	case r.Host == "release-assets.githubusercontent.com" && r.URL.Path == osvAsset:
		if r.Header.Get("If-None-Match") == `"osv1"` && r.Header.Get("If-Modified-Since") == osvLastMod {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"osv1"`)
		w.Header().Set("Last-Modified", osvLastMod)
		_, _ = io.WriteString(w, "PK-osv")
	default:
		http.NotFound(w, r)
	}
}

func (c *osvChain) seen(path string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.validators[path]...)
}

// TestRevalidationValidatorsOnLastHop is Spec 6.6 "Redirects": "For a
// revalidation, depot-http sends the original request again and follows
// the new redirect. It adds the stored validators to the last request of
// the chain." The redirecting hops on github.com get no validators; the
// release-assets hop gets both, although its signed query changed. The
// store keeps the final URL without its query (no token on the PVC).
func TestRevalidationValidatorsOnLastHop(t *testing.T) {
	c := &osvChain{validators: map[string][]string{}}
	f := newFixture(t, c.handler)
	resp, body := f.get("/m/github.com" + osvLatest)
	expect(t, resp, 200, ResultMiss)
	if body != "PK-osv" {
		t.Fatalf("body %q", body)
	}
	key := Key("https://github.com"+osvLatest, "")
	if got := f.store.FinalURL(key); got != "https://release-assets.githubusercontent.com"+osvAsset {
		t.Errorf("final URL %q", got)
	}
	meta, err := os.ReadFile(f.store.path(key) + metaSuffix)
	if err != nil || strings.Contains(string(meta), "Signature") {
		t.Errorf("metadata file %q (%v) keeps the signed query", meta, err)
	}

	f.clock.Add(61 * time.Minute) // past the 1 h of the class osv
	resp, body = f.get("/m/github.com" + osvLatest)
	expect(t, resp, 200, ResultRevalidated)
	if body != "PK-osv" {
		t.Errorf("body %q", body)
	}
	for _, p := range []string{osvLatest, osvTag} {
		if got := c.seen(p); len(got) != 2 || got[1] != "|" {
			t.Errorf("redirecting hop %s got validators %q", p, got)
		}
	}
	if got := c.seen(osvAsset); len(got) != 2 || got[1] != `"osv1"|`+osvLastMod {
		t.Errorf("last hop validators %q", got)
	}
	e, _ := f.store.Peek(key)
	if !e.FreshUntil.Equal(f.clock.Now().Add(time.Hour)) {
		t.Errorf("not refreshed: fresh until %v", e.FreshUntil)
	}
}

// TestRevalidation304FromOtherHop is Spec 6.6 "Redirects" and step 8: a
// 304 from a hop that did not get the validators is no revalidation. The
// entry is not refreshed; inside stale-if-error the old entry is served
// (stale).
func TestRevalidation304FromOtherHop(t *testing.T) {
	c := &osvChain{validators: map[string][]string{}}
	f := newFixture(t, c.handler)
	f.get("/m/github.com" + osvLatest)
	key := Key("https://github.com"+osvLatest, "")
	before, _ := f.store.Peek(key)

	f.clock.Add(61 * time.Minute)
	c.firstHop304.Store(true)
	resp, body := f.get("/m/github.com" + osvLatest)
	expect(t, resp, 200, ResultStale)
	if body != "PK-osv" {
		t.Errorf("body %q", body)
	}
	after, _ := f.store.Peek(key)
	if !after.FreshUntil.Equal(before.FreshUntil) {
		t.Errorf("the 304 of the first hop refreshed the entry: %v -> %v", before.FreshUntil, after.FreshUntil)
	}
	if got := c.seen(osvLatest); len(got) != 2 || got[1] != "|" {
		t.Errorf("first hop validators %q", got)
	}
}

// TestFinalURLLoaded is Spec 6.6 "Storage and eviction": the final URL of
// an entry stays across a load of the index; an entry without a redirect
// has its own URL without the query.
func TestFinalURLLoaded(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenStore(dir, 1<<20, nil)
	_ = s.Load()
	e := putEntry(t, s, "https://nodejs.org/dist/index.json?x=1", "hello", time.Now().Add(time.Hour))
	s2, _ := OpenStore(dir, 1<<20, nil)
	if err := s2.Load(); err != nil {
		t.Fatal(err)
	}
	if got := s2.FinalURL(e.Key); got != "https://nodejs.org/dist/index.json" {
		t.Errorf("final URL %q", got)
	}
	if got := s2.FinalURL("absent"); got != "" {
		t.Errorf("absent %q", got)
	}
}

// TestSingleFlightPlainKeyAccepts is Spec 6.6 "Single flight" ("Each
// replica has one flight for each key", "Single flight also covers
// revalidation") with Spec 6.4 (the varyHash is empty if Vary names
// nothing): a stale entry under the plain key and two clients with other
// Accept values make one upstream request.
func TestSingleFlightPlainKeyAccepts(t *testing.T) {
	var gate atomic.Bool
	release := make(chan struct{})
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if gate.Load() {
			<-release
		}
		_, _ = io.WriteString(w, "index")
	})
	f.get(nodeIndex)
	f.clock.Add(6 * time.Minute) // past the 5 min of the class index
	gate.Store(true)
	var wg sync.WaitGroup
	for _, accept := range []string{"application/json", "*/*"} {
		wg.Go(func() {
			resp, body := f.get(nodeIndex, "Accept", accept)
			if resp.StatusCode != 200 || body != "index" {
				t.Errorf("%s: %d %q", accept, resp.StatusCode, body)
			}
		})
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.up.count.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // the second client joins the flight
	close(release)
	wg.Wait()
	if n := f.up.count.Load(); n != 2 {
		t.Errorf("upstream requests %d, want 2 (the first miss and one revalidation)", n)
	}
	if n := f.requests("nodejs.org", ResultCoalesced); n != 1 {
		t.Errorf("coalesced %v, want 1", n)
	}
}

// TestPlainFlightVaryWaiter is Spec 6.4 with Spec 6.6 "Single flight": when
// the answer of a plain-key flight names Accept in Vary, a waiter with
// another Accept value does not get the variant of the leader.
func TestPlainFlightVaryWaiter(t *testing.T) {
	release := make(chan struct{})
	var first atomic.Bool
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if first.CompareAndSwap(false, true) {
			<-release
		}
		w.Header().Set("Vary", "Accept")
		_, _ = io.WriteString(w, "as "+r.Header.Get("Accept"))
	})
	var wg sync.WaitGroup
	for _, accept := range []string{"application/json", "text/plain"} {
		wg.Go(func() {
			resp, body := f.get(nodeIndex, "Accept", accept)
			if resp.StatusCode != 200 || body != "as "+accept {
				t.Errorf("%s: %d %q", accept, resp.StatusCode, body)
			}
		})
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.up.count.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	close(release)
	wg.Wait()
	for _, accept := range []string{"application/json", "text/plain"} {
		if _, ok := f.store.Peek(Key("https://nodejs.org/dist/index.json", VaryHash(accept))); !ok {
			t.Errorf("no variant for %s", accept)
		}
	}
}

// TestLoadRemovesOrphanFiles is Spec 6.6 "Storage and eviction" (the store
// limit; "At start, depot-http loads the index from the metadata files"):
// a body file without metadata, left by a kill between the two renames of
// a commit, is deleted at load. A file outside the directories of two hex
// digits (for example lost+found of the volume) stays.
func TestLoadRemovesOrphanFiles(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenStore(dir, 1<<20, nil)
	_ = s.Load()
	e := putEntry(t, s, "https://nodejs.org/dist/index.json", "hello", time.Now().Add(time.Hour))

	sum := sha256.Sum256([]byte(Key("https://nodejs.org/dist/v1/x.tgz", "")))
	h := hex.EncodeToString(sum[:])
	orphan := filepath.Join(dir, h[:2], h)
	other := filepath.Join(dir, "lost+found", "keep")
	for _, p := range []string{orphan, other} {
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("orphan body"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	// A metadata file that does not decode goes with its body.
	bad := filepath.Join(dir, "ab", strings.Repeat("ab", 32))
	_ = os.MkdirAll(filepath.Dir(bad), 0o750)
	_ = os.WriteFile(bad, []byte("body"), 0o640)
	_ = os.WriteFile(bad+metaSuffix, []byte("{"), 0o640)

	s2, _ := OpenStore(dir, 1<<20, nil)
	if err := s2.Load(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{orphan, bad, bad + metaSuffix} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s stays after the load: %v", p, err)
		}
	}
	for _, p := range []string{other, s2.path(e.Key), s2.path(e.Key) + metaSuffix} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, total := s2.Usage(); total != 5 {
		t.Errorf("stored bytes %d", total)
	}
}

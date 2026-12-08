package httpcache

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestKey is UT-16 (store key, Spec 6.4): v1:pub:GET:<normalizedUrl>:<varyHash>,
// with the examples of Spec 6.4.
func TestKey(t *testing.T) {
	if got := Key("https://nodejs.org/dist/index.json", ""); got != "v1:pub:GET:https://nodejs.org/dist/index.json:" {
		t.Errorf("key %q", got)
	}
	osv := "https://github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip"
	if got := Key(osv, ""); got != "v1:pub:GET:"+osv+":" {
		t.Errorf("key %q", got)
	}
	sum := sha256.Sum256([]byte("application/json"))
	if VaryHash("application/json") != strings.ToLower(string(hexOf(sum[:]))) {
		t.Error("varyHash is not the hex SHA-256 of the Accept value")
	}
}

func hexOf(b []byte) []byte {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, 2*len(b))
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&15])
	}
	return out
}

// TestNormalizeURL is UT-16 (Spec 6.4, Spec 6.6 purge body): lowercase
// scheme and host, no default port, the path and the query byte for byte.
func TestNormalizeURL(t *testing.T) {
	for _, tc := range []struct{ in, want, host string }{
		{"https://nodejs.org/dist/index.json", "https://nodejs.org/dist/index.json", "nodejs.org"},
		{"HTTPS://NodeJS.org:443/dist/index.json", "https://nodejs.org/dist/index.json", "nodejs.org"},
		{"https://github.com/a/b/releases/download/v1/x%2Fy.zip?x=1&b", "https://github.com/a/b/releases/download/v1/x%2Fy.zip?x=1&b", "github.com"},
		{"https://example.org", "https://example.org/", "example.org"},
		{"https://example.org?q", "https://example.org/?q", "example.org"},
		{"https://example.org:8443/a", "https://example.org:8443/a", "example.org"},
	} {
		got, host, err := NormalizeURL(tc.in)
		if err != nil || got != tc.want || host != tc.host {
			t.Errorf("%s: %q %q %v, want %q", tc.in, got, host, err, tc.want)
		}
	}
	for _, bad := range []string{"http://nodejs.org/x", "https:///x", "https://u:p@nodejs.org/x", "https://nodejs.org/x#f", "nodejs.org/x", "::"} {
		if _, _, err := NormalizeURL(bad); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
}

// TestClassTable is UT-16 (TTL classes, Spec 6.5, FR-DEPOT-010).
func TestClassTable(t *testing.T) {
	day := 24 * time.Hour
	for c, want := range map[Class]ClassTTL{
		ClassImmutable: {true, 30 * day, 30 * day, true},
		ClassIndex:     {true, 5 * time.Minute, time.Hour, true},
		ClassOSV:       {true, time.Hour, 23 * time.Hour, false},
		ClassPass:      {},
		ClassMetadata:  {true, 5 * time.Minute, time.Hour, true},
	} {
		if ClassTTLs[c] != want {
			t.Errorf("%s: %+v, want %+v", c, ClassTTLs[c], want)
		}
	}
	if NegativeTTL != 5*time.Minute {
		t.Errorf("negative TTL %v", NegativeTTL)
	}
}

// TestAllowlistClassify is UT-16 (Spec 6.6 "Allowlist"): the first rule
// that matches wins; otherPaths pass or refuse; the release list.
func TestAllowlistClassify(t *testing.T) {
	a, err := NewAllowlist(defaultHosts(), config.Budget{Concurrency: 16})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host, path string
		class      Class
		ok         bool
	}{
		{"github.com", "/renovatebot/osv-offline/releases/latest/download/osv-offline.zip", ClassOSV, true},
		{"github.com", "/containerbase/node-prebuild/releases/download/v20.1.0/node-v20.1.0.tar.xz", ClassImmutable, true},
		{"github.com", "/o/r/releases/download/t/sub/dir/f", ClassImmutable, true},
		{"github.com", "/o/r/archive/main.zip", ClassPass, true},
		{"containerbase.github.io", "/tool-versions/v1/node.json", ClassIndex, true},
		{"nodejs.org", "/dist/index.json", ClassIndex, true},
		{"nodejs.org", "/dist/v20.1.0/node-v20.1.0-linux-x64.tar.xz", ClassImmutable, true},
		{"nodejs.org", "/download/release/", ClassPass, true},
		{"osv-vulnerabilities.storage.googleapis.com", "/npm/all.zip", ClassOSV, true},
		{"osv-vulnerabilities.storage.googleapis.com", "/npm/other.zip", "", false},
	} {
		c, ok := a.Lookup(tc.host).Classify(tc.path)
		if c != tc.class || ok != tc.ok {
			t.Errorf("%s%s: %q %v, want %q %v", tc.host, tc.path, c, ok, tc.class, tc.ok)
		}
	}
	if a.Lookup("evil.example") != nil || a.Lookup("GitHub.com") != nil {
		t.Error("a host outside the allowlist was found")
	}
	if b := a.Lookup("github.com").Budget; b.Concurrency != 8 {
		t.Errorf("github.com budget %+v", b)
	}
	if b := a.Lookup("nodejs.org").Budget; b.Concurrency != 16 || b.RequestsPerSecond != 0 {
		t.Errorf("default budget %+v (Spec 6.6: concurrency 16, no rate limit)", b)
	}
}

// TestRedirectAllowed is UT-16 (redirect allowlist, Spec 6.6 "Redirects",
// FR-DEPOT-007).
func TestRedirectAllowed(t *testing.T) {
	a, _ := NewAllowlist(defaultHosts(), config.Budget{Concurrency: 16})
	e := a.Lookup("github.com")
	for _, tc := range []struct {
		target string
		ok     bool
	}{
		{"https://github.com/o/r/releases/download/v1/f", true},
		{"https://release-assets.githubusercontent.com/github-production-release-asset/1?sig=x", true},
		{"https://objects.githubusercontent.com/x", true},
		{"https://objects.githubusercontent.com:443/x", true},
		{"http://release-assets.githubusercontent.com/x", false},
		{"https://evil.example/x", false},
		{"https://objects.githubusercontent.com:8443/x", false},
		{"https://u@objects.githubusercontent.com/x", false},
		{"https://nodejs.org/x", false},
	} {
		u, _ := url.Parse(tc.target)
		if got := e.RedirectAllowed(u); got != tc.ok {
			t.Errorf("%s: %v", tc.target, got)
		}
	}
}

func TestValidHost(t *testing.T) {
	for s, want := range map[string]bool{
		"github.com": true, "a-b.c": true, "GitHub.com": false, "github.com:443": false, "127.0.0.1": false,
		"[::1]": false, "": false, "a..b": false, "-a.b": false, "u@h": false,
	} {
		if ValidHost(s) != want {
			t.Errorf("%q: %v", s, !want)
		}
	}
}

func newStore(t *testing.T, max int64) *DiskStore {
	t.Helper()
	s, err := OpenStore(t.TempDir(), max, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	return s
}

func putEntry(t *testing.T, s *DiskStore, url, body string, sie time.Time) *Entry {
	t.Helper()
	e := &Entry{Key: Key(url, ""), URL: url, Status: 200, Header: http.Header{"Content-Type": {"text/plain"}, "Set-Cookie": {"a=b"}},
		StoredAt: time.Now(), FreshUntil: sie, StaleIfErrorUntil: sie}
	if err := s.Put(context.Background(), e, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	return e
}

// TestStoreFiles is Spec 6.6 "Storage and eviction": one body file and one
// metadata file named by the hex SHA-256 of the key under a directory of
// its first two hex digits; the stored headers are only Content-Type, ETag
// and Last-Modified; the index loads from the metadata files at start.
func TestStoreFiles(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 1<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Loaded() {
		t.Error("loaded before Load")
	}
	_ = s.Load()
	e := putEntry(t, s, "https://nodejs.org/dist/index.json", "hello", time.Now().Add(time.Hour))
	sum := sha256.Sum256([]byte(e.Key))
	h := string(hexOf(sum[:]))
	if _, err := os.Stat(filepath.Join(dir, h[:2], h)); err != nil {
		t.Errorf("body file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, h[:2], h+".json")); err != nil {
		t.Errorf("metadata file: %v", err)
	}
	if e.Size != 5 || e.SHA256 != sha256.Sum256([]byte("hello")) {
		t.Errorf("size %d sha %x", e.Size, e.SHA256)
	}

	// A new process loads the index from the metadata files.
	s2, _ := OpenStore(dir, 1<<20, nil)
	if err := s2.Load(); err != nil || !s2.Loaded() {
		t.Fatal(err)
	}
	got, body, err := s2.Get(context.Background(), e.Key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(body)
	_ = body.Close()
	if string(b) != "hello" || got.URL != e.URL || got.Header.Get("Set-Cookie") != "" || got.Header.Get("Content-Type") != "text/plain" {
		t.Errorf("loaded %+v %q", got, b)
	}
	if !got.FreshUntil.Equal(e.FreshUntil) || got.SHA256 != e.SHA256 {
		t.Errorf("loaded times %v %v", got.FreshUntil, e.FreshUntil)
	}
	use, total := s2.Usage()
	if total != 5 || use["nodejs.org"] != (HostUse{1, 5}) {
		t.Errorf("usage %v %d", use, total)
	}

	// A metadata file without its body is removed at load.
	_ = os.Remove(filepath.Join(dir, h[:2], h))
	s3, _ := OpenStore(dir, 1<<20, nil)
	_ = s3.Load()
	if _, _, err := s3.Get(context.Background(), e.Key); !errors.Is(err, ErrNotFound) {
		t.Errorf("entry without body: %v", err)
	}
	if err := s3.Writable(); err != nil {
		t.Errorf("writable: %v", err)
	}
}

// TestStoreLRUAndSweep is Spec 6.6: over its limit the store deletes the
// least recently used entries; the sweep deletes the entries after their
// stale-if-error time.
func TestStoreLRUAndSweep(t *testing.T) {
	s := newStore(t, 10)
	evicted := 0
	s.OnEvict = func(n int) { evicted += n }
	far := time.Now().Add(time.Hour)
	a := putEntry(t, s, "https://nodejs.org/a", "aaaa", far)
	b := putEntry(t, s, "https://nodejs.org/b", "bbbb", far)
	// Use a: b is now the least recently used.
	if _, body, err := s.Get(context.Background(), a.Key); err == nil {
		_ = body.Close()
	}
	putEntry(t, s, "https://nodejs.org/c", "cccc", far)
	if _, ok := s.Peek(b.Key); ok {
		t.Error("the LRU kept the least recently used entry")
	}
	if _, ok := s.Peek(a.Key); !ok {
		t.Error("the LRU deleted a recently used entry")
	}
	if evicted != 1 {
		t.Errorf("evicted %d", evicted)
	}

	s2 := newStore(t, 1<<20)
	old := putEntry(t, s2, "https://nodejs.org/old", "x", time.Now().Add(-time.Second))
	keep := putEntry(t, s2, "https://nodejs.org/new", "y", far)
	if n := s2.Sweep(time.Now()); n != 1 {
		t.Errorf("swept %d", n)
	}
	if _, ok := s2.Peek(old.Key); ok {
		t.Error("the sweep kept an entry after its stale-if-error time")
	}
	if _, ok := s2.Peek(keep.Key); !ok {
		t.Error("the sweep deleted a valid entry")
	}
}

// TestStoreDelete is Spec 6.6 "Admin API and deletion": a URL deletes each
// varyHash variant; a host deletes each entry of the host.
func TestStoreDelete(t *testing.T) {
	s := newStore(t, 1<<20)
	far := time.Now().Add(time.Hour)
	u := "https://nodejs.org/dist/index.json"
	for _, accept := range []string{"a", "b"} {
		e := &Entry{Key: Key(u, VaryHash(accept)), URL: u, Status: 200, Header: http.Header{}, FreshUntil: far, StaleIfErrorUntil: far}
		if err := s.Put(context.Background(), e, strings.NewReader(accept)); err != nil {
			t.Fatal(err)
		}
	}
	if !s.HasVariants(u) {
		t.Error("no variants")
	}
	putEntry(t, s, "https://nodejs.org/other", "o", far)
	putEntry(t, s, "https://github.com/a/b/releases/download/t/f", "g", far)
	if n, _ := s.DeleteURL(context.Background(), u); n != 2 {
		t.Errorf("url purge deleted %d", n)
	}
	if n, _ := s.DeleteHost(context.Background(), "nodejs.org"); n != 1 {
		t.Errorf("host purge deleted %d", n)
	}
	if _, total := s.Usage(); total != 1 {
		t.Errorf("left %d bytes", total)
	}
	// A commit of the other vary form removes the old variants (Spec 6.4).
	e := &Entry{Key: Key(u, VaryHash("a")), URL: u, Status: 200, Header: http.Header{}, FreshUntil: far, StaleIfErrorUntil: far}
	_ = s.Put(context.Background(), e, strings.NewReader("v"))
	putEntry(t, s, u, "plain", far)
	if s.HasVariants(u) {
		t.Error("a variant stayed after a store without Vary")
	}
}

// TestStoreRefresh is Spec 6.6 step 6: a 304 refreshes the fresh time and
// the validators.
func TestStoreRefresh(t *testing.T) {
	s := newStore(t, 1<<20)
	e := putEntry(t, s, "https://nodejs.org/x", "x", time.Now())
	fresh := time.Now().Add(time.Hour)
	got, err := s.Refresh(e.Key, fresh, fresh.Add(time.Hour), http.Header{"Etag": {`"v2"`}})
	if err != nil || !got.FreshUntil.Equal(fresh) || got.Header.Get("ETag") != `"v2"` {
		t.Errorf("refresh %+v %v", got, err)
	}
	if _, err := s.Refresh("missing", fresh, fresh, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
}

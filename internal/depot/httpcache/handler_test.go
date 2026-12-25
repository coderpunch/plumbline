package httpcache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

const (
	nodeIndex = "/m/nodejs.org/dist/index.json"
	nodeTar   = "/m/nodejs.org/dist/v20.1.0/node-v20.1.0.tar.xz"
)

// TestMissThenHit is UT-16 and FR-DEPOT-006: the first request is a miss
// that stores the answer; the second is a hit from the disk and sends no
// upstream request. The answer carries X-Plumbline-Depot.
func TestMissThenHit(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Set-Cookie", "tracking=1")
		_, _ = io.WriteString(w, `[{"version":"v20.1.0"}]`)
	})
	resp, body := f.get(nodeIndex)
	expect(t, resp, 200, ResultMiss)
	if body != `[{"version":"v20.1.0"}]` || resp.Header.Get("Set-Cookie") != "" {
		t.Errorf("miss: %q %v", body, resp.Header)
	}
	resp, body = f.get(nodeIndex)
	expect(t, resp, 200, ResultHit)
	if body != `[{"version":"v20.1.0"}]` || resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("ETag") != `"v1"` {
		t.Errorf("hit: %q %v", body, resp.Header)
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Error("a stored answer carries Set-Cookie (Spec 6.6)")
	}
	if n := f.up.count.Load(); n != 1 {
		t.Errorf("upstream requests %d, want 1", n)
	}
	if f.requests("nodejs.org", ResultMiss) != 1 || f.requests("nodejs.org", ResultHit) != 1 {
		t.Error("metrics by host and result")
	}
	// The client conditional request is answered from the stored file
	// (http.ServeContent).
	resp, _ = f.get(nodeIndex, "If-None-Match", `"v1"`)
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("client If-None-Match: %d", resp.StatusCode)
	}
	resp, body = f.get(nodeIndex, "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusPartialContent || body != `[{` {
		t.Errorf("Range: %d %q", resp.StatusCode, body)
	}
	// A HEAD request uses the GET entry.
	resp, body = f.do(http.MethodHead, nodeIndex)
	expect(t, resp, 200, ResultHit)
	if body != "" || f.up.count.Load() != 1 {
		t.Errorf("HEAD hit: %q, upstream %d", body, f.up.count.Load())
	}
}

// TestUpstreamHeaders is Spec 6.6 and rule I7: upstream requests carry only
// Accept, User-Agent plumbline/<version> and the validators.
func TestUpstreamHeaders(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "x") })
	f.get(nodeIndex, "Accept", "application/json", "X-Extra", "secret", "If-None-Match", `"client"`)
	reqs := f.up.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	r := reqs[0]
	if r.Header.Get("Accept") != "application/json" || r.Header.Get("User-Agent") != "plumbline/1.2.3" {
		t.Errorf("headers %v", r.Header)
	}
	for k := range r.Header {
		switch k {
		case "Accept", "User-Agent", "Accept-Encoding":
		default:
			t.Errorf("upstream header %s", k)
		}
	}
	if r.Host != "nodejs.org" || r.URL.Path != "/dist/index.json" {
		t.Errorf("upstream target %s %s", r.Host, r.URL)
	}
}

// TestEscapedPathKept is Spec 6.6 "Listeners and paths": the escaped path
// and the query stay byte for byte; %2F is not decoded. The store key is
// the original URL.
func TestEscapedPathKept(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.RequestURI) })
	p := "/m/github.com/o/r/releases/download/v1/a%2Fb.zip?x=1&y=%20"
	resp, body := f.get(p)
	expect(t, resp, 200, ResultMiss)
	if body != "/o/r/releases/download/v1/a%2Fb.zip?x=1&y=%20" {
		t.Errorf("upstream request URI %q", body)
	}
	key := Key("https://github.com/o/r/releases/download/v1/a%2Fb.zip?x=1&y=%20", "")
	if _, ok := f.store.Peek(key); !ok {
		t.Errorf("no entry under %s", key)
	}
}

// TestRefusals is ST-12 (the host part) and Spec 6.6: a host outside the
// allowlist, a path with otherPaths refuse, another method, and the
// credential headers (D4) get their JSON error and send no upstream request.
func TestRefusals(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "x") })
	for _, tc := range []struct {
		name, method, path string
		hdr                []string
		status             int
		code, host         string
	}{
		{"host outside the allowlist", "GET", "/m/evil.example/x", nil, 403, CodeHostNotAllowed, HostOther},
		{"upper case host", "GET", "/m/NodeJS.org/dist/index.json", nil, 403, CodeHostNotAllowed, HostOther},
		{"host with a port", "GET", "/m/nodejs.org:443/dist/index.json", nil, 403, CodeHostNotAllowed, HostOther},
		{"IP address", "GET", "/m/127.0.0.1/x", nil, 403, CodeHostNotAllowed, HostOther},
		{"user information", "GET", "/m/u@nodejs.org/x", nil, 403, CodeHostNotAllowed, HostOther},
		{"otherPaths refuse", "GET", "/m/osv-vulnerabilities.storage.googleapis.com/npm/x.zip", nil, 403, CodePathNotAllowed, "osv-vulnerabilities.storage.googleapis.com"},
		{"dot segment", "GET", "/m/nodejs.org/dist/v1/../../etc", nil, 403, CodePathNotAllowed, "nodejs.org"},
		{"encoded dot segment", "GET", "/m/nodejs.org/dist/v1/%2e%2E/x", nil, 403, CodePathNotAllowed, "nodejs.org"},
		{"POST", "POST", nodeIndex, nil, 405, CodeMethodNotAllowed, "nodejs.org"},
		{"Authorization (D4)", "GET", nodeIndex, []string{"Authorization", "Bearer x"}, 400, CodeCredentialsNotAllowed, "nodejs.org"},
		{"Cookie", "GET", nodeIndex, []string{"Cookie", "a=b"}, 400, CodeCredentialsNotAllowed, "nodejs.org"},
		{"Proxy-Authorization", "GET", nodeIndex, []string{"Proxy-Authorization", "Basic x"}, 400, CodeCredentialsNotAllowed, "nodejs.org"},
		{"Private-Token", "GET", nodeIndex, []string{"Private-Token", "x"}, 400, CodeCredentialsNotAllowed, "nodejs.org"},
		{"empty Authorization", "GET", nodeIndex, []string{"Authorization", ""}, 400, CodeCredentialsNotAllowed, "nodejs.org"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := f.requests(tc.host, ResultRefused)
			resp, body := f.do(tc.method, tc.path, tc.hdr...)
			expect(t, resp, tc.status, ResultRefused)
			if body != `{"error":"`+tc.code+`"}`+"\n" || resp.Header.Get("Content-Type") != "application/json" {
				t.Errorf("body %q %v", body, resp.Header)
			}
			if f.requests(tc.host, ResultRefused) != before+1 {
				t.Errorf("result refused not counted for %s", tc.host)
			}
		})
	}
	if n := f.up.count.Load(); n != 0 {
		t.Errorf("refusals sent %d upstream requests", n)
	}
}

// TestCredentialedNotStored is D4 (FR-DEPOT-008): a request with
// Authorization gets 400 credentials-not-allowed, counts refused, sends no
// upstream request, and the store has no entry. The value of the header
// never reaches the log.
func TestCredentialedNotStored(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "x") })
	resp, body := f.get(nodeIndex, "Authorization", "Bearer s3cr3t-token")
	expect(t, resp, 400, ResultRefused)
	if !strings.Contains(body, CodeCredentialsNotAllowed) {
		t.Errorf("body %q", body)
	}
	if f.up.count.Load() != 0 {
		t.Error("an upstream request was sent")
	}
	if use, _ := f.store.Usage(); len(use) != 0 {
		t.Errorf("the store has entries: %v", use)
	}
	if f.requests("nodejs.org", ResultRefused) != 1 {
		t.Error("not counted refused")
	}
	if strings.Contains(f.log.String(), "s3cr3t") {
		t.Error("the log has the credential value")
	}
}

// TestPassClass is Spec 6.6 step 3: a pass path is forwarded, not stored,
// counts bypass and takes a budget token; a redirect goes to the client
// unchanged.
func TestPassClass(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/o/r/archive/main.zip" {
			http.Redirect(w, r, "https://codeload.github.com/o/r/zip/main", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "pass")
	})
	resp, body := f.get("/m/nodejs.org/download/release/x")
	expect(t, resp, 200, ResultBypass)
	if body != "pass" {
		t.Errorf("body %q", body)
	}
	resp, body = f.get("/m/nodejs.org/download/release/x")
	expect(t, resp, 200, ResultBypass)
	if f.up.count.Load() != 2 {
		t.Errorf("pass stored: %d upstream requests", f.up.count.Load())
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := client.Get(f.srv.URL + "/m/github.com/o/r/archive/main.zip")
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Body.Close()
	if r.StatusCode != http.StatusFound || r.Header.Get("Location") != "https://codeload.github.com/o/r/zip/main" {
		t.Errorf("pass redirect: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	if f.requests("nodejs.org", ResultBypass) != 2 {
		t.Error("bypass count")
	}
}

// TestNegativeEntries is UT-16 and FR-DEPOT-010: a 404 or 410 of the
// classes immutable and index is a negative entry for 5 minutes; the class
// osv stores none (Spec 6.5).
func TestNegativeEntries(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "gone") {
			w.WriteHeader(http.StatusGone)
			return
		}
		http.NotFound(w, r)
	})
	resp, _ := f.get(nodeTar)
	expect(t, resp, 404, ResultMiss)
	resp, _ = f.get(nodeTar)
	expect(t, resp, 404, ResultNegative)
	resp, _ = f.get("/m/containerbase.github.io/tool-versions/gone")
	expect(t, resp, 410, ResultMiss)
	resp, _ = f.get("/m/containerbase.github.io/tool-versions/gone")
	expect(t, resp, 410, ResultNegative)
	if f.up.count.Load() != 2 {
		t.Errorf("upstream %d", f.up.count.Load())
	}
	e, ok := f.store.Peek(Key("https://nodejs.org/dist/v20.1.0/node-v20.1.0.tar.xz", ""))
	if !ok || e.FreshUntil.Sub(e.StoredAt) != 5*time.Minute || !e.StaleIfErrorUntil.Equal(e.FreshUntil) {
		t.Errorf("negative entry %+v", e)
	}
	// After 5 minutes the entry is not fresh: a new upstream request.
	f.clock.Add(5*time.Minute + time.Second)
	resp, _ = f.get(nodeTar)
	expect(t, resp, 404, ResultMiss)
	if f.up.count.Load() != 3 {
		t.Errorf("upstream %d after the negative TTL", f.up.count.Load())
	}
	// osv: no negative entry; the key gets the mark uncacheable (bypass).
	osv := "/m/osv-vulnerabilities.storage.googleapis.com/npm/all.zip"
	resp, _ = f.get(osv)
	expect(t, resp, 404, ResultBypass)
	if _, ok := f.store.Peek(Key("https://osv-vulnerabilities.storage.googleapis.com/npm/all.zip", "")); ok {
		t.Error("the class osv stored a 404")
	}
}

// TestFreshnessAndRevalidation is UT-16 (TTL classes) and Spec 6.6 steps 5
// and 6: an entry is a hit until its fresh time of the class; then the
// leader revalidates with If-None-Match and If-Modified-Since; a 304
// refreshes the entry (revalidated) without the upstream max-age.
func TestFreshnessAndRevalidation(t *testing.T) {
	var revalidations atomic.Int64
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=31536000")
		if r.Header.Get("If-None-Match") == `"v1"` && r.Header.Get("If-Modified-Since") == "Wed, 02 Dec 2026 10:00:00 GMT" {
			revalidations.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Wed, 02 Dec 2026 10:00:00 GMT")
		_, _ = io.WriteString(w, "index")
	})
	f.get(nodeIndex)
	f.clock.Add(4 * time.Minute)
	resp, _ := f.get(nodeIndex)
	expect(t, resp, 200, ResultHit)
	f.clock.Add(2 * time.Minute) // past the 5 min of the class index
	resp, body := f.get(nodeIndex)
	expect(t, resp, 200, ResultRevalidated)
	if body != "index" || revalidations.Load() != 1 {
		t.Errorf("revalidated %q, %d", body, revalidations.Load())
	}
	e, _ := f.store.Peek(Key("https://nodejs.org/dist/index.json", ""))
	if e.FreshUntil.Sub(f.clock.Now()) != 5*time.Minute || e.StaleIfErrorUntil.Sub(e.FreshUntil) != time.Hour {
		t.Errorf("after the 304: fresh %v sie %v", e.FreshUntil.Sub(f.clock.Now()), e.StaleIfErrorUntil.Sub(e.FreshUntil))
	}
	resp, _ = f.get(nodeIndex)
	expect(t, resp, 200, ResultHit)

	// immutable: fresh 30 days, stale-if-error 30 days after it.
	f.get(nodeTar)
	e, _ = f.store.Peek(Key("https://nodejs.org/dist/v20.1.0/node-v20.1.0.tar.xz", ""))
	if e.FreshUntil.Sub(e.StoredAt) != 30*24*time.Hour || e.StaleIfErrorUntil.Sub(e.FreshUntil) != 30*24*time.Hour {
		t.Errorf("immutable %v %v", e.FreshUntil.Sub(e.StoredAt), e.StaleIfErrorUntil.Sub(e.FreshUntil))
	}
}

// TestStaleIfError is Spec 6.6 step 8 and Spec 6.5: an upstream 5xx, a
// connection error or a timeout serves the old entry inside its
// stale-if-error time (stale); outside it the answer is 502 or 504 (error).
func TestStaleIfError(t *testing.T) {
	var mode atomic.Value
	mode.Store("ok")
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		case "slow":
			time.Sleep(400 * time.Millisecond)
		default:
			_, _ = io.WriteString(w, "osv-data")
		}
	}, func(_ *Options, u *UpstreamOptions) { u.HeaderTimeout = 200 * time.Millisecond })
	osv := "/m/github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip"
	f.get(osv)
	f.clock.Add(2 * time.Hour) // past the 1 h of osv, inside 1 h + 23 h
	mode.Store("500")
	resp, body := f.get(osv)
	expect(t, resp, 200, ResultStale)
	if body != "osv-data" {
		t.Errorf("stale body %q", body)
	}
	mode.Store("slow")
	resp, _ = f.get(osv)
	expect(t, resp, 200, ResultStale)

	f.clock.Add(23 * time.Hour) // past 24 h after the store
	mode.Store("500")
	resp, body = f.get(osv)
	expect(t, resp, 502, ResultError)
	if !strings.Contains(body, CodeUpstreamError) {
		t.Errorf("body %q", body)
	}
	mode.Store("slow")
	resp, body = f.get(osv)
	expect(t, resp, 504, ResultError)
	if !strings.Contains(body, CodeUpstreamTimeout) {
		t.Errorf("body %q", body)
	}
	if f.requests("github.com", ResultError) != 2 || f.requests("github.com", ResultStale) != 2 {
		t.Error("stale and error counts")
	}
	if strings.Contains(f.log.String(), "?") {
		t.Errorf("the log has a query: %s", f.log.String())
	}
}

// TestIdleTimeout is Spec 6.6 depot.http.upstreamIdleTimeout: a download
// without body bytes for the idle time ends as a timeout (504).
func TestIdleTimeout(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = io.WriteString(w, "abc")
		w.(http.Flusher).Flush()
		time.Sleep(600 * time.Millisecond)
		_, _ = io.WriteString(w, "defghij")
	}, func(_ *Options, u *UpstreamOptions) { u.IdleTimeout = 150 * time.Millisecond })
	resp, body := f.get(nodeTar)
	expect(t, resp, 504, ResultError)
	if !strings.Contains(body, CodeUpstreamTimeout) {
		t.Errorf("body %q", body)
	}
}

// TestSingleFlight is UT-16 (single flight, FR-DEPOT-006, test D2 in-repo
// part): ten parallel clients of one key cause one upstream request; the
// leader counts miss and the others coalesced.
func TestSingleFlight(t *testing.T) {
	release := make(chan struct{})
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		_, _ = io.WriteString(w, "tool")
	})
	const n = 10
	var wg sync.WaitGroup
	results := make(chan string, n)
	for range n {
		wg.Go(func() {
			resp, body := f.get(nodeTar)
			if body != "tool" {
				t.Errorf("body %q", body)
			}
			results <- resp.Header.Get(HeaderDepot)
		})
	}
	// Wait until the leader is upstream and the others wait in the flight.
	deadline := time.Now().Add(5 * time.Second)
	for f.up.count.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	close(release)
	wg.Wait()
	close(results)
	count := map[string]int{}
	for r := range results {
		count[r]++
	}
	if f.up.count.Load() != 1 {
		t.Errorf("upstream requests %d, want 1", f.up.count.Load())
	}
	if count[ResultMiss] != 1 || count[ResultMiss]+count[ResultCoalesced]+count[ResultHit] != n {
		t.Errorf("results %v", count)
	}
}

// TestNotStoredAnswers is Spec 6.6 "Single flight" and steps 9 and 10:
// Cache-Control no-store or private, a 429 or 403 with Retry-After, and
// another status go to the client unchanged and are not stored; the key
// gets the mark uncacheable for 60 s; each later request sends its own
// upstream request.
func TestNotStoredAnswers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		hdr    [2]string
	}{
		{"no-store", 200, [2]string{"Cache-Control", "no-store"}},
		{"private", 200, [2]string{"Cache-Control", "public, private"}},
		{"429", 429, [2]string{"Retry-After", "7"}},
		{"403", 403, [2]string{"Retry-After", "9"}},
		{"451", 451, [2]string{"X-Reason", "legal"}},
		{"Vary star", 200, [2]string{"Vary", "*"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(tc.hdr[0], tc.hdr[1])
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "body")
			})
			resp, body := f.get(nodeTar)
			expect(t, resp, tc.status, ResultBypass)
			if body != "body" || resp.Header.Get(tc.hdr[0]) != tc.hdr[1] {
				t.Errorf("answer %q %v", body, resp.Header)
			}
			if use, _ := f.store.Usage(); len(use) != 0 {
				t.Errorf("stored: %v", use)
			}
			// The mark is on the key of step 4: the plain key (Spec 6.4,
			// empty varyHash) while the URL has no stored variant.
			if !f.h.isUncacheable(Key("https://nodejs.org/dist/v20.1.0/node-v20.1.0.tar.xz", "")) {
				t.Error("no mark uncacheable")
			}
			f.get(nodeTar)
			if f.up.count.Load() != 2 {
				t.Errorf("upstream %d", f.up.count.Load())
			}
			f.clock.Add(UncacheableFor)
			if f.h.isUncacheable(Key("https://nodejs.org/dist/v20.1.0/node-v20.1.0.tar.xz", "")) {
				t.Error("the mark lasts more than 60 s")
			}
		})
	}
}

// TestNotStoredWaiters is Spec 6.6 "Single flight": when the leader gets
// an answer that depot-http does not store, each waiter sends its own
// upstream request under the host budget.
func TestNotStoredWaiters(t *testing.T) {
	release := make(chan struct{})
	var first atomic.Bool
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if first.CompareAndSwap(false, true) {
			<-release
		}
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, "x")
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			resp, body := f.get(nodeTar)
			if resp.StatusCode != 200 || body != "x" {
				t.Errorf("%d %q", resp.StatusCode, body)
			}
		})
	}
	for f.up.count.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	close(release)
	wg.Wait()
	if f.up.count.Load() != 4 {
		t.Errorf("upstream %d, want one for each client", f.up.count.Load())
	}
}

// TestMaxObjectBytes is Spec 6.6 "Store rules" and "Single flight": a body
// above depot.http.maxObjectBytes goes to the client and is not stored
// (bypass), with or without a Content-Length.
func TestMaxObjectBytes(t *testing.T) {
	big := strings.Repeat("z", 3000)
	for _, withLength := range []bool{true, false} {
		t.Run(fmt.Sprintf("Content-Length %v", withLength), func(t *testing.T) {
			f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if withLength {
					w.Header().Set("Content-Length", strconv.Itoa(len(big)))
					_, _ = io.WriteString(w, big)
					return
				}
				for i := 0; i < len(big); i += 500 {
					_, _ = io.WriteString(w, big[i:i+500])
					w.(http.Flusher).Flush()
				}
			}, func(o *Options, _ *UpstreamOptions) { o.MaxObjectBytes = 1000 })
			resp, body := f.get(nodeTar)
			expect(t, resp, 200, ResultBypass)
			if body != big {
				t.Errorf("body of %d bytes, want %d", len(body), len(big))
			}
			if use, _ := f.store.Usage(); len(use) != 0 {
				t.Errorf("stored: %v", use)
			}
		})
	}
}

// TestDiskWriteFailure is Spec 6.6 "Storage and eviction" and Spec 6.9: a
// failed disk write serves the answer without a store (bypass).
func TestDiskWriteFailure(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		for range 4 {
			_, _ = io.WriteString(w, strings.Repeat("d", 100))
			w.(http.Flusher).Flush()
		}
	})
	var writes atomic.Int64
	f.store.SetWriteFailure(func() error {
		if writes.Add(1) > 1 {
			return errors.New("disk full")
		}
		return nil
	})
	resp, body := f.get(nodeTar)
	expect(t, resp, 200, ResultBypass)
	if body != strings.Repeat("d", 400) {
		t.Errorf("body of %d bytes", len(body))
	}
	if use, _ := f.store.Usage(); len(use) != 0 {
		t.Errorf("stored: %v", use)
	}
}

// TestRedirects is UT-16 (redirect allowlist) and FR-DEPOT-007: depot-http
// follows redirects to the host of the entry and its redirectTargets, and
// stores the body of the last target under the key of the original URL;
// another target gets 502 redirect-not-allowed; more than redirectMaxHops
// redirects get 502 too-many-redirects. The signed redirect URL is never a
// key and never in the log.
func TestRedirects(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host == "github.com" && r.URL.Path == "/o/r/releases/download/v1/tool.tgz":
			http.Redirect(w, r, "https://release-assets.githubusercontent.com/asset/1?sig=secret", http.StatusFound)
		case r.Host == "release-assets.githubusercontent.com":
			_, _ = io.WriteString(w, "tool-bytes")
		case r.URL.Path == "/o/r/releases/download/v1/evil.tgz":
			http.Redirect(w, r, "https://evil.example/x?sig=secret", http.StatusFound)
		case r.URL.Path == "/o/r/releases/download/v1/http.tgz":
			http.Redirect(w, r, "http://objects.githubusercontent.com/x", http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/o/r/releases/download/loop/"):
			n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/o/r/releases/download/loop/"))
			http.Redirect(w, r, fmt.Sprintf("/o/r/releases/download/loop/%d", n+1), http.StatusFound)
		}
	})
	resp, body := f.get("/m/github.com/o/r/releases/download/v1/tool.tgz")
	expect(t, resp, 200, ResultMiss)
	if body != "tool-bytes" {
		t.Errorf("body %q", body)
	}
	if _, ok := f.store.Peek(Key("https://github.com/o/r/releases/download/v1/tool.tgz", "")); !ok {
		t.Error("not stored under the original URL")
	}
	resp, _ = f.get("/m/github.com/o/r/releases/download/v1/tool.tgz")
	expect(t, resp, 200, ResultHit)

	for path, code := range map[string]string{
		"/m/github.com/o/r/releases/download/v1/evil.tgz": CodeRedirectNotAllowed,
		"/m/github.com/o/r/releases/download/v1/http.tgz": CodeRedirectNotAllowed,
		"/m/github.com/o/r/releases/download/loop/0":      CodeTooManyRedirects,
	} {
		resp, body := f.get(path)
		expect(t, resp, 502, ResultError)
		if !strings.Contains(body, code) {
			t.Errorf("%s: %q", path, body)
		}
	}
	if strings.Contains(f.log.String(), "secret") {
		t.Error("the log has a signed redirect URL")
	}
	if !strings.Contains(f.log.String(), "evil.example") {
		t.Error("the log does not name the refused redirect host (Spec 10.10.9)")
	}
}

// TestOSVLatestTwoHops is the OSV part of IT-13 (Spec 6.6 "Redirects"): the
// latest URL answers 302 to the tag URL on github.com, which answers 302
// to release-assets.githubusercontent.com; the body is stored under the
// latest URL.
func TestOSVLatestTwoHops(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/renovatebot/osv-offline/releases/latest/download/osv-offline.zip":
			http.Redirect(w, r, "https://github.com/renovatebot/osv-offline/releases/download/v1.7.0/osv-offline.zip", http.StatusFound)
		case r.URL.Path == "/renovatebot/osv-offline/releases/download/v1.7.0/osv-offline.zip":
			http.Redirect(w, r, "https://release-assets.githubusercontent.com/github-production-release-asset/1?X-Amz-Signature=s", http.StatusFound)
		case r.Host == "release-assets.githubusercontent.com":
			_, _ = io.WriteString(w, "PK-osv")
		}
	})
	p := "/m/github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip"
	resp, body := f.get(p)
	expect(t, resp, 200, ResultMiss)
	if body != "PK-osv" || f.up.count.Load() != 3 {
		t.Errorf("%q, %d upstream requests", body, f.up.count.Load())
	}
	e, ok := f.store.Peek(Key("https://github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip", ""))
	if !ok || e.FreshUntil.Sub(e.StoredAt) != time.Hour || e.StaleIfErrorUntil.Sub(e.StoredAt) != 24*time.Hour {
		t.Errorf("osv entry %+v", e)
	}
	if f.requests("github.com", ResultMiss) != 1 {
		t.Error("miss count")
	}
	if n := counterValue(f.m.UpstreamRequests.WithLabelValues("github.com", "302")); n != 2 {
		t.Errorf("upstream 302 count %v", n)
	}
}

// TestVaryAccept is Spec 6.4: the response Vary: Accept puts the hash of
// the Accept value into the key; a request with another Accept is another
// entry.
func TestVaryAccept(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "Accept-Encoding, Accept")
		_, _ = io.WriteString(w, "as "+r.Header.Get("Accept"))
	})
	_, body := f.get(nodeIndex, "Accept", "application/json")
	if body != "as application/json" {
		t.Errorf("%q", body)
	}
	resp, body := f.get(nodeIndex, "Accept", "text/plain")
	expect(t, resp, 200, ResultMiss)
	if body != "as text/plain" {
		t.Errorf("%q", body)
	}
	resp, body = f.get(nodeIndex, "Accept", "application/json")
	expect(t, resp, 200, ResultHit)
	if body != "as application/json" {
		t.Errorf("%q", body)
	}
	if _, ok := f.store.Peek(Key("https://nodejs.org/dist/index.json", VaryHash("text/plain"))); !ok {
		t.Error("no variant key")
	}
}

// TestHeadMiss is Spec 6.6: a HEAD miss goes upstream as HEAD and is not
// stored.
func TestHeadMiss(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("method %s", r.Method)
		}
		w.Header().Set("Content-Length", "5")
	})
	resp, _ := f.do(http.MethodHead, nodeTar)
	expect(t, resp, 200, ResultBypass)
	if use, _ := f.store.Usage(); len(use) != 0 {
		t.Error("HEAD stored")
	}
}

// TestMergeConfidenceOff is Spec 6.6 "Listeners and paths": with
// depot.mergeConfidence.enabled: false (Options.MergeConfidence nil), each
// /mc/ path gets the plain 404 and sends no upstream request.
func TestMergeConfidenceOff(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {})
	for _, p := range []string{"/mc/api/mc/availability", "/mc/api/mc/json/npm/x/1/2", "/mc", "/mc/", "/other"} {
		resp, body := f.get(p)
		if resp.StatusCode != 404 || body != "404 page not found\n" {
			t.Errorf("%s: %d %q", p, resp.StatusCode, body)
		}
	}
	if f.up.count.Load() != 0 {
		t.Error("upstream request")
	}
}

// TestMergeConfidenceSeam is Spec 6.6 and Spec 6.12: with the switch on,
// each /mc/ path (also /mc, a query and any method) goes to the proxy with
// the raw request target and the route /mc/{path...}; other paths do not.
func TestMergeConfidenceSeam(t *testing.T) {
	type seen struct{ method, uri, pattern string }
	var mu sync.Mutex
	var got []seen
	mc := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, seen{r.Method, r.RequestURI, r.Pattern})
		mu.Unlock()
		w.WriteHeader(http.StatusTeapot)
	})
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {}, func(o *Options, _ *UpstreamOptions) {
		o.MergeConfidence = mc
	})
	targets := []string{"/mc/api/mc/availability", "/mc/api/mc/json/npm/@a%2fb/1/2", "/mc", "/mc/x?y=1"}
	for _, p := range targets {
		if resp, _ := f.get(p); resp.StatusCode != http.StatusTeapot {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/mc/api/mc/availability", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTeapot {
		t.Errorf("POST: %d", resp.StatusCode)
	}
	for _, p := range []string{"/mcx", "/other", "/m"} {
		if resp, _ := f.get(p); resp.StatusCode != 404 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != len(targets)+1 {
		t.Fatalf("proxy calls %v", got)
	}
	for i, p := range targets {
		if got[i].uri != p || got[i].pattern != RouteMC || got[i].method != http.MethodGet {
			t.Errorf("call %d: %+v", i, got[i])
		}
	}
	if got[len(targets)].method != http.MethodPost {
		t.Errorf("POST call: %+v", got[len(targets)])
	}
	if f.up.count.Load() != 0 {
		t.Error("mirror upstream request")
	}
}

// TestHostLabelCap is Spec 6.10: the label host has the allowlist hosts
// only; a request for another host counts as other.
func TestHostLabelCap(t *testing.T) {
	hosts := []config.DepotHost{}
	for i := range MaxHostLabels + 2 {
		hosts = append(hosts, config.DepotHost{Host: fmt.Sprintf("h%d.example", i), OtherPaths: "pass"})
	}
	a, err := NewAllowlist(hosts, config.Budget{Concurrency: 1})
	if err != nil {
		t.Fatal(err)
	}
	l := newHostLabels(a)
	for i := range MaxHostLabels {
		if got := l.label(fmt.Sprintf("h%d.example", i)); got != fmt.Sprintf("h%d.example", i) {
			t.Fatalf("label %q", got)
		}
	}
	if l.label(fmt.Sprintf("h%d.example", MaxHostLabels)) != HostOther || l.label("evil.example") != HostOther {
		t.Error("no cap")
	}
	if l.label("h0.example") != "h0.example" {
		t.Error("a known host lost its label")
	}
}

// TestProxyVariablesIgnored is Spec 6.6 "Upstream address guard":
// depot-http ignores HTTP_PROXY, HTTPS_PROXY and NO_PROXY and dials the
// upstream direct.
func TestProxyVariablesIgnored(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxy.invalid:3128")
	t.Setenv("HTTP_PROXY", "http://proxy.invalid:3128")
	var dialed []string
	var mu sync.Mutex
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "direct") },
		func(_ *Options, u *UpstreamOptions) {
			inner := u.Dial
			u.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				mu.Lock()
				dialed = append(dialed, addr)
				mu.Unlock()
				return inner(ctx, network, addr)
			}
		})
	if f.h.o.Upstream.Transport().Proxy != nil {
		t.Error("the transport has a proxy function")
	}
	resp, body := f.get(nodeIndex)
	if resp.StatusCode != 200 || body != "direct" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 1 || dialed[0] != "nodejs.org:443" {
		t.Errorf("dialed %v", dialed)
	}
}

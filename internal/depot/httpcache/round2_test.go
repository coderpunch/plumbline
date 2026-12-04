package httpcache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// revalidationUpstream answers the conditional GET of nodeIndex with 304
// after onConditional ran, and each other GET with the body "index".
func revalidationUpstream(onConditional func()) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			onConditional()
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = io.WriteString(w, "index")
	}
}

// Spec 6.6 "Request handling" steps 6 and 8 and "Admin API and deletion" (a
// purge is safe at any time): a purge between the conditional request and
// its 304 is no upstream error. depot-http sends the GET again without
// validators in the same flight and serves its answer.
func TestRevalidationPurgedDuringFlight(t *testing.T) {
	var f *fixture
	f = newFixture(t, revalidationUpstream(func() {
		if _, err := f.store.DeleteHost(context.Background(), "nodejs.org"); err != nil {
			t.Error(err)
		}
	}))
	f.get(nodeIndex)
	f.clock.Add(6 * time.Minute) // past the 5 min of the class index
	resp, body := f.get(nodeIndex)
	expect(t, resp, 200, ResultMiss)
	if body != "index" {
		t.Errorf("body %q", body)
	}
	if got := f.up.count.Load(); got != 3 {
		t.Errorf("upstream %d, want the store, the conditional GET and one GET without validators", got)
	}
	if reqs := f.up.requests(); len(reqs) == 3 && reqs[2].Header.Get("If-None-Match") != "" {
		t.Error("the GET after the purge sent validators")
	}
	if f.requests("nodejs.org", ResultError) != 0 {
		t.Error("a purge during a revalidation counted error")
	}
	if _, ok := f.store.Peek(Key("https://nodejs.org/dist/index.json", "")); !ok {
		t.Error("the answer of the new GET is not stored")
	}
}

// Spec 6.6 steps 6 and 7: an entry that went (a purge or the LRU) between
// the store or the 304 and the read of the answer is no upstream error; the
// request fetches once more without validators.
func TestFinishEntryGone(t *testing.T) {
	f := newFixture(t, revalidationUpstream(func() {}))
	for _, kind := range []outcomeKind{kindStored, kindRevalidated} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, nodeIndex, nil)
		var again int
		res := f.h.finish(rec, r, outcome{kind: kind, key: Key("https://nodejs.org/dist/index.json", "gone"), result: ResultRevalidated}, false,
			func() outcome {
				again++
				return f.h.fetch(context.Background(), mirrorRequest{host: "nodejs.org", entry: f.h.o.Allowlist.Lookup("nodejs.org"),
					class: ClassIndex, normalized: "https://nodejs.org/dist/index.json"}, nil, Key("https://nodejs.org/dist/index.json", ""))
			})
		if rec.Code != 200 || res != ResultMiss || rec.Body.String() != "index" || again != 1 {
			t.Errorf("kind %d: %d %q %q, fetches %d; want 200 miss after one own fetch", kind, rec.Code, res, rec.Body.String(), again)
		}
		if err := f.store.Delete(context.Background(), Key("https://nodejs.org/dist/index.json", "")); err != nil {
			t.Fatal(err)
		}
	}
	// A stale entry that went: the upstream failed, so 502 stays.
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, nodeIndex, nil)
	res := f.h.finish(rec, r, outcome{kind: kindStale, key: "gone", result: ResultStale}, true,
		func() outcome { t.Error("a gone stale entry fetched again"); return outcome{} })
	if rec.Code != http.StatusBadGateway || res != ResultError {
		t.Errorf("gone stale entry: %d %q", rec.Code, res)
	}
}

// Spec 6.9 row "depot-http disk full or write error: serve without store,
// effect on jobs none": a 304 whose metadata write fails serves the stored
// body (revalidated), logs the store write failure and counts no error.
func TestRevalidationMetaWriteFailure(t *testing.T) {
	f := newFixture(t, revalidationUpstream(func() {}))
	f.get(nodeIndex)
	before, _ := f.store.Peek(Key("https://nodejs.org/dist/index.json", ""))
	f.clock.Add(6 * time.Minute)
	f.store.SetWriteFailure(func() error { return errors.New("no space left on device") })
	resp, body := f.get(nodeIndex)
	expect(t, resp, 200, ResultRevalidated)
	if body != "index" {
		t.Errorf("body %q", body)
	}
	if f.requests("nodejs.org", ResultError) != 0 {
		t.Error("a failed metadata write counted error")
	}
	if !strings.Contains(f.log.String(), "depot-http store write failed; serving without a store") {
		t.Errorf("no store write log: %s", f.log.String())
	}
	if strings.Contains(f.log.String(), "upstream request failed") {
		t.Errorf("a store failure was logged as an upstream failure: %s", f.log.String())
	}
	after, _ := f.store.Peek(Key("https://nodejs.org/dist/index.json", ""))
	if !after.FreshUntil.Equal(before.FreshUntil) {
		t.Error("the fresh time changed without a metadata file")
	}
}

// Spec 10.4.6 ("error is a client request that ended with 502 or 504"), Spec
// 6.6 step 8: a client that goes away during an upstream request on its own
// context (the pass class, the mark uncacheable) is no upstream error: no
// result error, no upstream code error, no upstream failure in the log.
func TestClientGoneIsNoUpstreamError(t *testing.T) {
	var mode atomic.Value
	mode.Store("")
	got := make(chan struct{}, 4)
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == "429" {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		got <- struct{}{}
		<-r.Context().Done()
	})
	for _, tc := range []struct{ name, path, setup string }{
		{"pass class", "/m/nodejs.org/download/release/x", ""},
		{"mark uncacheable", nodeTar, "429"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != "" {
				mode.Store(tc.setup)
				resp, _ := f.get(tc.path)
				expect(t, resp, 429, ResultBypass)
				mode.Store("")
			}
			before := totalRequests(f, "nodejs.org")
			ctx, cancel := context.WithCancel(context.Background())
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, f.srv.URL+tc.path, nil)
			done := make(chan struct{})
			go func() {
				defer close(done)
				if resp, err := http.DefaultClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}()
			<-got
			cancel()
			<-done
			// The handler ends after the client: wait until no upstream
			// request of nodejs.org is in flight.
			deadline := time.Now().Add(5 * time.Second)
			for counterValue(f.m.UpstreamInflight.WithLabelValues("nodejs.org")) != 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(100 * time.Millisecond)
			if n := f.requests("nodejs.org", ResultError); n != 0 {
				t.Errorf("result error %v for a client that went away", n)
			}
			if n := counterValue(f.m.UpstreamRequests.WithLabelValues("nodejs.org", "error")); n != 0 {
				t.Errorf("upstream code error %v for a client that went away", n)
			}
			if strings.Contains(f.log.String(), "upstream request failed") {
				t.Errorf("log: %s", f.log.String())
			}
			if after := totalRequests(f, "nodejs.org"); after != before {
				t.Errorf("a request without an answer counted a result: %v -> %v", before, after)
			}
		})
	}
}

// Spec 6.6 ("A HEAD request uses the GET entry. A HEAD miss goes upstream as
// HEAD.") and Spec 6.9 (upstream 5xx, timeout or connection error: serve a
// stale entry inside stale-if-error): a HEAD of a stored entry past its
// fresh time serves the entry (stale, no body) when the upstream fails.
func TestHeadStaleIfError(t *testing.T) {
	var mode atomic.Value
	mode.Store("ok")
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		case "slow":
			time.Sleep(400 * time.Millisecond)
		default:
			w.Header().Set("Content-Type", "application/zip")
			_, _ = io.WriteString(w, "osv-data")
		}
	}, func(_ *Options, u *UpstreamOptions) { u.HeaderTimeout = 200 * time.Millisecond })
	osv := "/m/github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip"
	f.get(osv)
	f.clock.Add(2 * time.Hour) // past the 1 h of osv, inside 1 h + 23 h
	for _, m := range []string{"500", "slow"} {
		mode.Store(m)
		resp, body := f.do(http.MethodHead, osv)
		expect(t, resp, 200, ResultStale)
		if body != "" || resp.ContentLength != int64(len("osv-data")) || resp.Header.Get("Content-Type") != "application/zip" {
			t.Errorf("%s: HEAD stale: body %q, length %d, type %q", m, body, resp.ContentLength, resp.Header.Get("Content-Type"))
		}
	}
	if f.requests("github.com", ResultError) != 0 || f.requests("github.com", ResultStale) != 2 {
		t.Error("stale and error counts")
	}
	// Outside stale-if-error a timeout stays 504 error.
	f.clock.Add(23 * time.Hour)
	mode.Store("slow")
	resp, _ := f.do(http.MethodHead, osv)
	expect(t, resp, 504, ResultError)
	// The upstream works again: the HEAD goes upstream (bypass).
	mode.Store("ok")
	resp, _ = f.do(http.MethodHead, osv)
	expect(t, resp, 200, ResultBypass)
}

// totalRequests sums plumbline_depot_http_requests_total of host over each
// result.
func totalRequests(f *fixture, host string) float64 {
	var n float64
	for _, r := range []string{ResultHit, ResultMiss, ResultRevalidated, ResultStale, ResultCoalesced,
		ResultBypass, ResultNegative, ResultRefused, ResultError} {
		n += f.requests(host, r)
	}
	return n
}

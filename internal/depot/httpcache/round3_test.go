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

// Spec 6.6 "Store rules" (a body that depot-http does not store goes to the
// client, result bypass), "Storage and eviction" (the LRU deletes the least
// recently used entries when the store is over its limit) and Spec 6.9
// (serve without a store): a body above depot.http.cacheMaxBytes but not
// above depot.http.maxObjectBytes is served as bypass after one upstream
// GET. It is not stored and evicts no other entry.
func TestBodyAboveStoreLimit(t *testing.T) {
	big := strings.Repeat("x", 200)
	small, err := OpenStore(t.TempDir(), 64, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := small.Load(); err != nil {
		t.Fatal(err)
	}
	var evicted atomic.Int64
	small.OnEvict = func(n int) { evicted.Add(int64(n)) }
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/index.json"):
			_, _ = io.WriteString(w, "index")
		case strings.HasSuffix(r.URL.Path, "-chunked.tar.xz"):
			// No Content-Length: two flushed chunks.
			_, _ = io.WriteString(w, big[:100])
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, big[100:])
		default:
			_, _ = io.WriteString(w, big)
		}
	}, func(o *Options, _ *UpstreamOptions) { o.Store = small })
	f.store = small
	f.get(nodeIndex)
	indexKey := Key("https://nodejs.org/dist/index.json", "")
	if _, ok := small.Peek(indexKey); !ok {
		t.Fatal("the small entry is not stored")
	}
	for _, path := range []string{nodeTar, "/m/nodejs.org/dist/v20.1.0/node-v20.1.0-chunked.tar.xz"} {
		before := f.up.count.Load()
		resp, body := f.get(path)
		expect(t, resp, 200, ResultBypass)
		if body != big {
			t.Errorf("%s: body of %d bytes, want %d", path, len(body), len(big))
		}
		if n := f.up.count.Load() - before; n != 1 {
			t.Errorf("%s: %d upstream requests, want 1", path, n)
		}
		if _, ok := small.Peek(Key("https://nodejs.org"+strings.TrimPrefix(path, "/m/nodejs.org"), "")); ok {
			t.Errorf("%s: a body above the store limit is stored", path)
		}
	}
	if _, ok := small.Peek(indexKey); !ok {
		t.Error("a body above the store limit evicted another entry")
	}
	if n := evicted.Load(); n != 0 {
		t.Errorf("%d evictions, want 0", n)
	}
	if f.requests("nodejs.org", ResultError) != 0 || f.requests("nodejs.org", ResultBypass) != 2 {
		t.Errorf("results: error %v, bypass %v; want 0 and 2",
			f.requests("nodejs.org", ResultError), f.requests("nodejs.org", ResultBypass))
	}
}

// Spec 6.6 "Storage and eviction" and Spec 6.9: a commit of an entry above
// the store limit is refused before the renames; the other entries stay.
func TestCommitAboveStoreLimit(t *testing.T) {
	s, err := OpenStore(t.TempDir(), 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	keep := &Entry{Key: Key("https://nodejs.org/a", ""), URL: "https://nodejs.org/a", Status: 200, Header: http.Header{}}
	if err := s.Put(ctx, keep, strings.NewReader("small")); err != nil {
		t.Fatal(err)
	}
	tooBig := &Entry{Key: Key("https://nodejs.org/b", ""), URL: "https://nodejs.org/b", Status: 200, Header: http.Header{}}
	if err := s.Put(ctx, tooBig, strings.NewReader("eleven byte")); !errors.Is(err, ErrAboveStoreLimit) {
		t.Errorf("Put above the limit: %v, want ErrAboveStoreLimit", err)
	}
	if _, ok := s.Peek(keep.Key); !ok {
		t.Error("a refused commit evicted another entry")
	}
	if _, ok := s.Peek(tooBig.Key); ok {
		t.Error("an entry above the store limit is stored")
	}
}

// Spec 10.4.6 plumbline_depot_http_requests_total: "A request whose client
// goes away before depot-http answers is not counted." This holds for the
// single flight too: a leader whose client went away during the upstream
// body, and a waiter whose client went away while the leader fetched, count
// no result and no admin stats count. The flight still stores the entry.
func TestClientGoneInFlight(t *testing.T) {
	body := strings.Repeat("t", 100)
	for _, tc := range []struct {
		name   string
		waiter bool
	}{{"leader", false}, {"waiter", true}} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{}, 1)
			release := make(chan struct{})
			f := newFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "100")
				_, _ = io.WriteString(w, body[:50])
				w.(http.Flusher).Flush()
				started <- struct{}{}
				<-release
				_, _ = io.WriteString(w, body[50:])
			})
			// A server whose handler reports its request context and its end.
			ctxs := make(chan context.Context, 2)
			ended := make(chan struct{}, 2)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctxs <- r.Context()
				f.h.ServeHTTP(w, r)
				ended <- struct{}{}
			}))
			t.Cleanup(srv.Close)
			send := func(ctx context.Context) chan *http.Response {
				out := make(chan *http.Response, 1)
				go func() {
					req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+nodeTar, nil)
					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						out <- nil
						return
					}
					_, _ = io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					out <- resp
				}()
				return out
			}
			goneCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var leaderResp chan *http.Response
			if tc.waiter {
				leaderResp = send(context.Background())
				<-ctxs
				<-started
			}
			goneResp := send(goneCtx)
			serverCtx := <-ctxs
			if !tc.waiter {
				<-started
			} else {
				// The waiter reaches the flight: it does no upstream request.
				time.Sleep(100 * time.Millisecond)
			}
			cancel()
			<-goneResp
			<-serverCtx.Done()
			close(release)
			<-ended
			if tc.waiter {
				<-ended
				if resp := <-leaderResp; resp == nil || resp.StatusCode != 200 || resp.Header.Get(HeaderDepot) != ResultMiss {
					t.Errorf("leader answer %v, want 200 miss", resp)
				}
			}
			want := 0.0
			if tc.waiter {
				want = 1 // the leader: miss
			}
			if n := totalRequests(f, "nodejs.org"); n != want {
				t.Errorf("%v results counted, want %v (miss %v, coalesced %v, error %v)", n, want,
					f.requests("nodejs.org", ResultMiss), f.requests("nodejs.org", ResultCoalesced), f.requests("nodejs.org", ResultError))
			}
			f.h.stats.mu.Lock()
			var hits, misses, errs int64
			if c := f.h.stats.hosts["nodejs.org"]; c != nil {
				hits, misses, errs = int64(c.Hit), int64(c.Miss), int64(c.Error)
			}
			f.h.stats.mu.Unlock()
			if hits != 0 || errs != 0 || misses != int64(want) {
				t.Errorf("admin stats hit %d miss %d error %d, want 0 %v 0", hits, misses, errs, want)
			}
			if f.up.count.Load() != 1 {
				t.Errorf("%d upstream requests, want 1", f.up.count.Load())
			}
			if _, ok := f.store.Peek(Key("https://nodejs.org/dist/v20.1.0/node-v20.1.0.tar.xz", "")); !ok {
				t.Error("the flight did not store the entry")
			}
		})
	}
}

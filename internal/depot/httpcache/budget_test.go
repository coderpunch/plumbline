package httpcache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
)

// countingBudget counts the tokens that the handler takes.
type countingBudget struct {
	inner  Budget
	tokens atomic.Int64
}

func (b *countingBudget) Acquire(ctx context.Context, host string) (func(), time.Duration, error) {
	b.tokens.Add(1)
	return b.inner.Acquire(ctx, host)
}

// TestBudgetCountsMissesOnly is D3 (FR-DEPOT-009, Spec 6.6 "Per-host
// budgets"): a load of hits and misses; only upstream requests (misses,
// revalidations, pass) take a token of the host budget, hits take none.
func TestBudgetCountsMissesOnly(t *testing.T) {
	var cb *countingBudget
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.URL.Path) },
		func(o *Options, _ *UpstreamOptions) {
			cb = &countingBudget{inner: NewHostBudget(o.Allowlist, o.DefaultBudget, o.Now)}
			o.Budget = cb
		})
	const files = 5
	for i := range files {
		for range 10 {
			resp, _ := f.get(fmt.Sprintf("/m/nodejs.org/dist/v%d.0.0/node.tar.xz", i))
			if resp.StatusCode != 200 {
				t.Fatalf("status %d", resp.StatusCode)
			}
		}
	}
	f.get("/m/nodejs.org/download/x") // pass: one token
	up := f.up.count.Load()
	if up != files+1 {
		t.Errorf("upstream requests %d, want %d", up, files+1)
	}
	if cb.tokens.Load() != up {
		t.Errorf("tokens %d for %d upstream requests: hits took tokens", cb.tokens.Load(), up)
	}
	if f.requests("nodejs.org", ResultHit) != files*9 {
		t.Errorf("hits %v", f.requests("nodejs.org", ResultHit))
	}
}

// TestBudgetRate is D3 and Spec 6.6: with requestsPerSecond 1 (burst 1) a
// second miss waits; when the wait reaches depot.http.maxQueueWait the
// answer is 429 budget-exceeded with Retry-After in whole seconds (at least
// 1). Hits of the same host are served while the budget is empty.
func TestBudgetRate(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "x") },
		func(o *Options, _ *UpstreamOptions) {
			hosts := defaultHosts()
			hosts[2].Budget = &config.Budget{Concurrency: 4, RequestsPerSecond: 0.5}
			o.Allowlist, _ = NewAllowlist(hosts, o.DefaultBudget)
			o.MaxQueueWait = 100 * time.Millisecond
		})
	resp, _ := f.get(nodeIndex)
	expect(t, resp, 200, ResultMiss)
	resp, body := f.get(nodeTar)
	expect(t, resp, 429, ResultRefused)
	if resp.Header.Get("Retry-After") != "2" || !strings.Contains(body, CodeBudgetExceeded) {
		t.Errorf("Retry-After %q body %q", resp.Header.Get("Retry-After"), body)
	}
	for range 20 {
		resp, _ := f.get(nodeIndex)
		expect(t, resp, 200, ResultHit)
	}
	if f.up.count.Load() != 1 {
		t.Errorf("upstream %d", f.up.count.Load())
	}
	if n := counterValue(f.m.BudgetWait.WithLabelValues("nodejs.org").(prometheus.Metric)); n != 2 {
		t.Errorf("budget waits observed %v, want 2", n)
	}
}

// TestHostBudgetConcurrency is Spec 6.6: the concurrency cap of a host; a
// wait for a slot that reaches the end of ctx gives up with a Retry-After
// of at least 1 s; a host without budget gets the default.
func TestHostBudgetConcurrency(t *testing.T) {
	a, _ := NewAllowlist([]config.DepotHost{{Host: "a.example", Budget: &config.Budget{Concurrency: 2}}}, config.Budget{Concurrency: 1})
	b := NewHostBudget(a, config.Budget{Concurrency: 1}, nil)
	r1, _, err1 := b.Acquire(context.Background(), "a.example")
	r2, _, err2 := b.Acquire(context.Background(), "a.example")
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, ra, err := b.Acquire(ctx, "a.example"); !errors.Is(err, ErrBudgetExceeded) || ra < time.Second {
		t.Errorf("third slot: %v %v", ra, err)
	}
	r1()
	r1() // a second release does nothing
	r3, _, err := b.Acquire(context.Background(), "a.example")
	if err != nil {
		t.Fatal(err)
	}
	r2()
	r3()
	// The default budget: concurrency 1 for a host outside the list.
	d1, _, _ := b.Acquire(context.Background(), "other.example")
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	if _, _, err := b.Acquire(ctx2, "other.example"); err == nil {
		t.Error("the default concurrency was not applied")
	}
	d1()
}

// TestHostBudgetClock is Spec 6.6: the token bucket uses its clock (the
// *At methods), with the burst equal to the rate; a token returns after
// 1/rate.
func TestHostBudgetClock(t *testing.T) {
	c := newClock()
	a, _ := NewAllowlist([]config.DepotHost{{Host: "a.example", Budget: &config.Budget{Concurrency: 10, RequestsPerSecond: 2}}}, config.Budget{Concurrency: 1})
	b := NewHostBudget(a, config.Budget{Concurrency: 1}, c.Now)
	short := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		rel, _, err := b.Acquire(ctx, "a.example")
		if rel != nil {
			rel()
		}
		return err
	}
	if short() != nil || short() != nil {
		t.Fatal("the burst of 2 is not available")
	}
	if short() == nil {
		t.Error("a third token without time")
	}
	c.Add(500 * time.Millisecond)
	if short() != nil {
		t.Error("no token after 1/rate")
	}
}

// TestPerWriteDeadline is C-4 (Spec 7.1, ADR-030): depot-http has no server
// limit before the first write, and the handler moves its write deadline
// forward at each write. A request that waits longer than the deadline in
// the budget queue and then streams for longer than the deadline in total
// succeeds. The test scales the times: deadline 300 ms, queue wait about
// 1 s, a body of 6 chunks 150 ms apart (Spec 7.1 values: 60 s for each
// write; the 35 s queue wait of C-4 is inside maxQueueWait).
func TestPerWriteDeadline(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		for range 6 {
			_, _ = io.WriteString(w, "chunk")
			w.(http.Flusher).Flush()
			time.Sleep(150 * time.Millisecond)
		}
	}, func(o *Options, _ *UpstreamOptions) {
		hosts := defaultHosts()
		hosts[2].Budget = &config.Budget{Concurrency: 4, RequestsPerSecond: 1}
		o.Allowlist, _ = NewAllowlist(hosts, o.DefaultBudget)
		o.MaxQueueWait = 5 * time.Second
	})
	srv := httptest.NewServer(PerWriteDeadline(300*time.Millisecond, f.h))
	defer srv.Close()
	get := func() (int, string, time.Duration) {
		start := time.Now()
		resp, err := http.Get(srv.URL + "/m/nodejs.org/download/release/x")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("body: %v", err)
		}
		return resp.StatusCode, string(b), time.Since(start)
	}
	if code, body, _ := get(); code != 200 || body != strings.Repeat("chunk", 6) {
		t.Fatalf("first: %d %q", code, body)
	}
	code, body, took := get()
	if code != 200 || body != strings.Repeat("chunk", 6) {
		t.Errorf("after the queue wait: %d %q", code, body)
	}
	if took < 900*time.Millisecond {
		t.Errorf("the second request did not wait in the budget queue (%v)", took)
	}
}

// TestHostBudgetZeroWait is Spec 6.6 "Per-host budgets" and Spec 9.2
// depot.http.maxQueueWait (min 0s): a 429 comes only after a wait over the
// budget. With a wait of 0 and a free budget, each request gets its slot
// and its token at once; none is refused.
func TestHostBudgetZeroWait(t *testing.T) {
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		budget config.Budget
	}{
		{"no rate limit", config.Budget{Concurrency: 16}},
		{"tokens free", config.Budget{Concurrency: 16, RequestsPerSecond: 1000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := NewAllowlist([]config.DepotHost{{Host: "a.example", Budget: &tc.budget}}, config.Budget{Concurrency: 1})
			b := NewHostBudget(a, config.Budget{Concurrency: 1}, func() time.Time { return at })
			refused := 0
			for range 200 {
				ctx, cancel := context.WithTimeout(context.Background(), 0)
				release, _, err := b.Acquire(ctx, "a.example")
				cancel()
				if err != nil {
					refused++
					continue
				}
				release()
			}
			if refused != 0 {
				t.Errorf("%d of 200 requests refused with a free budget and a wait of 0", refused)
			}
		})
	}
	// Over the budget, a wait of 0 refuses at once.
	a, _ := NewAllowlist([]config.DepotHost{{Host: "a.example", Budget: &config.Budget{Concurrency: 1}}}, config.Budget{Concurrency: 1})
	b := NewHostBudget(a, config.Budget{Concurrency: 1}, nil)
	release, _, err := b.Acquire(context.Background(), "a.example")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	if _, _, err := b.Acquire(ctx, "a.example"); !errors.Is(err, ErrBudgetExceeded) {
		t.Errorf("over the budget with a wait of 0: %v, want ErrBudgetExceeded", err)
	}
}

// TestHandlerZeroQueueWait is Spec 6.6 "Per-host budgets" and Spec 9.2:
// with depot.http.maxQueueWait 0s and a free budget, misses and pass
// requests get no 429 budget-exceeded.
func TestHandlerZeroQueueWait(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.URL.Path) },
		func(o *Options, _ *UpstreamOptions) { o.MaxQueueWait = 0 })
	for i := range 40 {
		resp, _ := f.get(fmt.Sprintf("/m/nodejs.org/dist/v%d.0.0/node.tar.xz", i))
		expect(t, resp, 200, ResultMiss)
		resp, _ = f.get(fmt.Sprintf("/m/nodejs.org/download/%d", i))
		expect(t, resp, 200, ResultBypass)
	}
	if n := f.requests("nodejs.org", ResultRefused); n != 0 {
		t.Errorf("%v requests refused with a free budget", n)
	}
}

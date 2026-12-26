package webhook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform"
)

// holdVerifier counts the body bytes of the requests in Verify and holds
// each request there until gate closes. Then it refuses the signature.
type holdVerifier struct {
	mu        sync.Mutex
	held, max int64
	entered   chan struct{}
	gate      chan struct{}
}

func newHoldVerifier() *holdVerifier {
	return &holdVerifier{entered: make(chan struct{}, 256), gate: make(chan struct{})}
}

func (v *holdVerifier) Verify(_ http.Header, body []byte) (platform.Delivery, error) {
	v.mu.Lock()
	v.held += int64(len(body))
	v.max = max(v.max, v.held)
	v.mu.Unlock()
	v.entered <- struct{}{}
	<-v.gate
	v.mu.Lock()
	v.held -= int64(len(body))
	v.mu.Unlock()
	return platform.Delivery{}, fmt.Errorf("test: %w", platform.ErrBadSignature)
}

// countDB counts the transactions; no request of these tests reaches the
// insert.
type countDB struct{ begins atomic.Int64 }

func (d *countDB) Begin(context.Context) (pgx.Tx, error) {
	d.begins.Add(1)
	return nil, errors.New("no database")
}
func (d *countDB) Ping(context.Context) error { return nil }
func (d *countDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return errRow{errors.New("no database")}
}

// chunked hides the length of a body: the request has no Content-Length.
type chunked struct{ r io.Reader }

func (c chunked) Read(p []byte) (int, error) { return c.r.Read(p) }

// TestBodyBudget: Spec 11.5.1 TM-03 (a flood of requests or of large
// bodies) and Spec 4.5.1 step 1. The handler holds at most the body budget
// of request bodies in memory at the same time, before the signature check.
// A request that gets no part of the budget within the wait gets 503 with
// the result unavailable and no inbox row. A body of more than 64 KiB without
// a Content-Length counts as the cap. The budget is free again after the
// requests.
func TestBodyBudget(t *testing.T) {
	big := make([]byte, MaxBodyBytes-1) // just under the cap
	cases := []struct {
		name          string
		n             int
		body          func() io.Reader
		admit, refuse int
	}{
		{"bodies just under the cap", 6, func() io.Reader { return bytes.NewReader(big) }, 2, 4},
		{"bodies without a length", 4, func() io.Reader { return chunked{bytes.NewReader(big[:64<<10])} }, 2, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := newHoldVerifier()
			db := &countDB{}
			m, _ := metrics.NewWebhook(prometheus.NewRegistry(), []string{"github"}, MetricEvents)
			h, err := New(Options{Verifier: v, DB: db, Platform: "github", Deliveries: m.Deliveries})
			if err != nil {
				t.Fatal(err)
			}
			codes := make(chan int, c.n)
			var wg sync.WaitGroup
			for range c.n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					req := httptest.NewRequest(http.MethodPost, "/webhook", c.body())
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					codes <- rec.Code
				}()
			}
			// The refused requests end while the admitted ones wait in Verify.
			got := map[int]int{}
			deadline := time.After(10 * time.Second)
		wait:
			for got[http.StatusServiceUnavailable] < c.refuse {
				select {
				case code := <-codes:
					got[code]++
				case <-deadline:
					break wait
				}
			}
			close(v.gate)
			wg.Wait()
			close(codes)
			for code := range codes {
				got[code]++
			}
			if got[http.StatusServiceUnavailable] != c.refuse || got[http.StatusUnauthorized] != c.admit {
				t.Errorf("answers %v, want %d x 503 and %d x 401", got, c.refuse, c.admit)
			}
			if v.max > DefaultBodyBudget {
				t.Errorf("body bytes held at the same time: %d, want at most %d", v.max, DefaultBodyBudget)
			}
			if n := counterValue(t, m.Deliveries.WithLabelValues("github", EventOther, ResultUnavailable)); n != float64(c.refuse) {
				t.Errorf("unavailable counted %v, want %d", n, c.refuse)
			}
			if n := db.begins.Load(); n != 0 {
				t.Errorf("transactions %d, want 0 (no inbox row)", n)
			}

			// The budget is free again.
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(big)))
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("request after the flood: status %d, want 401", rec.Code)
			}
		})
	}
}

// countReader counts the bytes read from it.
type countReader struct{ n atomic.Int64 }

func (c *countReader) Read(p []byte) (int, error) {
	c.n.Add(int64(len(p)))
	return len(p), nil
}

// TestDeclaredLengthAboveCap: Spec 4.5.1 step 1 ("A larger body gets
// 413"), Spec 11.5.1 TM-03. A request whose Content-Length is above the cap
// gets 413 before the handler reads a byte of the body.
func TestDeclaredLengthAboveCap(t *testing.T) {
	m, _ := metrics.NewWebhook(prometheus.NewRegistry(), []string{"github"}, MetricEvents)
	h, err := New(Options{Verifier: testVerifier{}, DB: fakeDB{errors.New("down")}, Platform: "github", Deliveries: m.Deliveries})
	if err != nil {
		t.Fatal(err)
	}
	body := &countReader{}
	req := httptest.NewRequest(http.MethodPost, "/webhook", body)
	req.ContentLength = MaxBodyBytes + 1
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", rec.Code)
	}
	if n := body.n.Load(); n != 0 {
		t.Errorf("bytes read: %d, want 0", n)
	}
	if n := counterValue(t, m.Deliveries.WithLabelValues("github", EventOther, ResultTooLarge)); n != 1 {
		t.Errorf("too-large counted %v, want 1", n)
	}
}

// TestBodyBudgetBelowCap: a budget below the cap would refuse each body
// without a Content-Length (Spec 4.5.1 step 1), so New refuses it.
func TestBodyBudgetBelowCap(t *testing.T) {
	if _, err := New(Options{Verifier: testVerifier{}, DB: fakeDB{}, Platform: "github", BodyBudget: MaxBodyBytes - 1}); err == nil {
		t.Error("New with a body budget below the cap: no error")
	}
}

package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform"
)

const mib = 1 << 20

// liveMiB is the live heap. Two more collections empty the pools of
// package sync, which keep a buffer for one collection longer.
func liveMiB() float64 {
	var m runtime.MemStats
	for range 3 {
		runtime.GC()
	}
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc) / mib
}

// filler is a body of n bytes that the test does not hold in memory.
type filler struct{ n int }

func (f *filler) Read(p []byte) (int, error) {
	if f.n == 0 {
		return 0, io.EOF
	}
	p = p[:min(len(p), f.n)]
	for i := range p {
		p[i] = ' '
	}
	f.n -= len(p)
	return len(p), nil
}

// fillerRequest is a signed delivery with a filler of n bytes. A negative
// length sends it without a Content-Length.
func fillerRequest(id string, n int, length int64) *http.Request {
	mac := hmac.New(sha256.New, testSecret)
	_, _ = io.Copy(mac, &filler{n})
	req := httptest.NewRequest(http.MethodPost, "/webhook", &filler{n})
	req.ContentLength = length
	req.Header.Set(headerDelivery, id)
	req.Header.Set(headerEvent, "push")
	req.Header.Set(headerSignature, "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return req
}

// slowConn sends the length of each write of more than 1 MiB to writing and
// then holds it until gate closes: the request then has its body and each
// copy of it in memory, as with a database that reads slowly.
type slowConn struct {
	net.Conn
	writing chan int
	gate    chan struct{}
}

func (c slowConn) Write(p []byte) (int, error) {
	if len(p) > mib {
		c.writing <- len(p)
		<-c.gate
	}
	return c.Conn.Write(p)
}

// slowPool is a pool of the webhook role on the database u over slowConn.
func slowPool(t *testing.T, u string) (pool *pgxpool.Pool, writing chan int, open func()) {
	t.Helper()
	gate := make(chan struct{})
	open = sync.OnceFunc(func() { close(gate) })
	cfg, err := pgxpool.ParseConfig(dbtest.URLAs(t, u, dbtest.RoleWebhook))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 4 // database.maxConnections of the role (Spec 9.2)
	writing = make(chan int, 64)
	dial := cfg.ConnConfig.DialFunc
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return slowConn{Conn: c, writing: writing, gate: gate}, nil
	}
	pool, err = pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	t.Cleanup(open) // before pool.Close, which waits for the connections
	return pool, writing, open
}

// keepVerifier keeps each body. Without it, the garbage collector can free a
// body as soon as the insert has its copy, so a measurement in the write
// misses the moment with the most memory, the copy.
type keepVerifier struct {
	testVerifier
	mu     sync.Mutex
	bodies [][]byte
}

func (v *keepVerifier) Verify(h http.Header, body []byte) (platform.Delivery, error) {
	v.mu.Lock()
	v.bodies = append(v.bodies, body)
	v.mu.Unlock()
	return v.testVerifier.Verify(h, body)
}

func (v *keepVerifier) len() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.bodies)
}

// TestBodyMemory: Spec 4.5.1 step 1 and Spec 11.5.1 TM-03. The bodies in
// memory, with each copy of them, need at most 119 MiB (Spec 10.2.5) at the
// moment with the most memory: PostgreSQL reads slowly, so each connection of
// the pool waits in the write of an insert. The limit has 2 MiB for the noise
// of the measurement.
//
// The deliveries are the worst mix. Two bodies just below the cap and 16
// bodies of 1 MiB use the two parts of the budget, the largest ones are in
// the write, and more deliveries wait. The two large bodies have the worst
// length for a write buffer that grows with its bytes: the buffer is full
// after the body, and the few bytes after the body do not fit.
func TestBodyMemory(t *testing.T) {
	u := dbtest.New(t)
	v := &keepVerifier{}
	newHandler := func(pool *pgxpool.Pool) *Handler {
		h, err := New(Options{Verifier: v, DB: pool, Platform: "github", BudgetWait: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}

	// One insert shows how many bytes the driver writes around a body.
	pool, writing, open := slowPool(t, u)
	open()
	const probe = 2 * mib
	rec := httptest.NewRecorder()
	newHandler(pool).ServeHTTP(rec, fillerRequest("mem-p", probe, probe))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d, want 202", rec.Code)
	}
	around := <-writing - probe
	// Large buffers have a multiple of 8 KiB. The last bytes of the write,
	// 16 of about 24 after the body, come on a new page.
	const page = 8 << 10
	full := MaxBodyBytes - page
	full += (page + 16 - (around+full)%page) % page

	pool, writing, open = slowPool(t, u)
	h := newHandler(pool)
	v.bodies = nil
	lengths := []int{full, full}
	for range smallBudget / smallBody {
		lengths = append(lengths, smallBody)
	}
	inBudget := len(lengths)
	lengths = append(lengths, probe, probe, smallBody, smallBody)
	before := liveMiB()
	var wg sync.WaitGroup
	codes := make([]int, len(lengths))
	for i, n := range lengths {
		req := fillerRequest(fmt.Sprintf("mem-%d", i), n, int64(n))
		wg.Go(func() {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			codes[i] = rec.Code
		})
		if i >= int(pool.Config().MaxConns) {
			continue // it waits for its part of the budget
		}
		select {
		case <-writing:
		case <-time.After(30 * time.Second):
			t.Fatalf("delivery %d did not reach the write", i)
		}
	}
	for start := time.Now(); v.len() < inBudget; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 30*time.Second {
			t.Fatalf("%d bodies in memory, want %d", v.len(), inBudget)
		}
	}
	time.Sleep(100 * time.Millisecond) // the last deliveries wait
	if n := v.len(); n != inBudget {
		t.Fatalf("%d bodies in memory, want %d", n, inBudget)
	}
	got := liveMiB() - before
	open()
	wg.Wait()
	for i, c := range codes {
		if c != http.StatusAccepted {
			t.Errorf("delivery %d of %d bytes: status %d, want 202", i, lengths[i], c)
		}
	}
	t.Logf("live heap at the write of the inserts: %.1f MiB", got)
	if got > 121 {
		t.Errorf("live heap at the write of the inserts: %.1f MiB, want at most 121 MiB", got)
	}

	// The idle connections keep no copy.
	v.bodies = nil
	if kept := liveMiB() - before; kept > 2 {
		t.Errorf("memory kept after the deliveries: %.1f MiB, want at most 2 MiB", kept)
	}
}

// TestInsertKeepsNothing: a delivery whose insert ends early leaves no copy
// of its body in the connection: the client went away before the insert, or
// PostgreSQL refused the values (Spec 3.3.11).
func TestInsertKeepsNothing(t *testing.T) {
	pool := rolePool(t, dbtest.New(t), dbtest.RoleWebhook)
	h, err := New(Options{Verifier: testVerifier{}, DB: pool, Platform: "github"})
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	// fail runs an insert that ends with an error. Its variables, which refer
	// to the connection, end with it.
	fail := func(t *testing.T, id string, stop bool) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if stop {
			cancel()
		}
		if _, err := insertRow(ctx, tx.Conn(), []byte(id), []byte("github"), []byte("push"), make([]byte, 20*mib)); err == nil {
			t.Error("the insert passed")
		}
	}
	for _, c := range []struct {
		name string
		id   string
		stop bool
	}{
		{"context ended before the insert", "keep-1", true},
		{"value refused", strings.Repeat("k", maxDeliveryID+1), false}, // the CHECK of Spec 3.2.8
	} {
		t.Run(c.name, func(t *testing.T) {
			before := liveMiB()
			fail(t, c.id, c.stop)
			if kept := liveMiB() - before; kept > 2 {
				t.Errorf("memory kept after a failed insert: %.1f MiB, want at most 2 MiB", kept)
			}
		})
	}
	// The pool still works.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, fillerRequest("keep-3", 10, 10))
	if rec.Code != http.StatusAccepted {
		t.Errorf("delivery after the failed inserts: status %d, want 202", rec.Code)
	}
}

// memVerifier measures the live heap while a request waits in Verify with
// its body.
type memVerifier struct {
	testVerifier
	live float64
}

func (v *memVerifier) Verify(h http.Header, body []byte) (platform.Delivery, error) {
	v.live = liveMiB()
	return v.testVerifier.Verify(h, body)
}

// TestBodyWithoutLength: a body without a Content-Length gets one buffer of
// the full size at once (Spec 4.5.1 step 1). A buffer that grows with the
// bytes holds its old and its new bytes at the same time, and it ends with
// up to two times the cap.
func TestBodyWithoutLength(t *testing.T) {
	v := &memVerifier{}
	h, err := New(Options{Verifier: v, DB: fakeDB{errors.New("down")}, Platform: "github"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{MaxBodyBytes, 17 * mib, 10} {
		before := liveMiB()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, fillerRequest("chunked", n, -1))
		if rec.Code != http.StatusServiceUnavailable { // the insert of fakeDB fails
			t.Errorf("body of %d bytes: status %d, want 503", n, rec.Code)
		}
		if got := v.live - before; got > MaxBodyBytes/mib+1 {
			t.Errorf("body of %d bytes without a length: %.1f MiB, want at most %d MiB", n, got, MaxBodyBytes/mib+1)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, fillerRequest("chunked", MaxBodyBytes+1, -1))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("body above the cap without a length: status %d, want 413", rec.Code)
	}
}

// TestSmallBodies: Spec 4.5.1 step 1. The bodies up to 1 MiB have their own
// part of the body budget. So a few slow requests with large bodies, and 16
// more that wait, do not stop a normal delivery.
func TestSmallBodies(t *testing.T) {
	v := newHoldVerifier()
	h, err := New(Options{Verifier: v, DB: &countDB{}, Platform: "github", BudgetWait: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	open := sync.OnceFunc(func() { close(v.gate) })
	defer open()
	send := func(n int64) {
		wg.Go(func() {
			req := httptest.NewRequest(http.MethodPost, "/webhook", http.NoBody).WithContext(ctx)
			req.ContentLength = n
			h.ServeHTTP(httptest.NewRecorder(), req)
		})
	}
	send(MaxBodyBytes)
	send(-1)
	<-v.entered
	<-v.entered
	for range maxWaiting {
		send(smallBody + 1)
	}
	for start := time.Now(); h.waiting.Taken() < maxWaiting; time.Sleep(time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("%d requests wait, want %d", h.waiting.Taken(), maxWaiting)
		}
	}
	for range smallBudget / smallBody {
		send(smallBody)
		select {
		case <-v.entered:
		case <-time.After(10 * time.Second):
			t.Fatal("a small delivery waits for the large ones")
		}
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader("{}"))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a delivery above the part for small bodies: status %d, want 503", rec.Code)
	}
}

// TestBudgetWaiters: Spec 4.5.1 step 1. While the body budget is in use, at
// most 16 requests wait for it. The next one gets 503 with Retry-After at
// once. A request that waits longer than 2 s gets the same answer. The
// place of a waiting request is free again when it gets its part of the
// budget, when it waited too long, and when its client leaves.
func TestBudgetWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := newHoldVerifier()
		open := sync.OnceFunc(func() { close(v.gate) })
		defer open() // the requests end also after a failure
		m, _ := metrics.NewWebhook(prometheus.NewRegistry(), []string{"github"}, MetricEvents)
		h, err := New(Options{Verifier: v, DB: &countDB{}, Platform: "github", Deliveries: m.Deliveries})
		if err != nil {
			t.Fatal(err)
		}
		var answers sync.Map // status -> *atomic.Int64
		count := func(code int) int64 {
			n, ok := answers.Load(code)
			if !ok {
				return 0
			}
			return n.(*atomic.Int64).Load()
		}
		send := func(ctx context.Context, n int64) {
			go func() {
				req := httptest.NewRequest(http.MethodPost, "/webhook", http.NoBody).WithContext(ctx)
				req.ContentLength = n
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				a, _ := answers.LoadOrStore(rec.Code, new(atomic.Int64))
				a.(*atomic.Int64).Add(1)
				if (rec.Code == http.StatusServiceUnavailable) != (rec.Header().Get("Retry-After") == "5") {
					t.Errorf("status %d with Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
				}
			}()
		}
		ctx := context.Background()
		// 18 requests use the two parts of the budget up.
		send(ctx, MaxBodyBytes)
		send(ctx, MaxBodyBytes)
		for range 16 {
			send(ctx, smallBody)
		}
		synctest.Wait()
		if len(v.entered) != 18 {
			t.Fatalf("%d requests in the signature check, want 18", len(v.entered))
		}

		// 16 requests wait; one more is refused with no wait.
		for i := range int64(16) {
			send(ctx, 10+i%2*smallBody)
		}
		synctest.Wait()
		if n := count(http.StatusServiceUnavailable); n != 0 {
			t.Fatalf("%d of 16 waiting requests refused at once", n)
		}
		start := time.Now()
		for range 100 {
			send(ctx, 10)
		}
		synctest.Wait()
		if n := count(http.StatusServiceUnavailable); n != 100 || time.Since(start) != 0 {
			t.Fatalf("%d of 100 requests above the waiting ones refused at once, want 100", n)
		}

		// The waiting requests get their answer after 2 s.
		time.Sleep(DefaultBudgetWait)
		synctest.Wait()
		if n := count(http.StatusServiceUnavailable); n != 116 {
			t.Fatalf("%d requests refused after the wait, want 116", n)
		}

		// A client that leaves gives its place back at once.
		left, leave := context.WithCancel(ctx)
		for range 16 {
			send(left, 10)
		}
		synctest.Wait()
		leave()
		synctest.Wait()
		for range 16 {
			send(ctx, 10)
		}
		synctest.Wait()
		if n := count(http.StatusServiceUnavailable); n != 132 {
			t.Fatalf("%d requests refused after 16 clients left, want 132: the places did not come back", n)
		}

		// The waiting requests go on when the budget is free.
		open()
		synctest.Wait()
		if n := count(http.StatusUnauthorized); n != 34 {
			t.Errorf("%d requests went through, want 34: the 18 first ones and 16 waiting ones", n)
		}
		if n := counterValue(t, m.Deliveries.WithLabelValues("github", EventOther, ResultUnavailable)); n != 132 {
			t.Errorf("unavailable counted %v, want 132", n)
		}
	})
}

// endTracer keeps the errors of the statements.
type endTracer struct{ ends []error }

func (t *endTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (t *endTracer) TraceQueryEnd(_ context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if d.Err != nil {
		t.ends = append(t.ends, d.Err)
	}
}

// TestInsertErrorCounts: a failed insert reaches the tracer of the pool one
// time, so the role counts it in plumbline_db_errors_total (Spec 10.4.2).
func TestInsertErrorCounts(t *testing.T) {
	u := dbtest.New(t)
	if _, err := dbtest.Conn(t, u).Exec(context.Background(), `REVOKE INSERT ON plumbline.webhook_inbox FROM plumbline_webhook`); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dbtest.URLAs(t, u, dbtest.RoleWebhook))
	if err != nil {
		t.Fatal(err)
	}
	tr := &endTracer{}
	cfg.ConnConfig.Tracer = tr
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	h, err := New(Options{Verifier: testVerifier{}, DB: pool, Platform: "github"})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, fillerRequest("denied", 10, 10))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "" {
		t.Errorf("refused insert: status %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	var pgErr *pgconn.PgError
	if len(tr.ends) != 1 || !errors.As(tr.ends[0], &pgErr) || pgErr.Code != "42501" {
		t.Errorf("the tracer saw the errors %v, want one insufficient_privilege", tr.ends)
	}
}

// TestLogValuesCut: a log line holds at most 256 bytes of a header that the
// client chose.
func TestLogValuesCut(t *testing.T) {
	var log bytes.Buffer
	h, err := New(Options{Verifier: testVerifier{}, DB: fakeDB{errors.New("down")}, Platform: "github", Log: slog.New(slog.NewTextHandler(&log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	req := fillerRequest("long-event", 10, 10)
	req.Header.Set(headerEvent, strings.Repeat("e", 8000))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
	if n := strings.Count(log.String(), "e"); log.Len() == 0 || n > 300 {
		t.Errorf("the log lines hold %d bytes of the event header: %.400s", n, log.String())
	}
}

package jobapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/apierr"
)

// TestRestoreInProgress checks Spec 7.5: an attempt has one restore of the
// repository cache at a time. One more waits for the end of the first one,
// without memory of the budget, and then gets the file too. A restore ends
// when its body is closed, when it fails, and when the client leaves.
func TestRestoreInProgress(t *testing.T) {
	const budget = 200 << 20
	e := newEnvMemory(t, Limits{}, budget)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	j := e.ActiveJob(t, "coderpunch/restore-one")
	job := identity(j)
	get := func() *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, PathRepoCache, nil)
		r.Header.Set("Authorization", "Bearer "+j.Token)
		r.Header.Set("Accept-Encoding", "identity")
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		return w
	}
	start := func() <-chan *httptest.ResponseRecorder {
		c := make(chan *httptest.ResponseRecorder, 1)
		go func() { c <- get() }()
		return c
	}
	waits := func(c <-chan *httptest.ResponseRecorder) {
		t.Helper()
		select {
		case w := <-c:
			t.Fatalf("a restore did not wait for the restore of the same attempt: status %d", w.Code)
		case <-time.After(300 * time.Millisecond):
		}
	}
	for range 2 { // a miss ends the restore
		expect(t, get(), http.StatusNotFound, apierr.CodeRepoCacheNotFound)
	}
	file := cacheFile(j.FullName, 1, "p")
	restored := func(w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), file) {
			t.Errorf("restore: status %d, %d bytes", w.Code, w.Body.Len())
		}
	}
	expect(t, e.put(PathRepoCache, j.Token, file, nil), http.StatusNoContent, "")

	first, err := e.svc.GetRepoCache(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	second := start()
	waits(second)
	if n := budget - restoreMemory(int64(len(file))); !e.svc.uploadMem.TryAcquire(n) {
		t.Error("the restore that waits has a reservation")
	} else {
		e.svc.uploadMem.Release(n)
	}
	// A client that leaves does not end the restore of another request.
	short, leave := context.WithTimeout(ctx, 50*time.Millisecond)
	defer leave()
	if _, err := e.svc.GetRepoCache(short, job); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a client that left during the wait: %v", err)
	}
	// The upload of the attempt and the restore of another attempt do not wait.
	expect(t, e.put(PathRepoCache, j.Token, file, nil), http.StatusNoContent, "")
	other := e.ActiveJob(t, "coderpunch/restore-other")
	if _, err := e.svc.GetRepoCache(ctx, identity(other)); !errors.Is(err, ErrNoCache) {
		t.Errorf("restore of another attempt: %v", err)
	}
	waits(second)
	_ = first.Close()
	restored(<-second)
	next, err := e.svc.GetRepoCache(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close() // a second Close does not end the restore of another request
	second = start()
	waits(second)
	_ = next.Close()
	restored(<-second)

	mem, err := e.svc.reserveMemory(ctx, budget)
	if err != nil {
		t.Fatal(err)
	}
	short, leave = context.WithTimeout(ctx, 50*time.Millisecond)
	defer leave()
	if _, err := e.svc.GetRepoCache(short, job); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a client that left during the wait for the budget: %v", err)
	}
	mem.release()
	restored(get())

	e.Exec(t, `UPDATE plumbline.repo_cache SET data = 'x'`)
	for range 2 { // a failed restore ends too
		if _, err := e.svc.GetRepoCache(ctx, job); err == nil || ctx.Err() != nil {
			t.Errorf("restore of a damaged copy: %v", err)
		}
	}
}

// TestStatsInProgress checks the rule upload-in-progress (Spec 7.5) for the
// stats: a second upload during the body read of the first one gets 409
// before its body is read, and the upload after the first one is stored.
func TestStatsInProgress(t *testing.T) {
	e := newEnv(t, Limits{})
	j := e.ActiveJob(t, "coderpunch/stats-one")
	put := func(body io.Reader) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, PathStats, body)
		r.Header.Set("Authorization", "Bearer "+j.Token)
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		return w
	}
	first := newGatedReader(statsBody)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- put(first) }()
	<-first.reading
	second := newGatedReader(statsBody)
	close(second.release)
	expect(t, put(second), http.StatusConflict, apierr.CodeUploadInProgress)
	select {
	case <-second.reading:
		t.Error("the refused upload read its body")
	default:
	}
	if got := value(e.m.Ingest.WithLabelValues(KindStats, "conflict")); got != 1 {
		t.Errorf("conflict counter %v", got)
	}
	close(first.release)
	expect(t, <-done, http.StatusNoContent, "")
	expect(t, put(bytes.NewReader(statsBody)), http.StatusNoContent, "")
	expect(t, put(strings.NewReader("[]")), http.StatusBadRequest, apierr.CodeInvalidBody)
	expect(t, put(bytes.NewReader(statsBody)), http.StatusNoContent, "")
}

// deadlineWriter records the read deadline, and the write deadline at the
// first byte of the answer.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	read, deadline, atAnswer time.Time
}

func (w *deadlineWriter) SetReadDeadline(d time.Time) error  { w.read = d; return nil }
func (w *deadlineWriter) SetWriteDeadline(d time.Time) error { w.deadline = d; return nil }
func (w *deadlineWriter) WriteHeader(code int) {
	w.atAnswer = w.deadline
	w.ResponseRecorder.WriteHeader(code)
}

// TestDeadlines checks Spec 7.1: each answer of the job API has the write
// deadline of 30 s, also one before the authentication. A body has the read
// deadline of 10 s, and only an upload with a token gets 300 s. During its
// body read the write deadline is later than the end of the read: the server
// writes "100 Continue" at the first read, which can come after a wait for
// the memory budget.
func TestDeadlines(t *testing.T) {
	e := newEnv(t, Limits{})
	j := e.ActiveJob(t, "coderpunch/deadlines")
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	e.h.now = func() time.Time { return now }
	for _, c := range []struct {
		method, path, token string
		body                string
		status              int
		read                time.Duration // the last read deadline
	}{
		{http.MethodGet, "/job/v1/other", j.Token, "", http.StatusNotFound, 0},
		{http.MethodPut, "/job/v1/other", j.Token, "x", http.StatusNotFound, TokenReadDeadline},
		{http.MethodPost, PathLog, j.Token, "x", http.StatusMethodNotAllowed, TokenReadDeadline},
		{http.MethodPut, PathLog, "", "x", http.StatusUnauthorized, TokenReadDeadline},
		{http.MethodGet, PathRepoCache, "", "", http.StatusUnauthorized, 0},
		{http.MethodGet, PathRepoCache, j.Token, "", http.StatusNotFound, 0},
		{http.MethodPut, PathStats, j.Token, string(statsBody), http.StatusNoContent, UploadReadDeadline},
		{http.MethodPut, PathReport, j.Token, "{", http.StatusBadRequest, UploadReadDeadline},
	} {
		w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
		var read, write time.Time // the deadlines at the body read
		body := strings.NewReader(c.body)
		r := httptest.NewRequest(c.method, c.path, readFunc(func(p []byte) (int, error) {
			read, write = w.read, w.deadline
			return body.Read(p)
		}))
		r.ContentLength = body.Size()
		if c.token != "" {
			r.Header.Set("Authorization", "Bearer "+c.token)
		}
		e.h.ServeHTTP(w, r)
		if w.Code != c.status || w.atAnswer != now.Add(ResponseWriteDeadline) {
			t.Errorf("%s %s: status %d, write deadline %v", c.method, c.path, w.Code, w.atAnswer.Sub(now))
		}
		if c.read == 0 && !w.read.IsZero() || c.read != 0 && w.read != now.Add(c.read) {
			t.Errorf("%s %s: read deadline %v, want %v", c.method, c.path, w.read.Sub(now), c.read)
		}
		if c.read == UploadReadDeadline && (read != w.read || write != read.Add(ResponseWriteDeadline)) {
			t.Errorf("%s %s: read deadline %v and write deadline %v at the body read", c.method, c.path, read.Sub(now), write.Sub(now))
		}
	}
}

type readFunc func(p []byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// TestClientDoesNotRead checks Spec 7.1 with a client that sends requests
// without a token and reads no answer: the server closes the connection
// after the write deadline.
func TestClientDoesNotRead(t *testing.T) {
	e := newEnv(t, Limits{})
	e.h.writeDeadline = 200 * time.Millisecond
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	batch := bytes.Repeat([]byte("GET /job/v1/other HTTP/1.1\r\nHost: api\r\n\r\n"), 1000)
	for start := time.Now(); err == nil; {
		_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err = c.Write(batch)
		if time.Since(start) > 30*time.Second {
			t.Fatal("the server answers all requests")
		}
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		t.Error("the server holds the connection of a client that does not read")
	}
}

// TestNoTokenNoBody checks Spec 7.1 with a client without a token that sends
// no body: it gets its 401 after the short read deadline, and the server
// closes the connection. A chunked body has no length in its header.
func TestNoTokenNoBody(t *testing.T) {
	e := newEnv(t, Limits{})
	e.h.tokenDeadline = 200 * time.Millisecond
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	for _, header := range []string{"Content-Length: 1000", "Transfer-Encoding: chunked"} {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := io.WriteString(c, "PUT /job/v1/log HTTP/1.1\r\nHost: api\r\n"+header+"\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(c)
		if err != nil || !bytes.HasPrefix(answer, []byte("HTTP/1.1 401 ")) {
			t.Errorf("%s: answer %.200q, %v", header, answer, err)
		}
	}
}

// TestContinueAfterBudgetWait checks Spec 7.5: an upload with "Expect:
// 100-continue" (curl sends it for a large body) that waits longer than the
// write deadline for the memory budget is stored.
func TestContinueAfterBudgetWait(t *testing.T) {
	const budget = 200 << 20
	e := newEnvMemory(t, Limits{}, budget)
	e.h.writeDeadline = 200 * time.Millisecond
	j := e.ActiveJob(t, "coderpunch/continue")
	srv := httptest.NewTLSServer(e.h)
	defer srv.Close()
	mem, err := e.svc.reserveMemory(t.Context(), budget)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(600*time.Millisecond, mem.release)
	client := srv.Client()
	client.Transport.(*http.Transport).ExpectContinueTimeout = 10 * time.Second
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPut, srv.URL+PathReport, strings.NewReader(`{"repositories":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+j.Token)
	r.Header.Set("Expect", "100-continue")
	resp, err := client.Do(r)
	if err != nil {
		t.Fatalf("upload after the wait: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status %d", resp.StatusCode)
	}
}

// TestAnswerAfterWait checks Spec 7.1: the write deadline starts again when
// the job API has the answer, so a client gets the answer after a wait that
// is longer than the deadline. A restore waits for the memory budget, and
// the check of a token waits for a connection of the pool.
func TestAnswerAfterWait(t *testing.T) {
	const budget = 200 << 20
	e := newEnvMemory(t, Limits{}, budget)
	e.h.writeDeadline = 500 * time.Millisecond
	j := e.ActiveJob(t, "coderpunch/answer")
	file := cacheFile(j.FullName, 1, "p")
	expect(t, e.put(PathRepoCache, j.Token, file, nil), http.StatusNoContent, "")
	unknown, _, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	client := srv.Client()
	// The client sends a request again when a used connection breaks.
	client.Transport.(*http.Transport).DisableKeepAlives = true
	for _, c := range []struct {
		name, token string
		hold        func(t *testing.T) (release func())
		status      int
		body        []byte
	}{
		{"budget", j.Token, func(t *testing.T) func() {
			mem, err := e.svc.reserveMemory(t.Context(), budget)
			if err != nil {
				t.Fatal(err)
			}
			return mem.release
		}, http.StatusOK, file},
		{"pool", unknown, func(t *testing.T) func() {
			conns := make([]*pgxpool.Conn, e.API.Config().MaxConns)
			for i := range conns {
				var err error
				if conns[i], err = e.API.Acquire(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			return func() {
				for _, conn := range conns {
					conn.Release()
				}
			}
		}, http.StatusUnauthorized, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			time.AfterFunc(2*e.h.writeDeadline, c.hold(t))
			r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+PathRepoCache, nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("Authorization", "Bearer "+c.token)
			resp, err := client.Do(r)
			if err != nil {
				t.Fatalf("no answer after the wait: %v", err)
			}
			defer resp.Body.Close()
			if body, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != c.status || !bytes.Equal(body, c.body) {
				t.Errorf("status %d, body %q, %v", resp.StatusCode, body, err)
			}
		})
	}
}

// TestLongTextsAreCut checks Spec 7.5: an error text and a log line hold at
// most 256 bytes of a text that the client chose.
func TestLongTextsAreCut(t *testing.T) {
	e := newEnv(t, Limits{DiskWarnThreshold: 70})
	j := e.ActiveJob(t, "coderpunch/long")
	long := strings.Repeat("%22", 3000)
	w := e.do(req{method: http.MethodGet, path: "/job/v1/" + long})
	if n := w.Body.Len(); w.Code != http.StatusNotFound || n > 1024 || !strings.Contains(w.Body.String(), "no job API path") {
		t.Errorf("404 with %d bytes: %.400s", n, w.Body.String())
	}
	w = e.do(req{method: strings.Repeat("M", 9000), path: PathLog})
	if n := w.Body.Len(); w.Code != http.StatusMethodNotAllowed || n > 1024 {
		t.Errorf("405 with %d bytes", n)
	}
	target := strings.Repeat("\u00e9", 2000)
	expect(t, e.put(PathStats, j.Token, []byte(`{"disks":[{"source":"/dev/vda","target":"`+target+`","usedPercent":90}]}`), nil), http.StatusNoContent, "")
	line := e.log.String()
	if !strings.Contains(line, "job disk use is above the threshold") || !strings.Contains(line, strings.Repeat("\u00e9", 128)) || len(line) > 1024 {
		t.Errorf("log of %d bytes: %.600s", len(line), line)
	}
}

// queryTracer keeps the last statement that the tracer of a connection got.
type queryTracer struct {
	sql string
	err error
}

func (q *queryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	q.sql = d.SQL
	return ctx
}

func (q *queryTracer) TraceQueryEnd(_ context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	q.err = d.Err
}

// TestInsertCacheTrace checks that the insert of a repository cache, which
// does not use Exec, still counts its errors in plumbline_db_errors_total
// (Spec 10.4.2): the counter is the tracer of each connection.
func TestInsertCacheTrace(t *testing.T) {
	e := newEnv(t, Limits{})
	j := e.ActiveJob(t, "coderpunch/trace")
	cfg, err := pgx.ParseConfig(e.URL)
	if err != nil {
		t.Fatal(err)
	}
	tracer := &queryTracer{}
	cfg.Tracer = tracer
	conn, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if err := insertCache(t.Context(), conn, j.RepoID, []byte("x"), 7, sha256.Sum256(nil), j.ID); err != nil || tracer.err != nil || tracer.sql != cacheInsertSQL {
		t.Errorf("insert: %v, traced %+v", err, tracer)
	}
	if n := e.Int(t, `SELECT raw_size_bytes FROM plumbline.repo_cache WHERE repo_id = $1 AND size_bytes = 1 AND job_id = $2 AND data = 'x' AND sha256 = $3`,
		j.RepoID, j.ID, hashOf(nil)); n != 7 {
		t.Errorf("stored raw size %d", n)
	}
	if err := insertCache(t.Context(), conn, -1, []byte("x"), 7, sha256.Sum256(nil), j.ID); err == nil || !errors.Is(tracer.err, err) {
		t.Errorf("insert for no repository: %v, traced %v", err, tracer.err)
	}
}

func hashOf(b []byte) []byte { s := sha256.Sum256(b); return s[:] }

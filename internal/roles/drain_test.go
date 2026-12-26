package roles_test

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/roles"
	"github.com/coderpunch/plumbline/internal/server"
)

// heldSink is an event sink whose Close waits until release is closed (or
// its context ends). Then it pings the pool of the role, so the test sees
// whether the pool was still open when the Close returned.
type heldSink struct {
	events.Sink
	closing chan struct{} // closed when Close starts
	release <-chan struct{}
	pool    *atomic.Pointer[pgxpool.Pool]
	ping    chan error
}

func (s *heldSink) Close(ctx context.Context) error {
	close(s.closing)
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.ping <- s.pool.Load().Ping(pctx)
	return s.Sink.Close(ctx)
}

// upload is the answer to one job API upload and the time it came.
type upload struct {
	status int
	err    error
	at     time.Time
}

// putLog sends PUT /job/v1/log of the job with token on its own connection
// with the body that the test writes into the returned pipe.
func putLog(r *running, token string) (*io.PipeWriter, <-chan upload) {
	pr, pw := io.Pipe()
	ch := make(chan upload, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPut, r.url("job-api", "/job/v1/log"), pr)
		if err != nil {
			ch <- upload{err: err, at: time.Now()}
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		c := &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the test certificate is self-signed
		}}
		resp, err := c.Do(req)
		u := upload{err: err, at: time.Now()}
		if err == nil {
			u.status = resp.StatusCode
			_ = resp.Body.Close()
		}
		ch <- u
	}()
	return pw, ch
}

// TestAPIDrainBesideSinkClose is Spec 10.1 at the role level ("After
// SIGTERM, readiness goes off. The webhook, api and depot-http roles keep
// accepting new connections for the drain delay ... Then the listeners
// drain the open requests until server.shutdownGrace after SIGTERM ... At
// the start of the drain, plumbline-api ends each open live log stream"),
// with an event sink whose Close blocks (M5 review m5s4
// api-drain-sink-close; m5-decisions.md "Drain": the role takes the
// deadline of the drain one time, at the stop; the drain of the listeners
// does not wait for the close of the sinks; the pool still closes last).
// With server.shutdownGrace 4s, so a drain delay of 1s:
//   - readiness is off at once, and a new connection is still served;
//   - the live log stream ends at the drain delay after the stop;
//   - an open log upload still completes in the drain;
//   - an upload that does not end is cut at server.shutdownGrace after the
//     stop, and the role logs the cut;
//   - the role does not end, and the pool stays open, until the blocked
//     Close returns; then the pool closes.
func TestAPIDrainBesideSinkClose(t *testing.T) {
	const grace = 4 * time.Second
	delay := server.DrainDelay(grace)
	env := logstoretest.New(t)
	streamed := env.ActiveJob(t, "coderpunch/web")
	done1 := env.ActiveJob(t, "coderpunch/app")
	open2 := env.ActiveJob(t, "coderpunch/lib")
	// The live log stream is an operation of the switch api.enableExtension
	// (Spec 7.4).
	f := newFixture(t, m5API+"  enableExtension: true\nserver:\n  shutdownGrace: 4s\nevents:\n  sinks: [log]\n")

	var pool atomic.Pointer[pgxpool.Pool]
	openPool := openAs(env.URL, dbtest.RoleAPI, t)
	release := make(chan struct{})
	var releaseOnce sync.Once
	sink := &heldSink{closing: make(chan struct{}), release: release, pool: &pool, ping: make(chan error, 1)}
	logs := &syncBuffer{}
	r := start(t, config.RoleAPI, roles.Deps{
		Config: f.load(t, config.RoleAPI), Replica: "api-drain",
		Log: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		OpenPool: func(ctx context.Context) (*pgxpool.Pool, error) {
			p, err := openPool(ctx)
			if err == nil {
				pool.Store(p)
			}
			return p, err
		},
		WrapSink: func(s events.Sink) events.Sink { sink.Sink = s; return sink },
	}, "api", "metrics", "job-api")
	// Runs before the cleanup of start, which waits for the end of the role.
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	waitBody(t, r.url("api", "/readyz"), 200, "ready")
	if sink.Sink == nil {
		t.Fatal("the role built no event sink through the seam")
	}

	streamClient := &http.Client{Transport: &http.Transport{}}
	req, err := http.NewRequest(http.MethodGet, r.url("api", "/plumbline/v1/jobs/"+streamed.ID.String()+"/log/stream"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 40))
	resp, err := streamClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 400))
		t.Fatalf("live log stream: %d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), b)
	}
	streamEnd := make(chan time.Time, 1)
	go func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		streamEnd <- time.Now()
	}()

	pw1, up1 := putLog(r, done1.Token)
	pw2, up2 := putLog(r, open2.Token)
	t.Cleanup(func() { _ = pw1.Close(); _ = pw2.Close() })
	for _, pw := range []*io.PipeWriter{pw1, pw2} {
		if _, err := io.WriteString(pw, "{\"msg\":\"first line\"}\n"); err != nil {
			t.Fatalf("the start of an upload: %v", err)
		}
	}
	// The second upload does not end: its client sends a line every 100 ms
	// until the request fails. (The HTTP client of Go reports a closed
	// connection only after a read of the request body returns.)
	go func() {
		for {
			time.Sleep(100 * time.Millisecond)
			if _, err := io.WriteString(pw2, "{\"msg\":\"more\"}\n"); err != nil {
				return
			}
		}
	}()

	stop := time.Now()
	r.stop()

	// Readiness goes off at the stop; in the drain delay the listener still
	// serves a new connection.
	ready := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second}
	for code := 0; code != http.StatusServiceUnavailable; {
		resp, err := ready.Get(r.url("api", "/readyz"))
		if err != nil {
			t.Fatalf("a new connection in the drain delay: %v", err)
		}
		code = resp.StatusCode
		_ = resp.Body.Close()
		if code != http.StatusServiceUnavailable && time.Since(stop) > delay/2 {
			t.Fatalf("/readyz answers %d %v after the stop, want 503", code, time.Since(stop))
		}
	}
	select {
	case <-sink.closing:
	case <-time.After(3 * time.Second):
		t.Fatal("the publisher did not start the Close of the sink at the stop")
	}

	// The live log stream ends at the start of the drain, the drain delay
	// after the stop, while the Close of the sink still blocks.
	select {
	case end := <-streamEnd:
		if took := end.Sub(stop); took < delay || took > delay+time.Second {
			t.Errorf("the live log stream ended %v after the stop, want the drain delay %v", took, delay)
		}
	case <-time.After(delay + 2*time.Second):
		t.Fatalf("the live log stream did not end within the drain delay %v of the stop: the drain waits for the Close of the sinks", delay)
	}

	// The open upload completes in the drain.
	if _, err := io.WriteString(pw1, "{\"msg\":\"last line\"}\n"); err != nil {
		t.Fatalf("the rest of the open upload: %v", err)
	}
	_ = pw1.Close()
	select {
	case u := <-up1:
		if u.err != nil || u.status != http.StatusNoContent || u.at.Sub(stop) >= grace {
			t.Errorf("the open upload: %d %v %v after the stop, want 204 within server.shutdownGrace %v", u.status, u.err, u.at.Sub(stop), grace)
		}
	case <-time.After(grace):
		t.Fatal("the open upload got no answer")
	}

	// The upload that does not end is cut at server.shutdownGrace after the
	// stop, not later.
	select {
	case u := <-up2:
		if took := u.at.Sub(stop); u.err == nil || took < grace-250*time.Millisecond || took > grace+time.Second {
			t.Errorf("the upload that does not end: %d %v %v after the stop, want a cut at server.shutdownGrace %v", u.status, u.err, took, grace)
		}
	case <-time.After(grace + 2*time.Second):
		t.Fatal("the upload that does not end was not cut")
	}

	// The role waits for the blocked Close; the pool is still open.
	select {
	case err := <-r.done:
		r.done <- err
		t.Fatalf("the role ended while the Close of a sink blocked: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-sink.ping:
		if err != nil {
			t.Errorf("the pool was closed before the Close of the sink returned: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the Close of the sink did not return after the release")
	}
	select {
	case err := <-r.done:
		r.done <- err // for the cleanup of start
		if err != nil {
			t.Errorf("the role stopped with an error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the role did not end after the Close of the sink returned")
	}
	pctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := pool.Load().Ping(pctx); err == nil {
		t.Error("the pool is still open after the end of the role")
	}
	logs.mu.Lock()
	text := logs.String()
	logs.mu.Unlock()
	if !strings.Contains(text, "listeners closed with open requests") {
		t.Error("no log line for the upload that the drain cut")
	}
}

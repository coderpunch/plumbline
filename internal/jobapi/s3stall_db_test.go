package jobapi

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/queue"
)

// newS3Env is newEnvMemory with the s3 log store at endpoint (Spec 3.5.2)
// and the bound logWrite of the store write of a debug log.
func newS3Env(t *testing.T, endpoint string, mem int64, logWrite time.Duration) *tenv {
	t.Helper()
	env := logstoretest.New(t)
	cfg := config.LogStore{Type: logstore.TypeS3, S3: config.LogStoreS3{
		URL: "s3://plumbline-logs/stall", Endpoint: config.URL(endpoint), Region: "us-east-1", ForcePathStyle: true}}
	// The transport of the role api: a clone of http.DefaultTransport,
	// without a response header time-out.
	stores, err := logstore.NewStores(cfg, env.API, logstore.StoresOptions{
		S3AccessKeyID: config.NewSecret("AKIASTALLTESTKEY"), S3SecretAccessKey: config.NewSecret("stall-test-secret-value"),
		Transport: http.DefaultTransport.(*http.Transport).Clone(), DevMode: true})
	if err != nil {
		t.Fatal(err)
	}
	m, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	buf := &syncBuf{}
	log := slog.New(slog.NewTextHandler(buf, nil))
	lim := Limits{LogMaxBytes: DefaultLogMaxBytes, ReportMaxBytes: DefaultReportMaxBytes, CacheMaxBytes: DefaultCacheMaxBytes,
		DiskFilters: []string{"/dev/**"}}
	svc, err := NewService(Options{Pool: env.API, Artifacts: logstore.NewArtifacts(stores, 30, log),
		Tasks: queue.NewTasks(env.API, nil), Limits: lim, Metrics: m, Log: log, UploadMemoryBytes: mem,
		LogWriteTimeout: logWrite})
	if err != nil {
		t.Fatal(err)
	}
	return &tenv{Env: env, svc: svc, h: NewHandler(svc, "1.2.3", m, log), m: m, log: buf}
}

// TestLogUploadS3Stall checks Spec 10.1.2 row "The s3 log store is down":
// the effect is "Log uploads get 5xx", and only them. An S3 endpoint that
// accepts the connection and never answers must not hold a connection of
// the pool (Spec 3.1.1: 16 connections of plumbline-api) nor the worst-case
// reservation of the upload memory budget during the S3 request: the
// reports of other jobs are stored meanwhile (Spec 7.5), and each log
// upload ends with a 5xx within the bound of the store write.
func TestLogUploadS3Stall(t *testing.T) {
	stop := make(chan struct{})
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		select { // no answer: neither headers nor a body
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	const (
		logs  = 3
		bound = 2 * time.Second
	)
	// The budget holds the worst case of two debug logs: without the
	// release of the unused reservation, the third log and the report wait.
	e := newS3Env(t, srv.URL, 2*DefaultLogMaxBytes, bound)
	// Registered after the env, so it runs before the pool closes.
	t.Cleanup(func() {
		close(stop)
		srv.Close()
	})
	body := bytes.Repeat([]byte(`{"level":20,"msg":"stall"}`+"\n"), 100)

	type result struct {
		status  int
		body    string
		elapsed time.Duration
	}
	results := make(chan result, logs)
	start := time.Now()
	for i := range logs {
		j := e.ActiveJob(t, fmt.Sprintf("coderpunch/stall-%d", i))
		go func() {
			w := e.put(PathLog, j.Token, body, nil)
			results <- result{status: w.Code, elapsed: time.Since(start)}
		}()
	}
	deadline := time.Now().Add(bound / 2)
	for requests.Load() < logs && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := requests.Load(); n < logs {
		t.Fatalf("%d of %d log uploads reached the stalled S3 store: the others wait for the upload memory budget", n, logs)
	}
	if n := e.API.Stat().AcquiredConns(); n != 0 {
		t.Errorf("%d connections of the pool held during the S3 request", n)
	}

	// The report of another job is stored while the log uploads hang.
	rj := e.ActiveJob(t, "coderpunch/stall-report")
	report := make(chan result, 1)
	go func() {
		w := e.put(PathReport, rj.Token, []byte(`{"repositories":{}}`), nil)
		report <- result{status: w.Code, body: w.Body.String(), elapsed: time.Since(start)}
	}()
	select {
	case r := <-report:
		if r.status != http.StatusNoContent {
			t.Errorf("report during the S3 stall: status %d body %s, want 204", r.status, r.body)
		}
		if r.elapsed >= bound {
			t.Errorf("report during the S3 stall took %v: it waited for the log uploads", r.elapsed)
		}
	case <-time.After(10 * bound):
		t.Fatal("the report did not end during the S3 stall")
	}

	for range logs {
		select {
		case r := <-results:
			if r.status < 500 {
				t.Errorf("log upload to the stalled S3 store: status %d, want 5xx (Spec 10.1.2)", r.status)
			}
			// The bound grows with the size of the body; this body is far
			// below 1 MiB.
			if r.elapsed > 3*bound {
				t.Errorf("log upload ended after %v, want within the bound %v", r.elapsed, bound)
			}
		case <-time.After(10 * bound):
			t.Fatal("a log upload to the stalled S3 store did not end")
		}
	}
	if n := e.API.Stat().AcquiredConns(); n != 0 {
		t.Errorf("%d connections of the pool held after the log uploads", n)
	}
}

// TestLogUploadOtherReplica checks the rule upload-in-progress of Spec 7.5
// across replicas for the debug log: the write of the log takes the upload
// lock in each of its transactions, so a write of another replica (a
// session that holds the lock) gives 409 upload-in-progress.
func TestLogUploadOtherReplica(t *testing.T) {
	e := newEnv(t, Limits{})
	ctx := context.Background()
	j := e.ActiveJob(t, "coderpunch/replica-log")
	conn, err := e.API.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	key := lockKey(KindLog, JobIdentity{JobID: j.ID.String(), Attempt: j.Attempt})
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"level":30,"msg":"x"}` + "\n")
	expect(t, e.put(PathLog, j.Token, body, nil), http.StatusConflict, apierr.CodeUploadInProgress)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, key); err != nil {
		t.Fatal(err)
	}
	expect(t, e.put(PathLog, j.Token, body, nil), http.StatusNoContent, "")
}

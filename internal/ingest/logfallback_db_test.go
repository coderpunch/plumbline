package ingest

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// s3Detail is a text of the S3 error message that must not reach the log
// (Spec 3.5.2: an error of the s3 store holds only the code and the status).
const s3Detail = "s3-message-detail"

// newS3DownEnv runs the ingest as plumbline_api with logStore.type s3 whose
// server answers every request with status and code: the s3 log store is
// down (Spec 10.1.2) or refuses GetObject. While up is true, the server
// serves sampleLog for every GET instead.
func newS3DownEnv(t *testing.T, status int, code string) (*renv, *atomic.Bool) {
	t.Helper()
	up := &atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if up.Load() && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", logstore.S3ContentType)
			w.Header().Set("ETag", `"0123456789abcdef0123456789abcdef"`)
			w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
			_, _ = io.WriteString(w, sampleLog)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(status)
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message><RequestId>1</RequestId></Error>`,
			code, s3Detail)
	}))
	t.Cleanup(srv.Close)
	env := logstoretest.New(t)
	stores, err := logstore.NewStores(config.LogStore{Type: logstore.TypeS3, S3: config.LogStoreS3{
		URL: "s3://plumbline-logs/history/", Endpoint: config.URL(srv.URL), ForcePathStyle: true}}, env.API,
		logstore.StoresOptions{S3AccessKeyID: config.NewSecret("AKIDTEST"), S3SecretAccessKey: config.NewSecret("secret-test"),
			DevMode: true})
	if err != nil {
		t.Fatal(err)
	}
	m, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	o := Options{DB: env.API, Logs: logstore.NewReader(env.API, stores, 30), Metrics: m,
		Log: slog.New(slog.NewTextHandler(logs, nil)), Config: reportConfig()}
	rw, err := NewReporter(o)
	if err != nil {
		t.Fatal(err)
	}
	o.Reporter = rw
	return &renv{ienv: &ienv{Env: env, arts: logstore.NewArtifacts(stores, 30, nil), g: New(o), m: m}, logs: logs, rw: rw}, up
}

// storedS3Log inserts the job_artifact row of a debug log of the attempt
// that the s3 store keeps: the upload succeeded before the store failed.
func (e *renv) storedS3Log(t *testing.T, j logstoretest.Job) {
	t.Helper()
	e.Exec(t, `INSERT INTO plumbline.job_artifact (job_id, attempt, repo_id, kind, store, location, encoding, size_bytes,
       raw_size_bytes, sha256, state, stored_at, expires_at)
VALUES ($1, $2, $3, 'debug-log', 's3', $4, 'identity', 10, 10, '\x00', 'stored', now(), now() + interval '30 days')`,
		j.ID, j.Attempt, j.RepoID, "s3://plumbline-logs/history/"+j.LogKey)
}

// chunk writes the stdout chunks of the attempt with the line Repository
// finished.
func (e *renv) chunk(t *testing.T, j logstoretest.Job, line string) {
	t.Helper()
	w, err := logstore.NewChunkWriter(logstore.ChunkWriterConfig{JobID: j.ID, Attempt: j.Attempt})
	if err != nil {
		t.Fatal(err)
	}
	w.WriteLine(time.Now(), []byte(line))
	c, _ := w.Flush()
	for _, r := range c.Rows {
		if _, err := e.Controller.Exec(context.Background(), `INSERT INTO plumbline.job_log_chunk
       (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, c.JobID, c.Attempt, r.Seq, r.Data, r.RawBytes, r.LineCount, r.FirstTime, r.LastTime); err != nil {
			t.Fatal(err)
		}
	}
}

// TestIngestLogStoreDown checks Spec 10.1.2 (row "The s3 log store is
// down": "Then the stdout chunks serve the log") with Spec 7.6 "Inputs" and
// the retry of Spec 4.10.3: a debug log that the s3 store keeps but cannot
// serve fails the attempts of the ingest task before the last one, so a
// short outage retries; the last attempt reads the stdout chunks as for an
// absent debug log, and writes step 4 and steps 5 to 7. The warning has the
// S3 code only, and content_created stays NULL (no debug log was read).
func TestIngestLogStoreDown(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   string
	}{
		{"outage", http.StatusServiceUnavailable, "SlowDown"},
		{"GetObject refused", http.StatusForbidden, "AccessDenied"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			e, _ := newS3DownEnv(t, c.status, c.code)
			j := e.ActiveJob(t, "coderpunch/s3down")
			e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported) VALUES ($1, 1, $2, 0)`,
				j.ID, j.RepoID)
			e.upload(t, j, logstore.KindReport, `{"repositories":{"coderpunch/s3down":{"status":"activated","problems":[{"msg":"p"}]}}}`)
			e.storedS3Log(t, j)
			e.chunk(t, j, `{"msg":"Repository finished","status":"activated","result":"done","durationMs":7}`)
			run := func(attempt int) error {
				return e.g.Handle(ctx, tasks.Run{Task: &queue.Task{Attempts: attempt,
					Payload: []byte(`{"jobId":"` + j.ID.String() + `"}`)}})
			}

			// Attempts 1 and 2: the error goes up, the task retries.
			for attempt := 1; attempt < queue.TaskMaxAttempts; attempt++ {
				if err := run(attempt); err == nil {
					t.Fatalf("attempt %d: no error for a debug log the store cannot serve", attempt)
				}
				if r := e.row(t, j); r.report || r.result != nil {
					t.Fatalf("attempt %d wrote step 4: %+v", attempt, r)
				}
			}

			// The last attempt: the stdout chunks serve the log.
			if err := run(queue.TaskMaxAttempts); err != nil {
				t.Fatalf("last attempt: %v", err)
			}
			r := e.row(t, j)
			if !r.report || r.status == nil || *r.status != "activated" || r.result == nil || *r.result != "done" ||
				r.duration == nil || *r.duration != 7 || r.content != nil {
				t.Errorf("step 4 of the last attempt: %+v", r)
			}
			if got := e.text(t, `SELECT problems::text FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); got != `[{"msg": "p"}]` {
				t.Errorf("steps 5 to 7 of the last attempt: repo_report problems %s", got)
			}
			logs := e.logs.String()
			if !strings.Contains(logs, c.code) || strings.Contains(logs, s3Detail) || strings.Contains(logs, "secret-test") {
				t.Errorf("the warning must have the S3 code only: %s", logs)
			}
		})
	}
}

// TestIngestRunEveryAttempt checks that one attempt whose debug log the
// store cannot serve does not stop the ingest of the other attempts of the
// job (Spec 7.6: the task ingests each attempt with uploads; the newest
// attempt writes steps 5 to 7): the task still fails, so it retries.
func TestIngestRunEveryAttempt(t *testing.T) {
	ctx := context.Background()
	e, _ := newS3DownEnv(t, http.StatusServiceUnavailable, "SlowDown")
	j := e.ActiveJob(t, "coderpunch/s3two")
	e.storedS3Log(t, j)
	j2 := j
	j2.Attempt = 2
	e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 2, $2, $3, 1, 'default', 'main', $4)`, j.ID, j.RepoID, j.ClaimedAt.Add(time.Minute), j.LogKey)
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported) VALUES ($1, 2, $2, 0)`,
		j.ID, j.RepoID)
	e.upload(t, j2, logstore.KindReport, `{"repositories":{"coderpunch/s3two":{"status":"activated","problems":[]}}}`)

	if err := e.g.Run(ctx, j.ID); err == nil {
		t.Fatal("no error for attempt 1")
	}
	if r := e.row(t, j2); !r.report || r.status == nil || *r.status != "activated" {
		t.Errorf("attempt 2 was not ingested after the failure of attempt 1: %+v", r)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); n != 1 {
		t.Error("the newest attempt wrote no repo_report")
	}
}

// TestIngestLogStoreDownKeepsDebugFacts checks the fallback of Spec 10.1.2
// against an earlier ingest of the attempt that read the debug log (Spec
// 7.6 "Job result (I-08)": content_created only from the debug log): a
// later ingest task whose last attempt finds the store down fails and
// keeps the facts of the debug log; it does not replace them with the
// facts of the stdout chunks, and the counters do not count again.
func TestIngestLogStoreDownKeepsDebugFacts(t *testing.T) {
	ctx := context.Background()
	e, up := newS3DownEnv(t, http.StatusServiceUnavailable, "SlowDown")
	j := e.ActiveJob(t, "coderpunch/s3kept")
	e.upload(t, j, logstore.KindReport, `{"repositories":{"coderpunch/s3kept":{"status":"activated","problems":[]}}}`)
	e.storedS3Log(t, j)
	e.chunk(t, j, `{"msg":"Repository finished","status":"activated","result":"chunks","durationMs":7}`)

	up.Store(true)
	if err := e.g.Run(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	before := e.row(t, j)
	if before.content == nil || *before.content != 4 || *before.result != "done" {
		t.Fatalf("the first ingest did not read the debug log: %+v", before)
	}
	upstream := value(e.m.JobUpstreamRequests.WithLabelValues("api.github.com"))

	up.Store(false)
	err := e.g.Handle(ctx, tasks.Run{Task: &queue.Task{Attempts: queue.TaskMaxAttempts,
		Payload: []byte(`{"jobId":"` + j.ID.String() + `"}`)}})
	if err == nil {
		t.Fatal("no error: the stdout chunks replaced the facts of the debug log")
	}
	after := e.row(t, j)
	if after.content == nil || *after.content != 4 || *after.result != "done" || after.http["api.github.com"] != 12 {
		t.Errorf("the facts of the debug log changed: %+v", after)
	}
	if got := value(e.m.JobUpstreamRequests.WithLabelValues("api.github.com")); got != upstream {
		t.Errorf("the counters counted again: %v, want %v", got, upstream)
	}
}

package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

func value(c prometheus.Counter) float64 {
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		return -1
	}
	return m.GetCounter().GetValue()
}

type fakeReporter struct {
	calls []Input
	err   error
}

func (f *fakeReporter) Report(_ context.Context, tx pgx.Tx, in Input) error {
	f.calls = append(f.calls, in)
	return f.err
}

type ienv struct {
	*logstoretest.Env
	arts *logstore.Artifacts
	g    *Ingester
	m    *metrics.API
	rep  *fakeReporter
}

// newIngestEnv runs the ingest as the role plumbline_api (Spec 3.2.12).
func newIngestEnv(t *testing.T) *ienv {
	t.Helper()
	env := logstoretest.New(t)
	stores, err := logstore.NewStores(config.LogStore{}, env.API)
	if err != nil {
		t.Fatal(err)
	}
	m, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	rep := &fakeReporter{}
	// The label allowlist of Spec 10.4.1: registry.npmjs.org as a
	// depot-http host and npm as a datasource of the pinned CLI.
	g := New(Options{DB: env.API, Logs: logstore.NewReader(env.API, stores, 30), Reporter: rep, Metrics: m,
		Log: slog.New(slog.DiscardHandler), DepotHosts: []config.DepotHost{{Host: "registry.npmjs.org"}},
		Datasources: []string{"npm"}})
	return &ienv{Env: env, arts: logstore.NewArtifacts(stores, 30, nil), g: g, m: m, rep: rep}
}

func (e *ienv) upload(t *testing.T, j logstoretest.Job, kind string, body string) {
	t.Helper()
	if _, err := e.arts.Put(context.Background(), e.API, logstore.PutRequest{JobID: j.ID, Attempt: j.Attempt,
		RepoID: j.RepoID, Kind: kind, LogKey: j.LogKey, Body: strings.NewReader(body), Max: 1 << 20}); err != nil {
		t.Fatal(err)
	}
}

type row struct {
	exit           *int
	status, result *string
	duration       *int64
	report, debug  bool
	http           map[string]int64
	content        *int
	artifactErrors map[string][]artifactError
}

func (e *ienv) row(t *testing.T, j logstoretest.Job) row {
	t.Helper()
	var (
		r        row
		http, ae []byte
	)
	if err := e.Admin.QueryRow(context.Background(), `SELECT exit_code_reported, cli_status, cli_result, duration_ms,
       report_present, debug_log_present, http_requests, content_created, artifact_errors
  FROM plumbline.job_result WHERE job_id = $1 AND attempt = $2`, j.ID, j.Attempt).Scan(&r.exit, &r.status, &r.result,
		&r.duration, &r.report, &r.debug, &http, &r.content, &ae); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(http, &r.http)
	if ae != nil {
		_ = json.Unmarshal(ae, &r.artifactErrors)
	}
	return r
}

// TestIngestJobResult checks steps 1 to 4 of Spec 7.6 (IT-16 for the M1
// part): the report entry of the job repository, the debug log lines, the
// column checks, the counters of Spec 6.10, a rerun with the same rows,
// and the Reporter seam of steps 5 to 9 in the same transaction.
func TestIngestJobResult(t *testing.T) {
	e := newIngestEnv(t)
	ctx := context.Background()
	j := e.ActiveJob(t, "coderpunch/ing")
	// The stats upload wrote the exit code (Spec 7.5).
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported, disk_used_bytes)
VALUES ($1, 1, $2, 0, 800)`, j.ID, j.RepoID)
	e.upload(t, j, logstore.KindReport, `{"repositories":{
  "coderpunch/other":{"status":"disabled"},
  "CoderPunch/Ing":{"status":"onboarded","defaultBranch":"main","problems":[]}}}`)
	e.upload(t, j, logstore.KindDebugLog, sampleLog)

	for run := range 2 {
		if err := e.g.Run(ctx, j.ID); err != nil {
			t.Fatal(err)
		}
		r := e.row(t, j)
		if r.exit == nil || *r.exit != 0 || *r.status != "activated" || *r.result != "done" || *r.duration != 12345 ||
			!r.report || !r.debug || r.content == nil || *r.content != 4 {
			t.Errorf("run %d: %+v", run, r)
		}
		if len(r.http) != 2 || r.http["api.github.com"] != 12 || r.http["registry.npmjs.org"] != 3 {
			t.Errorf("http_requests %v", r.http)
		}
		ae := r.artifactErrors["renovate/lodash"]
		if len(ae) != 1 || strings.Contains(ae[0].Stderr, "secret") || strings.Contains(ae[0].Stderr, "ghp_") {
			t.Errorf("artifact_errors %+v", r.artifactErrors)
		}
		var dbu int64
		if err := e.Admin.QueryRow(ctx, `SELECT disk_used_bytes FROM plumbline.job_result WHERE job_id = $1`, j.ID).Scan(&dbu); err != nil || dbu != 800 {
			t.Errorf("the ingest changed an upload column: %d %v", dbu, err)
		}
	}
	if len(e.rep.calls) != 2 || e.rep.calls[0].Report == nil || !e.rep.calls[0].DebugLog || e.rep.calls[0].FullName != j.FullName {
		t.Errorf("reporter %+v", e.rep.calls)
	}
	if s, _ := e.rep.calls[0].Report.String("defaultBranch"); s != "main" {
		t.Errorf("report entry %v", e.rep.calls[0].Report)
	}
	// The counters count the statistics of the attempt once, also over two runs.
	if got := value(e.m.JobUpstreamRequests.WithLabelValues("api.github.com")); got != 12 {
		t.Errorf("upstream %v", got)
	}
	if got := value(e.m.JobHTTPRevalidated.WithLabelValues("api.github.com")); got != 3 {
		t.Errorf("revalidated %v", got)
	}
	if got := value(e.m.JobDatasourceCache.WithLabelValues("npm", "registry.npmjs.org", "hit")); got != 5 {
		t.Errorf("datasource %v", got)
	}

	// A failing seam rolls back step 4 as well (one transaction).
	e.Exec(t, `UPDATE plumbline.job_result SET cli_result = 'before' WHERE job_id = $1`, j.ID)
	e.rep.err = errors.New("reporting failed")
	if err := e.g.Run(ctx, j.ID); err == nil {
		t.Fatal("no error")
	}
	if r := e.row(t, j); *r.result != "before" {
		t.Errorf("step 4 committed without steps 5 to 9: %q", *r.result)
	}
}

// TestIngestCountsOnce checks that the counters of Spec 7.6 and Spec 6.10
// (plumbline_job_upstream_requests_total, plumbline_job_http_revalidated_total,
// plumbline_job_datasource_cache_total: the requests of the CLI from the HTTP
// statistics) count the debug log of each attempt once. Run ingests every
// attempt of the job, and Spec 7.5 starts a new ingest task for an upload
// after the start of the previous task, and for the uploads of a retry
// (Spec 5.10.2).
func TestIngestCountsOnce(t *testing.T) {
	e := newIngestEnv(t)
	ctx := context.Background()
	j := e.ActiveJob(t, "coderpunch/retry")
	upstream := func() float64 { return value(e.m.JobUpstreamRequests.WithLabelValues("api.github.com")) }
	revalidated := func() float64 { return value(e.m.JobHTTPRevalidated.WithLabelValues("api.github.com")) }
	hits := func() float64 {
		return value(e.m.JobDatasourceCache.WithLabelValues("npm", "registry.npmjs.org", "hit"))
	}

	// Attempt 1 has stdout chunks only at first: no statistics to count.
	w, _ := logstore.NewChunkWriter(logstore.ChunkWriterConfig{JobID: j.ID, Attempt: 1})
	w.WriteLine(time.Now(), []byte(`{"msg":"Repository finished","status":"activated","result":"done","durationMs":5}`))
	c, _ := w.Flush()
	for _, r := range c.Rows {
		if _, err := e.Controller.Exec(ctx, `INSERT INTO plumbline.job_log_chunk
       (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, c.JobID, c.Attempt, r.Seq, r.Data, r.RawBytes, r.LineCount, r.FirstTime, r.LastTime); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.g.Run(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if got := upstream(); got != 0 {
		t.Errorf("stdout chunks counted: upstream %v", got)
	}

	// The debug log of attempt 1 arrives; two ingest tasks run.
	e.upload(t, j, logstore.KindDebugLog, sampleLog)
	for range 2 {
		if err := e.g.Run(ctx, j.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := upstream(); got != 12 {
		t.Errorf("attempt 1 ingested twice: upstream %v, want 12", got)
	}

	// The retry (attempt 2) uploads its debug log; its ingest task ingests
	// attempts 1 and 2. A later upload of attempt 2 starts a third task.
	e.Exec(t, `UPDATE plumbline.job SET attempts = 2 WHERE id = $1`, j.ID)
	e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 2, $2, now(), 1, 'default', 'main', $3)`, j.ID, j.RepoID, j.LogKey)
	j2 := j
	j2.Attempt = 2
	e.upload(t, j2, logstore.KindDebugLog, sampleLog)
	if err := e.g.Run(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	e.upload(t, j2, logstore.KindReport, `{"repositories":{"coderpunch/retry":{"status":"activated"}}}`)
	if err := e.g.Run(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if got := upstream(); got != 24 {
		t.Errorf("upstream %v, want 24 (12 for each attempt)", got)
	}
	if got := revalidated(); got != 6 {
		t.Errorf("revalidated %v, want 6", got)
	}
	if got := hits(); got != 10 {
		t.Errorf("datasource hits %v, want 10", got)
	}
	for _, a := range []int{1, 2} {
		ja := j
		ja.Attempt = a
		if r := e.row(t, ja); r.content == nil || *r.content != 4 || r.http["api.github.com"] != 12 {
			t.Errorf("attempt %d row %+v", a, r)
		}
	}
}

// TestIngestFallbacks checks the inputs of Spec 7.6 without uploads: the
// line Repository finished from the stdout chunks when the debug log is
// absent; the report status when the line is absent; no report entry of
// the job repository gives report_present false.
func TestIngestFallbacks(t *testing.T) {
	e := newIngestEnv(t)
	ctx := context.Background()
	j := e.ActiveJob(t, "coderpunch/fallback")
	e.upload(t, j, logstore.KindReport, `{"repositories":{"coderpunch/other":{"status":"disabled"}}}`)
	w, _ := logstore.NewChunkWriter(logstore.ChunkWriterConfig{JobID: j.ID, Attempt: 1})
	w.WriteLine(time.Now(), []byte(`{"msg":"PR created"}`))
	w.WriteLine(time.Now(), []byte(`{"msg":"Repository finished","status":"onboarding","result":"onboarding","durationMs":5}`))
	c, _ := w.Flush()
	for _, r := range c.Rows {
		if _, err := e.Controller.Exec(ctx, `INSERT INTO plumbline.job_log_chunk
       (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, c.JobID, c.Attempt, r.Seq, r.Data, r.RawBytes, r.LineCount, r.FirstTime, r.LastTime); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.g.Run(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	r := e.row(t, j)
	if *r.status != "onboarding" || *r.result != "onboarding" || *r.duration != 5 || r.report || r.debug ||
		r.content != nil || r.exit != nil || len(r.http) != 0 {
		t.Errorf("%+v", r)
	}

	// Only a report: the status of the report entry.
	j2 := e.ActiveJob(t, "coderpunch/onlyreport")
	e.upload(t, j2, logstore.KindReport, `{"repositories":{"coderpunch/onlyreport":{"status":"disabled"}}}`)
	if err := e.g.Run(ctx, j2.ID); err != nil {
		t.Fatal(err)
	}
	if r := e.row(t, j2); *r.status != "disabled" || r.result != nil || !r.report {
		t.Errorf("%+v", r)
	}
	// A report that does not decode is not used.
	j3 := e.ActiveJob(t, "coderpunch/badreport")
	e.upload(t, j3, logstore.KindReport, strings.Repeat("[", 100)+strings.Repeat("]", 100))
	if err := e.g.Run(ctx, j3.ID); err != nil {
		t.Fatal(err)
	}
	if r := e.row(t, j3); r.report || r.status != nil {
		t.Errorf("%+v", r)
	}
}

// TestIngestTask checks the task of Spec 7.5 "Ingest task": executor api,
// dedup key ingest:<job ID>, not_before now() + 5 s; a second insert finds
// the pending task; the handler decodes the payload and a bad payload fails
// without a retry.
func TestIngestTask(t *testing.T) {
	e := newIngestEnv(t)
	ctx := context.Background()
	j := e.ActiveJob(t, "coderpunch/task")
	q := queue.NewTasks(e.API, nil)
	n := Task(j.ID.String(), j.OrgID, j.FullName)
	id1, added1, err := q.Add(ctx, nil, n)
	if err != nil || !added1 {
		t.Fatal(added1, err)
	}
	id2, added2, err := q.Add(ctx, nil, n)
	if err != nil || added2 || id2 != id1 {
		t.Errorf("second insert %v %v %v", id2, added2, err)
	}
	if c := e.Int(t, `SELECT count(*) FROM plumbline.task WHERE id = $1 AND executor = 'api' AND type = 'external'
   AND dedup_key = $2 AND not_before > now() + interval '3 seconds' AND org_id = $3`, id1, "ingest:"+j.ID.String(), j.OrgID); c != 1 {
		t.Error("task row")
	}
	e.upload(t, j, logstore.KindDebugLog, sampleLog)
	if err := e.g.Handle(ctx, tasks.Run{Task: &queue.Task{Payload: n.Payload}}); err != nil {
		t.Fatal(err)
	}
	if r := e.row(t, j); r.result == nil || *r.result != "done" {
		t.Errorf("%+v", r)
	}
	for _, p := range []string{`{"jobId":"x"}`, `{"jobId":"` + j.ID.String() + `","x":1}`} {
		err := e.g.Handle(ctx, tasks.Run{Task: &queue.Task{Payload: json.RawMessage(p)}})
		// tasks.Permanent wraps the error in the unexported type tasks.permanent.
		if fmt.Sprintf("%T", err) != "tasks.permanent" {
			t.Errorf("payload %s: %T %v", p, err, err)
		}
	}
	// A job without uploads has nothing to ingest.
	if err := e.g.Run(ctx, [16]byte{9}); err != nil {
		t.Error(err)
	}
}

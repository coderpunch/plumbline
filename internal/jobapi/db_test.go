package jobapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/gzip"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type tenv struct {
	*logstoretest.Env
	svc *Service
	h   *Handler
	m   *metrics.API
	log *syncBuf
}

// newEnv runs the service as the role plumbline_api (Spec 3.2.12), so each
// test also checks the grants of the role.
func newEnv(t *testing.T, lim Limits) *tenv {
	t.Helper()
	return newEnvMemory(t, lim, 0)
}

// newEnvMemory is newEnv with the upload memory budget mem (0: the default).
func newEnvMemory(t *testing.T, lim Limits, mem int64) *tenv {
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
	buf := &syncBuf{}
	log := slog.New(slog.NewTextHandler(buf, nil))
	if lim.DiskFilters == nil {
		lim.DiskFilters = []string{"/dev/**"}
	}
	// A cap that the test does not set gets the initial value of Spec 9.2,
	// as from the default configuration.
	for _, c := range []struct {
		v   *int64
		def int64
	}{{&lim.LogMaxBytes, DefaultLogMaxBytes}, {&lim.ReportMaxBytes, DefaultReportMaxBytes}, {&lim.CacheMaxBytes, DefaultCacheMaxBytes}} {
		if *c.v == 0 {
			*c.v = c.def
		}
	}
	svc, err := NewService(Options{Pool: env.API, Artifacts: logstore.NewArtifacts(stores, 30, log),
		Tasks: queue.NewTasks(env.API, nil), Limits: lim, Metrics: m, Log: log, UploadMemoryBytes: mem})
	if err != nil {
		t.Fatal(err)
	}
	return &tenv{Env: env, svc: svc, h: NewHandler(svc, "1.2.3", m, log), m: m, log: buf}
}

// value reads a counter (testutil needs a module that go.sum does not have).
func value(c prometheus.Counter) float64 {
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		return -1
	}
	return m.GetCounter().GetValue()
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// identity is what Authenticate returns for the token of j.
func identity(j logstoretest.Job) JobIdentity {
	return JobIdentity{JobID: j.ID.String(), Attempt: j.Attempt, RepoID: j.RepoID, FullName: j.FullName, TenantID: "default"}
}

type req struct {
	method, path, token string
	body                []byte
	hdr                 map[string]string
}

func (e *tenv) do(r req) *httptest.ResponseRecorder {
	hr := httptest.NewRequest(r.method, "https://plumbline-api.plumbline.svc:8444"+r.path, bytes.NewReader(r.body))
	if r.token != "" {
		hr.Header.Set("Authorization", "Bearer "+r.token)
	}
	for k, v := range r.hdr {
		if v == "" {
			hr.Header.Del(k)
		} else {
			hr.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, hr)
	return w
}

// put sends an upload as the wrapper does: gzip, with the SHA-256 of the
// decoded body (Spec 5.3.4). hdr overrides headers ("" removes one).
func (e *tenv) put(path, token string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	h := map[string]string{"Content-Encoding": "gzip", HeaderContentSHA256: sha(body),
		"Content-Type": "application/octet-stream"}
	for k, v := range hdr {
		h[k] = v
	}
	raw := body
	if h["Content-Encoding"] == "gzip" {
		raw = gz(body)
	}
	return e.do(req{method: http.MethodPut, path: path, token: token, body: raw, hdr: h})
}

func code(t *testing.T, w *httptest.ResponseRecorder) apierr.Code {
	t.Helper()
	if w.Body.Len() == 0 {
		return ""
	}
	var body apierr.ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	if body.Reason == "" || body.URL == "" {
		t.Errorf("ErrorResponse without reason or url: %s", w.Body.String())
	}
	if w.Code == http.StatusConflict && body.Reason != string(body.PlumblineCode) {
		t.Errorf("409 reason %q, want the machine code (job API is strict, Spec 7.2)", body.Reason)
	}
	return body.PlumblineCode
}

func expect(t *testing.T, w *httptest.ResponseRecorder, status int, c apierr.Code) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d; body %s", w.Code, status, w.Body.String())
	}
	if got := code(t, w); got != c {
		t.Fatalf("plumblineCode %q, want %q", got, c)
	}
}

var statsBody = []byte(`{"exitCode":0,"sigterm":false,"disks":[` +
	`{"source":"/dev/vdb","target":"/tmp","sizeBytes":1000,"usedBytes":800,"usedPercent":80},` +
	`{"source":"/dev/vdc","target":"/opt/containerbase","sizeBytes":1000,"usedBytes":100,"usedPercent":10}]}`)

func cacheFile(repo string, rev int, payload string) []byte {
	return fmt.Appendf(nil, `{"revision":%d,"repository":%q,"fingerprint":"fp","payload":%q,"hash":"h"}`, rev, repo, payload)
}

// TestAuthentication checks the credential of Spec 7.5 on each path: a
// request without a valid job API token gets 401 without a body; an
// expired or revoked token is not valid; another credential is not
// accepted (Spec 8.4). The counters of Spec 10.4.4 count the checks.
func TestAuthentication(t *testing.T) {
	e := newEnv(t, Limits{})
	job := e.ActiveJob(t, "coderpunch/auth")
	expired, _ := e.AddToken(t, job, -time.Second)
	revoked, revokedHash := e.AddToken(t, job, time.Hour)
	e.Exec(t, `UPDATE plumbline.job_token SET revoked_at = now() WHERE token_hash = $1`, revokedHash[:])
	unknown, _, _ := NewToken()

	routes := []struct {
		method, path string
		body         []byte
	}{
		{http.MethodGet, PathRepoCache, nil},
		{http.MethodPut, PathStats, statsBody},
		{http.MethodPut, PathLog, []byte("{}\n")},
		{http.MethodPut, PathReport, []byte(`{}`)},
		{http.MethodPut, PathRepoCache, cacheFile("coderpunch/auth", 1, "p")},
	}
	bad := []struct{ name, header string }{
		{"no header", ""},
		{"basic", "Basic dXNlcjpwYXNz"},
		{"bearer without token", "Bearer "},
		{"not a token", "Bearer not-a-token"},
		{"unknown token", "Bearer " + unknown},
		{"expired", "Bearer " + expired},
		{"revoked", "Bearer " + revoked},
		{"server secret", "Bearer " + strings.Repeat("s", 64)},
	}
	for _, rt := range routes {
		for _, b := range bad {
			t.Run(rt.method+" "+rt.path+" "+b.name, func(t *testing.T) {
				w := e.do(req{method: rt.method, path: rt.path, body: rt.body,
					hdr: map[string]string{"Authorization": b.header, HeaderContentSHA256: sha(rt.body)}})
				if w.Code != http.StatusUnauthorized || w.Body.Len() != 0 {
					t.Fatalf("%d %q", w.Code, w.Body.String())
				}
				if w.Header().Get("Cache-Control") != "no-store" {
					t.Error("Cache-Control")
				}
			})
		}
		t.Run(rt.method+" "+rt.path+" good token", func(t *testing.T) {
			w := e.do(req{method: rt.method, path: rt.path, token: job.Token, body: rt.body,
				hdr: map[string]string{HeaderContentSHA256: sha(rt.body)}})
			if w.Code == http.StatusUnauthorized {
				t.Fatalf("good token refused")
			}
		})
	}
	if got := value(e.m.AuthRequests.WithLabelValues("job-token", "denied")); got != 10 {
		t.Errorf("denied %v, want 10 (expired and revoked on 5 routes)", got)
	}
	if got := value(e.m.AuthRequests.WithLabelValues("job-token", "ok")); got != 5 {
		t.Errorf("ok %v", got)
	}
	if got := value(e.m.Ingest.WithLabelValues(KindStats, "unauthorized")); got != float64(len(bad)) {
		t.Errorf("unauthorized stats %v", got)
	}
	if strings.Contains(e.log.String(), job.Token) || strings.Contains(e.log.String(), expired) {
		t.Error("a token is in the log")
	}
}

// TestTokenGraceAfterPodEnd checks Spec 7.5 "Cancel and the job API": after
// the Pod end, expires_at is now plus limits.jobTokenGrace; until then the
// wrapper can send stats, log and report; after it each call gets 401.
func TestTokenGraceAfterPodEnd(t *testing.T) {
	e := newEnv(t, Limits{})
	job := e.ActiveJob(t, "coderpunch/grace")
	// The "Pod ended" write of Spec 3.3.6 with a grace of 60 s.
	e.Exec(t, `UPDATE plumbline.job SET state = 'finishing', finishing_at = now() WHERE id = $1`, job.ID)
	e.Exec(t, `UPDATE plumbline.job_token SET expires_at = now() + make_interval(secs => 60) WHERE job_id = $1`, job.ID)
	expect(t, e.put(PathStats, job.Token, []byte(`{"exitCode":143,"sigterm":true,"disks":[]}`), nil), 204, "")
	expect(t, e.put(PathLog, job.Token, []byte("{\"msg\":\"partial\"}\n"), nil), 204, "")
	expect(t, e.put(PathReport, job.Token, []byte(`{"repositories":{}}`), nil), 204, "")
	// The grace ends.
	e.Exec(t, `UPDATE plumbline.job_token SET expires_at = now() - interval '1 second' WHERE job_id = $1`, job.ID)
	for _, p := range []string{PathStats, PathLog, PathReport, PathRepoCache} {
		if w := e.put(p, job.Token, []byte(`{}`), nil); w.Code != 401 {
			t.Errorf("%s after the grace: %d", p, w.Code)
		}
	}
}

// TestRoutes checks the paths and methods of Spec 7.5 and the headers of
// Spec 7.2 on each response.
func TestRoutes(t *testing.T) {
	e := newEnv(t, Limits{})
	job := e.ActiveJob(t, "coderpunch/routes")
	w := e.do(req{method: http.MethodGet, path: "/job/v1/other", token: job.Token})
	if w.Code != 404 {
		t.Errorf("unknown path %d", w.Code)
	}
	for _, c := range []struct{ method, path, allow string }{
		{http.MethodGet, PathStats, "PUT"}, {http.MethodPost, PathLog, "PUT"}, {http.MethodDelete, PathRepoCache, "GET, PUT"},
	} {
		w := e.do(req{method: c.method, path: c.path, token: job.Token})
		if w.Code != 405 || w.Header().Get("Allow") != c.allow {
			t.Errorf("%s %s: %d %q", c.method, c.path, w.Code, w.Header().Get("Allow"))
		}
	}
	w = e.put(PathStats, job.Token, statsBody, nil)
	h := w.Header()
	if h.Get("Cache-Control") != "no-store" || h.Get(apierr.HeaderVersion) != "1.2.3" {
		t.Errorf("headers %v", h)
	}
	if _, err := uuid.Parse(h.Get(apierr.HeaderRequestID)); err != nil {
		t.Errorf("request ID %q", h.Get(apierr.HeaderRequestID))
	}
}

// TestPutStats checks the stats upload of Spec 7.5 and the disk rule of
// Spec 5.3.5: 204; job_result.disk_use and disk_used_bytes (the largest
// usedBytes); the warning above the threshold; 400 for a body that is not a
// JobStats object; 413 above 64 KiB; 415 for another Content-Encoding; and
// the ingest task with dedup_key ingest:<job ID> and not_before now() + 5 s.
func TestPutStats(t *testing.T) {
	e := newEnv(t, Limits{DiskWarnThreshold: 70})
	job := e.ActiveJob(t, "coderpunch/stats")

	expect(t, e.put(PathStats, job.Token, statsBody, nil), 204, "")
	var (
		exit int
		used int64
		disk []byte
	)
	if err := e.Admin.QueryRow(context.Background(), `SELECT exit_code_reported, disk_used_bytes, disk_use
  FROM plumbline.job_result WHERE job_id = $1 AND attempt = 1`, job.ID).Scan(&exit, &used, &disk); err != nil {
		t.Fatal(err)
	}
	var disks []DiskUse
	_ = json.Unmarshal(disk, &disks)
	if exit != 0 || used != 800 || len(disks) != 2 || disks[0].Target != "/tmp" {
		t.Errorf("row %d %d %s", exit, used, disk)
	}
	if got := value(e.m.JobDiskWarnings.WithLabelValues("m")); got != 1 {
		t.Errorf("disk warnings %v", got)
	}
	if !strings.Contains(e.log.String(), "above the threshold") {
		t.Error("no disk warning in the log")
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.task WHERE action = 'ingest' AND dedup_key = $1
   AND executor = 'api' AND state = 'pending' AND not_before > now() + interval '3 seconds'
   AND payload->>'jobId' = $2 AND repositories = ARRAY[$3]`, "ingest:"+job.ID.String(), job.ID.String(), job.FullName); n != 1 {
		t.Errorf("ingest task %d", n)
	}

	// A second upload replaces the first; the pending task absorbs it. An exit
	// code out of range is stored as NULL (Spec 7.6).
	expect(t, e.put(PathStats, job.Token, []byte(`{"exitCode":300,"sigterm":false,"disks":[]}`), nil), 204, "")
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job_result WHERE job_id = $1 AND exit_code_reported IS NULL
   AND disk_used_bytes IS NULL`, job.ID); n != 1 {
		t.Error("second stats upload")
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.task WHERE action = 'ingest'`); n != 1 {
		t.Errorf("tasks %d", n)
	}

	cases := []struct {
		name   string
		body   []byte
		hdr    map[string]string
		status int
		code   apierr.Code
	}{
		{"not json", []byte(`exit=0`), nil, 400, apierr.CodeInvalidBody},
		{"unknown field", []byte(`{"exitCode":0,"x":1}`), nil, 400, apierr.CodeInvalidBody},
		{"wrong type", []byte(`{"exitCode":"0"}`), nil, 400, apierr.CodeInvalidBody},
		{"percent", []byte(`{"exitCode":0,"disks":[{"usedPercent":101}]}`), nil, 400, apierr.CodeInvalidBody},
		// Spec 7.5 "Upload rules": null is not a JobStats object.
		{"null", []byte(`null`), nil, 400, apierr.CodeInvalidBody},
		// Spec 7.2: the keys are case-sensitive, also in a DiskUse.
		{"key case", []byte(`{"ExitCode":1}`), nil, 400, apierr.CodeInvalidBody},
		{"disk key case", []byte(`{"exitCode":0,"disks":[{"Source":"/dev/vda"}]}`), nil, 400, apierr.CodeInvalidBody},
		{"too large", append([]byte(`{"exitCode":0,"disks":[`), bytes.Repeat([]byte(" "), StatsMaxBytes)...), nil, 413, apierr.CodeUploadTooLarge},
		{"encoding", statsBody, map[string]string{"Content-Encoding": "br"}, 415, apierr.CodeUnsupportedEncoding},
		{"identity", statsBody, map[string]string{"Content-Encoding": "identity"}, 204, ""},
		{"no encoding", statsBody, map[string]string{"Content-Encoding": ""}, 204, ""},
		{"hash mismatch is a warning", statsBody, map[string]string{HeaderContentSHA256: sha([]byte("x"))}, 204, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			expect(t, e.put(PathStats, job.Token, c.body, c.hdr), c.status, c.code)
		})
	}
	if got := value(e.m.Ingest.WithLabelValues(KindStats, "invalid")); got != 8 {
		t.Errorf("invalid %v", got)
	}
	if got := value(e.m.Ingest.WithLabelValues(KindStats, "too-large")); got != 1 {
		t.Errorf("too-large %v", got)
	}
}

// TestLogKeyOfAttempt checks Spec 3.5.3: each attempt has its own log key,
// and an upload takes the key of the attempt of its token.
func TestLogKeyOfAttempt(t *testing.T) {
	e := newEnv(t, Limits{})
	jobs := []logstoretest.Job{e.ActiveJob(t, "coderpunch/keys")}
	for _, attempt := range []int{3, 2} {
		j := jobs[0]
		j.Attempt, j.LogKey = attempt, strings.Replace(j.LogKey, "_103000_", fmt.Sprintf("_1%d3000_", attempt), 1)
		e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, $2, $3, now(), 1, 'default', 'main', $4)`, j.ID, j.Attempt, j.RepoID, j.LogKey)
		j.Token, _ = e.AddToken(t, j, time.Hour)
		jobs = append(jobs, j)
	}
	for _, j := range jobs {
		expect(t, e.put(PathLog, j.Token, []byte("{}\n"), nil), 204, "")
		var key string
		if err := e.Admin.QueryRow(context.Background(), `SELECT location FROM plumbline.job_artifact
 WHERE job_id = $1 AND attempt = $2`, j.ID, j.Attempt).Scan(&key); err != nil {
			t.Fatal(err)
		}
		if key != j.LogKey {
			t.Errorf("the log of attempt %d has the key %s, want %s", j.Attempt, key, j.LogKey)
		}
	}
}

// TestPutLog checks the debug log upload of Spec 7.5: 204 and the log
// store write of Spec 3.5.4; Plumbline-Truncated is recorded; a body above
// the limit is not refused but cut; a hash mismatch is stored with the
// SHA-256 of the store and a warning; 415 for another encoding.
func TestPutLog(t *testing.T) {
	e := newEnv(t, Limits{LogMaxBytes: 1000})
	job := e.ActiveJob(t, "coderpunch/log")
	ctx := context.Background()
	body := []byte(strings.Repeat(`{"level":20,"msg":"x"}`+"\n", 10))

	expect(t, e.put(PathLog, job.Token, body, nil), 204, "")
	check := func(want []byte, truncated bool) {
		t.Helper()
		var (
			sum []byte
			tr  bool
		)
		if err := e.Admin.QueryRow(ctx, `SELECT a.sha256, a.truncated FROM plumbline.job_artifact a
  JOIN plumbline.job_result r USING (job_id, attempt)
 WHERE a.job_id = $1 AND a.kind = 'debug-log' AND a.state = 'stored' AND r.debug_log_present`, job.ID).Scan(&sum, &tr); err != nil {
			t.Fatal(err)
		}
		if hex.EncodeToString(sum) != sha(want) || tr != truncated {
			t.Errorf("sha %x truncated %v", sum, tr)
		}
		stores, _ := logstore.NewStores(config.LogStore{}, e.API)
		rc, err := logstore.NewReader(e.API, stores, 30).OpenArtifact(ctx, job.ID, 1, logstore.KindDebugLog)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(rc)
		_ = rc.Close()
		if !bytes.Equal(got, want) {
			t.Errorf("stored %q", got)
		}
	}
	check(body, false)

	// logSince returns the API log written since the mark.
	mark := 0
	logSince := func() string {
		t.Helper()
		all := e.log.String()
		out := all[mark:]
		mark = len(all)
		return out
	}
	const (
		cutWarning  = "above the limit"
		hashWarning = "does not match the body"
	)
	logSince()

	// Spec 7.5 "Content hash": the wrapper cut the log (Plumbline-Truncated)
	// and the hash matches: no warning, the API cut nothing.
	expect(t, e.put(PathLog, job.Token, body, map[string]string{HeaderTruncated: "true"}), 204, "")
	check(body, true)
	if l := logSince(); strings.Contains(l, cutWarning) || strings.Contains(l, hashWarning) {
		t.Errorf("warning for a log that the wrapper cut, with a correct hash: %s", l)
	}

	// Spec 7.5 "Content hash": the wrapper cut the log and the hash does not
	// match: the API stores the body with its own SHA-256 and writes the
	// mismatch warning, not the warning of a cut above the limit.
	expect(t, e.put(PathLog, job.Token, body, map[string]string{HeaderTruncated: "true",
		HeaderContentSHA256: sha([]byte("other"))}), 204, "")
	check(body, true)
	if l := logSince(); !strings.Contains(l, hashWarning) || strings.Contains(l, cutWarning) {
		t.Errorf("a log that the wrapper cut, with a wrong hash: want only the hash warning, log: %s", l)
	}

	// Spec 7.5: the API cut the body above the limit; the hash is not checked.
	big := bytes.Repeat([]byte("y"), 1500)
	expect(t, e.put(PathLog, job.Token, big, nil), 204, "")
	check(big[:1000], true)
	if l := logSince(); !strings.Contains(l, cutWarning) || strings.Contains(l, hashWarning) {
		t.Errorf("a body above the limit: want only the cut warning, log: %s", l)
	}

	other := []byte("{\"msg\":\"z\"}\n")
	expect(t, e.put(PathLog, job.Token, other, map[string]string{HeaderContentSHA256: sha([]byte("other"))}), 204, "")
	check(other, false)
	if l := logSince(); !strings.Contains(l, hashWarning) {
		t.Errorf("no hash warning: %s", l)
	}
	expect(t, e.put(PathLog, job.Token, other, map[string]string{"Content-Encoding": "compress"}), 415, apierr.CodeUnsupportedEncoding)
	if got := value(e.m.Ingest.WithLabelValues(KindLog, "stored")); got != 5 {
		t.Errorf("stored %v", got)
	}
	if got := value(e.m.IngestBytes.WithLabelValues(KindLog)); got != float64(3*len(body)+1000+len(other)) {
		t.Errorf("bytes %v", got)
	}
}

// TestPutReport checks the report upload of Spec 7.5: 204 and an artifact
// of the postgres store; 400 for a body that is not JSON; 413 above the
// limit; 415 for another encoding.
func TestPutReport(t *testing.T) {
	e := newEnv(t, Limits{ReportMaxBytes: 100})
	job := e.ActiveJob(t, "coderpunch/report")
	good := []byte(`{"repositories":{"coderpunch/report":{"status":"activated"}}}`)
	expect(t, e.put(PathReport, job.Token, good, nil), 204, "")
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job_artifact WHERE job_id = $1 AND kind = 'report'
   AND store = 'postgres' AND state = 'stored'`, job.ID); n != 1 {
		t.Error("report artifact")
	}
	expect(t, e.put(PathReport, job.Token, []byte(`{"repositories":`), nil), 400, apierr.CodeInvalidBody)
	expect(t, e.put(PathReport, job.Token, []byte(`{"x":"`+strings.Repeat("a", 100)+`"}`), nil), 413, apierr.CodeUploadTooLarge)
	expect(t, e.put(PathReport, job.Token, good, map[string]string{"Content-Encoding": "deflate"}), 415, apierr.CodeUnsupportedEncoding)
	expect(t, e.put(PathReport, job.Token, good, map[string]string{"Content-Encoding": "gzip", HeaderContentSHA256: ""}), 204, "")
}

// TestRepoCacheChecks checks the six checks of the repository cache upload
// of Spec 7.5 in their order, and that a refused upload never replaces the
// stored copy (Spec 3.8.4 data-safety rule 1).
func TestRepoCacheChecks(t *testing.T) {
	e := newEnv(t, Limits{CacheMaxBytes: 200})
	ctx := context.Background()
	good := cacheFile("coderpunch/cache", 13, "payload-1")

	type step struct {
		name   string
		setup  func(job logstoretest.Job)
		body   []byte
		hdr    map[string]string
		status int
		code   apierr.Code
	}
	steps := []step{
		{name: "1 newer attempt", setup: func(j logstoretest.Job) {
			e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 2, $2, now(), 1, 'default', 'main', $3)`, j.ID, j.RepoID, j.LogKey)
		}, body: good, hdr: map[string]string{"Content-Encoding": "br"}, status: 409, code: apierr.CodeAttemptNotActive},
		{name: "1 back to pending", setup: func(j logstoretest.Job) {
			e.Exec(t, `UPDATE plumbline.job SET state = 'pending', claimed_at = NULL, claimed_epoch = NULL, pool = NULL,
       queue_at_dequeue = NULL WHERE id = $1`, j.ID)
		}, body: good, status: 409, code: apierr.CodeAttemptNotActive},
		{name: "2 cancelled", setup: func(j logstoretest.Job) {
			e.Exec(t, `INSERT INTO plumbline.job_cancel (job_id, requested_by) VALUES ($1, 'tester')`, j.ID)
		}, body: good, hdr: map[string]string{"Content-Encoding": "br", HeaderContentSHA256: ""}, status: 409, code: apierr.CodeJobCancelled},
		{name: "3 in progress", setup: func(j logstoretest.Job) {
			conn := dbtest.ConnAs(t, e.URL, dbtest.RoleAPI)
			key := lockKey(KindRepoCache, JobIdentity{JobID: j.ID.String(), Attempt: 1})
			if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
				t.Fatal(err)
			}
		}, body: good, hdr: map[string]string{"Content-Encoding": "br"}, status: 409, code: apierr.CodeUploadInProgress},
		{name: "4 encoding", body: good, hdr: map[string]string{"Content-Encoding": "br", HeaderContentSHA256: ""},
			status: 415, code: apierr.CodeUnsupportedEncoding},
		{name: "4 size before the hash", body: cacheFile("coderpunch/cache", 1, strings.Repeat("p", 200)),
			hdr: map[string]string{HeaderContentSHA256: ""}, status: 413, code: apierr.CodeUploadTooLarge},
		{name: "5 hash absent", body: good, hdr: map[string]string{HeaderContentSHA256: ""}, status: 422, code: apierr.CodeContentSHA256Mismatch},
		{name: "5 hash other", body: good, hdr: map[string]string{HeaderContentSHA256: sha([]byte("x"))}, status: 422, code: apierr.CodeContentSHA256Mismatch},
		{name: "5 hash before the format", body: []byte("not json"), hdr: map[string]string{HeaderContentSHA256: sha([]byte("x"))},
			status: 422, code: apierr.CodeContentSHA256Mismatch},
		{name: "6 empty", body: []byte{}, status: 400, code: apierr.CodeInvalidBody},
		{name: "6 not json", body: []byte("not json"), status: 400, code: apierr.CodeInvalidBody},
		{name: "6 other repository", body: cacheFile("coderpunch/other", 1, "p"), status: 400, code: apierr.CodeInvalidBody},
		{name: "6 empty payload", body: cacheFile("coderpunch/cache", 1, ""), status: 400, code: apierr.CodeInvalidBody},
		{name: "identity ok", body: good, hdr: map[string]string{"Content-Encoding": "identity"}, status: 204},
	}
	for i, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			job := e.ActiveJob(t, fmt.Sprintf("coderpunch/cache%d", i))
			body := bytes.ReplaceAll(s.body, []byte("coderpunch/cache\""), fmt.Appendf(nil, "coderpunch/cache%d\"", i))
			hdr := map[string]string{HeaderContentSHA256: sha(body)}
			for k, v := range s.hdr {
				hdr[k] = v
			}
			// A stored copy that a refused upload must keep.
			e.Exec(t, `INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, 1, '\x01', 1, 1, $2, $3)`, job.RepoID, bytes.Repeat([]byte{7}, 32), uuid.New())
			if s.setup != nil {
				s.setup(job)
			}
			expect(t, e.put(PathRepoCache, job.Token, body, hdr), s.status, s.code)
			want := int64(1)
			if s.status == 204 {
				want = 2
			}
			if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1`, job.RepoID); n != want {
				t.Errorf("generations %d, want %d", n, want)
			}
			stored := e.Int(t, `SELECT count(*) FROM plumbline.job_result WHERE job_id = $1 AND repo_cache_stored`, job.ID)
			if (stored == 1) != (s.status == 204) {
				t.Errorf("repo_cache_stored %d", stored)
			}
		})
	}
	for _, c := range []struct {
		result string
		want   float64
	}{{"conflict", 4}, {"invalid", 8}, {"too-large", 1}, {"stored", 1}} {
		if got := value(e.m.Ingest.WithLabelValues(KindRepoCache, c.result)); got != c.want {
			t.Errorf("%s %v, want %v", c.result, got, c.want)
		}
	}
}

// TestRepoCacheRoundTrip checks PUT and GET /job/v1/repo-cache (Spec 7.5,
// Spec 6.2): 404 without a cache; the stored file comes back without change,
// with gzip if the request allows it; two generations are kept; an upload
// equal to the newest generation keeps the stored copies (kept-old).
func TestRepoCacheRoundTrip(t *testing.T) {
	e := newEnv(t, Limits{})
	job := e.ActiveJob(t, "coderpunch/roundtrip")
	get := func(acceptGzip bool) *httptest.ResponseRecorder {
		h := map[string]string{"Accept-Encoding": "identity"}
		if acceptGzip {
			h["Accept-Encoding"] = "gzip"
		}
		return e.do(req{method: http.MethodGet, path: PathRepoCache, token: job.Token, hdr: h})
	}
	expect(t, get(true), 404, apierr.CodeRepoCacheNotFound)

	files := [][]byte{
		cacheFile(job.FullName, 13, strings.Repeat("a", 5000)),
		cacheFile(job.FullName, 13, strings.Repeat("b", 5000)),
		cacheFile(job.FullName, 13, strings.Repeat("c", 5000)),
	}
	for i, f := range files {
		expect(t, e.put(PathRepoCache, job.Token, f, nil), 204, "")
		w := get(i%2 == 0)
		if w.Code != 200 {
			t.Fatalf("get %d", w.Code)
		}
		got := w.Body.Bytes()
		if i%2 == 0 {
			if w.Header().Get("Content-Encoding") != "gzip" {
				t.Fatal("no gzip")
			}
			r, err := gzip.NewReader(bytes.NewReader(got))
			if err != nil {
				t.Fatal(err)
			}
			got, _ = io.ReadAll(r)
		} else if w.Header().Get("Content-Encoding") != "" {
			t.Error("gzip without Accept-Encoding")
		}
		if !bytes.Equal(got, f) {
			t.Fatalf("round trip %d: %d bytes", i, len(got))
		}
	}
	gens := e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1 AND generation IN (2, 3)
   AND job_id = $2 AND raw_size_bytes = $3 AND size_bytes < raw_size_bytes`, job.RepoID, job.ID, len(files[2]))
	if all := e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1`, job.RepoID); gens != 2 || all != 2 {
		t.Errorf("generations %d of %d", gens, all)
	}
	expect(t, e.put(PathRepoCache, job.Token, files[2], nil), 204, "")
	if n := e.Int(t, `SELECT max(generation) FROM plumbline.repo_cache WHERE repo_id = $1`, job.RepoID); n != 3 {
		t.Errorf("an equal upload made generation %d", n)
	}
	if got := value(e.m.Ingest.WithLabelValues(KindRepoCache, "kept-old")); got != 1 {
		t.Errorf("kept-old %v", got)
	}
	if hit, miss := value(e.m.RepoCacheRequests.WithLabelValues("hit")),
		value(e.m.RepoCacheRequests.WithLabelValues("miss")); hit != 3 || miss != 1 {
		t.Errorf("hit %v miss %v", hit, miss)
	}
	// A damaged stored copy is never served (internal error, no body text).
	e.Exec(t, `UPDATE plumbline.repo_cache SET sha256 = $2 WHERE repo_id = $1`, job.RepoID, bytes.Repeat([]byte{1}, 32))
	w := get(false)
	expect(t, w, 500, apierr.CodeInternal)
	if strings.Contains(w.Body.String(), "SHA") {
		t.Error("internal text in the response")
	}
}

// TestCancelDuringUpload checks Spec 7.5 "Cancel and the job API": a cancel
// that commits while the body of a repository cache upload is read refuses
// the upload with 409 job-cancelled; the stored copy stays.
func TestCancelDuringUpload(t *testing.T) {
	e := newEnv(t, Limits{})
	job := e.ActiveJob(t, "coderpunch/cancelrace")
	body := cacheFile(job.FullName, 1, "p")
	pr, pw := io.Pipe()
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		hr := httptest.NewRequest(http.MethodPut, PathRepoCache, pr)
		hr.Header.Set("Authorization", "Bearer "+job.Token)
		hr.Header.Set(HeaderContentSHA256, sha(body))
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, hr)
		done <- w
	}()
	// The pipe write returns when the handler reads the body: the upload passed
	// checks 1 to 3. Now the cancel commits.
	_, _ = pw.Write(body[:5])
	e.Exec(t, `INSERT INTO plumbline.job_cancel (job_id, requested_by) VALUES ($1, 'tester')`, job.ID)
	_, _ = pw.Write(body[5:])
	_ = pw.Close()
	expect(t, <-done, 409, apierr.CodeJobCancelled)
	if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1`, job.RepoID); n != 0 {
		t.Error("a cancelled upload stored a cache")
	}
}

// TestCancelDuringCacheWrite checks Spec 7.5 "Cancel and the job API"
// step 2 ("From that commit, PUT /job/v1/repo-cache of the job gets 409
// job-cancelled. A cancelled run must not replace the stored copy.") for a
// cancel that commits while the upload is in its write transaction, after
// the second check of checks 1 and 2: the user cancel (Spec 5.10.1) and
// the system cancel of App Sync (Spec 3.3.9). The cancel waits until the
// upload commits, so no upload passes its check before a cancel commit and
// commits after it.
func TestCancelDuringCacheWrite(t *testing.T) {
	cases := []struct {
		name   string
		cancel func(e *tenv, job logstoretest.Job) error
	}{
		{"user", func(e *tenv, job logstoretest.Job) error {
			return queue.New(e.API, nil).RequestCancel(context.Background(), job.ID, "user:tester")
		}},
		{"system", func(e *tenv, job logstoretest.Job) error {
			h, err := leader.NewHolder("test-pod")
			if err != nil {
				return err
			}
			tk, err := leader.NewStore(e.Controller).Take(context.Background(), leader.LeaseController, h, time.Minute)
			if err != nil || tk == nil {
				return fmt.Errorf("lease take: %v %v", tk, err)
			}
			q := queue.New(e.Controller, leader.PoolFencer{Pool: e.Controller})
			n, err := q.RequestSystemCancel(context.Background(), tk.Fence, queue.SystemCancelRepo, job.RepoID,
				string(model.CancelRequestRemoved))
			if err == nil && n != 1 {
				err = fmt.Errorf("system cancel inserted %d requests, want 1", n)
			}
			return err
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, Limits{})
			ctx := context.Background()
			job := e.ActiveJob(t, "coderpunch/cancelwrite")

			// The lock of repo_cache holds the upload at its insert, after its checks.
			hold, err := dbtest.Conn(t, e.URL).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hold.Rollback(ctx) }()
			if _, err := hold.Exec(ctx, `LOCK TABLE plumbline.repo_cache IN EXCLUSIVE MODE`); err != nil {
				t.Fatal(err)
			}
			body := cacheFile(job.FullName, 1, "p")
			uploaded := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				hr := httptest.NewRequest(http.MethodPut, PathRepoCache, bytes.NewReader(body))
				hr.Header.Set("Authorization", "Bearer "+job.Token)
				hr.Header.Set(HeaderContentSHA256, sha(body))
				w := httptest.NewRecorder()
				e.h.ServeHTTP(w, hr)
				uploaded <- w
			}()
			for deadline := time.Now().Add(10 * time.Second); e.Int(t, `SELECT count(*) FROM pg_stat_activity
 WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event = 'relation' AND query LIKE '%INSERT INTO plumbline.repo_cache%'`) == 0; {
				if time.Now().After(deadline) {
					t.Fatal("timeout: the upload does not wait at its insert")
				}
				time.Sleep(10 * time.Millisecond)
			}

			cancelled := make(chan error, 1)
			go func() { cancelled <- c.cancel(e, job) }()
			select {
			case err := <-cancelled:
				t.Fatalf("the cancel committed while the upload was in its write transaction (err %v)", err)
			case <-time.After(300 * time.Millisecond):
			}
			if n := e.Int(t, `SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, job.ID); n != 0 {
				t.Fatal("the cancel row is visible before the upload commits")
			}

			if err := hold.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			w := <-uploaded
			if err := <-cancelled; err != nil {
				t.Fatal(err)
			}
			// The upload committed before the cancel: its copy is the newest one.
			if w.Code != http.StatusNoContent {
				t.Fatalf("upload status %d: %s", w.Code, w.Body.String())
			}
			if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1`, job.RepoID); n != 1 {
				t.Errorf("repo_cache rows %d, want 1", n)
			}
			// From the cancel commit, the upload gets 409 job-cancelled.
			body2 := cacheFile(job.FullName, 2, "q")
			expect(t, e.do(req{method: http.MethodPut, path: PathRepoCache, token: job.Token, body: body2,
				hdr: map[string]string{HeaderContentSHA256: sha(body2)}}), 409, apierr.CodeJobCancelled)
			if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1`, job.RepoID); n != 1 {
				t.Errorf("a cancelled run replaced the stored copy: %d rows", n)
			}
		})
	}
}

// TestUploadReadDeadline checks the read deadline of the upload routes
// (Spec 7.1): the PUT handler moves the read deadline of the connection
// past the ReadTimeout of the server, and a body that takes longer than the
// handler's deadline fails.
func TestUploadReadDeadline(t *testing.T) {
	e := newEnv(t, Limits{})
	job := e.ActiveJob(t, "coderpunch/deadline")
	send := func(deadline, pause time.Duration) (int, error) {
		h := *e.h
		h.readDeadline = deadline
		srv := httptest.NewUnstartedServer(&h)
		srv.Config.ReadTimeout = 300 * time.Millisecond // stands for the 60 s of the role
		srv.Start()
		defer srv.Close()
		body := []byte(`{"exitCode":0,"sigterm":false,"disks":[]}`)
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write(body[:10])
			time.Sleep(pause)
			_, _ = pw.Write(body[10:])
			_ = pw.Close()
		}()
		r, _ := http.NewRequest(http.MethodPut, srv.URL+PathStats, pr)
		r.Header.Set("Authorization", "Bearer "+job.Token)
		r.Header.Set(HeaderContentSHA256, sha(body))
		resp, err := srv.Client().Do(r)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, nil
	}
	// A pause longer than ReadTimeout succeeds: the handler deadline applies.
	if status, err := send(5*time.Second, 800*time.Millisecond); err != nil || status != 204 {
		t.Errorf("slow upload within the handler deadline: %d %v", status, err)
	}
	// A pause longer than the handler deadline fails.
	if status, err := send(300*time.Millisecond, 1200*time.Millisecond); err == nil && status == 204 {
		t.Errorf("upload past the read deadline succeeded")
	}
}

// TestServerLimits checks the server values of the role plumbline-api
// (Spec 7.1 "HTTP server limits").
func TestServerLimits(t *testing.T) {
	s := NewServer(":8444", http.NotFoundHandler())
	if s.ReadHeaderTimeout != 10*time.Second || s.ReadTimeout != 60*time.Second || s.WriteTimeout != 0 ||
		s.IdleTimeout != 90*time.Second || TokenReadDeadline != 10*time.Second || UploadReadDeadline != 300*time.Second ||
		ResponseWriteDeadline != 30*time.Second {
		t.Errorf("%+v", s)
	}
}

// TestAPIRoleGrants checks that the service runs as plumbline_api and that
// the controller role cannot read the uploaded caches and logs (Spec
// 3.2.12, ADR-013).
func TestAPIRoleGrants(t *testing.T) {
	e := newEnv(t, Limits{})
	ctx := context.Background()
	var user string
	if err := e.API.QueryRow(ctx, `SELECT current_user`).Scan(&user); err != nil || user != dbtest.RoleAPI {
		t.Fatalf("pool user %q %v", user, err)
	}
	ctrl := dbtest.ConnAs(t, e.URL, dbtest.RoleController)
	for _, q := range []string{
		`SELECT data FROM plumbline.repo_cache`,
		`SELECT data FROM plumbline.job_artifact_part`,
		`SELECT artifact_errors FROM plumbline.job_result`,
	} {
		rows, err := ctrl.Query(ctx, q)
		if err == nil {
			err = func() error { defer rows.Close(); rows.Next(); return rows.Err() }()
		}
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("controller: %s: %v", q, err)
		}
	}
	api := dbtest.ConnAs(t, e.URL, dbtest.RoleAPI)
	if _, err := api.Exec(ctx, `UPDATE plumbline.job_token SET revoked_at = now()`); err == nil ||
		!strings.Contains(err.Error(), "permission denied") {
		t.Errorf("api updates job_token: %v", err)
	}
}

// gatedReader blocks at its first Read until release is closed, as a slow
// client upload does; reading is closed when that Read starts.
type gatedReader struct {
	data             io.Reader
	reading, release chan struct{}
	once             sync.Once
}

func newGatedReader(data []byte) *gatedReader {
	return &gatedReader{data: bytes.NewReader(data), reading: make(chan struct{}), release: make(chan struct{})}
}

func (g *gatedReader) Read(p []byte) (int, error) {
	g.once.Do(func() {
		close(g.reading)
		<-g.release
	})
	return g.data.Read(p)
}

// TestUploadReadHoldsNoConnection checks that the network read of an
// upload body holds no connection of the pool and no transaction (Spec
// 3.1.1 pool size: 16 connections of plumbline-api; Spec 7.5: a body read
// takes up to 300 s), and that a second upload of the same kind and attempt
// during the read still gets upload-in-progress (Spec 7.5 "Upload rules").
func TestUploadReadHoldsNoConnection(t *testing.T) {
	e := newEnv(t, Limits{})
	ctx := context.Background()
	for _, kind := range []string{KindLog, KindReport, KindRepoCache} {
		t.Run(kind, func(t *testing.T) {
			j := e.ActiveJob(t, "coderpunch/slow-"+kind)
			job := JobIdentity{JobID: j.ID.String(), Attempt: j.Attempt, RepoID: j.RepoID, FullName: j.FullName, TenantID: "default"}
			data := []byte(`{"level":30,"msg":"x"}` + "\n")
			if kind == KindReport {
				data = []byte(`{"repositories":{}}`)
			}
			if kind == KindRepoCache {
				data = cacheFile(j.FullName, 1, "p")
			}
			put := func(body io.Reader) error {
				switch kind {
				case KindLog:
					return e.svc.PutLog(ctx, job, body, sha(data), false)
				case KindReport:
					return e.svc.PutReport(ctx, job, body, sha(data))
				default:
					return e.svc.PutRepoCache(ctx, job, body, sha(data))
				}
			}
			g := newGatedReader(data)
			done := make(chan error, 1)
			go func() { done <- put(g) }()
			<-g.reading
			if n := e.API.Stat().AcquiredConns(); n != 0 {
				t.Errorf("%d connections of the pool held during the body read", n)
			}
			var idle int64
			if err := e.Admin.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
 WHERE state LIKE 'idle in transaction%' AND usename = 'plumbline_api' AND datname = current_database()`).Scan(&idle); err != nil {
				t.Fatal(err)
			}
			if idle != 0 {
				t.Errorf("%d sessions idle in transaction during the body read", idle)
			}
			if err := put(bytes.NewReader(data)); !errors.Is(err, ErrUploadInProgress) {
				t.Errorf("second upload during the read: %v, want ErrUploadInProgress", err)
			}
			close(g.release)
			if err := <-done; err != nil {
				t.Fatalf("first upload: %v", err)
			}
			if err := put(bytes.NewReader(data)); err != nil {
				t.Fatalf("upload after the first: %v", err)
			}
		})
	}
}

// TestUploadMemoryBudget checks the bound of the memory of the uploads of
// one process (Spec 7.5 upload limits, the memory limit of plumbline-api in
// the chart): an upload reserves the worst case of its kind before the body
// read (Limits.logMemory, reportMemory and cacheMemory) and waits while the
// budget is used; the reservation ends with the upload.
func TestUploadMemoryBudget(t *testing.T) {
	const max = 1000
	lim := Limits{LogMaxBytes: max, ReportMaxBytes: max, CacheMaxBytes: 2 << 20}
	e := newEnvMemory(t, lim, 2*lim.logMemory())
	ctx := context.Background()
	logData := []byte(`{"level":30,"msg":"x"}` + "\n")
	type upload struct {
		g    *gatedReader
		done chan error
	}
	start := func(kind string, i int) upload {
		j := e.ActiveJob(t, fmt.Sprintf("coderpunch/mem-%s-%d", kind, i))
		job := JobIdentity{JobID: j.ID.String(), Attempt: j.Attempt, RepoID: j.RepoID, FullName: j.FullName, TenantID: "default"}
		u := upload{done: make(chan error, 1)}
		switch kind {
		case KindLog:
			u.g = newGatedReader(logData)
			go func() { u.done <- e.svc.PutLog(ctx, job, u.g, sha(logData), false) }()
		case KindReport:
			data := []byte(`{"repositories":{}}`)
			u.g = newGatedReader(data)
			go func() { u.done <- e.svc.PutReport(ctx, job, u.g, sha(data)) }()
		default:
			data := cacheFile(j.FullName, 1, "p")
			u.g = newGatedReader(data)
			go func() { u.done <- e.svc.PutRepoCache(ctx, job, u.g, sha(data)) }()
		}
		return u
	}
	reading := func(u upload) bool {
		select {
		case <-u.g.reading:
			return true
		case <-time.After(200 * time.Millisecond):
			return false
		}
	}
	finish := func(u upload) {
		t.Helper()
		close(u.g.release)
		if err := <-u.done; err != nil {
			t.Fatalf("upload: %v", err)
		}
	}

	// Two log uploads use the budget: a third upload and a report wait.
	a, b := start(KindLog, 1), start(KindLog, 2)
	if !reading(a) || !reading(b) {
		t.Fatal("the uploads within the budget do not read their bodies")
	}
	c, r := start(KindLog, 3), start(KindReport, 1)
	if reading(c) || reading(r) {
		t.Fatal("an upload above the budget reads its body")
	}
	finish(a)
	// The budget is FIFO: c gets the freed reservation, r still waits.
	if !reading(c) {
		t.Fatal("the waiting upload does not start after a release")
	}
	if reading(r) {
		t.Fatal("the report reads its body above the budget")
	}
	finish(b)
	if !reading(r) {
		t.Fatal("the report does not start after a release")
	}
	finish(c)
	finish(r)

	// A repository cache reserves more than the half of the budget.
	l := start(KindLog, 4)
	if !reading(l) {
		t.Fatal("a log upload does not start with a free budget")
	}
	rc := start(KindRepoCache, 1)
	if reading(rc) {
		t.Fatal("the repository cache reads its body above the budget")
	}
	finish(l)
	if !reading(rc) {
		t.Fatal("the repository cache does not start after a release")
	}

	// A wait ends with the context of the request, and keeps no reservation.
	j := e.ActiveJob(t, "coderpunch/mem-timeout")
	job := JobIdentity{JobID: j.ID.String(), Attempt: j.Attempt, RepoID: j.RepoID, FullName: j.FullName, TenantID: "default"}
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := e.svc.PutLog(short, job, bytes.NewReader(logData), sha(logData), false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PutLog above the budget = %v, want DeadlineExceeded", err)
	}
	finish(rc)
	if err := e.svc.PutLog(ctx, job, bytes.NewReader(logData), sha(logData), false); err != nil {
		t.Fatalf("PutLog after the wait: %v", err)
	}

	// A limit above the budget is clamped to the budget: the upload runs
	// alone and never waits for ever.
	big := newEnvMemory(t, Limits{LogMaxBytes: 4 * max}, max)
	bj := big.ActiveJob(t, "coderpunch/mem-big")
	bjob := JobIdentity{JobID: bj.ID.String(), Attempt: bj.Attempt, RepoID: bj.RepoID, FullName: bj.FullName, TenantID: "default"}
	if err := big.svc.PutLog(ctx, bjob, bytes.NewReader(logData), sha(logData), false); err != nil {
		t.Fatalf("PutLog with a limit above the budget: %v", err)
	}
}

// TestAuthFailureLog checks the runbook of PlumblineJobApiAuthFailures
// (Spec 10.10.14 step 1: "Find the source Pods in the API log (field job_id
// and the client address)"): each refused job API token writes one warn
// line with the result, the client address, the method and the path; a
// denied token (known, expired or revoked) adds job_id and attempt. The line
// never has the token or its hash (Spec 10.6 rule 5). A flood writes at most
// AuthLogMax lines in each AuthLogWindow; the next line gives the count of
// the lines left out.
func TestAuthFailureLog(t *testing.T) {
	e := newEnv(t, Limits{})
	job := e.ActiveJob(t, "coderpunch/authlog")
	revoked, revokedHash := e.AddToken(t, job, time.Hour)
	e.Exec(t, `UPDATE plumbline.job_token SET revoked_at = now() WHERE token_hash = $1`, revokedHash[:])
	unknown, _, _ := NewToken()

	buf := &syncBuf{}
	h := NewHandler(e.svc, "1.2.3", e.m, slog.New(slog.NewJSONHandler(buf, nil)))
	clock := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return clock }
	send := func(method, path, authz, addr string) {
		t.Helper()
		r := httptest.NewRequest(method, "https://plumbline-api.plumbline.svc:8444"+path+"?q=query-value", bytes.NewReader([]byte("{}")))
		r.RemoteAddr = addr
		if authz != "" {
			r.Header.Set("Authorization", authz)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", authz, w.Code)
		}
	}
	lines := func() []map[string]any {
		t.Helper()
		var out []map[string]any
		for l := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
			if l == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
		return out
	}

	send(http.MethodPut, PathLog, "Bearer "+unknown, "10.244.1.7:40100")
	send(http.MethodGet, PathRepoCache, "Bearer "+revoked, "10.244.2.9:40200")
	send(http.MethodPut, PathStats, "", "10.244.3.1:40300")
	got := lines()
	want := []map[string]any{
		{"level": "WARN", "result": "invalid", "client_addr": "10.244.1.7:40100", "method": "PUT", "path": PathLog},
		{"level": "WARN", "result": "denied", "client_addr": "10.244.2.9:40200", "method": "GET", "path": PathRepoCache,
			"job_id": job.ID.String(), "attempt": float64(job.Attempt)},
		{"level": "WARN", "result": "invalid", "client_addr": "10.244.3.1:40300", "method": "PUT", "path": PathStats},
	}
	if len(got) != len(want) {
		t.Fatalf("%d lines, want %d: %s", len(got), len(want), buf.String())
	}
	for i, w := range want {
		for k, v := range w {
			if got[i][k] != v {
				t.Errorf("line %d: %s = %v, want %v", i, k, got[i][k], v)
			}
		}
		if _, ok := got[i]["job_id"]; ok != (w["job_id"] != nil) {
			t.Errorf("line %d: job_id %v", i, got[i]["job_id"])
		}
	}
	hashHex := hex.EncodeToString(revokedHash[:])
	for _, leak := range []string{unknown, revoked, hashHex, "Bearer", "query-value"} {
		if strings.Contains(buf.String(), leak) {
			t.Errorf("the log has %q: %s", leak, buf.String())
		}
	}

	// A flood: at most AuthLogMax lines in the window, then one line with
	// the count of the lines left out.
	clock = clock.Add(AuthLogWindow)
	buf.b.Reset()
	for range AuthLogMax + 50 {
		send(http.MethodPut, PathLog, "Bearer not-a-token", "10.244.1.7:40100")
	}
	if n := len(lines()); n != AuthLogMax {
		t.Fatalf("%d lines in one window, want %d", n, AuthLogMax)
	}
	clock = clock.Add(AuthLogWindow)
	buf.b.Reset()
	send(http.MethodPut, PathLog, "Bearer not-a-token", "10.244.1.7:40100")
	if got := lines(); len(got) != 1 || got[0]["suppressed"] != float64(50) {
		t.Fatalf("after the window: %s", buf.String())
	}
}

// TestRepoCacheRestoreMemoryBudget checks Spec 7.5 (the memory budget of a
// plumbline-api replica) and Spec 11.5.4 TM-20 (size caps on the job API):
// a restore (GET /job/v1/repo-cache) reserves the decoded size of the cache
// and its work memory from the budget before it reads the stored copy, waits
// while the budget is used, and keeps the reservation until the response
// body is closed. Thus parallel restores cannot pass the budget.
func TestRepoCacheRestoreMemoryBudget(t *testing.T) {
	const budget = restoreWorkMemory + 8000
	e := newEnvMemory(t, Limits{LogMaxBytes: 4000, CacheMaxBytes: 6000}, budget)
	ctx := context.Background()
	j := e.ActiveJob(t, "coderpunch/restore-mem")
	job := identity(j)
	free := func() bool { // the full budget is free, and stays free
		if !e.svc.uploadMem.TryAcquire(budget) {
			return false
		}
		e.svc.uploadMem.Release(budget)
		return true
	}

	// A miss reserves nothing.
	if _, err := e.svc.GetRepoCache(ctx, job); !errors.Is(err, ErrNoCache) {
		t.Fatalf("GetRepoCache without a cache = %v", err)
	}
	if !free() {
		t.Fatal("a miss keeps a reservation")
	}
	file := cacheFile(j.FullName, 1, strings.Repeat("a", 5000)) // its restore uses more than the half of the budget
	expect(t, e.put(PathRepoCache, j.Token, file, nil), 204, "")
	j2 := e.ActiveJob(t, "coderpunch/restore-mem2")
	job2 := identity(j2)
	file2 := cacheFile(j2.FullName, 1, strings.Repeat("b", 5000))
	expect(t, e.put(PathRepoCache, j2.Token, file2, nil), 204, "")

	first, err := e.svc.GetRepoCache(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	if free() {
		t.Fatal("an open restore holds no reservation")
	}
	// An upload waits for the open restore: the budget is one for both.
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := e.svc.PutLog(short, job, bytes.NewReader([]byte("{}\n")), sha([]byte("{}\n")), false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PutLog beside an open restore = %v, want DeadlineExceeded", err)
	}
	// The restore of another job waits while the budget is used; the wait
	// ends with the context of the request.
	short2, cancel2 := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel2()
	if _, err := e.svc.GetRepoCache(short2, job2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("GetRepoCache above the budget = %v, want DeadlineExceeded", err)
	}
	type result struct {
		body io.ReadCloser
		err  error
	}
	second := make(chan result, 1)
	go func() { b, err := e.svc.GetRepoCache(ctx, job2); second <- result{b, err} }()
	select {
	case <-second:
		t.Fatal("a parallel restore runs above the budget")
	case <-time.After(200 * time.Millisecond):
	}
	got, err := io.ReadAll(first)
	if err != nil || !bytes.Equal(got, file) {
		t.Fatalf("first restore: %v, %d bytes", err, len(got))
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	_ = first.Close() // a second Close releases nothing more (the semaphore panics)
	var r result
	select {
	case r = <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting restore does not start after the Close")
	}
	if r.err != nil {
		t.Fatal(r.err)
	}
	if got, _ := io.ReadAll(r.body); !bytes.Equal(got, file2) {
		t.Fatal("second restore body")
	}
	_ = r.body.Close()
	if !free() {
		t.Fatal("a closed restore keeps its reservation")
	}

	// The handler closes the body: parallel GETs end with a free budget.
	files := map[string][]byte{j.Token: file, j2.Token: file2}
	for i := range 2 {
		ji := e.ActiveJob(t, fmt.Sprintf("coderpunch/restore-par%d", i))
		files[ji.Token] = cacheFile(ji.FullName, 1, strings.Repeat("c", 5000))
		expect(t, e.put(PathRepoCache, ji.Token, files[ji.Token], nil), 204, "")
	}
	var wg sync.WaitGroup
	for token, file := range files {
		wg.Go(func() {
			w := e.do(req{method: http.MethodGet, path: PathRepoCache, token: token,
				hdr: map[string]string{"Accept-Encoding": "identity"}})
			if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), file) {
				t.Errorf("GET %d, %d bytes", w.Code, w.Body.Len())
			}
		})
	}
	wg.Wait()
	if !free() {
		t.Fatal("the handler keeps a reservation")
	}

	// A damaged stored copy (an error after the reservation) releases it.
	e.Exec(t, `UPDATE plumbline.repo_cache SET sha256 = $2 WHERE repo_id = $1`, j.RepoID, bytes.Repeat([]byte{1}, 32))
	if _, err := e.svc.GetRepoCache(ctx, job); err == nil || errors.Is(err, ErrNoCache) {
		t.Fatalf("GetRepoCache of a damaged copy = %v", err)
	}
	if !free() {
		t.Fatal("a failed restore keeps its reservation")
	}
}

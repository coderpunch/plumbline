//go:build kind

package kind

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/klauspost/compress/zstd"
	corev1 "k8s.io/api/core/v1"
)

// Fixed names of the test cluster (setup.sh, deploy/).
const (
	jobNS        = "plumbline-jobs"
	controllerNS = "plumbline-system"
	apiURL       = "http://127.0.0.1:38080"  // NodePort kt-api-nodeport, port 8080 of plumbline-api
	fakesURL     = "https://localhost:38443" // NodePort kt-fakes-nodeport, the fake GitHub API
	pgAddr       = "localhost:35432"         // NodePort kt-pg-nodeport
	tenantSecret = "kt-tenant-secret-0f3a9c1e77"
)

// kt is the state that TestMain reads once.
var kt struct {
	work      string
	context   string
	jobImage  string
	apiSecret string
	db        *pgxpool.Pool
	https     *http.Client // trusts the test CA
	zdec      *zstd.Decoder
}

func TestMain(m *testing.M) {
	if err := setup(); err != nil {
		fmt.Fprintln(os.Stderr, "kind tests:", err)
		os.Exit(1)
	}
	code := m.Run()
	kt.db.Close()
	os.Exit(code)
}

func setup() error {
	kt.work = os.Getenv("KT_WORK")
	if kt.work == "" {
		return errors.New("KT_WORK is not set; run test/kind/setup.sh first (test/kind/README.md)")
	}
	envFile, err := os.ReadFile(filepath.Join(kt.work, "env"))
	if err != nil {
		return fmt.Errorf("reading the setup output: %w", err)
	}
	for _, l := range strings.Split(string(envFile), "\n") {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "KT_CONTEXT":
			kt.context = v
		case "KT_JOB_IMAGE":
			kt.jobImage = v
		}
	}
	secret, err := os.ReadFile(filepath.Join(kt.work, "pki", "api-server-secret"))
	if err != nil {
		return err
	}
	kt.apiSecret = strings.TrimSpace(string(secret))
	caPEM, err := os.ReadFile(filepath.Join(kt.work, "pki", "ca.crt"))
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	kt.https = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, Proxy: nil}}
	pw, err := os.ReadFile(filepath.Join(kt.work, "pki", "pg-superuser"))
	if err != nil {
		return err
	}
	dsn := fmt.Sprintf("postgres://postgres:%s@%s/plumbline?sslmode=verify-full&sslrootcert=%s&application_name=kind-tests",
		url.QueryEscape(strings.TrimSpace(string(pw))), pgAddr, filepath.Join(kt.work, "pki", "ca.crt"))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if kt.db, err = pgxpool.New(ctx, dsn); err != nil {
		return err
	}
	if kt.zdec, err = zstd.NewReader(nil); err != nil {
		return err
	}
	if err := waitFor(3*time.Minute, func() (bool, error) {
		status, _, err := apiCall(http.MethodGet, "/readyz", nil)
		return err == nil && status == http.StatusOK, nil
	}); err != nil {
		return fmt.Errorf("plumbline-api is not ready: %w", err)
	}
	return drain()
}

// drain cancels each job that a test run before left, and waits until the
// job table is empty, so each test starts from an idle dispatcher.
func drain() error {
	return waitFor(5*time.Minute, func() (bool, error) {
		rows, err := kt.db.Query(context.Background(), `SELECT id::text FROM plumbline.job`)
		if err != nil {
			return false, nil
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return false, nil
		}
		for _, id := range ids {
			_, _, _ = apiCall(http.MethodPost, "/plumbline/v1/jobs/"+id+"/cancel", nil)
		}
		return len(ids) == 0, nil
	})
}

// waitFor polls cond every 200 ms until it is true, it fails, or d passes.
func waitFor(d time.Duration, cond func() (bool, error)) error {
	deadline := time.Now().Add(d)
	for {
		ok, err := cond()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("condition not met within %s", d)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// --- API ---------------------------------------------------------------------

func apiCall(method, path string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, apiURL+path, r)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+kt.apiSecret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: nil}}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

// enqueue adds one api-request job for repo (POST /system/v1/jobs/add,
// Spec 7.3.2) and returns its ID.
func enqueue(t *testing.T, repo string) string {
	t.Helper()
	status, body, err := apiCall(http.MethodPost, "/system/v1/jobs/add", map[string]string{"repository": repo})
	if err != nil || status != http.StatusCreated {
		t.Fatalf("enqueue %s: %d %s %v", repo, status, body, err)
	}
	var res struct {
		JobID string `json:"jobId"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.JobID == "" {
		t.Fatalf("enqueue %s: answer %s", repo, body)
	}
	return res.JobID
}

// cancel is POST /plumbline/v1/jobs/{id}/cancel (Spec 7.4).
func cancel(t *testing.T, jobID string) int {
	t.Helper()
	status, body, err := apiCall(http.MethodPost, "/plumbline/v1/jobs/"+jobID+"/cancel", nil)
	if err != nil || (status != http.StatusOK && status != http.StatusAccepted) {
		t.Fatalf("cancel %s: %d %s %v", jobID, status, body, err)
	}
	return status
}

// jobDetail is the subset of GET /plumbline/v1/jobs/{id} that the tests read.
type jobDetail struct {
	State            string   `json:"state"`
	Status           string   `json:"status"`
	PlumblineOutcome *string  `json:"plumblineOutcome"`
	Flags            []string `json:"flags"`
	Attempts         int      `json:"attempts"`
	PodName          *string  `json:"podName"`
}

func getJob(t *testing.T, jobID string) jobDetail {
	t.Helper()
	status, body, err := apiCall(http.MethodGet, "/plumbline/v1/jobs/"+jobID, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("job detail %s: %d %s %v", jobID, status, body, err)
	}
	var d jobDetail
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatalf("job detail %s: %v", jobID, err)
	}
	return d
}

// fakeGet reads one record view of the fake GitHub API (test/kind/fakes).
func fakeGet(t *testing.T, path string, v any) {
	t.Helper()
	resp, err := kt.https.Get(fakesURL + path)
	if err != nil {
		t.Fatalf("fake GitHub %s: %v", path, err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("fake GitHub %s: %v", path, err)
	}
}

// fakeMint is the part of a recorded mint that the tests read.
type fakeMint struct {
	Repositories []string
	Token        string
}

// mintsFor returns the tokens that the fake minted for one repository name.
func mintsFor(t *testing.T, repoName string) []string {
	t.Helper()
	var mints []fakeMint
	fakeGet(t, "/_fake/mints", &mints)
	var out []string
	for _, m := range mints {
		if len(m.Repositories) == 1 && m.Repositories[0] == repoName {
			out = append(out, m.Token)
		}
	}
	return out
}

// --- Database ----------------------------------------------------------------

type history struct {
	Outcome     string
	Termination string
	Flags       []string
	RepoStatus  *string
	ExitCode    *int
	K8sReason   *string
	Attempts    int
	ErrName     *string
	ErrMessage  *string
	RequestedBy *string
}

// waitHistory waits until the job has its job_history row (the job ended).
func waitHistory(t *testing.T, jobID string, d time.Duration) history {
	t.Helper()
	var h history
	err := waitFor(d, func() (bool, error) {
		err := kt.db.QueryRow(context.Background(), `
SELECT outcome, termination, flags, repo_status_after, exit_code, k8s_reason, attempts, error_name, error_message, requested_by
  FROM plumbline.job_history WHERE id = $1`, jobID).Scan(&h.Outcome, &h.Termination, &h.Flags, &h.RepoStatus,
			&h.ExitCode, &h.K8sReason, &h.Attempts, &h.ErrName, &h.ErrMessage, &h.RequestedBy)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil {
		t.Fatalf("job %s has no history row: %v (state %s)", jobID, err, jobState(jobID))
	}
	return h
}

func jobState(jobID string) string {
	var s string
	if err := kt.db.QueryRow(context.Background(), `SELECT state FROM plumbline.job WHERE id = $1`, jobID).Scan(&s); err != nil {
		return "none: " + err.Error()
	}
	return s
}

type attempt struct {
	Attempt  int
	PodName  *string
	Outcome  *string
	ExitCode *int
}

func attempts(t *testing.T, jobID string) []attempt {
	t.Helper()
	rows, err := kt.db.Query(context.Background(),
		`SELECT attempt, pod_name, outcome, exit_code FROM plumbline.job_attempt WHERE job_id = $1 ORDER BY attempt`, jobID)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (attempt, error) {
		var a attempt
		err := r.Scan(&a.Attempt, &a.PodName, &a.Outcome, &a.ExitCode)
		return a, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func repoStatus(t *testing.T, repo string) string {
	t.Helper()
	var s string
	if err := kt.db.QueryRow(context.Background(), `SELECT status FROM plumbline.repo WHERE full_name = $1`, repo).Scan(&s); err != nil {
		t.Fatalf("repository %s: %v", repo, err)
	}
	return s
}

func repoID(t *testing.T, repo string) int64 {
	t.Helper()
	var id int64
	if err := kt.db.QueryRow(context.Background(), `SELECT id FROM plumbline.repo WHERE full_name = $1`, repo).Scan(&id); err != nil {
		t.Fatalf("repository %s: %v", repo, err)
	}
	return id
}

// stdoutLines returns the stored stdout chunks of the job in order
// (Spec 5.11.1), as lines.
func stdoutLines(t *testing.T, jobID string) []string {
	t.Helper()
	rows, err := kt.db.Query(context.Background(),
		`SELECT data FROM plumbline.job_log_chunk WHERE job_id = $1 ORDER BY attempt, seq`, jobID)
	if err != nil {
		t.Fatal(err)
	}
	frames, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, f := range frames {
		raw, err := kt.zdec.DecodeAll(f, nil)
		if err != nil {
			t.Fatalf("chunk of job %s does not decode: %v", jobID, err)
		}
		for _, l := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
			lines = append(lines, l)
		}
	}
	return lines
}

// artifact returns the stored artifact of the newest attempt (debug-log or
// report), decoded from the zstd stream of the store postgres (Spec 3.5.2).
func artifact(t *testing.T, jobID, kind string) []byte {
	t.Helper()
	rows, err := kt.db.Query(context.Background(), `
SELECT p.data FROM plumbline.job_artifact a JOIN plumbline.job_artifact_part p ON p.artifact_id = a.id
 WHERE a.job_id = $1 AND a.kind = $2 AND a.state = 'stored'
   AND a.attempt = (SELECT max(attempt) FROM plumbline.job_artifact WHERE job_id = $1 AND kind = $2)
 ORDER BY p.part_no`, jobID, kind)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) == 0 {
		t.Fatalf("job %s has no stored %s", jobID, kind)
	}
	r, err := zstd.NewReader(bytes.NewReader(bytes.Join(parts, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("%s of job %s does not decode: %v", kind, jobID, err)
	}
	return b
}

type jobResult struct {
	ExitCodeReported *int
	CLIStatus        *string
	CLIResult        *string
	ReportPresent    bool
	DebugLogPresent  bool
	RepoCacheStored  bool
	DiskUse          []map[string]any
}

// waitJobResult waits for the job_result row of the newest attempt with the
// stats of the wrapper (disk_use set).
func waitJobResult(t *testing.T, jobID string, d time.Duration) jobResult {
	t.Helper()
	var r jobResult
	err := waitFor(d, func() (bool, error) {
		var disk []byte
		err := kt.db.QueryRow(context.Background(), `
SELECT exit_code_reported, cli_status, cli_result, report_present, debug_log_present, repo_cache_stored, disk_use
  FROM plumbline.job_result WHERE job_id = $1 ORDER BY attempt DESC LIMIT 1`, jobID).Scan(
			&r.ExitCodeReported, &r.CLIStatus, &r.CLIResult, &r.ReportPresent, &r.DebugLogPresent, &r.RepoCacheStored, &disk)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && disk == nil) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, json.Unmarshal(disk, &r.DiskUse)
	})
	if err != nil {
		t.Fatalf("job %s has no job_result with stats: %v", jobID, err)
	}
	return r
}

// leader returns the Pod name of the lease holder and the epoch.
func leader(t *testing.T) (string, int64) {
	t.Helper()
	var holder *string
	var epoch int64
	if err := kt.db.QueryRow(context.Background(),
		`SELECT holder, epoch FROM plumbline.leader_lease WHERE name = 'controller' AND expires_at > now()`).Scan(&holder, &epoch); err != nil || holder == nil {
		t.Fatalf("no controller lease holder: %v", err)
	}
	pod, _, _ := strings.Cut(*holder, "/")
	return pod, epoch
}

// --- Kubernetes ----------------------------------------------------------------

func kubectl(t *testing.T, stdin []byte, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("kubectl", append([]string{"--context", kt.context}, args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("kubectl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

func mustKubectl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := kubectl(t, nil, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// getPod returns the Pod, or nil if it does not exist.
func getPod(t *testing.T, name string) *corev1.Pod {
	t.Helper()
	out, err := kubectl(t, nil, "-n", jobNS, "get", "pod", name, "-o", "json", "--ignore-not-found")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) == "" {
		return nil
	}
	var p corev1.Pod
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

func getSecret(t *testing.T, name string) *corev1.Secret {
	t.Helper()
	out, err := kubectl(t, nil, "-n", jobNS, "get", "secret", name, "-o", "json", "--ignore-not-found")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) == "" {
		return nil
	}
	var s corev1.Secret
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

// waitRunning waits until the container renovate of the job Pod runs.
func waitRunning(t *testing.T, jobID string, d time.Duration) *corev1.Pod {
	t.Helper()
	var pod *corev1.Pod
	err := waitFor(d, func() (bool, error) {
		pod = getPod(t, "plumbline-job-"+jobID)
		if pod == nil {
			return false, nil
		}
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.Name == "renovate" && cs.State.Running != nil {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("the Pod of job %s does not run: %v (state %s)", jobID, err, jobState(jobID))
	}
	return pod
}

// waitGone waits until the Pod and the Secret of name do not exist.
func waitGone(t *testing.T, name string, d time.Duration) {
	t.Helper()
	if err := waitFor(d, func() (bool, error) { return getPod(t, name) == nil && getSecret(t, name) == nil, nil }); err != nil {
		t.Errorf("Pod or Secret %s still exists: %v", name, err)
	}
}

func contains(lines []string, s string) bool {
	for _, l := range lines {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

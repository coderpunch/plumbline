//go:build kind

package kind

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
)

// stubInput is the debug line "plumbline-stub input" of the fake CLI
// (images/job-stub/stub.js): the config.json and the allowlisted env that
// the CLI process saw.
type stubInput struct {
	Msg    string            `json:"msg"`
	Env    map[string]string `json:"env"`
	Config map[string]any    `json:"config"`
}

func findStubInput(t *testing.T, log []byte) stubInput {
	t.Helper()
	for _, l := range bytes.Split(log, []byte("\n")) {
		var in stubInput
		if json.Unmarshal(l, &in) == nil && in.Msg == "plumbline-stub input" {
			return in
		}
	}
	t.Fatalf("the debug log has no line plumbline-stub input")
	return stubInput{}
}

// TestKT03Wrapper runs the real wrapper with the fake CLI (KT-03, Spec 5.3.3,
// Spec 5.3.4): the run-time CA, RENOVATE_NODE_OPTIONS, the DAD wait, the disk
// report and the uploads, and the redaction of the uploaded debug log.
func TestKT03Wrapper(t *testing.T) {
	const repo = "kt/inspect"
	id := enqueue(t, repo)
	if h := waitHistory(t, id, 4*time.Minute); h.Outcome != "success" {
		t.Fatalf("outcome %s, want success", h.Outcome)
	}
	res := waitJobResult(t, id, time.Minute)
	stdout := stdoutLines(t, id)

	// Uploads: the stats, the debug log and the report reached the job API
	// over TLS with the internal CA of the job Secret (ADR-027).
	if !res.DebugLogPresent || !res.ReportPresent || num(res.ExitCodeReported) != 0 {
		t.Errorf("job_result: debug log %v, report %v, exit %d", res.DebugLogPresent, res.ReportPresent, num(res.ExitCodeReported))
	}
	for _, l := range stdout {
		if strings.Contains(l, `"name":"plumbline-job"`) && strings.Contains(l, "failed with HTTP") {
			t.Errorf("wrapper upload failure: %s", l)
		}
	}

	// Disk report: two work disks (Spec 5.3.5), and the warning above the
	// threshold of 1 percent with the filter ^.* (deploy/config.yaml.tmpl).
	targets := map[string]float64{}
	for _, d := range res.DiskUse {
		tg, _ := d["target"].(string)
		pct, _ := d["usedPercent"].(float64)
		targets[tg] = pct
	}
	for _, tg := range []string{"/tmp", "/opt/containerbase"} {
		pct, ok := targets[tg]
		if !ok {
			t.Errorf("disk report has no %s: %v", tg, res.DiskUse)
			continue
		}
		if warn := contains(stdout, "disk use of "+tg+" is "); pct > 1 && !warn {
			t.Errorf("disk use of %s is %.0f percent, over 1 percent, and the wrapper did not warn", tg, pct)
		}
	}

	// DAD wait (Spec 5.3.3 step 2): a kind Pod has no tentative address at
	// start, so here the wrapper must not wait or warn, and the CLI ran. The
	// wait until DAD ends and the warning after 10 s are cases of
	// images/job/test/wrapper_test.sh: a job Pod cannot make a tentative
	// address (no NET_ADMIN, Spec 5.2).
	if contains(stdout, "still tentative") {
		t.Errorf("the DAD wait timed out: %v", stdout)
	}

	log := artifact(t, id, "debug-log")
	in := findStubInput(t, log)
	// Spec 5.3.3: RENOVATE_NODE_OPTIONS reaches the CLI as NODE_OPTIONS.
	if in.Env["NODE_OPTIONS"] != "--max-old-space-size=320" {
		t.Errorf("NODE_OPTIONS of the CLI %q, want the pool value of RENOVATE_NODE_OPTIONS", in.Env["NODE_OPTIONS"])
	}
	// The run-time CA (ADR-027): the bundle and the five names.
	for _, n := range []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "REQUESTS_CA_BUNDLE"} {
		if in.Env[n] != "/tmp/plumbline-ca-bundle.crt" {
			t.Errorf("%s = %q, want /tmp/plumbline-ca-bundle.crt", n, in.Env[n])
		}
	}
	if in.Env["NODE_EXTRA_CA_CERTS"] != "/plumbline/job/ca.crt" {
		t.Errorf("NODE_EXTRA_CA_CERTS = %q", in.Env["NODE_EXTRA_CA_CERTS"])
	}
	// Redaction: the debug log holds the config.json with the GitHub token
	// and the tenant secret, and the stub report holds both values
	// (reportSecrets, deploy/config.yaml.tmpl); each line of the key redact
	// is **redacted**.
	tokens := mintsFor(t, "inspect")
	if len(tokens) == 0 {
		t.Fatal("no mint for kt/inspect")
	}
	if !bytes.Contains(log, []byte("**redacted**")) {
		t.Errorf("the debug log has no **redacted**")
	}
	report := artifact(t, id, "report")
	for _, secret := range []string{tokens[len(tokens)-1], tenantSecret} {
		if bytes.Contains(log, []byte(secret)) {
			t.Errorf("the uploaded debug log holds a secret of the key redact")
		}
		if bytes.Contains(report, []byte(secret)) {
			t.Errorf("the uploaded report holds a secret of the key redact")
		}
	}
	// The report had both values before the upload: each is **redacted** now.
	var rep struct {
		PlumblineStub *struct {
			Token   string   `json:"token"`
			Secrets []string `json:"secrets"`
		} `json:"plumblineStub"`
	}
	if err := json.Unmarshal(report, &rep); err != nil || rep.PlumblineStub == nil {
		t.Fatalf("the uploaded report has no member plumblineStub: %v", err)
	}
	if rep.PlumblineStub.Token != "**redacted**" {
		t.Errorf("the token in the uploaded report is not **redacted**")
	}
	if len(rep.PlumblineStub.Secrets) != 1 || rep.PlumblineStub.Secrets[0] != "**redacted**" {
		t.Errorf("the tenant secrets in the uploaded report: %d values, want one **redacted**", len(rep.PlumblineStub.Secrets))
	}
}

// seedCache stores one repository cache generation as the job API stores it
// (zstd data, SHA-256 of the raw JSON; Spec 3.2.10).
func seedCache(t *testing.T, repo string, raw []byte) {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	data := enc.EncodeAll(raw, nil)
	sum := sha256.Sum256(raw)
	if _, err := kt.db.Exec(context.Background(), `
INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
SELECT $1, coalesce(max(generation), 0) + 1, $2, $3, $4, $5, $6 FROM plumbline.repo_cache WHERE repo_id = $1`,
		repoID(t, repo), data, len(raw), len(data), sum[:], uuid.New()); err != nil {
		t.Fatal(err)
	}
}

func cacheRows(t *testing.T, repo, jobID string) (total, byJob int) {
	t.Helper()
	if err := kt.db.QueryRow(context.Background(), `
SELECT count(*), count(*) FILTER (WHERE job_id::text = $2) FROM plumbline.repo_cache WHERE repo_id = $1`,
		repoID(t, repo), jobID).Scan(&total, &byJob); err != nil {
		t.Fatal(err)
	}
	return total, byJob
}

// TestKT03RepoCache checks the cache restore and the upload rule of the
// cache (Spec 5.3.4 steps 4 and 7): a restored cache that the CLI did not
// change is not uploaded again; a changed cache of a finished run is
// uploaded; a run that failed without the line uploads none.
func TestKT03RepoCache(t *testing.T) {
	t.Run("restore-unchanged", func(t *testing.T) {
		const repo = "kt/cache-keep"
		seedCache(t, repo, []byte(fmt.Sprintf(`{"revision":13,"repository":"%s","payload":"seed-%d"}`, repo, time.Now().UnixNano())))
		before, _ := cacheRows(t, repo, "")
		id := enqueue(t, repo)
		if h := waitHistory(t, id, 4*time.Minute); h.Outcome != "success" {
			t.Fatalf("outcome %s", h.Outcome)
		}
		// The file exists only by the restore, and it did not change.
		if !contains(stdoutLines(t, id), "repository cache did not change; no upload") {
			t.Errorf("no line 'repository cache did not change': the restore did not happen")
		}
		if after, mine := cacheRows(t, repo, id); after != before || mine != 0 {
			t.Errorf("cache generations %d -> %d, by this job %d: an unchanged cache was uploaded", before, after, mine)
		}
	})
	t.Run("upload-after-finished-run", func(t *testing.T) {
		const repo = "kt/cache-write"
		id := enqueue(t, repo)
		if h := waitHistory(t, id, 4*time.Minute); h.Outcome != "success" {
			t.Fatalf("outcome %s", h.Outcome)
		}
		if err := waitFor(30*time.Second, func() (bool, error) { _, mine := cacheRows(t, repo, id); return mine == 1, nil }); err != nil {
			t.Errorf("the changed cache of a finished run was not stored: %v", err)
		}
	})
	t.Run("no-upload-after-failed-run", func(t *testing.T) {
		const repo = "kt/cache-fail"
		id := enqueue(t, repo)
		if h := waitHistory(t, id, 4*time.Minute); h.Outcome != "unknown-error" {
			t.Fatalf("outcome %s", h.Outcome)
		}
		if _, mine := cacheRows(t, repo, id); mine != 0 {
			t.Errorf("a run with exit 2 and no line uploaded its cache")
		}
	})
}

// TestKT03Sigterm stops a running job from outside (the cancel deletes the
// Pod, the kubelet sends SIGTERM): the wrapper still uploads the stats with
// the exit code 143 and the partial debug log, and uploads no cache
// (Spec 5.3.4 steps 5 to 8, Spec 5.10.1).
func TestKT03Sigterm(t *testing.T) {
	const repo = "kt/sleep-term"
	id := enqueue(t, repo)
	waitRunning(t, id, 3*time.Minute)
	if err := waitFor(time.Minute, func() (bool, error) {
		return contains(stdoutLines(t, id), "plumbline-stub input names"), nil
	}); err != nil {
		t.Fatalf("the CLI did not start: %v", err)
	}
	cancel(t, id)
	h := waitHistory(t, id, 2*time.Minute)
	if h.Outcome != "cancelled" {
		t.Errorf("outcome %s, want cancelled", h.Outcome)
	}
	res := waitJobResult(t, id, time.Minute)
	if num(res.ExitCodeReported) != 143 || !res.DebugLogPresent {
		t.Errorf("after SIGTERM: exit reported %d (want 143), debug log %v", num(res.ExitCodeReported), res.DebugLogPresent)
	}
	if res.RepoCacheStored {
		t.Errorf("a cache was stored after SIGTERM")
	}
}

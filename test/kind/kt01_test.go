//go:build kind

package kind

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// ptrs reads an optional value for a message.
func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func num(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

// TestKT01ExitCodes runs the stub image with each exit code and log line of
// Spec 5.9.3 and checks the outcome, the repository status, the flags, the
// retry and that the Pod and the Secret are deleted (KT-01, Spec 5.9.2,
// Spec 5.9.3, Spec 5.10.2).
func TestKT01ExitCodes(t *testing.T) {
	const unchanged = "" // the repository status before the job
	cases := []struct {
		repo     string
		rule     string
		outcome  string
		status   string // after the job; unchanged keeps the status before
		flags    []string
		exit     int
		attempts int
	}{
		{"kt/exit-0", "13", "success", "activated", nil, 0, 1},
		{"kt/exit-0-onboarding", "13 (cli_status)", "success", "onboarding", nil, 0, 1},
		{"kt/exit-0-noline", "16 (0 without the line)", "unknown-error", "unknown", nil, 0, 1},
		{"kt/exit-1", "14", "success", "activated", []string{"logged-errors"}, 1, 1},
		{"kt/exit-1-noline", "16 (1 without the line)", "unknown-error", "unknown", nil, 1, 1},
		{"kt/exit-2", "16 (2)", "unknown-error", "unknown", nil, 2, 1},
		{"kt/exit-3-oom", "11", "kernel-out-of-memory", "kernel-out-of-memory", nil, 3, 1},
		{"kt/exit-3-disk", "12", "resource-limit", "resource-limit", nil, 3, 1},
		{"kt/exit-4", "15", "cli-error", "failed", nil, 4, 1},
		{"kt/exit-5", "15", "cli-error", "failed", nil, 5, 1},
		{"kt/exit-6", "15", "cli-error", "failed", nil, 6, 1},
		{"kt/exit-7", "15", "cli-error", "failed", nil, 7, 1},
		{"kt/exit-8", "16 (8)", "unknown-error", "unknown", nil, 8, 1},
		{"kt/exit-9", "16 (other code)", "unknown-error", "unknown", nil, 9, 1},
		// Rules 9 and 10 give infra-failure with one retry (Spec 5.10.2); the
		// second infra-failure in a row sets the status unknown (Spec 5.9.3).
		{"kt/exit-80", "10", "infra-failure", "unknown", nil, 80, 2},
		{"kt/exit-137", "9 (137 without OOMKilled)", "infra-failure", "unknown", nil, 137, 2},
		{"kt/exit-143", "9 (143)", "infra-failure", "unknown", nil, 143, 2},
		// Kubernetes stops the Pod: the wrapper uploads no report.
		{"kt/timeout", "6 (DeadlineExceeded)", "timeout", "timeout", []string{"no-report"}, -1, 1},
	}
	for _, c := range cases {
		t.Run(strings.TrimPrefix(c.repo, "kt/"), func(t *testing.T) {
			t.Parallel()
			before := repoStatus(t, c.repo)
			id := enqueue(t, c.repo)
			h := waitHistory(t, id, 8*time.Minute)
			want := c.status
			if want == unchanged {
				want = before
			}
			if h.Outcome != c.outcome {
				t.Errorf("rule %s: outcome %s, want %s (exit %d, k8s %s)", c.rule, h.Outcome, c.outcome, num(h.ExitCode), str(h.K8sReason))
			}
			if str(h.RepoStatus) != want || repoStatus(t, c.repo) != want {
				t.Errorf("rule %s: repository status after %s (repo row %s), want %s", c.rule, str(h.RepoStatus), repoStatus(t, c.repo), want)
			}
			if !slices.Equal(h.Flags, c.flags) && !(len(h.Flags) == 0 && len(c.flags) == 0) {
				t.Errorf("rule %s: flags %v, want %v", c.rule, h.Flags, c.flags)
			}
			if c.exit >= 0 && num(h.ExitCode) != c.exit {
				t.Errorf("rule %s: exit code %d, want %d", c.rule, num(h.ExitCode), c.exit)
			}
			if c.outcome == "timeout" && str(h.K8sReason) != "DeadlineExceeded" {
				t.Errorf("rule 6: k8s reason %s, want DeadlineExceeded", str(h.K8sReason))
			}
			if h.Attempts != c.attempts || len(attempts(t, id)) != c.attempts {
				t.Errorf("rule %s: attempts %d (rows %d), want %d", c.rule, h.Attempts, len(attempts(t, id)), c.attempts)
			}
			// Spec 3.3.6 "Container started": each attempt whose container
			// ran has started_at, also when the container ended before the
			// controller saw it running.
			var noStart int
			if err := kt.db.QueryRow(context.Background(),
				`SELECT count(*) FROM plumbline.job_attempt WHERE job_id = $1 AND started_at IS NULL`, id).Scan(&noStart); err != nil || noStart != 0 {
				t.Errorf("rule %s: %d attempts without started_at (%v)", c.rule, noStart, err)
			}
			// The API shows the same outcome (Spec 7.4).
			if d := getJob(t, id); str(d.PlumblineOutcome) != c.outcome {
				t.Errorf("job detail outcome %s, want %s", str(d.PlumblineOutcome), c.outcome)
			}
			// Spec 5.10.2: the controller deletes the Pod and the Secret of
			// each attempt.
			waitGone(t, "plumbline-job-"+id, 90*time.Second)
		})
	}
}

// TestKT01PodSecretCancel checks the Pod and the Secret of a running job
// (Spec 5.2.1, Spec 5.2.4, Spec 5.2.5, Spec 5.2.6), the mint (Spec 5.5.2),
// then the cancel of the active job (Spec 5.10.1): outcome cancelled, the
// objects deleted and the tokens revoked (Spec 5.5.3).
func TestKT01PodSecretCancel(t *testing.T) {
	const repo = "kt/sleep-1"
	id := enqueue(t, repo)
	pod := waitRunning(t, id, 3*time.Minute)
	name := "plumbline-job-" + id
	_, epoch := leader(t)

	wantLabels := map[string]string{
		"app.kubernetes.io/name": "plumbline-job", "plumbline.h3x.cat/kind": "job", "plumbline.h3x.cat/job": id,
		"plumbline.h3x.cat/tenant": "kt", "plumbline.h3x.cat/pool": "default", "plumbline.h3x.cat/class": "s",
		"plumbline.h3x.cat/egress": "public443",
	}
	for k, v := range wantLabels {
		if pod.Labels[k] != v {
			t.Errorf("Pod label %s = %q, want %q", k, pod.Labels[k], v)
		}
	}
	if len(pod.Labels) != len(wantLabels) {
		t.Errorf("Pod labels %v, want exactly %v", pod.Labels, wantLabels)
	}
	if pod.Annotations["plumbline.h3x.cat/repository"] != repo || pod.Annotations["plumbline.h3x.cat/attempt"] != "1" ||
		pod.Annotations["plumbline.h3x.cat/epoch"] == "" {
		t.Errorf("Pod annotations %v", pod.Annotations)
	}
	if pod.Annotations["plumbline.h3x.cat/epoch"] != itoa(epoch) {
		t.Logf("Pod epoch %s, lease epoch now %d", pod.Annotations["plumbline.h3x.cat/epoch"], epoch)
	}
	if pod.Spec.RuntimeClassName == nil || *pod.Spec.RuntimeClassName != "kata-ci" || pod.Spec.NodeSelector["h3xinfra.io/kata-ci"] != "true" {
		t.Errorf("Pod runtime class %v, node selector %v", pod.Spec.RuntimeClassName, pod.Spec.NodeSelector)
	}
	env := pod.Spec.Containers[0].Env
	if len(env) != 1 || env[0].Name != "PLUMBLINE_JOB_DIR" || env[0].Value != "/plumbline/job" {
		t.Errorf("container env %v, want only PLUMBLINE_JOB_DIR", env)
	}

	// The mint for exactly this repository (Spec 5.5.2) and no token in the Pod.
	tokens := mintsFor(t, strings.TrimPrefix(repo, "kt/"))
	if len(tokens) == 0 {
		t.Fatalf("no mint for %s", repo)
	}
	tok := tokens[len(tokens)-1]
	podJSON, _ := json.Marshal(pod)
	if strings.Contains(string(podJSON), tok) {
		t.Errorf("the Pod object holds the job token")
	}

	// The Secret: same name, the six keys, the owner reference of the Pod.
	sec := getSecret(t, name)
	if sec == nil {
		t.Fatalf("no Secret %s", name)
	}
	var keys []string
	for k := range sec.Data {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"ca.crt", "config.json", "env", "job-api", "job-token", "redact"}; !slices.Equal(keys, want) {
		t.Errorf("Secret keys %v, want %v", keys, want)
	}
	if len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].Kind != "Pod" || sec.OwnerReferences[0].UID != pod.UID {
		t.Errorf("Secret owner references %v, want the Pod %s", sec.OwnerReferences, pod.UID)
	}
	if sec.Immutable == nil || !*sec.Immutable {
		t.Errorf("the job Secret is not immutable")
	}
	if !strings.Contains(string(sec.Data["config.json"]), tok) {
		t.Errorf("config.json does not hold the minted token")
	}
	if !strings.Contains(string(sec.Data["redact"]), tok) || !strings.Contains(string(sec.Data["redact"]), tenantSecret) {
		t.Errorf("the key redact misses the job token or the tenant secret")
	}
	// The job API token: the SHA-256 of the 256 bits that its base64url
	// text encodes is the job_token row (Spec 3.2.6, Spec 7.5).
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(string(sec.Data["job-token"])))
	if err != nil || len(raw) != 32 {
		t.Errorf("job-token is not 256 bits in base64url: %v", err)
	}
	sum := sha256.Sum256(raw)
	var n int
	if err := kt.db.QueryRow(context.Background(),
		`SELECT count(*) FROM plumbline.job_token WHERE job_id = $1 AND token_hash = $2 AND revoked_at IS NULL`, id, sum[:]).Scan(&n); err != nil || n != 1 {
		t.Errorf("job_token rows for the Secret token: %d %v", n, err)
	}

	// Cancel the active job (202), then the end.
	if status := cancel(t, id); status != http.StatusAccepted {
		t.Errorf("cancel of an active job: %d, want 202", status)
	}
	h := waitHistory(t, id, 2*time.Minute)
	if h.Outcome != "cancelled" || h.Attempts != 1 || h.RequestedBy == nil {
		t.Errorf("after cancel: outcome %s attempts %d requested_by %s", h.Outcome, h.Attempts, str(h.RequestedBy))
	}
	waitGone(t, name, 90*time.Second)
	if err := waitFor(90*time.Second, func() (bool, error) {
		var open int
		err := kt.db.QueryRow(context.Background(),
			`SELECT count(*) FROM plumbline.job_token WHERE job_id = $1 AND revoked_at IS NULL`, id).Scan(&open)
		return open == 0, err
	}); err != nil {
		t.Errorf("job API token not revoked: %v", err)
	}
	if err := waitFor(2*time.Minute, func() (bool, error) {
		var v struct{ Valid bool }
		fakeGet(t, "/_fake/token?value="+tok, &v)
		return !v.Valid, nil
	}); err != nil {
		t.Errorf("the GitHub job token is not revoked at the fake (Spec 5.5.3): %v", err)
	}
}

// TestKT01PendingCancelAndGate checks the gate config-check (Spec 4.9,
// Spec 5.16.7): a job of a pool whose check failed stays pending; the cancel
// of a pending entry ends it at once (Spec 7.4).
func TestKT01PendingCancelAndGate(t *testing.T) {
	id := enqueue(t, "kt/check-failed")
	time.Sleep(20 * time.Second)
	if s := jobState(id); s != "pending" {
		t.Errorf("job of the pool with a failed check: state %s, want pending", s)
	}
	if status := cancel(t, id); status != http.StatusOK {
		t.Errorf("cancel of a pending job: %d, want 200", status)
	}
	if h := waitHistory(t, id, 30*time.Second); h.Outcome != "cancelled" || h.Attempts != 0 {
		t.Errorf("pending cancel: outcome %s attempts %d", h.Outcome, h.Attempts)
	}
}

// TestKT01QuotaHold fills the ResourceQuota plumbline-jobs (pods 0): the
// row must stay pending with attempts 0, and the job must start when the
// quota has room again (Spec 4.9.2 gate quota, Spec 5.1.5).
func TestKT01QuotaHold(t *testing.T) {
	patch := func(pods string) {
		mustKubectl(t, "-n", jobNS, "patch", "resourcequota", "plumbline-jobs", "--type", "merge",
			"-p", `{"spec":{"hard":{"pods":"`+pods+`"}}}`)
	}
	patch("0")
	restored := false
	defer func() {
		if !restored {
			patch("8")
		}
	}()
	// The quota controller writes the new hard value into the status.
	if err := waitFor(30*time.Second, func() (bool, error) {
		out := mustKubectl(t, "-n", jobNS, "get", "resourcequota", "plumbline-jobs", "-o", "jsonpath={.status.hard.pods}")
		return out == "0", nil
	}); err != nil {
		t.Fatal(err)
	}
	id := enqueue(t, "kt/quota")
	time.Sleep(20 * time.Second)
	var state string
	var n int
	if err := kt.db.QueryRow(context.Background(), `SELECT state, attempts FROM plumbline.job WHERE id = $1`, id).Scan(&state, &n); err != nil {
		t.Fatal(err)
	}
	if state != "pending" || n != 0 {
		t.Errorf("with a full quota: state %s attempts %d, want pending 0", state, n)
	}
	patch("8")
	restored = true
	if h := waitHistory(t, id, 3*time.Minute); h.Outcome != "success" || h.Attempts != 1 {
		t.Errorf("after the quota has room: outcome %s attempts %d", h.Outcome, h.Attempts)
	}
}

// TestKT01ConfigCheck checks the rows of the configuration check job of
// Spec 5.16 with the stub in the mode validate: exit 0 gives passed, exit 1
// failed with the message, another code error with its retries (Spec
// 5.16.5, Spec 5.16.6).
func TestKT01ConfigCheck(t *testing.T) {
	type row struct {
		State    string
		Attempts int
		Exit     *int
		Message  *string
	}
	get := func(pool string) row {
		var r row
		if err := kt.db.QueryRow(context.Background(), `
SELECT state, attempts, exit_code, message FROM plumbline.pool_check WHERE pool = $1
 ORDER BY created_at DESC LIMIT 1`, pool).Scan(&r.State, &r.Attempts, &r.Exit, &r.Message); err != nil {
			t.Fatalf("pool_check %s: %v", pool, err)
		}
		return r
	}
	if r := get("default"); r.State != "passed" || num(r.Exit) != 0 {
		t.Errorf("default: %s exit %d, want passed 0", r.State, num(r.Exit))
	}
	if r := get("badcheck"); r.State != "failed" || num(r.Exit) != 1 || !strings.Contains(str(r.Message), "kt: the configuration is not valid") {
		t.Errorf("badcheck: %s exit %d message %q, want failed 1 with the message", r.State, num(r.Exit), str(r.Message))
	}
	// The first retry of an error comes after 1 minute.
	if err := waitFor(3*time.Minute, func() (bool, error) { r := get("errcheck"); return r.Attempts >= 2, nil }); err != nil {
		t.Errorf("errcheck: no retry after an error: %v", err)
	}
	if r := get("errcheck"); r.State != "error" || num(r.Exit) != 2 || !strings.Contains(str(r.Message), "kt: the validator crashed") {
		t.Errorf("errcheck: %s exit %d message %q, want error 2 with the message", r.State, num(r.Exit), str(r.Message))
	}
}

func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

//go:build kind

package kind

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/jobpod"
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

	// M2 (FR-OPS-012): the job series join the kubelet series of the Pod.
	checkJobInfoJoin(t, pod, id, "s")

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
	// The first retry of an error comes after 1 minute. The row is running
	// while the Pod of a retry runs; wait for the end of the retry.
	if err := waitFor(3*time.Minute, func() (bool, error) {
		r := get("errcheck")
		return r.Attempts >= 2 && r.State == "error", nil
	}); err != nil {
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

// checkRow is the pool_check row of the current checksum of one pool.
type checkRow struct {
	Sum      string
	State    string
	Attempts int
	Exit     *int
	Started  *time.Time
}

// poolCheckRow returns the newest pool_check row of the pool; ok is false
// when the pool has no row.
func poolCheckRow(t *testing.T, pool string) (checkRow, bool) {
	t.Helper()
	var r checkRow
	err := kt.db.QueryRow(context.Background(), `
SELECT config_checksum, state, attempts, exit_code, started_at FROM plumbline.pool_check WHERE pool = $1
 ORDER BY created_at DESC LIMIT 1`, pool).Scan(&r.Sum, &r.State, &r.Attempts, &r.Exit, &r.Started)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false
	}
	if err != nil {
		t.Fatalf("pool_check %s: %v", pool, err)
	}
	return r, true
}

// waitCheckState waits until the newest pool_check row of the pool has the
// state.
func waitCheckState(t *testing.T, pool, state string, d time.Duration) checkRow {
	t.Helper()
	var r checkRow
	if err := waitFor(d, func() (bool, error) {
		var ok bool
		r, ok = poolCheckRow(t, pool)
		return ok && r.State == state, nil
	}); err != nil {
		t.Fatalf("pool %s: the check row is not %s (row %+v): %v", pool, state, r, err)
	}
	return r
}

// waitNewLeader waits for a lease take with an epoch above epoch by a
// controller Pod that is not being deleted and is Ready, and returns its Pod
// and epoch. The replacement Pod of a deleted leader can take the lease
// before the kubelet reports it Running; its log and its metrics are then not
// readable yet.
func waitNewLeader(t *testing.T, epoch int64, d time.Duration) (string, int64) {
	t.Helper()
	var pod string
	var e int64
	if err := waitFor(d, func() (bool, error) {
		var h *string
		err := kt.db.QueryRow(context.Background(),
			`SELECT holder, epoch FROM plumbline.leader_lease WHERE name = 'controller' AND expires_at > now()`).Scan(&h, &e)
		if err != nil || h == nil || e <= epoch {
			return false, nil
		}
		pod, _, _ = strings.Cut(*h, "/")
		out, err := kubectl(t, nil, "-n", controllerNS, "get", "pod", pod, "--ignore-not-found",
			"-o", `jsonpath={.metadata.name}|{.metadata.deletionTimestamp}|{.status.conditions[?(@.type=="Ready")].status}`)
		return err == nil && strings.TrimSpace(out) == pod+"||True", nil
	}); err != nil {
		t.Fatalf("no new controller leader after epoch %d: %v", epoch, err)
	}
	return pod, e
}

// controllerLogLines returns the lines of the log of a controller Pod that
// contain each of the texts. A log that cannot be read gives no line.
func controllerLogLines(t *testing.T, pod string, texts ...string) []string {
	t.Helper()
	out, err := kubectl(t, nil, "-n", controllerNS, "logs", pod)
	if err != nil {
		t.Logf("log of %s: %v", pod, err)
		return nil
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		all := true
		for _, s := range texts {
			all = all && strings.Contains(l, s)
		}
		if all {
			lines = append(lines, l)
		}
	}
	return lines
}

// setJobQuotaPods sets hard pods of the ResourceQuota plumbline-jobs and
// waits until the quota controller shows it in the status.
func setJobQuotaPods(t *testing.T, pods string) {
	t.Helper()
	mustKubectl(t, "-n", jobNS, "patch", "resourcequota", "plumbline-jobs", "--type", "merge",
		"-p", `{"spec":{"hard":{"pods":"`+pods+`"}}}`)
	if err := waitFor(30*time.Second, func() (bool, error) {
		return mustKubectl(t, "-n", jobNS, "get", "resourcequota", "plumbline-jobs", "-o", "jsonpath={.status.hard.pods}") == pods, nil
	}); err != nil {
		t.Fatalf("quota pods %s: %v", pods, err)
	}
}

// TestKT01ConfigCheckHoldGateAdopt runs one configuration check of the pool
// slowcheck (its check Pod runs 120 s, then exits 0) from its start to
// passed, and checks each step:
//
//   - KT-01, Spec 5.16.5, Spec 5.16.6: a create of the check Pod that the
//     ResourceQuota refuses keeps the row pending with attempts 0 and no
//     Pod, and the controller tries again (each 30 s); with room in the
//     quota the check starts.
//   - KT-01, Spec 5.16.4: the check Pod and its Secret have the shape of
//     Spec 5.16.4 and no token.
//   - KT-02, Spec 4.9.2, Spec 5.16.7: while the row is pending and while it
//     is running, the pool starts no job (gate config-check), and the pool
//     default continues; after passed, the job of the pool starts.
//   - KT-01, Spec 5.16.6: a leader change while the row is running adopts
//     the check Pod: the new leader keeps the same Pod (UID) and writes
//     passed from it, with no new attempt.
//
// The test deletes the rows of the pool and restarts both controllers: the
// start actions of Spec 5.16.3 then insert a new pending row ("None") and
// start the check.
func TestKT01ConfigCheckHoldGateAdopt(t *testing.T) {
	const pool, repo = "slowcheck", "kt/check-slow"
	// The check of the start of the cluster ends with passed (Spec 5.16.5).
	waitCheckState(t, pool, "passed", 4*time.Minute)

	setJobQuotaPods(t, "0")
	restored := false
	t.Cleanup(func() {
		if !restored {
			setJobQuotaPods(t, "8")
		}
	})
	if _, err := kt.db.Exec(context.Background(), `DELETE FROM plumbline.pool_check WHERE pool = $1`, pool); err != nil {
		t.Fatal(err)
	}
	// No row: the gate config-check holds the pool at once (Spec 5.16.7).
	held := enqueue(t, repo)
	t.Cleanup(func() { cancelAll([]string{held}) })

	_, epoch := leader(t)
	mustKubectl(t, "-n", controllerNS, "rollout", "restart", "deployment/plumbline-controller")
	mustKubectl(t, "-n", controllerNS, "rollout", "status", "deployment/plumbline-controller", "--timeout=180s")
	lead, epoch := waitNewLeader(t, epoch, 2*time.Minute)

	// 1. A full quota: the row is pending, attempts 0, no check Pod, for
	// more than one new try of 30 s (Spec 5.16.5).
	r := waitCheckState(t, pool, "pending", 2*time.Minute)
	name, err := jobpod.CheckName(r.Sum)
	if err != nil {
		t.Fatal(err)
	}
	waitMetric(t, `plumbline_config_check_state{pool="slowcheck",state="pending"}`, 1, time.Minute)
	holdUntil := time.Now().Add(45 * time.Second)
	for time.Now().Before(holdUntil) {
		if r, _ := poolCheckRow(t, pool); r.State != "pending" || r.Attempts != 0 {
			t.Fatalf("with a full quota: check row %s attempts %d, want pending 0 (Spec 5.16.5)", r.State, r.Attempts)
		}
		if p := getPod(t, name); p != nil {
			t.Fatalf("with a full quota: the check Pod %s exists", name)
		}
		if s := jobState(held); s != "pending" {
			t.Fatalf("job of the pool %s with a pending check: state %s, want pending (gate config-check)", pool, s)
		}
		time.Sleep(2 * time.Second)
	}
	// The controller tried the create again: one refusal for each try.
	if n := len(controllerLogLines(t, lead, "create refused by the ResourceQuota", pool)); n < 2 {
		t.Errorf("leader %s logged %d refused creates of the check of %s in 45 s, want 2 or more (a new try each 30 s)", lead, n, pool)
	}
	if v, _ := metricValue(controllerMetrics(t), `plumbline_dispatch_held{gate="config-check"}`); v != 1 {
		t.Errorf("plumbline_dispatch_held{gate=\"config-check\"} = %v with a pending check, want 1", v)
	}

	// 2. Room in the quota: the check starts (Spec 5.16.5), one attempt.
	setJobQuotaPods(t, "8")
	restored = true
	r = waitCheckState(t, pool, "running", 2*time.Minute)
	if r.Attempts != 1 || r.Started == nil {
		t.Fatalf("first accepted create: attempts %d started %v, want 1 and a time", r.Attempts, r.Started)
	}
	var pod *corev1.Pod
	if err := waitFor(time.Minute, func() (bool, error) {
		pod = getPod(t, name)
		if pod == nil {
			return false, nil
		}
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.Name == "renovate" && cs.State.Running != nil {
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		t.Fatalf("the check Pod %s does not run: %v", name, err)
	}
	if pod.Labels["plumbline.h3x.cat/pool"] != pool {
		t.Errorf("check Pod %s: pool label %q, want %s", name, pod.Labels["plumbline.h3x.cat/pool"], pool)
	}
	secret := getSecret(t, name)
	if secret == nil {
		t.Fatalf("no check Secret %s while the check Pod runs", name)
	}
	checkValidateShape(t, pod, secret)
	waitMetric(t, `plumbline_config_check_state{pool="slowcheck",state="running"}`, 1, time.Minute)
	if s := jobState(held); s != "pending" {
		t.Errorf("job of the pool %s with a running check: state %s, want pending (gate config-check)", pool, s)
	}

	// 3. A leader change while the row is running (Spec 5.16.6): the new
	// leader adopts the same Pod.
	mustKubectl(t, "-n", controllerNS, "delete", "pod", lead, "--wait=false")
	lead, _ = waitNewLeader(t, epoch, 2*time.Minute)
	if r2, _ := poolCheckRow(t, pool); r2.State != "running" || r2.Attempts != 1 {
		t.Fatalf("after the leader change: check row %s attempts %d, want running 1; the check ended before the adoption (validateSleepSeconds of the pool too short?)", r2.State, r2.Attempts)
	}
	if p := getPod(t, name); p == nil || p.UID != pod.UID {
		t.Fatalf("after the leader change: the check Pod %s is gone or new (Spec 5.16.6: adoption)", name)
	}
	if err := waitFor(time.Minute, func() (bool, error) {
		return len(controllerLogLines(t, lead, "configuration check Pod adopted", name)) > 0, nil
	}); err != nil {
		t.Errorf("the new leader %s did not log the adoption of %s: %v", lead, name, err)
	}

	// 4. The other pools continue while the check runs (KT-02).
	other := enqueue(t, "kt/exit-0")
	if h := waitHistory(t, other, 90*time.Second); h.Outcome != "success" {
		t.Errorf("job of the pool default during the check of %s: outcome %s, want success", pool, h.Outcome)
	}
	if r2, _ := poolCheckRow(t, pool); r2.State != "running" {
		t.Errorf("the check of %s ended (%s) before the job of the pool default; the test did not see the gate hold to the end", pool, r2.State)
	}
	if s := jobState(held); s != "pending" {
		t.Errorf("job of the pool %s with a running check: state %s, want pending (gate config-check)", pool, s)
	}

	// 5. The adopted Pod ends: passed from the same attempt (Spec 5.16.5).
	end := waitCheckState(t, pool, "passed", 4*time.Minute)
	if end.Attempts != 1 || num(end.Exit) != 0 || end.Started == nil || !end.Started.Equal(*r.Started) || end.Sum != r.Sum {
		t.Errorf("after the adoption: attempts %d exit %d started %v (was %v), want 1, 0 and the same start", end.Attempts, num(end.Exit), end.Started, r.Started)
	}
	waitGone(t, name, 90*time.Second)

	// 6. After passed, the pool starts its job (KT-02).
	if h := waitHistory(t, held, 3*time.Minute); h.Outcome != "success" || h.Attempts != 1 {
		t.Errorf("job of the pool %s after passed: outcome %s attempts %d, want success 1", pool, h.Outcome, h.Attempts)
	}
}

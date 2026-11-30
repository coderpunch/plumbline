package e2e

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/coderpunch/plumbline/internal/jobpod"
)

// waitPoolCheck waits until the configuration check of the pool passed, so
// the gate config-check is open (Spec 5.16, Spec 4.9.2).
func (f *fleet) waitPoolCheck() {
	f.t.Helper()
	eventually(f.t, 60*time.Second, "pool check passed", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.pool_check WHERE pool = $1 AND state = 'passed'`, defaultPoolName) > 0
	})
}

// jobOf waits for the job of the repository and returns its ID.
func (f *fleet) jobOf(repo string, limit time.Duration) string {
	f.t.Helper()
	var id string
	eventually(f.t, limit, "a job of "+repo, func() bool {
		err := f.admin.QueryRow(context.Background(), `SELECT j.id::text FROM plumbline.job j JOIN plumbline.repo r ON r.id = j.repo_id
WHERE r.full_name = $1 UNION ALL SELECT h.id::text FROM plumbline.job_history h JOIN plumbline.repo r ON r.id = h.repo_id
WHERE r.full_name = $1 LIMIT 1`, repo).Scan(&id)
		return err == nil
	})
	return id
}

type history struct {
	Outcome, Termination string
	RepoStatus           *string
	Flags                []string
	ExitCode             *int
	ErrName              *string
	Attempts             int
	TriggerRef           *string
	Reason               string
	RetriedInto          *string
}

// historyOf waits for the history row of the job.
func (f *fleet) historyOf(jobID string, limit time.Duration) history {
	f.t.Helper()
	var h history
	eventually(f.t, limit, "the history row of job "+jobID, func() bool {
		err := f.admin.QueryRow(context.Background(), `SELECT outcome, termination, repo_status_after, flags, exit_code,
  error_name, attempts, trigger_ref, reason, retried_into::text FROM plumbline.job_history WHERE id = $1`, jobID).
			Scan(&h.Outcome, &h.Termination, &h.RepoStatus, &h.Flags, &h.ExitCode, &h.ErrName, &h.Attempts, &h.TriggerRef,
				&h.Reason, &h.RetriedInto)
		return err == nil
	})
	return h
}

func deref[T any](p *T) any {
	if p == nil {
		return "<NULL>"
	}
	return *p
}

// TestHappyPath is the M1 run path of Spec 13.4.3 end to end: a signed push
// webhook to the default branch -> webhook_inbox -> the inbox map enqueues
// the job -> the leader dispatches it (mint, job API token, Secret, Pod) ->
// Pending -> Running -> the wrapper uploads stats, log, report and the
// repository cache over TLS with the job API token -> the ingest writes
// job_result -> the container ends with 0 -> finalize: revoke, outcome
// success, the history row, the repository status, and the delete of the
// Pod and the Secret (Spec 5.1.5 steps 8 to 14, Spec 3.3.7).
func TestHappyPath(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{})
	ctrl, _, hook := f.startAll()
	f.waitPoolCheck()

	push := pushBody(t, repoAppID, repoApp, "main", "1111111111111111111111111111111111111111", human, "go.mod")
	if c := f.deliver(hook, "push", "push-1", push); c != http.StatusAccepted {
		t.Fatalf("POST /webhook: %d", c)
	}
	jobID := f.jobOf(repoApp, 30*time.Second)
	run := f.sim.waitRun(jobID, 60*time.Second)
	h := f.historyOf(jobID, 90*time.Second)

	// The inbox row and the job (Spec 4.5.2, Spec 3.3.11).
	if got := f.scalar(`SELECT result FROM plumbline.webhook_inbox WHERE delivery_id = 'push-1'`); got != "mapped" {
		t.Errorf("inbox result %v, want mapped", got)
	}
	if h.Outcome != "success" || h.Termination != "success" || deref(h.RepoStatus) != "activated" || h.Attempts != 1 ||
		deref(h.TriggerRef) != "push-1" || h.Reason != "main-commit" {
		t.Errorf("history %+v (status %v, trigger %v)", h, deref(h.RepoStatus), deref(h.TriggerRef))
	}
	if len(h.Flags) != 0 {
		t.Errorf("flags %v, want none", h.Flags)
	}

	// ADR-027: ca.crt of the job Secret is the internal CA file as it is.
	if !bytes.Equal(run.Secret.CA, f.caPEM) {
		t.Errorf("ca.crt of the job Secret is not the internal CA file")
	}
	// The Pod went through the phases; the wrapper calls got their answers.
	if got := run.Phases(); !slices.Equal(got, []string{"Pending", "Running", "Terminated:0"}) {
		t.Errorf("Pod phases %v", got)
	}
	want := []struct {
		path string
		code int
	}{{"/job/v1/repo-cache", 404}, {"/job/v1/stats", 204}, {"/job/v1/log", 204}, {"/job/v1/report", 204}, {"/job/v1/repo-cache", 204}}
	ups := run.Uploads()
	if len(ups) != len(want) {
		t.Fatalf("uploads %+v", ups)
	}
	for i, w := range want {
		if ups[i].Path != w.path || ups[i].Code != w.code {
			t.Errorf("upload %d: %s %s %d %s, want %s %d", i, ups[i].Method, ups[i].Path, ups[i].Code, ups[i].Body, w.path, w.code)
		}
	}

	// The ingest wrote job_result before the finalize (Spec 7.6, I-08).
	var cliResult, cliStatus *string
	var report, debug, cache bool
	if err := f.admin.QueryRow(context.Background(), `SELECT cli_result, cli_status, report_present, debug_log_present,
  repo_cache_stored FROM plumbline.job_result WHERE job_id = $1`, jobID).Scan(&cliResult, &cliStatus, &report, &debug, &cache); err != nil {
		t.Fatalf("job_result: %v", err)
	}
	if deref(cliResult) != "done" || deref(cliStatus) != "activated" || !report || !debug || !cache {
		t.Errorf("job_result: %v %v report %v log %v cache %v", deref(cliResult), deref(cliStatus), report, debug, cache)
	}

	// The repository row (Spec 3.3.7 Finalize).
	var status string
	var last *string
	if err := f.admin.QueryRow(context.Background(), `SELECT status, last_job_id::text FROM plumbline.repo WHERE full_name = $1`,
		repoApp).Scan(&status, &last); err != nil {
		t.Fatal(err)
	}
	if status != "activated" || deref(last) != jobID {
		t.Errorf("repo status %q last job %v", status, deref(last))
	}
	if n := f.count(`SELECT count(*) FROM plumbline.job WHERE id = $1`, jobID); n != 0 {
		t.Errorf("the active row of the job is still there")
	}

	// The job token is revoked at GitHub (Spec 5.5.3), and the job API
	// token row is revoked or ends with the grace (Spec 3.3.6).
	if run.Secret.GitHubToken == "" || !slices.Contains(f.gh.Revoked(), run.Secret.GitHubToken) || f.gh.TokenValid(run.Secret.GitHubToken) {
		t.Errorf("the job token %q is not revoked (revoked: %v)", run.Secret.GitHubToken, f.gh.Revoked())
	}
	// The job API token ends limits.jobTokenGrace (60 s) after the Pod end
	// (Spec 3.3.6, Spec 7.5, IT-09): the finishing write sets expires_at =
	// now() + grace after the claim and before the finalize, and the revoke
	// of the finalize sets only revoked_at. So expires_at is between the
	// claim + grace and the attempt end + grace, whatever the revoke did.
	if n := f.count(`SELECT count(*) FROM plumbline.job_token t JOIN plumbline.job_attempt a USING (job_id, attempt)
 WHERE t.job_id = $1 AND t.revoked_at IS NOT NULL
   AND t.expires_at BETWEEN a.claimed_at + interval '60 seconds' AND a.ended_at + interval '60 seconds'`, jobID); n != 1 {
		t.Errorf("the job API token of the job does not end limits.jobTokenGrace after the Pod end")
	}
	mints := f.gh.Mints()
	if len(mints) == 0 || mints[len(mints)-1].Token != run.Secret.GitHubToken || !slices.Equal(mints[len(mints)-1].Repositories, []string{"app"}) {
		t.Errorf("mints %+v", mints)
	}

	// Step 14: the Pod and the Secret are gone.
	name := jobpod.JobName(jobID)
	eventually(t, 30*time.Second, "the delete of the Pod and the Secret", func() bool {
		_, perr := f.kube.CoreV1().Pods(jobpod.Namespace).Get(context.Background(), name, metav1.GetOptions{})
		_, serr := f.kube.CoreV1().Secrets(jobpod.Namespace).Get(context.Background(), name, metav1.GetOptions{})
		return perr != nil && serr != nil
	})

	// The job metrics of the leader (Spec 10.4.5).
	m := ctrl.metrics(t)
	for _, w := range []string{`plumbline_jobs_total{outcome="success",pool="default",reason="main-commit"} 1`} {
		if !strings.Contains(m, w) {
			t.Errorf("controller metrics have no %s", w)
		}
	}
}

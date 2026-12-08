package e2e

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// activeJob waits for the active job row of the repository and returns its
// ID (only plumbline.job: the earlier jobs of the repository are history).
func (f *fleet) activeJob(repo string, limit time.Duration) string {
	f.t.Helper()
	var id string
	eventually(f.t, limit, "an active job of "+repo, func() bool {
		err := f.admin.QueryRow(context.Background(), `SELECT j.id::text FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id WHERE r.full_name = $1`, repo).Scan(&id)
		return err == nil
	})
	return id
}

// push sends a push of a human to the default branch.
func (f *fleet) push(hook *running, repoID int64, full, delivery string) {
	f.t.Helper()
	after := fmt.Sprintf("%040x", time.Now().UnixNano())
	if c := f.deliver(hook, "push", delivery, pushBody(f.t, repoID, full, "main", after, human, "go.mod")); c != http.StatusAccepted {
		f.t.Fatalf("push %s: %d", delivery, c)
	}
}

// heldMetric reports whether the controller metrics show the gate as
// holding dispatch (plumbline_dispatch_held, Spec 10.4.5).
func heldMetric(t *testing.T, ctrl *running, gate string) bool {
	t.Helper()
	return strings.Contains(ctrl.metrics(t), fmt.Sprintf(`plumbline_dispatch_held{gate=%q} 1`, gate))
}

// oneAtATime pushes app and lib of the tenant coderpunch while its trust
// domain is cold (Spec 6.7 cold-L1 rule): the dispatcher allows one active
// job; the second job starts only after the first job ended. The first job
// writes debugLog (nil: the default log). running (nil: none) runs while the
// first job runs, before any job of the round ended. It returns the IDs of
// the first and the second job.
func oneAtATime(t *testing.T, d *depotFleet, ctrl, hook *running, round string, debugLog []string,
	running func(first string)) (first, second string) {
	t.Helper()
	h1, h2 := make(chan struct{}), make(chan struct{})
	d.sim.setDefault(script{Hold: h1, DebugLog: debugLog})
	d.push(hook, repoAppID, repoApp, round+"-app")
	d.push(hook, repoLibID, repoLib, round+"-lib")
	app, lib := d.activeJob(repoApp, 30*time.Second), d.activeJob(repoLib, 30*time.Second)
	eventually(t, 60*time.Second, round+": one job runs", func() bool {
		switch {
		case len(d.sim.runsOf(app)) > 0:
			first, second = app, lib
		case len(d.sim.runsOf(lib)) > 0:
			first, second = lib, app
		}
		return first != ""
	})
	d.sim.setScript(second, script{Hold: h2})
	d.waitState(first, "running", 30*time.Second)
	eventually(t, 30*time.Second, round+": the gate depot-kv-cold holds", func() bool { return heldMetric(t, ctrl, "depot-kv-cold") })
	time.Sleep(3 * time.Second) // several dispatch passes
	if n := len(d.sim.runsOf(second)); n != 0 {
		t.Fatalf("%s: the second job of the cold tenant started while the first runs", round)
	}
	if running != nil {
		running(first)
	}
	close(h1)
	d.historyOf(first, 60*time.Second)
	// Spec 6.7 step 4: the end of that first job makes the domain warm.
	d.sim.waitRun(second, 60*time.Second)
	close(h2)
	d.historyOf(second, 60*time.Second)
	return first, second
}

// snapshotSQL reads the GET /rate_limit snapshot row of the organization $1
// (Spec 6.7: table rate_limit_snapshot).
const snapshotSQL = `SELECT count(*) FROM plumbline.rate_limit_snapshot s JOIN plumbline.org o ON o.id = s.org_id
 WHERE o.name = $1`

// TestRateGovernance is the assembly of IT-14 (Spec 6.7, Spec 6.10 step 2;
// FR-GOV-003 to FR-GOV-007): the controller with depot-kv on (the pinned
// Valkey image), the GET /rate_limit answers of the fake GitHub and the
// job lifecycle of the kubelet simulator. It checks:
//   - the stale read: the dispatcher reads GET /rate_limit of the
//     organization without a snapshot (round 1) and of the organization
//     with a stale snapshot (round 2) before the claim (FR-GOV-003). Before
//     the first job end of a round only that read stores a snapshot: the
//     refresh after a job end needs a job end, the hold loop refreshes only
//     held organizations, and the measurement of measurePerJob stores none;
//   - the cold-L1 rule at the term start and after a Valkey restart (new
//     run_id): one active job of the tenant until that first job ends;
//   - measurePerJob: one line "rate-limit delta" for the job with coreUsed;
//   - the content counter: content_created of the job and
//     plumbline_github_content_creations of the organization (FR-GOV-007);
//   - the refresh after a job end and the hold at 10 %: the next job of the
//     organization waits (gate rate-hold) and starts after the reset
//     (FR-GOV-004, FR-GOV-005);
//   - depot-kv down: a job starts without RENOVATE_REDIS_URL (Spec 6.9).
func TestRateGovernance(t *testing.T) {
	t.Parallel()
	d := newDepotFleet(t, depotOptions{fleetOptions: fleetOptions{YAML: "rateLimits:\n  github:\n    measurePerJob: true\n"}})
	reset := time.Now().Add(time.Hour).Unix()
	d.gh.SetRateLimit(instID, ghfake.RateLimitBody(5000, 4000, 5000, reset, reset))
	ctrl, _, hook := d.startDepot()
	d.waitPoolCheck()

	// Round 1: the term start is cold; the stale read before the claim; the
	// content counter and the delta line of the first job.
	content := []string{
		`{"level":30,"msg":"PR created","pr":1}`,
		`{"level":30,"msg":"PR created","pr":2}`,
		`{"level":20,"msg":"HTTP statistics","hosts":{"api.github.com":{"count":3}}}`,
		`{"level":30,"msg":"Repository finished","result":"done","status":"activated","durationMs":1000}`,
	}
	if n := d.count(snapshotSQL, org); n != 0 {
		t.Fatalf("snapshot rows of %s before the first claim: %d, want 0", org, n)
	}
	first, second := oneAtATime(t, d, ctrl, hook, "cold-start", content, func(string) {
		if n := d.count(snapshotSQL, org); n != 1 {
			t.Errorf("snapshot rows of %s while the first job runs: %d, want 1 (the stale read before the claim)", org, n)
		}
	})
	if n := d.count(`SELECT coalesce(max(content_created), -1) FROM plumbline.job_result WHERE job_id = $1`, first); n != 2 {
		t.Errorf("content_created of the first job: %d, want 2", n)
	}
	eventually(t, 30*time.Second, "plumbline_github_content_creations of the organization", func() bool {
		return strings.Contains(ctrl.metrics(t), `plumbline_github_content_creations{org="coderpunch",window="1h"} 2`)
	})
	eventually(t, 30*time.Second, "the line rate-limit delta of the first job", func() bool {
		for _, l := range strings.Split(ctrl.log.String(), "\n") {
			if strings.Contains(l, `"msg":"rate-limit delta"`) && strings.Contains(l, first) && strings.Contains(l, `"coreUsed":`) {
				return true
			}
		}
		return false
	})

	// Round 2: a Valkey restart (new run_id) makes the domains cold again.
	// The snapshot is made older than staleAfter (10m) after the refresh of
	// the last job end of round 1; the read before the claim stores a newer
	// one before any job of the round ends.
	eventually(t, 30*time.Second, "the refresh after the last job end of round 1", func() bool {
		return d.count(snapshotSQL+` AND s.updated_at >= (SELECT completed_at FROM plumbline.job_history WHERE id = $2)`,
			org, second) == 1
	})
	d.kv.Restart(t)
	eventually(t, 30*time.Second, "the restart count", func() bool {
		return strings.Contains(ctrl.metrics(t), "plumbline_depot_kv_restarts_total 1")
	})
	var aged time.Time
	if err := d.admin.QueryRow(context.Background(), `UPDATE plumbline.rate_limit_snapshot s
   SET updated_at = now() - interval '1 hour' FROM plumbline.org o
 WHERE o.id = s.org_id AND o.name = $1 RETURNING now()`, org).Scan(&aged); err != nil {
		t.Fatalf("make the snapshot stale: %v", err)
	}
	_, last := oneAtATime(t, d, ctrl, hook, "restart", nil, func(string) {
		if n := d.count(snapshotSQL+` AND s.updated_at >= $2`, org, aged); n != 1 {
			t.Errorf("the stale snapshot of %s was not read again before the claim", org)
		}
	})
	// The refresh after the last job end of round 2 runs after the job end;
	// it must read the answer of round 2, not the 6 % answer of round 3, or
	// the hold starts (and can end) before the job of round 3.
	eventually(t, 30*time.Second, "the refresh after the last job end of round 2", func() bool {
		return d.count(snapshotSQL+` AND s.updated_at >= (SELECT completed_at FROM plumbline.job_history WHERE id = $2)`,
			org, last) == 1
	})

	// Round 3: the refresh after a job end reads 6 % core: the hold of the
	// organization until the reset; the next job waits and starts after it.
	// GitHub gives the reset in whole seconds.
	holdEnd := time.Unix(time.Now().Add(20*time.Second).Unix(), 0)
	d.gh.SetRateLimit(instID, ghfake.RateLimitBody(5000, 300, 5000, holdEnd.Unix(), reset))
	d.sim.setDefault(script{})
	d.push(hook, repoAppID, repoApp, "hold-app")
	d.historyOf(d.activeJob(repoApp, 30*time.Second), 60*time.Second)
	eventually(t, 30*time.Second, "the hold of the organization", func() bool {
		return strings.Contains(ctrl.metrics(t), `plumbline_rate_hold_active{org="coderpunch"} 1`)
	})
	held := make(chan struct{})
	d.sim.setDefault(script{Hold: held})
	d.push(hook, repoLibID, repoLib, "hold-lib")
	lib := d.activeJob(repoLib, 30*time.Second)
	eventually(t, 30*time.Second, "the gate rate-hold holds", func() bool { return heldMetric(t, ctrl, "rate-hold") })
	if time.Now().Before(holdEnd.Add(-2*time.Second)) && len(d.sim.runsOf(lib)) != 0 {
		t.Error("a job of the held organization started before the reset")
	}
	run := d.sim.waitRun(lib, 60*time.Second)
	if time.Now().Before(holdEnd) {
		t.Errorf("the held job started %v before the reset", time.Until(holdEnd))
	}

	// Depot-kv down: 2 failed INFO reads; the next job gets no Valkey user.
	if !strings.Contains(run.Secret.Env, "RENOVATE_REDIS_URL=") {
		t.Error("a job with depot-kv up has no RENOVATE_REDIS_URL")
	}
	close(held)
	d.historyOf(lib, 60*time.Second)
	d.kv.Stop(t)
	eventually(t, 30*time.Second, "plumbline_depot_kv_up 0", func() bool {
		return strings.Contains(ctrl.metrics(t), "plumbline_depot_kv_up 0")
	})
	d.sim.setDefault(script{})
	d.push(hook, repoAppID, repoApp, "down-app")
	down := d.activeJob(repoApp, 30*time.Second)
	run = d.sim.waitRun(down, 60*time.Second)
	if strings.Contains(run.Secret.Env, "RENOVATE_REDIS_URL") {
		t.Error("a job started while depot-kv is down has RENOVATE_REDIS_URL")
	}
	if h := d.historyOf(down, 60*time.Second); h.Outcome != "success" {
		t.Errorf("the job while depot-kv is down: outcome %s", h.Outcome)
	}
}

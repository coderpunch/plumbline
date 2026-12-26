package scan

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/remediate/osvtest"
)

// The tests of the re-drive (Spec 4.11.3 step 8, ADR-039; review finding
// remediate-reason-merge): the upsert of Spec 3.3.2 keeps the reason of a
// pending entry with a higher priority, so a remediate enqueue that merges
// into a pending pr-update (90), onboarding-update (100),
// dependency-dashboard (110), rebase-request (120), api-request or web-ui
// (130) entry gives a job without the remediate overlay (Spec 5.4.2 layer
// 5), and its ingest keeps vulnerable_at (Spec 7.6).

// entry is the pending job row of a repository.
type entry struct {
	reason, requestedBy, triggerRef string
	priority                        int
	notBefore                       time.Time
}

// pending returns the pending entry of the repository; ok is false
// without one.
func (v *env) pending(t *testing.T, repo string) (e entry, ok bool) {
	t.Helper()
	rows, err := v.e.Admin.Query(context.Background(), `SELECT reason, priority, coalesce(requested_by, ''),
       coalesce(trigger_ref, ''), not_before
  FROM plumbline.job WHERE repo_id = $1 AND state = 'pending'`, v.repos[repo])
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&e.reason, &e.priority, &e.requestedBy, &e.triggerRef, &e.notBefore); err != nil {
			t.Fatal(err)
		}
		ok = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return e, ok
}

// repo adds a repository (once) without a package usage.
func (v *env) repo(fullName string) int64 {
	if id, ok := v.repos[fullName]; ok {
		return id
	}
	id := v.e.Repo(v.org(strings.Split(fullName, "/")[0]), fullName)
	v.repos[fullName] = id
	return id
}

// other enqueues an entry of another reason with its base priority through
// the upsert of Spec 3.3.2, as the inbox worker does for a webhook.
func (v *env) other(t *testing.T, repo string, reason model.Reason) string {
	t.Helper()
	res, err := queue.New(v.h.o.Pool, nil).Enqueue(context.Background(), nil, queue.EnqueueRequest{
		RepoID: v.repos[repo], Reason: string(reason), Priority: reason.BasePriority(), TriggerRef: "delivery-1"})
	if err != nil {
		t.Fatal(err)
	}
	return res.Change
}

// claimer is the claim of Spec 3.3.5 as the role controller behind the
// lease: it returns the job that runs, whose reason the job configuration
// reads (Spec 5.4.2 layer 5 for the reason remediate).
type claimer struct {
	q *queue.PG
	f queue.Fence
}

func (v *env) claimer(t *testing.T) *claimer {
	t.Helper()
	ctrl := v.e.Pool(dbtest.RoleController)
	return &claimer{q: queue.New(ctrl, leader.PoolFencer{Pool: ctrl}), f: v.e.Lease(ctrl, leader.LeaseController)}
}

// claim claims the next job and checks that it is a job of the repository.
func (c *claimer) claim(t *testing.T, v *env, repo string) *queue.Claimed {
	t.Helper()
	got, err := c.q.Claim(context.Background(), c.f, queue.ClaimFilter{Pool: "default", AllQueues: true, Tenants: []string{"t"}})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.RepoID != v.repos[repo] {
		t.Fatalf("claim = %+v, want a job of %s", got, repo)
	}
	return got
}

// finish moves the active job of the repository to job_history with the
// outcome, as the finalize does (Spec 3.3.7).
func (v *env) finish(t *testing.T, repo, outcome string) {
	t.Helper()
	if n := v.e.Int(`WITH d AS (DELETE FROM plumbline.job WHERE repo_id = $1 AND state <> 'pending' RETURNING *),
     i AS (INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, claimed_at, attempts,
                  requested_by, trigger_ref, outcome, termination)
           SELECT id, repo_id, reason, priority, added_at, claimed_at, attempts, requested_by, trigger_ref, $2, $2
             FROM d RETURNING 1)
SELECT count(*) FROM i`, v.repos[repo], outcome); n != 1 {
		t.Fatalf("finish of %s moved %d jobs, want 1", repo, n)
	}
}

func (v *env) enqueues(change string) float64 {
	return testutil.ToFloat64(v.enqueued.WithLabelValues(string(model.ReasonRemediate), change))
}

// redriveLog returns the last re-drive line of the task log.
func (v *env) redriveLog() string {
	var out string
	for _, l := range strings.Split(v.log.String(), "\n") {
		if strings.Contains(l, "re-drive of the marked repositories") {
			out = l
		}
	}
	return out
}

func (v *env) marked(t *testing.T, repo string) bool {
	t.Helper()
	return v.e.Int(`SELECT count(*) FROM plumbline.repo WHERE id = $1 AND vulnerable_at IS NOT NULL`, v.repos[repo]) == 1
}

// TestScanRedriveMergedBefore is the review finding remediate-reason-merge
// with Spec 3.3.2 and Spec 4.11.3 step 8: a pending pr-update entry (90) of
// the repository absorbs the remediate enqueue of the match, because the
// higher priority keeps its reason; the claim then takes a job with the
// reason pr-update, which gets no remediate overlay (Spec 5.4.2 layer 5)
// and whose ingest keeps vulnerable_at (Spec 7.6). The re-drive of the same
// run skips the repository that the run enqueued. The next run enqueues the
// repository again with reason remediate although the advisory is in the
// seen set, and the claim takes a job with the reason remediate. A pending
// remediate entry covers the mark, and once a remediate job was claimed
// after the mark, a failed result adds no further entry (one re-drive for
// each mark).
func TestScanRedriveMergedBefore(t *testing.T) {
	v := newEnv(t)
	v.delay = 0
	v.usage("acme/web", "npm", "lodash", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.fetch.exports["npm"] = osvtest.New().AddRecord(record("GHSA-merge-FIXTURE", inWindow, "CRITICAL", [2]string{"npm", "lodash"})).Zip()
	c := v.claimer(t)
	if ch := v.other(t, "acme/web", model.ReasonPRUpdate); ch != queue.ChangeInserted {
		t.Fatalf("pr-update enqueue: %s", ch)
	}

	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if p, ok := v.pending(t, "acme/web"); !ok || p.reason != string(model.ReasonPRUpdate) || p.priority != 90 {
		t.Fatalf("pending entry %+v (%v): want the pr-update entry with priority 90 (Spec 3.3.2)", p, ok)
	}
	if !v.marked(t, "acme/web") {
		t.Fatal("the match must set vulnerable_at")
	}
	if v.enqueues(queue.ChangeUnchanged) != 1 || v.enqueues(queue.ChangeInserted) != 0 {
		t.Errorf("enqueues unchanged %v inserted %v: want the one enqueue of the match; the re-drive skips a repository of the run",
			v.enqueues(queue.ChangeUnchanged), v.enqueues(queue.ChangeInserted))
	}
	if got := c.claim(t, v, "acme/web"); got.Reason != string(model.ReasonPRUpdate) {
		t.Fatalf("the job that runs has the reason %s, want pr-update", got.Reason)
	}
	v.finish(t, "acme/web", "success")

	// The advisory is seen; the re-drive enqueues the repository again.
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if l := v.ecoLog("npm"); !strings.Contains(l, "skippedSeen=1 ") {
		t.Errorf("the advisory must be seen in the second run: %s", l)
	}
	p, ok := v.pending(t, "acme/web")
	if !ok || p.reason != string(model.ReasonRemediate) || p.priority != 88 || p.requestedBy != RequestedBy || p.triggerRef != "" {
		t.Fatalf("pending entry %+v (%v): want reason remediate, priority 88, requested_by %s, no trigger_ref (Spec 4.11.3 step 8)",
			p, ok, RequestedBy)
	}
	if v.enqueues(queue.ChangeInserted) != 1 || !strings.Contains(v.redriveLog(), "enqueued=1") {
		t.Errorf("inserted %v, log %q: want the re-drive enqueue", v.enqueues(queue.ChangeInserted), v.redriveLog())
	}

	// The pending remediate entry covers the mark: no further enqueue.
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if v.enqueues(queue.ChangeInserted) != 1 || v.enqueues(queue.ChangeUnchanged) != 1 || v.enqueues(queue.ChangeUpdated) != 0 {
		t.Errorf("a pending remediate entry was enqueued again: inserted %v unchanged %v updated %v",
			v.enqueues(queue.ChangeInserted), v.enqueues(queue.ChangeUnchanged), v.enqueues(queue.ChangeUpdated))
	}
	if got := c.claim(t, v, "acme/web"); got.Reason != string(model.ReasonRemediate) {
		t.Fatalf("the job that runs has the reason %s, want remediate (the overlay of Spec 5.4.2 layer 5)", got.Reason)
	}
	v.finish(t, "acme/web", "cli-error")
	if !v.marked(t, "acme/web") {
		t.Fatal("a failed job does not clear vulnerable_at (Spec 7.6)")
	}
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if p, ok := v.pending(t, "acme/web"); ok {
		t.Errorf("pending entry %+v after a failed remediate job that was claimed after the mark: want none", p)
	}
}

// TestScanRedriveMergedAfter is the review finding remediate-reason-merge
// for a merge after the scan: the remediate entry of the match waits when a
// pr-update entry (90) arrives, and the merge gives it the reason pr-update
// (Spec 3.3.2). While that entry is pending, the re-drive enqueue of the
// next run merges into it as well (one pending entry for each repository,
// Spec 4.7); once the pr-update job is claimed, the next run adds a pending
// remediate entry beside it, and the claim after the pr-update job takes a
// job with the reason remediate.
func TestScanRedriveMergedAfter(t *testing.T) {
	v := newEnv(t)
	v.delay = 0
	v.usage("acme/web", "npm", "lodash", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.fetch.exports["npm"] = osvtest.New().AddRecord(record("GHSA-merge-FIXTURE", inWindow, "CRITICAL", [2]string{"npm", "lodash"})).Zip()
	c := v.claimer(t)

	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if p, ok := v.pending(t, "acme/web"); !ok || p.reason != string(model.ReasonRemediate) {
		t.Fatalf("pending entry %+v (%v): want the remediate entry of the match", p, ok)
	}
	if ch := v.other(t, "acme/web", model.ReasonPRUpdate); ch != queue.ChangeUpdated {
		t.Fatalf("pr-update enqueue: %s, want updated", ch)
	}
	if p, _ := v.pending(t, "acme/web"); p.reason != string(model.ReasonPRUpdate) {
		t.Fatalf("pending entry %+v: want the reason pr-update after the merge (Spec 3.3.2)", p)
	}

	// The pr-update entry is still pending: the re-drive enqueue merges.
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if p, _ := v.pending(t, "acme/web"); p.reason != string(model.ReasonPRUpdate) {
		t.Fatalf("pending entry %+v: want the pr-update entry", p)
	}
	if v.enqueues(queue.ChangeUnchanged) != 1 || !strings.Contains(v.redriveLog(), "candidates=1 ") {
		t.Errorf("unchanged %v, log %q: want the re-drive enqueue of the pending pr-update entry", v.enqueues(queue.ChangeUnchanged), v.redriveLog())
	}

	// The pr-update job runs: the next run adds the remediate entry.
	if got := c.claim(t, v, "acme/web"); got.Reason != string(model.ReasonPRUpdate) {
		t.Fatalf("the job that runs has the reason %s, want pr-update", got.Reason)
	}
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	p, ok := v.pending(t, "acme/web")
	if !ok || p.reason != string(model.ReasonRemediate) || p.priority != 88 || p.requestedBy != RequestedBy {
		t.Fatalf("pending entry %+v (%v): want a remediate entry beside the active pr-update job", p, ok)
	}
	if v.enqueues(queue.ChangeInserted) != 2 {
		t.Errorf("inserted %v, want 2 (the match and the re-drive)", v.enqueues(queue.ChangeInserted))
	}
	v.finish(t, "acme/web", "success")
	if got := c.claim(t, v, "acme/web"); got.Reason != string(model.ReasonRemediate) {
		t.Fatalf("the job that runs has the reason %s, want remediate (the overlay of Spec 5.4.2 layer 5)", got.Reason)
	}
}

// TestScanRedriveRules is Spec 4.11.3 step 8: which marks the re-drive
// enqueues again. One run without an ecosystem in use (only the re-drive
// acts) over repositories with vulnerable_at one hour ago and the jobs of
// each case; a second run enqueues only into the pending pr-update entry
// again (the other new entries are pending remediate entries now).
func TestScanRedriveRules(t *testing.T) {
	v := newEnv(t)
	v.delay = 2 * time.Minute
	const (
		mark   = `now() - interval '1 hour'`
		after  = `now() - interval '30 minutes'`
		before = `now() - interval '2 hours'`
	)
	// active inserts an active job of the repository claimed at the time.
	active := func(repo, reason, claimed string) {
		v.e.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch, pool,
       queue_at_dequeue, attempts, added_at)
VALUES (gen_random_uuid(), $1, $2, 85, 'running', `+claimed+`, 1, 'default', 'main', 1, now() - interval '3 hours')`, v.repos[repo], reason)
	}
	// history inserts a job_history row; claimed "" is a job that was
	// never claimed (a cancel or a purge of a pending entry, Spec 3.3.9).
	history := func(repo, reason, claimed, completed, outcome string) {
		c := "NULL"
		if claimed != "" {
			c = claimed
		}
		term := outcome
		if outcome == "cancelled" {
			term = "purged" // cancelPendingSQL of Spec 3.3.9
		}
		v.e.Exec(`INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, claimed_at, completed_at,
       attempts, outcome, termination)
VALUES (gen_random_uuid(), $1, $2, 85, now() - interval '3 hours', `+c+`, `+completed+`, 1, $3, $4)`,
			v.repos[repo], reason, outcome, term)
	}
	cases := []struct {
		repo  string
		setup func()
		want  string // reason of the pending entry after the run, "" for none
	}{
		{"acme/none", func() {}, "remediate"},
		{"acme/pend", func() {
			v.e.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority, requested_by, trigger_ref)
VALUES (gen_random_uuid(), $1, 'remediate', 85, 'system:remediate-scan', 'GHSA-old')`, v.repos["acme/pend"])
		}, "remediate"},
		{"acme/actafter", func() { active("acme/actafter", "remediate", after) }, ""},
		{"acme/histafter", func() { history("acme/histafter", "remediate", after, after, "cli-error") }, ""},
		// A passing job that kept the mark: a dry run (Spec 7.6).
		{"acme/dryafter", func() { history("acme/dryafter", "remediate", after, after, "success") }, ""},
		{"acme/actbefore", func() { active("acme/actbefore", "remediate", before) }, "remediate"},
		{"acme/histbefore", func() { history("acme/histbefore", "remediate", before, before, "cli-error") }, "remediate"},
		{"acme/prafter", func() { history("acme/prafter", "pr-update", after, after, "success") }, "remediate"},
		{"acme/practive", func() { active("acme/practive", "pr-update", after) }, "remediate"},
		{"acme/cancel", func() { history("acme/cancel", "remediate", "", after, "cancelled") }, ""},
		{"acme/cancelbefore", func() { history("acme/cancelbefore", "remediate", "", before, "cancelled") }, "remediate"},
		{"acme/purge", func() { history("acme/purge", "remediate", "", after, "purged") }, "remediate"},
		{"acme/pendpr", func() {
			if ch := v.other(t, "acme/pendpr", model.ReasonPRUpdate); ch != queue.ChangeInserted {
				t.Fatalf("pr-update enqueue: %s", ch)
			}
		}, "pr-update"},
		{"offt/web", func() {}, ""},
		{"acme/dis", func() {
			v.e.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE id = $1`, v.repos["acme/dis"])
		}, ""},
		{"acme/gone", func() {
			v.e.Exec(`UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, v.repos["acme/gone"])
		}, ""},
		{"susp/web", func() { v.e.Exec(`UPDATE plumbline.org SET suspended = true WHERE id = $1`, v.orgs["susp"]) }, ""},
		{"acme/clean", func() {}, ""},
	}
	for _, c := range cases {
		v.repo(c.repo)
		if c.repo != "acme/clean" {
			v.e.Exec(`UPDATE plumbline.repo SET vulnerable_at = `+mark+` WHERE id = $1`, v.repos[c.repo])
		}
		c.setup()
	}
	start := time.Now()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		p, ok := v.pending(t, c.repo)
		switch {
		case c.want == "" && ok:
			t.Errorf("%s: pending entry %+v, want none", c.repo, p)
		case c.want == "":
		case !ok || p.reason != c.want:
			t.Errorf("%s: pending entry %+v (%v), want the reason %s", c.repo, p, ok, c.want)
		case c.repo == "acme/pend":
			if p.triggerRef != "GHSA-old" {
				t.Errorf("acme/pend: the pending remediate entry was replaced: %+v", p)
			}
		case c.want == "remediate":
			if p.priority != 85 || p.requestedBy != RequestedBy || p.triggerRef != "" {
				t.Errorf("%s: %+v, want priority 85, requested_by %s and no trigger_ref", c.repo, p, RequestedBy)
			}
			if lo, hi := start.Add(v.delay-5*time.Second), time.Now().Add(v.delay+5*time.Second); p.notBefore.Before(lo) || p.notBefore.After(hi) {
				t.Errorf("%s: not_before %s, want now + the spread delay %s", c.repo, p.notBefore, v.delay)
			}
		}
	}
	// acme/none, acme/actbefore, acme/histbefore, acme/prafter,
	// acme/practive, acme/cancelbefore and acme/purge are inserted; the
	// enqueue of acme/pendpr merges into its pr-update entry.
	if v.enqueues(queue.ChangeInserted) != 7 || v.enqueues(queue.ChangeUnchanged) != 1 {
		t.Errorf("inserted %v unchanged %v, want 7 and 1", v.enqueues(queue.ChangeInserted), v.enqueues(queue.ChangeUnchanged))
	}
	for _, s := range []string{"candidates=9 ", "skippedTenantOff=1 ", "enqueued=8"} {
		if l := v.redriveLog(); !strings.Contains(l, s) {
			t.Errorf("the re-drive log lacks %q: %s", s, l)
		}
	}
	if v.scans(ResultSuccess) != 1 {
		t.Errorf("success %v, want 1", v.scans(ResultSuccess))
	}
	for _, c := range cases {
		if got, want := v.marked(t, c.repo), c.repo != "acme/clean"; got != want {
			t.Errorf("%s: vulnerable_at set %v, want %v: the re-drive keeps the mark", c.repo, got, want)
		}
	}

	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if v.enqueues(queue.ChangeInserted) != 7 || v.enqueues(queue.ChangeUnchanged) != 2 || v.enqueues(queue.ChangeUpdated) != 0 {
		t.Errorf("second run: inserted %v unchanged %v updated %v, want 7, 2 and 0",
			v.enqueues(queue.ChangeInserted), v.enqueues(queue.ChangeUnchanged), v.enqueues(queue.ChangeUpdated))
	}
}

// TestScanRedriveRecheck is Spec 4.11.3 step 8 with the re-check of step
// 5: the transaction of each re-drive enqueue checks the repository again,
// so a change after the read of the marked repositories (a disabled or
// removed repository, a suspended organization, a clear of vulnerable_at by
// an ingest, a remediate entry) gives no entry. The change of acme/b
// happens during the enqueue of acme/a (the first repository; the hook is
// the spread delay of its enqueue).
func TestScanRedriveRecheck(t *testing.T) {
	for _, c := range []struct {
		name, sql string
	}{
		{"repository disabled", `UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE id = $1`},
		{"repository removed", `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`},
		{"organization suspended", `UPDATE plumbline.org o SET suspended = true FROM plumbline.repo r WHERE r.id = $1 AND o.id = r.org_id`},
		{"vulnerable_at cleared", `UPDATE plumbline.repo SET vulnerable_at = NULL WHERE id = $1`},
		{"remediate job claimed", `INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch, pool,
       queue_at_dequeue, attempts) VALUES (gen_random_uuid(), $1, 'remediate', 85, 'running', now(), 1, 'default', 'main', 1)`},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := newEnv(t)
			v.repo("acme/a")
			v.repo("beta/b")
			v.e.Exec(`UPDATE plumbline.repo SET vulnerable_at = now() - interval '1 hour' WHERE id = ANY($1)`,
				[]int64{v.repos["acme/a"], v.repos["beta/b"]})
			var once sync.Once
			changed := false
			v.h.o.Jitter = func(time.Duration) time.Duration {
				once.Do(func() {
					v.e.Exec(c.sql, v.repos["beta/b"])
					changed = true
				})
				return 0
			}
			if err := v.run(t); err != nil {
				t.Fatal(err)
			}
			if !changed {
				t.Fatal("the change did not run: no re-drive enqueue")
			}
			if p, ok := v.pending(t, "acme/a"); !ok || p.reason != string(model.ReasonRemediate) {
				t.Errorf("acme/a: pending entry %+v (%v), want a remediate entry", p, ok)
			}
			if p, ok := v.pending(t, "beta/b"); ok {
				t.Errorf("beta/b changed after the read: pending entry %+v, want none", p)
			}
			if v.enqueues(queue.ChangeInserted) != 1 {
				t.Errorf("inserted %v, want 1", v.enqueues(queue.ChangeInserted))
			}
		})
	}
}

// TestScanFirstScanRedrive is Spec 10.4.7 (the value first-scan of
// plumbline_remediate_scans_total: each ecosystem of the run was a first
// scan, so step 6 enqueued nothing) with Spec 4.11.3 step 8, which runs in
// each run (review finding remediate-first-scan-redrive): the index uses
// only Go, which has no remediate_ecosystem row, and acme/web keeps the
// mark of an earlier npm match that no remediate job covers. The run counts
// first-scan, fetches no export, and the re-drive inserts one remediate
// entry for acme/web.
func TestScanFirstScanRedrive(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/gomod", "go", "golang.org/x/net", "require")
	v.repo("acme/web")
	v.e.Exec(`UPDATE plumbline.repo SET vulnerable_at = now() - interval '1 hour' WHERE id = $1`, v.repos["acme/web"])
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if v.scans(ResultFirstScan) != 1 || v.scans(ResultSuccess) != 0 || len(v.fetch.calls) != 0 {
		t.Errorf("first-scan %v, success %v, fetches %v: want one first-scan run without a fetch",
			v.scans(ResultFirstScan), v.scans(ResultSuccess), v.fetch.calls)
	}
	if v.e.Int(`SELECT count(*) FROM plumbline.remediate_ecosystem WHERE ecosystem = 'Go'`) != 1 {
		t.Error("the first scan of Go must write its watermark row")
	}
	p, ok := v.pending(t, "acme/web")
	if !ok || p.reason != string(model.ReasonRemediate) || p.requestedBy != RequestedBy || p.triggerRef != "" {
		t.Fatalf("pending entry %+v (%v): want the re-drive entry of step 8", p, ok)
	}
	if _, ok := v.pending(t, "acme/gomod"); ok {
		t.Error("the first scan of Go must enqueue nothing")
	}
	if v.enqueues(queue.ChangeInserted) != 1 || !strings.Contains(v.redriveLog(), "enqueued=1") {
		t.Errorf("inserted %v, log %q: want the one re-drive enqueue", v.enqueues(queue.ChangeInserted), v.redriveLog())
	}
}

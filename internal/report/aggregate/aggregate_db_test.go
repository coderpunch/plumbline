package aggregate_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
	"github.com/coderpunch/plumbline/internal/report/aggregate"
	"github.com/coderpunch/plumbline/internal/report/aggregate/repair"
	"github.com/coderpunch/plumbline/internal/tasks"
)

var ctx = context.Background()

type agg struct {
	Repos    map[string]int64 `json:"-"`
	Statuses map[string]int64 `json:"-"`
	PRs      map[string]int64 `json:"-"`
	LibYears struct {
		LibYears struct {
			Total    float64            `json:"total"`
			Managers map[string]float64 `json:"managers"`
		} `json:"libYears"`
		DependencyStatus struct {
			Outdated int64 `json:"outdated"`
			Total    int64 `json:"total"`
		} `json:"dependencyStatus"`
	}
}

func readAgg(t *testing.T, e *queuetest.Env, org int64) agg {
	t.Helper()
	var a agg
	var rc, sc, pc, ly []byte
	e.Scan(`SELECT repo_counts, status_counts, pr_counts, libyears FROM plumbline.org_aggregate WHERE org_id = $1`,
		[]any{org}, &rc, &sc, &pc, &ly)
	for _, x := range []struct {
		b []byte
		v any
	}{{rc, &a.Repos}, {sc, &a.Statuses}, {pc, &a.PRs}, {ly, &a.LibYears}} {
		if err := json.Unmarshal(x.b, x.v); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

// seed makes the organization acme with three repositories: two installed
// with reports and pull requests, one removed (its report and its pull
// requests do not count, Spec 7.6 "LibYears": the installed repositories).
func seed(e *queuetest.Env) (org, r1, r2, r3 int64) {
	org = e.Org("default", "acme")
	r1 = e.Repo(org, "acme/one")
	r2 = e.Repo(org, "acme/two")
	r3 = e.Repo(org, "acme/gone")
	e.Exec(`UPDATE plumbline.repo SET status = 'kernel-out-of-memory' WHERE id = $1`, r2)
	e.Exec(`UPDATE plumbline.repo SET state = 'removed', removed_at = now(), status = 'activated' WHERE id = $1`, r3)
	for _, x := range []struct {
		repo int64
		ly   string
	}{
		{r1, `{"libYears":{"managers":{"npm":1.5,"gomod":0.25},"total":1.75},"dependencyStatus":{"outdated":3,"total":10}}`},
		{r2, `{"libYears":{"managers":{"npm":2},"total":2},"dependencyStatus":{"outdated":1,"total":4}}`},
		{r3, `{"libYears":{"managers":{"npm":100},"total":100},"dependencyStatus":{"outdated":50,"total":50}}`},
	} {
		e.Exec(`INSERT INTO plumbline.repo_report (repo_id, job_id, libyears) VALUES ($1, gen_random_uuid(), $2)`, x.repo, x.ly)
	}
	for _, p := range []struct {
		repo    int64
		n       int
		state   string
		ignored bool
	}{{r1, 1, "open", false}, {r1, 2, "merged", false}, {r1, 3, "closed", true}, {r2, 1, "open", false}, {r3, 9, "open", false}} {
		e.Exec(`INSERT INTO plumbline.pull_request (repo_id, number, title, branch, state, ignored, link)
VALUES ($1, $2, 't', 'renovate/x', $3, $4, 'https://github.com/x')`, p.repo, p.n, p.state, p.ignored)
	}
	return org, r1, r2, r3
}

// TestRecomputeOrg is IT-16 (the aggregate part, Spec 7.6 "LibYears", U-28,
// U-49): the sums of the installed repositories, the status map of
// RenovateRepositoryStatuses, the pull request counts, and a rerun with the
// same values. Both writers run it: plumbline_api (ingest step 7) and
// plumbline_controller (finalize, rollup-repair), so a missing grant of
// Spec 3.2.12 fails the test.
func TestRecomputeOrg(t *testing.T) {
	e := queuetest.New(t)
	org, _, _, _ := seed(e)
	for _, role := range []string{dbtest.RoleAPI, dbtest.RoleController} {
		t.Run(role, func(t *testing.T) {
			p := e.Pool(role)
			for range 2 {
				if err := pgx.BeginFunc(ctx, p, func(tx pgx.Tx) error { return aggregate.RecomputeOrg(ctx, tx, org) }); err != nil {
					t.Fatal(err)
				}
			}
			a := readAgg(t, e, org)
			if want := map[string]int64{"installed": 2, "uninstalled": 1, "total": 3}; !reflect.DeepEqual(a.Repos, want) {
				t.Errorf("repo_counts %v", a.Repos)
			}
			// new -> unknown, kernel-out-of-memory -> resource-limit; only
			// the statuses that occur, plus total.
			if want := map[string]int64{"unknown": 1, "resource-limit": 1, "total": 2}; !reflect.DeepEqual(a.Statuses, want) {
				t.Errorf("status_counts %v", a.Statuses)
			}
			if want := map[string]int64{"open": 2, "merged": 1, "ignored": 1, "total": 4}; !reflect.DeepEqual(a.PRs, want) {
				t.Errorf("pr_counts %v", a.PRs)
			}
			ly := a.LibYears
			if ly.LibYears.Total != 3.75 || !reflect.DeepEqual(ly.LibYears.Managers, map[string]float64{"npm": 3.5, "gomod": 0.25}) ||
				ly.DependencyStatus.Outdated != 4 || ly.DependencyStatus.Total != 14 {
				t.Errorf("libyears %+v", ly)
			}
		})
	}

	// An organization without repositories gets zeros; an unknown ID writes
	// nothing.
	empty := e.Org("default", "empty")
	api := e.Pool(dbtest.RoleAPI)
	if err := pgx.BeginFunc(ctx, api, func(tx pgx.Tx) error {
		if err := aggregate.RecomputeOrg(ctx, tx, empty); err != nil {
			return err
		}
		return aggregate.RecomputeOrg(ctx, tx, 987654)
	}); err != nil {
		t.Fatal(err)
	}
	a := readAgg(t, e, empty)
	if a.Repos["total"] != 0 || a.Statuses["total"] != 0 || len(a.Statuses) != 1 || a.PRs["total"] != 0 || a.LibYears.LibYears.Total != 0 {
		t.Errorf("empty organization %+v", a)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.org_aggregate WHERE org_id = 987654`); n != 0 {
		t.Errorf("rows for an unknown organization: %d", n)
	}
}

// TestRecomputeOrgManagers checks the names of libYears.managers of an
// organization (Spec 7.6 "LibYears", ADR-040): 200 names stay, and the name
// other gets the sum of the rest, so the value does not grow with the
// repositories. Before, 100 repositories with 200 names of their own gave
// 20000 names. The names that the most repositories have stay first, so one
// hostile repository does not hide the names of the others.
func TestRecomputeOrgManagers(t *testing.T) {
	e := queuetest.New(t)
	// report stores a report with the managers <prefix>0 to <prefix><n-1>,
	// each with the value v, and extra.
	report := func(org int64, repo, prefix string, n int, v string, extra string) {
		e.Exec(`INSERT INTO plumbline.repo_report (repo_id, job_id, libyears)
SELECT $1, gen_random_uuid(), jsonb_build_object('libYears', jsonb_build_object('total', 1, 'managers', jsonb_object_agg($2 || i, $4::numeric) || $5::jsonb),
       'dependencyStatus', '{"outdated": 0, "total": 0}'::jsonb) FROM generate_series(0, $3 - 1) i`,
			e.Repo(org, repo), prefix, n, v, extra)
	}
	api := e.Pool(dbtest.RoleAPI)
	recompute := func(org int64) map[string]float64 {
		if err := pgx.BeginFunc(ctx, api, func(tx pgx.Tx) error { return aggregate.RecomputeOrg(ctx, tx, org) }); err != nil {
			t.Fatal(err)
		}
		return readAgg(t, e, org).LibYears.LibYears.Managers
	}

	// 200 names are all there, also with a manager other.
	names := e.Org("default", "names")
	check := func(other float64) {
		t.Helper()
		if m := recompute(names); len(m) != 200 || m["npm"] != 7 || m["a0"] != 1 || m["a197"] != 1 || m["other"] != other {
			t.Errorf("%d names, npm %v, a0 %v, a197 %v, other %v, want %v", len(m), m["npm"], m["a0"], m["a197"], m["other"], other)
		}
	}
	report(names, "names/one", "a", 198, "0.5", `{"npm": 3, "other": 0.25}`)
	report(names, "names/two", "a", 198, "0.5", `{"npm": 4, "other": 0.25}`)
	check(0.5)
	// A hostile repository has 200 names of its own with the largest value:
	// they go into other.
	report(names, "names/hostile", "b", 200, "1000000000", `{}`)
	check(0.5 + 200e9)

	// Of names that the same number of repositories have, those with the
	// largest sums stay: npm and 199 names c.
	ties := e.Org("default", "ties")
	report(ties, "ties/one", "c", 200, "0.75", `{}`)
	report(ties, "ties/two", "d", 200, "0.125", `{"npm": 3}`)
	m := recompute(ties)
	if want := 0.75 + 200*0.125; len(m) != 201 || m["npm"] != 3 || m["c0"] != 0.75 || m["other"] != want {
		t.Errorf("401 names: %d names, npm %v, c0 %v, other %v, want %v", len(m), m["npm"], m["c0"], m["other"], want)
	}
	if _, ok := m["c99"]; ok {
		t.Error("the name 201 is not in other")
	}
}

// TestRecomputeOrgConcurrent is IT-16 for Spec 7.6 "LibYears" ("The status
// counts then follow each job end"): two transactions of the same
// organization (the ingest of one repository as plumbline_api, the
// finalize of another as plumbline_controller) recompute the aggregate at
// the same time. The second one starts its recompute while the first holds
// the row, and must still see the change that the first one commits; it
// must not write the sums of a snapshot from before that commit.
func TestRecomputeOrgConcurrent(t *testing.T) {
	e := queuetest.New(t)
	org, r1, r2, _ := seed(e)
	api, ctrl := e.Pool(dbtest.RoleAPI), e.Pool(dbtest.RoleController)
	if err := pgx.BeginFunc(ctx, ctrl, func(tx pgx.Tx) error { return aggregate.RecomputeOrg(ctx, tx, org) }); err != nil {
		t.Fatal(err)
	}

	// Transaction A (an ingest of acme/one, step 6 and step 7) holds the
	// org_aggregate row until it commits.
	a, err := api.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Rollback(ctx) }()
	if _, err := a.Exec(ctx, `UPDATE plumbline.repo_report
   SET libyears = '{"libYears":{"total":10},"dependencyStatus":{"outdated":7,"total":10}}' WHERE repo_id = $1`, r1); err != nil {
		t.Fatal(err)
	}
	if err := aggregate.RecomputeOrg(ctx, a, org); err != nil {
		t.Fatal(err)
	}

	// Transaction B (a finalize of acme/two) changes repo.status and starts
	// its recompute while A holds the row.
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(ctx, ctrl, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE plumbline.repo SET status = 'activated' WHERE id = $1`, r2); err != nil {
				return err
			}
			return aggregate.RecomputeOrg(ctx, tx, org)
		})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for e.Int(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("transaction B does not wait for transaction A")
		}
		select {
		case err := <-done:
			t.Fatalf("transaction B ended while A holds the aggregate: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := a.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := readAgg(t, e, org)
	// A's libyears of acme/one (10 + 2) and B's status of acme/two.
	if got.LibYears.LibYears.Total != 12 || got.LibYears.DependencyStatus.Outdated != 8 {
		t.Errorf("libyears %+v: the change of the first transaction is lost", got.LibYears)
	}
	if want := map[string]int64{"unknown": 1, "activated": 1, "total": 2}; !reflect.DeepEqual(got.Statuses, want) {
		t.Errorf("status_counts %v, want %v", got.Statuses, want)
	}
}

// TestRepairHandler is IT-16 (the repair task, Spec 3.6.4, Spec 7.6): the
// task rollup-repair recomputes each org row, also a removed organization,
// as plumbline_controller, in one fenced transaction for each organization.
// A lost lease stops it with leader.ErrNotLeader.
func TestRepairHandler(t *testing.T) {
	e := queuetest.New(t)
	org, _, _, _ := seed(e)
	removed := e.Org("default", "removed")
	e.Exec(`UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, removed)
	// A stale aggregate that the repair must replace.
	e.Exec(`INSERT INTO plumbline.org_aggregate (org_id, repo_counts, status_counts, pr_counts, libyears)
VALUES ($1, '{}', '{}', '{}', '{}')`, org)
	ctrl := e.Pool(dbtest.RoleController)
	f := e.Lease(ctrl, leader.LeaseController)
	h := repair.Handler{Pool: ctrl, Fence: countingFencer{inner: leader.PoolFencer{Pool: ctrl}, n: new(int)}}
	if err := h.Handle(ctx, tasks.Run{Task: &queue.Task{Action: model.TaskRollupRepair}, Fence: &f}); err != nil {
		t.Fatal(err)
	}
	if n := *h.Fence.(countingFencer).n; n != 2 {
		t.Errorf("fenced transactions %d, want one for each of the 2 organizations", n)
	}
	if a := readAgg(t, e, org); a.Repos["total"] != 3 || a.PRs["open"] != 2 {
		t.Errorf("repaired aggregate %+v", a)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.org_aggregate WHERE org_id = $1`, removed); n != 1 {
		t.Errorf("the removed organization has %d aggregate rows", n)
	}

	// Without a fence the handler fails at once; with a lost lease it ends
	// the term.
	if err := h.Handle(ctx, tasks.Run{Task: &queue.Task{}}); err == nil {
		t.Error("a run without a fence passed")
	}
	e.ExpireLease(leader.LeaseController)
	e.Lease(ctrl, leader.LeaseController) // a new holder takes the lease
	if err := h.Handle(ctx, tasks.Run{Task: &queue.Task{}, Fence: &f}); !errors.Is(err, leader.ErrNotLeader) {
		t.Errorf("stale fence: %v, want ErrNotLeader", err)
	}
}

// TestRepairHandlerGoesOn checks the repair task of Spec 7.6 "LibYears"
// ("in one fenced transaction for each organization"): an organization
// whose recompute fails (here a stored value that no ingest check wrote)
// fails the attempt, but the organizations after it are still repaired.
func TestRepairHandlerGoesOn(t *testing.T) {
	e := queuetest.New(t)
	bad := e.Org("default", "bad")
	e.Exec(`INSERT INTO plumbline.repo_report (repo_id, job_id, libyears) VALUES ($1, gen_random_uuid(), $2)`,
		e.Repo(bad, "bad/one"), `{"libYears":{"total":"x"},"dependencyStatus":{"outdated":0,"total":0}}`)
	good := e.Org("default", "good")
	e.Repo(good, "good/one")
	ctrl := e.Pool(dbtest.RoleController)
	f := e.Lease(ctrl, leader.LeaseController)
	h := repair.Handler{Pool: ctrl, Fence: leader.PoolFencer{Pool: ctrl}}
	err := h.Handle(ctx, tasks.Run{Task: &queue.Task{Action: model.TaskRollupRepair}, Fence: &f})
	if err == nil || errors.Is(err, leader.ErrNotLeader) {
		t.Errorf("the failed organization gives %v, want an error of the attempt", err)
	}
	if a := readAgg(t, e, good); a.Repos["total"] != 1 {
		t.Errorf("the organization after the failed one is not repaired: %+v", a)
	}
}

type countingFencer struct {
	inner leader.Fencer
	n     *int
}

func (c countingFencer) WithFence(ctx context.Context, f leader.Fence, fn func(pgx.Tx) error) error {
	*c.n++
	return c.inner.WithFence(ctx, f, fn)
}

// TestFinalizeRecomputesOrg is IT-16 for Spec 7.6 "LibYears" and Spec 3.3.7
// (design decision, ADR-037): the finalize runs the aggregate query of the
// organization of the job after the update of repo.status, so the status
// counts follow each job end.
func TestFinalizeRecomputesOrg(t *testing.T) {
	e := queuetest.New(t)
	ctrl := e.Pool(dbtest.RoleController)
	api := e.Pool(dbtest.RoleAPI)
	q := queue.New(ctrl, leader.PoolFencer{Pool: ctrl})
	aq := queue.New(api, nil)
	f := e.Lease(ctrl, leader.LeaseController)
	org := e.Org("default", "acme")
	repo := e.Repo(org, "acme/app")
	if _, err := aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonHourly), Priority: 10}); err != nil {
		t.Fatal(err)
	}
	c, err := q.Claim(ctx, f, queue.ClaimFilter{Pool: "default", AllQueues: true, Tenants: []string{"default"}})
	if err != nil || c == nil {
		t.Fatalf("claim %+v %v", c, err)
	}
	if err := q.Finalize(ctx, f, queue.Final{JobID: c.JobID, Outcome: model.OutcomeSuccess,
		Termination: model.TerminationSuccess, RepoStatus: model.RepoStatusActivated}); err != nil {
		t.Fatal(err)
	}
	a := readAgg(t, e, org)
	if want := map[string]int64{"activated": 1, "total": 1}; !reflect.DeepEqual(a.Statuses, want) {
		t.Errorf("status_counts after the finalize %v, want %v", a.Statuses, want)
	}
}

var _ aggregate.Querier = (*pgxpool.Pool)(nil)

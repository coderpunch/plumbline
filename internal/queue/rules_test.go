package queue_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// TestEnqueueMergeRules: the merge rules of Spec 3.3.2 (ADR-004, EE-045,
// EE-047): the higher priority and its reason win, an equal priority keeps
// the old reason, the earlier not_before wins and the checked branches merge
// into one sorted list without duplicates. Each enqueue runs as the
// controller role and as the api role.
func TestEnqueueMergeRules(t *testing.T) {
	s := setup(t)
	for _, role := range []struct {
		name string
		q    *queue.PG
	}{{"controller", s.q}, {"api", s.aq}} {
		t.Run(role.name, func(t *testing.T) {
			repo := s.repo("merge-" + role.name)
			enq := func(reason model.Reason, prio int, delay time.Duration, branches ...string) queue.EnqueueResult {
				t.Helper()
				r, err := role.q.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(reason), Priority: prio,
					Delay: delay, CheckedBranches: branches, RequestedBy: "user:alice", TriggerRef: "d-1"})
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			steps := []struct {
				name       string
				reason     model.Reason
				prio       int
				delay      time.Duration
				branches   []string
				wantChange string
				wantReason model.Reason
				wantPrio   int
				wantBr     []string
			}{
				{"insert", model.ReasonScheduleHot, 10, time.Hour, []string{"main"}, queue.ChangeInserted, model.ReasonScheduleHot, 10, []string{"main"}},
				{"same values", model.ReasonScheduleHot, 10, 2 * time.Hour, []string{"main"}, queue.ChangeUnchanged, model.ReasonScheduleHot, 10, []string{"main"}},
				{"equal priority keeps reason", model.ReasonMainCommit, 10, 2 * time.Hour, nil, queue.ChangeUnchanged, model.ReasonScheduleHot, 10, []string{"main"}},
				{"lower priority", model.ReasonScheduleCold, 5, 2 * time.Hour, nil, queue.ChangeUnchanged, model.ReasonScheduleHot, 10, []string{"main"}},
				{"branches merge", model.ReasonScheduleCold, 5, 2 * time.Hour, []string{"dev", "main", "a"}, queue.ChangeUpdated, model.ReasonScheduleHot, 10, []string{"a", "dev", "main"}},
				{"higher priority wins", model.ReasonAPIRequest, 50, 2 * time.Hour, nil, queue.ChangeUpdated, model.ReasonAPIRequest, 50, []string{"a", "dev", "main"}},
				{"earlier not_before", model.ReasonScheduleCold, 1, 0, nil, queue.ChangeUpdated, model.ReasonAPIRequest, 50, []string{"a", "dev", "main"}},
			}
			var id uuid.UUID
			for i, st := range steps {
				r := enq(st.reason, st.prio, st.delay, st.branches...)
				if r.Change != st.wantChange {
					t.Fatalf("%s: change %q, want %q", st.name, r.Change, st.wantChange)
				}
				if i == 0 {
					id = r.JobID
				} else if r.JobID != id {
					t.Fatalf("%s: job %s, want the pending job %s", st.name, r.JobID, id)
				}
				var (
					reason   string
					prio     int
					branches []string
				)
				s.Scan(`SELECT reason, priority, checked_branches FROM plumbline.job WHERE id = $1`, []any{id}, &reason, &prio, &branches)
				if reason != string(st.wantReason) || prio != st.wantPrio || !slices.Equal(branches, st.wantBr) {
					t.Fatalf("%s: row %s %d %v, want %s %d %v", st.name, reason, prio, branches, st.wantReason, st.wantPrio, st.wantBr)
				}
			}
			if n := s.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1 AND not_before <= now()`, repo); n != 1 {
				t.Errorf("not_before is not the earlier value")
			}
		})
	}
}

// TestEnqueueStoresSortedBranches: Spec 3.3.2 merge rules ("The
// checkedBranches lists merge into one sorted list without duplicates") and
// the result table (IT-04): the insert stores the list sorted and without
// duplicates, so the same request a second time is "unchanged", not
// "updated".
func TestEnqueueStoresSortedBranches(t *testing.T) {
	s := setup(t)
	for _, tc := range []struct {
		name     string
		branches []string
		want     []string
	}{
		{"unsorted", []string{"renovate/b", "renovate/a"}, []string{"renovate/a", "renovate/b"}},
		{"duplicates", []string{"a", "a"}, []string{"a"}},
		{"unsorted with duplicates", []string{"c", "a", "c", "b", "a"}, []string{"a", "b", "c"}},
		{"none", nil, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := s.repo("branches-" + strings.ReplaceAll(tc.name, " ", "-"))
			in := slices.Clone(tc.branches)
			var id uuid.UUID
			for i, want := range []string{queue.ChangeInserted, queue.ChangeUnchanged} {
				r, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonAPIRequest),
					Priority: 10, CheckedBranches: tc.branches})
				if err != nil {
					t.Fatal(err)
				}
				if r.Change != want {
					t.Fatalf("enqueue %d: change %q, want %q", i+1, r.Change, want)
				}
				id = r.JobID
			}
			var got []string
			s.Scan(`SELECT checked_branches FROM plumbline.job WHERE id = $1`, []any{id}, &got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("checked_branches = %v, want %v", got, tc.want)
			}
			if !slices.Equal(tc.branches, in) {
				t.Errorf("Enqueue changed the slice of the caller: %v, want %v", tc.branches, in)
			}
		})
	}
}

// TestEnqueueRefusesInvalidValues: the values that the schema refuses are
// refused before the statement.
func TestEnqueueRefusesInvalidValues(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	for _, r := range []queue.EnqueueRequest{
		{RepoID: repo, Reason: "nonsense", Priority: 1},
		{RepoID: repo, Reason: string(model.ReasonAPIRequest), Priority: -1},
		{RepoID: repo, Reason: string(model.ReasonAPIRequest), Delay: -time.Second},
		{RepoID: 0, Reason: string(model.ReasonAPIRequest)},
	} {
		if _, err := s.aq.Enqueue(ctx, nil, r); !errors.Is(err, queue.ErrInvalid) {
			t.Errorf("Enqueue(%+v) = %v, want ErrInvalid", r, err)
		}
	}
}

// TestEnqueueInCallerTransaction: the enqueue runs in the transaction of the
// caller and its notification goes out at commit (Spec 3.3.2, Spec 3.3.11).
func TestEnqueueInCallerTransaction(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	tx, err := s.api.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.aq.Enqueue(ctx, tx, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonMainCommit), Priority: 1}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n := s.pendingCount(repo); n != 0 {
		t.Fatalf("pending rows after rollback = %d, want 0", n)
	}
}

// TestNotBefore: a pending entry waits for not_before (Spec 3.3.3); an
// enqueue with an earlier time moves it forward (LEAST).
func TestNotBefore(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	if _, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonMainCommit), Priority: 1, Delay: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if c := s.claim(t); c != nil {
		t.Fatalf("claim = %+v before not_before, want nil", c)
	}
	if _, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonMainCommit), Priority: 1, Delay: 300 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if c := s.claim(t); c != nil {
		t.Fatalf("claim = %+v before the debounce ended, want nil", c)
	}
	time.Sleep(400 * time.Millisecond)
	s.mustClaim(t, repo)
}

// TestActiveEntryIndex: one active row and one pending row for each
// repository (rules 1 and 2 of Spec 3.3.1, job_one_active, job_one_pending).
func TestActiveEntryIndex(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.mustClaim(t, repo)
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeUnchanged)
	if n := s.pendingCount(repo); n != 1 {
		t.Fatalf("pending rows = %d, want 1 (job_one_pending)", n)
	}
	// A second active row is refused by the index, also without the claim.
	_, err := s.Admin.Exec(ctx, `UPDATE plumbline.job
   SET state = 'claimed', claimed_at = now(), claimed_epoch = 1, pool = 'default', queue_at_dequeue = 'main'
 WHERE repo_id = $1 AND state = 'pending'`, repo)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "job_one_active" {
		t.Fatalf("second active row: %v, want a unique violation of job_one_active", err)
	}
}

// TestClaimFilters: the conditions of the claim of Spec 3.3.5: tenants,
// held organizations, the effective queue (U-24), suspended and disabled
// organizations, disabled and removed repositories, the rate hold and a
// cancel request.
func TestClaimFilters(t *testing.T) {
	s := setup(t)
	other := s.Org("other", "other-org")
	routed := s.Org("default", "routed")
	repoOther := s.Repo(other, "other-org/x")
	repoRouted := s.Repo(routed, "routed/x")
	s.Exec(`INSERT INTO plumbline.worker_queue (name) VALUES ('q1')`)
	s.Exec(`INSERT INTO plumbline.queue_assignment (scope, target, queue_name) VALUES ('org', 'routed', 'q1')`)
	s.enqueue(t, repoOther, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.enqueue(t, repoRouted, model.ReasonMainCommit, 1, queue.ChangeInserted)

	claim := func(f queue.ClaimFilter) *queue.Claimed {
		t.Helper()
		c, err := s.q.Claim(ctx, s.f, f)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := claim(queue.ClaimFilter{Pool: "p", Queues: []string{"main"}, Tenants: []string{"default"}}); c != nil {
		t.Fatalf("pool of queue main claimed %+v of queue q1", c)
	}
	if c := claim(queue.ClaimFilter{Pool: "p", AllQueues: true, Tenants: []string{"default"}, HeldOrgs: []int64{routed}}); c != nil {
		t.Fatalf("claim took %+v of a held organization", c)
	}
	c := claim(queue.ClaimFilter{Pool: "p", Queues: []string{"q1"}, Tenants: []string{"default"}})
	if c == nil || c.RepoID != repoRouted || c.Queue != "q1" || c.TenantID != "default" || c.OrgID != routed {
		t.Fatalf("claim = %+v, want the routed repository with queue q1", c)
	}
	if c := claim(queue.ClaimFilter{Pool: "p", AllQueues: true, Tenants: []string{"default"}}); c != nil {
		t.Fatalf("claim took %+v of a tenant that the filter does not list", c)
	}
	c = claim(queue.ClaimFilter{Pool: "p", AllQueues: true, Tenants: []string{"other"}})
	if c == nil || c.RepoID != repoOther || c.Queue != "main" {
		t.Fatalf("claim = %+v, want the repository of tenant other in queue main", c)
	}
	var pool, q, logKey string
	var epoch int64
	s.Scan(`SELECT pool, queue_name, log_key, claimed_epoch FROM plumbline.job_attempt WHERE job_id = $1 AND attempt = 1`,
		[]any{c.JobID}, &pool, &q, &logKey, &epoch)
	if pool != "p" || q != "main" || logKey != c.LogKey || epoch != s.f.Epoch {
		t.Errorf("job_attempt %s %s %s %d", pool, q, logKey, epoch)
	}
	if want := "other-org/x/"; len(logKey) < len(want) || logKey[:len(want)] != want || logKey[len(logKey)-41:] != "_"+c.JobID.String()+".log" {
		t.Errorf("log key %q", logKey)
	}

	blocked := []struct {
		name, setup string
	}{
		{"suspended org", `UPDATE plumbline.org SET suspended = true WHERE id = $1`},
		{"disabled org", `UPDATE plumbline.org SET enabled = false WHERE id = $1`},
		{"rate hold", `UPDATE plumbline.org SET rate_hold_until = now() + interval '1 hour' WHERE id = $1`},
		{"disabled repo", `UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE org_id = $1`},
		{"removed repo", `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE org_id = $1`},
		{"cancel request", `INSERT INTO plumbline.job_cancel (job_id, requested_by)
SELECT j.id, 'user:a' FROM plumbline.job j JOIN plumbline.repo r ON r.id = j.repo_id WHERE r.org_id = $1`},
	}
	for i, b := range blocked {
		t.Run(b.name, func(t *testing.T) {
			name := fmt.Sprintf("blocked-%d", i)
			org := s.Org("default", name)
			repo := s.Repo(org, name+"/x")
			s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
			s.Exec(b.setup, org)
			if c := claim(all); c != nil {
				t.Fatalf("claim took %+v", c)
			}
			s.Exec(`DELETE FROM plumbline.job WHERE repo_id = $1`, repo)
		})
	}
}

// TestClaimRoundRobin: with equal priorities, the claim order is tenant
// round robin, then organization round robin, then age (U-23, Spec 3.3.5).
func TestClaimRoundRobin(t *testing.T) {
	s := setup(t)
	a1, a2 := s.Org("ta", "a1"), s.Org("ta", "a2")
	b1 := s.Org("tb", "b1")
	// Age order: all of tenant ta first, a1 before a2.
	ra1x, ra1y := s.Repo(a1, "a1/x"), s.Repo(a1, "a1/y")
	ra2 := s.Repo(a2, "a2/x")
	rb1 := s.Repo(b1, "b1/x")
	for _, r := range []int64{ra1x, ra1y, ra2, rb1} {
		s.enqueue(t, r, model.ReasonScheduleHot, 10, queue.ChangeInserted)
	}
	f := queue.ClaimFilter{Pool: "p", AllQueues: true, Tenants: []string{"ta", "tb"}}
	var got []int64
	for range 4 {
		c, err := s.q.Claim(ctx, s.f, f)
		if err != nil || c == nil {
			t.Fatalf("claim: %+v, %v", c, err)
		}
		got = append(got, c.RepoID)
		time.Sleep(5 * time.Millisecond) // distinct last_dispatch_at values
	}
	// ta (oldest), tb (never dispatched before the second claim), then ta
	// again: org a2 was never dispatched, so it comes before a1/y.
	want := []int64{ra1x, rb1, ra2, ra1y}
	if !slices.Equal(got, want) {
		t.Fatalf("claim order %v, want %v", got, want)
	}
}

// TestActiveCounts: the count of Spec 3.3.5 by tenant, by pool and in total.
func TestActiveCounts(t *testing.T) {
	s := setup(t)
	other := s.Org("tb", "b")
	r1, r2, r3 := s.repo("a"), s.repo("b"), s.Repo(other, "b/c")
	for _, r := range []int64{r1, r2, r3} {
		s.enqueue(t, r, model.ReasonMainCommit, 1, queue.ChangeInserted)
	}
	s.enqueue(t, s.repo("pending"), model.ReasonMainCommit, 1, queue.ChangeInserted)
	for _, f := range []queue.ClaimFilter{
		{Pool: "p1", AllQueues: true, Tenants: []string{"default"}},
		{Pool: "p2", AllQueues: true, Tenants: []string{"default"}},
		{Pool: "p2", AllQueues: true, Tenants: []string{"tb"}},
	} {
		if c, err := s.q.Claim(ctx, s.f, f); err != nil || c == nil {
			t.Fatalf("claim %+v: %v %v", f, c, err)
		}
	}
	for _, mode := range []string{"fenced tx", "pool"} {
		var c queue.Counts
		var err error
		if mode == "pool" {
			c, err = s.q.ActiveCounts(ctx, nil)
		} else {
			err = leader.PoolFencer{Pool: s.ctrl}.WithFence(ctx, s.f, func(tx pgx.Tx) error {
				c, err = s.q.ActiveCounts(ctx, tx)
				return err
			})
		}
		if err != nil {
			t.Fatal(err)
		}
		if c.Total != 3 || c.ByTenant["default"] != 2 || c.ByTenant["tb"] != 1 || c.ByPool["p1"] != 1 || c.ByPool["p2"] != 2 ||
			len(c.ByTenant) != 2 || len(c.ByPool) != 2 {
			t.Errorf("%s: counts %+v", mode, c)
		}
	}
}

// branchNames returns n branch names with the prefix p, in sorted order.
func branchNames(p string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s-%03d", p, i)
	}
	return out
}

// TestEnqueueBranchBound: Spec 3.3.2 merge rules. The stored list has at
// most 100 items: a merged list of more than 100 items keeps the first 100
// items in the sorted order, so the result is the same for each order of
// the requests. The caller gives at most 100 items, each in the bounds of
// Spec 7.3.2; else the enqueue is refused before the statement.
func TestEnqueueBranchBound(t *testing.T) {
	s := setup(t)
	a, b := branchNames("a", 60), branchNames("b", 60)
	want := append(slices.Clone(a), b[:40]...)
	for _, tc := range []struct {
		name  string
		order [][]string
	}{
		{"a then b", [][]string{a, b}},
		{"b then a", [][]string{b, a}},
		{"a b a again", [][]string{a, b, a}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := s.repo("bound-" + strings.ReplaceAll(tc.name, " ", "-"))
			var id uuid.UUID
			for _, br := range tc.order {
				r, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonAPIRequest),
					Priority: 10, CheckedBranches: br})
				if err != nil {
					t.Fatal(err)
				}
				id = r.JobID
			}
			var got []string
			s.Scan(`SELECT checked_branches FROM plumbline.job WHERE id = $1`, []any{id}, &got)
			if !slices.Equal(got, want) {
				t.Errorf("checked_branches has %d items %v, want the first %d of the sorted union", len(got), got, model.MaxCheckedBranches)
			}
		})
	}

	repo := s.repo("bound-refused")
	for _, tc := range []struct {
		name     string
		branches []string
	}{
		{"101 items", branchNames("c", model.MaxCheckedBranches+1)},
		{"empty item", []string{"main", ""}},
		{"long item", []string{strings.Repeat("b", model.MaxBranchBytes+1)}},
		{"control character", []string{"a\nb"}},
	} {
		_, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonAPIRequest),
			Priority: 10, CheckedBranches: tc.branches})
		if !errors.Is(err, queue.ErrInvalid) {
			t.Errorf("%s: Enqueue = %v, want ErrInvalid", tc.name, err)
		}
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1`, repo); n != 0 {
		t.Errorf("a refused enqueue wrote %d rows", n)
	}
	r, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonAPIRequest),
		Priority: 10, CheckedBranches: branchNames("c", model.MaxCheckedBranches)})
	if err != nil || r.Change != queue.ChangeInserted {
		t.Fatalf("enqueue of 100 items: %+v, %v", r, err)
	}
}

// TestRetryMergeBranchBound: the merge of case B (Spec 3.3.8) has the bound
// of Spec 3.3.2: the first 100 items of the sorted union stay.
func TestRetryMergeBranchBound(t *testing.T) {
	s := setup(t)
	repo := s.repo("retry-bound")
	if _, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonMainCommit),
		Priority: 20, CheckedBranches: branchNames("b", 60)}); err != nil {
		t.Fatal(err)
	}
	c := s.mustClaim(t, repo)
	parked, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonScheduleCold),
		Priority: 1, CheckedBranches: branchNames("a", 60)})
	if err != nil {
		t.Fatal(err)
	}
	o := model.OutcomeInfraFailure
	follow, err := s.q.Retry(ctx, s.f, queue.RetryRequest{
		Final:  queue.Final{JobID: c.JobID, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()},
		RepoID: repo, Attempt: 1, Priority: c.Priority, Reason: c.Reason, CheckedBranches: c.CheckedBranches,
	})
	if err != nil || follow == nil || *follow != parked.JobID {
		t.Fatalf("case B: %v, %v; want %s", follow, err, parked.JobID)
	}
	var got []string
	s.Scan(`SELECT checked_branches FROM plumbline.job WHERE id = $1`, []any{parked.JobID}, &got)
	if want := append(branchNames("a", 60), branchNames("b", 40)...); !slices.Equal(got, want) {
		t.Errorf("merged follow-up has %d items %v, want the first %d of the sorted union", len(got), got, model.MaxCheckedBranches)
	}
}

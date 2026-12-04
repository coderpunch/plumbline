package queue_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

var ctx = context.Background()

// tenv is one scratch database with the queue as the roles controller (q,
// behind the fence f) and api (aq, without a fencer). Each statement runs as
// the role that runs it in production, so a missing grant fails the test.
type tenv struct {
	*queuetest.Env
	ctrl, api *pgxpool.Pool
	q, aq     *queue.PG
	f         queue.Fence
	org       int64
}

func setup(t *testing.T) *tenv {
	t.Helper()
	e := queuetest.New(t)
	ctrl := e.Pool(dbtest.RoleController)
	api := e.Pool(dbtest.RoleAPI)
	s := &tenv{
		Env: e, ctrl: ctrl, api: api,
		q:  queue.New(ctrl, leader.PoolFencer{Pool: ctrl}),
		aq: queue.New(api, nil),
	}
	s.f = e.Lease(ctrl, leader.LeaseController)
	s.org = e.Org("default", "acme")
	return s
}

// all is the filter of a pool that serves all queues of the tenant default.
var all = queue.ClaimFilter{Pool: "default", AllQueues: true, Tenants: []string{"default"}}

func (s *tenv) repo(name string) int64 { return s.Repo(s.org, "acme/"+name) }

// enqueue runs the enqueue as the role api and checks the change.
func (s *tenv) enqueue(t *testing.T, repo int64, reason model.Reason, prio int, want string) queue.EnqueueResult {
	t.Helper()
	r, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(reason), Priority: prio})
	if err != nil {
		t.Fatalf("Enqueue(%d): %v", repo, err)
	}
	if want != "" && r.Change != want {
		t.Fatalf("Enqueue(%d) = %q, want %q", repo, r.Change, want)
	}
	return r
}

func (s *tenv) claim(t *testing.T) *queue.Claimed {
	t.Helper()
	c, err := s.q.Claim(ctx, s.f, all)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	return c
}

func (s *tenv) mustClaim(t *testing.T, repo int64) *queue.Claimed {
	t.Helper()
	c := s.claim(t)
	if c == nil || c.RepoID != repo {
		t.Fatalf("claim = %+v, want repository %d", c, repo)
	}
	return c
}

func success(id uuid.UUID) queue.Final {
	return queue.Final{JobID: id, Outcome: model.OutcomeSuccess, Termination: model.TerminationSuccess}
}

func (s *tenv) finish(t *testing.T, id uuid.UUID) {
	t.Helper()
	if err := s.q.Finalize(ctx, s.f, success(id)); err != nil {
		t.Fatalf("Finalize(%s): %v", id, err)
	}
}

// pendingCount counts the pending rows of the repository.
func (s *tenv) pendingCount(repo int64) int64 {
	return s.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1 AND state = 'pending'`, repo)
}

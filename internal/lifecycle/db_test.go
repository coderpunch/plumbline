package lifecycle

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// dbHarness is a harness with the real queue on a scratch database; the
// controller writes as plumbline_controller behind the fence of a real lease.
type dbHarness struct {
	*harness
	env *queuetest.Env
	pg  *queue.PG
}

func newDBHarness(t *testing.T) (*dbHarness, *queue.Claimed) {
	t.Helper()
	env := queuetest.New(t) // skips without the tag integration or a database URL
	ctrl := env.Pool(dbtest.RoleController)
	api := env.Pool(dbtest.RoleAPI)
	pg := queue.New(ctrl, leader.PoolFencer{Pool: ctrl})
	f := env.Lease(ctrl, leader.LeaseController)
	org := env.Org("coderpunch", "coderpunch")
	repo := env.Repo(org, "coderpunch/app")
	h := newHarness(t, func(o *Options) {
		o.Queue, o.Facts, o.Resume = pg, pg, PoolResume(ctrl)
	})
	h.f = f
	if _, err := queue.New(api, nil).Enqueue(context.Background(), nil, queue.EnqueueRequest{
		RepoID: repo, Reason: string(model.ReasonMainCommit), Priority: 40,
	}); err != nil {
		t.Fatal(err)
	}
	cl, err := pg.Claim(context.Background(), f, queue.ClaimFilter{Pool: "default", AllQueues: true, Tenants: []string{"coderpunch"}})
	if err != nil || cl == nil {
		t.Fatalf("claim: %v, %v", cl, err)
	}
	return &dbHarness{harness: h, env: env, pg: pg}, cl
}

// TestDBJobLifecycle runs one job against the SQL of Spec 3.3.6 and Spec
// 3.3.7: the job_token row, starting, running, a stored chunk with
// last_alive, finishing, the ingest wait on the task table and the history
// row with the revoked job API token.
func TestDBJobLifecycle(t *testing.T) {
	h, cl := newDBHarness(t)
	h.run()
	w := h.logs.pipe(podName(cl.JobID))
	if res := h.start(cl); res != dispatch.StartOK {
		t.Fatalf("Start = %v", res)
	}
	if n := h.env.Int(`SELECT count(*) FROM plumbline.job WHERE id = $1 AND state = 'starting' AND pod_name = $2`, cl.JobID, podName(cl.JobID)); n != 1 {
		t.Fatal("the row is not starting")
	}
	if n := h.env.Int(`SELECT count(*) FROM plumbline.job_token WHERE job_id = $1 AND revoked_at IS NULL`, cl.JobID); n != 1 {
		t.Fatal("no job_token row")
	}
	h.setStatus(cl.JobID, running)
	if _, err := w.Write([]byte(stamp(time.Now(), `{"msg":"Repository started"}`))); err != nil {
		t.Fatal(err)
	}
	h.eventually("running and a chunk", func() bool {
		return h.env.Int(`SELECT count(*) FROM plumbline.job WHERE id = $1 AND state = 'running' AND node_name = $2 AND last_alive IS NOT NULL`,
			cl.JobID, testNode) == 1
	})
	// The stats upload wrote job_result, and the ingest task still waits.
	h.env.Exec(`INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported, report_present)
VALUES ($1, 1, $2, 0, true)`, cl.JobID, cl.RepoID)
	h.env.Exec(`INSERT INTO plumbline.task (executor, type, action, reason, dedup_key)
VALUES ('api', 'internal', 'ingest', 'parent-task', 'ingest:' || $1::text)`, cl.JobID.String())
	_ = w.Close()
	h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
	h.eventually("finishing", func() bool {
		return h.env.Int(`SELECT count(*) FROM plumbline.job WHERE id = $1 AND state = 'finishing' AND pod_exit_code = 0`, cl.JobID) == 1
	})
	// The ingest ends: the CLI result is there and the task is gone.
	h.env.Exec(`UPDATE plumbline.job_result SET cli_status = 'activated', cli_result = 'done' WHERE job_id = $1`, cl.JobID)
	h.env.Exec(`DELETE FROM plumbline.task`)
	h.eventually("the history row", func() bool {
		return h.env.Int(`SELECT count(*) FROM plumbline.job_history WHERE id = $1 AND outcome = 'success' AND flags = '{}'`, cl.JobID) == 1
	})
	if n := h.env.Int(`SELECT count(*) FROM plumbline.job_token WHERE job_id = $1 AND revoked_at IS NULL`, cl.JobID); n != 0 {
		t.Fatal("the job API token is not revoked")
	}
	if n := h.env.Int(`SELECT count(*) FROM plumbline.repo WHERE id = $1 AND status = 'activated'`, cl.RepoID); n != 1 {
		t.Fatal("the repository status is not the CLI status")
	}
	if n := h.env.Int(`SELECT count(*) FROM plumbline.job_log_chunk WHERE job_id = $1`, cl.JobID); n < 1 {
		t.Fatal("no stored chunk")
	}
}

// TestDBStaleEpoch (Spec 5.10.5, ADR-005): after another holder took the
// lease, a start with the old fence writes nothing and creates no object.
func TestDBStaleEpoch(t *testing.T) {
	h, cl := newDBHarness(t)
	h.env.ExpireLease(leader.LeaseController)
	ctrl := h.env.Pool(dbtest.RoleController)
	h.env.Lease(ctrl, leader.LeaseController)
	_, err := h.c.Start(context.Background(), h.f, cl, "default")
	if !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Start = %v, want ErrNotLeader", err)
	}
	if n := h.env.Int(`SELECT count(*) FROM plumbline.job_token WHERE job_id = $1`, cl.JobID); n != 0 {
		t.Fatal("a job_token row under the stale epoch")
	}
	if n := h.env.Int(`SELECT count(*) FROM plumbline.job WHERE id = $1 AND state = 'claimed'`, cl.JobID); n != 1 {
		t.Fatal("the stale start changed the row")
	}
	if h.secret(cl.JobID) != nil || h.pod(cl.JobID) != nil {
		t.Fatal("objects under a stale epoch")
	}
}

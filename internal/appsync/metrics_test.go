package appsync

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// failingQueue is *queue.PG (with its PurgeOrg) whose enqueue number
// failAt (1-based) fails after the enqueues before it in the same
// transaction ran.
type failingQueue struct {
	*queue.PG
	calls, failAt int
}

func (q *failingQueue) Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error) {
	q.calls++
	if q.calls == q.failAt {
		return queue.EnqueueResult{}, errors.New("enqueue refused")
	}
	return q.PG.Enqueue(ctx, tx, r)
}

// TestJobsEnqueuedMetric: Spec 10.4.2: plumbline_jobs_enqueued_total{role,
// reason, result} counts the enqueue results (EE-045) of the controller
// role too: App Sync moves the series of the reasons installed, unsuspend
// and (start-up enqueue) schedule-all by result; an enqueue of a fenced
// transaction that rolls back is not counted (R1-01).
func TestJobsEnqueuedMetric(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	common, err := metrics.NewCommon(prometheus.NewRegistry(), metrics.Info{Role: "controller"})
	if err != nil {
		t.Fatal(err)
	}
	get := func(reason model.Reason, result string) float64 {
		t.Helper()
		var m dto.Metric
		if err := common.JobsEnqueued.WithLabelValues(string(reason), result).Write(&m); err != nil {
			t.Fatal(err)
		}
		return m.GetCounter().GetValue()
	}
	sum := func(reason model.Reason) float64 {
		return get(reason, queue.ChangeInserted) + get(reason, queue.ChangeUpdated) + get(reason, queue.ChangeUnchanged)
	}
	syncer := func(q queue.Queue) *Syncer {
		t.Helper()
		s, err := New(Options{Config: cfg, Discoverer: ev.disc, Fencer: ev.fencer, Queue: q, Tasks: ev.tq,
			JobsEnqueued: common.JobsEnqueued, Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// One page with both repositories: the second enqueue fails, the page
	// transaction rolls back, and nothing is counted.
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"))
	if _, err := syncer(&failingQueue{PG: ev.q, failAt: 2}).Sync(ctx, ev.fence, Request{}); err == nil {
		t.Fatal("the failed enqueue must fail the sync")
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.job`); n != 0 || sum(model.ReasonInstalled) != 0 {
		t.Fatalf("rolled-back page: %d entries, installed counted %v; want 0 and 0", n, sum(model.ReasonInstalled))
	}

	s := syncer(ev.q)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	if got := get(model.ReasonInstalled, queue.ChangeInserted); got != 2 || sum(model.ReasonInstalled) != 2 {
		t.Errorf("installed: inserted %v, all results %v; want 2 and 2", got, sum(model.ReasonInstalled))
	}

	// Suspend (the pending entries are purged), then unsuspend.
	ev.disc.set(10, "acme", true, repo(1, "acme/a"), repo(2, "acme/b"))
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"))
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	if got := get(model.ReasonUnsuspend, queue.ChangeInserted); got != 2 {
		t.Errorf("unsuspend inserted %v, want 2", got)
	}

	// The start-up enqueue of sync.enqueueOnStartup enabled (Spec 4.2.7).
	cfg.Sync.OnStartup = false
	cfg.Sync.EnqueueOnStartup = "enabled"
	if err := syncer(ev.q).Startup(ctx, ev.fence, leader.Term{Startup: true}); err != nil {
		t.Fatal(err)
	}
	if got := sum(model.ReasonScheduleAll); got != 2 {
		t.Errorf("start-up enqueue: schedule-all results %v, want 2", got)
	}
}

package apirole

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// endlessTasks is a queue.Tasks with an endless supply of log-expire tasks.
type endlessTasks struct{ n atomic.Int64 }

func (q *endlessTasks) Add(context.Context, pgx.Tx, queue.NewTask) (string, bool, error) {
	return "", false, nil
}

func (q *endlessTasks) Claim(ctx context.Context, _, _ string, _ time.Duration) (*queue.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := q.n.Add(1)
	return &queue.Task{ID: strconv.FormatInt(id, 10), Action: model.TaskLogExpire, Type: model.TaskInternal,
		Attempts: 1}, nil
}

func (q *endlessTasks) Renew(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}

func (q *endlessTasks) Fail(context.Context, string, string, string, int) (bool, error) {
	return false, nil
}

func (q *endlessTasks) Complete(context.Context, string, string, string, string) error { return nil }

func (q *endlessTasks) Fenced(queue.Fence) queue.Tasks { return q }

// lazyPool is a pool that never connects: pgxpool.New opens no connection
// before the first query, and the tests here run no query.
func lazyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// TestTaskRunnerM5Actions: Spec 4.10.2, I-07, tasks.APIActionsM5. The api
// task runner has a handler for each api action of M5, package-fanout
// (Spec 7.7) and remediate-scan (Spec 4.11.3) included.
func TestTaskRunnerM5Actions(t *testing.T) {
	am, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	for _, depot := range []bool{true, false} {
		cfg := config.Defaults()
		cfg.Depot.HTTP.Enabled = depot
		d := &rolebase.Deps{Config: cfg, Log: slog.New(slog.DiscardHandler), Replica: "plumbline-api-0"}
		r, err := newTaskRunner(d, runnerParts{pool: lazyPool(t), am: am})
		if err != nil {
			t.Fatalf("depot.http.enabled %v: %v", depot, err)
		}
		if m := r.Missing(); len(m) > 0 {
			t.Errorf("depot.http.enabled %v: the api runner has no handler for %v", depot, m)
		}
	}
}

// TestTaskRunnerWorkers: Spec 10.2.3 ("Task workers in each API replica |
// 4 (initial)"). The task runner of plumbline-api runs 4 tasks at the same
// time, and not more.
func TestTaskRunnerWorkers(t *testing.T) {
	am, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	d := &rolebase.Deps{Config: config.Defaults(), Log: slog.New(slog.DiscardHandler), Replica: "plumbline-api-0"}
	r, err := newTaskRunner(d, runnerParts{pool: lazyPool(t), am: am})
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu      sync.Mutex
		running int
		peak    int
	)
	four := make(chan struct{})
	release := make(chan struct{})
	if err := r.Register(model.TaskLogExpire, tasks.HandlerFunc(func(ctx context.Context, _ tasks.Run) error {
		mu.Lock()
		running++
		peak = max(peak, running)
		if running == apiTaskWorkers {
			close(four)
		}
		mu.Unlock()
		select {
		case <-release:
		case <-ctx.Done():
		}
		mu.Lock()
		running--
		mu.Unlock()
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx, &endlessTasks{}) }()
	select {
	case <-four:
	case <-time.After(5 * time.Second):
		mu.Lock()
		got := running
		mu.Unlock()
		t.Fatalf("%d tasks run at the same time, want %d", got, apiTaskWorkers)
	}
	time.Sleep(100 * time.Millisecond) // a fifth worker would start a task now
	mu.Lock()
	got := peak
	mu.Unlock()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if apiTaskWorkers != 4 || got != 4 {
		t.Errorf("peak %d tasks at the same time (apiTaskWorkers %d), want 4", got, apiTaskWorkers)
	}
}

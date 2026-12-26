package apirole

import (
	"context"
	"log/slog"
	"slices"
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

// endlessTasks is a queue.Tasks with an endless supply of log-expire tasks
// and, with ingest, of ingest tasks, which come first.
type endlessTasks struct {
	n      atomic.Int64
	ingest bool
}

func (q *endlessTasks) Add(context.Context, pgx.Tx, queue.NewTask) (string, bool, error) {
	return "", false, nil
}

func (q *endlessTasks) Claim(ctx context.Context, _, _ string, _ time.Duration, except ...string) (*queue.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	action := model.TaskLogExpire
	if q.ingest && !slices.Contains(except, string(model.TaskIngest)) {
		action = model.TaskIngest
	}
	id := q.n.Add(1)
	return &queue.Task{ID: strconv.FormatInt(id, 10), Action: action, Type: model.TaskInternal,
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

// TestTaskRunnerIngests: Spec 4.10.3 and Spec 7.6 step 2 (ADR-040). Two of
// the workers of plumbline-api run an ingest at the same time, and the two
// others run the other tasks.
func TestTaskRunnerIngests(t *testing.T) {
	am, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	d := &rolebase.Deps{Config: config.Defaults(), Log: slog.New(slog.DiscardHandler), Replica: "plumbline-api-0"}
	r, err := newTaskRunner(d, runnerParts{pool: lazyPool(t), am: am})
	if err != nil {
		t.Fatal(err)
	}
	running := make(chan model.TaskAction, 2*apiTaskWorkers)
	for _, a := range []model.TaskAction{model.TaskIngest, model.TaskLogExpire} {
		if err := r.Register(a, tasks.HandlerFunc(func(ctx context.Context, run tasks.Run) error {
			running <- run.Task.Action
			<-ctx.Done()
			return ctx.Err()
		})); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx, &endlessTasks{ingest: true}) }()
	got := map[model.TaskAction]int{}
	for range apiTaskWorkers {
		select {
		case a := <-running:
			got[a]++
		case <-time.After(5 * time.Second):
			t.Fatalf("running %v, want %d tasks", got, apiTaskWorkers)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got[model.TaskIngest] != 2 || got[model.TaskLogExpire] != 2 {
		t.Errorf("running %v, want 2 ingests and 2 other tasks", got)
	}
}

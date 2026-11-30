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

// TestTaskRunnerWorkers: Spec 10.2.3 ("Task workers in each API replica |
// 4 (initial)"). The task runner of plumbline-api runs 4 tasks at the same
// time, and not more.
func TestTaskRunnerWorkers(t *testing.T) {
	am, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	d := &rolebase.Deps{Config: config.Defaults(), Log: slog.New(slog.DiscardHandler), Replica: "plumbline-api-0"}
	r, err := newTaskRunner(d, nil, nil, nil, nil, am)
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

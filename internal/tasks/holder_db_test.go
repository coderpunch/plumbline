package tasks

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// renewGate is a queue.Tasks whose Renew fails until open is set: the
// renewals of the first worker fail, so its lease expires while its handler
// still runs.
type renewGate struct {
	queue.Tasks
	open atomic.Bool
}

func (g *renewGate) Renew(ctx context.Context, id, holder string, lease time.Duration) (bool, error) {
	if !g.open.Load() {
		return false, errors.New("renew blocked by the test")
	}
	return g.Tasks.Renew(ctx, id, holder, lease)
}

// TestRunnerWorkersOwnHolder: Spec 3.3.10 ("Renew the lease of a long task
// ... No row: another worker took it") and Spec 4.10.3. Two workers of one
// runner (one process) have their own claimed_by value. Worker A's
// renewals fail, its lease expires and worker B of the same runner claims
// the task again; A's next renew then finds no row, and A's handler is
// cancelled with the lost-lease cause, so the task does not run twice.
func TestRunnerWorkersOwnHolder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	e := queuetest.New(t)
	gate := &renewGate{Tasks: queue.NewTasks(e.Pool(dbtest.RoleAPI), nil)}
	id, added, err := gate.Add(ctx, nil, queue.NewTask{
		Executor: model.ExecutorAPI, Type: model.TaskInternal, Action: model.TaskIngest, Reason: model.TaskReasonParentTask,
	})
	if err != nil || !added {
		t.Fatalf("Add = %q, %v, %v", id, added, err)
	}
	r, err := New(Config{Executor: model.ExecutorAPI, Holder: "pod/0123456789abcdef", Workers: 2,
		Lease: 500 * time.Millisecond, RenewEvery: 100 * time.Millisecond, Poll: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	holders := map[int]string{}
	firstCause := make(chan error, 1)
	_ = r.Register(model.TaskIngest, HandlerFunc(func(hctx context.Context, run Run) error {
		mu.Lock()
		holders[run.Task.Attempts] = run.Task.ClaimedBy
		mu.Unlock()
		if run.Task.Attempts == 1 {
			<-hctx.Done()
			firstCause <- context.Cause(hctx)
			return context.Cause(hctx)
		}
		// Worker B holds the task: A's renewals reach the table again.
		gate.open.Store(true)
		select {
		case err := <-firstCause:
			firstCause <- err
		case <-hctx.Done():
		}
		return nil
	}))
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx, gate) }()

	var cause error
	select {
	case cause = <-firstCause:
		firstCause <- cause
	case <-time.After(10 * time.Second):
		t.Fatal("the handler of worker A was not cancelled after worker B claimed the task again")
	}
	if !errors.Is(cause, errLost) {
		t.Errorf("cause of worker A's handler = %v, want errLost", cause)
	}
	mu.Lock()
	a, b := holders[1], holders[2]
	mu.Unlock()
	if a == "" || b == "" || a == b {
		t.Errorf("claimed_by of attempt 1 %q and attempt 2 %q: want two different holders", a, b)
	}
	deadline := time.Now().Add(5 * time.Second)
	for e.Int(`SELECT count(*) FROM plumbline.task_history WHERE id = $1 AND result = 'success'`, id) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("worker B did not complete the task")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v", err)
	}
}

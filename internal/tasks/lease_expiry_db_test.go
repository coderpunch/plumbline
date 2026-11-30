package tasks

import (
	"context"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// TestRunnerLeaseExpiresEachAttempt: Spec 4.10.3, "Attempts: Each claim
// adds 1" and "Final failure: After 3 failed attempts (initial), the task
// moves to task_history with result failed". A task whose worker dies (the
// lease expires without a Fail) is claimed again with attempts 2, 3, ...;
// the claim after the last attempt moves it to task_history with failed and
// does not run the handler again.
func TestRunnerLeaseExpiresEachAttempt(t *testing.T) {
	ctx := context.Background()
	e := queuetest.New(t)
	q := queue.NewTasks(e.Pool(dbtest.RoleAPI), nil)
	id, added, err := q.Add(ctx, nil, queue.NewTask{
		Executor: model.ExecutorAPI, Type: model.TaskInternal, Action: model.TaskIngest, Reason: model.TaskReasonParentTask,
	})
	if err != nil || !added {
		t.Fatalf("Add = %q, %v, %v", id, added, err)
	}
	// Three workers claim the task and die: the lease of each expires.
	for i := 1; i <= queue.TaskMaxAttempts; i++ {
		got, err := q.Claim(ctx, string(model.ExecutorAPI), "dead/0123456789abcde"+string(rune('0'+i)), time.Minute)
		if err != nil || got == nil || got.ID != id || got.Attempts != i {
			t.Fatalf("claim %d = %+v, %v", i, got, err)
		}
		e.Exec(`UPDATE plumbline.task SET lease_until = now() - interval '1 second' WHERE id = $1`, id)
	}

	results := resultsVec()
	r := newRunner(t, model.ExecutorAPI, results)
	ran := false
	_ = r.Register(model.TaskIngest, HandlerFunc(func(context.Context, Run) error {
		ran = true
		return nil
	}))
	if ok, err := r.RunOnce(ctx, q, nil); !ok || err != nil {
		t.Fatalf("RunOnce = %v, %v", ok, err)
	}
	if ran {
		t.Error("the handler ran a fourth attempt")
	}
	var result, errText string
	var attempts int
	e.Scan(`SELECT result, error, attempts FROM plumbline.task_history WHERE id = $1`, []any{id}, &result, &errText, &attempts)
	if result != string(model.TaskFailed) || errText == "" || attempts != queue.TaskMaxAttempts+1 {
		t.Fatalf("task_history %s %q %d", result, errText, attempts)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.task WHERE id = $1`, id); n != 0 {
		t.Fatal("the task is still in the queue")
	}
	if got := counter(t, results, string(model.TaskInternal), string(model.TaskIngest), string(model.TaskFailed)); got != 1 {
		t.Errorf("plumbline_tasks_total{type=internal,action=ingest,result=failed} = %v, want 1", got)
	}
}

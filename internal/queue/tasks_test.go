package queue_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// taskQueues are the task queues of both roles: the controller behind the
// fence (Spec 4.10.3, U-19), the api without a lease (ADR-005).
func taskQueues(s *tenv) []struct {
	name     string
	tasks    queue.Tasks
	executor model.TaskExecutor
} {
	return []struct {
		name     string
		tasks    queue.Tasks
		executor model.TaskExecutor
	}{
		{"controller", queue.NewTasks(s.ctrl, leader.PoolFencer{Pool: s.ctrl}).Fenced(s.f), model.ExecutorController},
		{"api", queue.NewTasks(s.api, nil), model.ExecutorAPI},
	}
}

// TestTasks: add with the dedup key, claim order, renew, the failure with
// back-off, the final failure and the complete with its guard (Spec 3.3.10,
// Spec 4.10.3, EE-048). Each role runs its own tasks.
func TestTasks(t *testing.T) {
	s := setup(t)
	for _, tq := range taskQueues(s) {
		t.Run(tq.name, func(t *testing.T) {
			q := tq.tasks
			low := queue.NewTask{Executor: tq.executor, Type: model.TaskInternal, Action: model.TaskRetention,
				Reason: model.TaskReasonCron, Priority: 10, DedupKey: "low-" + tq.name}
			high := low
			high.Priority, high.DedupKey, high.Payload = 80, "high-"+tq.name, json.RawMessage(`{"installationId": 7}`)
			lowID, added, err := q.Add(ctx, nil, low)
			if err != nil || !added || lowID == "" {
				t.Fatalf("Add = %q, %v, %v", lowID, added, err)
			}
			dup := low
			dup.Priority = 99
			if id, added, err := q.Add(ctx, nil, dup); err != nil || added || id != lowID {
				t.Fatalf("Add of a duplicate = %q, %v, %v; want the pending task %q", id, added, err, lowID)
			}
			highID, _, err := q.Add(ctx, nil, high)
			if err != nil {
				t.Fatal(err)
			}

			c, err := q.Claim(ctx, string(tq.executor), "worker-1", time.Minute)
			if err != nil || c == nil || c.ID != highID {
				t.Fatalf("first claim = %+v, %v; want the high priority task", c, err)
			}
			if c.State != model.TaskRunning || c.Attempts != 1 || c.ClaimedBy != "worker-1" || c.Priority != 80 ||
				string(c.Payload) != `{"installationId": 7}` || c.DedupKey != high.DedupKey || c.LeaseUntil.IsZero() {
				t.Fatalf("claimed task %+v", c)
			}
			if ok, err := q.Renew(ctx, c.ID, "worker-1", time.Minute); err != nil || !ok {
				t.Fatalf("Renew = %v, %v", ok, err)
			}
			if ok, err := q.Renew(ctx, c.ID, "worker-2", time.Minute); err != nil || ok {
				t.Fatalf("Renew by another worker = %v, %v", ok, err)
			}
			// A failure below the maximum: back to pending with 30 s x 2^0.
			final, err := q.Fail(ctx, c.ID, "worker-1", "boom", 2)
			if err != nil || final {
				t.Fatalf("Fail = %v, %v", final, err)
			}
			var (
				state, lastErr string
				nb             time.Time
			)
			s.Scan(`SELECT state, last_error, not_before FROM plumbline.task WHERE id = $1`, []any{c.ID}, &state, &lastErr, &nb)
			if state != "pending" || lastErr != "boom" || nb.Before(time.Now().Add(25*time.Second)) || nb.After(time.Now().Add(35*time.Second)) {
				t.Fatalf("failed task %s %s %s", state, lastErr, nb)
			}
			// The other task is next; then the failed one after its not_before.
			c2, err := q.Claim(ctx, string(tq.executor), "worker-2", time.Minute)
			if err != nil || c2 == nil || c2.ID != lowID {
				t.Fatalf("second claim = %+v, %v", c2, err)
			}
			if err := q.Complete(ctx, c2.ID, "worker-1", string(model.TaskSuccess), ""); !errors.Is(err, queue.ErrTaskNotHeld) {
				t.Fatalf("Complete by another worker = %v", err)
			}
			if err := q.Complete(ctx, c2.ID, "worker-2", "bogus", ""); !errors.Is(err, queue.ErrInvalid) {
				t.Fatalf("Complete with a bad result = %v", err)
			}
			if err := q.Complete(ctx, c2.ID, "worker-2", string(model.TaskSuccess), ""); err != nil {
				t.Fatal(err)
			}
			s.Exec(`UPDATE plumbline.task SET not_before = now() WHERE id = $1`, c.ID)
			c3, err := q.Claim(ctx, string(tq.executor), "worker-3", time.Minute)
			if err != nil || c3 == nil || c3.ID != c.ID || c3.Attempts != 2 || c3.LastError != "boom" {
				t.Fatalf("third claim = %+v, %v", c3, err)
			}
			// At the maximum: the task completes with failed.
			final, err = q.Fail(ctx, c3.ID, "worker-3", "boom again", 2)
			if err != nil || !final {
				t.Fatalf("final Fail = %v, %v", final, err)
			}
			var result, hErr string
			var attempts int
			s.Scan(`SELECT result, error, attempts FROM plumbline.task_history WHERE id = $1`, []any{c.ID}, &result, &hErr, &attempts)
			if result != "failed" || hErr != "boom again" || attempts != 2 {
				t.Fatalf("history %s %s %d", result, hErr, attempts)
			}
			if _, err := q.Fail(ctx, c3.ID, "worker-3", "x", 2); !errors.Is(err, queue.ErrTaskNotHeld) {
				t.Fatalf("Fail of a completed task = %v", err)
			}
			if c, err := q.Claim(ctx, string(tq.executor), "worker-1", time.Minute); err != nil || c != nil {
				t.Fatalf("claim of an empty queue = %+v, %v", c, err)
			}
		})
	}
}

// TestTaskClaimExcept: a claim takes no task of an action in except, neither
// a pending one nor one whose lease expired (Spec 3.3.10, ADR-040).
func TestTaskClaimExcept(t *testing.T) {
	s := setup(t)
	q := queue.NewTasks(s.api, nil)
	ids := map[model.TaskAction]string{}
	for a, prio := range map[model.TaskAction]int{model.TaskIngest: 90, model.TaskPurge: 10} {
		id, _, err := q.Add(ctx, nil, queue.NewTask{Executor: model.ExecutorAPI, Type: model.TaskInternal, Action: a,
			Reason: model.TaskReasonCron, Priority: prio})
		if err != nil {
			t.Fatal(err)
		}
		ids[a] = id
	}
	claim := func(want model.TaskAction, except ...string) {
		t.Helper()
		c, err := q.Claim(ctx, "api", "w", time.Minute, except...)
		if err != nil || (c == nil) != (want == "") || c != nil && c.ID != ids[want] {
			t.Fatalf("claim except %v = %+v, %v, want %q", except, c, err, want)
		}
	}
	claim("", string(model.TaskIngest), string(model.TaskPurge))
	claim(model.TaskPurge, string(model.TaskIngest))
	claim("", string(model.TaskIngest))
	claim(model.TaskIngest)
	s.Exec(`UPDATE plumbline.task SET lease_until = now() - interval '1 second' WHERE id = $1`, ids[model.TaskIngest])
	claim("", string(model.TaskIngest))
	claim(model.TaskIngest, string(model.TaskPurge))
}

// TestTaskLeaseExpiry: a task whose lease expired is claimable again, and
// the first holder can no longer renew or complete it (Spec 3.3.10).
func TestTaskLeaseExpiry(t *testing.T) {
	s := setup(t)
	q := queue.NewTasks(s.api, nil)
	id, _, err := q.Add(ctx, nil, queue.NewTask{Executor: model.ExecutorAPI, Type: model.TaskInternal,
		Action: model.TaskLogExpire, Reason: model.TaskReasonCron})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := q.Claim(ctx, "api", "w1", time.Minute); err != nil || c == nil {
		t.Fatalf("claim %v %v", c, err)
	}
	if c, err := q.Claim(ctx, "api", "w2", time.Minute); err != nil || c != nil {
		t.Fatalf("claim of a leased task = %+v, %v", c, err)
	}
	s.Exec(`UPDATE plumbline.task SET lease_until = now() - interval '1 second' WHERE id = $1`, id)
	c, err := q.Claim(ctx, "api", "w2", time.Minute)
	if err != nil || c == nil || c.ClaimedBy != "w2" || c.Attempts != 2 {
		t.Fatalf("claim after expiry = %+v, %v", c, err)
	}
	if ok, _ := q.Renew(ctx, id, "w1", time.Minute); ok {
		t.Error("the first holder renewed a task that another worker took")
	}
	if err := q.Complete(ctx, id, "w1", "success", ""); !errors.Is(err, queue.ErrTaskNotHeld) {
		t.Errorf("Complete by the first holder = %v", err)
	}
}

// TestTaskFailWithWaitingDuplicate: if a new task with the same dedup_key
// waits, the failure statement violates task_dedup; the worker completes
// its task with failed and the pending task does the work (Spec 3.3.10).
func TestTaskFailWithWaitingDuplicate(t *testing.T) {
	s := setup(t)
	q := queue.NewTasks(s.ctrl, leader.PoolFencer{Pool: s.ctrl}).Fenced(s.f)
	n := queue.NewTask{Executor: model.ExecutorController, Type: model.TaskInternal, Action: model.TaskAppSync,
		Reason: model.TaskReasonCron, Priority: 80, DedupKey: "app-sync:all"}
	first, _, err := q.Add(ctx, nil, n)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := q.Claim(ctx, "controller", "w1", time.Minute); err != nil || c == nil || c.ID != first {
		t.Fatalf("claim %+v %v", c, err)
	}
	second, added, err := q.Add(ctx, nil, n)
	if err != nil || !added || second == first {
		t.Fatalf("Add while the first runs = %q, %v, %v; want a new pending task", second, added, err)
	}
	final, err := q.Fail(ctx, first, "w1", "timeout", 3)
	if err != nil || !final {
		t.Fatalf("Fail = %v, %v; want final", final, err)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.task_history WHERE id = $1 AND result = 'failed'`, first); n != 1 {
		t.Error("the first task is not in history")
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.task WHERE id = $1 AND state = 'pending'`, second); n != 1 {
		t.Error("the waiting task is gone")
	}
}

// TestTasksFence: the controller task calls fail behind a stale fence
// (Spec 4.10.3: "The claim and the result write check the leader epoch").
func TestTasksFence(t *testing.T) {
	s := setup(t)
	base := queue.NewTasks(s.ctrl, leader.PoolFencer{Pool: s.ctrl})
	if _, _, err := base.Add(ctx, nil, queue.NewTask{Executor: model.ExecutorController, Type: model.TaskInternal,
		Action: model.TaskRetention, Reason: model.TaskReasonCron}); err != nil {
		t.Fatal(err)
	}
	stale := s.f
	stale.Epoch++
	if _, err := base.Fenced(stale).Claim(ctx, "controller", "w", time.Minute); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("claim behind a stale fence = %v", err)
	}
	if _, err := queue.NewTasks(s.ctrl, nil).Fenced(s.f).Claim(ctx, "controller", "w", time.Minute); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("fenced claim without a fencer = %v", err)
	}
	if _, _, err := base.Add(ctx, nil, queue.NewTask{Executor: "bogus", Type: model.TaskInternal, Action: model.TaskRetention, Reason: "cron"}); !errors.Is(err, queue.ErrInvalid) {
		t.Errorf("bad executor = %v", err)
	}
	if _, _, err := base.Add(ctx, nil, queue.NewTask{Executor: "controller", Type: model.TaskInternal, Action: model.TaskRetention,
		Reason: "cron", Payload: json.RawMessage(`[1]`)}); !errors.Is(err, queue.ErrInvalid) {
		t.Errorf("payload that is not an object = %v", err)
	}
}

// TestTaskClaimWithNewerColumn: a later expand migration adds a nullable
// column to plumbline.task. The binary of the release before must still
// claim tasks and read the right fields (Spec 3.7.3, Spec 3.7.4 "New
// column: Nullable, or with a constant default. The old binary does not
// write it.", Spec 3.7.5).
func TestTaskClaimWithNewerColumn(t *testing.T) {
	s := setup(t)
	s.Exec(`ALTER TABLE plumbline.task ADD COLUMN note text`)
	q := queue.NewTasks(s.api, nil)
	n := queue.NewTask{Executor: model.ExecutorAPI, Type: model.TaskInternal, Action: model.TaskLogExpire,
		Reason: model.TaskReasonCron, Priority: 42, DedupKey: "log-expire:new-column",
		Payload: json.RawMessage(`{"k": 1}`)}
	id, added, err := q.Add(ctx, nil, n)
	if err != nil || !added {
		t.Fatalf("Add = %q, %v, %v", id, added, err)
	}
	c, err := q.Claim(ctx, "api", "w1", time.Minute)
	if err != nil || c == nil {
		t.Fatalf("Claim on a schema with a newer task column = %+v, %v", c, err)
	}
	if c.ID != id || c.Action != model.TaskLogExpire || c.Priority != 42 || c.DedupKey != n.DedupKey ||
		c.ClaimedBy != "w1" || c.Attempts != 1 || c.State != model.TaskRunning || c.LeaseUntil.IsZero() ||
		string(c.Payload) != `{"k": 1}` {
		t.Fatalf("claimed task = %+v", c)
	}
	if err := q.Complete(ctx, id, "w1", "success", ""); err != nil {
		t.Fatalf("Complete on a schema with a newer task column = %v", err)
	}
}

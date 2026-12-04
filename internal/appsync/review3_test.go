package appsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// errInjected is a database error of a write (a statement timeout or a
// connection reset).
var errInjected = errors.New("injected: canceling statement due to statement timeout")

// faultTx is a pgx.Tx whose Exec of the statement sql fails with err.
type faultTx struct {
	pgx.Tx
	sql string
	err error
}

func (t faultTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == t.sql {
		return pgconn.CommandTag{}, t.err
	}
	return t.Tx.Exec(ctx, sql, args...)
}

// faultFencer gives each fenced transaction a faultTx.
type faultFencer struct {
	inner leader.Fencer
	sql   string
	err   error
}

func (f faultFencer) WithFence(ctx context.Context, fe leader.Fence, fn func(pgx.Tx) error) error {
	return f.inner.WithFence(ctx, fe, func(tx pgx.Tx) error { return fn(faultTx{tx, f.sql, f.err}) })
}

// faultTasks fails the insert of the start-up retry task with err.
type faultTasks struct {
	queue.Tasks
	err error
}

func (t faultTasks) Add(ctx context.Context, tx pgx.Tx, n queue.NewTask) (string, bool, error) {
	if n.Action == model.TaskAppSync && n.Reason == model.TaskReasonStartup {
		return "", false, t.err
	}
	return t.Tasks.Add(ctx, tx, n)
}

// faultQueue (*queue.PG with its PurgeOrg) fails each enqueue of the
// reason schedule-all with err.
type faultQueue struct {
	*queue.PG
	err error
}

func (q faultQueue) Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error) {
	if r.Reason == string(model.ReasonScheduleAll) {
		return queue.EnqueueResult{}, q.err
	}
	return q.PG.Enqueue(ctx, tx, r)
}

// TestStartupWriteFailures: Spec 4.2.7 ("If the start-up App Sync fails,
// the leader logs the error and continues with step E. The task retries
// later.") and Spec 3.4.6 (the start-up tasks run only at the first lease
// take of the process). A database error in the success row of the
// start-up App Sync, in the insert of the retry task or in a batch of the
// start-up enqueue does not end the term: step E still runs. Only a lost
// fence (leader.ErrNotLeader) ends the term.
func TestStartupWriteFailures(t *testing.T) {
	cases := []struct {
		name     string
		write    string // success-row, retry-task or step-e
		listFail bool   // the start-up App Sync fails
		wantAll  int64  // schedule-all entries after Startup
	}{
		{name: "success row", write: "success-row", wantAll: 2},
		{name: "retry task", write: "retry-task", listFail: true, wantAll: 2},
		{name: "step E batch", write: "step-e", wantAll: 0},
	}
	for _, tc := range cases {
		for _, notLeader := range []bool{false, true} {
			name := tc.name
			injected := errInjected
			if notLeader {
				name += " lost fence"
				injected = leader.ErrNotLeader
			}
			t.Run(name, func(t *testing.T) {
				ev := newEnv(t)
				cfg := baseConfig()
				ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"))
				// The repositories are known, so the start-up App Sync
				// enqueues no new repository.
				if _, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{}); err != nil {
					t.Fatal(err)
				}
				ev.e.Exec(`DELETE FROM plumbline.job`)
				if tc.listFail {
					ev.disc.failList = errors.New("down")
				}
				cfg.Sync.OnStartup = true
				cfg.Sync.EnqueueOnStartup = "enabled"
				o := Options{Config: cfg, Discoverer: ev.disc, Fencer: ev.fencer, Queue: ev.q, Tasks: ev.tq,
					Log: slog.New(slog.DiscardHandler)}
				switch tc.write {
				case "success-row":
					o.Fencer = faultFencer{inner: ev.fencer, sql: startupHistorySQL, err: injected}
				case "retry-task":
					o.Tasks = faultTasks{Tasks: ev.tq, err: injected}
				case "step-e":
					o.Queue = faultQueue{PG: ev.q, err: injected}
				}
				s, err := New(o)
				if err != nil {
					t.Fatal(err)
				}
				err = s.Startup(ctx, ev.fence, leader.Term{Startup: true})
				if notLeader {
					if !errors.Is(err, leader.ErrNotLeader) {
						t.Fatalf("a lost fence must end the term: got %v", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("a failed write that is not a lost fence must not end the term: %v", err)
				}
				if n := ev.e.Int(`SELECT count(*) FROM plumbline.job WHERE reason = 'schedule-all' AND state = 'pending'`); n != tc.wantAll {
					t.Errorf("step E: %d schedule-all entries, want %d", n, tc.wantAll)
				}
			})
		}
	}
}

// TestKnownInstallationWithoutRepos: Spec 4.2.4. An installation that
// Plumbline knows is not new after one complete repository list, also when
// the list had no repository ("All repositories" on an account without a
// repository). Its first repository gets repositories-added (60) from a
// webhook sync and repositories-added-sync (60) from a periodic sync, not
// installed (50). A sync that ends before the complete list (a failed
// page) keeps the installation new.
func TestKnownInstallationWithoutRepos(t *testing.T) {
	cases := []struct {
		name string
		req  func() Request
		want string
	}{
		{name: "webhook sync", req: func() Request { return Request{Installations: []int64{10}, FromWebhook: true} },
			want: "map[acme/first:repositories-added:60]"},
		{name: "periodic sync", req: func() Request {
			fire := time.Now().UTC().Truncate(time.Minute)
			return Request{FireAt: &fire}
		}, want: "map[acme/first:repositories-added-sync:60]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := newEnv(t)
			s := ev.syncer(baseConfig())
			ev.disc.set(10, "acme", false) // no repository
			for range 2 {
				if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
					t.Fatal(err)
				}
			}
			ev.disc.set(10, "acme", false, repo(1, "acme/first"))
			if _, err := s.Sync(ctx, ev.fence, tc.req()); err != nil {
				t.Fatal(err)
			}
			if j := fmt.Sprint(ev.jobs()); j != tc.want {
				t.Errorf("first repository: %s, want %s", j, tc.want)
			}
		})
	}

	t.Run("failed list stays new", func(t *testing.T) {
		ev := newEnv(t)
		s := ev.syncer(baseConfig())
		ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "acme/c"))
		ev.disc.failPage[10] = 2 // page 1 (acme/a, acme/b) is written, page 2 fails
		if _, err := s.Sync(ctx, ev.fence, Request{}); err == nil {
			t.Fatal("no error for a failed page")
		}
		ev.e.Exec(`DELETE FROM plumbline.job`)
		delete(ev.disc.failPage, 10)
		if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
			t.Fatal(err)
		}
		if j := fmt.Sprint(ev.jobs()); j != "map[acme/c:installed:50]" {
			t.Errorf("after the failed list: %s, want acme/c:installed:50", j)
		}
	})
}

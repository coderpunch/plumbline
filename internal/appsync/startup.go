package appsync

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// Startup runs steps D and E of the start-up order of Spec 4.2.7 after
// step C (the declared objects): the start-up App Sync if sync.onStartup is
// true, then the start-up enqueue of sync.enqueueOnStartup. Both run only
// when term.Startup is true: the first lease take of the process, when no
// other holder's lease ended less than one TTL before the take (Spec 3.4.6,
// EE-016, EE-019).
//
// If the start-up App Sync fails, Startup logs the error and continues with
// step E; an app-sync task with the reason startup retries the sync later
// (Spec 4.10.3). Only a lost fence (leader.ErrNotLeader) ends the term
// (Spec 3.4.3): Startup returns an error for nothing else, because the
// start-up tasks run only at the first lease take of the process (Spec
// 3.4.6), and a term that ends for another error would lose step E for
// the life of the process.
//
// Design choice: Spec 4.2.7 gives no rule for a failed write of the
// start-up tasks other than the start-up App Sync. A failed success row
// (recordStartup) or a failed insert of the retry task is logged, and step
// E runs. A failed batch of step E is logged and the leader goes on with
// step F: the entries of the batches before it stay, and the schedulers of
// Spec 4.4 select the other repositories later.
func (s *Syncer) Startup(ctx context.Context, f leader.Fence, term leader.Term) error {
	if !term.Startup {
		return nil
	}
	cfg := s.o.Config
	if cfg.Sync.OnStartup {
		if err := s.startupSync(ctx, f); err != nil {
			return err
		}
	}
	if cfg.Sync.EnqueueOnStartup != "enabled" {
		return nil
	}
	// enabled: each enabled repository with reason schedule-all and the
	// spread of Spec 4.4.5, in fenced transactions of scheduler.BatchSize
	// repositories (Spec 3.4.3, Spec 4.4.5 step 3).
	var res Result
	run := &syncRun{s: s, ctx: ctx, f: f, req: Request{}, res: &res, log: s.o.Log}
	if err := run.enqueueAll(nil, model.ReasonScheduleAll); err != nil {
		if errors.Is(err, leader.ErrNotLeader) {
			return err
		}
		s.o.Log.Error("appsync: start-up enqueue failed; the leader goes on", "error", err, "enqueued", res.Enqueued)
		return nil
	}
	s.o.Log.Info("appsync: start-up enqueue of each enabled repository", "enqueued", res.Enqueued)
	return nil
}

// startupSync is step D of Spec 4.2.7. It returns an error only for a lost
// fence.
func (s *Syncer) startupSync(ctx context.Context, f leader.Fence) error {
	start := s.o.Now()
	_, err := s.Sync(ctx, f, Request{Startup: true})
	if err == nil {
		// The end of this App Sync for a later leader (recordStartup).
		err := s.o.Fencer.WithFence(ctx, f, func(tx pgx.Tx) error { return recordStartup(ctx, tx, start) })
		if err != nil {
			if errors.Is(err, leader.ErrNotLeader) {
				return err
			}
			s.o.Log.Error("appsync: write of the start-up sync success failed", "error", err)
		}
		return nil
	}
	if errors.Is(err, leader.ErrNotLeader) {
		return err
	}
	s.o.Log.Error("appsync: start-up sync failed; a task retries it", "error", err)
	n := tasks.AppSync(model.TaskReasonStartup, tasks.AppSyncPayload{Startup: true}, nil)
	err = s.o.Fencer.WithFence(ctx, f, func(tx pgx.Tx) error {
		_, _, err := s.o.Tasks.Add(ctx, tx, n)
		return err
	})
	if err != nil {
		if errors.Is(err, leader.ErrNotLeader) {
			return err
		}
		// The periodic App Sync of Spec 4.2.5 runs the sync later.
		s.o.Log.Error("appsync: insert of the start-up retry task failed", "error", err)
	}
	return nil
}

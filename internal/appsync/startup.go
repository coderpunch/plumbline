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
// (Spec 4.10.3). It returns an error only for a failed fence or a failed
// step E.
func (s *Syncer) Startup(ctx context.Context, f leader.Fence, term leader.Term) error {
	if !term.Startup {
		return nil
	}
	cfg := s.o.Config
	if cfg.Sync.OnStartup {
		start := s.o.Now()
		_, err := s.Sync(ctx, f, Request{Startup: true})
		if err == nil {
			// The end of this App Sync for a later leader (recordStartup).
			if err := s.o.Fencer.WithFence(ctx, f, func(tx pgx.Tx) error { return recordStartup(ctx, tx, start) }); err != nil {
				return err
			}
		}
		if err != nil {
			if errors.Is(err, leader.ErrNotLeader) {
				return err
			}
			s.o.Log.Error("appsync: start-up sync failed; a task retries it", "err", err)
			n := tasks.AppSync(model.TaskReasonStartup, tasks.AppSyncPayload{Startup: true}, nil)
			if err := s.o.Fencer.WithFence(ctx, f, func(tx pgx.Tx) error {
				_, _, err := s.o.Tasks.Add(ctx, tx, n)
				return err
			}); err != nil {
				return err
			}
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
		return err
	}
	s.o.Log.Info("appsync: start-up enqueue of each enabled repository", "enqueued", res.Enqueued)
	return nil
}

// Package repair is the handler of the controller task rollup-repair
// (Spec 3.6.4, Spec 4.10.2, Spec 7.6 "LibYears"): it recomputes the
// aggregate of each organization from the checked columns, in one fenced
// transaction for each organization. It parses no job data (ADR-013).
//
// Design choice: the handler is a package of its own, because the package
// queue (the finalize of Spec 3.3.7) imports the package aggregate, and
// the package tasks imports queue.
package repair

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/report/aggregate"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// Handler implements tasks.Handler for the action rollup-repair. The pool
// logs in as plumbline_controller (Spec 3.2.12).
type Handler struct {
	Pool  aggregate.Querier
	Fence leader.Fencer
}

// errNoFence: the runner gives every controller task the fence of the term
// (Spec 4.10.3); a run without it is a wiring error.
var errNoFence = errors.New("repair: the task rollup-repair runs only with the fence of the controller term")

// Handle recomputes each org row in its own fenced transaction (Spec 7.6:
// "in one fenced transaction for each organization"). A failed fence ends
// the term (leader.ErrNotLeader) at once; another error fails the attempt,
// and the task retries.
//
// Design choice: an organization whose recompute fails does not stop the
// repair of the organizations after it; the attempt fails at the end with
// the joined errors.
func (h Handler) Handle(ctx context.Context, r tasks.Run) error {
	if r.Fence == nil {
		return tasks.Permanent(errNoFence)
	}
	ids, err := aggregate.OrgIDs(ctx, h.Pool)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		err := h.Fence.WithFence(ctx, *r.Fence, func(tx pgx.Tx) error {
			return aggregate.RecomputeOrg(ctx, tx, id)
		})
		if errors.Is(err, leader.ErrNotLeader) {
			return err
		}
		if err != nil {
			errs = append(errs, err)
		}
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
	}
	return errors.Join(errs...)
}

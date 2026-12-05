package tasks

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/queue"
)

// PurgeActor is the requested_by value of a purge without a requestedBy in
// its payload. (Design choice.)
const PurgeActor = "system:purge"

// TxBeginner opens the transaction of the purge; *pgxpool.Pool implements it.
type TxBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// PurgeHandler runs the purge task in plumbline-api (Spec 4.7.6, EE-049,
// U-17): it moves the pending entries of removed, disabled or suspended
// repositories into job_history with outcome purged. It never stops an
// active job.
type PurgeHandler struct {
	Queue queue.Queue
	// DB opens the purge transaction; it is required with Done.
	DB TxBeginner
	// Done writes the jobs.purge audit row of Spec 8.3 with the number of
	// moved entries inside the purge transaction (Spec 8.3, Spec 4.7.6):
	// its error rolls the purge back, and the task gets a retry. nil runs the
	// purge in its own transaction without a row (M2 behaviour).
	Done func(ctx context.Context, tx pgx.Tx, p PurgePayload, deleted int64) error
	// Failed writes the jobs.purge row with the result failed at the final
	// failure of the task, in its own transaction (Spec 8.3: "The task
	// writes a failed row only at its final failure"). The runner calls it
	// through FinalFailure once the task moved to task_history with failed,
	// also after a last attempt whose lease expired. nil writes no row.
	Failed func(ctx context.Context, db TxBeginner, p PurgePayload) error
}

// errPurgeNoDB is the wiring error of a Done hook without a DB.
var errPurgeNoDB = errors.New("purge: Done needs DB")

// Handle implements Handler.
func (h PurgeHandler) Handle(ctx context.Context, r Run) error {
	var p PurgePayload
	if err := Decode(r.Task.Payload, &p); err != nil {
		return Permanent(err)
	}
	actor := p.RequestedBy
	if actor == "" {
		actor = PurgeActor
	}
	if h.Done == nil {
		_, err := h.Queue.PurgePending(ctx, actor)
		return err
	}
	if h.DB == nil {
		return Permanent(errPurgeNoDB)
	}
	tctx, cancel := context.WithTimeout(ctx, queue.WriteTimeout)
	defer cancel()
	return pgx.BeginFunc(tctx, h.DB, func(tx pgx.Tx) error {
		n, err := h.Queue.PurgePendingTx(tctx, tx, actor)
		if err != nil {
			return err
		}
		return h.Done(tctx, tx, p, n)
	})
}

// FinalFailure implements FinalFailer: the runner calls it once the purge
// task moved to task_history with failed (Spec 4.10.3), and it writes the
// jobs.purge row failed of the requester (Spec 8.3: "The task writes a
// `failed` row only at its final failure"). This covers the last failed
// attempt and the claim after a last attempt whose lease expired.
//
// Design choice: a payload that does not decode names no requester, so it
// gets no row (the API writes the payload itself; the runner logs the
// Permanent error). A handler without Failed or DB writes no row.
func (h PurgeHandler) FinalFailure(ctx context.Context, r Run) error {
	if h.Failed == nil || h.DB == nil || r.Task == nil {
		return nil
	}
	var p PurgePayload
	if err := Decode(r.Task.Payload, &p); err != nil {
		return nil
	}
	return h.Failed(ctx, h.DB, p)
}

// purgeAuditSQL writes the one jobs.purge row of the purge task (Spec 8.3):
// the actor of the request from the payload with its actor kind
// (purgeActor), target NULL.
const purgeAuditSQL = `INSERT INTO plumbline.audit_log (actor, actor_kind, action, target, result, details)
VALUES ($1, $2, 'jobs.purge', NULL, $3, $4::jsonb)`

// purgeActor returns the audit actor and actor_kind of the payload.
//
// Design choice: the payload stores only requestedBy (PurgePayload), so the
// actor kind follows from the actor form of a REST caller in Spec 8.3 (the
// purge operation has only REST callers); an actorKind in the payload wins.
// Any other actor, and a payload without a requester (the actor
// system:purge), get the actor kind system (Spec 3.2).
func purgeActor(p PurgePayload) (actor, kind string) {
	actor, kind = p.RequestedBy, p.ActorKind
	if actor == "" {
		actor = PurgeActor
	}
	switch {
	case kind != "":
	case actor == "server-secret":
		kind = "server-secret"
	case strings.HasPrefix(actor, "api-key:"):
		kind = "api-key"
	case strings.HasPrefix(actor, "github:"):
		kind = "github"
	default:
		kind = "system"
	}
	return actor, kind
}

// AuditPurgeDone is the Done hook of the api role (Spec 8.3, Spec 4.7.6):
// the audit row jobs.purge with the result ok and details {"deleted": n},
// in the transaction that moves the entries. A request that merged into the
// waiting task has no own row (Spec 7.3.2).
func AuditPurgeDone(ctx context.Context, tx pgx.Tx, p PurgePayload, deleted int64) error {
	actor, kind := purgeActor(p)
	_, err := tx.Exec(ctx, purgeAuditSQL, actor, kind, "ok", fmt.Sprintf(`{"deleted": %d}`, deleted))
	return err
}

// AuditPurgeFailed is the Failed hook of the api role (Spec 8.3): the row
// jobs.purge with the result failed at the final failure of the task.
//
// Design choice: details is {}: no entry moved (the purge transaction
// rolled back), and a task has no answer, so no code (Spec 8.3: code only
// when the answer has a plumblineCode).
func AuditPurgeFailed(ctx context.Context, db TxBeginner, p PurgePayload) error {
	actor, kind := purgeActor(p)
	ctx, cancel := context.WithTimeout(ctx, queue.WriteTimeout)
	defer cancel()
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, purgeAuditSQL, actor, kind, "failed", "{}")
		return err
	})
}

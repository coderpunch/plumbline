package queue

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/events"
)

// SetFinalizeBackoff shortens the finalize back-off for tests.
func (q *PG) SetFinalizeBackoff(d time.Duration) { q.finalizeBackoff = d }

// FencedCall runs fn as the fenced calls of the queue do, with the call
// timeout d.
func (q *PG) FencedCall(ctx context.Context, d time.Duration, f Fence, fn func(context.Context, pgx.Tx) error) error {
	return q.fenced(ctx, d, f, fn)
}

// TxCall runs fn as the calls without a fence do, with the call timeout d.
func TxCall(ctx context.Context, pool *pgxpool.Pool, d time.Duration, fn func(context.Context, pgx.Tx) error) error {
	return inTx(ctx, pool, d, fn)
}

// SetListenTimings sets the reopen interval and the first back-off of the
// LISTEN connections that start from now on, and returns the restore.
func SetListenTimings(recycle, backoff time.Duration) (restore func()) {
	listeners.mu.Lock()
	defer listeners.mu.Unlock()
	r, b := listeners.recycle, listeners.backoff
	listeners.recycle, listeners.backoff = recycle, backoff
	return func() {
		listeners.mu.Lock()
		defer listeners.mu.Unlock()
		listeners.recycle, listeners.backoff = r, b
	}
}

// HistoryEventBatch is the number of job.finished events of one statement
// of the history inserts.
const HistoryEventBatch = historyEventBatch

// WriteFinishedEvent writes the job.finished event d of the job jobID of the
// repository repoID in tx, as the history inserts write their events.
func (q *PG) WriteFinishedEvent(ctx context.Context, tx pgx.Tx, repoID int64, jobID uuid.UUID, d events.JobFinished) error {
	var f finishedEvents
	if err := f.add(repoID, jobID, d); err != nil {
		return err
	}
	return q.writeFinished(ctx, tx, f)
}

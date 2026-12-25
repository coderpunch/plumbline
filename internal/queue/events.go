package queue

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/model"
)

// The typed events of the queue (Spec 7.9 "Writers of the outbox"): the
// queue writes job.queued, job.started, job.finished and
// repo.status_changed in the transaction of the state change. With a nil
// outbox (no sink takes typed events) the queue runs the statements of
// Spec 3.3 unchanged and writes no row.

// queuedSQL reads the data of job.queued after the upsert of Spec 3.3.2 in
// the same transaction ($1 job ID): the merged reason, priority and
// not_before, and the effective queue of the repository.
//
// Design choice: the upsert stays verbatim; this read runs only when a sink
// takes typed events. The row is locked by the upsert, so the values are
// the values of the commit.
const queuedSQL = `SELECT j.reason, j.priority, j.not_before, q.queue_name
  FROM plumbline.job j
  LEFT JOIN plumbline.repo_effective_queue q ON q.repo_id = j.repo_id
 WHERE j.id = $1 AND j.state = 'pending'`

// writeQueued writes job.queued for the upsert result change (Spec 7.9:
// "Upsert result inserted or updated"); unchanged writes no event.
func (q *PG) writeQueued(ctx context.Context, tx pgx.Tx, repoID int64, res EnqueueResult) error {
	if !q.outbox.Enabled() || (res.Change != ChangeInserted && res.Change != ChangeUpdated) {
		return nil
	}
	var (
		d         events.JobQueued
		notBefore time.Time
	)
	if err := tx.QueryRow(ctx, queuedSQL, res.JobID).Scan(&d.Reason, &d.Priority, &notBefore, &d.QueueName); err != nil {
		return err
	}
	d.Change = res.Change
	d.NotBefore = events.TimestampOf(notBefore)
	return q.outbox.WriteForRepo(ctx, tx, events.TypeJobQueued, repoID, &res.JobID, d)
}

// startedSQL reads the data of job.started after the running write of
// Spec 3.3.6 in the same transaction ($1 job ID). Design choice: the
// running write stays verbatim, as in queuedSQL.
const startedSQL = `SELECT repo_id, coalesce(pool, ''), coalesce(size_class, ''), node_name, queue_at_dequeue
  FROM plumbline.job WHERE id = $1`

// writeStarted writes job.started (Spec 7.9: "Job state changes to
// running"). attempt is the attempt of the running write.
func (q *PG) writeStarted(ctx context.Context, tx pgx.Tx, id uuid.UUID, attempt int) error {
	if !q.outbox.Enabled() {
		return nil
	}
	var (
		repoID int64
		d      = events.JobStarted{Attempt: attempt}
	)
	if err := tx.QueryRow(ctx, startedSQL, id).Scan(&repoID, &d.Pool, &d.Class, &d.Node, &d.QueueName); err != nil {
		return err
	}
	return q.outbox.WriteForRepo(ctx, tx, events.TypeJobStarted, repoID, &id, d)
}

// historyReturning is appended to the history inserts of Spec 3.3.9 when a
// sink takes typed events: each inserted row gives one job.finished event
// with durationMs null (Spec 7.9: "For a job that never ran, durationMs is
// null"). The status of the repository is read in the same statement.
const historyReturning = `
RETURNING id, repo_id, reason, outcome, termination,
          (SELECT r.status FROM plumbline.repo r WHERE r.id = repo_id)`

// writeHistory runs one history insert of Spec 3.3.9 (sql, args) in tx and
// returns the number of rows. With an outbox it runs the statement with
// historyReturning and writes job.finished for each row (Spec 7.9: "The
// role that writes the job_history row").
func (q *PG) writeHistory(ctx context.Context, tx pgx.Tx, sql string, args ...any) (int64, error) {
	if !q.outbox.Enabled() {
		ct, err := tx.Exec(ctx, sql, args...)
		return ct.RowsAffected(), err
	}
	rows, err := tx.Query(ctx, sql+historyReturning, args...)
	if err != nil {
		return 0, err
	}
	type finished struct {
		id     uuid.UUID
		repoID int64
		data   events.JobFinished
	}
	var done []finished
	for rows.Next() {
		var (
			f      finished
			status model.RepoStatus
		)
		if err := rows.Scan(&f.id, &f.repoID, &f.data.Reason, &f.data.PlumblineOutcome, &f.data.Status, &status); err != nil {
			rows.Close()
			return 0, err
		}
		f.data.RepositoryStatus = string(status.EEStatus())
		done = append(done, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, f := range done {
		if err := q.outbox.WriteForRepo(ctx, tx, events.TypeJobFinished, f.repoID, &f.id, f.data); err != nil {
			return 0, err
		}
	}
	return int64(len(done)), nil
}

// finalReasonSQL reads the reason of the history row that the finalize of
// Spec 3.3.7 wrote ($1 job ID). Design choice: the history insert stays
// verbatim; this read runs only when a sink takes typed events.
const finalReasonSQL = `SELECT reason FROM plumbline.job_history WHERE id = $1`

// writeFinalized writes job.finished and, when the repository status
// changes, repo.status_changed for the finalize of r (Spec 7.9). from and to
// are the status of the repository before and after the finalize.
//
// Design choice: repo.status_changed carries OA RepositoryStatus values
// (Spec 7.9 "Typed event schema"), so it is written when these values
// differ; new to unknown, for example, is no change of the EE value.
func (q *PG) writeFinalized(ctx context.Context, tx pgx.Tx, r Final, repoID int64, from, to model.RepoStatus) error {
	if !q.outbox.Enabled() {
		return nil
	}
	d := events.JobFinished{
		Status:           string(r.Termination),
		PlumblineOutcome: string(r.Outcome),
		DurationMs:       r.DurationMS,
		RepositoryStatus: string(to.EEStatus()),
	}
	if err := tx.QueryRow(ctx, finalReasonSQL, r.JobID).Scan(&d.Reason); err != nil {
		return err
	}
	if err := q.outbox.WriteForRepo(ctx, tx, events.TypeJobFinished, repoID, &r.JobID, d); err != nil {
		return err
	}
	if from.EEStatus() == to.EEStatus() {
		return nil
	}
	return q.outbox.WriteForRepo(ctx, tx, events.TypeRepoStatusChanged, repoID, &r.JobID,
		events.RepoStatusChanged{From: string(from.EEStatus()), To: string(to.EEStatus())})
}

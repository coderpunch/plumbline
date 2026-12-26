package queue

import (
	"context"
	"encoding/json"
	"fmt"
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

// historyEventBatch is the number of events of one statement of
// insertFinishedSQL: a history insert of n rows writes its events in
// ceil(n/historyEventBatch) statements.
const historyEventBatch = 5000

// insertFinishedSQL writes the job.finished events of the rows of one
// history insert in one statement, in the row layout of
// events.Outbox.WriteForRepo (Design choice: M5 Q-43): event_key
// <org>/<repo>, and the payload members org, repository, data and jobId.
// $4, $5 and $6 are the repo_id, the job ID and the data (JSON text) of each
// event, in the order of the rows.
const insertFinishedSQL = `INSERT INTO plumbline.event_outbox (type, schema_version, event_key, payload, pending_sinks)
SELECT $1, $2, r.full_name,
       jsonb_build_object('org', o.name, 'repository', r.full_name, 'data', t.data::jsonb)
         || jsonb_build_object('jobId', t.job_id),
       $3::text[]
  FROM unnest($4::bigint[], $5::text[], $6::text[]) WITH ORDINALITY AS t (repo_id, job_id, data, ord)
  JOIN plumbline.repo r ON r.id = t.repo_id
  JOIN plumbline.org o ON o.id = r.org_id
 ORDER BY t.ord`

// writeHistory runs one history insert of Spec 3.3.9 (sql, args) in tx and
// returns the number of rows. With an outbox it runs the statement with
// historyReturning and writes job.finished for each row (Spec 7.9: "The
// role that writes the job_history row"), with one statement for each
// historyEventBatch rows (writeFinished).
func (q *PG) writeHistory(ctx context.Context, tx pgx.Tx, sql string, args ...any) (int64, error) {
	if !q.outbox.Enabled() {
		ct, err := tx.Exec(ctx, sql, args...)
		return ct.RowsAffected(), err
	}
	rows, err := tx.Query(ctx, sql+historyReturning, args...)
	if err != nil {
		return 0, err
	}
	var fin finishedEvents
	for rows.Next() {
		var (
			id     uuid.UUID
			repoID int64
			d      events.JobFinished
			status model.RepoStatus
		)
		if err := rows.Scan(&id, &repoID, &d.Reason, &d.PlumblineOutcome, &d.Status, &status); err == nil {
			d.RepositoryStatus = string(status.EEStatus())
			err = fin.add(repoID, id, d)
		}
		if err != nil {
			rows.Close()
			return 0, err
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if err := q.writeFinished(ctx, tx, fin); err != nil {
		return 0, err
	}
	return int64(len(fin.repoIDs)), nil
}

// finishedEvents are job.finished events as the arrays of
// insertFinishedSQL.
type finishedEvents struct {
	repoIDs []int64
	jobIDs  []string
	data    []string
}

// add appends the event of the job jobID of the repository repoID.
//
// Design choice: the data is the JSON text of json.Marshal, as in
// events.Outbox.WriteForRepo. Its replacement of an escaped U+0000 never
// applies here: each value comes from a text column, and PostgreSQL text
// holds no U+0000.
func (f *finishedEvents) add(repoID int64, jobID uuid.UUID, d events.JobFinished) error {
	b, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("encoding the %s event: %w", events.TypeJobFinished, err)
	}
	f.repoIDs = append(f.repoIDs, repoID)
	f.jobIDs = append(f.jobIDs, jobID.String())
	f.data = append(f.data, string(b))
	return nil
}

// writeFinished writes the events f in tx with one statement of
// insertFinishedSQL for each historyEventBatch events. A repository row
// that does not exist fails the write with events.ErrNoRow, as in
// events.Outbox.WriteForRepo.
func (q *PG) writeFinished(ctx context.Context, tx pgx.Tx, f finishedEvents) error {
	sinks := q.outbox.Sinks()
	for lo := 0; lo < len(f.repoIDs); lo += historyEventBatch {
		hi := min(lo+historyEventBatch, len(f.repoIDs))
		tag, err := tx.Exec(ctx, insertFinishedSQL, events.TypeJobFinished, events.SchemaVersion, sinks,
			f.repoIDs[lo:hi], f.jobIDs[lo:hi], f.data[lo:hi])
		if err != nil {
			return fmt.Errorf("writing the %s events: %w", events.TypeJobFinished, err)
		}
		if n := tag.RowsAffected(); n != int64(hi-lo) {
			return fmt.Errorf("writing %d %s events: %d rows: %w", hi-lo, events.TypeJobFinished, n, events.ErrNoRow)
		}
	}
	return nil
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

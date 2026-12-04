package queue

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The reads of the lifecycle controller that Spec 3.3.12 does not name
// (Spec 5.1.5 steps 2 and 13, Spec 5.9.3, Spec 5.9.6). plumbline_controller
// has SELECT on task, job_attempt and org (Spec 3.2.12).
//
// Design choice: Spec 3.3.12 has no read for them; they are methods of PG,
// so that all SQL of the queue stays in this package (Spec 2.8.2).
const (
	// ingestPendingSQL: a task of the ingest of the job that waits or runs.
	// A done task is in task_history, so each row of task is pending or
	// running (Spec 3.2.7). The dedup key is tasks.IngestKey.
	ingestPendingSQL = `SELECT EXISTS (SELECT 1 FROM plumbline.task WHERE dedup_key = 'ingest:' || $1::text)`

	// infraInARowSQL reads the outcomes of the newest ended attempts of the
	// repository; InfraInARow counts the infra-failure outcomes up to the
	// first other one. An attempt is one outcome, so a retried infra-failure
	// counts too (Spec 5.9.3, ADR-022).
	infraInARowSQL = `SELECT outcome FROM plumbline.job_attempt
 WHERE repo_id = $1 AND ended_at IS NOT NULL AND outcome IS NOT NULL
 ORDER BY ended_at DESC, attempt DESC LIMIT $2`

	// repoSelectionSQL: org.repository_selection of the organization (EE-020).
	repoSelectionSQL = `SELECT coalesce(repository_selection, '') FROM plumbline.org WHERE id = $1`
)

// infraWindow is the number of attempts that InfraInARow reads. The
// classifier needs only "at least one" (Spec 5.9.3: the second failure in a
// row), so a small window is enough.
const infraWindow = 8

// IngestPending reports whether a task of the ingest of the job waits or
// runs (dedup key 'ingest:<jobId>'). The stats upload writes job_result
// before the ingest runs, so the controller waits for the row and for the
// end of this task (Spec 5.1.5 step 13, Spec 7.6).
func (q *PG) IngestPending(ctx context.Context, jobID uuid.UUID) (bool, error) {
	var pending bool
	err := q.pool.QueryRow(ctx, ingestPendingSQL, jobID.String()).Scan(&pending)
	return pending, err
}

// InfraInARow returns the number of infra-failure outcomes of the
// repository just before the attempt that ends now (ControllerFacts.
// InfraInARow of Spec 5.9.6), at most 8.
func (q *PG) InfraInARow(ctx context.Context, repoID int64) (int, error) {
	rows, err := q.pool.Query(ctx, infraInARowSQL, repoID, infraWindow)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			return 0, err
		}
		if o != "infra-failure" {
			break
		}
		n++
	}
	return n, rows.Err()
}

// RepositorySelection returns org.repository_selection ("all" or
// "selected") of the organization, or "" if it has none. The job
// configuration reads it for sync.forkProcessing managed (Spec 4.3.3).
func (q *PG) RepositorySelection(ctx context.Context, orgID int64) (string, error) {
	var s string
	err := q.pool.QueryRow(ctx, repoSelectionSQL, orgID).Scan(&s)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return s, err
}

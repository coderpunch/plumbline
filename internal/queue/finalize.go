package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/report/aggregate"
)

// finalizeSQL is the finalize of Spec 3.3.7, verbatim.
const finalizeSQL = `WITH done AS (
    DELETE FROM plumbline.job WHERE id = $1 AND state <> 'pending' RETURNING *
)
INSERT INTO plumbline.job_history
       (id, repo_id, reason, priority, added_at, claimed_at, started_at, last_alive, completed_at,
        attempts, checked_branches, queue_at_dequeue, pool, size_class, requested_by, trigger_ref,
        log_key, image_digest, renovate_version, outcome, termination, error_name, error_message,
        repo_status_after, exit_code, k8s_reason, duration_ms, peak_memory_bytes, peak_disk_bytes,
        flags, retried_into)
SELECT id, repo_id, reason, priority, added_at, claimed_at, started_at, last_alive, now(),
       attempts, checked_branches, queue_at_dequeue, pool, size_class, requested_by, trigger_ref,
       log_key, image_digest, renovate_version, $2::text, $3::text, $4::text, $5::text,
       $6::text, $7::integer, $8::text, $9::bigint, $10::bigint, $11::bigint,
       $12::text[], $13::uuid
  FROM done
RETURNING repo_id, attempts`

// The statements after the history insert (Spec 3.3.7). Parameters:
// attempt: $1 job_id, $2 outcome, $3 exit_code, $4 k8s_reason, $5 flags,
// $6 attempts (returned); repo: $1 job_id, $2 repo status, $3 repo_id
// (returned); order: $1 repo_id; token and cancel: $1 job_id.
const (
	finalizeAttemptSQL = `UPDATE plumbline.job_attempt
   SET ended_at = now(), outcome = $2, exit_code = $3, k8s_reason = $4, flags = $5::text[]
 WHERE job_id = $1 AND attempt = $6`
	//
	// finalizeRepoSQL returns the status before and after the update
	// (PostgreSQL 18 RETURNING old/new) for repo.status_changed (Spec 7.9).
	finalizeRepoSQL = `UPDATE plumbline.repo
   SET status = coalesce($2, status), last_job_id = $1, last_completed_at = now(), updated_at = now()
 WHERE id = $3
RETURNING old.status, new.status`
	finalizeOrderSQL  = `UPDATE plumbline.job SET order_at = now() WHERE repo_id = $1 AND state = 'pending'`
	finalizeTokenSQL  = `UPDATE plumbline.job_token SET revoked_at = now() WHERE job_id = $1 AND revoked_at IS NULL`
	finalizeCancelSQL = `DELETE FROM plumbline.job_cancel WHERE job_id = $1`
	// finalizeOrgSQL is the organization of the repository ($1 repo_id)
	// for the aggregate recompute (Spec 7.6 "LibYears", Spec 3.3.7).
	finalizeOrgSQL = `SELECT org_id FROM plumbline.repo WHERE id = $1`
)

// Finalize implements Queue: one fenced transaction (Spec 3.3.7). It returns
// ErrStateChanged if the job has no active row.
//
// A failed attempt is tried again up to FinalizeAttempts times with a
// back-off that starts at FinalizeFirstBackoff and doubles (Spec 3.3.7,
// prototype finishWithRetry). ErrNotLeader, ErrStateChanged and ErrInvalid
// are final. If an attempt committed but its answer was lost, the next
// attempt finds the history row of the job and Finalize returns nil.
//
// With an outbox, the transaction also writes job.finished and
// repo.status_changed (Spec 7.9 "Writers of the outbox"; the last line of
// the transaction of Spec 3.3.7).
func (q *PG) Finalize(ctx context.Context, f Fence, r Final) error {
	if err := checkFinal(r); err != nil {
		return err
	}
	backoff := q.finalizeBackoff
	if backoff <= 0 {
		backoff = FinalizeFirstBackoff
	}
	var err error
	for attempt := 1; ; attempt++ {
		err = q.fenced(ctx, FinalizeTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
			// The job lock orders the finalize against a cancel request
			// (RequestCancel), before any row lock.
			if err := LockJob(ctx, tx, r.JobID); err != nil {
				return err
			}
			return q.finalize(ctx, tx, r)
		})
		if errors.Is(err, ErrStateChanged) && attempt > 1 {
			var done bool
			if qerr := q.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM plumbline.job_history WHERE id = $1)`, r.JobID).Scan(&done); qerr == nil && done {
				return nil
			}
		}
		if err == nil || attempt >= FinalizeAttempts || errors.Is(err, ErrNotLeader) || errors.Is(err, ErrStateChanged) ||
			errors.Is(err, ErrInvalid) || ctx.Err() != nil {
			return err
		}
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return err
		case <-t.C:
		}
		backoff *= 2
	}
}

func checkFinal(r Final) error {
	if !r.Outcome.Valid() || !r.Termination.Valid() || (r.RepoStatus != "" && !r.RepoStatus.Valid()) {
		return fmt.Errorf("%w: final outcome %q, termination %q, repository status %q",
			ErrInvalid, r.Outcome, r.Termination, r.RepoStatus)
	}
	for _, fl := range r.Flags {
		if !model.Flag(fl).Valid() {
			return fmt.Errorf("%w: flag %q", ErrInvalid, fl)
		}
	}
	return nil
}

func (q *PG) finalize(ctx context.Context, tx pgx.Tx, r Final) error {
	var (
		repoID   int64
		attempts int
	)
	err := tx.QueryRow(ctx, finalizeSQL, r.JobID, string(r.Outcome), string(r.Termination),
		nullText(r.ErrName), nullText(truncateRunes(r.ErrMessage, maxErrMessage)), nullText(string(r.RepoStatus)),
		r.ExitCode, nullText(r.K8sReason), r.DurationMS, r.PeakMemory, r.PeakDisk,
		textArray(r.Flags), r.RetriedInto,
	).Scan(&repoID, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStateChanged
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, finalizeAttemptSQL, r.JobID, string(r.Outcome), r.ExitCode, nullText(r.K8sReason),
		textArray(r.Flags), attempts); err != nil {
		return err
	}
	var from, to model.RepoStatus
	if err := tx.QueryRow(ctx, finalizeRepoSQL, r.JobID, nullText(string(r.RepoStatus)), repoID).Scan(&from, &to); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, finalizeOrderSQL, repoID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, finalizeTokenSQL, r.JobID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, finalizeCancelSQL, r.JobID); err != nil {
		return err
	}
	// Spec 7.6 "LibYears", Spec 3.3.7: the ingest runs step 7 before the
	// finalize writes repo.status, so the finalize runs the aggregate query
	// of the organization of the job in its transaction, after the update
	// of repo.status. The status counts then follow each job end (U-49).
	// It runs last: the org_aggregate row is the last lock of the
	// transaction, as in the ingest, which locks the repo row in step 6
	// and the org_aggregate row in step 7.
	var orgID int64
	if err := tx.QueryRow(ctx, finalizeOrgSQL, repoID).Scan(&orgID); err != nil {
		return err
	}
	if err := aggregate.RecomputeOrg(ctx, tx, orgID); err != nil {
		return err
	}
	// Spec 3.3.7, last line: "If a sink is configured: INSERT INTO
	// plumbline.event_outbox". The event rows take no row lock, so the lock
	// order above stays.
	return q.writeFinalized(ctx, tx, r, repoID, from, to)
}

// retryASQL is case A of Spec 3.3.8, verbatim: $1 id, $2 delay in seconds,
// $3 repo_id.
const retryASQL = `UPDATE plumbline.job
   SET state = 'pending', claimed_at = NULL, claimed_epoch = NULL, pool = NULL,
       queue_at_dequeue = NULL, size_class = NULL, log_key = NULL, pod_name = NULL,
       node_name = NULL, image_digest = NULL, renovate_version = NULL, valkey_user = NULL,
       token_expires_at = NULL, started_at = NULL, last_alive = NULL, finishing_at = NULL,
       pod_exit_code = NULL, pod_reason = NULL,
       not_before = now() + make_interval(secs => $2)
 WHERE id = $1 AND state <> 'pending'
   AND NOT EXISTS (SELECT 1 FROM plumbline.job p
                    WHERE p.repo_id = $3 AND p.state = 'pending')`

// The statements after case A (Spec 3.3.8). attempt: $1 job_id, $2 outcome
// ($4 of the spec), $3 exit_code ($5), $4 k8s_reason ($6), $5 flags ($8),
// $6 attempt ($7); token: $1 job_id, $2 attempt ($7).
const (
	retryAAttemptSQL = `UPDATE plumbline.job_attempt
   SET ended_at = now(), outcome = $2, exit_code = $3, k8s_reason = $4, flags = $5::text[]
 WHERE job_id = $1 AND attempt = $6`
	retryATokenSQL = `UPDATE plumbline.job_token SET revoked_at = now()
 WHERE job_id = $1 AND attempt = $2 AND revoked_at IS NULL`
)

// mergeSQL is the merge of case B (Spec 3.3.8), verbatim. The merged
// checkedBranches list has the bound of Spec 3.3.2: the first
// model.MaxCheckedBranches items of the sorted union stay.
const mergeSQL = `UPDATE plumbline.job p
   SET priority         = GREATEST(p.priority, $2),
       reason           = CASE WHEN $2 > p.priority THEN $3 ELSE p.reason END,
       checked_branches = ARRAY(SELECT DISTINCT b
                                  FROM unnest(p.checked_branches || $4::text[]) AS b
                                 ORDER BY b LIMIT 100)
 WHERE p.repo_id = $1 AND p.state = 'pending'
RETURNING p.id`

// Retry implements Queue (Spec 3.3.8). The row is finishing or claimed, and
// its Pod and Secret are gone. Case A puts the row back to pending and
// returns nil. If a follow-up entry exists, case B merges the job into it,
// finalizes the job with RetriedInto set and returns the follow-up ID.
// If the job has a cancel request, neither case runs: Retry changes nothing
// and returns a *CancelRequestedError (ErrCancelRequested).
func (q *PG) Retry(ctx context.Context, f Fence, r RetryRequest) (*uuid.UUID, error) {
	if err := checkFinal(r.Final); err != nil {
		return nil, err
	}
	if r.Delay < 0 || r.Attempt < 1 || r.RepoID <= 0 {
		return nil, fmt.Errorf("%w: retry with delay %s, attempt %d, repository %d", ErrInvalid, r.Delay, r.Attempt, r.RepoID)
	}
	// Design choice: at most two rounds. A follow-up entry that a cancel or
	// a purge removed between case A and case B gives case A again.
	for range 2 {
		err := q.fenced(ctx, WriteTimeout, f, func(ctx context.Context, tx pgx.Tx) error { return retryCaseA(ctx, tx, r) })
		if !errors.Is(err, errFollowUp) {
			return nil, err
		}
		id, err := q.retryCaseB(ctx, f, r)
		if !errors.Is(err, errNoFollowUp) {
			return id, err
		}
	}
	return nil, ErrStateChanged
}

func retryCaseA(ctx context.Context, tx pgx.Tx, r RetryRequest) error {
	id := r.Final.JobID
	// Spec 3.3.9, Spec 5.10.1: a job with a cancel request gets no retry.
	// The row lock makes the check and the update one step for the
	// controller; ResolvePendingCancels covers a request of plumbline-api
	// that commits after the check.
	if err := lockActive(ctx, tx, id); err != nil {
		return err
	}
	if err := cancelRequested(ctx, tx, id); err != nil {
		return err
	}
	ct, err := tx.Exec(ctx, retryASQL, id, seconds(r.Delay), r.RepoID)
	if uniqueViolation(err, "job_one_pending") {
		return errFollowUp
	}
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM plumbline.job WHERE id = $1 AND state <> 'pending')`, id).Scan(&active); err != nil {
			return err
		}
		if !active {
			return ErrStateChanged
		}
		return errFollowUp
	}
	if _, err := tx.Exec(ctx, retryAAttemptSQL, id, string(r.Final.Outcome), r.Final.ExitCode, nullText(r.Final.K8sReason),
		textArray(r.Final.Flags), r.Attempt); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, retryATokenSQL, id, r.Attempt)
	return err
}

// lockActive locks the active row of the job. It returns ErrStateChanged if
// the job has no active row.
func lockActive(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM plumbline.job WHERE id = $1 AND state <> 'pending' FOR UPDATE`, id).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStateChanged
	}
	return err
}

// repoLockSQL locks the repository row of case B before the merge. FOR NO
// KEY UPDATE is the lock that finalizeRepoSQL takes; it does not block the
// FOR KEY SHARE lock of the foreign key check of the history insert.
const repoLockSQL = `SELECT 1 FROM plumbline.repo WHERE id = $1 FOR NO KEY UPDATE`

// errNoFollowUp: case B found no follow-up entry to merge into.
var errNoFollowUp = errors.New("queue: no follow-up entry")

// retryCaseB merges the job into the follow-up entry and finalizes it in one
// new fenced transaction (Spec 3.3.8 case B).
func (q *PG) retryCaseB(ctx context.Context, f Fence, r RetryRequest) (*uuid.UUID, error) {
	var follow uuid.UUID
	err := q.fenced(ctx, FinalizeTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
		// A cancel request that came after case A: the job ends with
		// cancelled and does not merge (Spec 3.3.9). The job lock, before
		// the row lock, makes a later request wait for this commit, as in
		// Finalize.
		if err := LockJob(ctx, tx, r.Final.JobID); err != nil {
			return err
		}
		if err := lockActive(ctx, tx, r.Final.JobID); err != nil {
			return err
		}
		if err := cancelRequested(ctx, tx, r.Final.JobID); err != nil {
			return err
		}
		// Design choice (Spec 3.4.3 lock order): the repository row is
		// locked before the merge locks the follow-up entry. Case B then
		// locks the job row, the repository row and the pending row in the
		// order of Finalize, and App Sync (Spec 4.3), which locks the
		// repository row before the pending rows, does not deadlock with it.
		if _, err := tx.Exec(ctx, repoLockSQL, r.RepoID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, mergeSQL, r.RepoID, r.Priority, r.Reason, textArray(r.CheckedBranches)).Scan(&follow)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoFollowUp
		}
		if err != nil {
			return err
		}
		fin := r.Final
		fin.RetriedInto = &follow
		return q.finalize(ctx, tx, fin)
	})
	if err != nil {
		return nil, err
	}
	return &follow, nil
}

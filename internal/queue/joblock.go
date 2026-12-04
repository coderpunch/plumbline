package queue

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The job lock orders a cancel request against the write of a repository
// cache upload of the same job (Spec 7.5 "Cancel and the job API" step 2:
// "From that commit, PUT /job/v1/repo-cache of the job gets 409
// job-cancelled. A cancelled run must not replace the stored copy.").
// job_cancel has no row that the upload could lock before the request
// exists, so both take this transaction advisory lock: the upload before
// its second check of checks 1 and 2, the cancel before its insert. A
// cancel then commits either before the check of the upload (409) or
// after the commit of the upload.
//
// Finalize (and case B of Retry, which finalizes) takes the same lock
// before its first row lock, so that a cancel request of plumbline-api
// for a job that ends at the same time commits either before the finalize,
// which then deletes the request (Spec 3.6), or after it, when the job has
// no row and RequestCancel inserts nothing (Spec 7.4 "Cancel": a finished
// job gets 409).
//
// Design choice: the two-key form pg_advisory_xact_lock(int4, int4), with
// the first key 1886153315 (the bytes "pljc") and the second the first 32
// bits of the job UUID. PostgreSQL keeps the two-key locks apart from the
// one-key bigint locks (the upload lock of the job API, the migration
// lock), so no key of those can collide with a job lock. Two jobs with the same 32 bits
// only wait for each other. It needs no table grant.
const (
	jobLockSQL = `SELECT pg_advisory_xact_lock(1886153315, ('x' || left(replace($1::uuid::text, '-', ''), 8))::bit(32)::int4)`

	// systemJobLockSQL takes the job lock of each job that systemCancelSQL
	// can insert a request for, in key order, so two system cancels cannot
	// deadlock. $1 and $2 are the id and the scope of systemCancelSQL.
	systemJobLockSQL = `SELECT count(pg_advisory_xact_lock(1886153315, k.key))
  FROM (SELECT DISTINCT ('x' || left(replace(j.id::text, '-', ''), 8))::bit(32)::int4 AS key
          FROM plumbline.job j
          JOIN plumbline.repo r ON r.id = j.repo_id
         WHERE j.state <> 'pending'
           AND (($2 = 'org' AND r.org_id = $1) OR ($2 = 'repo' AND r.id = $1))
         ORDER BY 1) k`
)

// LockJob takes the job lock of id in tx until tx ends (Spec 7.5 "Cancel
// and the job API"). The job API calls it in the write transaction of a
// repository cache upload, before its second check of checks 1 and 2.
func LockJob(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, jobLockSQL, id)
	return err
}

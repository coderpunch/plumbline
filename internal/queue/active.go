package queue

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The SQL of Spec 3.3.6, verbatim. The parameters keep the numbers of the
// spec where a statement uses them all; else they are renumbered, and the
// comment of each statement gives the map.
const (
	// $1..$6: token_hash ($7 of the spec), job_id ($1), attempt ($8),
	// repo_id ($9), tenant_id ($10), TTL in seconds ($11).
	addTokenSQL = `INSERT INTO plumbline.job_token (token_hash, job_id, attempt, repo_id, tenant_id, expires_at)
VALUES ($1, $2, $3, $4, $5, now() + make_interval(secs => $6))`

	// $1..$7: the numbers of the spec; $8 is $12 of the spec (size class).
	startingSQL = `UPDATE plumbline.job
   SET state = 'starting', pod_name = $2, image_digest = $3, renovate_version = $4,
       valkey_user = $5, token_expires_at = $6, size_class = $7
 WHERE id = $1 AND state = 'claimed'`
	// $1 job_id, $2 pod_name, $3 attempt ($8 of the spec).
	startingAttemptSQL = `UPDATE plumbline.job_attempt SET pod_name = $2 WHERE job_id = $1 AND attempt = $3`

	runningSQL = `UPDATE plumbline.job SET state = 'running', started_at = $2, node_name = $3
 WHERE id = $1 AND state = 'starting'`
	runningAttemptSQL = `UPDATE plumbline.job_attempt SET started_at = $2, node_name = $3 WHERE job_id = $1 AND attempt = $4`

	chunkSQL = `INSERT INTO plumbline.job_log_chunk
       (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time, raw_pending)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`
	// $1 job_id, $2 the last_time of the newest row ($8 of the spec).
	aliveSQL = `UPDATE plumbline.job SET last_alive = $2
 WHERE id = $1 AND state IN ('starting', 'running', 'finishing')`

	finishingSQL = `UPDATE plumbline.job
   SET state = 'finishing', finishing_at = now(), pod_exit_code = $2, pod_reason = $3
 WHERE id = $1 AND state IN ('starting', 'running')`
	// $1 job_id, $2 limits.jobTokenGrace in seconds ($4 of the spec).
	finishingTokenSQL = `UPDATE plumbline.job_token SET expires_at = now() + make_interval(secs => $2)
 WHERE job_id = $1 AND revoked_at IS NULL`
)

// AddJobToken implements Queue (Spec 3.3.6, step 3 of Spec 5.1.5).
func (q *PG) AddJobToken(ctx context.Context, f Fence, t JobTokenRow) error {
	if t.TTL <= 0 || t.Attempt < 1 || t.TenantID == "" {
		return fmt.Errorf("%w: job token without a TTL, an attempt or a tenant", ErrInvalid)
	}
	return q.fenced(ctx, WriteTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, addTokenSQL, t.TokenHash[:], t.JobID, t.Attempt, t.RepoID, t.TenantID, seconds(t.TTL))
		return err
	})
}

// MarkStarting implements Queue: "Secret and Pod created" (Spec 3.3.6). It
// returns ErrStateChanged if the row is not claimed.
func (q *PG) MarkStarting(ctx context.Context, f Fence, s Starting) error {
	if !s.SizeClass.Valid() || s.PodName == "" {
		return fmt.Errorf("%w: starting write without a pod name or a valid size class", ErrInvalid)
	}
	return q.fenced(ctx, WriteTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, startingSQL, s.JobID, s.PodName, nullText(s.ImageDigest), nullText(s.RenovateVersion),
			nullText(s.ValkeyUser), nullTime(s.TokenExpiresAt), string(s.SizeClass))
		if err != nil {
			return err
		}
		if ct.RowsAffected() == 0 {
			return ErrStateChanged
		}
		_, err = tx.Exec(ctx, startingAttemptSQL, s.JobID, s.PodName, s.Attempt)
		return err
	})
}

// MarkRunning implements Queue: "Container started" (Spec 3.3.6).
func (q *PG) MarkRunning(ctx context.Context, f Fence, id uuid.UUID, attempt int, at time.Time, node string) error {
	return q.fenced(ctx, WriteTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, runningSQL, id, at, nullText(node))
		if err != nil {
			return err
		}
		if ct.RowsAffected() == 0 {
			return ErrStateChanged
		}
		if _, err := tx.Exec(ctx, runningAttemptSQL, id, at, nullText(node), attempt); err != nil {
			return err
		}
		// Spec 7.9: job.started in the transaction of the running write.
		return q.writeStarted(ctx, tx, id, attempt)
	})
}

// storeBytes bounds the compressed bytes of the chunks that one transaction
// of StoreChunk stores (Spec 3.3.6). pgx holds each value of a batch two
// times until it is sent.
const storeBytes = 1 << 20

// StoreChunk implements Queue: the flush of a job, in fenced transactions of
// at most storeBytes and at least one chunk (Spec 3.3.6, Spec 5.11). The
// chunks go in their order, so after an error the first ones can be stored.
//
// Design choice: the chunks commit also when the job row is no longer in
// starting, running or finishing (the last flush after a finalize); then
// only the last_alive update changes no row. The retention deletes such
// chunks with the rules of Spec 3.6.3.
func (q *PG) StoreChunk(ctx context.Context, f Fence, c Chunk) error {
	if len(c.Rows) == 0 {
		return fmt.Errorf("%w: chunk flush without rows", ErrInvalid)
	}
	for rows := c.Rows; len(rows) > 0; {
		n, size := 1, len(rows[0].Data)
		for n < len(rows) && size+len(rows[n].Data) <= storeBytes {
			size += len(rows[n].Data)
			n++
		}
		err := q.fenced(ctx, WriteTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
			b := &pgx.Batch{}
			newest := rows[0].LastTime
			for _, r := range rows[:n] {
				b.Queue(chunkSQL, c.JobID, c.Attempt, r.Seq, r.Data, r.RawBytes, r.LineCount, r.FirstTime, r.LastTime, r.RawPending)
				if r.LastTime.After(newest) {
					newest = r.LastTime
				}
			}
			b.Queue(aliveSQL, c.JobID, newest)
			return tx.SendBatch(ctx, b).Close()
		})
		if err != nil {
			return err
		}
		rows = rows[n:]
	}
	return nil
}

// MarkFinishing implements Queue: "Pod ended" (Spec 3.3.6). exit is nil for
// a lost Pod. grace is limits.jobTokenGrace.
func (q *PG) MarkFinishing(ctx context.Context, f Fence, id uuid.UUID, exit *int, reason string, grace time.Duration) error {
	if grace < 0 {
		return fmt.Errorf("%w: negative token grace", ErrInvalid)
	}
	return q.fenced(ctx, WriteTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, finishingSQL, id, exit, nullText(reason))
		if err != nil {
			return err
		}
		if ct.RowsAffected() == 0 {
			return ErrStateChanged
		}
		_, err = tx.Exec(ctx, finishingTokenSQL, id, seconds(grace))
		return err
	})
}

// nullTime maps the zero time to SQL NULL.
func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

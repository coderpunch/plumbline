package queue

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
)

// activeSQL reads the active rows with their cancel request (ActiveReader).
// The order is the claim order, so that adoption works on the oldest first.
const activeSQL = `SELECT j.id, j.repo_id, r.org_id, o.tenant_id, r.full_name, o.installation_id,
       j.reason, j.priority, j.state, j.attempts, j.checked_branches, j.claimed_epoch,
       j.pool, j.queue_at_dequeue, j.size_class, j.log_key, j.pod_name, j.node_name,
       j.valkey_user, j.token_expires_at, j.started_at, j.last_alive, j.finishing_at,
       j.pod_exit_code, j.pod_reason, c.reason
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
  JOIN plumbline.org  o ON o.id = r.org_id
  LEFT JOIN plumbline.job_cancel c ON c.job_id = j.id
 WHERE j.state <> 'pending'`

// ListActive implements ActiveReader.
func (q *PG) ListActive(ctx context.Context) ([]ActiveJob, error) {
	rows, err := q.pool.Query(ctx, activeSQL+` ORDER BY j.claimed_at, j.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActiveJob
	for rows.Next() {
		a, err := scanActive(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetActive implements ActiveReader.
func (q *PG) GetActive(ctx context.Context, id uuid.UUID) (*ActiveJob, error) {
	rows, err := q.pool.Query(ctx, activeSQL+` AND j.id = $1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	a, err := scanActive(rows)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func scanActive(rows pgx.Rows) (ActiveJob, error) {
	var (
		a                                                    ActiveJob
		inst                                                 *int64
		pool, queue, size, logKey, pod, node, valkey, reason *string
		cancel                                               *string
	)
	err := rows.Scan(&a.JobID, &a.RepoID, &a.OrgID, &a.TenantID, &a.RepoFullName, &inst,
		&a.Reason, &a.Priority, &a.State, &a.Attempt, &a.CheckedBranches, &a.ClaimedEpoch,
		&pool, &queue, &size, &logKey, &pod, &node,
		&valkey, &a.TokenExpiresAt, &a.StartedAt, &a.LastAlive, &a.FinishingAt,
		&a.PodExitCode, &reason, &cancel)
	if err != nil {
		return ActiveJob{}, err
	}
	if inst != nil {
		a.InstallationID = *inst
	}
	a.Pool, a.Queue, a.SizeClass, a.LogKey = textOf(pool), textOf(queue), model.SizeClass(textOf(size)), textOf(logKey)
	a.PodName, a.NodeName, a.ValkeyUser, a.PodReason = textOf(pod), textOf(node), textOf(valkey), textOf(reason)
	a.Cancel = model.CancelRequestReason(textOf(cancel))
	return a, nil
}

// resultSQL reads the scalar columns of job_result that the role controller
// may select (Spec 3.2.12).
const resultSQL = `SELECT job_id, attempt, repo_id, exit_code_reported, cli_status, cli_result, duration_ms,
       report_present, debug_log_present, repo_cache_stored, disk_used_bytes, content_created, received_at
  FROM plumbline.job_result
 WHERE job_id = $1 AND attempt = $2`

// JobResult implements ResultReader.
func (q *PG) JobResult(ctx context.Context, id uuid.UUID, attempt int) (*JobResultRow, error) {
	var (
		r                    JobResultRow
		cliStatus, cliResult *string
	)
	err := q.pool.QueryRow(ctx, resultSQL, id, attempt).Scan(&r.JobID, &r.Attempt, &r.RepoID, &r.ExitCodeReported,
		&cliStatus, &cliResult, &r.DurationMS, &r.ReportPresent, &r.DebugLogPresent, &r.RepoCacheStored,
		&r.DiskUsedBytes, &r.ContentCreated, &r.ReceivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.CLIStatus, r.CLIResult = textOf(cliStatus), textOf(cliResult)
	return &r, nil
}

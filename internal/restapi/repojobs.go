package restapi

// The repository job reads of M3 (Spec 7.3.4, owner G3).

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/model"
)

// MessageMissingJobLogParams is the 400 message of downloadJobLogsPublic
// for an absent path parameter (Spec 7.3.4, OA:L843-L854).
const MessageMissingJobLogParams = "Missing jobId or orgRepo path params"

// downloadJobLogsPublic is GET /api/v1/repos/{orgRepo}/-/jobs/{jobId}
// (EE-132, Spec 7.3.4): the log of the job as JSON Lines; latest is the job
// of the repository with the newest completedAt; a job of another
// repository gets 404 LogsNotFound. It needs repo:read or org:write on the
// repository (Spec 8.4). An unknown repository gets 404 LogsNotFound with
// repo-not-installed (the nil UUID for latest, Spec 7.3.4) for a caller
// with a scope on every name, else 403.
//
// Spec 8.1 order: the orgRepo is checked before the authorization, which
// needs its organization and repository; an absent orgRepo has none, so it
// gets the 400 of an absent path parameter at once. The jobId is checked by
// the handler after the authorization (absent: the same 400; malformed:
// 400 invalid-parameter).
func (h *Handler) downloadJobLogsPublic(c *call) error {
	if orgRepoAbsent(c.params[0]) {
		return apierr.New(apierr.CodeInvalidParameter, MessageMissingJobLogParams)
	}
	orgRepo, _, err := SplitOrgRepo(c.params[0], repoPrefix)
	if err != nil {
		return err
	}
	org, repo := splitOrgRepoName(orgRepo)
	if err := h.authorize(c, repoRequirement(c, org, repo)); err != nil {
		return err
	}
	if c.params[1] == "" {
		return apierr.New(apierr.CodeInvalidParameter, MessageMissingJobLogParams)
	}
	id, latest, err := parseLogJobID(c.params[1])
	if err != nil {
		return err
	}
	r, err := lookupRepoRow(c.ctx(), h.pool, orgRepo)
	if err != nil {
		return err
	}
	if r == nil {
		if err := notFoundOr(c, nil); err != nil {
			return err
		}
		apierr.WriteLogsNotFound(c.w, apierr.CodeRepoNotInstalled, id.String(), "")
		return nil
	}
	return h.sendJobLog(c, id, latest, r.ID)
}

// orgRepoAbsent reports a path /api/v1/repos//-/... whose orgRepo is
// empty (Spec 7.3.4: an absent path parameter).
func orgRepoAbsent(escapedPath string) bool {
	return strings.HasPrefix(escapedPath, repoPrefix+"/-/")
}

// ArtifactError is the OA schema ArtifactError (OA:L2637-L2645). The CLI
// type has no lockFile, so the ingest never writes it (Spec 7.6).
type ArtifactError struct {
	FileName *string `json:"fileName,omitempty"`
	LockFile *string `json:"lockFile,omitempty"`
	Stderr   *string `json:"stderr,omitempty"`
}

// JobReport is the OA schema JobReport (OA:L2857-L2889) with the extension
// field plumblineOutcome (Spec 7.2), which is null for an active job. The
// fields map as the table of Spec 7.3.4 says; a NULL column is absent.
type JobReport struct {
	JobID            string                     `json:"jobId"`
	Reason           string                     `json:"reason"`
	AddedAt          Time                       `json:"addedAt"`
	StartedAt        *Time                      `json:"startedAt,omitempty"`
	CompletedAt      *Time                      `json:"completedAt,omitempty"`
	LogLocation      *string                    `json:"logLocation,omitempty"`
	QueueName        *string                    `json:"queueName,omitempty"`
	Status           string                     `json:"status"`
	ArtifactErrors   map[string][]ArtifactError `json:"artifactErrors,omitempty"`
	Error            *ErrorObject               `json:"error,omitempty"`
	PlumblineOutcome *string                    `json:"plumblineOutcome"`
}

// repoJobsSQL is the page of getRepoJobs (Spec 7.2): a UNION ALL of the
// active jobs and the history rows of the repository, newest added_at
// first, with the keyset (added_at, id) in each part, so that the history
// part uses the index job_history_repo_added of migration 0002 (Spec
// 3.2.14). queueName is the effective queue of a pending job and the queue
// at dequeue time of the other jobs (Spec 7.3.2, U-24). The log columns
// are those of the newest attempt: its log_key, the debug-log artifact and
// whether a stdout chunk exists (Spec 7.3.4 logLocation); artifact_errors
// is the job_result of the newest attempt.
const repoJobsSQL = `SELECT q.id, q.reason, q.added_at, q.started_at, q.completed_at, q.queue_name, q.state,
       q.outcome, q.termination, q.error_name, q.error_message, q.log_key,
       jr.artifact_errors, ja.location,
       ja.state = 'stored' OR EXISTS (SELECT 1 FROM plumbline.job_log_chunk c
                                       WHERE c.job_id = q.id AND c.attempt = q.attempts)
  FROM ((SELECT j.id, j.reason, j.added_at, j.started_at, NULL::timestamptz AS completed_at,
                CASE WHEN j.state = 'pending' THEN eq.queue_name ELSE j.queue_at_dequeue END AS queue_name,
                j.state, NULL::text AS outcome, NULL::text AS termination, NULL::text AS error_name,
                NULL::text AS error_message, j.attempts, coalesce(a.log_key, j.log_key) AS log_key
           FROM plumbline.job j
           JOIN plumbline.repo_effective_queue eq ON eq.repo_id = j.repo_id
           LEFT JOIN plumbline.job_attempt a ON a.job_id = j.id AND a.attempt = j.attempts
          WHERE j.repo_id = $1 AND ($2::timestamptz IS NULL OR (j.added_at, j.id) < ($2, $3::uuid))
          ORDER BY j.added_at DESC, j.id DESC
          LIMIT $4)
        UNION ALL
        (SELECT h.id, h.reason, h.added_at, h.started_at, h.completed_at, h.queue_at_dequeue, 'finished',
                h.outcome, h.termination, h.error_name, h.error_message, h.attempts,
                coalesce(a.log_key, h.log_key)
           FROM plumbline.job_history h
           LEFT JOIN plumbline.job_attempt a ON a.job_id = h.id AND a.attempt = h.attempts
          WHERE h.repo_id = $1 AND ($2::timestamptz IS NULL OR (h.added_at, h.id) < ($2, $3::uuid))
          ORDER BY h.added_at DESC, h.id DESC
          LIMIT $4)) q
  LEFT JOIN plumbline.job_result jr ON jr.job_id = q.id AND jr.attempt = q.attempts
  LEFT JOIN plumbline.job_artifact ja ON ja.job_id = q.id AND ja.attempt = q.attempts AND ja.kind = 'debug-log'
 ORDER BY q.added_at DESC, q.id DESC
 LIMIT $4`

// logLocator is the full address of a log key in the store of new uploads
// (Spec 3.5.3), the address that logstore.Reader gives a LogsNotFound.
//
// Design choice: the M3 contract of logstore.Reader has no such method
// yet; the M3 plan gives logstore to G6. Until the Reader has one, the
// address is the key, the address of the store postgres (Spec 7.3.4).
type logLocator interface{ Location(key string) string }

// logAddress is the address of key for logLocation (Spec 7.3.4).
func (h *Handler) logAddress(key string) string {
	if h.logs != nil {
		if l, ok := any(h.logs).(logLocator); ok {
			return l.Location(key)
		}
	}
	return key
}

// logDays is retention.jobLogDays (0: the default of the log store).
func (h *Handler) logDays() int {
	if d := h.cfg.Retention.JobLogDays; d > 0 {
		return d
	}
	return logstore.DefaultLogDays
}

// getRepoJobs is GET /api/v1/repos/{orgRepo}/-/jobs (EE-133, Spec 7.3.4):
// the active and finished jobs of the repository as JobReport, newest
// addedAt first, with the default limit 20 and the keyset (added_at, id)
// of Spec 7.2. It needs repo:read or org:write on the repository. An
// unknown repository gets 404 for a caller with a scope on every name,
// else 403.
func (h *Handler) getRepoJobs(c *call) error {
	const op = "getRepoJobs"
	orgRepo, err := h.authorizeRepo(c, repoPrefix)
	if err != nil {
		return err
	}
	q := c.r.URL.Query()
	limit, err := parseLimit(q, DefaultLimitRepoJobs)
	if err != nil {
		return err
	}
	out, err := h.repoJobs(c, orgRepo, q.Get("cursor"), q.Has("cursor"), limit)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// repoJobs reads one page of getRepoJobs after the authorization: the core
// of the REST operation and of the Jobs screen of the UI (Spec 8.6; M4
// Q-1, Q-62). hasCursor tells whether the request has a cursor (an empty
// cursor is refused, Spec 7.2). c.next gets the cursor of the next page.
func (h *Handler) repoJobs(c *call, orgRepo, cursor string, hasCursor bool, limit int) ([]JobReport, error) {
	const op = "getRepoJobs"
	var k1, k2 any
	if hasCursor {
		k, err := DecodeCursor(cursor, op, "", 2)
		if err != nil {
			return nil, err
		}
		at, err1 := parseCursorTime(k[0])
		id, err2 := uuid.Parse(k[1])
		if err1 != nil || err2 != nil {
			return nil, apierr.New(apierr.CodeInvalidCursor, MessageInvalidCursor)
		}
		k1, k2 = at, id
	}
	ctx := c.ctx()
	var (
		r     *repoRow
		out   []JobReport
		added []time.Time
	)
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		if r, err = lookupRepoRow(ctx, tx, orgRepo); err != nil || r == nil {
			return err
		}
		out, added, err = h.readRepoJobs(ctx, c, tx, r.ID, k1, k2, limit+1)
		return err
	})
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, notFoundOr(c, errRepoNotFound())
	}
	if len(out) > limit {
		c.next = EncodeCursor(op, "", []string{formatCursorTime(added[limit-1]), out[limit-1].JobID})
		if c.w != nil {
			SetNextPage(c.w.Header(), c.r, c.next)
		}
		out = out[:limit]
	}
	if out == nil {
		out = []JobReport{}
	}
	return out, nil
}

// readRepoJobs reads up to n JobReport rows after the keyset (k1, k2) and
// returns them with their added_at values (the keyset of the cursor).
func (h *Handler) readRepoJobs(ctx context.Context, c *call, tx pgx.Tx, repoID int64, k1, k2 any, n int) ([]JobReport, []time.Time, error) {
	rows, err := tx.Query(ctx, repoJobsSQL, repoID, k1, k2, n)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	expiredBefore := h.now().Add(-time.Duration(h.logDays()) * 24 * time.Hour)
	var (
		out   []JobReport
		added []time.Time
	)
	for rows.Next() {
		var (
			j                                JobReport
			id                               uuid.UUID
			at                               time.Time
			started, completed               *time.Time
			state                            string
			outcome, termination             *string
			errName, errMsg, logKey, address *string
			artifacts                        []byte
			haveLog                          *bool
		)
		if err := rows.Scan(&id, &j.Reason, &at, &started, &completed, &j.QueueName, &state, &outcome, &termination,
			&errName, &errMsg, &logKey, &artifacts, &address, &haveLog); err != nil {
			return nil, nil, err
		}
		j.JobID, j.AddedAt = id.String(), Time(at)
		j.StartedAt, j.CompletedAt = timePtr(started), timePtr(completed)
		if completed == nil {
			j.Status = model.JobState(state).ActiveJobStatus()
		} else if termination != nil {
			j.Status = *termination
		}
		j.PlumblineOutcome = outcome
		j.Error = errorObject(errName, errMsg)
		// Spec 7.3.4 logLocation: present only if the newest attempt has a
		// log_key, the log is not expired and a stored debug log or a stdout
		// chunk exists; the full address (Spec 3.5.3, Spec 7.3.4):
		// job_artifact.location, else the address of the key.
		expired := completed != nil && completed.Before(expiredBefore)
		if logKey != nil && *logKey != "" && !expired && haveLog != nil && *haveLog {
			loc := h.logAddress(*logKey)
			if address != nil {
				loc = *address
			}
			j.LogLocation = &loc
		}
		var errs map[string][]ArtifactError
		if h.decodeStored(c, "job_result.artifact_errors", artifacts, &errs, nil) && len(errs) > 0 {
			j.ArtifactErrors = errs
		}
		out = append(out, j)
		added = append(added, at)
	}
	return out, added, rows.Err()
}

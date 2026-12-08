package logstore

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Sources of a job log (Spec 3.5.5, Spec 7.3.4).
const (
	SourceDebugLog = "debug-log" // the log of record that the wrapper uploaded
	SourceStdout   = "stdout"    // the stdout chunks of the controller
)

// ErrJobNotFound is the error of Reader for a job ID that is neither an
// active job nor a history row.
var ErrJobNotFound = errors.New("logstore: job not found")

// JobLog is an open log of the last attempt of a job. The caller sends Body
// without change as text/plain JSON Lines (Spec 7.3.4) and closes it.
type JobLog struct {
	JobID    uuid.UUID
	RepoID   int64
	Attempt  int
	Source   string // SourceDebugLog or SourceStdout
	Location string // the full address for logLocation (Spec 3.5.3)
	Body     io.ReadCloser
}

// NotFoundError is the case 3 of Spec 3.5.5: the job exists but has no log.
// The API answers 404 LogsNotFound with message "log expired" (Expired) or
// "log not found", plumblineCode log-expired or log-not-found.
type NotFoundError struct {
	JobID    uuid.UUID
	RepoID   int64
	Expired  bool
	Location string // "" when no attempt has a log key
}

func (e *NotFoundError) Error() string {
	if e.Expired {
		return fmt.Sprintf("logstore: the log of job %s expired", e.JobID)
	}
	return fmt.Sprintf("logstore: job %s has no log", e.JobID)
}

// Reader is the read path of the log operations of the System API and the
// repository API (Spec 3.5.5, Spec 7.3.4, EE-100, U-27).
type Reader struct {
	db      DB
	stores  *Stores
	logDays int
}

// NewReader returns the reader. logDays is retention.jobLogDays (0 means
// DefaultLogDays).
func NewReader(db DB, stores *Stores, logDays int) *Reader {
	if logDays <= 0 {
		logDays = DefaultLogDays
	}
	return &Reader{db: db, stores: stores, logDays: logDays}
}

// The job: the active row first, else the history row (Spec 3.3.7). The log
// key of the attempt comes from job_attempt; the job row has the key of the
// newest claim.
const jobLogSQL = `
SELECT j.repo_id, j.attempts, coalesce(a.log_key, j.log_key, ''), j.expired
  FROM (SELECT id, repo_id, attempts, log_key, false AS expired, 0 AS ord
          FROM plumbline.job WHERE id = $1
        UNION ALL
        SELECT id, repo_id, attempts, log_key,
               completed_at < now() - make_interval(days => $2), 1
          FROM plumbline.job_history WHERE id = $1) j
  LEFT JOIN plumbline.job_attempt a ON a.job_id = j.id AND a.attempt = j.attempts
 ORDER BY j.ord
 LIMIT 1`

const debugArtifactSQL = `
SELECT id, store, location, state FROM plumbline.job_artifact
 WHERE job_id = $1 AND attempt = $2 AND kind = 'debug-log'`

// Open selects the log of the last attempt of a job in the order of Spec
// 3.5.5: the stored debug log; else the stdout chunks of the attempt (also
// the chunks so far of an active job); else a *NotFoundError. A job that
// does not exist gives ErrJobNotFound. The caller checks that RepoID is the
// repository of the request (EE-132).
func (r *Reader) Open(ctx context.Context, jobID uuid.UUID) (*JobLog, error) {
	var (
		repoID  int64
		attempt int
		logKey  string
		expired bool
	)
	err := r.db.QueryRow(ctx, jobLogSQL, jobID, r.logDays).Scan(&repoID, &attempt, &logKey, &expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrJobNotFound
	}
	if err != nil {
		return nil, err
	}
	nf := &NotFoundError{JobID: jobID, RepoID: repoID, Expired: expired}
	if logKey != "" {
		nf.Location = r.stores.Current().Location(logKey)
	}
	if attempt < 1 {
		return nil, nf
	}

	var (
		id              int64
		store, location string
		state           string
	)
	err = r.db.QueryRow(ctx, debugArtifactSQL, jobID, attempt).Scan(&id, &store, &location, &state)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, err
	default:
		nf.Location = location
		if state == "deleted" {
			nf.Expired = true
		}
		if state == "stored" {
			body, err := r.openArtifact(ctx, id, store, location)
			if err == nil {
				return &JobLog{JobID: jobID, RepoID: repoID, Attempt: attempt, Source: SourceDebugLog,
					Location: location, Body: body}, nil
			}
			if !errors.Is(err, ErrNotFound) {
				return nil, err
			}
			// A stored row without its object: the chunks are the log (EE-100).
		}
	}

	ok, err := HasChunks(ctx, r.db, jobID, attempt)
	if err != nil {
		return nil, err
	}
	if ok {
		body, err := OpenChunks(ctx, r.db, jobID, attempt)
		if err != nil {
			return nil, err
		}
		return &JobLog{JobID: jobID, RepoID: repoID, Attempt: attempt, Source: SourceStdout,
			Location: nf.Location, Body: body}, nil
	}
	return nil, nf
}

// OpenArtifact opens the data of one stored artifact: the debug log or the
// report of an attempt. It returns ErrNotFound if the attempt has no stored
// artifact of the kind.
func (r *Reader) OpenArtifact(ctx context.Context, jobID uuid.UUID, attempt int, kind string) (io.ReadCloser, error) {
	var (
		id              int64
		store, location string
	)
	err := r.db.QueryRow(ctx, `
SELECT id, store, location FROM plumbline.job_artifact
 WHERE job_id = $1 AND attempt = $2 AND kind = $3 AND state = 'stored'`, jobID, attempt, kind).Scan(&id, &store, &location)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return r.openArtifact(ctx, id, store, location)
}

func (r *Reader) openArtifact(ctx context.Context, id int64, store, location string) (io.ReadCloser, error) {
	st, err := r.stores.Get(store)
	if err != nil {
		return nil, err
	}
	key, err := r.stores.KeyOf(store, location)
	if err != nil {
		return nil, err
	}
	return st.Open(ctx, id, key)
}

// LatestJob returns the finished job of a repository with the newest
// completedAt: the meaning of the jobId latest (OA:L1795-L1800, U-43).
func (r *Reader) LatestJob(ctx context.Context, repoID int64) (uuid.UUID, error) {
	var id uuid.UUID
	err := r.db.QueryRow(ctx, `
SELECT id FROM plumbline.job_history WHERE repo_id = $1
 ORDER BY completed_at DESC, id DESC LIMIT 1`, repoID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrJobNotFound
	}
	return id, err
}

// Location is the full address of key in the current store (Spec 3.5.3:
// JobReport.logLocation and LogsNotFound.logLocation show the full address,
// for example s3://bucket/prefix/...). restapi uses it for a job without a
// job_artifact row.
func (r *Reader) Location(key string) string { return r.stores.Current().Location(key) }

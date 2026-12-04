package logstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DefaultLogDays is the log TTL of retention.jobLogDays: 30 days (EE-102).
const DefaultLogDays = 30

// Artifacts writes the job_artifact rows and their data with the write rules
// of Spec 3.5.4. The job API calls it after the token check and the size
// cap of the upload (step 1).
type Artifacts struct {
	stores  *Stores
	logDays int
	log     *slog.Logger
}

// NewArtifacts returns the writer. logDays is retention.jobLogDays (0 means
// DefaultLogDays); it sets job_artifact.expires_at.
func NewArtifacts(stores *Stores, logDays int, log *slog.Logger) *Artifacts {
	if logDays <= 0 {
		logDays = DefaultLogDays
	}
	if log == nil {
		log = slog.Default()
	}
	return &Artifacts{stores: stores, logDays: logDays, log: log}
}

// PutRequest is one upload of a debug log or a report.
type PutRequest struct {
	JobID   uuid.UUID
	Attempt int
	RepoID  int64
	Kind    string // KindDebugLog or KindReport
	// LogKey is job_attempt.log_key of the attempt (Spec 3.5.3). The report
	// uses ReportKey(LogKey).
	LogKey string
	Body   io.Reader
	// Max is the cap: the store keeps the first Max bytes and sets
	// truncated (Spec 3.5.4 step 5).
	Max int64
	// Truncated is the header Plumbline-Truncated: the wrapper kept only the
	// end of a large file (Spec 7.5).
	Truncated bool
	// InTx runs more writes in the final transaction, for example the
	// insert of the ingest task (Spec 7.5). Optional.
	InTx func(ctx context.Context, tx pgx.Tx) error
}

// Stored is the result of Put.
type Stored struct {
	ArtifactID int64
	Store      string
	Location   string
	PutResult
}

// txPutter is a store that writes its data in the final transaction.
type txPutter interface {
	PutTx(ctx context.Context, tx pgx.Tx, artifactID int64, r io.Reader, max int64) (PutResult, error)
}

const beginArtifactSQL = `
INSERT INTO plumbline.job_artifact (job_id, attempt, repo_id, kind, store, location, encoding, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, now() + make_interval(days => $8))
ON CONFLICT (job_id, attempt, kind) DO NOTHING
RETURNING id`

const lockArtifactSQL = `
SELECT id, store, location, state FROM plumbline.job_artifact
 WHERE job_id = $1 AND attempt = $2 AND kind = $3
   FOR UPDATE`

// A row of an earlier upload that is not stored becomes a new 'writing' row;
// a stored row keeps its data until the final transaction replaces it.
const rewriteArtifactSQL = `
UPDATE plumbline.job_artifact
   SET state = 'writing', created_at = now(), deleted_at = NULL, store = $2, location = $3,
       encoding = $4, size_bytes = 0, raw_size_bytes = 0, sha256 = NULL, truncated = false,
       stored_at = NULL, expires_at = now() + make_interval(days => $5)
 WHERE id = $1`

const finalArtifactSQL = `
UPDATE plumbline.job_artifact
   SET state = 'stored', stored_at = now(), store = $2, location = $3, encoding = $4,
       size_bytes = $5, raw_size_bytes = $6, sha256 = $7, truncated = $8, deleted_at = NULL,
       expires_at = now() + make_interval(days => $9)
 WHERE id = $1`

const debugLogPresentSQL = `
INSERT INTO plumbline.job_result (job_id, attempt, repo_id, debug_log_present)
VALUES ($1, $2, $3, true)
ON CONFLICT (job_id, attempt) DO UPDATE SET debug_log_present = true`

// Put stores one upload with the steps of Spec 3.5.4 on db. db can be one
// connection of the pool, so the caller can hold a session lock for the
// whole upload (the job API rule upload-in-progress, Spec 7.5).
//
//  2. Insert the job_artifact row with state 'writing' and expires_at = now()
//     plus the log TTL, and commit it, so the cleanup of 'writing' rows finds
//     an object that a crash leaves (Spec 3.6.2).
//  3. Write the data; compute the SHA-256 and the sizes.
//  4. In one transaction set state 'stored', stored_at, sha256 and the
//     sizes; for a debug log also job_result.debug_log_present.
//  5. Keep the first Max bytes of a larger body and set truncated.
//
// The postgres store writes its parts in the transaction of step 4.
func (a *Artifacts) Put(ctx context.Context, db DB, req PutRequest) (Stored, error) {
	st, location, encoding, key, err := a.target(req)
	if err != nil {
		return Stored{}, err
	}
	id, old, err := a.begin(ctx, db, req, st, location, encoding)
	if err != nil {
		return Stored{}, err
	}

	var res PutResult
	tp, inTx := st.(txPutter)
	if !inTx {
		if res, err = st.Put(ctx, id, key, req.Body, req.Max); err != nil {
			return Stored{}, err
		}
	}

	tx, err := db.Begin(ctx)
	if err != nil {
		return Stored{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if inTx {
		if res, err = tp.PutTx(ctx, tx, id, req.Body, req.Max); err != nil {
			return Stored{}, err
		}
	} else if _, err := tx.Exec(ctx, `DELETE FROM plumbline.job_artifact_part WHERE artifact_id = $1`, id); err != nil {
		// Parts of an earlier upload to the postgres store (a change of logStore.type).
		return Stored{}, err
	}
	truncated := res.Truncated || req.Truncated
	if _, err := tx.Exec(ctx, finalArtifactSQL, id, st.Type(), location, encoding,
		res.StoredBytes, res.RawBytes, res.SHA256[:], truncated, a.logDays); err != nil {
		return Stored{}, err
	}
	if req.Kind == KindDebugLog {
		if _, err := tx.Exec(ctx, debugLogPresentSQL, req.JobID, req.Attempt, req.RepoID); err != nil {
			return Stored{}, err
		}
	}
	if req.InTx != nil {
		if err := req.InTx(ctx, tx); err != nil {
			return Stored{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Stored{}, err
	}
	a.dropOld(ctx, id, old, st.Type(), location)
	res.Truncated = truncated
	return Stored{ArtifactID: id, Store: st.Type(), Location: location, PutResult: res}, nil
}

// target returns the store, location, encoding and key of an upload.
func (a *Artifacts) target(req PutRequest) (Store, string, string, string, error) {
	if err := CheckKey(req.LogKey); err != nil {
		return nil, "", "", "", err
	}
	switch req.Kind {
	case KindDebugLog:
		st := a.stores.Current()
		enc := EncodingIdentity
		if st.Type() == TypePostgres {
			enc = EncodingZstd
		}
		return st, st.Location(req.LogKey), enc, req.LogKey, nil
	case KindReport:
		key := ReportKey(req.LogKey)
		return a.stores.Postgres(), key, EncodingZstd, key, nil
	default:
		return nil, "", "", "", fmt.Errorf("logstore: unknown artifact kind %q", req.Kind)
	}
}

// oldObject is the stored object of an earlier upload of the same attempt.
type oldObject struct {
	store, location string
}

// begin is step 2 of Spec 3.5.4.
func (a *Artifacts) begin(ctx context.Context, db DB, req PutRequest, st Store, location, encoding string) (int64, *oldObject, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var id int64
	err = tx.QueryRow(ctx, beginArtifactSQL, req.JobID, req.Attempt, req.RepoID, req.Kind,
		st.Type(), location, encoding, a.logDays).Scan(&id)
	var old *oldObject
	switch {
	case err == nil:
	case errors.Is(err, pgx.ErrNoRows):
		var store, loc, state string
		if err := tx.QueryRow(ctx, lockArtifactSQL, req.JobID, req.Attempt, req.Kind).Scan(&id, &store, &loc, &state); err != nil {
			return 0, nil, err
		}
		if state == "stored" {
			old = &oldObject{store: store, location: loc}
		} else if _, err := tx.Exec(ctx, rewriteArtifactSQL, id, st.Type(), location, encoding, a.logDays); err != nil {
			return 0, nil, err
		}
	default:
		return 0, nil, err
	}
	return id, old, tx.Commit(ctx)
}

// dropOld deletes the object of an earlier stored upload that is not at the
// new address. The new data is committed; a failure only leaves an orphan,
// so it is a warning.
func (a *Artifacts) dropOld(ctx context.Context, id int64, old *oldObject, store, location string) {
	if old == nil || (old.store == store && old.location == location) || old.store == TypePostgres {
		// The final transaction replaced the parts of a postgres object.
		return
	}
	if err := a.stores.Delete(context.WithoutCancel(ctx), old.store, id, old.location); err != nil {
		a.log.Warn("logstore: the object of an earlier upload was not deleted",
			"artifactId", id, "store", old.store, "error", err.Error())
	}
}

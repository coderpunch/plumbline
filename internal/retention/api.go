package retention

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/queue"
)

// The cleanups of plumbline-api (Spec 3.6.3). They need no lease.
const (
	// inboxSQL: Spec 3.6.3 with $1 = retention.webhookInboxDays (the literal 7 days).
	inboxSQL = `DELETE FROM plumbline.webhook_inbox
 WHERE delivery_id IN (SELECT delivery_id FROM plumbline.webhook_inbox
                        WHERE received_at < now() - make_interval(days => $1)
                        ORDER BY received_at LIMIT 1000)`

	sessionSQL = `DELETE FROM plumbline.ui_session WHERE expires_at < now()`
	apiKeySQL  = `DELETE FROM plumbline.api_key
 WHERE LEAST(revoked_at, expires_at) < now() - interval '90 days'`

	// logExpireSelectSQL is the select of the log-expire task (Spec 3.6.3).
	// Design choice: "id > $1 AND (...)" extends the spec select with a
	// cursor within one run. A row whose object delete fails stays; without
	// the cursor, 100 such rows would fill each batch and block the log TTL
	// of all newer rows (Spec 3.6.2).
	logExpireSelectSQL = `SELECT id, store, location
  FROM plumbline.job_artifact
 WHERE id > $1
   AND ((state = 'stored'  AND expires_at < now())
     OR (state = 'writing' AND created_at < now() - interval '1 hour'))
 ORDER BY id
 LIMIT 100
   FOR UPDATE SKIP LOCKED`
	logExpirePartsSQL = `DELETE FROM plumbline.job_artifact_part WHERE artifact_id = $1`
	logExpireMarkSQL  = `UPDATE plumbline.job_artifact SET state = 'deleted', deleted_at = now() WHERE id = $1`
)

// SessionExpire is the work of the api task session-expire (Spec 3.6.3): it
// deletes the expired sessions and the API key rows that were revoked or
// expired more than 90 days ago, in one transaction.
func SessionExpire(ctx context.Context, pool *pgxpool.Pool) (Result, error) {
	res := newResult()
	ctx, cancel := context.WithTimeout(ctx, queue.RetentionBatchTimeout)
	defer cancel()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, sessionSQL)
		if err != nil {
			return err
		}
		res.Deleted[TargetUISession] = ct.RowsAffected()
		ct, err = tx.Exec(ctx, apiKeySQL)
		if err != nil {
			return err
		}
		res.Deleted[TargetAPIKey] = ct.RowsAffected()
		return nil
	})
	if err != nil {
		return newResult(), err
	}
	return res, nil
}

// InboxCleanup is the hourly delete of the inbox worker (Spec 3.6.3): it
// deletes the inbox rows older than retention.webhookInboxDays in batches
// of 1000, each batch one transaction, until a batch deletes no row. It
// returns the number of deleted rows.
func InboxCleanup(ctx context.Context, pool *pgxpool.Pool, days int) (int64, error) {
	if days < 1 {
		return 0, errors.New("retention: webhookInboxDays must be positive")
	}
	var total int64
	for {
		bctx, cancel := context.WithTimeout(ctx, queue.RetentionBatchTimeout)
		ct, err := pool.Exec(bctx, inboxSQL, days)
		cancel()
		if err != nil {
			return total, err
		}
		total += ct.RowsAffected()
		if ct.RowsAffected() == 0 {
			return total, nil
		}
	}
}

// DeleteFunc deletes the object of one job_artifact row from its log store:
// the Store.Delete of Spec 3.5.6 for the store type of the row ("postgres",
// "s3" or "filesystem"). A missing object is not an error.
type DeleteFunc func(ctx context.Context, store string, artifactID int64, location string) error

// LogExpire is the work of the api task log-expire (Spec 3.6.3). For each
// batch of at most 100 rows, one transaction locks the rows, deletes each
// object through del, deletes the parts and sets state = 'deleted'. A row
// whose object delete failed stays as it is for the next run; LogExpire
// goes on with the other rows and the next batches, and returns one error
// with the count of the failed rows and the first errors. It returns the
// number of deleted objects.
//
// Design choice: each batch starts after the largest id of the batch
// before, so the run walks each expired row once and ends at the first
// batch with fewer than LogExpireBatch rows, also when no delete of a batch
// worked.
func LogExpire(ctx context.Context, pool *pgxpool.Pool, del DeleteFunc) (int64, error) {
	var (
		total, after int64
		failed       int
		first        []error
	)
	for {
		b, err := logExpireBatch(ctx, pool, del, after)
		total += b.deleted
		failed += len(b.errs)
		for _, e := range b.errs {
			if len(first) < logExpireReportedErrors {
				first = append(first, e)
			}
		}
		if err != nil {
			return total, errors.Join(logExpireFailures(failed, first), err)
		}
		if b.selected < LogExpireBatch {
			return total, logExpireFailures(failed, first)
		}
		after = b.last
	}
}

// logExpireReportedErrors is the number of row errors that the error of one
// run gives in full. Design choice: the error goes into task.last_error, so
// it stays short when many rows fail.
const logExpireReportedErrors = 5

// logExpireFailures is the error of the failed object deletes of one run, or
// nil.
func logExpireFailures(failed int, first []error) error {
	if failed == 0 {
		return nil
	}
	return fmt.Errorf("log-expire: %d artifact objects not deleted, they stay for the next run; the first %d: %w",
		failed, len(first), errors.Join(first...))
}

type artifactRow struct {
	id       int64
	store    string
	location string
}

// batchResult is the result of one log-expire batch: the deleted objects,
// the selected rows, the largest selected id and the errors of the failed
// object deletes.
type batchResult struct {
	deleted  int64
	selected int
	last     int64
	errs     []error
}

func logExpireBatch(ctx context.Context, pool *pgxpool.Pool, del DeleteFunc, after int64) (batchResult, error) {
	ctx, cancel := context.WithTimeout(ctx, queue.RetentionBatchTimeout)
	defer cancel()
	var b batchResult
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		b = batchResult{last: after}
		rows, err := tx.Query(ctx, logExpireSelectSQL, after)
		if err != nil {
			return err
		}
		var list []artifactRow
		var a artifactRow
		if _, err := pgx.ForEachRow(rows, []any{&a.id, &a.store, &a.location}, func() error {
			list = append(list, a)
			return nil
		}); err != nil {
			return err
		}
		b.selected = len(list)
		for _, a := range list {
			b.last = max(b.last, a.id)
			if err := del(ctx, a.store, a.id, a.location); err != nil {
				b.errs = append(b.errs, fmt.Errorf("artifact %d: %w", a.id, err))
				continue
			}
			if _, err := tx.Exec(ctx, logExpirePartsSQL, a.id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, logExpireMarkSQL, a.id); err != nil {
				return err
			}
			b.deleted++
		}
		return nil
	})
	if err != nil {
		// The transaction rolled back: no row of the batch changed.
		return batchResult{selected: b.selected, errs: b.errs}, err
	}
	return b, nil
}

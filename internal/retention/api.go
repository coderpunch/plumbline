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

	logExpireSelectSQL = `SELECT id, store, location
  FROM plumbline.job_artifact
 WHERE (state = 'stored'  AND expires_at < now())
    OR (state = 'writing' AND created_at < now() - interval '1 hour')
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
// goes on with the other rows and returns the errors joined. It returns the
// number of deleted objects.
func LogExpire(ctx context.Context, pool *pgxpool.Pool, del DeleteFunc) (int64, error) {
	var (
		total int64
		errs  []error
	)
	for {
		n, rows, batchErrs, err := logExpireBatch(ctx, pool, del)
		total += n
		errs = append(errs, batchErrs...)
		if err != nil {
			return total, errors.Join(append(errs, err)...)
		}
		// A full batch with progress can have more rows; a batch without
		// progress would select the same failed rows again.
		if rows < LogExpireBatch || n == 0 {
			return total, errors.Join(errs...)
		}
	}
}

type artifactRow struct {
	id       int64
	store    string
	location string
}

func logExpireBatch(ctx context.Context, pool *pgxpool.Pool, del DeleteFunc) (deleted int64, selected int, errs []error, err error) {
	ctx, cancel := context.WithTimeout(ctx, queue.RetentionBatchTimeout)
	defer cancel()
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		deleted, selected, errs = 0, 0, nil
		rows, err := tx.Query(ctx, logExpireSelectSQL)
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
		selected = len(list)
		for _, a := range list {
			if err := del(ctx, a.store, a.id, a.location); err != nil {
				errs = append(errs, fmt.Errorf("artifact %d: %w", a.id, err))
				continue
			}
			if _, err := tx.Exec(ctx, logExpirePartsSQL, a.id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, logExpireMarkSQL, a.id); err != nil {
				return err
			}
			deleted++
		}
		return nil
	})
	if err != nil {
		return 0, selected, errs, err
	}
	return deleted, selected, errs, nil
}

package leader

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// fenceSQL is the fence of Spec 3.4.3. It runs as the first statement of each
// leader transaction, after SET LOCAL lock_timeout.
const fenceSQL = `SELECT 1
  FROM plumbline.leader_lease
 WHERE name = $1 AND holder = $2 AND epoch = $3 AND expires_at > now()
   FOR SHARE`

// sqlstateLockNotAvailable is the SQLSTATE of a lock_timeout (55P03).
const sqlstateLockNotAvailable = "55P03"

// WithFence runs fn in one transaction that starts with the fence of Section
// 3.4.3. It returns ErrNotLeader if the fence fails. The caller then stops all
// leader work (Spec 3.3.12). The lock_timeout is DefaultLockTimeout.
//
// Design choice: Spec 3.3.12 gives this function in the package store; the
// contract puts the Fence type in this package, so the function is here too.
func WithFence(ctx context.Context, pool *pgxpool.Pool, f Fence, fn func(pgx.Tx) error) error {
	return PoolFencer{Pool: pool}.WithFence(ctx, f, fn)
}

// PoolFencer is the Fencer of a pgx pool (Spec 3.4.3).
type PoolFencer struct {
	Pool *pgxpool.Pool
	// LockTimeout is the lock_timeout of the transaction; zero means
	// DefaultLockTimeout (2 s, Spec 3.4.1).
	LockTimeout time.Duration
}

// WithFence implements Fencer. fn runs only if the fence passed. The
// transaction commits if fn returns nil, else it rolls back and the error of
// fn is returned unchanged.
func (p PoolFencer) WithFence(ctx context.Context, f Fence, fn func(pgx.Tx) error) error {
	if !ValidLeaseName(f.Lease) || f.Holder == "" {
		return ErrNotLeader
	}
	lt := p.LockTimeout
	if lt <= 0 {
		lt = DefaultLockTimeout
	}
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// Spec 3.4.3: SET LOCAL lock_timeout = '2s'. SET takes no parameter, so
	// the value is formatted from the duration (an integer, never user text).
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", lt.Milliseconds())); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, fenceSQL, f.Lease, f.Holder, f.Epoch)
	if err != nil {
		return fenceErr(err)
	}
	found := rows.Next()
	rows.Close()
	if err := rows.Err(); err != nil {
		return fenceErr(err)
	}
	if !found {
		return ErrNotLeader
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// fenceErr maps a lock timeout of the fence statement to ErrNotLeader
// (Spec 3.4.3: "No row, or a lock timeout").
func fenceErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == sqlstateLockNotAvailable {
		return fmt.Errorf("%w: %s", ErrNotLeader, pgErr.Code)
	}
	return err
}

package leader

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/store"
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

// DefaultCallTimeout is the call timeout of a fenced transaction whose
// context has no deadline: "Other writes 10 s" of the table in Spec 3.3.12.
// A caller with its own call timeout (Claim 15 s, Retention batch 60 s)
// keeps it.
const DefaultCallTimeout = 10 * time.Second

// PoolFencer is the Fencer of a pgx pool (Spec 3.4.3).
type PoolFencer struct {
	Pool *pgxpool.Pool
	// LockTimeout is the lock_timeout of the transaction; zero means
	// DefaultLockTimeout (2 s, Spec 3.4.1).
	LockTimeout time.Duration
	// CallTimeout is the call timeout of a call whose context has no
	// deadline; zero means DefaultCallTimeout.
	CallTimeout time.Duration
}

// WithFence implements Fencer. fn runs only if the fence passed. The
// transaction commits if fn returns nil, else it rolls back and the error of
// fn is returned unchanged.
//
// Spec 3.4.3: "a fenced transaction must be short. The lock_timeout and the
// call timeouts of Section 3.3.12 limit it." The deadline of ctx (or
// CallTimeout when ctx has none) bounds the whole transaction: each
// statement that fn runs on tx ends at that deadline also when fn gives it a
// context without a deadline (Bound).
func (p PoolFencer) WithFence(ctx context.Context, f Fence, fn func(pgx.Tx) error) error {
	if !ValidLeaseName(f.Lease) || f.Holder == "" {
		return ErrNotLeader
	}
	lt := p.LockTimeout
	if lt <= 0 {
		lt = DefaultLockTimeout
	}
	if _, ok := ctx.Deadline(); !ok {
		ct := p.CallTimeout
		if ct <= 0 {
			ct = DefaultCallTimeout
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ct)
		defer cancel()
	}
	raw, err := p.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	tx, release := Bound(ctx, raw)
	defer release()
	defer store.Rollback(ctx, raw)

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
	return raw.Commit(ctx)
}

// Bound returns tx with each statement bounded by call, the context of the
// call that opened the transaction: a statement ends when its own context
// or call ends (Spec 3.3.12, Spec 3.4.3). So a callback that runs a
// statement with a context of its caller, which has no deadline, cannot
// hold the transaction and its locks past the call timeout. Savepoints of
// the returned Tx have the same bound. release frees the timers; the caller
// runs it when the transaction ended.
//
// Design choice: the bound is in the transaction, not only in the callback
// contexts, so that it holds for every leader write, also for a callback
// that closes over the context of its caller.
func Bound(call context.Context, tx pgx.Tx) (bounded pgx.Tx, release func()) {
	b := &bound{call: call}
	return &boundTx{Tx: tx, b: b}, b.release
}

// bound is the call context of one transaction and the cancel functions of
// its statement contexts.
type bound struct {
	call context.Context

	mu    sync.Mutex
	stops []func()
}

// ctx returns c bounded by the call: with the deadline of the call if it is
// earlier, and cancelled when the call is cancelled. The cancel runs at
// release, because the Rows of a Query read on with this context after
// Query returned.
func (b *bound) ctx(c context.Context) context.Context {
	var cancel context.CancelFunc
	if dl, ok := b.call.Deadline(); ok {
		c, cancel = context.WithDeadline(c, dl)
	} else {
		c, cancel = context.WithCancel(c)
	}
	stop := context.AfterFunc(b.call, cancel)
	b.mu.Lock()
	b.stops = append(b.stops, func() { stop(); cancel() })
	b.mu.Unlock()
	return c
}

func (b *bound) release() {
	b.mu.Lock()
	stops := b.stops
	b.stops = nil
	b.mu.Unlock()
	for _, s := range stops {
		s()
	}
}

// boundTx is a pgx.Tx (or a savepoint of one) whose statements have the
// bound b.
type boundTx struct {
	pgx.Tx
	b *bound
}

func (t *boundTx) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := t.Tx.Begin(t.b.ctx(ctx))
	if err != nil {
		return nil, err
	}
	return &boundTx{Tx: tx, b: t.b}, nil
}

func (t *boundTx) Commit(ctx context.Context) error   { return t.Tx.Commit(t.b.ctx(ctx)) }
func (t *boundTx) Rollback(ctx context.Context) error { return t.Tx.Rollback(t.b.ctx(ctx)) }

func (t *boundTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, src pgx.CopyFromSource) (int64, error) {
	return t.Tx.CopyFrom(t.b.ctx(ctx), table, columns, src)
}

func (t *boundTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return t.Tx.SendBatch(t.b.ctx(ctx), batch)
}

func (t *boundTx) Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error) {
	return t.Tx.Prepare(t.b.ctx(ctx), name, sql)
}

func (t *boundTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.Tx.Exec(t.b.ctx(ctx), sql, args...)
}

func (t *boundTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.Tx.Query(t.b.ctx(ctx), sql, args...)
}

func (t *boundTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.Tx.QueryRow(t.b.ctx(ctx), sql, args...)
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

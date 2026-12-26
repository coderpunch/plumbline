package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type rollbackTx struct {
	pgx.Tx
	calls int
	err   error
	left  time.Duration
}

func (tx *rollbackTx) Rollback(ctx context.Context) error {
	tx.calls++
	tx.err = ctx.Err()
	if end, ok := ctx.Deadline(); ok {
		tx.left = time.Until(end)
	}
	return nil
}

// A rollback works after the stop of the caller, and it has its own time
// limit.
func TestRollback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tx := &rollbackTx{}
	Rollback(ctx, tx)
	if tx.calls != 1 || tx.err != nil || tx.left <= 0 || tx.left > rollbackTimeout {
		t.Errorf("calls %d, context error %v, %s left; want one call with a context that ends within %s", tx.calls, tx.err, tx.left, rollbackTimeout)
	}
}

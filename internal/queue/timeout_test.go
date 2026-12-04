package queue_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/queue"
)

// TestCallTimeoutBoundsStatements: Spec 3.3.12 gives a timeout for each
// call ("Enqueue 10 s, Claim 15 s, Finalize 10 s for each attempt, Other
// writes 10 s"), and Spec 3.4.3 says "a fenced transaction must be short.
// The lock_timeout and the call timeouts of Section 3.3.12 limit it." The
// call timeout bounds each statement in the transaction, not only BEGIN and
// COMMIT: the callback gets the context of the call, and a statement with a
// context without a deadline is bounded too.
func TestCallTimeoutBoundsStatements(t *testing.T) {
	const limit = 300 * time.Millisecond
	s := setup(t)
	for _, c := range []struct {
		name string
		call func(fn func(context.Context, pgx.Tx) error) error
	}{
		{"fenced", func(fn func(context.Context, pgx.Tx) error) error {
			return s.q.FencedCall(ctx, limit, s.f, fn)
		}},
		{"without a fence", func(fn func(context.Context, pgx.Tx) error) error {
			return queue.TxCall(ctx, s.api, limit, fn)
		}},
	} {
		for _, own := range []bool{true, false} {
			name := c.name + "/context of the call"
			if !own {
				name = c.name + "/context without a deadline"
			}
			t.Run(name, func(t *testing.T) {
				var stmtErr error
				start := time.Now()
				err := c.call(func(cctx context.Context, tx pgx.Tx) error {
					if _, ok := cctx.Deadline(); !ok {
						t.Error("the callback context has no deadline")
					}
					if !own {
						cctx = context.Background()
					}
					_, stmtErr = tx.Exec(cctx, `SELECT pg_sleep(3)`)
					return stmtErr
				})
				if d := time.Since(start); d > limit+time.Second {
					t.Errorf("the call ended after %s, want about %s", d, limit)
				}
				if err == nil || stmtErr == nil {
					t.Fatalf("call = %v, statement = %v; want both to fail at the call timeout", err, stmtErr)
				}
			})
		}
	}
}

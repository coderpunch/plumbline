package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// rollbackTimeout is the most time that a rollback takes. After it, pgx
// closes the connection, and PostgreSQL then rolls the transaction back.
const rollbackTimeout = 10 * time.Second

// Rollback ends tx without a commit, also when ctx is done: a rollback with a
// context that is done would close the connection. After a commit it does
// nothing. A database that does not answer cannot hold the caller for longer
// than rollbackTimeout.
func Rollback(ctx context.Context, tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	_ = tx.Rollback(ctx)
}

package queue

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Listen runs LISTEN for the channels on one connection of pool and calls
// wake for each notification (ADR-004, I-06). It returns nil when ctx ends,
// or the error when the connection fails. The caller keeps its poll (5 s for
// the dispatcher, ADR-004) as the fallback for a LISTEN connection on a
// demoted primary, and calls Listen again after an error.
//
// The connection leaves the pool for the time of the call, so that no other
// user gets a connection that listens.
func Listen(ctx context.Context, pool *pgxpool.Pool, wake func(channel, payload string), channels ...string) error {
	if len(channels) == 0 {
		return errors.New("queue: listen without a channel")
	}
	pc, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := pc.Hijack()
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	for _, ch := range channels {
		if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{ch}.Sanitize()); err != nil {
			return err
		}
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		wake(n.Channel, n.Payload)
	}
}

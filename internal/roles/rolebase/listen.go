package rolebase

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// ListenRetry is the wait before LISTEN runs again after a connection error.
//
// Design choice: the 5 s poll of I-06; the poll of the workers covers the gap.
const ListenRetry = 5 * time.Second

// ListenTasks holds LISTEN plumbline_tasks and calls wake for each
// notification with the executor as the payload (I-06, Spec 4.10.3). It
// connects again after an error and wakes once after each new LISTEN,
// because a notification of the gap is lost (Spec 3.1.1). It returns when
// ctx ends.
func ListenTasks(ctx context.Context, pool *pgxpool.Pool, executor model.TaskExecutor, wake func(), log *slog.Logger) {
	first := true
	for ctx.Err() == nil {
		if !first {
			wake()
		}
		first = false
		err := queue.Listen(ctx, pool, func(_, payload string) {
			// PayloadResync: one poll after each new LISTEN (Spec 3.1.1).
			if payload == string(executor) || payload == queue.PayloadResync {
				wake()
			}
		}, queue.ChannelTasks)
		if ctx.Err() != nil {
			return
		}
		log.Warn("LISTEN plumbline_tasks failed; the poll covers the gap", "error", fmt.Sprint(err))
		t := time.NewTimer(ListenRetry)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

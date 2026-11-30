package inbox

import (
	"context"
	"testing"
)

// TestCleanupDone (Spec 3.6.3, Spec 10.4.4, D-14): the hourly inbox cleanup
// gives the number of deleted rows and its error to Options.CleanupDone, so
// the api role counts them in plumbline_retention_deleted_total
// (target webhook_inbox) and sets the last-success time of the task
// inbox-cleanup.
func TestCleanupDone(t *testing.T) {
	type done struct {
		n   int64
		err error
	}
	var got []done
	e := newTEnv(t, func(o *Options) {
		o.CleanupDone = func(n int64, err error) { got = append(got, done{n, err}) }
	})
	e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body, received_at)
SELECT 'old-' || g, 'push', '\x7b7d', now() - interval '8 days' FROM generate_series(1, 3) g`)
	e.w.cleanup(context.Background())
	if len(got) != 1 || got[0].n != 3 || got[0].err != nil {
		t.Fatalf("CleanupDone calls %+v, want one with 3 rows and no error", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.w.cleanup(ctx)
	if len(got) != 2 || got[1].err == nil {
		t.Fatalf("CleanupDone calls %+v, want a second one with the error of the ended context", got)
	}
}

package inbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestRecheckJitter: the repeat of the checks at a start spreads the checks
// over the recheck time, so that they, and their second checks, do not all
// fall due at the same time (Spec 4.5.2, design choice of
// recheckRecentPushes).
func TestRecheckJitter(t *testing.T) {
	if got := recheckJitter(0); got != 0 {
		t.Errorf("recheckJitter(0) = %v, want 0", got)
	}
	const d = time.Minute
	seen := map[time.Duration]bool{}
	for range 100 {
		j := recheckJitter(d)
		if j < 0 || j >= d {
			t.Fatalf("recheckJitter(%v) = %v, want in [0, %v)", d, j, d)
		}
		seen[j] = true
	}
	if len(seen) < 2 {
		t.Errorf("recheckJitter gave the same delay 100 times: %v", seen)
	}
}

// TestRecentPushesSpread: the checks of the recent pushes do not all fall due
// at the same time after a start (Spec 4.5.2). With random delays, 30 checks
// need less than half of the recheck time only once in 10 million runs.
func TestRecentPushesSpread(t *testing.T) {
	const pushes, recheck = 30, time.Second
	var log logBuffer
	e := newTEnv(t, func(o *Options) {
		o.Timing.SuspectRecheck = recheck
		o.Log = log.logger()
	})
	for i := range pushes {
		e.deliverMapped(fmt.Sprintf("d%d", i), "push", "", pushBody(t, repoPID, "main", sha, bot, "x"))
	}
	e.w.recheckRecentPushes(context.Background())
	e.w.Wait()
	var times []time.Time
	for _, line := range log.lines("suspect push: ") {
		text, _, _ := strings.Cut(strings.TrimPrefix(line, "time="), " ")
		at, err := time.Parse(time.RFC3339, text)
		if err != nil {
			t.Fatal(err)
		}
		times = append(times, at)
	}
	if len(times) != pushes {
		t.Fatalf("%d suspect pushes, want %d", len(times), pushes)
	}
	slices.SortFunc(times, time.Time.Compare)
	if d := times[pushes-1].Sub(times[0]); d < recheck/2 {
		t.Errorf("all checks ended in %v, want more than %v", d, recheck/2)
	}
}

// startTracer runs before each statement.
type startTracer func(sql string)

func (f startTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	f(d.SQL)
	return ctx
}

func (startTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestPushesOfOldReplica: in a rolling update, an old replica maps pushes after
// the start of the new one, and its end drops their checks. The new worker
// reads the recent pushes one more time, so they count (Spec 4.5.2).
func TestPushesOfOldReplica(t *testing.T) {
	var log logBuffer
	e := newTEnv(t, func(o *Options) {
		// The second read is 1 s after the start.
		o.Timing = Timing{SuspectRecheck: 10 * time.Millisecond, SuspectLookback: 60 * time.Second, RowTimeout: 59 * time.Second, Poll: time.Hour}
		o.Log = log.logger()
	})
	var reads atomic.Int32
	stopped := make(chan struct{})
	release := sync.OnceFunc(func() { close(stopped) })
	defer release() // also after a failure
	e.setPool(func(cfg *pgxpool.Config) {
		cfg.ConnConfig.Tracer = startTracer(func(sql string) {
			if sql == recentPushesSQL && reads.Add(1) == 2 {
				<-stopped
			}
		})
	})
	// mapped inserts a push that the old replica maps at start plus after.
	var start time.Time
	e.Scan(`SELECT now()`, nil, &start)
	mapped := func(id string, after time.Duration) {
		e.deliverMapped(id, "push", "", pushBody(t, repoPID, "main", sha, bot, "x"))
		e.Exec(`UPDATE plumbline.webhook_inbox SET processed_at = $2 WHERE delivery_id = $1`, id, start.Add(after))
	}
	mapped("before the start", 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.w.Run(ctx) }()
	waitFor(t, func() bool { return len(log.lines("before the start")) == 1 })
	mapped("open at the start", -3*time.Second) // the first read did not see its map
	mapped("after the start", time.Second/2)
	release()
	for _, id := range []string{"open at the start", "after the start"} {
		waitFor(t, func() bool { return len(log.lines(id)) == 1 })
	}
	cancel()
	if err := receive(t, done, "Run does not end"); err != nil {
		t.Error(err)
	}
}

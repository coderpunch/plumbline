package inbox

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestSuspectCheckRetriesErrors: Spec 4.5.2 (IT-07, TM-28): only a miss of
// the second check counts, and the worker does not drop a check. An error
// of the merge query (a statement timeout, a CNPG switchover, Spec
// 10.10.15) decides nothing: the worker repeats the second check after the
// recheck time until it gives an answer. A later miss counts one time; a
// later merge counts nothing; an error never counts.
func TestSuspectCheckRetriesErrors(t *testing.T) {
	cases := []struct {
		name      string
		fail      map[int]bool // merge query calls (0 based) that fail
		merge     bool         // the inbox has the merged bot pull request
		wantCount float64
		wantCalls int
	}{
		{"second check fails, then a miss", map[int]bool{1: true}, false, 1, 3},
		{"second and third checks fail, then a miss", map[int]bool{1: true, 2: true}, false, 1, 4},
		{"first and second checks fail, then the merge", map[int]bool{0: true, 1: true}, true, 0, 3},
		{"first three checks fail, then the merge", map[int]bool{0: true, 1: true, 2: true}, true, 0, 4},
		{"no error, a miss", nil, false, 1, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newTEnv(t, func(o *Options) { o.Timing.SuspectRecheck = 10 * time.Millisecond })
			if c.merge {
				e.deliver("pr", "pull_request", closedPRBody(t, repoPID, true, "abc", "renovate/x", human), 0)
				e.Exec(`UPDATE plumbline.webhook_inbox SET action = 'closed', result = 'mapped', processed_at = now() WHERE delivery_id = 'pr'`)
			}
			var (
				mu    sync.Mutex
				calls int
			)
			orig := e.w.mergeQuery
			e.w.mergeQuery = func(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
				mu.Lock()
				i := calls
				calls++
				mu.Unlock()
				if c.fail[i] {
					return nil, errors.New("canceling statement due to statement timeout")
				}
				return orig(ctx, sql, args...)
			}
			b, err := loadBot(context.Background(), e.pool)
			if err != nil {
				t.Fatal(err)
			}
			e.w.startSuspectCheck(context.Background(), pushCandidate{
				deliveryID: "push", receivedAt: time.Now(), repoID: repoPID, repoName: "coderpunch/app",
				after: "abc", bot: b, prefixes: []string{"renovate/"},
			}, 0)
			e.w.Wait()
			if got := counterValue(t, e.suspect); got != c.wantCount {
				t.Errorf("suspect pushes %v, want %v", got, c.wantCount)
			}
			if calls != c.wantCalls {
				t.Errorf("merge queries %d, want %d", calls, c.wantCalls)
			}
		})
	}
}

// TestSuspectCheckStopsAtCancel: a check that waits for a repeat after an
// error ends when the context of the worker ends, and counts nothing (the
// repeat at the next start covers it, Spec 4.5.2).
func TestSuspectCheckStopsAtCancel(t *testing.T) {
	e := newTEnv(t, func(o *Options) { o.Timing.SuspectRecheck = 10 * time.Millisecond })
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	e.w.mergeQuery = func(context.Context, string, ...any) (pgx.Rows, error) {
		once.Do(cancel)
		return nil, errors.New("connection reset")
	}
	e.w.startSuspectCheck(ctx, pushCandidate{deliveryID: "push", receivedAt: time.Now(), repoID: repoPID, after: "abc"}, 0)
	done := make(chan struct{})
	go func() { e.w.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("check did not end at cancel")
	}
	if got := counterValue(t, e.suspect); got != 0 {
		t.Errorf("suspect pushes %v, want 0", got)
	}
}

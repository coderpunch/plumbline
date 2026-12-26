package inbox

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/platform"
)

// countReads counts the reads of the closed pull requests.
func (e *tenv) countReads() *atomic.Int32 {
	var n atomic.Int32
	query := e.w.mergeQuery
	e.w.mergeQuery = func(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
		n.Add(1)
		return query(ctx, sql, args...)
	}
	return &n
}

// TestChecksShareRead: all checks that wait at the same time share one read
// of the closed pull requests, and each push gets its own answer (Spec
// 4.5.2). Thus the checks of a burst do not read the same rows again and
// again.
func TestChecksShareRead(t *testing.T) {
	// The time slot starts 5 minutes before the pushes, so the read also has
	// rows that are outside the window of a push.
	pushed := time.Now().Truncate(DefaultSuspectWindow).Add(5 * time.Minute)
	cases := []struct {
		name   string
		repo   int64 // of the push
		merged bool
		head   string
		author map[string]any
		after  time.Duration // from the push to the pull request
		want   bool
	}{
		{"by the bot", repoPID, true, "feature", bot, 0, true},
		{"on a bot branch", repoPID, true, "renovate/x", human, 0, true},
		{"on an automerge branch", repoPID, true, "auto", human, 0, true},
		{"of a human", repoPID, true, "feature", human, 0, false},
		{"without a head branch", repoPID, true, "", human, 0, false},
		{"not merged", repoPID, false, "renovate/x", human, 0, false},
		{"in another repository", 777, true, "renovate/x", human, 0, false},
		{"at the start of the window", repoPID, true, "renovate/x", human, -DefaultSuspectWindow, true},
		{"before the window", repoPID, true, "renovate/x", human, -DefaultSuspectWindow - time.Second, false},
		{"at the end of the window", repoPID, true, "renovate/x", human, DefaultSuspectWindow, true},
		{"after the window", repoPID, true, "renovate/x", human, DefaultSuspectWindow + time.Second, false},
	}
	e := newTEnv(t, nil)
	e.Exec(`INSERT INTO plumbline.repo_report (repo_id, job_id, automerge_branches) VALUES ($1, gen_random_uuid(), '{auto,""}')`, e.repoID)
	reads := e.countReads()
	e.w.checks <- struct{}{} // another read runs
	got := make([]chan bool, len(cases))
	for i, c := range cases {
		id := fmt.Sprintf("pr%d", i)
		e.deliverMapped(id, "pull_request", "closed", closedPRBody(t, repoPID, c.merged, fmt.Sprintf("%040d", i), c.head, c.author))
		e.Exec(`UPDATE plumbline.webhook_inbox SET received_at = $2 WHERE delivery_id = $1`, id, pushed.Add(c.after))
		got[i] = make(chan bool, 1)
		go func() {
			ok, err := e.w.explained(context.Background(), pushCandidate{receivedAt: pushed, repoID: c.repo,
				after: fmt.Sprintf("%040d", i), bot: platform.Bot{UserID: botID, Login: botLogin}, prefixes: []string{"renovate/"}})
			if err != nil {
				t.Error(err)
			}
			got[i] <- ok
		}()
	}
	waitFor(t, func() bool {
		e.w.readsMu.Lock()
		defer e.w.readsMu.Unlock()
		for _, rd := range e.w.reads {
			return len(rd.pushes) == len(cases)
		}
		return false
	})
	<-e.w.checks
	for i, c := range cases {
		if ok := <-got[i]; ok != c.want {
			t.Errorf("merge %s: explained %v, want %v", c.name, ok, c.want)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("%d reads, want 1 for all %d checks", n, len(cases))
	}
}

// TestCheckNeedsNewRead: a check does not join a read that already started,
// because that read can miss a delivery that is in the inbox now. It waits for
// the next read: only one runs at a time (Spec 4.5.2). The time of the second
// check of a push is far away, so only the first one can find the merge.
func TestCheckNeedsNewRead(t *testing.T) {
	entered, leave := make(chan struct{}, 10), make(chan struct{})
	release := sync.OnceFunc(func() { close(leave) })
	defer release() // also after a failure
	e := newTEnv(t, func(o *Options) {
		o.Timing.SuspectRecheck = time.Hour
		o.Mapper = hookMapper{parsed: func(d platform.Delivery, _ []byte) {
			if d.ID == "pr1" {
				entered <- struct{}{}
				<-leave
			}
		}}
	})
	reads := e.countReads()
	push := func(after string) pushCandidate {
		return pushCandidate{receivedAt: time.Now(), repoID: repoPID, after: after, prefixes: []string{"renovate/"}}
	}
	e.deliverMapped("pr1", "pull_request", "closed", closedPRBody(t, repoPID, true, "abc", "renovate/x", human))
	e.w.startSuspectCheck(context.Background(), push("abc"), 0)
	receive(t, entered, "the first check does not read")
	e.deliverMapped("pr2", "pull_request", "closed", closedPRBody(t, repoPID, true, "def", "renovate/y", human))
	e.w.startSuspectCheck(context.Background(), push("def"), 0)
	waitFor(t, func() bool { // the second check waits for a read of its own
		e.w.readsMu.Lock()
		defer e.w.readsMu.Unlock()
		return len(e.w.reads) == 1
	})
	time.Sleep(50 * time.Millisecond)
	if n := reads.Load(); n != 1 {
		t.Errorf("%d reads at the same time, want 1", n)
	}
	release()
	done := make(chan struct{})
	go func() { e.w.Wait(); close(done) }()
	receive(t, done, "a check did not find its merge")
	if n := reads.Load(); n != 2 {
		t.Errorf("%d reads, want 2", n)
	}
	if got := counterValue(t, e.suspect); got != 0 {
		t.Errorf("suspect pushes %v, want 0", got)
	}
}

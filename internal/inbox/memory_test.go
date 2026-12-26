package inbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coderpunch/plumbline/internal/platform"
)

const (
	mib     = 1 << 20
	maxBody = 25 * mib // the cap of the webhook role (Spec 4.5.1 step 1)
	sha     = "0123456789abcdef0123456789abcdef01234567"
)

// liveMiB is the live memory: the heap and the stacks. Two more collections
// empty the pools of package sync, which keep a buffer for one collection
// longer.
func liveMiB() float64 {
	var m runtime.MemStats
	for range 3 {
		runtime.GC()
	}
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc+m.StackInuse) / mib
}

// peak keeps the largest live memory above a base.
type peak struct {
	mu        sync.Mutex
	base, max float64
	at        string
}

func (p *peak) measure(at string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v := liveMiB() - p.base; v > p.max {
		p.max, p.at = v, at
	}
}

func (p *peak) check(t *testing.T, limit float64) {
	t.Helper()
	t.Logf("peak %.1f MiB (%s), limit %v MiB", p.max, p.at, limit)
	if p.max > limit {
		t.Errorf("peak %.1f MiB (%s), want at most %v MiB", p.max, p.at, limit)
	}
}

// padded is the JSON object body with spaces up to n bytes.
func padded(body []byte, n int) []byte {
	return append(bytes.Clone(body), bytes.Repeat([]byte{' '}, n-len(body))...)
}

// largestPush is a push of the bot to the default branch with maxBody bytes
// and with as many file names, and as long texts, as Parse keeps (Spec 4.5.3
// "Limits of a payload").
func largestPush(t *testing.T) []byte {
	names := make([]string, 100_000)
	for i := range names {
		names[i] = fmt.Sprintf("%039d", i) // 41 bytes of JSON: 4 MiB for all
	}
	b := payload(t, map[string]any{
		"ref": "refs/heads/main", "after": strings.Repeat("a", 2*mib-4096), "deleted": false,
		"commits":      []any{map[string]any{"added": names}},
		"repository":   repoJSON(repoPID, "coderpunch/app"),
		"installation": installationJSON(instKnown, "coderpunch"),
		"sender":       bot,
	})
	return padded(b, maxBody)
}

// largestClosedPR is a closed pull request with the largest body that a check
// reads, and with as much text as Parse keeps.
func largestClosedPR(t *testing.T) []byte {
	b := closedPRBody(t, repoPID, true, "fff", "renovate/x", human)
	return bytes.Replace(b, []byte(`"head":{"ref":"`), []byte(`"title":"`+strings.Repeat("t", maxMergeBody-len(b)-len(`"title":"",`))+`","head":{"ref":"`), 1)
}

// deliverMapped inserts a row that a worker mapped just now.
func (e *tenv) deliverMapped(id, event, action string, body []byte) {
	e.T.Helper()
	e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body, action, result, processed_at)
VALUES ($1, $2, $3, $4, 'mapped', now())`, id, event, body, action)
}

// TestInboxMemory: the worker needs at most 50 MiB (Spec 10.2.5) when all of
// this happens at the same time: the map of the largest push, for a
// repository with the most package files and automerge branches that the
// ingest stores; a check that parses the largest closed pull request; and as
// many waiting checks as there can be. The limit has 2 MiB for the noise of
// the measurement.
func TestInboxMemory(t *testing.T) {
	var p peak
	entered := make(chan struct{}, maxWaitingChecks) // a check that holds a body
	leave := make(chan struct{})
	m := hookMapper{
		parsed: func(d platform.Delivery, body []byte) {
			if d.Event == "pull_request" {
				entered <- struct{}{}
				<-leave
			} else {
				p.measure("after the parse of the push")
			}
			runtime.KeepAlive(body)
		},
		mapped: func(string) { p.measure("before the map of the push") },
	}
	e := newTEnv(t, func(o *Options) { o.Mapper = m })
	e.Exec(`UPDATE plumbline.repo SET package_files = (SELECT array_agg(lpad(n::text, 209, 'p')) FROM generate_series(1, 10000) n)
 WHERE id = $1`, e.repoID)
	e.Exec(`INSERT INTO plumbline.repo_report (repo_id, job_id, automerge_branches)
SELECT $1, gen_random_uuid(), array_agg(lpad(n::text, 255, 'x')) FROM generate_series(1, 1000) n`, e.repoID)
	e.deliverMapped("pr", "pull_request", "closed", largestClosedPR(t))
	e.deliver("big", "push", largestPush(t), time.Minute)
	e.deliverMapped("small", "ping", "", []byte("{}")) // the driver keeps the last parameters
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p.base = liveMiB()
	for i := range suspectChecks {
		e.w.startSuspectCheck(ctx, longestCandidate(i), 0)
		<-entered // the next check cannot join this read
	}
	for i := range maxWaitingChecks - suspectChecks {
		e.w.startSuspectCheck(ctx, longestCandidate(i), time.Hour)
	}
	p.measure("all checks")
	go func() {
		defer cancel() // also after a failure: the check of the push waits for a place
		waitFor(t, func() bool { return e.state("big").processed })
	}()
	if ok, err := e.w.ProcessOne(ctx); !ok || err != nil {
		t.Errorf("ProcessOne: %v %v", ok, err)
	}
	close(leave)
	e.w.Wait()
	if s := e.state("big"); !s.processed || str(s.result) == "failed" {
		t.Errorf("the push: %+v", s)
	}
	p.check(t, 52)
}

// longestCandidate is the candidate of a push with long texts, each in memory
// of its own.
func longestCandidate(i int) pushCandidate {
	long := strings.Repeat("x", 64<<10)
	ev := platform.Event{
		Repo:   &platform.RepoRef{PlatformID: repoPID, FullName: strings.Clone(long), DefaultBranch: "main"},
		Sender: platform.Actor{ID: botID},
		Push:   &platform.PushEvent{Ref: "refs/heads/main", After: strings.Clone(long)},
	}
	r := row{deliveryID: strings.Repeat("d", 124) + fmt.Sprintf("%04d", i), receivedAt: time.Now()}
	return *suspectCandidate(r, ev, platform.Bot{UserID: botID, Login: botLogin}, platform.RepoView{BranchPrefix: "deps/"}, baseSettings().Map)
}

// TestWaitingChecksAreSmall: a check that waits for its second try keeps no
// automerge branches (Spec 4.5.2): up to 1000 branches with 255 bytes each.
// The check reads them when it runs.
func TestWaitingChecksAreSmall(t *testing.T) {
	const pushes = 100
	e := newTEnv(t, func(o *Options) {
		o.Timing.SuspectRecheck = time.Hour
		o.Mapper = hookMapper{} // fakeMapper keeps each RepoView
	})
	e.Exec(`INSERT INTO plumbline.repo_report (repo_id, job_id, automerge_branches)
SELECT $1, gen_random_uuid(), array_agg(lpad(n::text, 255, 'x')) FROM generate_series(1, 1000) n`, e.repoID)
	for i := range pushes {
		e.deliver(fmt.Sprintf("d%d", i), "push", pushBody(t, repoPID, "main", sha, bot, "x"), 0)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := peak{base: liveMiB()}
	if n, err := e.w.Drain(ctx); n != pushes || err != nil {
		t.Fatalf("Drain: %d %v", n, err)
	}
	time.Sleep(100 * time.Millisecond)
	waitFor(t, func() bool { return len(e.w.checks) == 0 })
	if n := len(e.w.waiting); n != pushes {
		t.Fatalf("%d checks wait, want %d", n, pushes)
	}
	p.measure("100 waiting checks")
	cancel()
	e.w.Wait()
	p.check(t, 5)
}

// TestMapWaitsForChecks: when 1000 checks wait, the map waits too, and it
// drops no check (Spec 4.5.2). The row of the push is finished before the
// wait, so the wait holds no row and no connection.
func TestMapWaitsForChecks(t *testing.T) {
	const checks = 1000
	var log logBuffer
	e := newTEnv(t, func(o *Options) {
		o.Timing.SuspectRecheck = time.Hour
		o.Log = log.logger()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, endFirst := context.WithCancel(ctx)
	defer endFirst()
	p := peak{base: liveMiB()}
	e.w.startSuspectCheck(first, longestCandidate(0), time.Hour)
	for i := range checks - 1 {
		e.w.startSuspectCheck(ctx, longestCandidate(i), time.Hour)
	}
	p.measure("all waiting checks")
	p.check(t, 8)

	e.deliver("d", "push", pushBody(t, repoPID, "main", sha, bot, "x"), 0)
	done := make(chan error, 1)
	go func() {
		_, err := e.w.ProcessOne(ctx)
		done <- err
	}()
	waitFor(t, func() bool { return e.state("d").processed })
	waitFor(t, func() bool { return e.pool.Stat().AcquiredConns() == 0 })
	select {
	case err := <-done:
		t.Fatalf("the map did not wait for a check: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	endFirst()
	if err := receive(t, done, "the map did not go on after the end of a check"); err != nil {
		t.Error(err)
	}
	if n := len(e.w.waiting); n != checks {
		t.Errorf("%d checks wait, want %d: the last push has no check", n, checks)
	}
	if n := len(log.lines("the map waits too")); n != 1 {
		t.Errorf("%d warnings, want 1", n)
	}
	cancel()
	e.w.Wait()
}

// TestRecentPushesOneBody: at its start the worker reads the recent pushes one
// at a time, also when each has the largest body, and it checks each of them
// (Spec 4.5.2).
func TestRecentPushesOneBody(t *testing.T) {
	const pushes = 4
	var p peak
	e := newTEnv(t, func(o *Options) {
		o.Mapper = hookMapper{parsed: func(_ platform.Delivery, body []byte) {
			p.measure("in the recheck")
			runtime.KeepAlive(body)
		}}
	})
	body := largestPush(t)
	for i := range pushes {
		e.deliverMapped(fmt.Sprintf("d%d", i), "push", "", body)
	}
	body = nil
	e.deliverMapped("small", "ping", "", []byte("{}")) // the driver keeps the last parameters
	p.base = liveMiB()
	e.w.recheckRecentPushes(context.Background())
	e.w.Wait()
	p.check(t, 45)
	if got := counterValue(t, e.suspect); got != pushes {
		t.Errorf("suspect pushes %v, want %v", got, pushes)
	}
}

// TestOneBody: the map of a row and the repeat of the checks at the start do
// not have a body in memory at the same time (Spec 4.5.2 "Memory"). The map
// waits at most the time of one row.
func TestOneBody(t *testing.T) {
	entered, leave := make(chan string, 2), make(chan struct{})
	e := newTEnv(t, func(o *Options) {
		o.Mapper = hookMapper{parsed: func(d platform.Delivery, _ []byte) {
			entered <- d.ID
			<-leave
		}}
	})
	e.deliverMapped("recent", "push", "", pushBody(t, repoPID, "main", sha, human, "x"))
	e.deliver("new", "push", pushBody(t, repoPID, "main", sha, human, "x"), 0)
	e.w.recheckRecentPushes(context.Background())
	if id := <-entered; id != "recent" {
		t.Fatalf("the first body is of %q", id)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.w.ProcessOne(context.Background())
		done <- err
	}()
	select {
	case id := <-entered:
		t.Errorf("the body of %q is in memory at the same time", id)
	case <-time.After(300 * time.Millisecond):
	}
	close(leave)
	if err := <-done; err != nil {
		t.Error(err)
	}
	e.w.Wait()
}

// TestRecentPushTimeout: a repeat that waits for the database does not stop
// the map for longer than the time of one row, and it tries the push again.
func TestRecentPushTimeout(t *testing.T) {
	var log logBuffer
	e := newTEnv(t, func(o *Options) {
		o.Timing.RowTimeout = 200 * time.Millisecond
		o.Timing.SuspectRecheck = 50 * time.Millisecond
		o.Log = log.logger()
	})
	e.deliverMapped("recent", "push", "", pushBody(t, repoPID, "main", sha, bot, "x"))
	e.Exec(`BEGIN`)
	defer e.Exec(`ROLLBACK`) // also after a failure
	e.Exec(`LOCK TABLE plumbline.repo`)
	e.w.recheckRecentPushes(context.Background())
	waitFor(t, func() bool { return len(log.lines("reading the recent pushes failed, retry")) > 0 })
	if !e.w.body.TryLock() {
		t.Error("the map cannot go on")
	} else {
		e.w.body.Unlock()
	}
	e.Exec(`ROLLBACK`)
	e.w.Wait()
	if got := counterValue(t, e.suspect); got != 1 {
		t.Errorf("suspect pushes %v, want 1", got)
	}
}

// TestPushAboveLimit: a push with more file names than the parser keeps
// starts a run, and the log says why (Spec 4.5.3 "Limits of a payload").
func TestPushAboveLimit(t *testing.T) {
	var log logBuffer
	e := newTEnv(t, func(o *Options) {
		o.Log = log.logger()
		o.Mapper = hookMapper{}
	})
	for i, id := range []string{"at the limit", "above the limit"} {
		names := slices.Repeat([]string{"x"}, 100_000+i)
		e.deliver(id, "push", pushBody(t, repoPID, "main", sha, human, names...), time.Minute)
		e.process()
	}
	if s := e.state("at the limit"); str(s.result) != "ignored" {
		t.Errorf("at the limit: result %s, want ignored: no name is a package file", str(s.result))
	}
	if s := e.state("above the limit"); str(s.result) != "mapped" || len(e.jobs.reqs) != 1 {
		t.Errorf("above the limit: result %s, %d jobs; want mapped and 1", str(s.result), len(e.jobs.reqs))
	}
	if lines := log.lines("the file lists of a push are above a limit"); len(lines) != 1 || !strings.Contains(lines[0], `"above the limit"`) {
		t.Errorf("warnings %q, want one for the second push", lines)
	}
}

// TestRecentPushesAll: the worker checks each recent push at its start, also
// when they need more than one page and when the database fails first (Spec
// 4.5.2: "The worker does not drop a check"). A page has at most 1000 IDs.
func TestRecentPushesAll(t *testing.T) {
	const page, pushes = 1000, 1050
	var log logBuffer
	e := newTEnv(t, func(o *Options) {
		o.Timing.SuspectRecheck = 50 * time.Millisecond
		o.Log = log.logger()
	})
	e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body, result, processed_at)
SELECT 'd' || n, 'push', $1, 'mapped', now() FROM generate_series(1, $2::int) n`,
		pushBody(t, repoPID, "main", sha, bot, "x"), pushes)
	var start time.Time
	began := time.Now()
	if n, err := e.w.recheckPage(context.Background(), began, &start, 0); n != page || err != nil {
		t.Errorf("the first page has %d pushes (%v), want %d", n, err, page)
	}
	// A push that the worker maps now does not move the rows of the pages: it
	// gets its check from the map.
	e.deliverMapped("new", "push", "", pushBody(t, repoPID, "main", sha, bot, "x"))
	if n, err := e.w.recheckPage(context.Background(), began, &start, page); n != pushes-page || err != nil {
		t.Errorf("the second page has %d pushes (%v), want %d", n, err, pushes-page)
	}
	e.w.Wait()
	first := counterValue(t, e.suspect)
	if first != pushes {
		t.Errorf("%v suspect pushes in two pages, want %d", first, pushes)
	}
	e.Exec(`DELETE FROM plumbline.webhook_inbox WHERE delivery_id = 'new'`)
	e.Exec(`ALTER TABLE plumbline.platform RENAME TO gone`)
	e.w.recheckRecentPushes(context.Background())
	waitFor(t, func() bool { return len(log.lines("reading the recent pushes failed, retry")) > 0 })
	e.Exec(`ALTER TABLE plumbline.gone RENAME TO platform`)
	e.w.Wait()
	if got := counterValue(t, e.suspect) - first; got != pushes {
		t.Errorf("suspect pushes %v, want %v", got, pushes)
	}
}

// TestRecentPushError: after an error at one push of a page, the worker goes on
// with this push. It does not check the pushes before it again (Spec 4.5.2).
func TestRecentPushError(t *testing.T) {
	const pushes = 3
	var log logBuffer
	var e *tenv
	reads := 0
	e = newTEnv(t, func(o *Options) {
		o.Timing.SuspectRecheck = 50 * time.Millisecond
		o.Log = log.logger()
		o.Mapper = hookMapper{parsed: func(platform.Delivery, []byte) {
			if reads++; reads == 2 { // the read of the repository comes next
				e.Exec(`ALTER TABLE plumbline.repo RENAME TO gone`)
			}
		}}
	})
	for i := range pushes {
		e.deliverMapped(fmt.Sprintf("d%d", i), "push", "", pushBody(t, repoPID, "main", sha, bot, "x"))
	}
	e.w.recheckRecentPushes(context.Background())
	waitFor(t, func() bool { return len(log.lines("reading the recent pushes failed, retry")) > 0 })
	e.Exec(`ALTER TABLE plumbline.gone RENAME TO repo`)
	e.w.Wait()
	counts := log.suspects()
	for i := range pushes {
		if id := fmt.Sprintf("d%d", i); counts[id] != 1 {
			t.Errorf("%s: %d checks counted, want 1", id, counts[id])
		}
	}
}

// TestMapDuringRecheck: when the worker starts while all places for checks are
// in use, the repeat of the recent pushes waits in the background, and the map
// goes on (Spec 4.5.2).
func TestMapDuringRecheck(t *testing.T) {
	e := newTEnv(t, func(o *Options) { o.Timing.SuspectRecheck = 10 * time.Millisecond })
	for range maxWaitingChecks {
		e.w.waiting <- struct{}{}
	}
	e.deliverMapped("recent", "push", "", pushBody(t, repoPID, "main", sha, bot, "x"))
	e.deliver("new", "push", pushBody(t, repoPID, "main", sha, human, "x"), 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.w.Run(ctx) }()
	waitFor(t, func() bool { return e.state("new").processed })
	if got := counterValue(t, e.suspect); got != 0 {
		t.Errorf("%v suspect pushes without a place for the check", got)
	}
	<-e.w.waiting
	waitFor(t, func() bool { return counterValue(t, e.suspect) == 1 })
	cancel()
	if err := receive(t, done, "Run does not end"); err != nil {
		t.Error(err)
	}
}

// TestWarningForEachLimit: the log has one warning each time that the checks
// reach their limit, and not one for each push that waits (Spec 4.5.2).
func TestWarningForEachLimit(t *testing.T) {
	var log logBuffer
	e := newTEnv(t, func(o *Options) { o.Log = log.logger() })
	for range maxWaitingChecks {
		e.w.waiting <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	warnings := func() int { return len(log.lines("the map waits too")) }
	for phase := 1; phase <= 2; phase++ {
		started := make(chan struct{}, 2)
		for range 2 {
			go func() {
				e.w.startSuspectCheck(ctx, longestCandidate(0), time.Hour)
				started <- struct{}{}
			}()
		}
		waitFor(t, func() bool { return warnings() >= phase })
		for range 2 {
			<-e.w.waiting
			receive(t, started, "a check does not get the free place")
		}
		if got := warnings(); got != phase {
			t.Errorf("%d warnings after limit %d, want %d", got, phase, phase)
		}
		<-e.w.waiting
		e.w.startSuspectCheck(ctx, longestCandidate(0), time.Hour) // finds a free place
	}
	cancel()
	e.w.Wait()
}

// TestLargeClosedRows: a check reads the closed pull requests up to 1 MiB
// (Spec 4.5.2). A larger one explains nothing, so its push counts, and the log
// says how many there are.
func TestLargeClosedRows(t *testing.T) {
	var log logBuffer
	var mu sync.Mutex
	largest := 0
	e := newTEnv(t, func(o *Options) {
		o.Log = log.logger()
		o.Mapper = hookMapper{parsed: func(d platform.Delivery, body []byte) {
			mu.Lock()
			defer mu.Unlock()
			largest = max(largest, len(body))
		}}
	})
	e.deliverMapped("at the limit", "pull_request", "closed", padded(closedPRBody(t, repoPID, true, "abc", "renovate/x", human), mib))
	e.deliverMapped("large 1", "pull_request", "closed", padded(closedPRBody(t, repoPID, true, "def", "renovate/x", human), mib+1))
	e.deliverMapped("large 2", "pull_request", "closed", padded(closedPRBody(t, repoPID, true, "fff", "renovate/x", human), 4*mib))
	e.deliver("push 1", "push", pushBody(t, repoPID, "main", "abc", bot, "x"), 0)
	e.process()
	e.w.Wait()
	if got := counterValue(t, e.suspect); got != 0 {
		t.Errorf("the merge at the limit: %v suspect pushes, want 0", got)
	}
	e.deliver("push 2", "push", pushBody(t, repoPID, "main", "def", bot, "x"), 0)
	e.process()
	e.w.Wait()
	if got := counterValue(t, e.suspect); got != 1 {
		t.Errorf("the merge above the limit: %v suspect pushes, want 1", got)
	}
	if largest != mib {
		t.Errorf("the largest body has %d bytes, want %d", largest, mib)
	}
	if lines := log.lines("did not read the closed pull requests"); len(lines) == 0 || !strings.Contains(lines[0], "rows=2") {
		t.Errorf("warnings %q, want the count 2", lines)
	}
}

// TestPackageFilesOnlyForPush: the worker reads repo.package_files, up to
// 2 MiB, only for a push (Spec 4.5.2 step 3). The other data of the
// repository are there for each event.
func TestPackageFilesOnlyForPush(t *testing.T) {
	e := newTEnv(t, nil)
	e.Exec(`UPDATE plumbline.repo SET package_files = '{go.mod}', config_file_name = 'renovate.json' WHERE id = $1`, e.repoID)
	e.deliver("pr", "pull_request", closedPRBody(t, repoPID, true, "abc", "renovate/x", human), time.Minute)
	e.deliver("push", "push", pushBody(t, repoPID, "main", "abc", human, "x"), time.Second)
	e.process()
	e.process()
	for i, want := range [][]string{nil, {"go.mod"}} {
		v := e.mapper.views[i]
		if !slices.Equal(v.PackageFiles, want) || v.ConfigFileName != "renovate.json" || !v.Known {
			t.Errorf("view %d: %+v, want the package files %v", i, v, want)
		}
	}
}

// TestLongValues: the worker stores and logs at most 256 bytes of a text that
// a payload chooses (Spec 4.5.2 "Memory").
func TestLongValues(t *testing.T) {
	const most = 256
	var log logBuffer
	e := newTEnv(t, func(o *Options) { o.Log = log.logger() })
	long := strings.Repeat("ä", 200_000)
	e.deliver("action", "x"+long, payload(t, map[string]any{"action": "x" + long}), time.Minute)
	e.deliver("push", "push", payload(t, map[string]any{
		"ref": "refs/heads/main", "after": "x" + long, "sender": bot,
		"repository": map[string]any{"id": repoPID, "full_name": "x" + long, "default_branch": "main"},
	}), time.Second)
	e.process()
	e.process()
	e.w.Wait()
	if a := str(e.state("action").action); len(a) > most || len(a) < most-1 || !utf8.ValidString(a) {
		t.Errorf("the stored action has %d bytes", len(a))
	}
	if len(log.lines("suspect push: ")) != 1 {
		t.Error("no line for the suspect push")
	}
	for _, line := range log.lines("") {
		if len(line) > 3*most {
			t.Errorf("a log line has %d bytes: %.200s", len(line), line)
		}
	}
}

// TestLongErrorText: the error of a failed attempt has at most 1024 characters
// in the database (Spec 3.3.11).
func TestLongErrorText(t *testing.T) {
	e := newTEnv(t, nil)
	e.jobs.err = errors.New(strings.Repeat("ä", 100_000))
	e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), 0)
	if _, err := e.w.ProcessOne(context.Background()); err == nil {
		t.Error("ProcessOne: no error")
	}
	if n := utf8.RuneCountInString(str(e.state("d").errText)); n != 1024 {
		t.Errorf("the stored error has %d characters, want 1024", n)
	}
}

// TestTruncate: the error text has at most n characters.
func TestTruncate(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		want string
	}{{"", 3, ""}, {"abc", 3, "abc"}, {"abcd", 3, "abc"}, {"äöüß", 3, "äöü"}} {
		if got := truncate(c.s, c.n); got != c.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", c.s, c.n, got, c.want)
		}
	}
}

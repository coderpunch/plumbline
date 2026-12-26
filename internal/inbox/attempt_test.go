package inbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/queue"
)

// hookMapper is the GitHub adapter with hooks. parsed runs after each Parse,
// while the body and its event are in memory. mapped runs before each Map.
type hookMapper struct {
	github.Mapper
	parsed func(d platform.Delivery, body []byte)
	mapped func(d string)
}

func (m hookMapper) Parse(d platform.Delivery, body []byte) (platform.Event, error) {
	e, err := m.Mapper.Parse(d, body)
	if m.parsed != nil {
		m.parsed(d, body)
	}
	return e, err
}

func (m hookMapper) Map(e platform.Event, v platform.RepoView, b platform.Bot, c platform.MapConfig) []platform.Action {
	if m.mapped != nil {
		m.mapped(e.DeliveryID)
	}
	return m.Mapper.Map(e, v, b, c)
}

// logBuffer keeps the lines of a logger.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// lines returns the lines that have text.
func (l *logBuffer) lines(text string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for line := range strings.Lines(l.buf.String()) {
		if strings.Contains(line, text) {
			out = append(out, line)
		}
	}
	return out
}

// receive returns the next value of c, or fails the test after waitLimit.
func receive[T any](t *testing.T, c <-chan T, what string) (v T) {
	t.Helper()
	select {
	case v = <-c:
	case <-time.After(waitLimit):
		t.Fatalf("timeout: %s", what)
	}
	return v
}

// TestAttemptCountsBeforeMap: the attempt is in the database while the row
// maps, so it stays when the process stops. A row with a result has no
// attempt more (Spec 3.3.11, ADR-040).
func TestAttemptCountsBeforeMap(t *testing.T) {
	var e *tenv
	var during inboxState
	e = newTEnv(t, func(o *Options) {
		o.Mapper = hookMapper{parsed: func(platform.Delivery, []byte) { during = e.state("d") }}
	})
	e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Second)
	e.process()
	if during.attempts != 1 || during.processed {
		t.Errorf("while the row maps: attempts %d, processed %v; want 1 and an open row", during.attempts, during.processed)
	}
	if s := e.state("d"); s.attempts != 0 || str(s.result) != "mapped" {
		t.Errorf("after the map: attempts %d, result %s; want 0 and mapped", s.attempts, str(s.result))
	}
}

// TestRowThatStopsTheProcess: a row that stops the process at each attempt
// gets the result failed after 3 attempts, and the rows behind it map (Spec
// 3.3.11, ADR-040). The panic stands for a process that the kernel stops: the
// worker does nothing more for the row.
func TestRowThatStopsTheProcess(t *testing.T) {
	cases := map[string]string{"no error before": "", "an error before": "enqueue broke"}
	for name, before := range cases {
		t.Run(name, func(t *testing.T) {
			var log logBuffer
			e := newTEnv(t, func(o *Options) {
				o.Mapper = hookMapper{parsed: func(d platform.Delivery, _ []byte) {
					if d.ID == "bad" {
						panic("the process stops")
					}
				}}
				o.Log = log.logger()
			})
			e.deliver("bad", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Minute)
			e.deliver("good", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Second)
			first := 1
			if before != "" {
				e.Exec(`UPDATE plumbline.webhook_inbox SET attempts = 1, error = $1 WHERE delivery_id = 'bad'`, before)
				first = 2
			}
			for attempt := first; attempt <= 3; attempt++ {
				func() {
					defer func() {
						if recover() == nil {
							t.Fatalf("attempt %d: the row did not map", attempt)
						}
					}()
					_, _ = e.w.ProcessOne(context.Background())
				}()
				if s := e.state("bad"); s.attempts != attempt || s.processed {
					t.Fatalf("after stop %d: attempts %d, processed %v", attempt, s.attempts, s.processed)
				}
			}
			e.process()
			if s := e.state("bad"); str(s.result) != "failed" || str(s.errText) != errStopped || s.attempts != 3 || !s.processed {
				t.Errorf("the row that stops the process: %+v (result %s, error %s)", s, str(s.result), str(s.errText))
			}
			if s := e.state("good"); str(s.result) != "mapped" {
				t.Errorf("the row behind it has the result %s, want mapped", str(s.result))
			}
			if got := log.lines("a delivery has no attempt left; it is failed"); len(got) != 1 || !strings.Contains(got[0], errStopped) {
				t.Errorf("warnings %q, want one with the reason", got)
			}
			if ok, err := e.w.ProcessOne(context.Background()); ok || err != nil {
				t.Errorf("ProcessOne: %v %v, want no row", ok, err)
			}
		})
	}
}

// replica is a second worker on the database of e.
func (e *tenv) replica(m platform.EventMapper) *Worker {
	e.T.Helper()
	w, err := New(Options{Pool: e.pool, Mapper: m, Jobs: &fakeJobs{}, Tasks: &fakeTasks{}, Settings: baseSettings()})
	if err != nil {
		e.T.Fatal(err)
	}
	return w
}

// TestAttemptInProgress: a row in its last attempt has all its attempts and
// no result. Another replica must not take that for a row that stopped the
// process: it leaves the row alone and maps the next one (Spec 3.3.11).
func TestAttemptInProgress(t *testing.T) {
	entered, leave := make(chan struct{}), make(chan struct{})
	m := hookMapper{parsed: func(d platform.Delivery, _ []byte) {
		if d.ID == "d" {
			close(entered)
			<-leave
		}
	}}
	e := newTEnv(t, func(o *Options) { o.Mapper = m })
	e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Minute)
	e.deliver("next", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Second)
	e.Exec(`UPDATE plumbline.webhook_inbox SET attempts = 2 WHERE delivery_id = 'd'`)
	done := make(chan error, 1)
	go func() {
		_, err := e.w.ProcessOne(context.Background())
		done <- err
	}()
	<-entered
	other := e.replica(m)
	if ok, err := other.ProcessOne(context.Background()); !ok || err != nil {
		t.Errorf("the other replica: %v %v, want the next row", ok, err)
	}
	if ok, err := other.ProcessOne(context.Background()); ok || err != nil {
		t.Errorf("the other replica: %v %v, want no row", ok, err)
	}
	if s := e.state("d"); s.attempts != 3 || s.processed {
		t.Errorf("the row in its last attempt: attempts %d, processed %v", s.attempts, s.processed)
	}
	if s := e.state("next"); str(s.result) != "mapped" {
		t.Errorf("the next row has the result %s, want mapped", str(s.result))
	}
	close(leave)
	if err := <-done; err != nil {
		t.Error(err)
	}
	if s := e.state("d"); str(s.result) != "mapped" || s.attempts != 2 {
		t.Errorf("the row after its last attempt: result %s, attempts %d; want mapped and 2", str(s.result), s.attempts)
	}
}

// TestFinishedRow: another worker can finish a row after claimSQL read it as
// open and before claimSQL took its lock. The attempt then changes nothing, so
// the row does not open again, and the worker takes the next row (Spec 3.3.11).
func TestFinishedRow(t *testing.T) {
	e := newTEnv(t, nil)
	e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Minute)
	e.deliver("next", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), 0)
	finished := ""
	e.disturb(func(msg []byte) readFunc {
		if finished == "" && bytes.Contains(msg, []byte(errStopped)) { // before the attempt
			e.Exec(`UPDATE plumbline.webhook_inbox SET processed_at = now(), result = 'ignored' WHERE delivery_id = 'd'`)
			finished = e.dump("d")
		}
		return nil
	})
	e.process()
	if s := e.dump("d"); s != finished || s == "" {
		t.Errorf("the finished row was %s, now it is %s", finished, s)
	}
	if s := e.state("next"); str(s.result) != "mapped" {
		t.Errorf("the next row has the result %s, want mapped", str(s.result))
	}
}

// dump returns all values of a row except the body.
func (e *tenv) dump(id string) (s string) {
	e.T.Helper()
	e.Scan(`SELECT (to_jsonb(i) - 'body')::text FROM plumbline.webhook_inbox i WHERE delivery_id = $1`, []any{id}, &s)
	return s
}

// TestStopInAttempt: the worker stops while the database counts an attempt.
// The worker still waits for the answer, so it knows that the attempt counts,
// and it gives the attempt back (Spec 4.5.2: "A normal stop of the worker is no
// attempt").
func TestStopInAttempt(t *testing.T) {
	e := newTEnv(t, nil)
	e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), 0)
	reached, answer := make(chan struct{}), make(chan struct{})
	e.disturb(once(errStopped, 0, func(c net.Conn, p []byte) (int, error) {
		close(reached)
		<-answer
		return c.Read(p)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := e.w.ProcessOne(ctx)
		done <- err
	}()
	receive(t, reached, "no attempt")
	cancel()
	time.Sleep(100 * time.Millisecond) // time for a stop that cuts the statement
	close(answer)
	if err := receive(t, done, "the worker does not stop"); err == nil {
		t.Error("ProcessOne: no error")
	}
	if s := e.state("d"); s.attempts != 0 || s.processed || s.errText != nil {
		t.Errorf("the row after the stop: attempts %d, processed %v, error %s; want 0 and an open row", s.attempts, s.processed, str(s.errText))
	}
	if e.w.o.Pool.Stat().TotalConns() != 1 {
		t.Error("the stop closed the connection")
	}
}

// TestStopInCommit: the worker stops after the database got the commit of a
// row, so it does not see the answer. The row keeps its result and its count of
// attempts (Spec 3.3.11).
func TestStopInCommit(t *testing.T) {
	e := newTEnv(t, nil)
	e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), 0)
	ctx, cancel := context.WithCancel(context.Background())
	e.disturb(once("commit\x00", 0, func(c net.Conn, p []byte) (int, error) {
		defer cancel()
		return broken(c, p)
	}))
	if _, err := e.w.ProcessOne(ctx); err == nil {
		t.Error("ProcessOne: no error")
	}
	if s := e.state("d"); str(s.result) != "mapped" || s.attempts != 0 {
		t.Errorf("the row after the stop: result %s, attempts %d; want mapped and 0", str(s.result), s.attempts)
	}
}

// TestFailedRowIsFree: a worker keeps no lock on a row whose map failed, so
// each other replica can map it (Spec 3.3.11).
func TestFailedRowIsFree(t *testing.T) {
	e := newTEnv(t, nil)
	e.jobs.err = errors.New("enqueue broke")
	e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Minute)
	for i := range 2 {
		if ok, err := e.w.ProcessOne(context.Background()); !ok || err == nil {
			t.Fatalf("attempt %d: %v %v, want the row and an error", i+1, ok, err)
		}
	}
	// A pool of its own: the locks belong to the connection.
	pool := e.Pool(dbtest.RoleAPI)
	other, err := New(Options{Pool: pool, Mapper: github.Mapper{}, Jobs: e.jobs, Tasks: &fakeTasks{}, Settings: baseSettings()})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := other.ProcessOne(context.Background()); !ok || err == nil {
		t.Fatalf("the other replica: %v %v, want the row and an error", ok, err)
	}
	if s := e.state("d"); s.attempts != 3 || str(s.result) != "failed" {
		t.Errorf("attempts %d, result %s; want 3 and failed", s.attempts, str(s.result))
	}
}

// oneFails is a job queue that fails for the delivery "broken".
type oneFails struct{ fakeJobs }

func (f *oneFails) Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error) {
	if r.TriggerRef == "broken" {
		return queue.EnqueueResult{}, errors.New("enqueue broke")
	}
	return f.fakeJobs.Enqueue(ctx, tx, r)
}

// TestTwoReplicas: two workers that start at the same time map each row one
// time and count each attempt one time (Spec 4.5.2, Spec 3.3.11).
func TestTwoReplicas(t *testing.T) {
	var mu sync.Mutex
	parsed := map[string]int{}
	m := hookMapper{parsed: func(d platform.Delivery, _ []byte) {
		mu.Lock()
		defer mu.Unlock()
		parsed[d.ID]++
	}}
	e := newTEnv(t, nil)
	const rows = 100
	for i := range rows {
		e.deliver(fmt.Sprintf("d%d", i), "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Minute)
	}
	e.deliver("broken", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Minute)
	var wg sync.WaitGroup
	for range 2 {
		w := e.replica(m)
		w.o.Jobs = &oneFails{}
		wg.Go(func() {
			for {
				if n, err := w.Drain(context.Background()); n == 0 && err == nil {
					return
				}
			}
		})
	}
	wg.Wait()
	for i := range rows {
		id := fmt.Sprintf("d%d", i)
		if s := e.state(id); parsed[id] != 1 || str(s.result) != "mapped" || s.attempts != 0 {
			t.Errorf("%s: %d maps, result %s, attempts %d; want 1, mapped and 0", id, parsed[id], str(s.result), s.attempts)
		}
	}
	if s := e.state("broken"); parsed["broken"] != 3 || str(s.result) != "failed" || s.attempts != 3 {
		t.Errorf("broken: %d maps, result %s, attempts %d; want 3, failed and 3", parsed["broken"], str(s.result), s.attempts)
	}
}

// sleepJobs is in the middle of a statement until its context ends. pgx then
// closes the connection of the row.
type sleepJobs struct{ started chan struct{} }

func (s sleepJobs) Enqueue(ctx context.Context, tx pgx.Tx, _ queue.EnqueueRequest) (queue.EnqueueResult, error) {
	s.started <- struct{}{}
	_, err := tx.Exec(ctx, `SELECT pg_sleep(60)`)
	return queue.EnqueueResult{}, err
}

// TestStopInStatement is TestStopLeavesRowClaimable with an end in the middle
// of a statement: the connection that has the row is lost, and the worker
// gives the attempt back, or stores the error, on another one.
func TestStopInStatement(t *testing.T) {
	for _, stop := range []bool{true, false} {
		t.Run(fmt.Sprintf("stop %v", stop), func(t *testing.T) {
			jobs := sleepJobs{started: make(chan struct{}, 1)}
			e := newTEnv(t, func(o *Options) {
				o.Jobs = jobs
				if !stop {
					o.Timing.RowTimeout = 500 * time.Millisecond
				}
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if stop {
				go func() { <-jobs.started; cancel() }()
			}
			e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Second)
			if ok, err := e.w.ProcessOne(ctx); !ok || err == nil {
				t.Fatalf("ProcessOne: %v %v, want the row and an error", ok, err)
			}
			want := 1
			if stop {
				want = 0
			}
			if s := e.state("d"); s.attempts != want || s.processed || (s.errText == nil) != stop {
				t.Errorf("attempts %d (want %d), processed %v, error %s", s.attempts, want, s.processed, str(s.errText))
			}
			if ok, err := e.replica(github.Mapper{}).ProcessOne(context.Background()); !ok || err != nil {
				t.Errorf("the next worker: %v %v", ok, err)
			}
			if s := e.state("d"); str(s.result) != "mapped" || s.attempts != want {
				t.Errorf("the next worker: result %s, attempts %d", str(s.result), s.attempts)
			}
		})
	}
}

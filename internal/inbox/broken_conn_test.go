package inbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
)

// readFunc replaces one read of the answers of the database.
type readFunc func(c net.Conn, p []byte) (int, error)

// silent drops the answers: the database gets each message, but the worker
// sees nothing until its own time limit ends the read.
func silent(c net.Conn, p []byte) (int, error) {
	for {
		if _, err := c.Read(p); err != nil {
			return 0, err
		}
	}
}

// broken drops an answer and ends the connection.
func broken(c net.Conn, p []byte) (int, error) {
	if _, err := c.Read(p); err != nil {
		return 0, err
	}
	return 0, io.ErrUnexpectedEOF
}

// disturbedConn calls sent for each message to the database. sent can return
// a function for the next read.
type disturbedConn struct {
	net.Conn
	sent func(msg []byte) readFunc
	next atomic.Pointer[readFunc]
}

func (c *disturbedConn) Write(p []byte) (int, error) {
	if f := c.sent(p); f != nil {
		c.next.Store(&f)
	}
	return c.Conn.Write(p)
}

func (c *disturbedConn) Read(p []byte) (int, error) {
	if f := c.next.Swap(nil); f != nil {
		return (*f)(c.Conn, p)
	}
	return c.Conn.Read(p)
}

// disturb gives the worker a pool with connections of the type disturbedConn.
func (e *tenv) disturb(sent func(msg []byte) readFunc) {
	e.T.Helper()
	e.setPool(func(cfg *pgxpool.Config) {
		dial := cfg.ConnConfig.DialFunc
		cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &disturbedConn{Conn: c, sent: sent}, nil
		}
	})
}

// setPool gives the worker a pool of its own.
func (e *tenv) setPool(mod func(*pgxpool.Config)) {
	e.T.Helper()
	cfg, err := pgxpool.ParseConfig(dbtest.URLAs(e.T, e.URL, dbtest.RoleAPI))
	if err != nil {
		e.T.Fatal(err)
	}
	mod(cfg)
	o := e.w.o
	if o.Pool, err = pgxpool.NewWithConfig(context.Background(), cfg); err != nil {
		e.T.Fatal(err)
	}
	e.T.Cleanup(o.Pool.Close)
	if e.w, err = New(o); err != nil {
		e.T.Fatal(err)
	}
}

// once returns f for the first message after the first one with text; with
// after 0, for that message itself.
func once(text string, after int, f readFunc) func([]byte) readFunc {
	var mu sync.Mutex
	left := -1 // text did not come yet
	return func(msg []byte) readFunc {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case left == -1 && bytes.Contains(msg, []byte(text)):
			left = after
		case left > 0:
			left--
		default:
			return nil
		}
		if left > 0 {
			return nil
		}
		left = -2 // done
		return f
	}
}

// rowJobs is a job queue with an effect in the transaction of the row.
type rowJobs struct{}

func (rowJobs) Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error) {
	_, err := tx.Exec(ctx, `INSERT INTO plumbline.effect VALUES ($1)`, r.TriggerRef)
	return queue.EnqueueResult{Change: queue.ChangeInserted}, err
}

// countEffects makes the table of rowJobs. The worker runs one enqueue for
// each delivery.
func (e *tenv) countEffects() {
	e.T.Helper()
	e.Exec(`CREATE TABLE plumbline.effect (delivery_id text)`)
	e.Exec(`GRANT INSERT ON plumbline.effect TO plumbline_api`)
	e.mapper.acts = []platform.Action{{Kind: platform.ActionEnqueue, RepoID: repoPID, Reason: "main-commit"}}
	e.w.o.Jobs = rowJobs{}
}

// checkOnce fails the test for each delivery that did not map exactly one
// time.
func (e *tenv) checkOnce(deliveries int) {
	e.T.Helper()
	rows, err := e.Admin.Query(context.Background(), `SELECT i.delivery_id, coalesce(i.result, 'open'), count(f.*)
  FROM plumbline.webhook_inbox i LEFT JOIN plumbline.effect f USING (delivery_id) GROUP BY 1, 2`)
	if err != nil {
		e.T.Fatal(err)
	}
	var id, result string
	var effects int
	tag, err := pgx.ForEachRow(rows, []any{&id, &result, &effects}, func() error {
		if result != "mapped" || effects != 1 {
			e.T.Errorf("%s: result %s, %d effects; want mapped and 1", id, result, effects)
		}
		return nil
	})
	if err != nil || tag.RowsAffected() != int64(deliveries) {
		e.T.Errorf("%d deliveries (%v), want %d", tag.RowsAffected(), err, deliveries)
	}
}

// TestBrokenConnection: the connection breaks after the database got one of
// the messages for a row and its suspect push check, at each message in turn.
// The worker does not see the answer, so it does not know if the database did
// the work: also a commit can be done. Each delivery maps exactly one time, and
// each push counts exactly one time (Spec 3.3.11, Spec 4.5.2).
func TestBrokenConnection(t *testing.T) {
	var log logBuffer
	e := newTEnv(t, func(o *Options) {
		o.Timing.SuspectRecheck = time.Millisecond
		o.Log = log.logger()
	})
	e.countEffects()
	var at atomic.Int32 // the number of messages before the end of the connection
	var last []byte
	e.disturb(func(msg []byte) readFunc {
		// Parse, Bind and Query: no messages at the start and end of a connection.
		if !bytes.ContainsRune([]byte("PBQ"), rune(msg[0])) || at.Add(-1) != 0 {
			return nil
		}
		last = bytes.Clone(msg)
		return broken
	})
	var statements []string
	n := 0
	for done := false; !done; n++ {
		id := fmt.Sprintf("d%d.", n)
		e.deliver(id, "push", pushBody(t, repoPID, "main", sha, bot, "x"), 0)
		e.w.o.Pool.Reset() // the same messages for each row
		at.Store(int32(n + 1))
		_, _ = e.w.ProcessOne(context.Background())
		e.w.Wait()
		done = at.Swap(0) > 0 // there were fewer messages
		if !done {
			statements = append(statements, string(last))
		}
		// The database frees the row when it sees the end of the connection.
		waitFor(t, func() bool {
			_, _ = e.w.ProcessOne(context.Background())
			return e.state(id).processed
		})
		e.w.Wait()
	}
	for _, text := range []string{errStopped, "FOR UPDATE", "plumbline.effect", "attempts = attempts - 1", "commit", "pg_advisory_unlock_all", "octet_length"} {
		if !strings.Contains(strings.Join(statements, "\n"), text) {
			t.Errorf("no connection ended at %q", text)
		}
	}
	e.checkOnce(n)
	counts := log.suspects()
	for i := range n {
		if id := fmt.Sprintf("d%d.", i); counts[id] != 1 {
			t.Errorf("%s: %d suspect pushes, want 1", id, counts[id])
		}
	}
}

// TestLostAttempt: the connection of a worker breaks in the map. Its lock ends,
// and another worker takes the row before the first one stores the end of its
// attempt. This end must not close the row, because an attempt runs. A stop of
// the first worker gives only its own attempt back (Spec 3.3.11).
func TestLostAttempt(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stop, fail bool // the first worker stops; the map of the other one fails
		during     int  // the attempts of the row while the other worker maps it
		want       string
	}{
		{"an error", false, false, 3, "mapped, 2 attempts, error <NULL>"},
		{"a stop", true, false, 2, "mapped, 1 attempts, error <NULL>"},
		{"a stop and then an error", true, true, 2, "<NULL>, 2 attempts, error enqueue of coderpunch/app with reason renovate-config-commit: enqueue broke"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTEnv(t, nil)
			if tc.fail {
				e.jobs.err = errors.New("enqueue broke")
			}
			e.deliver("d", "push", pushBody(t, repoPID, "main", "abc", human, "renovate.json"), time.Second)
			e.Exec(`UPDATE plumbline.webhook_inbox SET attempts = 1 WHERE delivery_id = 'd'`)
			counted, leave, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			release := sync.OnceFunc(func() { close(leave) })
			defer release() // also after a failure
			e.disturb(func(msg []byte) readFunc {
				if bytes.Contains(msg, []byte("FOR UPDATE")) { // the other worker counted its attempt
					close(counted)
					<-leave
				}
				return nil
			})
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			first := e.replica(hookMapper{parsed: func(platform.Delivery, []byte) {
				e.Exec(`SELECT pg_terminate_backend(pid, 10000) FROM pg_locks
 WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`)
				go func() {
					_, err := e.w.ProcessOne(context.Background())
					done <- err
				}()
				receive(t, counted, "the other worker does not take the row")
				if tc.stop {
					stop()
				}
			}})
			if _, err := first.ProcessOne(ctx); err == nil {
				t.Error("the first worker: no error")
			}
			if s := e.state("d"); s.attempts != tc.during || s.processed || s.errText != nil {
				t.Errorf("in the attempt of the other worker: result %s, attempts %d, error %s; want an open row and %d",
					str(s.result), s.attempts, str(s.errText), tc.during)
			}
			release()
			if err := receive(t, done, "the other worker does not end"); (err != nil) != tc.fail {
				t.Errorf("the other worker: error %v", err)
			}
			s := e.state("d")
			if got := fmt.Sprintf("%s, %d attempts, error %s", str(s.result), s.attempts, str(s.errText)); got != tc.want {
				t.Errorf("at the end: %s\nwant %s", got, tc.want)
			}
		})
	}
}

// suspects returns the number of suspect pushes for each delivery.
func (l *logBuffer) suspects() map[string]int {
	counts := map[string]int{}
	for _, line := range l.lines("suspect push: ") {
		_, id, _ := strings.Cut(strings.TrimSpace(line), "delivery_id=")
		counts[id]++
	}
	return counts
}

// TestCheckWithoutAnswer: a connection that gives no answer does not hold the
// read of the closed pull requests for ever: all other checks wait for this
// read. It ends after the time of one row, the log names the reason, and the
// check gets its answer from the next read (Spec 4.5.2).
func TestCheckWithoutAnswer(t *testing.T) {
	for name, after := range map[string]int{"to the statement": 0, "with the first row": 1} {
		t.Run(name, func(t *testing.T) {
			var log logBuffer
			e := newTEnv(t, func(o *Options) {
				o.Timing.RowTimeout = 300 * time.Millisecond
				o.Timing.SuspectRecheck = 10 * time.Millisecond
				o.Log = log.logger()
			})
			e.deliverMapped("pr", "pull_request", "closed", closedPRBody(t, repoPID, true, "abc", "renovate/x", human))
			e.disturb(once("octet_length", after, silent))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel() // frees the connection after a failure
			e.w.startSuspectCheck(ctx, pushCandidate{receivedAt: time.Now(), repoID: repoPID, after: "abc", prefixes: []string{"renovate/"}}, 0)
			done := make(chan struct{})
			go func() { e.w.Wait(); close(done) }()
			receive(t, done, "the check does not end")
			if got := log.lines("suspect push checks failed, retry"); len(got) != 1 || !strings.Contains(got[0], errNoAnswer.Error()) {
				t.Errorf("warnings %q, want one with %q", got, errNoAnswer)
			}
			if got := counterValue(t, e.suspect); got != 0 {
				t.Errorf("suspect pushes %v, want 0", got)
			}
		})
	}
}

// TestReadLimitIsForEachRow: a read of many large rows can take longer than
// the time of one row (Spec 4.5.2).
func TestReadLimitIsForEachRow(t *testing.T) {
	const rows, limit = 5, time.Second
	e := newTEnv(t, func(o *Options) {
		o.Timing.RowTimeout = limit
		o.Mapper = hookMapper{parsed: func(platform.Delivery, []byte) { time.Sleep(limit / 4) }}
	})
	for i := range rows { // too large for one read of the connection
		e.deliverMapped(fmt.Sprintf("pr%d", i), "pull_request", "closed", padded(closedPRBody(t, repoPID, true, "abc", "renovate/x", human), 512<<10))
	}
	start := time.Now()
	if ok, err := e.w.explained(context.Background(), pushCandidate{receivedAt: time.Now(), repoID: repoPID, after: "def"}); ok || err != nil {
		t.Errorf("explained: %v %v, want no merge and no error", ok, err)
	}
	if d := time.Since(start); d < limit {
		t.Errorf("the read took %v, the test needs more than %v", d, limit)
	}
}

// TestCheckWithoutConnection: the check of an automerge branch needs a second
// connection. While the pool has none, it does not wait for ever (Spec 4.5.2).
func TestCheckWithoutConnection(t *testing.T) {
	var log logBuffer
	e := newTEnv(t, func(o *Options) {
		o.Timing.RowTimeout = 300 * time.Millisecond
		o.Timing.SuspectRecheck = 10 * time.Millisecond
		o.Log = log.logger()
	})
	e.Exec(`INSERT INTO plumbline.repo_report (repo_id, job_id, automerge_branches) VALUES ($1, gen_random_uuid(), '{auto}')`, e.repoID)
	e.deliverMapped("pr", "pull_request", "closed", closedPRBody(t, repoPID, true, "abc", "auto", human))
	e.setPool(func(cfg *pgxpool.Config) { cfg.MaxConns = 2 })
	conn, err := e.w.o.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	free := sync.OnceFunc(conn.Release)
	defer free() // also after a failure
	e.w.startSuspectCheck(context.Background(), pushCandidate{receivedAt: time.Now(), repoID: repoPID, after: "abc"}, 0)
	waitFor(t, func() bool { return len(log.lines("suspect push checks failed, retry")) > 0 })
	free()
	e.w.Wait()
	if got := counterValue(t, e.suspect); got != 0 {
		t.Errorf("suspect pushes %v, want 0", got)
	}
}

// limitTracer keeps for each statement whether its context has a time limit.
type limitTracer struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (l *limitTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, limited := ctx.Deadline()
	if before, ok := l.seen[d.SQL]; ok {
		limited = limited && before
	}
	l.seen[d.SQL] = limited
	return ctx
}

func (l *limitTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestStatementsHaveTimeLimit: a database that gives no answer stops the
// worker only for a limited time at each of its statements, also at those that
// a stop of the worker does not end. The read of the closed pull requests has
// a limit of its own (TestCheckWithoutAnswer).
func TestStatementsHaveTimeLimit(t *testing.T) {
	l := &limitTracer{seen: map[string]bool{}}
	e := newTEnv(t, func(o *Options) { o.Timing.SuspectRecheck = 10 * time.Millisecond })
	e.countEffects()
	e.setPool(func(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = l })
	e.deliverMapped("pr", "pull_request", "closed", closedPRBody(t, repoPID, true, sha, "renovate/x", human))
	e.deliverMapped("recent", "push", "", pushBody(t, repoPID, "main", sha, bot, "x"))
	e.w.recheckRecentPushes(context.Background())
	e.w.cleanup(context.Background())
	e.deliver("good", "push", pushBody(t, repoPID, "main", sha, bot, "x"), time.Minute)
	e.process()
	e.deliver("broken", "push", []byte(`{"ref": 1}`), 0)
	if _, err := e.w.ProcessOne(context.Background()); err == nil {
		t.Error("no error of the broken delivery")
	}
	e.w.Wait()
	e.deliver("stop", "push", pushBody(t, repoPID, "main", sha, bot, "x"), 0)
	ctx, cancel := context.WithCancel(context.Background())
	e.w.o.Mapper = hookMapper{parsed: func(platform.Delivery, []byte) { cancel() }}
	if _, err := e.w.ProcessOne(ctx); err == nil {
		t.Error("no error of the stop")
	}
	for _, sql := range []string{claimSQL, attemptSQL, openBodySQL, repoViewSQL, doneSQL, lastValidSQL, failSQL, uncountSQL,
		"begin", "commit", "rollback", `SELECT pg_advisory_unlock_all()`, mergeCandidatesSQL, recentPushesSQL, bodySQL} {
		if _, ok := l.seen[sql]; !ok {
			t.Errorf("the test did not run %.60q", sql)
		}
	}
	for sql, limited := range l.seen {
		if !limited && sql != mergeCandidatesSQL {
			t.Errorf("no time limit: %.80q", sql)
		}
	}
}

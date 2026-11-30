package queue_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// recorder collects the wake calls of one subscriber.
type recorder struct {
	mu  sync.Mutex
	got []string
	ch  chan struct{}
}

func newRecorder() *recorder { return &recorder{ch: make(chan struct{}, 64)} }

func (r *recorder) wake(channel, payload string) {
	r.mu.Lock()
	r.got = append(r.got, channel+":"+payload)
	r.mu.Unlock()
	select {
	case r.ch <- struct{}{}:
	default:
	}
}

func (r *recorder) count(want string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, g := range r.got {
		if g == want {
			n++
		}
	}
	return n
}

// waitFor waits until the subscriber got want at least n times.
func (r *recorder) waitFor(t *testing.T, want string, n int) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for r.count(want) < n {
		select {
		case <-r.ch:
		case <-deadline:
			r.mu.Lock()
			defer r.mu.Unlock()
			t.Fatalf("no %d x %q; got %v", n, want, r.got)
		}
	}
}

// listening returns the backends of the scratch database that run LISTEN.
func listening(e *queuetest.Env) int64 {
	return e.Int(`SELECT count(*) FROM pg_stat_activity
 WHERE datname = current_database() AND pid <> pg_backend_pid() AND query LIKE 'LISTEN %'`)
}

func listenPID(t *testing.T, e *queuetest.Env) int64 {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if listening(e) == 1 {
			return e.Int(`SELECT pid FROM pg_stat_activity
 WHERE datname = current_database() AND pid <> pg_backend_pid() AND query LIKE 'LISTEN %'`)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d LISTEN backends, want 1", listening(e))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type listenEnv struct {
	*queuetest.Env
	pool *pgxpool.Pool
}

func newListenEnv(t *testing.T) listenEnv {
	e := queuetest.New(t)
	return listenEnv{Env: e, pool: e.Pool(dbtest.RoleController)}
}

// TestListenOneConnection: Spec 3.1.1, "Each process has one connection
// outside the pool for LISTEN": all subscribers of one pool share one
// LISTEN connection, each gets the notifications of its channels, and each
// gets one PayloadResync for each of its channels after its LISTEN, because
// "After each new LISTEN, the process polls one time".
func TestListenOneConnection(t *testing.T) {
	e := queuetest.New(t)
	pool := e.Pool(dbtest.RoleController)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	jobs, tasks, both := newRecorder(), newRecorder(), newRecorder()
	for _, s := range []struct {
		r  *recorder
		ch []string
	}{{jobs, []string{queue.ChannelJobs}}, {tasks, []string{queue.ChannelTasks}}, {both, []string{queue.ChannelJobs, queue.ChannelTasks}}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := queue.Listen(ctx, pool, s.r.wake, s.ch...); err != nil {
				t.Errorf("Listen: %v", err)
			}
		}()
	}
	jobs.waitFor(t, queue.ChannelJobs+":"+queue.PayloadResync, 1)
	tasks.waitFor(t, queue.ChannelTasks+":"+queue.PayloadResync, 1)
	both.waitFor(t, queue.ChannelJobs+":"+queue.PayloadResync, 1)
	both.waitFor(t, queue.ChannelTasks+":"+queue.PayloadResync, 1)
	listenPID(t, e)
	e.Exec(`SELECT pg_notify('plumbline_jobs', 'enqueue')`)
	e.Exec(`SELECT pg_notify('plumbline_tasks', 'api')`)
	jobs.waitFor(t, "plumbline_jobs:enqueue", 1)
	tasks.waitFor(t, "plumbline_tasks:api", 1)
	both.waitFor(t, "plumbline_jobs:enqueue", 1)
	both.waitFor(t, "plumbline_tasks:api", 1)
	if jobs.count("plumbline_tasks:api") != 0 || tasks.count("plumbline_jobs:enqueue") != 0 {
		t.Error("a subscriber got a notification of a channel it did not ask for")
	}
	cancel()
	wg.Wait()
	deadline := time.Now().Add(10 * time.Second)
	for listening(e) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the LISTEN connection stays open after the last subscriber left")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestListenReopens: Spec 3.1.1, "It opens this connection again after an
// error and after 30 minutes. After each new LISTEN, the process polls one
// time". The test shortens the 30 minutes.
func TestListenReopens(t *testing.T) {
	t.Run("after the interval", func(t *testing.T) {
		defer queue.SetListenTimings(300*time.Millisecond, 10*time.Millisecond)()
		e := newListenEnv(t)
		r := newRecorder()
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = queue.Listen(ctx, e.pool, r.wake, queue.ChannelJobs)
		}()
		r.waitFor(t, queue.ChannelJobs+":"+queue.PayloadResync, 1)
		first := listenPID(t, e.Env)
		r.waitFor(t, queue.ChannelJobs+":"+queue.PayloadResync, 2)
		second := listenPID(t, e.Env)
		if second == first {
			t.Fatalf("the LISTEN backend %d was not replaced", first)
		}
		e.Exec(`SELECT pg_notify('plumbline_jobs', 'enqueue')`)
		r.waitFor(t, "plumbline_jobs:enqueue", 1)
		cancel()
		wg.Wait()
	})
	t.Run("after an error", func(t *testing.T) {
		defer queue.SetListenTimings(time.Hour, 10*time.Millisecond)()
		e := newListenEnv(t)
		r := newRecorder()
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = queue.Listen(ctx, e.pool, r.wake, queue.ChannelInbox)
		}()
		r.waitFor(t, queue.ChannelInbox+":"+queue.PayloadResync, 1)
		pid := listenPID(t, e.Env)
		e.Exec(`SELECT pg_terminate_backend($1)`, pid)
		r.waitFor(t, queue.ChannelInbox+":"+queue.PayloadResync, 2)
		if again := listenPID(t, e.Env); again == pid {
			t.Fatal("the terminated backend still listens")
		}
		e.Exec(`SELECT pg_notify('plumbline_inbox', '')`)
		r.waitFor(t, "plumbline_inbox:", 1)
		cancel()
		wg.Wait()
	})
}

// TestListenOwnConnection: Spec 3.1.1, "Each process has one connection
// outside the pool for LISTEN. It opens this connection again after an error
// and after 30 minutes." The LISTEN connection is a new connection, not an
// idle pool connection that is already old, and the 30 minutes (shortened
// here) count from its connect. So the connection never lives longer than
// the interval, and each reopen gives a PayloadResync.
func TestListenOwnConnection(t *testing.T) {
	const recycle = 400 * time.Millisecond
	defer queue.SetListenTimings(recycle, 10*time.Millisecond)()
	e := newListenEnv(t)
	// An idle pool connection that is older than the interval.
	ctx, cancel := context.WithCancel(context.Background())
	var pooled int64
	if err := e.pool.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pooled); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * recycle)
	before := e.pool.Stat().TotalConns()

	r := newRecorder()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = queue.Listen(ctx, e.pool, r.wake, queue.ChannelJobs)
	}()
	defer func() { cancel(); wg.Wait() }()
	r.waitFor(t, queue.ChannelJobs+":"+queue.PayloadResync, 1)
	first := listenPID(t, e.Env)
	if first == pooled {
		t.Fatalf("the LISTEN connection is the idle pool connection %d", pooled)
	}
	if got := e.pool.Stat().TotalConns(); got != before {
		t.Errorf("pool connections %d, want %d: the LISTEN connection is outside the pool", got, before)
	}
	if e.Int(`SELECT count(*) FROM pg_stat_activity WHERE pid = $1`, pooled) != 1 {
		t.Error("the idle pool connection was closed")
	}
	// The age of the first LISTEN backend when the next one replaces it.
	var age time.Duration
	deadline := time.Now().Add(10 * time.Second)
	for {
		var ms float64
		e.Scan(`SELECT COALESCE(max(EXTRACT(EPOCH FROM clock_timestamp() - backend_start) * 1000), -1)::float8
 FROM pg_stat_activity WHERE pid = $1`, []any{first}, &ms)
		if ms < 0 || e.Int(`SELECT count(*) FROM pg_stat_activity
 WHERE datname = current_database() AND pid <> $1 AND query LIKE 'LISTEN %'`, first) > 0 {
			break
		}
		age = time.Duration(ms) * time.Millisecond
		if time.Now().After(deadline) {
			t.Fatalf("the LISTEN backend %d was not replaced", first)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if limit := recycle + 300*time.Millisecond; age > limit {
		t.Errorf("the LISTEN connection lived %s, want at most %s from its connect", age, limit)
	}
	r.waitFor(t, queue.ChannelJobs+":"+queue.PayloadResync, 2)
	if again := listenPID(t, e.Env); again == first || again == pooled {
		t.Errorf("the LISTEN backend after the reopen is %d (first %d, pooled %d)", again, first, pooled)
	}
}

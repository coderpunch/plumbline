package lifecycle

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/semaphore"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// blockLogs is a LogSource whose streams give the same block again and
// again, as fast as the capture reads. After size bytes a stream waits for
// more output of its job until the capture ends. read counts the bytes of
// all streams.
type blockLogs struct {
	block []byte
	size  int
	read  atomic.Int64
}

func (l *blockLogs) Follow(ctx context.Context, _, _ string, _ time.Time) (io.ReadCloser, error) {
	return io.NopCloser(&blockStream{ctx: ctx, l: l, left: l.size}), nil
}

type blockStream struct {
	ctx       context.Context
	l         *blockLogs
	off, left int
}

func (s *blockStream) Read(p []byte) (int, error) {
	if s.left == 0 {
		<-s.ctx.Done()
		return 0, s.ctx.Err()
	}
	n := copy(p[:min(len(p), s.left)], s.l.block[s.off:])
	s.off = (s.off + n) % len(s.l.block)
	s.left -= n
	s.l.read.Add(int64(n))
	return n, nil
}

// outageQueue is a Queue that stores the chunks until each of jobs jobs has
// stored some: the first flush of a capture has only a few lines. Then outage
// answers, until it is over (nil).
type outageQueue struct {
	Queue
	mu     sync.Mutex
	jobs   int
	outage func(ctx context.Context) error
	lines  map[uuid.UUID]int // the stored lines of each job
	flush  int               // the largest text of one store
}

func (q *outageQueue) StoreChunk(ctx context.Context, _ queue.Fence, c queue.Chunk) error {
	q.mu.Lock()
	outage := q.outage
	if outage == nil || len(q.lines) < q.jobs {
		text := 0
		for _, r := range c.Rows {
			q.lines[c.JobID] += r.LineCount
			text += r.RawBytes
		}
		q.flush = max(q.flush, text)
		outage = nil
	}
	q.mu.Unlock()
	if outage != nil {
		return outage(ctx)
	}
	return nil
}

func (q *outageQueue) end() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.outage = nil
}

// stored is the number of stored lines of all jobs.
func (q *outageQueue) stored() (n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, l := range q.lines {
		n += l
	}
	return n
}

// The outages of outageQueue: PostgreSQL does not answer, or it gives an
// error at once.
func noAnswer(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
func storeError(context.Context) error   { return errBoom }

// startCaptures runs the capture of n jobs with these secrets. The returned
// function ends the captures and waits for them.
func startCaptures(t *testing.T, h *harness, n int, secrets ...string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	tm := &term{ctx: ctx, f: h.f}
	var wg sync.WaitGroup
	for range n {
		id := uuid.New()
		js := newJobState(ClaimedJob{ID: id.String(), Attempt: 1, Repository: "coderpunch/app"}, id)
		for _, s := range secrets {
			js.secrets = append(js.secrets, []byte(s))
		}
		wg.Go(func() { h.c.runCapture(ctx, tm, js, &capture{done: make(chan struct{})}) })
	}
	stop = sync.OnceFunc(func() { cancel(); wg.Wait() })
	t.Cleanup(stop)
	return stop
}

// waitStill waits until count stands still for longer than LogFlush.
func waitStill(t *testing.T, what string, count func() int64) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for last, since := count(), time.Now(); time.Since(since) < 1500*time.Millisecond; time.Sleep(20 * time.Millisecond) {
		if n := count(); n != last {
			last, since = n, time.Now()
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not come to an end: %d bytes", what, last)
		}
	}
}

// liveHeap is the live memory of the process.
func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// logBlock is n lines of size bytes without the time stamp; random bytes do
// not compress. The lines have no secret and no line end inside.
func logBlock(n, size int, random bool) []byte {
	rng := rand.New(rand.NewPCG(1, 2))
	at := time.Date(2026, 12, 26, 10, 0, 0, 123456789, time.UTC)
	var b bytes.Buffer
	for range n {
		body := bytes.Repeat([]byte("x"), size)
		for i := 0; random && i < size; i++ {
			body[i] = byte(32 + rng.IntN(224))
		}
		b.WriteString(stamp(at, string(body)))
	}
	return b.Bytes()
}

// TestCaptureMemory (Spec 5.11.1 "Memory", Spec 10.2.5): the code of 50 jobs
// writes to stdout as fast as it can, and PostgreSQL takes no more chunks.
// Whatever the jobs write, the live memory of all captures together stays
// below captureBytes and the fixed parts of 50 captures.
func TestCaptureMemory(t *testing.T) {
	const jobs, perJob = 50, 12 << 20
	const mib = 1 << 20
	for _, tc := range []struct {
		name    string
		block   []byte
		secrets []string
		outage  func(context.Context) error
	}{
		{"lines of 1 MiB, no answer", logBlock(1, logstore.DefaultLineBytes, true), nil, noAnswer},
		{"lines of 1 MiB, stores fail", logBlock(1, logstore.DefaultLineBytes, true), nil, storeError},
		// The most of one capture: two lines in the writer, one in the reader.
		{"lines of almost 1 MiB, no answer", logBlock(1, flushBytes-2, true), nil, noAnswer},
		{"lines that compress, stores fail", logBlock(64, 4000, false), nil, storeError},
		{"lines of 60 KiB, no answer", logBlock(8, 60<<10, true), nil, noAnswer},
		{"lines of 100 bytes, no answer", logBlock(4096, 100, true), nil, noAnswer},
		{"empty lines, no answer", logBlock(4096, 0, false), nil, noAnswer},
		{"a line without an end, no answer", bytes.TrimSuffix(logBlock(1, 4*mib, true), []byte("\n")), nil, noAnswer},
		{"a secret in each place, no answer", []byte(stamp(time.Now(), string(bytes.Repeat([]byte("s3cret-x"), mib/8)))),
			[]string{"s3cret-x"}, noAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &blockLogs{block: tc.block, size: perJob}
			h := newHarness(t, func(o *Options) {
				o.Logs = logs
				o.Queue = &outageQueue{Queue: o.Queue, jobs: jobs, outage: tc.outage, lines: map[uuid.UUID]int{}}
			})
			base := liveHeap()
			stop := startCaptures(t, h, jobs, tc.secrets...)
			waitStill(t, "the read of the logs", logs.read.Load)
			used := liveHeap() - base
			t.Logf("%d captures: %.1f MiB live, %.1f MiB read", jobs, float64(used)/mib, float64(logs.read.Load())/mib)
			if used > 90*mib {
				t.Errorf("%d captures hold %.1f MiB, want at most 90 MiB", jobs, float64(used)/mib)
			}
			stop()
			h.eventually("the room is free after the captures", func() bool { return h.c.logRoom.TryAcquire(captureBytes) })
		})
	}
}

// stopConn is a connection to a database host that reads no more: each write
// of more than 256 KiB, so each full batch of chunks, waits for the end.
type stopConn struct {
	net.Conn
	end     <-chan struct{}
	waiting *atomic.Int32
}

func (c stopConn) Write(p []byte) (int, error) {
	if len(p) > 256<<10 {
		c.waiting.Add(1)
		<-c.end
	}
	return c.Conn.Write(p)
}

// TestDBCaptureMemory (Spec 5.11.1 "Memory", Spec 10.2.5): the same as
// TestCaptureMemory with the real queue. The connection of each store also
// holds its copies of a full batch.
func TestDBCaptureMemory(t *testing.T) {
	const jobs, mib = 50, 1 << 20
	env := queuetest.New(t)
	cfg, err := pgxpool.ParseConfig(dbtest.URLAs(t, env.URL, dbtest.RoleController))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 8 // database.maxConnections of the controller (Spec 9.2)
	end := make(chan struct{})
	var waiting atomic.Int32
	dial := cfg.ConnConfig.DialFunc
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		return stopConn{Conn: c, end: end, waiting: &waiting}, err
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	pg := queue.New(pool, leader.PoolFencer{Pool: pool})
	logs := &blockLogs{block: logBlock(1, flushBytes-2, true), size: 12 * mib}
	f := env.Lease(pool, leader.LeaseController)
	h := newHarness(t, func(o *Options) { o.Logs, o.Queue, o.Resume = logs, pg, PoolResume(pool) })
	h.f = f
	base := liveHeap()
	stop := startCaptures(t, h, jobs)
	waitStill(t, "the read of the logs", logs.read.Load)
	used := liveHeap() - base
	t.Logf("%d captures and %d connections with a full batch: %.1f MiB live", jobs, waiting.Load(), float64(used)/mib)
	if n := waiting.Load(); n != captureStores {
		t.Errorf("%d connections hold a batch, want %d", n, captureStores)
	}
	if used > 90*mib {
		t.Errorf("%d captures hold %.1f MiB, want at most 90 MiB", jobs, float64(used)/mib)
	}
	close(end)
	stop()
}

// TestItemRoom (Spec 5.11.1 "Memory"): the room that an item takes is not
// less than its memory, also when the lines have no text.
func TestItemRoom(t *testing.T) {
	const lines = 100_000
	line := bytes.TrimSuffix([]byte(stamp(time.Now(), "")), []byte("\n"))
	out := make(chan logItem, lines)
	s := lineSender{ctx: t.Context(), all: semaphore.NewWeighted(captureBytes), out: out}
	base := liveHeap()
	for range lines {
		ts, body := splitTimestamp(bytes.Clone(line))
		s.add(logLine{t: ts, body: body})
	}
	s.send()
	used, room := liveHeap()-base, int64(0)
	close(out)
	for it := range out {
		room += it.room
	}
	if used > room {
		t.Errorf("%d lines without text need %d bytes and have room for %d", lines, used, room)
	}
}

// TestCaptureFlushBySize (Spec 5.11.1): a capture stores its lines when 1 MiB
// of text waits, also before the second of LogFlush has passed.
func TestCaptureFlushBySize(t *testing.T) {
	logs := &blockLogs{block: logBlock(1, 1000, true)}
	const lines = 4000
	logs.size = lines * len(logs.block)
	q := &outageQueue{lines: map[uuid.UUID]int{}}
	h := newHarness(t, func(o *Options) {
		o.Logs = logs
		q.Queue = o.Queue
		o.Queue = q
		o.Timings.LogFlush = time.Hour
	})
	stop := startCaptures(t, h, 1)
	h.eventually("three flushes of 1 MiB", func() bool { return q.stored() > 3*flushBytes/1001 })
	stop()
	if q.flush > flushBytes+itemBytes {
		t.Errorf("one flush has %d bytes, want about 1 MiB", q.flush)
	}
}

// busyQueue is a Queue that counts the stores that run at the same time.
type busyQueue struct {
	Queue
	now, most, all atomic.Int32
}

func (q *busyQueue) StoreChunk(context.Context, queue.Fence, queue.Chunk) error {
	if n := q.now.Add(1); n > q.most.Load() {
		q.most.Store(n)
	}
	time.Sleep(2 * time.Millisecond)
	q.now.Add(-1)
	q.all.Add(1)
	return nil
}

// TestCaptureStores (Spec 3.4.3, Spec 5.11.1, RISK-24): a flush of 1 MiB can
// follow the one before at once. Many jobs that print as fast as they can do
// not store at the same time, so the renewal of the lease does not wait for
// a chain of stores.
func TestCaptureStores(t *testing.T) {
	q := &busyQueue{}
	h := newHarness(t, func(o *Options) {
		o.Logs = &blockLogs{block: logBlock(64, 4000, false), size: 12 << 20}
		q.Queue = o.Queue
		o.Queue = q
	})
	const jobs = 10
	startCaptures(t, h, jobs)
	h.eventually("the flushes of all jobs", func() bool { return q.all.Load() >= 10*jobs })
	if n := q.most.Load(); n != 2 {
		t.Errorf("%d stores at the same time, want 2", n)
	}
}

// slowQueue is a Queue whose stores take longer than LogFlush. texts has the
// text of each store.
type slowQueue struct {
	Queue
	texts []int
}

func (q *slowQueue) StoreChunk(_ context.Context, _ queue.Fence, c queue.Chunk) error {
	text := 0
	for _, r := range c.Rows {
		text += r.RawBytes
	}
	q.texts = append(q.texts, text)
	time.Sleep(3 * time.Second)
	return nil
}

// TestCaptureSlowStores (Spec 5.11.1): after a store that takes longer than
// LogFlush, a capture collects the text of a full flush again. A store of
// each item would make a slow database slower.
func TestCaptureSlowStores(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &slowQueue{}
		h := newHarness(t, func(o *Options) {
			o.Logs = &blockLogs{block: logBlock(64, 4000, false), size: 12 << 20}
			o.Timings.LogFlush = time.Second
			q.Queue = o.Queue
			o.Queue = q
		})
		stop := startCaptures(t, h, 1)
		time.Sleep(time.Minute)
		stop()
		for i, n := range q.texts[1 : len(q.texts)-1] {
			if n < flushBytes {
				t.Errorf("store %d has %d bytes of text, want at least %d", i+1, n, flushBytes)
			}
		}
	})
}

// TestCaptureWaitsForRoom (Spec 5.11.1 "Memory"): a capture that gets no room
// waits, and its log waits on the node. It drops no line.
func TestCaptureWaitsForRoom(t *testing.T) {
	logs := &blockLogs{block: logBlock(8, 1000, true)}
	logs.size = len(logs.block)
	q := &outageQueue{lines: map[uuid.UUID]int{}}
	h := newHarness(t, func(o *Options) {
		o.Logs = logs
		q.Queue = o.Queue
		o.Queue = q
		o.Timings.LogFlush = 20 * time.Millisecond
	})
	if !h.c.logRoom.TryAcquire(captureBytes) {
		t.Fatal("the room is not free")
	}
	startCaptures(t, h, 1)
	time.Sleep(300 * time.Millisecond)
	if n := q.stored(); n != 0 {
		t.Fatalf("%d lines stored without room", n)
	}
	h.c.logRoom.Release(captureBytes)
	h.eventually("all lines stored", func() bool { return q.stored() == 8 })
}

// TestCaptureRoomOfLastLine (Spec 5.11.1 "Memory"): a new leader follows the
// log of a container that ended. The last line is long, has no end and is
// stored already, so the capture drops it. It gives the room of the line back.
func TestCaptureRoomOfLastLine(t *testing.T) {
	line := bytes.TrimSuffix(logBlock(1, 1<<20, true), []byte("\n"))
	at, _ := splitTimestamp(line)
	h := newHarness(t, func(o *Options) {
		o.Logs = logSourceFunc(func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(line)), nil })
		o.Resume = func(context.Context, uuid.UUID, int) (int, time.Time, int64, error) { return 1, at, 0, nil }
	})
	id := uuid.New()
	js := newJobState(ClaimedJob{ID: id.String(), Attempt: 1, Repository: "coderpunch/app"}, id)
	cp := &capture{done: make(chan struct{})}
	cp.ended.Store(true)
	h.c.runCapture(t.Context(), &term{ctx: t.Context(), f: h.f}, js, cp)
	if !h.c.logRoom.TryAcquire(captureBytes) {
		t.Error("the capture ended and still has room")
	}
}

// TestCaptureRoomOfCutStream (Spec 5.11.1 "Memory"): a log stream breaks in a
// long line, and the next stream starts with a long line that is stored
// already. The capture gives the room of both back. Else the code of one job
// could take the room of all captures with such lines.
func TestCaptureRoomOfCutStream(t *testing.T) {
	line := func(i int) string {
		return stamp(time.Date(2026, 12, 26, 10, 0, i, 0, time.UTC), strings.Repeat("x", 2*itemBytes))
	}
	all := &blockLogs{block: []byte(line(0) + line(1) + line(2))}
	all.size = len(all.block)
	var follows atomic.Int32
	q := &outageQueue{lines: map[uuid.UUID]int{}}
	h := newHarness(t, func(o *Options) {
		o.Logs = logSourceFunc(func(ctx context.Context) (io.ReadCloser, error) {
			if follows.Add(1) == 1 {
				return io.NopCloser(strings.NewReader(line(0) + line(1)[:itemBytes*3/2])), nil
			}
			return all.Follow(ctx, "", "", time.Time{})
		})
		o.Timings.LogFlush = 20 * time.Millisecond
		q.Queue = o.Queue
		o.Queue = q
	})
	startCaptures(t, h, 1)
	h.eventually("the lines are stored", func() bool { return q.stored() == 3 })
	h.eventually("the room is free while the job runs", func() bool { return h.c.logRoom.TryAcquire(captureBytes) })
}

// TestCaptureRoomAfterLimit (Spec 5.11.1): the code of a job prints on after
// the capture has stored limits.uploads.logMaxBytes. The lines that the capture
// does not store need no room, so the job does not stop the captures of the
// other jobs.
func TestCaptureRoomAfterLimit(t *testing.T) {
	r, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	q := &outageQueue{lines: map[uuid.UUID]int{}}
	h := newHarness(t, func(o *Options) {
		o.Logs = logSourceFunc(func(context.Context) (io.ReadCloser, error) { return r, nil })
		o.Config.Limits.Uploads.LogMaxBytes = "1Mi"
		q.Queue = o.Queue
		o.Queue = q
	})
	startCaptures(t, h, 1)
	output := func() { // returns when the capture has read the lines
		if _, err := w.Write(logBlock(2000, 1000, true)); err != nil {
			t.Fatal(err)
		}
	}
	output()
	const lines = (1<<20+1000)/1001 + 1 // with the marker
	h.eventually("the lines up to the limit are stored", func() bool { return q.stored() == lines })
	output()
	h.eventually("the room is free while the job runs", func() bool { return h.c.logRoom.TryAcquire(captureBytes) })
}

// TestCaptureUnfinishedLines (Spec 5.11.1 "Memory"): the code of a job can
// keep a line of 1 MiB open as long as the job runs. The lines of 50 such
// jobs do not take the room of the capture of one more job.
func TestCaptureUnfinishedLines(t *testing.T) {
	const jobs = 50
	open := &blockLogs{block: bytes.TrimSuffix(logBlock(1, 2<<20, true), []byte("\n")), size: 2 << 20}
	short := &blockLogs{block: logBlock(3, 100, true)}
	short.size = len(short.block)
	var follows atomic.Int32
	q := &outageQueue{lines: map[uuid.UUID]int{}}
	h := newHarness(t, func(o *Options) {
		o.Logs = logSourceFunc(func(ctx context.Context) (io.ReadCloser, error) {
			if follows.Add(1) <= jobs {
				return open.Follow(ctx, "", "", time.Time{})
			}
			return short.Follow(ctx, "", "", time.Time{})
		})
		q.Queue = o.Queue
		o.Queue = q
	})
	startCaptures(t, h, jobs)
	h.eventually("the open lines are read", func() bool { return open.read.Load() == jobs*int64(open.size) })
	startCaptures(t, h, 1)
	h.eventually("the lines of the other job are stored", func() bool { return q.stored() == 3 })
}

type logSourceFunc func(ctx context.Context) (io.ReadCloser, error)

func (f logSourceFunc) Follow(ctx context.Context, _, _ string, _ time.Time) (io.ReadCloser, error) {
	return f(ctx)
}

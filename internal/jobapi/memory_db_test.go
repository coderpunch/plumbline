package jobapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/klauspost/compress/gzip"

	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
)

// zeroReader and noiseReader are bodies of a debug log that take no memory.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type noiseReader struct{ *rand.ChaCha8 }

// discard is the client of a restore: it takes each byte and keeps none.
type discard struct {
	h    http.Header
	code int
	n    int64
}

func (d *discard) Header() http.Header         { return d.h }
func (d *discard) WriteHeader(code int)        { d.code = code }
func (d *discard) Write(p []byte) (int, error) { d.n += int64(len(p)); return len(p), nil }

// uploadPeak sends an upload through the handler, with a gzip stream that
// does not compress, and returns the status, the largest live heap of the
// upload, and the live heap before it. The body of the test is not in the
// first number.
func (e *tenv) uploadPeak(t *testing.T, path, token string, body []byte) (status int, peak, base int64) {
	t.Helper()
	var z bytes.Buffer
	z.Grow(len(body) + len(body)/100 + 1024)
	w, err := gzip.NewWriterLevel(&z, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(z.Bytes()))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Encoding", "gzip")
	r.Header.Set(HeaderContentSHA256, sha(body))
	rec := httptest.NewRecorder()
	base = logstoretest.LiveHeap()
	peak = logstoretest.PeakHeap(func() { e.h.ServeHTTP(rec, r) })
	runtime.KeepAlive(body)
	runtime.KeepAlive(z.Bytes())
	return rec.Code, peak, base
}

func mib(n int64) string { return fmt.Sprintf("%.2f MiB", float64(n)/(1<<20)) }

// insertTracer measures the insert of a repository cache inside its upload:
// the live heap at the start, and the bytes that the insert allocates. The
// sum is above the live heap at each time of the insert.
type insertTracer struct{ live, start, allocated int64 }

func (i *insertTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if d.SQL != cacheInsertSQL {
		return ctx
	}
	i.live, i.start = logstoretest.LiveHeap(), allocated()
	return context.WithValue(ctx, i, true)
}

func (i *insertTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(i) != nil {
		i.allocated = allocated() - i.start
	}
}

// fillClientBuffer cuts the payload of a file so that its compressed copy
// fills the buffer of the database client: a large buffer has a multiple of
// 8 KiB, and the client moves the bytes into a larger one when the end of
// the message does not fit. The job selects the size of the file, so it can
// do this too.
func fillClientBuffer(t *testing.T, file []byte) []byte {
	t.Helper()
	enc, err := logstore.NewZstdWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := (&pgproto3.Parse{Query: cacheInsertSQL}).Encode(nil)
	msgs, _ = (&pgproto3.Bind{ParameterFormatCodes: make([]int16, 6), Parameters: [][]byte{[]byte("1"), {}}}).Encode(msgs)
	for range 10 {
		over := (len(msgs) + len(enc.EncodeAll(file, nil)) + 60) % (8 << 10)
		if over < 20 {
			return file
		}
		file = append(file[:len(file)-len(`"}`)-over], `"}`...)
	}
	t.Fatal("no size of the file fills the buffer")
	return nil
}

// TestCacheUploadMemory checks Spec 7.5 (the memory of the uploads): the
// upload of a repository cache holds at most its reservation, for each file
// of the largest size, valid or not (TestCheckCacheFileMemory has more files
// for the check itself). The largest uploads of three jobs fit into the
// budget at the same time. After the uploads the process keeps only the
// encoder.
func TestCacheUploadMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	e := newEnv(t, Limits{})
	bound := e.svc.Limits().cacheMemory()
	if 3*bound > DefaultUploadMemoryBytes {
		t.Errorf("three cache uploads need %s of a budget of %s", mib(3*bound), mib(DefaultUploadMemoryBytes))
	}
	cfg, insert := e.API.Config(), &insertTracer{}
	cfg.ConnConfig.Tracer = insert
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e.svc.pool = pool

	start := logstoretest.LiveHeap()
	for i, c := range append([]hostileCache{hostileCaches[0]}, hostileCaches[:4]...) {
		name := c.name
		if i == 0 {
			name = "full buffer"
		}
		t.Run(name, func(t *testing.T) {
			j := e.ActiveJob(t, fmt.Sprintf("coderpunch/hostile%d", i))
			body := c.file(j.FullName, DefaultCacheMaxBytes)
			if len(body) != DefaultCacheMaxBytes {
				t.Fatalf("file of %d bytes", len(body))
			}
			if i == 0 {
				body = fillClientBuffer(t, body)
			}
			want := http.StatusNoContent
			if !c.valid() {
				want = http.StatusBadRequest
			}
			*insert = insertTracer{}
			got, peak, base := e.uploadPeak(t, PathRepoCache, j.Token, body)
			t.Logf("%d bytes, status %d, peak %s", len(body), got, mib(peak))
			if got != want {
				t.Errorf("status %d for %d bytes, want %d", got, len(body), want)
			}
			if peak > bound {
				t.Errorf("the upload holds %s, the reservation is %s", mib(peak), mib(bound))
			}
			if !c.valid() {
				return
			}
			live := insert.live - base
			t.Logf("the insert starts with %s and allocates %s", mib(live), mib(insert.allocated))
			// The body is garbage before the insert, and the compressed copy has
			// no unused space.
			if live > DefaultCacheMaxBytes+uploadWorkMemory {
				t.Errorf("the insert starts with %s", mib(live))
			}
			if live+insert.allocated > bound {
				t.Errorf("the insert holds up to %s, the reservation is %s", mib(live+insert.allocated), mib(bound))
			}
			// The client makes one copy of the parameter.
			if i == 1 && insert.allocated > live+1<<20 {
				t.Errorf("the insert of %s allocates %s", mib(live), mib(insert.allocated))
			}
		})
	}
	held := logstoretest.LiveHeap() - start
	t.Logf("the process holds %s after the uploads", mib(held))
	if held > uploadWorkMemory {
		t.Errorf("the process holds %s after the uploads", mib(held))
	}
	runtime.KeepAlive(e)
}

// TestReportUploadMemory is TestCacheUploadMemory for the report.
func TestReportUploadMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	e := newEnv(t, Limits{})
	lim := e.svc.Limits()
	random := noise(DefaultReportMaxBytes)
	random[0], random[len(random)-1] = '"', '"'
	list := bytes.Repeat([]byte("1,"), DefaultReportMaxBytes/2)
	list[0], list[len(list)-1] = '[', ']'
	for i, c := range []struct {
		name string
		body []byte
		want int
	}{
		{"random text", random, http.StatusNoContent},
		{"list of numbers", append([]byte("[1"), list[2:]...), http.StatusNoContent},
		{"no end", append([]byte("[1"), bytes.Repeat([]byte(",1"), DefaultReportMaxBytes/2-1)...), http.StatusBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			j := e.ActiveJob(t, fmt.Sprintf("coderpunch/report%d", i))
			got, peak, _ := e.uploadPeak(t, PathReport, j.Token, c.body)
			t.Logf("%d bytes, status %d, peak %s", len(c.body), got, mib(peak))
			if got != c.want {
				t.Errorf("status %d, want %d", got, c.want)
			}
			if peak > lim.reportMemory() {
				t.Errorf("the upload holds %s, the reservation is %s", mib(peak), mib(lim.reportMemory()))
			}
		})
	}
}

// TestLogUploadMemory is TestCacheUploadMemory for the debug log, with each
// kind of store. A log of equal bytes has an empty spool, so it shows the
// memory besides the spool; this part does not grow with the limit, so the
// test uses a lower one.
func TestLogUploadMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	const max = 32 << 20
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("ETag", `"e"`)
	}))
	envs := map[string]*tenv{
		logstore.TypePostgres: newEnv(t, Limits{LogMaxBytes: max}),
		logstore.TypeS3:       newS3Env(t, s3.URL, 0, 0),
	}
	t.Cleanup(s3.Close)
	for _, c := range []struct {
		store, name string
		body        io.Reader
		spool       int64
	}{
		{logstore.TypePostgres, "random bytes", noiseReader{rand.NewChaCha8([32]byte{1})}, max},
		{logstore.TypePostgres, "equal bytes", zeroReader{}, spoolChunk},
		{logstore.TypeS3, "random bytes", noiseReader{rand.NewChaCha8([32]byte{1})}, max},
		{logstore.TypeS3, "equal bytes", zeroReader{}, spoolChunk},
	} {
		t.Run(c.store+" "+c.name, func(t *testing.T) {
			e := envs[c.store]
			e.svc.limits.LogMaxBytes = max
			j := e.ActiveJob(t, "coderpunch/"+strings.ReplaceAll(c.name, " ", "-"))
			r := httptest.NewRequest(http.MethodPut, PathLog, io.LimitReader(c.body, max+1))
			r.Header.Set("Authorization", "Bearer "+j.Token)
			w := httptest.NewRecorder()
			peak := logstoretest.PeakHeap(func() { e.h.ServeHTTP(w, r) })
			t.Logf("status %d, peak %s", w.Code, mib(peak))
			if w.Code != http.StatusNoContent {
				t.Errorf("status %d: %s", w.Code, w.Body.String())
			}
			if bound := c.spool + logWorkMemory; peak > bound {
				t.Errorf("the upload holds %s, the reservation is %s", mib(peak), mib(bound))
			}
		})
	}
}

// lastByte is a body that calls wait before its last byte.
type lastByte struct {
	data []byte
	wait func()
}

func (l *lastByte) Read(p []byte) (int, error) {
	if len(l.data) == 0 {
		return 0, io.EOF
	}
	if len(l.data) == 1 {
		l.wait()
	}
	n := copy(p, l.data[:max(len(l.data)-1, 1)])
	l.data = l.data[n:]
	return n, nil
}

// TestUploadsTogether checks Spec 7.5 with the uploads of six jobs and a
// budget for three of them: together the uploads hold at most the budget.
// The bodies wait before their last byte and then go on at the same time, so
// the largest buffers of the uploads are in memory together. The stats have
// no reservation: all six together hold less than 6 MiB.
func TestUploadsTogether(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	const jobs, room, max = 6, 3, 8 << 20
	lim := Limits{LogMaxBytes: max, ReportMaxBytes: max, CacheMaxBytes: max}
	for _, c := range []struct {
		path  string
		unit  int64 // the memory of one upload
		bound int64
		ready int // the uploads that read their body at the same time
		body  func(repo string) []byte
	}{
		{PathLog, lim.logMemory(), room * lim.logMemory(), room, func(string) []byte { return noise(max) }},
		{PathReport, lim.reportMemory(), room * lim.reportMemory(), room, func(string) []byte { return append(append([]byte{'"'}, noise(max-2)...), '"') }},
		{PathRepoCache, lim.cacheMemory(), room * lim.cacheMemory(), room, func(repo string) []byte { return hostileCaches[0].file(repo, max) }},
		{PathStats, 1 << 20, jobs << 20, jobs, func(string) []byte {
			return append(statsBody, bytes.Repeat([]byte(" "), StatsMaxBytes-len(statsBody))...)
		}},
	} {
		t.Run(c.path, func(t *testing.T) {
			e := newEnvMemory(t, lim, room*c.unit)
			waiting, release := make(chan struct{}, jobs), make(chan struct{})
			requests, answers := make([]*http.Request, jobs), make([]*httptest.ResponseRecorder, jobs)
			for i := range requests {
				j := e.ActiveJob(t, fmt.Sprintf("coderpunch/together%d", i))
				body := c.body(j.FullName)
				r := httptest.NewRequest(http.MethodPut, c.path, &lastByte{body, func() { waiting <- struct{}{}; <-release }})
				r.Header.Set("Authorization", "Bearer "+j.Token)
				r.Header.Set(HeaderContentSHA256, sha(body))
				requests[i], answers[i] = r, httptest.NewRecorder()
			}
			peak := logstoretest.PeakHeap(func() {
				var wg sync.WaitGroup
				for i, r := range requests {
					wg.Go(func() { e.h.ServeHTTP(answers[i], r) })
				}
				for range c.ready {
					<-waiting
				}
				close(release)
				wg.Wait()
			})
			t.Logf("peak %s of %s", mib(peak), mib(c.bound))
			for _, w := range answers {
				expect(t, w, http.StatusNoContent, "")
			}
			if peak > c.bound {
				t.Errorf("the uploads hold %s, the budget is %s", mib(peak), mib(c.bound))
			}
			runtime.KeepAlive(requests)
		})
	}
}

// TestStatsUploadMemory checks Spec 7.5: a stats upload has no reservation,
// because it holds less than 1 MiB for each body.
func TestStatsUploadMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	e := newEnv(t, Limits{})
	fill := func(before, part, after string) []byte {
		return []byte(before + strings.Repeat(part, (StatsMaxBytes-len(before)-len(after))/len(part)) + after)
	}
	disk := `{"source":"` + strings.Repeat("\u00e9", maxDiskText/2) + `","target":"t"}`
	for i, c := range []struct {
		name string
		body []byte
		want int
	}{
		{"empty elements", fill(`{"disks":[{}`, ",{}", "]}"), http.StatusBadRequest},
		{"lists", fill(`{"disks":[{}`, ",[]", "]}"), http.StatusBadRequest},
		{"equal members", fill(`{"exitCode":0`, `,"disks":[]`, "}"), http.StatusNoContent},
		{"unknown name", fill(`{"`, "ÿ", `":0}`), http.StatusBadRequest},
		{"long texts", []byte(`{"disks":[` + disk + "," + disk + "," + disk + "," + disk + "," + disk + `]}`), http.StatusNoContent},
	} {
		t.Run(c.name, func(t *testing.T) {
			j := e.ActiveJob(t, fmt.Sprintf("coderpunch/stats%d", i))
			got, peak, _ := e.uploadPeak(t, PathStats, j.Token, c.body)
			t.Logf("%d bytes, status %d, peak %s", len(c.body), got, mib(peak))
			if got != c.want {
				t.Errorf("status %d, want %d", got, c.want)
			}
			if peak > 1<<20 {
				t.Errorf("the upload holds %s", mib(peak))
			}
		})
	}
}

// TestRestoreMemory checks Spec 7.5: a restore holds at most its
// reservation, and after it the connection of the pool keeps no buffer of
// the size of the stored copy. A stored copy just above a power of two gets
// the worst buffer of the database client.
func TestRestoreMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	e := newEnv(t, Limits{})
	base := logstoretest.LiveHeap()
	for i, n := range []int{DefaultCacheMaxBytes, 17 << 20} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			j := e.ActiveJob(t, fmt.Sprintf("coderpunch/restore%d", i))
			file := cacheFile(j.FullName, 1, "")
			file = bytes.Replace(file, []byte(`"payload":""`), append(append([]byte(`"payload":"`), noise(n-len(file))...), '"'), 1)
			expect(t, e.put(PathRepoCache, j.Token, file, map[string]string{"Content-Encoding": "identity"}), 204, "")
			raw := int64(len(file))
			size := e.Int(t, `SELECT size_bytes FROM plumbline.repo_cache WHERE repo_id = $1`, j.RepoID)
			for _, enc := range []string{"gzip", "identity"} {
				r := httptest.NewRequest(http.MethodGet, PathRepoCache, nil)
				r.Header.Set("Authorization", "Bearer "+j.Token)
				r.Header.Set("Accept-Encoding", enc)
				w := &discard{h: http.Header{}}
				peak := logstoretest.PeakHeap(func() { e.h.ServeHTTP(w, r) })
				t.Logf("%s: raw %s, stored %s, status %d, %d bytes, peak %s", enc, mib(raw), mib(size), w.code, w.n, mib(peak))
				if w.code != http.StatusOK || w.n == 0 {
					t.Errorf("%s: status %d, %d bytes", enc, w.code, w.n)
				}
				if bound := restoreMemory(raw); peak > bound {
					t.Errorf("%s: the restore holds %s, the reservation is %s", enc, mib(peak), mib(bound))
				}
			}
		})
	}
	held := logstoretest.LiveHeap() - base
	t.Logf("the process holds %s after the restores", mib(held))
	if held > uploadWorkMemory {
		t.Errorf("the process holds %s after the restores", mib(held))
	}
}

// blockedWriter is a client that does not read. The first Write is the
// header of the gzip stream, before the memory of the writer; the second
// one waits.
type blockedWriter struct {
	discard
	header           bool
	blocked, release chan struct{}
}

func (b *blockedWriter) Write(p []byte) (int, error) {
	if !b.header {
		b.header = true
		return len(p), nil
	}
	close(b.blocked)
	<-b.release
	return 0, errors.New("the client is gone")
}

// TestRestoreGzipMemory checks Spec 7.5: the reservation of the restore of a
// very small copy also covers the gzip writer of its response, for the time
// that the client does not read.
func TestRestoreGzipMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	e := newEnv(t, Limits{})
	j := e.ActiveJob(t, "coderpunch/restore-gzip")
	file := cacheFile(j.FullName, 1, "p")
	expect(t, e.put(PathRepoCache, j.Token, file, nil), 204, "")
	r := httptest.NewRequest(http.MethodGet, PathRepoCache, nil)
	r.Header.Set("Authorization", "Bearer "+j.Token)
	r.Header.Set("Accept-Encoding", "gzip")
	w := &blockedWriter{discard: discard{h: http.Header{}}, blocked: make(chan struct{}), release: make(chan struct{})}
	base := logstoretest.LiveHeap()
	done := make(chan struct{})
	go func() { defer close(done); e.h.ServeHTTP(w, r) }()
	<-w.blocked
	held := logstoretest.LiveHeap() - base
	close(w.release)
	<-done
	t.Logf("a response that waits holds %s", mib(held))
	if bound := restoreMemory(int64(len(file))); held > bound {
		t.Errorf("the restore holds %s, the reservation is %s", mib(held), mib(bound))
	}
}

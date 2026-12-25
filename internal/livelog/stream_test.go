package livelog

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/logstore"
)

// fakeSource is a source in memory: the chunks of one or more jobs and the
// state of each job. It counts the chunk reads.
type fakeSource struct {
	mu     sync.Mutex
	byJob  map[uuid.UUID][]logstore.StoredChunk
	states map[uuid.UUID]jobState
	reads  atomic.Int64
	fail   error
}

func newFake() *fakeSource {
	return &fakeSource{byJob: map[uuid.UUID][]logstore.StoredChunk{}, states: map[uuid.UUID]jobState{}}
}

func (f *fakeSource) add(job uuid.UUID, seq int64, lines ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	f.byJob[job] = append(f.byJob[job], logstore.StoredChunk{Seq: seq, Attempt: 1, Lines: []byte(b.String())})
}

func (f *fakeSource) set(job uuid.UUID, st jobState) {
	f.mu.Lock()
	f.states[job] = st
	f.mu.Unlock()
}

func (f *fakeSource) state(_ context.Context, job uuid.UUID) (jobState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return jobState{}, f.fail
	}
	return f.states[job], nil
}

func (f *fakeSource) chunks(_ context.Context, job uuid.UUID, afterSeq int64, limit int) ([]logstore.StoredChunk, error) {
	f.reads.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	var out []logstore.StoredChunk
	for _, c := range f.byJob[job] {
		if c.Seq > afterSeq && len(out) < limit {
			out = append(out, c)
		}
	}
	return out, nil
}

// testOptions are short durations for the tests.
func testOptions() Options {
	return Options{Poll: 10 * time.Millisecond, KeepAlive: time.Hour, MaxDuration: time.Hour,
		WriteDeadline: time.Second, MaxStreams: 50, Now: time.Now,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// server serves the streams of s for the job in the path /<jobId>, with
// the header Last-Event-ID parsed as the handlers do.
func server(t *testing.T, s *Streamer) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		job := uuid.MustParse(strings.TrimPrefix(r.URL.Path, "/"))
		from, _, err := ParseLastEventID(r.Header.Get(headerLastEventID))
		if err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		if err := s.Serve(w, r, job, from); errors.Is(err, ErrTooManyStreams) {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "too many", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, srv *httptest.Server, job uuid.UUID, lastEventID string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/"+job.String(), nil)
	if lastEventID != "" {
		req.Header.Set(headerLastEventID, lastEventID)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// readAll reads the body to the close, with a time limit.
func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(resp.Body)
		done <- string(b)
	}()
	select {
	case s := <-done:
		return s
	case <-time.After(10 * time.Second):
		t.Fatal("the stream did not close")
		return ""
	}
}

// readUntil reads the body until it contains want, with a time limit.
func readUntil(t *testing.T, br *bufio.Reader, want string) string {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		var b strings.Builder
		for !strings.Contains(b.String(), want) {
			line, err := br.ReadString('\n')
			b.WriteString(line)
			if err != nil {
				break
			}
		}
		got <- b.String()
	}()
	select {
	case s := <-got:
		if !strings.Contains(s, want) {
			t.Fatalf("stream %q has no %q", s, want)
		}
		return s
	case <-time.After(10 * time.Second):
		t.Fatalf("no %q", want)
		return ""
	}
}

const exampleLine = `{"level":30,"msg":"Repository started","repository":"coderpunch/h3xinfra","logContext":"fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb","time":"2026-11-28T10:12:05.002Z"}`

// TestEventGolden checks the bytes of the example of Spec 7.4: the event
// log with id <chunk seq>:<line>, and the event end with the job ID and
// the status.
func TestEventGolden(t *testing.T) {
	want := "id: 17:4\nevent: log\ndata: " + exampleLine + "\n\n" +
		"event: end\ndata: {\"jobId\":\"fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb\",\"status\":\"success\"}\n\n"
	b := appendLog(nil, Position{Seq: 17, Line: 4}, []byte(exampleLine))
	b = appendEnd(b, uuid.MustParse("fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb"), "success")
	if string(b) != want {
		t.Fatalf("got\n%s\nwant\n%s", b, want)
	}
	if keepAlive != ": keep-alive\n\n" {
		t.Fatalf("keep-alive %q", keepAlive)
	}
}

// TestChunkLines checks the line rules of Spec 7.4 (M4 critic addition
// C-7): one event for each JSON line; a line that is not JSON, and a line
// that the controller cut (Spec 5.11.1), get no event but count in the line
// number; a CR byte inside a JSON line splits the data into two fields;
// the cursor skips the lines before it.
func TestChunkLines(t *testing.T) {
	cut := `{"msg":"` + strings.Repeat("x", 40) // a cut line is not valid JSON
	c := logstore.StoredChunk{Seq: 3, Lines: []byte(`{"a":1}` + "\nnot json\n" + cut + "\n" + `{"b":` + "\r" + `2}` +
		"\n42\n" + `{"c":3}` + "\r\n")}
	for _, tc := range []struct {
		name string
		cur  cursor
		want string
	}{
		{"all", cursor{}, "id: 3:0\nevent: log\ndata: {\"a\":1}\n\n" +
			"id: 3:3\nevent: log\ndata: {\"b\":\ndata: 2}\n\n" +
			"id: 3:5\nevent: log\ndata: {\"c\":3}\ndata: \n\n"},
		{"after 3:0", after(Position{Seq: 3, Line: 0}), "id: 3:3\nevent: log\ndata: {\"b\":\ndata: 2}\n\n" +
			"id: 3:5\nevent: log\ndata: {\"c\":3}\ndata: \n\n"},
		{"after 3:5", after(Position{Seq: 3, Line: 5}), ""},
		{"later chunk", cursor{seq: 4}, ""},
	} {
		got, next := appendChunk(nil, c, tc.cur)
		if string(got) != tc.want {
			t.Errorf("%s: got %q\nwant %q", tc.name, got, tc.want)
		}
		if next != (cursor{seq: 4}) {
			t.Errorf("%s: cursor %+v", tc.name, next)
		}
	}
	if a := after(Position{Seq: 2, Line: int(^uint(0) >> 1)}); a != (cursor{seq: 3}) {
		t.Errorf("after the largest line: %+v", a)
	}
}

// TestFinishedJob checks Spec 7.4: a job that ended before the connection
// gets the stored lines after the position, then end with the EE status,
// then the close. Without Last-Event-ID the stream starts at the first line
// (0:0); with it, after that line, also in the middle of a chunk and
// across the pages of the read. Without stored chunks it gets only end.
func TestFinishedJob(t *testing.T) {
	src := newFake()
	job := uuid.New()
	for seq := range int64(6) {
		src.add(job, seq, `{"s":`+string(rune('0'+seq))+`,"l":0}`, `{"s":`+string(rune('0'+seq))+`,"l":1}`)
	}
	src.set(job, jobState{ended: true, status: "failed"})
	empty := uuid.New()
	src.set(empty, jobState{ended: true, status: "success"})
	srv := server(t, newStreamer(testOptions(), src))

	resp := get(t, srv, job, "")
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != http.StatusOK || ct != "text/event-stream" {
		t.Fatalf("%d %q", resp.StatusCode, ct)
	}
	body := readAll(t, resp)
	if n := strings.Count(body, "event: log\n"); n != 12 || !strings.HasPrefix(body, "id: 0:0\n") ||
		!strings.Contains(body, "id: 5:1\n") {
		t.Fatalf("%d events: %q", n, body)
	}
	if !strings.HasSuffix(body, "event: end\ndata: {\"jobId\":\""+job.String()+"\",\"status\":\"failed\"}\n\n") {
		t.Fatalf("end: %q", body)
	}

	body = readAll(t, get(t, srv, job, "4:0"))
	if !strings.HasPrefix(body, "id: 4:1\n") || strings.Count(body, "event: log\n") != 3 || !strings.Contains(body, "event: end\n") {
		t.Fatalf("after 4:0: %q", body)
	}
	// Spec 7.4: an id after the stored chunks is valid; the job ended, so
	// only end follows.
	if body = readAll(t, get(t, srv, job, "99:0")); !strings.HasPrefix(body, "event: end\n") {
		t.Fatalf("after 99:0: %q", body)
	}
	if body = readAll(t, get(t, srv, empty, "")); body != "event: end\ndata: {\"jobId\":\""+empty.String()+"\",\"status\":\"success\"}\n\n" {
		t.Fatalf("no chunks: %q", body)
	}
}

// TestActiveJob checks Spec 7.4 for a job that runs: a pending job gets
// keep-alive comments until its first chunk; new chunks follow within the
// poll; when the job ends, the stream reads the chunks one more time and
// then sends end.
func TestActiveJob(t *testing.T) {
	src := newFake()
	job := uuid.New()
	o := testOptions()
	o.KeepAlive = 30 * time.Millisecond
	srv := server(t, newStreamer(o, src))
	resp := get(t, srv, job, "")
	br := bufio.NewReader(resp.Body)
	readUntil(t, br, ": keep-alive\n\n")

	src.add(job, 0, `{"n":0}`)
	if got := readUntil(t, br, "id: 0:0\n"); strings.Contains(got, "event: end") {
		t.Fatalf("end too early: %q", got)
	}
	src.add(job, 1, `{"n":1}`)
	readUntil(t, br, "id: 1:0\n")
	// The end and a last chunk in the same poll: the chunk comes first.
	src.mu.Lock()
	src.byJob[job] = append(src.byJob[job], logstore.StoredChunk{Seq: 2, Lines: []byte("{\"n\":2}\n")})
	src.states[job] = jobState{ended: true, status: "success"}
	src.mu.Unlock()
	rest := readUntil(t, br, "event: end\n")
	if !strings.Contains(rest, "id: 2:0\n") || strings.Index(rest, "id: 2:0") > strings.Index(rest, "event: end") {
		t.Fatalf("last chunk and end: %q", rest)
	}
	if extra, _ := io.ReadAll(br); !strings.HasPrefix(string(extra), "data: {") || !strings.HasSuffix(string(extra), "}\n\n") {
		t.Fatalf("after end: %q", extra)
	}
}

// TestSharedReader checks Spec 7.4 ("Each replica reads the chunks of one
// job one time each second for all its streams of that job") and Spec
// 10.2.3: five streams of one job cost one chunk read for each poll, not
// five, after the first read of each stream.
func TestSharedReader(t *testing.T) {
	src := newFake()
	job := uuid.New()
	o := testOptions()
	o.Poll = 50 * time.Millisecond
	s := newStreamer(o, src)
	srv := server(t, s)
	var brs []*bufio.Reader
	for range 5 {
		brs = append(brs, bufio.NewReader(get(t, srv, job, "").Body))
	}
	waitFor(t, "five streams on one hub", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.hubs) == 1 && len(s.hubs[job].subs) == 5
	})
	before := src.reads.Load()
	time.Sleep(10 * o.Poll)
	polls := src.reads.Load() - before
	if polls < 5 || polls > 12 {
		t.Fatalf("%d chunk reads in 10 polls with 5 streams, want about 10", polls)
	}
	src.add(job, 0, `{"n":0}`)
	for _, br := range brs {
		readUntil(t, br, "id: 0:0\n")
	}
}

// TestSharedReaderAheadStream checks Spec 7.4 ("Each replica reads the
// chunks of one job one time each second for all its streams of that job")
// and Spec 10.2.3 when the first stream of a job comes with a Last-Event-ID
// after the stored chunks (valid, Spec 7.4): a later stream without the
// header still gets its lines from the one reader, so the job costs one
// chunk read for each poll, and each stream gets only its own lines.
func TestSharedReaderAheadStream(t *testing.T) {
	src := newFake()
	job := uuid.New()
	for seq := range int64(11) {
		src.add(job, seq, `{"n":0}`)
	}
	o := testOptions()
	o.Poll = 50 * time.Millisecond
	s := newStreamer(o, src)
	srv := server(t, s)
	ahead := bufio.NewReader(get(t, srv, job, "12:0").Body)
	waitFor(t, "the first stream on a hub", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.hubs) == 1 && len(s.hubs[job].subs) == 1
	})
	late := bufio.NewReader(get(t, srv, job, "").Body)
	readUntil(t, late, "id: 10:0\n")
	waitFor(t, "two streams on one hub", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.hubs[job].subs) == 2
	})
	time.Sleep(2 * o.Poll) // the hub moves back to the chunks of the late stream
	before := src.reads.Load()
	time.Sleep(10 * o.Poll)
	if polls := src.reads.Load() - before; polls < 5 || polls > 12 {
		t.Fatalf("%d chunk reads in 10 polls with 2 streams, want about 10", polls)
	}
	src.add(job, 11, `{"n":11}`)
	src.add(job, 12, `{"n":12}`, `{"n":"12b"}`)
	got := readUntil(t, late, "id: 12:1\n")
	if !strings.Contains(got, "id: 11:0\n") {
		t.Fatalf("late stream: %q", got)
	}
	if got := readUntil(t, ahead, "id: 12:1\n"); strings.Contains(got, "id: 11:0") || strings.Contains(got, "id: 12:0") {
		t.Fatalf("ahead stream: %q", got)
	}
}

// TestCloseAfterMaxDuration checks Spec 7.4 and Spec 8.6: the server closes
// the stream MaxDuration after its start; the close sends no event; the
// reconnect with Last-Event-ID continues after that line.
func TestCloseAfterMaxDuration(t *testing.T) {
	src := newFake()
	job := uuid.New()
	src.add(job, 0, `{"n":0}`, `{"n":1}`)
	o := testOptions()
	o.MaxDuration = 100 * time.Millisecond
	srv := server(t, newStreamer(o, src))
	body := readAll(t, get(t, srv, job, ""))
	if strings.Contains(body, "event: end") || !strings.HasSuffix(body, "id: 0:1\nevent: log\ndata: {\"n\":1}\n\n") {
		t.Fatalf("first stream: %q", body)
	}
	src.add(job, 1, `{"n":2}`)
	if body = readAll(t, get(t, srv, job, "0:1")); body != "id: 1:0\nevent: log\ndata: {\"n\":2}\n\n" {
		t.Fatalf("reconnect: %q", body)
	}
}

// TestCloseWhileLinesArrive checks Spec 7.4 and M4 Q-48: the close
// MaxDuration after the start of the stream also comes while lines keep
// arriving, and it sends no event.
func TestCloseWhileLinesArrive(t *testing.T) {
	src := newFake()
	job := uuid.New()
	o := testOptions()
	o.MaxDuration = 300 * time.Millisecond
	srv := server(t, newStreamer(o, src))
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for seq := int64(0); ; seq++ {
			src.add(job, seq, fmt.Sprintf(`{"n":%d}`, seq))
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	start := time.Now()
	body := readAll(t, get(t, srv, job, ""))
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the stream closed after %s", d)
	}
	if strings.Contains(body, "event: end") || strings.Count(body, "event: log") < 3 ||
		!strings.HasSuffix(body, "\n\n") {
		t.Fatalf("stream: %q", body)
	}
}

// TestStreamCap checks Spec 7.1 and Spec 7.4: above MaxStreams the replica
// refuses a stream before any header with ErrTooManyStreams (the handlers
// answer 503 too-many-streams with Retry-After); a closed stream frees its
// place. HEAD does not count and reads no chunk.
func TestStreamCap(t *testing.T) {
	src := newFake()
	job := uuid.New()
	o := testOptions()
	o.MaxStreams = 2
	s := newStreamer(o, src)
	srv := server(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	for range 2 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/"+job.String(), nil)
		resp, err := srv.Client().Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("stream: %v %v", resp, err)
		}
		defer resp.Body.Close()
	}
	resp := get(t, srv, job, "")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "10" ||
		resp.Header.Get("Content-Type") == "text/event-stream" {
		t.Fatalf("third stream: %d %v", resp.StatusCode, resp.Header)
	}
	req, _ := http.NewRequest(http.MethodHead, srv.URL+"/"+job.String(), nil)
	head, err := srv.Client().Do(req)
	if err != nil || head.StatusCode != http.StatusOK || head.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("HEAD at the cap: %v %v", head, err)
	}
	_ = head.Body.Close()
	cancel()
	waitFor(t, "the closed streams free their places", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.open == 0 && len(s.hubs) == 0
	})
	if resp := get(t, srv, job, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("after the close: %d", resp.StatusCode)
	}
}

// TestHeadReadsNothing checks Spec 7.4: HEAD gets 200 with the headers of
// the stream and no body; it reads no chunk.
func TestHeadReadsNothing(t *testing.T) {
	src := newFake()
	job := uuid.New()
	src.add(job, 0, `{"n":0}`)
	srv := server(t, newStreamer(testOptions(), src))
	req, _ := http.NewRequest(http.MethodHead, srv.URL+"/"+job.String(), nil)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" || len(b) != 0 ||
		src.reads.Load() != 0 {
		t.Fatalf("HEAD %d %v %q, %d reads", resp.StatusCode, resp.Header, b, src.reads.Load())
	}
}

// TestStopDrain checks Spec 7.4 and Spec 10.1: at the start of the drain
// the server ends each open stream without end; a stream that starts in the
// drain ends at once without an event.
func TestStopDrain(t *testing.T) {
	src := newFake()
	job := uuid.New()
	src.add(job, 0, `{"n":0}`)
	s := newStreamer(testOptions(), src)
	srv := server(t, s)
	resp := get(t, srv, job, "")
	br := bufio.NewReader(resp.Body)
	readUntil(t, br, "data: {\"n\":0}\n")
	s.Stop()
	s.Stop() // idempotent
	rest, _ := io.ReadAll(br)
	if strings.Contains(string(rest), "event:") {
		t.Fatalf("after Stop: %q", rest)
	}
	resp = get(t, srv, job, "")
	if body := readAll(t, resp); resp.StatusCode != http.StatusOK || body != "" {
		t.Fatalf("in the drain: %d %q", resp.StatusCode, body)
	}
}

// TestMissedBatch checks the gap rule of the shared reader: a stream whose
// cursor is behind the first chunk of a batch reads the missing chunks
// itself, so it loses no line.
func TestMissedBatch(t *testing.T) {
	src := newFake()
	job := uuid.New()
	for seq := range int64(6) {
		src.add(job, seq, `{"n":`+string(rune('0'+seq))+`}`)
	}
	rec := httptest.NewRecorder()
	st := &stream{s: newStreamer(testOptions(), src), w: rec, rc: http.NewResponseController(rec),
		ctx: context.Background(), job: job, cur: cursor{seq: 2}}
	// The hub read up to seq 3; the batch has seq 4 and 5 only.
	b := batch{from: 3, chunks: []logstore.StoredChunk{src.byJob[job][4], src.byJob[job][5]}}
	if err := st.take(b); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range strings.Split(rec.Body.String(), "\n") {
		if id, ok := strings.CutPrefix(l, "id: "); ok {
			ids = append(ids, id)
		}
	}
	if !slices.Equal(ids, []string{"2:0", "3:0", "4:0", "5:0"}) || st.cur.seq != 6 {
		t.Fatalf("ids %v, cursor %+v", ids, st.cur)
	}
	// A batch that the stream already has in part: only the new lines.
	src.add(job, 6, `{"n":6}`)
	rec.Body.Reset()
	if err := st.take(batch{from: 4, chunks: []logstore.StoredChunk{src.byJob[job][5], src.byJob[job][6]}}); err != nil {
		t.Fatal(err)
	}
	if got := rec.Body.String(); got != "id: 6:0\nevent: log\ndata: {\"n\":6}\n\n" {
		t.Fatalf("overlap: %q", got)
	}
}

// TestReadFault checks that a read fault of the store at the start ends the
// stream without end (a reconnect tries again) and goes to the log, and
// that a fault of the shared reader keeps the stream open.
func TestReadFault(t *testing.T) {
	src := newFake()
	job := uuid.New()
	src.fail = errors.New("database down")
	var logBuf syncBuffer
	o := testOptions()
	o.Log = slog.New(slog.NewTextHandler(&logBuf, nil))
	o.KeepAlive = 20 * time.Millisecond
	s := newStreamer(o, src)
	srv := server(t, s)
	if body := readAll(t, get(t, srv, job, "")); body != "" {
		t.Fatalf("body %q", body)
	}
	if !strings.Contains(logBuf.String(), "database down") {
		t.Fatalf("log %q", logBuf.String())
	}
	src.mu.Lock()
	src.fail = nil
	src.mu.Unlock()
	br := bufio.NewReader(get(t, srv, job, "").Body)
	readUntil(t, br, ": keep-alive")
	src.mu.Lock()
	src.fail = errors.New("database blip")
	src.mu.Unlock()
	time.Sleep(5 * o.Poll)
	src.mu.Lock()
	src.fail = nil
	src.mu.Unlock()
	src.add(job, 0, `{"n":0}`)
	readUntil(t, br, "id: 0:0\n")
}

// TestReadDeadlineCleared checks Spec 7.1: the api role keeps its read
// timeout, and a stream that lasts longer than it is not cut (the read
// deadline would end the request context).
func TestReadDeadlineCleared(t *testing.T) {
	src := newFake()
	job := uuid.New()
	o := testOptions()
	o.MaxDuration = 600 * time.Millisecond
	o.KeepAlive = 50 * time.Millisecond
	s := newStreamer(o, src)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = s.Serve(w, r, job, Position{})
	}))
	srv.Config.ReadTimeout = 150 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)
	start := time.Now()
	resp := get(t, srv, job, "")
	body := readAll(t, resp)
	if d := time.Since(start); d < 500*time.Millisecond || strings.Count(body, ": keep-alive") < 5 {
		t.Fatalf("stream ended after %s: %q", d, body)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// syncBuffer is a log buffer for concurrent writers.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

package livelog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/logstore"
)

// headerLastEventID is the header of a reconnect (Spec 7.4).
const headerLastEventID = "Last-Event-ID"

// pageChunks is the number of chunks of one read.
//
// Design choice: 4 chunks, at most 1 MiB of lines (Spec 5.11.1: a chunk
// holds at most 256 KiB), so 50 streams that catch up at one time hold a
// bounded amount of memory. A full page is followed at once by the next
// one.
const pageChunks = 4

// writeHeaders writes the headers of the stream (Spec 7.4).
func writeHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

// jobState is the state of a job for the stream.
type jobState struct {
	ended  bool   // the job has its history row
	status string // the EE status of an ended job (job_history.termination)
	gone   bool   // no row: the retention removed the job
}

// source reads the job state and the chunks. pgSource is the store; the
// unit tests use a fake.
type source interface {
	state(ctx context.Context, job uuid.UUID) (jobState, error)
	chunks(ctx context.Context, job uuid.UUID, afterSeq int64, limit int) ([]logstore.StoredChunk, error)
}

// pgSource reads the tables of Spec 3.2 as plumbline_api.
type pgSource struct{ db DB }

// stateSQL reads the active row and the history row in one statement, so
// one snapshot sees the job in one of them while the finalize moves it
// (Spec 3.3.7). The status of end is the EE status of the job as JobReport
// and the job detail show it: job_history.termination (Spec 7.4).
const stateSQL = `SELECT EXISTS (SELECT 1 FROM plumbline.job WHERE id = $1),
       (SELECT termination FROM plumbline.job_history WHERE id = $1)`

func (p pgSource) state(ctx context.Context, job uuid.UUID) (jobState, error) {
	rows, err := p.db.Query(ctx, stateSQL, job)
	if err != nil {
		return jobState{}, err
	}
	defer rows.Close()
	var (
		active bool
		term   *string
	)
	if rows.Next() {
		err = rows.Scan(&active, &term)
	} else if err = rows.Err(); err == nil {
		err = pgx.ErrNoRows
	}
	switch {
	case err != nil:
		return jobState{}, err
	case active:
		return jobState{}, nil
	case term != nil:
		return jobState{ended: true, status: *term}, nil
	default:
		return jobState{gone: true}, nil
	}
}

func (p pgSource) chunks(ctx context.Context, job uuid.UUID, afterSeq int64, limit int) ([]logstore.StoredChunk, error) {
	if afterSeq >= maxSeq {
		// No chunk has a larger seq, and PostgreSQL refuses a parameter
		// beyond the range of the integer column (Spec 3.2.9).
		return nil, nil
	}
	return logstore.ChunksAfter(ctx, p.db, job, afterSeq, limit)
}

// maxSeq is the largest seq of a chunk: job_log_chunk.seq is an integer
// (Spec 3.2.9).
const maxSeq = math.MaxInt32

// cursor is the first line that a stream still has to send: line line of
// the chunk seq, then all lines of the later chunks.
type cursor struct {
	seq  int64
	line int
}

// after is the cursor of the line after p (the Last-Event-ID of Spec 7.4).
// A seq beyond the range of job_log_chunk.seq gives the cursor after every
// possible chunk: Spec 7.4 makes an id after the stored chunks valid, and
// the stream waits.
func after(p Position) cursor {
	if p.Seq > maxSeq {
		return cursor{seq: maxSeq + 1}
	}
	if p.Line == math.MaxInt {
		return cursor{seq: p.Seq + 1}
	}
	return cursor{seq: p.Seq, line: p.Line + 1}
}

// appendLog appends the event log of one JSON line (Spec 7.4). A carriage
// return is a line end of the event stream, so a line with CR bytes (JSON
// white space) goes out as several data fields; the client joins them with
// a line feed, which is the same JSON.
func appendLog(b []byte, p Position, line []byte) []byte {
	b = append(b, "id: "...)
	b = strconv.AppendInt(b, p.Seq, 10)
	b = append(b, ':')
	b = strconv.AppendInt(b, int64(p.Line), 10)
	b = append(b, "\nevent: log\n"...)
	for {
		part, rest, found := bytes.Cut(line, []byte{'\r'})
		b = append(b, "data: "...)
		b = append(b, part...)
		b = append(b, '\n')
		if !found {
			break
		}
		line = rest
	}
	return append(b, '\n')
}

// endData is the data of the event end (Spec 7.4).
type endData struct {
	JobID  string `json:"jobId"`
	Status string `json:"status"`
}

// appendEnd appends the event end (Spec 7.4).
func appendEnd(b []byte, job uuid.UUID, status string) []byte {
	data, _ := json.Marshal(endData{JobID: job.String(), Status: status})
	b = append(b, "event: end\ndata: "...)
	b = append(b, data...)
	return append(b, "\n\n"...)
}

// keepAlive is the comment of Spec 7.4.
const keepAlive = ": keep-alive\n\n"

// jsonLine reports whether a stored line is a JSON log line, the only lines
// that get an event (Spec 7.4: "one event for each JSON line"; M4 critic
// addition C-7). A line that the controller cut at 1 MiB (Spec 5.11.1) is
// not valid JSON, so it has no event.
//
// Design choice: a JSON line is a JSON object, the form of each CLI log
// line (bunyan); another JSON value, such as a number, has no event.
func jsonLine(l []byte) bool {
	t := bytes.TrimLeft(l, " \t\r")
	return len(t) > 0 && t[0] == '{' && json.Valid(l)
}

// appendChunk appends the events of the lines of c from cur on and returns
// the cursor after c. Each line counts in the line number, also a line
// without an event, so the ids are the same at each read (Spec 7.4).
func appendChunk(b []byte, c logstore.StoredChunk, cur cursor) ([]byte, cursor) {
	if c.Seq < cur.seq {
		return b, cur
	}
	first := 0
	if c.Seq == cur.seq {
		first = cur.line
	}
	lines := c.Lines
	for n := 0; len(lines) > 0; n++ {
		line, rest, _ := bytes.Cut(lines, []byte{'\n'})
		lines = rest
		if n >= first && jsonLine(line) {
			b = appendLog(b, Position{Seq: c.Seq, Line: n}, line)
		}
	}
	return b, cursor{seq: c.Seq + 1}
}

// batch is one read of the hub of a job.
type batch struct {
	from   int64 // the chunks are those with a seq larger than from
	chunks []logstore.StoredChunk
	full   bool     // a page of pageChunks: the next page follows at once
	st     jobState // read before the chunks (Spec 7.4: one more read after the end)
}

// hub is the one reader of the chunks of one job in the replica (Spec 7.4:
// "Each replica reads the chunks of one job one time each second for all
// its streams of that job"; Spec 10.2.3). Each Poll it reads the state of
// the job, then the chunks after the last chunk that it read, and hands the
// batch to each stream of the job.
type hub struct {
	job    uuid.UUID
	last   int64 // the seq after which the hub reads next; guarded by Streamer.mu
	subs   map[*sub]struct{}
	cancel context.CancelFunc
}

// sub is one stream on a hub. ch holds the newest batch; a stream that
// misses a batch sees the gap and reads the missing chunks itself.
type sub struct{ ch chan batch }

// join adds a stream to the hub of the job and starts the hub if the job
// has none. A new hub starts after the chunk before cur: the stream has
// read the chunks up to there. A stream whose cursor is behind the hub
// moves the hub back to it: the first stream may have come with a
// Last-Event-ID after the stored chunks (valid, Spec 7.4), and the streams
// behind such a hub would else each read the chunks themselves at each poll
// instead of the one reader of Spec 7.4 and Spec 10.2.3. A hub that reads
// a chunk again is harmless: appendChunk skips the lines before the cursor
// of each stream.
func (s *Streamer) join(job uuid.UUID, cur cursor) *sub {
	sb := &sub{ch: make(chan batch, 1)}
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hubs[job]
	if h == nil {
		ctx, cancel := context.WithCancel(context.Background())
		h = &hub{job: job, last: cur.seq - 1, subs: map[*sub]struct{}{}, cancel: cancel}
		s.hubs[job] = h
		go s.runHub(ctx, h)
	} else if cur.seq-1 < h.last {
		h.last = cur.seq - 1
	}
	h.subs[sb] = struct{}{}
	return sb
}

// leave removes a stream; the last stream of a job stops its hub.
func (s *Streamer) leave(job uuid.UUID, sb *sub) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hubs[job]
	if h == nil {
		return
	}
	delete(h.subs, sb)
	if len(h.subs) == 0 {
		h.cancel()
		delete(s.hubs, job)
	}
}

// runHub is the read loop of one hub.
func (s *Streamer) runHub(ctx context.Context, h *hub) {
	t := time.NewTicker(s.o.Poll)
	defer t.Stop()
	warned := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		err := s.readHub(ctx, h)
		switch {
		case err == nil:
			warned = false
		case ctx.Err() != nil:
			return
		case !warned:
			// The streams keep their keep-alives; the next Poll reads again.
			warned = true
			s.o.Log.Warn("livelog: read of the live log failed", "job_id", h.job, "error", err.Error())
		}
	}
}

// readHub reads the state, then the chunks after h.last page by page, and
// hands each page to the streams.
func (s *Streamer) readHub(ctx context.Context, h *hub) error {
	st, err := s.src.state(ctx, h.job)
	if err != nil {
		return err
	}
	for {
		s.mu.Lock()
		from := h.last
		s.mu.Unlock()
		cs, err := s.src.chunks(ctx, h.job, from, pageChunks)
		if err != nil {
			return err
		}
		b := batch{from: from, chunks: cs, full: len(cs) == pageChunks, st: st}
		s.broadcast(h, b)
		if !b.full {
			return nil
		}
	}
}

// broadcast moves the hub after the chunks of b and puts b in the slot of
// each stream of h; it replaces a batch that the stream did not take yet.
// A join that moved the hub back during the read keeps its place.
func (s *Streamer) broadcast(h *hub, b batch) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(b.chunks) > 0 && h.last == b.from {
		h.last = b.chunks[len(b.chunks)-1].Seq
	}
	for sb := range h.subs {
		select {
		case sb.ch <- b:
		default:
			select {
			case <-sb.ch:
			default:
			}
			sb.ch <- b
		}
	}
}

// stream is one open stream.
type stream struct {
	s   *Streamer
	w   http.ResponseWriter
	rc  *http.ResponseController
	ctx context.Context
	job uuid.UUID
	cur cursor
	buf []byte
}

// errDone ends a stream: the client is gone, or the stream sent end.
var errDone = errors.New("livelog: stream done")

// run sends the events until end, the close after MaxDuration, the drain or
// the end of the request.
func (st *stream) run() {
	s := st.s
	// Spec 7.4: the stream first sends the stored lines after the position;
	// a job that ended before the connection then gets end.
	if err := st.catchUp(); err != nil {
		st.logFault(err)
		return
	}
	sb := s.join(st.job, st.cur)
	defer s.leave(st.job, sb)
	keep := time.NewTicker(s.o.KeepAlive)
	defer keep.Stop()
	closeAt := time.NewTimer(s.o.MaxDuration)
	defer closeAt.Stop()
	for {
		var err error
		select {
		case <-st.ctx.Done():
			return
		case <-s.stop:
			// Spec 7.4, Spec 10.1: the drain ends the stream without end.
			return
		case <-closeAt.C:
			// Spec 7.4: the close after MaxDuration sends no event; the
			// client connects again with Last-Event-ID.
			return
		case <-keep.C:
			err = st.write([]byte(keepAlive))
		case b := <-sb.ch:
			err = st.take(b)
		}
		if err != nil {
			st.logFault(err)
			return
		}
	}
}

// take sends the lines of a batch of the hub. A batch that starts after
// the cursor (the stream missed a batch, or the hub is ahead of a new
// stream) gives a read of the stream itself.
func (st *stream) take(b batch) error {
	if b.from >= st.cur.seq {
		return st.catchUp()
	}
	for _, c := range b.chunks {
		st.buf, st.cur = appendChunk(st.buf, c, st.cur)
	}
	if err := st.flush(); err != nil {
		return err
	}
	if !b.full {
		return st.finish(b.st)
	}
	return nil
}

// catchUp reads the state of the job, then the chunks from the cursor to
// the last stored chunk, and sends their lines; then end if the job had
// ended before the read (Spec 7.4).
func (st *stream) catchUp() error {
	state, err := st.s.src.state(st.ctx, st.job)
	if err != nil {
		return err
	}
	for {
		cs, err := st.s.src.chunks(st.ctx, st.job, st.cur.seq-1, pageChunks)
		if err != nil {
			return err
		}
		for _, c := range cs {
			st.buf, st.cur = appendChunk(st.buf, c, st.cur)
		}
		if err := st.flush(); err != nil {
			return err
		}
		if len(cs) < pageChunks {
			return st.finish(state)
		}
	}
}

// finish sends end for an ended job and ends a stream of a job that no
// longer exists without end (Spec 7.4). It returns errDone to end the
// stream.
func (st *stream) finish(state jobState) error {
	switch {
	case state.ended:
		st.buf = appendEnd(st.buf, st.job, state.status)
		if err := st.flush(); err != nil {
			return err
		}
		return errDone
	case state.gone:
		// Design choice: the retention removed the job during the stream.
		// The stream ends without end; a reconnect gets 404 job-not-found.
		return errDone
	}
	return nil
}

// flush writes the buffered events.
func (st *stream) flush() error {
	if len(st.buf) == 0 {
		return nil
	}
	err := st.write(st.buf)
	st.buf = st.buf[:0]
	return err
}

// write sends b with the write deadline of Spec 7.1 moved forward first.
func (st *stream) write(b []byte) error {
	_ = st.rc.SetWriteDeadline(st.s.o.Now().Add(st.s.o.WriteDeadline))
	if _, err := st.w.Write(b); err != nil {
		return errDone
	}
	if err := st.rc.Flush(); err != nil {
		return errDone
	}
	return nil
}

// logFault logs a read fault of the stream; errDone and the end of the
// request are no fault.
func (st *stream) logFault(err error) {
	if errors.Is(err, errDone) || st.ctx.Err() != nil {
		return
	}
	st.s.o.Log.Warn("livelog: read of the live log failed", "job_id", st.job, "error", err.Error())
}

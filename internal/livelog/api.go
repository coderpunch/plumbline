// Package livelog is the live log of a job as server-sent events (Spec
// 7.4 "Live log stream", Spec 8.6 job log): one engine for the extension
// endpoint GET /plumbline/v1/jobs/{jobId}/log/stream and for the stream of
// the Web UI. The source is the stdout chunks of the job (Spec 5.11).
//
// This file is the contract of the M4 plan (Section 2.7); stream.go is the
// engine: the event encoder, the shared reader of each job, the cap and the
// drain.
package livelog

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The initial values of the stream (Spec 7.4, Spec 8.6, Spec 7.1).
const (
	DefaultPoll          = time.Second      // one chunk read each second for each job and replica
	DefaultKeepAlive     = 15 * time.Second // the comment ": keep-alive"
	DefaultMaxDuration   = 4 * time.Minute  // each stream closes 4 minutes after its start; the close sends no event (both endpoints, M4 Q-48)
	DefaultWriteDeadline = 30 * time.Second // moved at each write (Spec 7.1)
	DefaultMaxStreams    = 50               // per replica (Spec 7.1, M4 Q-51)
	// RetryAfterTooMany is the Retry-After of too-many-streams (Spec 7.4).
	RetryAfterTooMany = 10 * time.Second
)

// Position is one line of the stdout chunks of a job: the event id
// "<seq>:<line>" (Spec 7.4). Seq counts across the attempts of the job
// (M4 Q-43); Line starts at 0 and counts every line of the chunk, also a
// line that is not JSON (M4 Q-44, C-7).
type Position struct {
	Seq  int64
	Line int
}

// ID is the event id of p (Spec 7.4).
func (p Position) ID() string {
	return strconv.FormatInt(p.Seq, 10) + ":" + strconv.Itoa(p.Line)
}

// lastEventIDRe is the form <digits>:<digits> of Last-Event-ID (Spec 7.4).
var lastEventIDRe = regexp.MustCompile(`^[0-9]+:[0-9]+$`)

// ErrInvalidLastEventID is the error of a Last-Event-ID of another form:
// the endpoints answer 400 invalid-parameter before the stream starts
// (Spec 7.4).
var ErrInvalidLastEventID = errors.New("livelog: Last-Event-ID must have the form <digits>:<digits>")

// ParseLastEventID reads the header Last-Event-ID (Spec 7.4). present is
// false for an absent or empty header: the stream starts at the first
// line. A value of another form gives ErrInvalidLastEventID. A number too
// large for int64 (seq) or int (line) is clamped to the largest value:
// Spec 7.4 makes an id after the stored chunks valid, and the clamped
// position is after every chunk (seq) or after every line of the chunk
// (line), the same place as the exact value (see after).
func ParseLastEventID(v string) (p Position, present bool, err error) {
	if v == "" {
		return Position{}, false, nil
	}
	if !lastEventIDRe.MatchString(v) {
		return Position{}, true, ErrInvalidLastEventID
	}
	seqText, lineText, _ := strings.Cut(v, ":")
	return Position{Seq: clampDigits(seqText, math.MaxInt64), Line: int(clampDigits(lineText, math.MaxInt))}, true, nil
}

// clampDigits is the value of the decimal digits s, or limit when it is
// larger than limit.
func clampDigits(s string, limit int64) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n > limit {
		// Only strconv.ErrRange is possible: s matched [0-9]+.
		return limit
	}
	return n
}

// DB reads the chunks and the job state: a *pgxpool.Pool as plumbline_api.
type DB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Options are the parts of a Streamer. A zero duration or count takes the
// initial value of the constants above.
type Options struct {
	DB            DB
	Now           func() time.Time
	Poll          time.Duration
	KeepAlive     time.Duration
	MaxDuration   time.Duration
	WriteDeadline time.Duration
	MaxStreams    int
	Log           *slog.Logger
}

// Streamer serves the live log streams of one replica.
type Streamer struct {
	o   Options
	src source

	mu      sync.Mutex
	open    int                // streams that count against MaxStreams
	hubs    map[uuid.UUID]*hub // the shared reader of each job (Spec 7.4)
	stop    chan struct{}      // closed by Stop
	stopped bool
}

// New returns a Streamer with the defaults filled in.
func New(o Options) *Streamer {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Poll <= 0 {
		o.Poll = DefaultPoll
	}
	if o.KeepAlive <= 0 {
		o.KeepAlive = DefaultKeepAlive
	}
	if o.MaxDuration <= 0 {
		o.MaxDuration = DefaultMaxDuration
	}
	if o.WriteDeadline <= 0 {
		o.WriteDeadline = DefaultWriteDeadline
	}
	if o.MaxStreams <= 0 {
		o.MaxStreams = DefaultMaxStreams
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return newStreamer(o, pgSource{db: o.DB})
}

func newStreamer(o Options, src source) *Streamer {
	return &Streamer{o: o, src: src, hubs: map[uuid.UUID]*hub{}, stop: make(chan struct{})}
}

// ErrTooManyStreams is the error of a stream above the cap of the replica:
// Serve returns it before any header is written, and the caller answers
// 503 too-many-streams with Retry-After (Spec 7.4, M4 Q-51).
var ErrTooManyStreams = errors.New("livelog: the replica serves the maximum number of streams")

// Serve writes the stream of the job jobID (Spec 7.4): the headers, the
// log events, the keep-alive comments and end. The caller has checked the
// job, the authorization and the header Last-Event-ID; from is its parsed
// value. Without the header the stream starts at the first line of the
// job, else at the line after from.
//
// Serve returns ErrTooManyStreams before any header is written. After the
// headers it returns nil: a read fault ends the stream without end and goes
// to the log, so the client connects again.
func (s *Streamer) Serve(w http.ResponseWriter, r *http.Request, jobID uuid.UUID, from Position) error {
	if r.Method == http.MethodHead {
		// Spec 7.4: HEAD gets 200 with the headers of the stream and no
		// body; it reads no chunk.
		writeHeaders(w)
		return nil
	}
	stopped, ok := s.acquire()
	if !ok {
		return ErrTooManyStreams
	}
	if !stopped {
		defer s.release()
	}
	rc := http.NewResponseController(w)
	// Spec 7.1: no server write timeout on the api role and a deadline of
	// 30 s for each write. The read deadline of the request (60 s) would
	// end the request context of a long stream, so the stream clears it.
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(s.o.Now().Add(s.o.WriteDeadline))
	writeHeaders(w)
	if err := rc.Flush(); err != nil || stopped {
		// Design choice: in the drain (Stop) a new stream gets 200 and ends
		// at once without end, like an open stream (Spec 7.4, Spec 10.1):
		// an EventSource then connects again, to another replica.
		return nil
	}
	st := &stream{s: s, w: w, rc: rc, ctx: r.Context(), job: jobID, cur: cursor{}}
	if r.Header.Get(headerLastEventID) != "" {
		st.cur = after(from)
	}
	st.run()
	return nil
}

// Stop ends every open stream without end, at the start of the drain of
// the replica (Spec 7.4, Spec 10.1). Later streams end at once.
func (s *Streamer) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopped {
		s.stopped = true
		close(s.stop)
	}
}

// acquire counts a new stream. ok is false above the cap (Spec 7.1: at
// most MaxStreams streams of /plumbline/v1 and /ui together). stopped
// reports the drain: the stream does not count and ends at once.
func (s *Streamer) acquire() (stopped, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return true, true
	}
	if s.open >= s.o.MaxStreams {
		return false, false
	}
	s.open++
	return false, true
}

func (s *Streamer) release() {
	s.mu.Lock()
	s.open--
	s.mu.Unlock()
}

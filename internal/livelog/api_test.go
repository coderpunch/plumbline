package livelog

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Spec 7.4: the event id is <chunk seq>:<line number>; Last-Event-ID has
// the form <digits>:<digits>, another value is refused (400
// invalid-parameter); an absent header starts at the first line; an id
// after the stored chunks is valid, whatever the size of its numbers.
func TestLastEventID(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    Position
		present bool
		bad     bool
	}{
		{"", Position{}, false, false},
		{"17:4", Position{Seq: 17, Line: 4}, true, false},
		{"0:0", Position{}, true, false},
		{"17", Position{}, true, true},
		{"17:", Position{}, true, true},
		{":4", Position{}, true, true},
		{"-1:4", Position{}, true, true},
		{"1:2:3", Position{}, true, true},
		{" 1:2", Position{}, true, true},
		// Spec 7.4: an id after the stored chunks is valid, also one beyond
		// the integer range of job_log_chunk.seq (Spec 3.2.9) and one whose
		// numbers do not fit int64/int (the contract pattern
		// ^[0-9]+:[0-9]+$ has no bound): the number is clamped to the
		// largest value, which is after every chunk or after every line of
		// the chunk.
		{"3000000000:0", Position{Seq: 3000000000}, true, false},
		{"99999999999999999999:1", Position{Seq: math.MaxInt64, Line: 1}, true, false},
		{"0:99999999999999999999", Position{Seq: 0, Line: math.MaxInt}, true, false},
		{"99999999999999999999:99999999999999999999", Position{Seq: math.MaxInt64, Line: math.MaxInt}, true, false},
		{"9223372036854775807:0", Position{Seq: math.MaxInt64}, true, false},
		{"9223372036854775808:0", Position{Seq: math.MaxInt64}, true, false},
	} {
		p, present, err := ParseLastEventID(tc.in)
		if present != tc.present || errors.Is(err, ErrInvalidLastEventID) != tc.bad || (!tc.bad && p != tc.want) {
			t.Errorf("ParseLastEventID(%q) = %v, %v, %v", tc.in, p, present, err)
		}
	}
	if id := (Position{Seq: 17, Line: 4}).ID(); id != "17:4" {
		t.Fatalf("ID = %q", id)
	}
}

// Spec 7.4 and M4 Q-48, Q-51: the initial values of the stream.
func TestNewDefaults(t *testing.T) {
	s := New(Options{})
	if s.o.Poll != DefaultPoll || s.o.KeepAlive != DefaultKeepAlive || s.o.MaxDuration != DefaultMaxDuration ||
		s.o.WriteDeadline != DefaultWriteDeadline || s.o.MaxStreams != DefaultMaxStreams || s.o.Now == nil || s.o.Log == nil {
		t.Fatalf("defaults = %+v", s.o)
	}
}

// refuseDB is a DB that fails each query.
type refuseDB struct{ queries int }

func (d *refuseDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	d.queries++
	return nil, errors.New("query")
}

// TestCursorBeyondSeqRange checks Spec 7.4 ("An id after the stored chunks
// is valid: the stream waits for these lines") for a Last-Event-ID beyond
// the integer range of job_log_chunk.seq (Spec 3.2.9): the cursor is after
// every possible chunk, without an overflow, and the store reads no chunk
// after it without a query (PostgreSQL refuses such a parameter for an
// integer column).
func TestCursorBeyondSeqRange(t *testing.T) {
	beyond := cursor{seq: math.MaxInt32 + 1}
	for _, tc := range []struct {
		p    Position
		want cursor
	}{
		{Position{Seq: math.MaxInt32, Line: 3}, cursor{seq: math.MaxInt32, line: 4}},
		{Position{Seq: math.MaxInt32, Line: math.MaxInt}, beyond},
		{Position{Seq: 3000000000}, beyond},
		{Position{Seq: math.MaxInt64, Line: math.MaxInt}, beyond},
	} {
		if got := after(tc.p); got != tc.want {
			t.Errorf("after(%+v) = %+v, want %+v", tc.p, got, tc.want)
		}
	}
	db := &refuseDB{}
	cs, err := pgSource{db: db}.chunks(context.Background(), uuid.New(), math.MaxInt32, pageChunks)
	if err != nil || len(cs) != 0 || db.queries != 0 {
		t.Fatalf("chunks after the largest seq: %v, %v, %d queries", cs, err, db.queries)
	}
}

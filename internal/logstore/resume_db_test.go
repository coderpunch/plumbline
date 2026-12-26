package logstore

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
)

// TestResumeAcrossAttempts checks Spec 5.11.1 and Spec 3.2.9 (M4 Q-43,
// ADR-038; IT-04 retry case A regression): the chunk seq counts across the
// attempts of a job. The first chunk of a retry takes the next value after
// the largest stored seq of the job, while the time of the sinceTime drop
// is the last stored line of the attempt itself, and the stored bytes are
// those of the attempt. ChunksAfter reads the chunks of all attempts in seq
// order (Spec 7.4).
func TestResumeAcrossAttempts(t *testing.T) {
	env := logstoretest.New(t)
	ctx := context.Background()
	job := env.ActiveJob(t, "coderpunch/retry")
	t0 := time.Date(2026, 11, 28, 10, 30, 1, 0, time.UTC)

	write := func(attempt, next, n int, at time.Time) {
		t.Helper()
		w, err := NewChunkWriter(ChunkWriterConfig{JobID: job.ID, Attempt: attempt, NextSeq: next, MaxChunkBytes: 40})
		if err != nil {
			t.Fatal(err)
		}
		for i := range n {
			w.WriteLine(at.Add(time.Duration(i)*time.Millisecond), fmt.Appendf(nil, `{"a":%d,"i":%d}`, attempt, i))
		}
		c, _ := w.Flush()
		storeChunk(t, env, c)
	}

	// Attempt 1 before any chunk: 0 and the zero time.
	if next, last, stored, err := Resume(ctx, env.Controller, job.ID, 1); err != nil || next != 0 || !last.IsZero() || stored != 0 {
		t.Fatalf("empty: %d %v %d %v", next, last, stored, err)
	}
	write(1, 0, 6, t0) // three chunks of two lines: seq 0..2
	next, last, stored, err := Resume(ctx, env.Controller, job.ID, 1)
	if err != nil || next != 3 || !last.Equal(t0.Add(5*time.Millisecond)) || stored != 6*14 {
		t.Fatalf("attempt 1: %d %v %d %v", next, last, stored, err)
	}
	// The retry (case A of Spec 3.3.8 keeps the job ID): the seq goes on,
	// the attempt has no stored line yet.
	next, last, stored, err = Resume(ctx, env.Controller, job.ID, 2)
	if err != nil || next != 3 || !last.IsZero() || stored != 0 {
		t.Fatalf("attempt 2 before its first chunk: %d %v %d %v", next, last, stored, err)
	}
	t1 := t0.Add(time.Minute)
	write(2, next, 4, t1) // seq 3..4
	next, last, stored, err = Resume(ctx, env.Controller, job.ID, 2)
	if err != nil || next != 5 || !last.Equal(t1.Add(3*time.Millisecond)) || stored != 4*14 {
		t.Fatalf("attempt 2: %d %v %d %v", next, last, stored, err)
	}

	// ChunksAfter as plumbline_api: all attempts, seq order, paged.
	all, err := ChunksAfter(ctx, env.API, job.ID, -1, 100)
	if err != nil {
		t.Fatal(err)
	}
	var seqs []string
	var text strings.Builder
	for _, c := range all {
		seqs = append(seqs, fmt.Sprintf("%d/%d", c.Seq, c.Attempt))
		text.Write(c.Lines)
	}
	if got := strings.Join(seqs, " "); got != "0/1 1/1 2/1 3/2 4/2" {
		t.Errorf("seqs %s", got)
	}
	if !strings.HasPrefix(text.String(), `{"a":1,"i":0}`+"\n") || !strings.HasSuffix(text.String(), `{"a":2,"i":3}`+"\n") ||
		strings.Count(text.String(), "\n") != 10 {
		t.Errorf("lines %q", text.String())
	}
	page, err := ChunksAfter(ctx, env.API, job.ID, 1, 2)
	if err != nil || len(page) != 2 || page[0].Seq != 2 || page[1].Seq != 3 {
		t.Fatalf("page after 1: %+v %v", page, err)
	}
	if none, err := ChunksAfter(ctx, env.API, job.ID, 4, 2); err != nil || len(none) != 0 {
		t.Fatalf("after the last: %+v %v", none, err)
	}
}

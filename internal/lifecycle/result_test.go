package lifecycle

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

func i64(v int64) *int64 { return &v }

// TestResultRangesTM22 (Spec 11.5.5 TM-22, Spec 7.6): the controller checks
// each range of the job_result scalars that it reads, because the api role
// writes the row. A value outside its range of Spec 7.6 is NULL in the
// history row (duration_ms 0..86400000, disk_used_bytes >= 0); a value in
// the range goes into the history row unchanged.
func TestResultRangesTM22(t *testing.T) {
	cases := []struct {
		name           string
		duration, disk *int64
		wantDur        *int64
		wantDisk       *int64
	}{
		{"in range", i64(1234), i64(5 << 30), i64(1234), i64(5 << 30)},
		{"upper bound", i64(model.MaxDurationMS), i64(0), i64(model.MaxDurationMS), i64(0)},
		{"zero", i64(0), nil, i64(0), nil},
		{"duration one over the bound", i64(model.MaxDurationMS + 1), nil, nil, nil},
		{"duration of a compromised api", i64(9_000_000_000_000_000_000), nil, nil, nil},
		{"negative duration", i64(-1), nil, nil, nil},
		{"negative disk", i64(10), i64(-5), i64(10), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.run()
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			h.q.setResult(cl.JobID, &queue.JobResultRow{
				JobID: cl.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true,
				DurationMS: tc.duration, DiskUsedBytes: tc.disk,
			})
			h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
			fin, retry := h.waitEnd(cl.JobID)
			if retry != nil || fin == nil {
				t.Fatalf("final %+v, retry %+v", fin, retry)
			}
			if !eqPtr(fin.DurationMS, tc.wantDur) {
				t.Errorf("history duration_ms %v, want %v", deref(fin.DurationMS), deref(tc.wantDur))
			}
			if !eqPtr(fin.PeakDisk, tc.wantDisk) {
				t.Errorf("history peak disk %v, want %v", deref(fin.PeakDisk), deref(tc.wantDisk))
			}
		})
	}
}

// TestCheckResultTM22 (Spec 11.5.5 TM-22, Spec 7.6): checkResult sets each
// scalar outside its range to NULL and keeps the others.
func TestCheckResultTM22(t *testing.T) {
	ip := func(v int) *int { return &v }
	r := &queue.JobResultRow{
		ExitCodeReported: ip(256), DurationMS: i64(-3), DiskUsedBytes: i64(7), ContentCreated: ip(model.MaxContentCreated + 1),
	}
	bad := checkResult(r)
	if r.ExitCodeReported != nil || r.DurationMS != nil || r.ContentCreated != nil || r.DiskUsedBytes == nil {
		t.Fatalf("checked row %+v", r)
	}
	if len(bad) != 3 {
		t.Fatalf("refused columns %v, want 3", bad)
	}
	r = &queue.JobResultRow{ExitCodeReported: ip(255), ContentCreated: ip(model.MaxContentCreated)}
	if bad := checkResult(r); len(bad) != 0 || r.ExitCodeReported == nil || r.ContentCreated == nil {
		t.Fatalf("a row in range was changed: %v %+v", bad, r)
	}
	if bad := checkResult(nil); len(bad) != 0 {
		t.Fatalf("nil row: %v", bad)
	}
}

func eqPtr[T comparable](a, b *T) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

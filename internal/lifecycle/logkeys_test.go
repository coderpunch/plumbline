package lifecycle

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"

	"github.com/coderpunch/plumbline/internal/model"
)

// syncBuffer is a bytes.Buffer for a logger that several goroutines use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) lines() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Split(bytes.TrimSpace(s.b.Bytes()), []byte("\n"))
}

// TestLogFieldNames (Spec 10.6 rule 2: "A line for one object adds the
// applicable fields: job_id, repo, org, tenant, pool, delivery_id, task_id,
// lease_epoch, error."; Spec 10.10.14): the lines of a job carry job_id and
// repo, never the names job, repository or err.
func TestLogFieldNames(t *testing.T) {
	var buf syncBuffer
	h := newHarness(t, func(o *Options) { o.Log = slog.New(slog.NewJSONHandler(&buf, nil)) })
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, running)
	h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
	h.q.setCancel(cl.JobID, model.CancelRequestUser)
	h.waitEnd(cl.JobID)
	h.stop()
	withJob := 0
	for _, l := range buf.lines() {
		var m map[string]any
		if err := json.Unmarshal(l, &m); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		for _, bad := range []string{"job", "repository", "err", "epoch", "delivery", "task"} {
			if _, ok := m[bad]; ok {
				t.Errorf("line %q has the field %q; Spec 10.6 rule 2 names another", l, bad)
			}
		}
		if m["job_id"] == cl.JobID.String() {
			withJob++
		}
	}
	if withJob == 0 {
		t.Fatal("no line carries the field job_id of the job")
	}
}

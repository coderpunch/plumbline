package dispatch

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
)

// TestLogFieldNames (Spec 10.6 rule 2: "A line for one object adds the
// applicable fields: job_id, repo, org, tenant, pool, ..."): the line of a
// failed start names the job with job_id.
func TestLogFieldNames(t *testing.T) {
	h := newHarness(t, nil)
	var buf bytes.Buffer
	h.d.log = slog.New(slog.NewJSONHandler(&buf, nil))
	id := h.q.add("t1", 1, "main")
	h.starter.err = errors.New("boom")
	h.pass()
	var m map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &m); err != nil {
		t.Fatalf("log %q: %v", buf.String(), err)
	}
	if m["job_id"] != id.String() || m["pool"] != "default" {
		t.Fatalf("line %q: want job_id %s and pool", buf.String(), id)
	}
	if _, ok := m["job"]; ok {
		t.Fatalf("line %q has the field job", buf.String())
	}
}

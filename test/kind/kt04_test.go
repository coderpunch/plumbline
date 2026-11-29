//go:build kind

package kind

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestKT04LiveStdout prints lines from the stub job and checks the live
// capture of Spec 5.11.1 (KT-04): each line is in a stored chunk within 1 s
// (target), and the controller replaces the bytes of the secrets that it
// knows (here the tenant secret) with **redacted**.
//
// The latency is measured on the line "Repository finished", which the stub
// prints 8 s after its start, while the controller already follows the log.
// The test polls the chunk table every 200 ms; it fails above 3 s (the 1 s
// target plus the poll interval and the flush period) and logs the value.
func TestKT04LiveStdout(t *testing.T) {
	id := enqueue(t, "kt/live")
	waitRunning(t, id, 3*time.Minute)

	var seenAt time.Time
	var printed time.Time
	err := waitFor(2*time.Minute, func() (bool, error) {
		for _, l := range stdoutLines(t, id) {
			if !strings.Contains(l, `"msg":"Repository finished"`) {
				continue
			}
			seenAt = time.Now()
			var v struct {
				Time time.Time `json:"time"`
			}
			if err := json.Unmarshal([]byte(l), &v); err != nil {
				return false, err
			}
			printed = v.Time
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("the line Repository finished is not in a stored chunk: %v", err)
	}
	latency := seenAt.Sub(printed)
	t.Logf("KT-04: line printed %s, seen in a stored chunk %s: latency %s (target 1 s)",
		printed.Format(time.RFC3339Nano), seenAt.Format(time.RFC3339Nano), latency)
	if latency > 3*time.Second {
		t.Errorf("stdout capture latency %s, target 1 s", latency)
	}

	h := waitHistory(t, id, 2*time.Minute)
	if h.Outcome != "success" {
		t.Errorf("outcome %s", h.Outcome)
	}
	lines := stdoutLines(t, id)
	if contains(lines, tenantSecret) {
		t.Errorf("a stored chunk holds the tenant secret")
	}
	if !contains(lines, "kt-live secret **redacted** in stdout") {
		t.Errorf("the line with the tenant secret is not redacted in the chunks: %q", lines)
	}
	// The stdout lines of the CLI and of the wrapper are all stored.
	for _, want := range []string{"plumbline-stub input names", `"name":"plumbline-job"`} {
		if !contains(lines, want) {
			t.Errorf("no stored line with %s", want)
		}
	}
}

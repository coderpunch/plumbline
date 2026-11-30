//go:build kind

package kind

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestST16LogRedaction is ST-16 on kind (Spec 13.2.12, Spec 5.11.1,
// Spec 5.3.3, NFR-SEC-007, FR-EXEC-025): the stub job prints its token and
// its job API token to stdout and to the debug log (printSecrets,
// deploy/config.yaml.tmpl). The chunks that the controller stores from the
// kubelet log stream show **redacted** in place of each value, and so does
// the debug log that the wrapper uploads. The report half of ST-16 is in
// TestKT03Wrapper (reportSecrets).
//
// M1 has no Valkey user of a job (Spec 6.3 is M2): the job has no Valkey
// password to print.
func TestST16LogRedaction(t *testing.T) {
	const repo = "kt/st16"
	id := enqueue(t, repo)
	waitRunning(t, id, 3*time.Minute)

	// The values as the job Secret holds them (the stub runs 20 s).
	sec := getSecret(t, "plumbline-job-"+id)
	if sec == nil {
		t.Fatalf("no job Secret while the Pod of job %s runs", id)
	}
	var cfg struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(sec.Data["config.json"], &cfg); err != nil {
		t.Fatalf("config.json of the job Secret: %v", err)
	}
	values := map[string]string{
		"job token":     cfg.Token,
		"job API token": strings.TrimSpace(string(sec.Data["job-token"])),
	}
	redact := strings.Split(string(sec.Data["redact"]), "\n")
	for name, v := range values {
		if len(v) < 8 {
			t.Fatalf("the job Secret has no %s", name)
		}
		if !contains(redact, v) {
			t.Errorf("the key redact has no line for the %s", name)
		}
	}

	if h := waitHistory(t, id, 3*time.Minute); h.Outcome != "success" {
		t.Errorf("outcome %s, want success", h.Outcome)
	}
	lines := stdoutLines(t, id)
	log := artifact(t, id, "debug-log")
	for name, v := range values {
		if contains(lines, v) {
			t.Errorf("a stored chunk holds the %s", name)
		}
		if bytes.Contains(log, []byte(v)) {
			t.Errorf("the uploaded debug log holds the %s", name)
		}
	}
	for _, want := range []string{"plumbline-stub token **redacted**", "plumbline-stub job api **redacted**"} {
		if !contains(lines, want) {
			t.Errorf("no stored chunk has the line %q", want)
		}
		if !bytes.Contains(log, []byte(want)) {
			t.Errorf("the uploaded debug log has no line %q", want)
		}
	}
}

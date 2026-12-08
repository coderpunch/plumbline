//go:build kind

package kind

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestST16LogRedaction is ST-16 on kind (Spec 13.2.12, Spec 5.11.1,
// Spec 5.3.3, NFR-SEC-007, FR-EXEC-025): the stub job prints its token and
// its job API token to stdout and to the debug log (printSecrets,
// deploy/config.yaml.tmpl). The chunks that the controller stores from the
// kubelet log stream show **redacted** in place of each value, and so does
// the debug log that the wrapper uploads. The stub report holds both values
// (reportSecrets), and the uploaded report shows **redacted** in place of
// each. The tenant secret in the report is in TestKT03Wrapper.
//
// M2 part (Spec 6.3): the job of the pool depot (kt-depot/st16) has a
// Valkey user; it also prints the password of RENOVATE_REDIS_URL and writes
// it into the report. The key redact holds it, and the chunks, the debug log
// and the report show **redacted** in its place.
func TestST16LogRedaction(t *testing.T) {
	t.Run("M1 job", func(t *testing.T) { st16(t, "kt/st16", false) })
	t.Run("M2 job with a Valkey user", func(t *testing.T) { st16(t, "kt-depot/st16", true) })
}

func st16(t *testing.T, repo string, valkey bool) {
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
	want := []string{"plumbline-stub token **redacted**", "plumbline-stub job api **redacted**"}
	if valkey {
		values["Valkey password"] = valkeyPassword(t, sec.Data["env"])
		want = append(want, "plumbline-stub valkey **redacted**")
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
	for _, w := range want {
		if !contains(lines, w) {
			t.Errorf("no stored chunk has the line %q", w)
		}
		if !bytes.Contains(log, []byte(w)) {
			t.Errorf("the uploaded debug log has no line %q", w)
		}
	}

	// The report: the stub wrote each value into the member plumblineStub
	// (reportSecrets, deploy/config.yaml.tmpl); the wrapper redacts it with
	// the key redact before the upload.
	report := artifact(t, id, "report")
	for name, v := range values {
		if bytes.Contains(report, []byte(v)) {
			t.Errorf("the uploaded report holds the %s", name)
		}
	}
	var rep struct {
		PlumblineStub *struct {
			Token  string  `json:"token"`
			JobAPI string  `json:"jobApi"`
			Valkey *string `json:"valkey"`
		} `json:"plumblineStub"`
	}
	if err := json.Unmarshal(report, &rep); err != nil || rep.PlumblineStub == nil {
		t.Fatalf("the uploaded report has no member plumblineStub: %v", err)
	}
	got := map[string]string{"job token": rep.PlumblineStub.Token, "job API token": rep.PlumblineStub.JobAPI}
	switch {
	case valkey && rep.PlumblineStub.Valkey == nil:
		t.Error("the uploaded report has no Valkey password member")
	case valkey:
		got["Valkey password"] = *rep.PlumblineStub.Valkey
	case rep.PlumblineStub.Valkey != nil:
		t.Error("the report of a job without a Valkey user has a Valkey password member")
	}
	for name, v := range got {
		if v != "**redacted**" {
			t.Errorf("the %s in the uploaded report is not **redacted**", name)
		}
	}
}

// valkeyPassword returns the password of the line RENOVATE_REDIS_URL of the
// key env of a job Secret (rediss://plb-job-<jobId>:<password>@<address>,
// Spec 6.3).
func valkeyPassword(t *testing.T, env []byte) string {
	t.Helper()
	for _, l := range strings.Split(string(env), "\n") {
		v, ok := strings.CutPrefix(l, "RENOVATE_REDIS_URL=")
		if !ok {
			continue
		}
		u, err := url.Parse(strings.Trim(v, `"'`))
		if err != nil || u.User == nil {
			t.Fatalf("RENOVATE_REDIS_URL of the job Secret is not a URL with a user")
		}
		pw, _ := u.User.Password()
		return pw
	}
	t.Fatal("the job Secret of the pool depot has no RENOVATE_REDIS_URL (Spec 6.3)")
	return ""
}

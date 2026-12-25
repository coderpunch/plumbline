package kind

import (
	"strings"
	"testing"
)

// TestCIUILogsOnFailure: M4 plan G7 item 5 ("UI logs on failure" for KT-05
// and ST-06). KT-05 and ST-06 test the mode gateway through the release
// plumbline-gw that setup.sh installs in its own namespace (Spec 13.2,
// M4 Q-93), so the failure step of the job kind collects the logs of that
// plumbline-api too, also of the previous container, and the logs of the
// fakes (fake OIDC provider, fake GitHub OAuth, fake gateway).
func TestCIUILogsOnFailure(t *testing.T) {
	job := ciJob(readRoot(t, ".github/workflows/ci.yml"), "kind")
	start := strings.Index(job, "- name: Web UI logs on failure (KT-05, ST-06)")
	if start < 0 {
		t.Fatal("the job kind of ci.yml has no step \"Web UI logs on failure (KT-05, ST-06)\"")
	}
	step := job[start:]
	if end := strings.Index(step[1:], "\n      - "); end >= 0 {
		step = step[:end+1]
	}
	for _, want := range []string{
		`if: failure()`,
		`-n plumbline logs -l app.kubernetes.io/name=plumbline-api --tail=2000 --prefix || true`,
		`-n plumbline logs -l app.kubernetes.io/name=plumbline-api --previous --tail=400 --prefix || true`,
		`-n plumbline-gw logs -l app.kubernetes.io/name=plumbline-api --tail=2000 --prefix || true`,
		`-n plumbline-gw logs -l app.kubernetes.io/name=plumbline-api --previous --tail=400 --prefix || true`,
		`-n kt-infra logs deployment/fakes --tail=2000 --prefix || true`,
	} {
		if !strings.Contains(step, want) {
			t.Errorf("the step \"Web UI logs on failure\" has no %q:\n%s", want, step)
		}
	}
}

package lifecycle

import (
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/model"
)

// TestWrapperInputRefusedCounter: Spec 5.9.3 rule 10 (exit code 80, D-3)
// counts plumbline_job_wrapper_input_refused_total{pool}; the series exists
// with 0 from the lease take, so the alert PlumblineWrapperInputRefused
// sees the first event (Spec 10.4.1, UT-21 style).
func TestWrapperInputRefusedCounter(t *testing.T) {
	h := newHarness(t, nil)
	const name = "plumbline_job_wrapper_input_refused_total"
	pool := map[string]string{"pool": "default"}
	if n := len(h.series(name, pool)); n != 1 {
		t.Fatalf("%d series of %s before the event, want 1 with 0", n, name)
	}
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, running)
	h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
	h.setStatus(cl.JobID, ended(corev1.PodFailed, 80, "Error"))
	fin, retry := h.waitEnd(cl.JobID)
	if retry != nil {
		fin = &retry.Final // infra-failure retries (Spec 5.10.2)
	}
	if fin == nil || fin.Outcome != model.OutcomeInfraFailure {
		t.Fatalf("final %+v; want infra-failure", fin)
	}
	if v := h.counter(name, pool); v != 1 {
		t.Fatalf("%s{pool=default} = %v, want 1", name, v)
	}
}

// series returns the series of a family that match labels.
func (h *harness) series(name string, labels map[string]string) []string {
	h.t.Helper()
	mfs, err := h.reg.Gather()
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.Metric {
			if matchLabels(m, labels) {
				out = append(out, m.String())
			}
		}
	}
	return out
}

type redactRecorder struct {
	mu  sync.Mutex
	got []string
}

func (r *redactRecorder) add(b []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, string(b))
}

func (r *redactRecorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

// TestRedactHook (D-8, Spec 10.6 rule 5): Options.Redact gets the job token,
// the preset token and the job API token of a start, and the tokens of an
// adopted job.
func TestRedactHook(t *testing.T) {
	rec := &redactRecorder{}
	h := newHarness(t, func(o *Options) { o.Redact = rec.add })
	adopted := h.addRow("adopted", model.JobClaimed, 1)
	sec := oldSecret(adopted.JobID.String(), nil)
	sec.Data[jobconfig.KeyJobToken] = []byte("plj_adopted-job-api-token-0123456789")
	h.create(adoptablePod(t, h, adopted), sec)
	h.run()
	h.eventually("the adopted row is starting", func() bool { return len(h.q.snapshot().starting) == 1 })
	id := adopted.JobID.String()[:4]
	for _, want := range []string{"ghs_old_" + id, "ghs_oldpreset_" + id, "plj_adopted-job-api-token-0123456789"} {
		if !slices.Contains(rec.all(), want) {
			t.Errorf("adoption: Redact did not get %q; got %q", want, rec.all())
		}
	}

	cl := h.claim("app", 1)
	h.start(cl)
	apiToken := string(h.secret(cl.JobID).Data[jobconfig.KeyJobToken])
	if apiToken == "" {
		t.Fatal("the Secret has no job API token")
	}
	for _, want := range []string{"ghs_jobtoken0001", "ghs_preset0002", apiToken} {
		if !slices.Contains(rec.all(), want) {
			t.Errorf("start: Redact did not get %q", want)
		}
	}
}

// TestRedactHookRotatedTenantSecret (Spec 10.6 rule 5: "Known secrets are
// the secret files of the role and the job secrets that the controller
// made"; Spec 9.3: the controller reads the tenant files again at each
// dispatch). Options.Redact gets each value of the job's redact key at each
// start, so a host-rule token that the operator rotated after the process
// start reaches the component-log redaction with the next job.
func TestRedactHookRotatedTenantSecret(t *testing.T) {
	const rulesFile = "/etc/plumbline/secrets/tenants/coderpunch/host-rules.json"
	rule := func(token string) string {
		return `[{"matchHost": "ghcr.io", "username": "owner", "password": "` + token + `"}]`
	}
	var mu sync.Mutex
	files := map[string]string{rulesFile: rule("ghp_rotated_token_old_0001")}
	rec := &redactRecorder{}
	h := newHarness(t, func(o *Options) {
		o.Redact = rec.add
		o.Config.Tenants[0].HostRulesFile = rulesFile
		next := o.ReadFile
		o.ReadFile = func(p string) ([]byte, error) {
			mu.Lock()
			s, ok := files[p]
			mu.Unlock()
			if ok {
				return []byte(s), nil
			}
			return next(p)
		}
	})
	h.run()
	h.start(h.claim("first", 1))
	if !slices.Contains(rec.all(), "ghp_rotated_token_old_0001") {
		t.Errorf("first start: Redact did not get the tenant host-rule password; got %q", rec.all())
	}
	mu.Lock()
	files[rulesFile] = rule("ghp_rotated_token_new_0002")
	mu.Unlock()
	cl := h.claim("second", 1)
	h.start(cl)
	if !strings.Contains(string(h.secret(cl.JobID).Data[jobconfig.KeyRedact]), "ghp_rotated_token_new_0002") {
		t.Fatal("the second job does not carry the rotated token")
	}
	if !slices.Contains(rec.all(), "ghp_rotated_token_new_0002") {
		t.Errorf("second start: Redact did not get the rotated host-rule password; got %q", rec.all())
	}
}

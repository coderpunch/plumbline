//go:build cluster

package cluster

import (
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/jobpod"
)

// dryRun sends a server-side dry-run create of the Pod to plumbline-jobs.
// The full admission chain of h3xinfra runs (the RuntimeClass plugin, the
// toleration plugins, Pod Security and the ValidatingAdmissionPolicy
// plumbline-job-pods), and nothing is stored. It returns the admitted Pod.
func dryRun(t *testing.T, k kube, p *corev1.Pod) (*corev1.Pod, error) {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	out, err := k.run(b, "-n", jobNS, "create", "--dry-run=server", "-o", "json", "-f", "-")
	if err != nil {
		return nil, err
	}
	var got corev1.Pod
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("dry-run answer: %v", err)
	}
	return &got, nil
}

// checkAdmitted checks the effects of the RuntimeClass admission plugin on
// the admitted Pod: the Pod overhead and the node selector of the
// RuntimeClass kata-ci (Spec 12.6.1).
func checkAdmitted(t *testing.T, name string, got *corev1.Pod) {
	t.Helper()
	if got.Spec.Overhead.Cpu().IsZero() || got.Spec.Overhead.Memory().IsZero() {
		t.Errorf("%s: the admitted Pod has no overhead %v; the RuntimeClass plugin did not run", name, got.Spec.Overhead)
	}
	if got.Spec.NodeSelector[kataLabel] != "true" {
		t.Errorf("%s: the admitted Pod has the node selector %v, want %s=true of the RuntimeClass", name, got.Spec.NodeSelector, kataLabel)
	}
}

// TestDT03ServerSideDryRun sends the exact job Pod of Spec 5.2.2 and the
// exact configuration check Pod of Spec 5.16.4, built by the code of the
// controller from the deployed configuration, with --dry-run=server to
// plumbline-jobs on h3xinfra (DT-03). Both must pass after the RuntimeClass
// and the toleration plugins.
func TestDT03ServerSideDryRun(t *testing.T) {
	k := newKube(t)
	_, cfg := k.deployedConfig(t, systemNS)
	if len(cfg.Pools) == 0 || len(cfg.Tenants) == 0 {
		t.Fatal("the deployed configuration has no pool or no tenant")
	}
	for _, p := range cfg.Pools {
		t.Run(p.Name, func(t *testing.T) {
			job, err := jobpod.BuildJobPod(jobpod.JobPod{
				JobID: "00000000-0000-4000-8000-0000000000d3", Tenant: cfg.Tenants[0].ID, Pool: p.Name,
				Repository: cfg.Tenants[0].Orgs[0] + "/dt03", Attempt: 1, Epoch: 1, Egress: p.Egress,
				// After the load, the pool holds the limits.* values that it does not set.
				Class: p.Class, Size: cfg.Limits.Classes[p.Class], Image: p.Image,
				TimeoutMinutes: p.JobTimeoutMinutes, TerminationGrace: cfg.Limits.JobTerminationGrace,
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := dryRun(t, k, job)
			if err != nil {
				t.Fatalf("the exact job Pod is refused: %v", err)
			}
			checkAdmitted(t, "job Pod", got)

			check, err := jobpod.BuildCheckPod(jobpod.CheckPod{Pool: p.Name, Checksum: strings.Repeat("d3", 32), Epoch: 1,
				Image: p.Image, SizeS: cfg.Limits.Classes["s"], TerminationGrace: cfg.Limits.JobTerminationGrace})
			if err != nil {
				t.Fatal(err)
			}
			got, err = dryRun(t, k, check)
			if err != nil {
				t.Fatalf("the exact configuration check Pod is refused: %v", err)
			}
			checkAdmitted(t, "check Pod", got)
		})
	}
}

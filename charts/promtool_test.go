package charts

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"
)

// TestPromtoolRules runs `promtool test rules` against the rule files of the
// chart plumbline (Spec 13.1: "The CI of coderpunch/plumbline also runs
// promtool test rules against the rule files of the product chart, with a
// pinned promtool. The Go test skips when promtool is absent."; ADR-036).
// The rule files are the rendered PrometheusRules, so the test also covers
// the templated namespace of PlumblineDepotHttpDown (Spec 10.5.2). The unit
// tests are in testdata/promtool: the group plumbline-depot and the alerts
// PlumblineDepot* (Spec 6.10, Spec 10.5) and the group
// plumbline-job-resources (Spec 10.4.9, FR-OPS-012; DT-08 applies from M2).
// Design choice: the test files live in charts/testdata, not in the chart
// directory, so helm package does not ship them.
func TestPromtoolRules(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("promtool not on PATH; skipping the promtool rule tests (Spec 13.1)")
	}
	dir := t.TempDir()
	docs := mustRender(t, mainChart, promRuleArgs()...)
	for _, name := range []string{"plumbline", "plumbline-ee-metric-names"} {
		groups := get(find(t, docs, "PrometheusRule", name), "spec", "groups")
		raw, err := yaml.Marshal(map[string]any{"groups": groups})
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, name+".rules.yml")
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(promtool, "check", "rules", file).CombinedOutput(); err != nil {
			t.Errorf("promtool check rules %s: %v\n%s", name, err, out)
		}
	}
	tests, err := filepath.Glob("testdata/promtool/*.test.yaml")
	if err != nil || len(tests) == 0 {
		t.Fatalf("no promtool tests in testdata/promtool: %v", err)
	}
	for _, src := range tests {
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(dir, filepath.Base(src))
		if err := os.WriteFile(dst, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Run(filepath.Base(src), func(t *testing.T) {
			cmd := exec.Command(promtool, "test", "rules", filepath.Base(dst))
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("promtool test rules %s: %v\n%s", src, err, out)
			}
		})
	}
}

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// workflow is the part of a GitHub Actions workflow that the tests read.
type workflow struct {
	On          map[string]any `json:"on"`
	Permissions any            `json:"permissions"`
	Jobs        map[string]struct {
		If          string `json:"if"`
		RunsOn      any    `json:"runs-on"`
		Needs       any    `json:"needs"`
		Permissions any    `json:"permissions"`
		Steps       []struct {
			Name string            `json:"name"`
			ID   string            `json:"id"`
			Uses string            `json:"uses"`
			Run  string            `json:"run"`
			Env  map[string]string `json:"env"`
			With map[string]any    `json:"with"`
		} `json:"steps"`
	} `json:"jobs"`
}

var workflowDir = filepath.Join("..", "..", ".github", "workflows")

func readWorkflow(t *testing.T, name string) workflow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(workflowDir, name))
	if err != nil {
		t.Fatal(err)
	}
	// sigs.k8s.io/yaml reads the key on as the boolean true (YAML 1.1); give
	// it the string key first.
	raw = regexp.MustCompile(`(?m)^on:`).ReplaceAll(raw, []byte(`"on":`))
	var w workflow
	if err := yaml.Unmarshal(raw, &w); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return w
}

// pushRE matches each command that can write an image to a registry.
var pushRE = regexp.MustCompile(`docker\s+(image\s+)?push|docker\s+buildx\s+imagetools\s+create|--push\b|push=true|type=registry|crane\s+(push|copy|cp|append|mutate|tag|index)|skopeo\s+copy|oras\s+push|podman\s+push|helm\s+push|publish-image\.sh|publish-chart\.sh`)

// imagePushRE gives the target reference of a push through publish-image.sh.
var imagePushRE = regexp.MustCompile(`publish-image\.sh\s+"[^"]+"\s+"([^"]+)"`)

// chartPushRE matches a chart push through publish-chart.sh (not --check).
var chartPushRE = regexp.MustCompile(`publish-chart\.sh\s+(charts/\S+)\s+"\$VERSION"\s+oci://ghcr\.io/coderpunch/charts\b`)

var pinnedRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+@[0-9a-f]{40}$`)

// TestReleaseWorkflow: Spec 5.3.6 and Spec 13.1.2 (DT-01, ADR-035): the release
// workflow pushes only through publish-image.sh, which runs the stub guard
// first, and it never runs for a pull request. Spec 5.3.1 (EE-071): it pushes
// three images, the server image, the job image and the full job image
// (tag <version>-full).
func TestReleaseWorkflow(t *testing.T) {
	w := readWorkflow(t, "release.yaml")
	for trigger := range w.On {
		if trigger != "push" {
			t.Errorf("release.yaml has the trigger %q; only a tag push may start it", trigger)
		}
	}
	push, _ := w.On["push"].(map[string]any)
	if push == nil || push["tags"] == nil || push["branches"] != nil {
		t.Errorf("release.yaml must start only on tags, got %v", w.On["push"])
	}
	published := 0
	targets := map[string]bool{}
	for name, job := range w.Jobs {
		if !strings.Contains(job.If, "github.event_name == 'push'") {
			t.Errorf("job %s: if %q does not limit it to a push", name, job.If)
		}
		guarded := false
		for _, s := range job.Steps {
			if strings.Contains(s.Run, "imagecheck -layout") {
				guarded = true
			}
			if !pushRE.MatchString(s.Run) {
				continue
			}
			chart := false
			for _, line := range strings.Split(s.Run, "\n") {
				m := pushRE.FindString(line)
				if m == "publish-chart.sh" {
					chart = true
					continue
				}
				if m != "" && m != "publish-image.sh" {
					t.Errorf("job %s step %q pushes with %q, not through publish-image.sh or publish-chart.sh", name, s.Name, m)
				}
			}
			if chart {
				continue // TestReleaseCharts
			}
			if m := imagePushRE.FindStringSubmatch(s.Run); m != nil {
				targets[m[1]] = true
			}
			if !guarded {
				t.Errorf("job %s step %q pushes before the step that checks both layouts", name, s.Name)
			}
			published++
		}
	}
	if published != 3 {
		t.Errorf("release.yaml has %d image push steps, want 3 (server image, job image and full job image)", published)
	}
	for _, want := range []string{`$SERVER_IMAGE:$VERSION`, `$JOB_IMAGE:$RENOVATE`, `$JOB_IMAGE:$RENOVATE-full`} {
		if !targets[want] {
			t.Errorf("release.yaml does not push %s through publish-image.sh (pushed: %v)", want, targets)
		}
	}
}

// TestReleaseCharts: Spec 10.9.2 row EE-245 ("oci://ghcr.io/coderpunch/
// charts/plumbline. The chart version equals the Plumbline version."),
// Spec 10.9.6 (oci://ghcr.io/coderpunch/charts/plumbline-job-namespace) and
// Spec 12.2/12.4 (h3xinfra vendors both charts from that address): the
// release workflow checks the Chart.yaml version and appVersion of both
// charts against the tag before the first push, pushes both charts through
// publish-chart.sh after the images, and attests each chart digest.
func TestReleaseCharts(t *testing.T) {
	w := readWorkflow(t, "release.yaml")
	job := w.Jobs["release"]
	charts := []string{"charts/plumbline", "charts/plumbline-job-namespace"}
	checked := map[string]int{}
	pushed := map[string]int{}
	firstImagePush, lastImagePush := -1, -1
	for i, s := range job.Steps {
		if strings.Contains(s.Run, "publish-image.sh") {
			if firstImagePush < 0 {
				firstImagePush = i
			}
			lastImagePush = i
		}
		for _, c := range charts {
			if strings.Contains(s.Run, "publish-chart.sh --check "+c+" ") {
				checked[c] = i
			}
		}
		if m := chartPushRE.FindStringSubmatch(s.Run); m != nil {
			pushed[m[1]] = i
			if s.ID == "" {
				t.Errorf("step %q pushes %s but has no id for the digest output", s.Name, m[1])
			}
			attested := false
			for _, a := range job.Steps[i+1:] {
				if strings.HasPrefix(a.Uses, "actions/attest-build-provenance@") &&
					a.With["subject-name"] == "ghcr.io/coderpunch/charts/"+strings.TrimPrefix(m[1], "charts/") &&
					a.With["subject-digest"] == "${{ steps."+s.ID+".outputs.digest }}" && a.With["push-to-registry"] == true {
					attested = true
				}
			}
			if !attested {
				t.Errorf("the chart %s is not attested after its push (Spec 11.10.1)", m[1])
			}
		}
	}
	for _, c := range charts {
		i, ok := checked[c]
		if !ok || (firstImagePush >= 0 && i > firstImagePush) {
			t.Errorf("%s: no version check before the first image push (step %d, first push %d)", c, i, firstImagePush)
		}
		j, ok := pushed[c]
		if !ok {
			t.Errorf("%s is not pushed to oci://ghcr.io/coderpunch/charts", c)
		} else if j < lastImagePush {
			t.Errorf("%s is pushed before the images", c)
		}
	}
}

// TestCIOKNeedsEveryGate: Spec 13.1.5 ("All tests with the environment go,
// pg, kind and img" must pass before a merge) and the ci.yml header (ci-ok
// is the one status check that the rulesets of Section 12.8 require): every
// test job runs in ci.yml, ci-ok needs each other job of ci.yml and runs
// always, and no other workflow runs for a pull request.
func TestCIOKNeedsEveryGate(t *testing.T) {
	w := readWorkflow(t, "ci.yml")
	ok, found := w.Jobs["ci-ok"]
	if !found {
		t.Fatal("ci.yml has no job ci-ok")
	}
	if !strings.Contains(ok.If, "always()") {
		t.Errorf("ci-ok: if %q, want always() so that a failed or skipped job fails it", ok.If)
	}
	needs := map[string]bool{}
	list, _ := ok.Needs.([]any)
	for _, n := range list {
		needs[n.(string)] = true
	}
	for name := range w.Jobs {
		if name != "ci-ok" && !needs[name] {
			t.Errorf("ci-ok does not need the job %s", name)
		}
	}
	kind := false
	for _, job := range w.Jobs {
		for _, s := range job.Steps {
			if strings.Contains(s.Run, "go test -tags kind") {
				kind = true
			}
		}
	}
	if !kind {
		t.Error("ci.yml runs no kind tests (go test -tags kind): KT-01 to KT-04, KT-07, ST-07 and SP-16 are merge gates")
	}
	entries, err := os.ReadDir(workflowDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "ci.yml" || !(strings.HasSuffix(e.Name(), ".yml") || strings.HasSuffix(e.Name(), ".yaml")) {
			continue
		}
		if _, pr := readWorkflow(t, e.Name()).On["pull_request"]; pr {
			t.Errorf("%s runs for a pull request, but its result does not reach ci-ok", e.Name())
		}
	}
}

// TestNoOtherWorkflowPushes: Spec 13.1.2: CI and kind build the stub and load
// it; no workflow pushes it to a registry. Only release.yaml may write packages.
func TestNoOtherWorkflowPushes(t *testing.T) {
	entries, err := os.ReadDir(workflowDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if name == "release.yaml" || !(strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(workflowDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if regexp.MustCompile(`packages:\s*write`).Match(raw) {
			t.Errorf("%s has packages: write", name)
		}
		for name2, job := range readWorkflow(t, name).Jobs {
			for _, s := range job.Steps {
				if m := pushRE.FindString(s.Run); m != "" {
					t.Errorf("%s job %s step %q pushes an image (%q)", name, name2, s.Name, m)
				}
			}
		}
	}
}

// TestActionsPinned: Spec 11.10.2 rule 2: each action has an exact version,
// here its commit SHA.
func TestActionsPinned(t *testing.T) {
	entries, err := os.ReadDir(workflowDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !(strings.HasSuffix(e.Name(), ".yml") || strings.HasSuffix(e.Name(), ".yaml")) {
			continue
		}
		for jname, job := range readWorkflow(t, e.Name()).Jobs {
			for _, s := range job.Steps {
				if s.Uses != "" && !strings.HasPrefix(s.Uses, "./") && !pinnedRE.MatchString(s.Uses) {
					t.Errorf("%s job %s: %q is not pinned by a commit SHA", e.Name(), jname, s.Uses)
				}
			}
		}
	}
}

// TestReleaseRunnerFailsClosed: Spec 11.10.1 Build, Spec 5.3.1 and Spec
// 12.8.4 (ADR-007): the release builds, pushes and attests the images on the
// ARC Kata runners. The job release runs only on the runner of the variable
// CI_RUNNER, with no GitHub-hosted fallback, and it needs the job
// runner-check, which fails when the variable is not set. The test runs the
// script of that check with and without the variable.
func TestReleaseRunnerFailsClosed(t *testing.T) {
	w := readWorkflow(t, "release.yaml")
	release, ok := w.Jobs["release"]
	if !ok {
		t.Fatal("release.yaml has no job release")
	}
	if release.RunsOn != "${{ vars.CI_RUNNER }}" {
		t.Errorf("job release: runs-on %v, want ${{ vars.CI_RUNNER }} with no fallback", release.RunsOn)
	}
	needs := map[string]bool{}
	switch n := release.Needs.(type) {
	case string:
		needs[n] = true
	case []any:
		for _, v := range n {
			needs[v.(string)] = true
		}
	}
	if !needs["runner-check"] {
		t.Fatalf("job release needs %v, want runner-check", release.Needs)
	}
	check := w.Jobs["runner-check"]
	if len(check.Steps) != 1 || check.Steps[0].Env["CI_RUNNER"] != "${{ vars.CI_RUNNER }}" || check.Steps[0].Uses != "" {
		t.Fatalf("job runner-check: want one run step with CI_RUNNER: ${{ vars.CI_RUNNER }}, got %+v", check.Steps)
	}
	for _, tc := range []struct {
		value string
		fail  bool
	}{{"", true}, {"arc-kata-h3xinfra", false}} {
		cmd := exec.Command("bash", "-c", check.Steps[0].Run)
		cmd.Env = append(os.Environ(), "CI_RUNNER="+tc.value)
		out, err := cmd.CombinedOutput()
		if (err != nil) != tc.fail {
			t.Errorf("runner-check with CI_RUNNER=%q: error %v, want failure %v\n%s", tc.value, err, tc.fail, out)
		}
	}
}

// TestReleaseJobImagesAreIndexes: Spec 5.3.2 step 1 (the controller reads
// the OCI index, the linux/amd64 manifest and the image configuration) and
// the job image pins of Spec 5.2, 9.2, 10.9.1 and 12.10 (an index digest).
// build-job-image.sh adds a provenance attestation, so BuildKit writes an
// image index for the one platform, and the release checks and pushes each
// job layout with -require-index.
func TestReleaseJobImagesAreIndexes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "scripts", "build-job-image.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "--provenance=mode=min") || strings.Contains(string(raw), "--provenance=false") {
		t.Error("build-job-image.sh must build with --provenance=mode=min, so that the job layout is an image index")
	}
	w := readWorkflow(t, "release.yaml")
	checks := 0
	for _, s := range w.Jobs["release"].Steps {
		for _, cmd := range strings.Split(strings.ReplaceAll(s.Run, "\\\n", " "), "\n") {
			job := strings.Contains(cmd, `"$RUNNER_TEMP/job"`) || strings.Contains(cmd, `"$RUNNER_TEMP/job-full"`) ||
				strings.Contains(cmd, `"$RUNNER_TEMP/$layout"`)
			if !job || !(strings.Contains(cmd, "imagecheck -layout") || strings.Contains(cmd, "publish-image.sh")) {
				continue
			}
			checks++
			if !strings.Contains(cmd, "-require-index") {
				t.Errorf("step %q checks or pushes a job layout without -require-index: %s", s.Name, strings.TrimSpace(cmd))
			}
		}
	}
	if checks != 3 {
		t.Errorf("release.yaml has %d checks or pushes of the job layouts, want 3 (the check loop and the two pushes)", checks)
	}
}

// TestCISpecJobRunsCoverage: Spec 13.3.3 and Spec 13.4.2: the CI job spec
// runs tools/spec_check.py and tools/coverage.py (checks 1, 3, 4, 5, 7 and 8
// of Section 13.3.3) with the tests of coverage.py, so ci-ok fails on a
// matrix that differs from the catalogue.
func TestCISpecJobRunsCoverage(t *testing.T) {
	w := readWorkflow(t, "ci.yml")
	var run []string
	for _, s := range w.Jobs["spec"].Steps {
		run = append(run, s.Run)
	}
	all := strings.Join(run, "\n")
	for _, want := range []string{"python3 tools/spec_check.py", "python3 -I tools/coverage_test.py", "python3 -I tools/coverage.py"} {
		if !strings.Contains(all, want) {
			t.Errorf("the job spec of ci.yml does not run %q", want)
		}
	}
}

// TestRunnerRule: Spec 12.8.4: each job of a workflow runs on the runner of
// the repository variable CI_RUNNER. Without the variable, a job of ci.yml
// runs on the GitHub-hosted runner ubuntu-24.04, and the release workflow
// has no fallback: only its job runner-check runs on ubuntu-24.04
// (TestReleaseRunnerFailsClosed). No job uses another runner label, so no
// job falls back silently to a moving label such as ubuntu-latest.
func TestRunnerRule(t *testing.T) {
	const ciRule = "${{ vars.CI_RUNNER || 'ubuntu-24.04' }}"
	entries, err := os.ReadDir(workflowDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !(strings.HasSuffix(e.Name(), ".yml") || strings.HasSuffix(e.Name(), ".yaml")) {
			continue
		}
		for name, job := range readWorkflow(t, e.Name()).Jobs {
			want := ciRule
			switch {
			case e.Name() == "release.yaml" && name == "runner-check":
				want = "ubuntu-24.04"
			case e.Name() == "release.yaml":
				want = "${{ vars.CI_RUNNER }}"
			}
			if job.RunsOn != want {
				t.Errorf("%s job %s: runs-on %v, want %s (Spec 12.8.4)", e.Name(), name, job.RunsOn, want)
			}
		}
	}
}

package main

import (
	"os"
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
		Permissions any    `json:"permissions"`
		Steps       []struct {
			Name string `json:"name"`
			Uses string `json:"uses"`
			Run  string `json:"run"`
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
var pushRE = regexp.MustCompile(`docker\s+(image\s+)?push|docker\s+buildx\s+imagetools\s+create|--push\b|push=true|type=registry|crane\s+(push|copy|cp|append|mutate|tag|index)|skopeo\s+copy|oras\s+push|podman\s+push|publish-image\.sh`)

var pinnedRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+@[0-9a-f]{40}$`)

// TestReleaseWorkflow: Spec 5.3.6 and Spec 13.1.2 (DT-01, ADR-035): the release
// workflow pushes only through publish-image.sh, which runs the stub guard
// first, and it never runs for a pull request.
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
			for _, line := range strings.Split(s.Run, "\n") {
				m := pushRE.FindString(line)
				if m != "" && m != "publish-image.sh" {
					t.Errorf("job %s step %q pushes with %q, not through publish-image.sh", name, s.Name, m)
				}
			}
			if !guarded {
				t.Errorf("job %s step %q pushes before the step that checks both layouts", name, s.Name)
			}
			published++
		}
	}
	if published != 2 {
		t.Errorf("release.yaml has %d push steps, want 2 (server image and job image)", published)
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

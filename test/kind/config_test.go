package kind

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestKindConfigPasses runs without the kind build tag, so the normal test
// run checks it: the configuration file of the kind tests must pass the start
// checks of Spec 9.8 (`plumbline config check`, with the structure check of
// Spec 9.5 check 1). A key that the checks refuse would otherwise show only
// as a crash loop of the controller during setup.sh.
//
// M4: setup.sh also makes the configuration of the release plumbline-gw
// (M4 Q-93): the lines of config.yaml.tmpl before the marker line "# @UI@"
// and then deploy/ui-gateway.yaml. Both files must pass.
func TestKindConfigPasses(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("deploy", "config.yaml.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	gwUI, err := os.ReadFile(filepath.Join("deploy", "ui-gateway.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// setup.sh puts the stub job image with its digest in place of @JOB_IMAGE@.
	const image = `"ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"`
	full := strings.ReplaceAll(string(raw), "@JOB_IMAGE@", image)
	head, _, ok := strings.Cut(full, "\n# @UI@")
	if !ok {
		t.Fatal("config.yaml.tmpl has no marker line # @UI@")
	}
	for name, cfg := range map[string]string{"plumbline": full, "plumbline-gw": head + "\n" + string(gwUI)} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, p := range config.CheckFile(path) {
				if !p.Warning {
					t.Errorf("%s: %s", p.Path, p.Message)
				}
			}
		})
	}
	if !strings.Contains(readRoot(t, "test/kind/setup.sh"), `/^# @UI@/,$d`) {
		t.Error("setup.sh does not cut the ui section at the marker # @UI@")
	}
}

func readRoot(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", p))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestBrowserPins: the browser tests KT-05 and ST-06 use the npm package
// playwright with an exact version and a committed lockfile, installed with
// npm ci --ignore-scripts (Spec 11.10.3 item 5, Spec 2.7 "Browser test":
// Playwright 1.63.0 with its pinned Chromium; M4 Q-12). The package has no
// other dependency.
func TestBrowserPins(t *testing.T) {
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
		Scripts         map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal([]byte(readRoot(t, "test/kind/browser/package.json")), &pkg); err != nil {
		t.Fatal(err)
	}
	if len(pkg.Dependencies) != 0 || len(pkg.Scripts) != 0 || len(pkg.DevDependencies) != 1 {
		t.Errorf("package.json: dependencies %v, scripts %v, devDependencies %v; want only playwright", pkg.Dependencies, pkg.Scripts, pkg.DevDependencies)
	}
	const want = "1.63.0"
	if v := pkg.DevDependencies["playwright"]; v != want {
		t.Errorf("package.json playwright %q, want the exact version %s", v, want)
	}
	var lock struct {
		Packages map[string]struct {
			Version   string `json:"version"`
			Integrity string `json:"integrity"`
			Resolved  string `json:"resolved"`
		} `json:"packages"`
	}
	if err := json.Unmarshal([]byte(readRoot(t, "test/kind/browser/package-lock.json")), &lock); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"playwright", "playwright-core"} {
		p, ok := lock.Packages["node_modules/"+name]
		if !ok || p.Version != want || !strings.HasPrefix(p.Integrity, "sha512-") ||
			!strings.HasPrefix(p.Resolved, "https://registry.npmjs.org/") {
			t.Errorf("package-lock.json %s: %+v, want %s from registry.npmjs.org with an integrity", name, p, want)
		}
	}
	if n := len(lock.Packages); n != 3 {
		t.Errorf("package-lock.json has %d entries, want the root, playwright and playwright-core", n)
	}
}

// TestCIBrowserPins: the job kind of the CI workflow installs Node.js with
// actions/setup-node pinned by its commit SHA and an exact NODE_VERSION,
// the browser package with npm ci --ignore-scripts and the Chromium of the
// Playwright version (Spec 12.8.4: no moving versions; M4 plan Section 3.3).
func TestCIBrowserPins(t *testing.T) {
	ci := readRoot(t, ".github/workflows/ci.yml")
	if m := regexp.MustCompile(`(?m)^  NODE_VERSION: "?([0-9]+)\.[0-9]+\.[0-9]+"?$`).FindStringSubmatch(ci); m == nil || m[1] != "22" {
		t.Errorf("ci.yml has no exact NODE_VERSION 22.x.y: %v", m)
	}
	uses := regexp.MustCompile(`(?m)uses: actions/setup-node@(\S+)`).FindAllStringSubmatch(ci, -1)
	if len(uses) == 0 {
		t.Error("ci.yml does not use actions/setup-node")
	}
	for _, u := range uses {
		if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(u[1]) {
			t.Errorf("actions/setup-node@%s is not pinned by a commit SHA", u[1])
		}
	}
	job := ciJob(ci, "kind")
	for _, want := range []string{"npm ci --ignore-scripts", "test/kind/browser", "playwright install --with-deps chromium", "KT-05", "ST-06"} {
		if !strings.Contains(job, want) {
			t.Errorf("the job kind of ci.yml has no %q", want)
		}
	}
}

// ciJob returns the lines of one job of ci.yml: from "  <name>:" to the next
// job.
func ciJob(ci, name string) string {
	lines := strings.Split(ci, "\n")
	start := slices.Index(lines, "  "+name+":")
	if start < 0 {
		return ""
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if regexp.MustCompile(`^  [a-z0-9_-]+:$`).MatchString(lines[i]) {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n")
}

// TestValkeyImagePin: Spec 13.1.2 (the Valkey tests use the image of
// depot-kv, with a digest pin) and M2 Q-16: the one pin is the VALKEY_IMAGE
// line of images/test/dt01_tls.sh. The CI workflow pulls the same image for
// the Valkey tests (PLUMBLINE_TEST_VALKEY_IMAGE), and setup.sh reads that
// line for the depot-kv of the kind cluster (KT-06).
func TestValkeyImagePin(t *testing.T) {
	read := func(p string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("..", "..", p))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	m := regexp.MustCompile(`(?m)^readonly VALKEY_IMAGE=(\S+)$`).FindStringSubmatch(read("images/test/dt01_tls.sh"))
	if m == nil || !regexp.MustCompile(`^docker\.io/valkey/valkey:[0-9.]+@sha256:[0-9a-f]{64}$`).MatchString(m[1]) {
		t.Fatalf("images/test/dt01_tls.sh has no VALKEY_IMAGE <repo>:<tag>@sha256:<digest>: %v", m)
	}
	ci := regexp.MustCompile(`(?m)^  PLUMBLINE_TEST_VALKEY_IMAGE: (\S+)$`).FindStringSubmatch(read(".github/workflows/ci.yml"))
	if ci == nil || ci[1] != m[1] {
		t.Errorf("ci.yml PLUMBLINE_TEST_VALKEY_IMAGE %v, want %s", ci, m[1])
	}
	if !strings.Contains(read("test/kind/setup.sh"), `"$ROOT/images/test/dt01_tls.sh"`) {
		t.Error("setup.sh does not read the Valkey pin of images/test/dt01_tls.sh")
	}
}

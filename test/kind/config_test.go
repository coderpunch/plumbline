package kind

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestKindConfigPasses runs without the kind build tag, so the normal test
// run checks it: the configuration file of the kind tests must pass the start
// checks of Spec 9.8 (`plumbline config check`, with the structure check of
// Spec 9.5 check 1). A key that the checks refuse would otherwise show only
// as a crash loop of the controller during setup.sh.
func TestKindConfigPasses(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("deploy", "config.yaml.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	// setup.sh puts the stub job image with its digest in place of @JOB_IMAGE@.
	const image = `"ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), "@JOB_IMAGE@", image)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range config.CheckFile(path) {
		if !p.Warning {
			t.Errorf("%s: %s", p.Path, p.Message)
		}
	}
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

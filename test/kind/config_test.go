package kind

import (
	"os"
	"path/filepath"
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

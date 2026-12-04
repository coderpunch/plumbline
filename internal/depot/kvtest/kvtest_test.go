package kvtest

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// M2 plan Section 3.2: the image of the depot-kv tests equals the
// VALKEY_IMAGE line of images/test/dt01_tls.sh, so one pin serves both.
func TestImageMatchesDT01(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "images", "test", "dt01_tls.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^readonly VALKEY_IMAGE=(\S+)$`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("dt01_tls.sh has no VALKEY_IMAGE line")
	}
	if string(m[1]) != Image {
		t.Errorf("dt01_tls.sh pins %s, kvtest pins %s", m[1], Image)
	}
}

// Spec 13.1.5 and the rule of internal/dbtest: without the tag the test
// skips; with the tag and without Docker a local run skips and a CI run
// fails.
func TestLevel(t *testing.T) {
	noDocker := func() error { return errors.New("no daemon") }
	okDocker := func() error { return nil }
	env := func(ci string) func(string) string {
		return func(k string) string {
			if k == "CI" {
				return ci
			}
			return ""
		}
	}
	skip, fail := level(env("1"), noDocker)
	if !integration {
		if skip == "" || fail != "" {
			t.Errorf("without the tag: skip %q, fail %q", skip, fail)
		}
		return
	}
	if fail == "" {
		t.Error("CI without Docker does not fail")
	}
	if skip, fail = level(env(""), noDocker); skip == "" || fail != "" {
		t.Errorf("local run without Docker: skip %q, fail %q", skip, fail)
	}
	if skip, fail = level(env("1"), okDocker); skip != "" || fail != "" {
		t.Errorf("with Docker: skip %q, fail %q", skip, fail)
	}
}

// C-6: the admin line of the throwaway server is exactly the admin line of
// Spec 6.2.
func TestAdminACLIsSpec(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "specification", "06-depot.md"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^user plumbline-admin on #<sha256 of the admin password> (.+)$`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("Spec 6.2 has no admin user line")
	}
	if string(m[1]) != AdminACL {
		t.Errorf("Spec 6.2 admin line %q, kvtest %q", m[1], AdminACL)
	}
}

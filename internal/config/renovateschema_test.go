package config

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestRenovateStructure is UT-01 for Spec 9.5 check 1 and CHK-09: each
// renovateConfig is checked against renovate-global-schema.json of the
// pinned CLI, at the start of the roles and in `plumbline config check`. A
// typo of an option or a value of a wrong type stops the start; a value
// outside an enum too; the options of force are checked as well.
func TestRenovateStructure(t *testing.T) {
	pool := func(rc string) string { return minimalYAML + poolYAML("    renovateConfig: "+rc+"\n") }
	for _, c := range []struct {
		name, yaml, path, text string
	}{
		{"typo", pool("{onbording: true}"), "pools[0].renovateConfig", "onbording is not an option"},
		{"second typo", pool("{prHourlyLimt: 2}"), "pools[0].renovateConfig", "prHourlyLimt is not an option"},
		{"wrong type", pool(`{onboarding: "yes"}`), "pools[0].renovateConfig", "onboarding must be of the type boolean, got string"},
		{"integer", pool(`{prHourlyLimit: "2"}`), "pools[0].renovateConfig", "prHourlyLimit must be of the type integer"},
		{"enum", pool(`{requireConfig: always}`), "pools[0].renovateConfig", "requireConfig has the value always"},
		{"null outside the types", pool(`{onboarding: null}`), "pools[0].renovateConfig", "onboarding must be of the type boolean, got null"},
		{"force", pool(`{force: {automerge: "no"}}`), "pools[0].renovateConfig", "force.automerge must be of the type boolean"},
		{"tenant", minimalYAML + "tenants: [{id: t, orgs: [o], renovateConfig: {lables: [x]}}]\n", "tenants[0].renovateConfig", "lables is not an option"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(RoleController, c.yaml)
			opts := f.options()
			opts.RenovateSchema = RenovateStructure
			_, problems := LoadWith(configPath, opts)
			found := false
			for _, p := range problems {
				found = found || (!p.Warning && p.Path == c.path && strings.Contains(p.Message, "CHK-09: ") && strings.Contains(p.Message, c.text))
			}
			if !found {
				t.Errorf("want a problem at %s with %q, got %v", c.path, c.text, problems)
			}
			// The check mode runs the same check (Spec 9.8).
			path := t.TempDir() + "/config.yaml"
			if err := os.WriteFile(path, []byte(c.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := Err(CheckFile(path)); err == nil || !strings.Contains(err.Error(), c.text) {
				t.Errorf("config check: %v, want %q", err, c.text)
			}
		})
	}
	// Good values of each JSON type pass, with $schema and nested objects.
	good := pool(`{"$schema": "https://docs.renovatebot.com/renovate-schema.json", onboarding: true, prHourlyLimit: 2, ` +
		`schedule: ["before 6am"], extends: "config:recommended", labels: [deps], minimumReleaseAge: null, requireConfig: optional, ` +
		`packageRules: [{matchManagers: [npm], enabled: false}], force: {automerge: false}, customEnvVariables: {A: b}}`)
	f := newFixture(RoleController, good)
	opts := f.options()
	opts.RenovateSchema = RenovateStructure
	if _, problems := LoadWith(configPath, opts); Err(problems) != nil {
		t.Errorf("good values: %v", Err(problems))
	}
}

// TestRenovateSchemaVersion: the embedded extract is the one of the CLI
// image that the job image pins (Spec 9.5: "of the CLI version of the
// release"; D-11: tools/renovate-schema reads it from that image, tag and
// digest).
func TestRenovateSchemaVersion(t *testing.T) {
	raw, err := os.ReadFile("../../images/job/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`plumbline\.h3x\.cat/renovate-version="([^"]+)"`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("the job image Dockerfile has no renovate-version label")
	}
	if got := RenovateSchemaVersion(); got != string(m[1]) {
		t.Errorf("embedded schema of the CLI %q, the job image pins %q", got, m[1])
	}
	from := regexp.MustCompile(`(?m)^FROM (ghcr\.io/renovatebot/renovate:\S+@sha256:[0-9a-f]{64})\s*$`).FindSubmatch(raw)
	if from == nil {
		t.Fatal("the job image Dockerfile has no pinned FROM line")
	}
	s, err := loadRenovateSchema()
	if err != nil {
		t.Fatal(err)
	}
	if want := string(from[1]) + " /usr/local/renovate/renovate-global-schema.json"; s.source != want {
		t.Errorf("the extract comes from %q, the job image pins %q: run go run ./tools/renovate-schema", s.source, want)
	}
	if len(s.options) < 100 || !s.options["force"].root {
		t.Errorf("the extract has %d options, force root %v", len(s.options), s.options["force"].root)
	}
}

// Spec 10.4.1 ("A datasource label has only the datasource names of the
// pinned CLI"), D-11: the name extract comes from the pinned job base image
// and has the datasource names of that CLI.
func TestRenovateDatasources(t *testing.T) {
	n, err := loadCLINames()
	if err != nil {
		t.Fatal(err)
	}
	s, err := loadRenovateSchema()
	if err != nil {
		t.Fatal(err)
	}
	image, _, _ := strings.Cut(s.source, " ")
	if !strings.HasPrefix(n.Source, image+" ") || n.Version != s.version {
		t.Errorf("cli-names-extract.json comes from %q (CLI %s), the schema extract from %q: run go run ./tools/renovate-schema", n.Source, n.Version, image)
	}
	ds, err := RenovateDatasources()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"npm", "docker", "github-tags", "pypi", "go"} {
		if !slices.Contains(ds, want) {
			t.Errorf("datasources %v have no %s", ds, want)
		}
	}
	if !slices.IsSorted(ds) || len(slices.Compact(slices.Clone(ds))) != len(ds) {
		t.Error("the datasource list is not sorted and unique")
	}
	ds[0] = "changed"
	if again, _ := RenovateDatasources(); again[0] == "changed" {
		t.Error("RenovateDatasources returns the shared slice")
	}
}

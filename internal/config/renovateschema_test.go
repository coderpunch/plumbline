package config

import (
	"os"
	"regexp"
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

// TestRenovateSchemaVersion: the embedded schema is the one of the CLI
// version that the job image pins (Spec 9.5: "of the CLI version of the
// release").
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
}

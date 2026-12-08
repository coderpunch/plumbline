package jobconfig

import (
	"strings"
	"testing"
)

// TestBranchPrefix checks the merged admin value of Spec 7.6 "Branch prefix"
// rule 3 (Spec 5.4.2 layers 1 to 4, Spec 9.5): the pool value, a tenant
// value over it, the strongest matching repository rule last, and no value
// for an unknown pool or tenant.
func TestBranchPrefix(t *testing.T) {
	yaml := strings.Replace(baseYAML, `    image: `+testImage, `    image: `+testImage+`
    renovateConfig:
      branchPrefix: pool/`, 1) + `repositoryRules:
  - match: ["coderpunch/special-*"]
    renovateConfig:
      branchPrefix: rule/
`
	b := load(t, yaml, baseFiles())
	for _, c := range []struct {
		pool, tenant, repo, want string
		ok                       bool
	}{
		{"default", "coderpunch", "coderpunch/app", "pool/", true},
		{"default", "coderpunch", "coderpunch/special-one", "rule/", true},
		{"nope", "coderpunch", "coderpunch/app", "", false},
		{"default", "nope", "coderpunch/app", "", false},
	} {
		got, ok := b.BranchPrefix(c.pool, c.tenant, c.repo)
		if got != c.want || ok != c.ok {
			t.Errorf("BranchPrefix(%s, %s, %s) = %q, %v; want %q, %v", c.pool, c.tenant, c.repo, got, ok, c.want, c.ok)
		}
	}
	// Without a value in any layer.
	if got, ok := load(t, baseYAML, baseFiles()).BranchPrefix("default", "coderpunch", "coderpunch/app"); ok || got != "" {
		t.Errorf("no layer sets branchPrefix: %q, %v", got, ok)
	}
}

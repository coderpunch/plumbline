package jobconfig

import (
	"regexp"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestValidDomainID: the domain ID forms of Spec 6.3 (tenant ID, and
// <tenantId>.cs<12 hex>). A value with ':' or a glob character never passes,
// so it cannot widen a SCAN MATCH pattern (M2 Q-11).
func TestValidDomainID(t *testing.T) {
	good := []string{"coderpunch", "a", "t-1", DomainID("coderpunch", []config.Path{"/s/a.json"}),
		"abcdefghijklmnopqrstuvwxyz012345"}
	bad := []string{"", "Coderpunch", "1abc", "coderpunch:", "coderpunch*", "plb:coderpunch",
		"coderpunch.cs0123", "coderpunch.cs0123456789AB", "coderpunch.cs0123456789ab.cs0123456789ab",
		"abcdefghijklmnopqrstuvwxyz0123456", "co[d]er", "a?b"}
	for _, s := range good {
		if !ValidDomainID(s) {
			t.Errorf("ValidDomainID(%q) = false", s)
		}
	}
	for _, s := range bad {
		if ValidDomainID(s) {
			t.Errorf("ValidDomainID(%q) = true", s)
		}
	}
}

// TestKnownDomainIDs: Spec 7.4 "The known domains are each tenant ID, and
// <tenantId>.<credentialSetId> for each tenant and each repositoryRules
// entry with hostRulesFiles" (M2 Q-11: the cross product).
func TestKnownDomainIDs(t *testing.T) {
	cfg := &config.Config{
		Tenants: []config.Tenant{{ID: "a"}, {ID: "b"}},
		RepositoryRules: []config.RepositoryRule{
			{Match: []string{"a/x"}, HostRulesFiles: []config.Path{"/s/1.json"}},
			{Match: []string{"b/*"}},
			{Match: []string{"*/y"}, HostRulesFiles: []config.Path{"/s/3.json", "/s/2.json"}},
		},
	}
	got := KnownDomainIDs(cfg)
	want := []string{"a", "b",
		DomainID("a", []config.Path{"/s/1.json"}), DomainID("b", []config.Path{"/s/1.json"}),
		DomainID("a", []config.Path{"/s/2.json", "/s/3.json"}), DomainID("b", []config.Path{"/s/2.json", "/s/3.json"})}
	if len(got) != len(want) {
		t.Fatalf("KnownDomainIDs = %v, want %v", got, want)
	}
	for _, w := range want {
		if _, ok := got[w]; !ok {
			t.Errorf("%s missing from %v", w, got)
		}
		if !ValidDomainID(w) {
			t.Errorf("known domain %q does not match DomainPattern", w)
		}
	}
}

// TestNewKVPassword: Spec 6.3: 32 random bytes as 64 hex digits (URL-safe);
// two calls differ.
func TestNewKVPassword(t *testing.T) {
	a, err := NewKVPassword()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewKVPassword()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(a) || a == b {
		t.Errorf("passwords %q and %q", a, b)
	}
}

package controllerrole

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/depot/kvadmin"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// aHostsFile is the hostRulesFiles entry of the rule of twoTenants.
const aHostsFile = "/etc/plumbline/a-hosts.json"

// twoTenants returns the configuration of depotController with depot-kv on
// and two tenants: a (org a) and b (orgs b and b2). One repository rule
// with hostRulesFiles matches only repositories of org a, and it matches
// each of them. A second rule with other hostRulesFiles matches only org b2.
func twoTenants(t *testing.T) (*controller, *jobconfig.Builder) {
	t.Helper()
	c, _, _ := depotController(t, true, false)
	c.cfg.Depot.KV.ColdStart = config.ColdStart{Enabled: true, MaxWait: 15 * time.Minute}
	c.cfg.Tenants = []config.Tenant{
		{ID: "a", Orgs: []string{"a"}, TrustTier: "trusted", MaxConcurrentJobs: 2},
		{ID: "b", Orgs: []string{"b", "b2"}, TrustTier: "trusted", MaxConcurrentJobs: 2},
	}
	c.cfg.RepositoryRules = []config.RepositoryRule{
		{Match: []string{"a/*"}, HostRulesFiles: []config.Path{aHostsFile}},
		{Match: []string{"b2/*"}, HostRulesFiles: []config.Path{"/etc/plumbline/b2-hosts.json"}},
	}
	b, err := jobconfig.New(c.cfg, func(string) ([]byte, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	c.builder = b
	return c, b
}

// TestKVMonitorColdReachable: Spec 6.7 cold-L1 rule steps 2 and 4, Spec 6.3
// (a trust domain is the set of repositories with the same credentials),
// M2 Q-4 (b) and Q-11. The monitor of the controller marks the known
// domains (the Q-11 cross product: a, b, a.cs…, b.cs… and the b2 rule
// pairs), then keeps only the domains that a repository can reach. Tenant
// b becomes warm when the first job of its real domain ends, and tenant a,
// whose every repository is in a.cs…, when the first job of a.cs… ends;
// neither waits for depot.kv.coldStart.maxWait (review findings
// m2r3-kv-KV-R3-1 and m2r3-rate-RG3-1).
func TestKVMonitorColdReachable(t *testing.T) {
	c, b := twoTenants(t)
	aCS := jobconfig.DomainID("a", []config.Path{aHostsFile})
	var reads atomic.Int32
	reach := func(context.Context) (map[string]struct{}, error) {
		reads.Add(1)
		return domainsOf(b, []tenantRepo{{tenant: "a", repo: "a/x"}, {tenant: "b", repo: "b/y"}}), nil
	}
	fake := kvadmin.NewFake()
	o := kvMonitorOptions(c.cfg, fake, noActive{}, noUsers{}, reach, c)
	if !maps.Equal(o.Domains, jobconfig.KnownDomainIDs(c.cfg)) {
		t.Errorf("the mark covers %v, want the known domains of Q-11 %v", slices.Sorted(maps.Keys(o.Domains)),
			slices.Sorted(maps.Keys(jobconfig.KnownDomainIDs(c.cfg))))
	}
	mon, err := kvadmin.NewMonitor(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	// The lease take and the end of the start-up tasks (Lead), then step F.
	d := depotParts{kv: mon}
	d.resetTerm()
	if err := d.coldAfterStartup(func(context.Context, leader.Term) error { return nil })(ctx, leader.Term{}); err != nil {
		t.Fatal(err)
	}
	go func() { done <- mon.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for reads.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the monitor did not read the reachable domains at the start of the term")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !mon.Cold("a") || !mon.Cold("b") {
		t.Fatalf("cold a %v b %v before the first jobs, want both cold", mon.Cold("a"), mon.Cold("b"))
	}
	jb := uuid.New()
	if err := mon.Create(ctx, jb, "b", jobconfig.KVReadWrite, strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	mon.JobEnded(jb, "b")
	if mon.Cold("b") {
		t.Error("tenant b stays cold after the first job of its only reachable domain ended")
	}
	if !mon.Cold("a") {
		t.Error("tenant a is warm before its first job ended")
	}
	ja := uuid.New()
	if err := mon.Create(ctx, ja, aCS, jobconfig.KVReadWrite, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	mon.JobEnded(ja, aCS)
	if mon.Cold("a") {
		t.Error("tenant a stays cold after the first job of a.cs… ended (no repository is in the bare domain a)")
	}
}

// TestDomainsOf: Spec 6.3 domain ID of each repository, with the rule pick
// of the job build (jobconfig.Builder.CredentialSetFiles, as the
// lifecycle).
func TestDomainsOf(t *testing.T) {
	_, b := twoTenants(t)
	got := domainsOf(b, []tenantRepo{{"a", "a/x"}, {"a", "a/y"}, {"b", "b/y"}, {"b", "b2/z"}})
	want := map[string]struct{}{
		jobconfig.DomainID("a", []config.Path{aHostsFile}): {},
		"b": {},
		jobconfig.DomainID("b", []config.Path{"/etc/plumbline/b2-hosts.json"}): {},
	}
	if !maps.Equal(got, want) {
		t.Errorf("domainsOf = %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
}

// TestReachableDomainsDB (level pg, Spec 13.1.5): the domains come from the
// repositories that the claim can select (installed and enabled, of an
// enabled organization that is not suspended), read as the controller role.
func TestReachableDomainsDB(t *testing.T) {
	_, b := twoTenants(t)
	e := queuetest.New(t)
	orgA := e.Org("a", "a")
	e.Repo(orgA, "a/x")
	orgB := e.Org("b", "b")
	e.Repo(orgB, "b/y")
	off := e.Repo(orgB, "b/off")
	e.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'archived' WHERE id = $1`, off)
	gone := e.Repo(orgB, "b/gone")
	e.Exec(`UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, gone)
	orgB2 := e.Org("b", "b2")
	e.Repo(orgB2, "b2/z")
	e.Exec(`UPDATE plumbline.org SET suspended = true WHERE id = $1`, orgB2)

	got, err := reachableDomains(e.Pool(dbtest.RoleController), b)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct{}{jobconfig.DomainID("a", []config.Path{aHostsFile}): {}, "b": {}}
	if !maps.Equal(got, want) {
		t.Errorf("reachable domains %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}

	// The org b2 ends its suspension: b.cs… of the b2 rule is reachable.
	e.Exec(`UPDATE plumbline.org SET suspended = false WHERE id = $1`, orgB2)
	got, err = reachableDomains(e.Pool(dbtest.RoleController), b)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[jobconfig.DomainID("b", []config.Path{"/etc/plumbline/b2-hosts.json"})]; !ok {
		t.Errorf("reachable domains %v miss the domain of org b2 after its suspension ended", slices.Sorted(maps.Keys(got)))
	}
}

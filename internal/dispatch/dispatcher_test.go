package dispatch

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// TestGates checks each gate of the table of Spec 4.9.2 closed and open: a
// closed gate holds the entry (no claim, or a claim filter that leaves the
// entry out) and sets plumbline_dispatch_held{gate} (Spec 10.4.5); the open
// gate lets the same entry start.
func TestGates(t *testing.T) {
	cases := []struct {
		gate  string
		close func(h *harness)
	}{
		{GatePaused, func(h *harness) { h.cfg.Process.DispatchEnabled = false }}, // Spec 9.3 PLUMBLINE_DISPATCH_ENABLED
		{GateDepotHTTP, func(h *harness) { h.depot.httpDown = true }},            // Spec 6.7: fail closed
		{GateKubeAPI, func(h *harness) {
			for range KubeAPIFailuresToClose {
				h.d.KubeAPI().Failed()
			}
		}},
		{GateClusterCap, func(h *harness) { h.cluster.schedulable = 0 }},
		{GatePoolCap, func(h *harness) { h.d.pools[0].MaxConcurrentJobs = 1; h.q.add("t1", 1, "main"); h.pass() }},
		{GateTenantCap, func(h *harness) { h.d.cfg.Tenants[0].MaxConcurrentJobs = 1; h.q.add("t1", 1, "main"); h.pass() }},
		{GateStartRate, func(h *harness) { h.d.rate.take("t1"); h.d.rate.take("t1") }},
		{GateDepotKVCold, func(h *harness) { h.depot.cold["t1"] = true; h.q.add("t1", 1, "main"); h.pass() }},
		{GateJobImage, func(h *harness) { h.images["default"] = false }}, // U-38
		{GateConfigCheck, func(h *harness) { h.st.state.PoolChecks["default"] = model.PoolCheckRunning }},
		{GateQuota, func(h *harness) { h.d.quota.Refused(); h.cluster.quota = quotaWithFree(t, 0) }},
		{GateContentLimit, func(h *harness) {
			h.st.state.Content = []OrgContent{{OrgID: 1, Org: "org1", LastMinute: 64, LastHour: 64}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.gate+"/closed", func(t *testing.T) {
			h := newHarness(t, nil)
			tc.close(h)
			before := h.q.activeCount()
			id := h.q.add("t1", 1, "main")
			h.pass()
			if !h.held(tc.gate) {
				t.Errorf("gate %s: held = 0, gates %v", tc.gate, h.heldGates())
			}
			for _, j := range h.q.active {
				if j.id == id {
					t.Errorf("gate %s closed: the entry was claimed (active %d before)", tc.gate, before)
				}
			}
		})
		t.Run(tc.gate+"/open", func(t *testing.T) {
			h := newHarness(t, nil)
			h.q.add("t1", 1, "main")
			h.pass()
			if h.q.activeCount() != 1 {
				t.Fatalf("open gates: active = %d, want 1", h.q.activeCount())
			}
			if h.held(tc.gate) {
				t.Errorf("gate %s: held = 1 with all gates open", tc.gate)
			}
			if got := h.dispatched("default", resultClaimed); got != 1 {
				t.Errorf("dispatch_total{claimed} = %v", got)
			}
			if got := h.dispatched("default", resultPodCreated); got != 1 {
				t.Errorf("dispatch_total{pod-created} = %v", got)
			}
		})
	}
}

// TestConfigCheckStates: only passed opens the gate config-check; pending,
// running, failed, error and no row hold the pool (Spec 5.16.7, ADR-025).
func TestConfigCheckStates(t *testing.T) {
	for _, s := range append(model.PoolCheckStates, "") {
		t.Run(string(s), func(t *testing.T) {
			h := newHarness(t, nil)
			if s == "" {
				delete(h.st.state.PoolChecks, "default")
			} else {
				h.st.state.PoolChecks["default"] = s
			}
			h.q.add("t1", 1, "main")
			h.pass()
			want := 0
			if s == model.PoolCheckPassed {
				want = 1
			}
			if got := h.q.activeCount(); got != want {
				t.Errorf("state %q: active = %d, want %d", s, got, want)
			}
			if h.held(GateConfigCheck) != (want == 0) {
				t.Errorf("state %q: held config-check = %v", s, h.held(GateConfigCheck))
			}
			if s != "" && metricValue(t, h.m.ConfigCheckState.WithLabelValues("default", string(s))) != 1 {
				t.Errorf("plumbline_config_check_state{%s} != 1", s)
			}
		})
	}
	// The pass asks the state for the current checksum of each pool.
	h := newHarness(t, nil)
	h.pass()
	if h.st.sums["default"] != "sum-default" {
		t.Errorf("checksums of the read: %v", h.st.sums)
	}
	// A pool without a known checksum is not in the read: no row, gate closed.
	delete(h.sums, "default")
	delete(h.st.state.PoolChecks, "default")
	h.pass()
	if _, ok := h.st.sums["default"]; ok || !h.held(GateConfigCheck) {
		t.Errorf("unknown checksum: sums %v, held %v", h.st.sums, h.held(GateConfigCheck))
	}
}

// TestCaps checks each cap of Spec 4.9.3 and Spec 5.12.2.
func TestCaps(t *testing.T) {
	cases := []struct {
		name               string
		mutate             func(*config.Config)
		ready, schedulable int
		kvDown             bool
		jobs               int // pending entries of t1
		want               int // active after one pass
		gate               string
		capacity           int
	}{
		// Cluster: min(clusterMaxJobs, schedulable Kata nodes x perNodeMaxJobs) (ADR-006).
		{name: "cluster 6 of 3 nodes x 2", mutate: bigTenant, ready: 3, schedulable: 3, jobs: 8, want: 6, gate: GateClusterCap, capacity: 6},
		{name: "cluster 2 nodes x 2", mutate: bigTenant, ready: 2, schedulable: 2, jobs: 8, want: 4, gate: GateClusterCap, capacity: 4},
		{name: "cordoned node leaves the cap", mutate: bigTenant, ready: 3, schedulable: 2, jobs: 8, want: 4, gate: GateClusterCap, capacity: 4},
		{name: "per node 1", mutate: func(c *config.Config) { bigTenant(c); c.Limits.PerNodeMaxJobs = 1 }, ready: 3, schedulable: 3, jobs: 8, want: 3, gate: GateClusterCap, capacity: 3},
		{name: "cluster setting 2", mutate: func(c *config.Config) { bigTenant(c); c.Limits.ClusterMaxJobs = 2 }, ready: 3, schedulable: 3, jobs: 8, want: 2, gate: GateClusterCap, capacity: 2},
		{name: "no Kata node", mutate: bigTenant, jobs: 1, want: 0, gate: GateClusterCap},
		// Tenant cap: tenants[].maxConcurrentJobs, initial 2 (r3 §5.10).
		{name: "tenant 2", ready: 3, schedulable: 3, jobs: 5, want: 2, gate: GateTenantCap, capacity: 6},
		// Spec 6.9: depot-kv down gives the tenant cap x 0.5, at least 1.
		{name: "tenant 4 with depot-kv down", mutate: func(c *config.Config) { bigTenant(c); c.Tenants[0].MaxConcurrentJobs = 4 }, ready: 3, schedulable: 3, kvDown: true, jobs: 5, want: 2, gate: GateTenantCap, capacity: 6},
		{name: "tenant 1 with depot-kv down", mutate: func(c *config.Config) { c.Tenants[0].MaxConcurrentJobs = 1 }, ready: 3, schedulable: 3, kvDown: true, jobs: 5, want: 1, gate: GateTenantCap, capacity: 6},
		// Pool: pools[].maxConcurrentJobs.
		{name: "pool 3", mutate: func(c *config.Config) { bigTenant(c); c.Pools[0].MaxConcurrentJobs = 3 }, ready: 3, schedulable: 3, jobs: 5, want: 3, gate: GatePoolCap, capacity: 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.mutate)
			h.cluster.ready, h.cluster.schedulable = tc.ready, tc.schedulable
			h.depot.kvDown = tc.kvDown
			for range tc.jobs {
				h.q.add("t1", 1, "main")
			}
			h.pass()
			if got := h.q.activeCount(); got != tc.want {
				t.Errorf("active = %d, want %d", got, tc.want)
			}
			if !h.held(tc.gate) {
				t.Errorf("gate %s not held; held %v", tc.gate, h.heldGates())
			}
			if got := metricValue(t, h.m.JobCapacity); int(got) != tc.capacity {
				t.Errorf("plumbline_job_capacity = %v, want %d", got, tc.capacity)
			}
			if got := metricValue(t, h.m.KataNodes.WithLabelValues("schedulable")); int(got) != tc.schedulable {
				t.Errorf("plumbline_kata_nodes{schedulable} = %v", got)
			}
			if got := metricValue(t, h.m.KataNodes.WithLabelValues("ready")); int(got) != tc.ready {
				t.Errorf("plumbline_kata_nodes{ready} = %v", got)
			}
		})
	}
}

// bigTenant raises the tenant cap and the start rate so that the cluster
// and pool caps apply.
func bigTenant(c *config.Config) {
	c.Tenants[0].MaxConcurrentJobs = 10
	c.Limits.TenantStartsPerMinute = 10
}

// TestTenantFairness: the claim filter has only the tenants that pass, and
// one tenant at its cap does not stop another (Spec 4.9.1 step 3, U-23).
func TestTenantFairness(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.Tenants = append(c.Tenants, config.Tenant{ID: "t2", Orgs: []string{"org2"}, MaxConcurrentJobs: 1})
		c.Tenants[0].MaxConcurrentJobs = 1
	})
	for range 3 {
		h.q.add("t1", 1, "main")
	}
	h.q.add("t2", 2, "main")
	h.pass()
	if got := h.q.activeCount(); got != 2 {
		t.Fatalf("active = %d, want 2 (one of each tenant)", got)
	}
	if len(h.q.filters) != 2 || !slices.Equal(h.q.filters[0].Tenants, []string{"t1", "t2"}) ||
		!slices.Equal(h.q.filters[1].Tenants, []string{"t2"}) {
		t.Errorf("claim filters = %+v, want tenants [t1 t2] then [t2]", h.q.filters)
	}
	if !h.held(GateTenantCap) {
		t.Error("tenant-cap not held")
	}
}

// TestStartRate: the gate start-rate of limits.tenantStartsPerMinute is a
// sliding window of one minute (Spec 4.9.2 gate table, row Start rate:
// "Starts of the tenant in the last minute below
// limits.tenantStartsPerMinute"; Spec 4.9.3, ADR-009), with a fake clock.
// No minute holds more than 2 starts of the tenant.
func TestStartRate(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Tenants[0].MaxConcurrentJobs = 10 })
	for range 8 {
		h.q.add("t1", 1, "main")
	}
	h.pass()
	if got := h.q.activeCount(); got != 2 {
		t.Fatalf("first minute: active = %d, want 2", got)
	}
	if !h.held(GateStartRate) {
		t.Error("start-rate not held after 2 starts")
	}
	h.clock.Advance(30 * time.Second) // 2 starts in the last minute: a third is held
	h.pass()
	if got := h.q.activeCount(); got != 2 {
		t.Fatalf("after 30 s: active = %d, want 2 (a third start in one minute)", got)
	}
	if !h.held(GateStartRate) {
		t.Error("start-rate not held at 30 s")
	}
	h.clock.Advance(29 * time.Second) // 59 s: the starts of 0 s are in the window
	h.pass()
	if got := h.q.activeCount(); got != 2 {
		t.Fatalf("after 59 s: active = %d, want 2", got)
	}
	h.clock.Advance(time.Second) // 60 s: the starts of 0 s leave the window
	h.pass()
	if got := h.q.activeCount(); got != 4 {
		t.Fatalf("after 60 s: active = %d, want 4", got)
	}
	h.clock.Advance(10 * time.Minute) // no credit builds up while idle
	h.pass()
	if got := h.q.activeCount(); got != 6 {
		t.Fatalf("after 10 min: active = %d, want 6", got)
	}
	// A released claim gives its start back: its time leaves the window.
	r := newStartRate(h.clock, 2)
	r.take("x")
	r.take("x")
	if r.allow("x") {
		t.Error("allow after 2 starts in one minute")
	}
	r.refund("x")
	if !r.allow("x") {
		t.Error("refund did not give the start back")
	}
	r.refund("x")
	r.refund("x") // a refund on an empty window is a no-op
	if !r.allow("x") {
		t.Error("allow after the refunds of all starts")
	}
}

// TestColdDepot: a cold trust domain allows one active job of the tenant
// (Spec 6.7, gate depot-kv-cold).
func TestColdDepot(t *testing.T) {
	h := newHarness(t, nil)
	h.depot.cold["t1"] = true
	h.q.add("t1", 1, "main")
	h.q.add("t1", 1, "main")
	h.pass()
	if got := h.q.activeCount(); got != 1 {
		t.Fatalf("cold: active = %d, want 1", got)
	}
	if !h.held(GateDepotKVCold) {
		t.Error("depot-kv-cold not held")
	}
	h.depot.cold["t1"] = false
	h.clock.Advance(time.Minute)
	h.pass()
	if got := h.q.activeCount(); got != 2 {
		t.Fatalf("warm: active = %d, want 2", got)
	}
}

// TestHeldOrganizations: the gate content-limit gives the claim the list of
// the held organizations (Spec 4.9.5, Spec 6.7): a sum at or above 80 % of
// 80 a minute or of 500 an hour holds the organization; other organizations
// of the same tenant still start.
func TestHeldOrganizations(t *testing.T) {
	cases := []struct {
		name      string
		min, hour int
		wantHeld  bool
	}{
		{"below both", 63, 399, false},
		{"minute threshold", 64, 64, true},
		{"hour threshold", 10, 400, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.st.state.Content = []OrgContent{{OrgID: 1, Org: "org1", LastMinute: tc.min, LastHour: tc.hour}}
			id1 := h.q.add("t1", 1, "main")
			h.q.add("t1", 2, "main")
			h.pass()
			f := h.q.filters[0]
			if slices.Contains(f.HeldOrgs, 1) != tc.wantHeld {
				t.Errorf("HeldOrgs = %v", f.HeldOrgs)
			}
			if h.held(GateContentLimit) != tc.wantHeld {
				t.Errorf("held content-limit = %v", h.held(GateContentLimit))
			}
			claimed1 := false
			for _, j := range h.q.active {
				claimed1 = claimed1 || j.id == id1
			}
			if claimed1 == tc.wantHeld {
				t.Errorf("entry of org1 claimed = %v", claimed1)
			}
			if got := metricValue(t, h.m.GitHubContentCreations.WithLabelValues("org1", "1h")); int(got) != tc.hour {
				t.Errorf("content_creations{1h} = %v", got)
			}
		})
	}
	// The series of an organization go away when its jobs leave the window.
	h := newHarness(t, nil)
	h.st.state.Content = []OrgContent{{OrgID: 1, Org: "org1", LastMinute: 1, LastHour: 1}}
	h.pass()
	h.st.state.Content = nil
	h.pass()
	if n := countSeries(h.m.GitHubContentCreations); n != 0 {
		t.Errorf("content series after the window: %d", n)
	}
}

// TestRateHoldMetric: the hold of Spec 6.7 is a WHERE condition of the
// claim; the pass sets the metric rate-hold from the state read.
func TestRateHoldMetric(t *testing.T) {
	h := newHarness(t, nil)
	h.st.state.RateHold = true
	h.pass()
	if !h.held(GateRateHold) {
		t.Error("rate-hold not held")
	}
	h.st.state.RateHold = false
	h.pass()
	if h.held(GateRateHold) {
		t.Error("rate-hold still held")
	}
}

// TestPoolsAndQueues: each pool claims only the entries of the queues it
// lists, or every queue with all (Spec 4.8.5, EE-055, EE-056), and the pools
// claim in YAML order, one entry each in turn (Spec 4.9.1 steps 4 and 5).
func TestPoolsAndQueues(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		bigTenant(c)
		c.Pools = []config.Pool{
			{Name: "large", Queues: []string{"large"}, Class: "l", MaxConcurrentJobs: 2},
			{Name: "default", Queues: []string{config.QueueMain, "main"}, Class: "m", MaxConcurrentJobs: 6},
			{Name: "any", Queues: []string{config.QueueAll}, Class: "s", MaxConcurrentJobs: 1},
		}
	})
	h.q.add("t1", 1, "main")
	h.q.add("t1", 1, "dryrun") // only the pool any (all) serves it
	h.q.add("t1", 1, "large")
	h.q.add("t1", 1, "main")
	h.pass()
	if got := h.q.activeCount(); got != 4 {
		t.Fatalf("active = %d, want 4", got)
	}
	byPool := map[string][]string{}
	for _, j := range h.q.active {
		byPool[j.pool] = append(byPool[j.pool], j.queue)
	}
	if !slices.Equal(byPool["large"], []string{"large"}) {
		t.Errorf("pool large claimed %v", byPool["large"])
	}
	if !slices.Equal(byPool["any"], []string{"dryrun"}) || len(byPool["default"]) != 2 {
		t.Errorf("claims by pool: %v", byPool)
	}
	if !slices.Equal(h.starter.calls[:3], []string{"large", "default", "any"}) {
		t.Errorf("claim order = %v, want YAML order", h.starter.calls)
	}
	for _, f := range h.q.filters {
		switch f.Pool {
		case "large":
			if f.AllQueues || !slices.Equal(f.Queues, []string{"large"}) {
				t.Errorf("filter of large: %+v", f)
			}
		case "default":
			if f.AllQueues || !slices.Equal(f.Queues, []string{"main"}) {
				t.Errorf("filter of default: %+v", f)
			}
		case "any":
			if !f.AllQueues {
				t.Errorf("filter of any: %+v", f)
			}
		}
	}
	if !h.held(GatePoolCap) {
		t.Error("pool-cap not held with the pool any at its cap")
	}
}

// TestQuotaRelease: a StartReleasedQuota result closes the gate quota
// (Spec 4.9.2, Spec 4.9.6): the release counts as released, and while the
// status of the ResourceQuota has no room for the class of the pool, the
// pool claims nothing.
func TestQuotaRelease(t *testing.T) {
	h := newHarness(t, nil)
	h.cluster.quota = quotaWithFree(t, 0)
	h.starter.results = []StartResult{StartReleasedQuota}
	h.q.add("t1", 1, "main")
	h.q.add("t1", 1, "main")
	h.pass()
	if h.d.quota.Open() {
		t.Fatal("the gate quota is open after a quota release")
	}
	if got := h.dispatched("default", resultReleased); got != 1 {
		t.Errorf("dispatch_total{released} = %v", got)
	}
	if got := h.q.activeCount(); got != 0 {
		t.Errorf("active = %d after the release, want 0", got)
	}
	if !h.held(GateQuota) {
		t.Error("quota not held")
	}
	// The released claim gave its start back: 2 starts remain.
	if !h.d.rate.allow("t1") {
		t.Error("the release used up a start")
	}
	// No room: no claim, also after 30 s.
	h.clock.Advance(QuotaHoldAfterRefusal)
	h.pass()
	if got := h.q.activeCount(); got != 0 {
		t.Errorf("no room: active = %d", got)
	}
	// Room for one Pod of class m after 30 s: the gate opens, and the quota
	// acts again only at the create (Spec 4.9.5).
	h.cluster.quota = quotaWithFree(t, 1)
	h.pass()
	if !h.d.quota.Open() || h.q.activeCount() != 2 {
		t.Errorf("room: open %v, active %d", h.d.quota.Open(), h.q.activeCount())
	}
}

// TestQuotaPoolClass: while the gate is closed, a pool claims only if a Pod
// of its class fits hard - used (Spec 4.9.2): the class s pool claims and
// the class l pool waits.
func TestQuotaPoolClass(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		bigTenant(c)
		c.Pools = []config.Pool{
			{Name: "big", Queues: []string{config.QueueMain}, Class: "l", MaxConcurrentJobs: 6},
			{Name: "small", Queues: []string{config.QueueMain}, Class: "s", MaxConcurrentJobs: 6},
		}
	})
	h.d.quota.Refused()
	h.cluster.quota = quotaWithFree(t, 1) // room for one m: s fits, l does not
	h.q.add("t1", 1, "main")
	h.pass()
	if len(h.starter.calls) != 1 || h.starter.calls[0] != "small" {
		t.Errorf("starts = %v, want [small]", h.starter.calls)
	}
	if !h.held(GateQuota) {
		t.Error("quota not held for the pool big")
	}
}

// TestKubeAPIRelease: StartReleasedAPI counts for the gate kube-api; the
// third in a row closes it and the pass stops (Spec 4.9.2, Spec 4.9.6).
func TestKubeAPIRelease(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { bigTenant(c) })
	h.starter.results = []StartResult{StartReleasedAPI, StartReleasedAPI, StartReleasedAPI}
	for range 4 {
		h.q.add("t1", 1, "main")
	}
	h.pass()
	if h.d.KubeAPI().Open() {
		t.Fatal("gate kube-api open after 3 released-api results")
	}
	if got := h.dispatched("default", resultReleased); got != 3 {
		t.Errorf("released = %v, want 3", got)
	}
	if !h.held(GateKubeAPI) {
		t.Error("kube-api not held")
	}
	if got := len(h.starter.calls); got != 3 {
		t.Errorf("starts = %d, want 3: the closed gate stops the pass", got)
	}
}

// TestStartFailed: StartFailed counts as create-failed and has no gate
// effect (Spec 4.9.6).
func TestStartFailed(t *testing.T) {
	h := newHarness(t, nil)
	h.starter.results = []StartResult{StartFailed}
	h.q.add("t1", 1, "main")
	h.q.add("t1", 1, "main")
	h.pass()
	if got := h.dispatched("default", resultCreateFailed); got != 1 {
		t.Errorf("create-failed = %v", got)
	}
	if !h.d.quota.Open() || !h.d.KubeAPI().Open() {
		t.Error("StartFailed changed a gate")
	}
	if got := h.q.activeCount(); got != 1 {
		t.Errorf("active = %d, want 1 (the second entry started)", got)
	}
}

// TestStartEnded (Spec 10.4.5, Spec 5.1.5): a job that ended before a
// create (a mint failure, a cancel, a build step that failed) adds no
// sample of plumbline_dispatch_total besides claimed, so no create-failed
// for PlumblineJobPodCreateDenied, and has no gate effect.
func TestStartEnded(t *testing.T) {
	h := newHarness(t, nil)
	h.starter.results = []StartResult{StartEnded}
	h.q.add("t1", 1, "main")
	h.q.add("t1", 1, "main")
	h.pass()
	for _, r := range []string{resultCreateFailed, resultReleased} {
		if got := h.dispatched("default", r); got != 0 {
			t.Errorf("%s = %v, want 0", r, got)
		}
	}
	if !h.d.quota.Open() || !h.d.KubeAPI().Open() {
		t.Error("StartEnded changed a gate")
	}
	if got := h.q.activeCount(); got != 1 {
		t.Errorf("active = %d, want 1 (the second entry started)", got)
	}
}

// TestFenceLost: a claim whose fence fails stops the dispatch: Run returns
// queue.ErrNotLeader (Spec 4.9.5).
func TestFenceLost(t *testing.T) {
	h := newHarness(t, nil)
	h.q.add("t1", 1, "main")
	h.q.claimErr = queue.ErrNotLeader
	err := h.d.Run(context.Background(), testFence)
	if !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Run = %v, want ErrNotLeader", err)
	}
	// The same from the Starter.
	h = newHarness(t, nil)
	h.q.add("t1", 1, "main")
	h.starter.err = queue.ErrNotLeader
	if err := h.d.pass(context.Background(), testFence); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("pass = %v, want ErrNotLeader", err)
	}
}

// TestDatabaseDown: a failed count query or claim ends the pass without a
// claim; the loop goes on (Spec 4.9.6: PostgreSQL down, no claim).
func TestDatabaseDown(t *testing.T) {
	h := newHarness(t, nil)
	h.q.add("t1", 1, "main")
	h.q.countErr = errors.New("connection refused")
	h.pass()
	h.q.countErr = nil
	h.q.claimErr = errors.New("connection refused")
	h.pass()
	if h.q.activeCount() != 0 {
		t.Error("claim while the database is down")
	}
	h.q.claimErr = nil
	h.st.err = errors.New("connection refused")
	h.pass()
	if h.q.activeCount() != 0 || len(h.starter.calls) != 0 {
		t.Error("claim while the state read fails")
	}
}

// TestJobsActiveMetric: plumbline_jobs_active{pool,state} (Spec 10.4.5).
func TestJobsActiveMetric(t *testing.T) {
	h := newHarness(t, nil)
	h.st.state.Active = map[PoolState]int{{"default", model.JobRunning}: 2, {"old", model.JobFinishing}: 1}
	h.pass()
	if got := metricValue(t, h.m.JobsActive.WithLabelValues("default", "running")); got != 2 {
		t.Errorf("running = %v", got)
	}
	if got := metricValue(t, h.m.JobsActive.WithLabelValues("default", "claimed")); got != 0 {
		t.Errorf("claimed = %v", got)
	}
	if n := countSeries(h.m.JobsActive); n != 5 {
		t.Errorf("series = %d, want 4 states of default and 1 of old", n)
	}
	h.st.state.Active = map[PoolState]int{}
	h.pass()
	if n := countSeries(h.m.JobsActive); n != 4 {
		t.Errorf("series = %d after the old pool ended, want 4", n)
	}
}

// TestNew refuses missing inputs and an unknown class.
func TestNew(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := New(Options{Config: h.cfg}); err == nil {
		t.Error("New without inputs passed")
	}
	cfg := testConfig()
	cfg.Pools[0].Class = "xl"
	if _, err := New(Options{Config: cfg, Queue: h.q, State: h.st, Starter: h.starter, Images: h.images,
		Checksums: h.sums, Cluster: h.cluster}); err == nil {
		t.Error("New with an unknown class passed")
	}
	cfg = testConfig()
	cfg.Pools[0].Class = ""
	d, err := New(Options{Config: cfg, Queue: h.q, State: h.st, Starter: h.starter, Images: h.images,
		Checksums: h.sums, Cluster: h.cluster})
	if err != nil || d.pools[0].Class != "m" {
		t.Errorf("default class: %v, %v", err, d)
	}
}

// TestJobWaitMetrics: each claim observes the seconds from the enqueue to
// the claim in plumbline_job_wait_time and plumbline_job_wait_seconds{pool,
// queue_type} (Spec 10.4.5, EE-205).
func TestJobWaitMetrics(t *testing.T) {
	h := newHarness(t, nil)
	added := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	h.q.mu.Lock()
	h.q.pending = append(h.q.pending,
		&fakeJob{id: uuid.New(), tenant: "t1", org: 1, queue: "main", reason: string(model.ReasonScheduleHot), added: added, wait: 90 * time.Second},
		&fakeJob{id: uuid.New(), tenant: "t1", org: 2, queue: "main", reason: string(model.ReasonMainCommit), added: added, wait: 10 * time.Second})
	h.q.mu.Unlock()
	h.pass()
	if h.q.activeCount() != 2 {
		t.Fatalf("active = %d, want 2", h.q.activeCount())
	}
	var pb dto.Metric
	if err := h.m.JobWaitTime.Write(&pb); err != nil {
		t.Fatal(err)
	}
	if pb.Summary.GetSampleCount() != 2 || pb.Summary.GetSampleSum() != 100 {
		t.Errorf("summary count %d sum %v, want 2 and 100", pb.Summary.GetSampleCount(), pb.Summary.GetSampleSum())
	}
	for qt, want := range map[string]float64{"schedule-hot": 90, "requested": 10} {
		var hb dto.Metric
		if err := h.m.JobWaitSeconds.WithLabelValues("default", qt).(prometheus.Metric).Write(&hb); err != nil {
			t.Fatal(err)
		}
		if hb.Histogram.GetSampleCount() != 1 || hb.Histogram.GetSampleSum() != want {
			t.Errorf("histogram %s: count %d sum %v, want 1 and %v", qt, hb.Histogram.GetSampleCount(), hb.Histogram.GetSampleSum(), want)
		}
	}
}

// TestColdGateOnlyKVPools: the cold-L1 rule applies only in the passes of
// pools whose effective depot.kv is not off (Spec 6.7 "The rule has these
// details", design choice M2 Q-4): a pool without depot-kv does not wait.
// With depot.kv.enabled false no pool has depot-kv, so the cold state holds
// nothing.
func TestColdGateOnlyKVPools(t *testing.T) {
	cases := []struct {
		name          string
		kvEnabled     bool
		wantKV, wantN int
		wantHeld      bool
	}{
		{"depot-kv on", true, 1, 2, true},
		{"depot.kv.enabled false", false, 2, 2, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(c *config.Config) {
				c.Tenants[0].MaxConcurrentJobs = 4
				c.Limits.TenantStartsPerMinute = 10
				c.Depot.KV.Enabled = tc.kvEnabled
				c.Pools = []config.Pool{
					{Name: "kv", Queues: []string{config.QueueMain}, Class: "m", MaxConcurrentJobs: 6, Depot: config.PoolDepot{KV: "rw", HTTP: true, State: true}},
					{Name: "nokv", Queues: []string{"other"}, Class: "m", MaxConcurrentJobs: 6, Depot: config.PoolDepot{KV: "off"}},
				}
			})
			h.depot.cold["t1"] = true
			for range 2 {
				h.q.add("t1", 1, "main")
				h.q.add("t1", 1, "other")
			}
			h.pass()
			byPool := map[string]int{}
			for _, j := range h.q.active {
				byPool[j.pool]++
			}
			if byPool["kv"] != tc.wantKV || byPool["nokv"] != tc.wantN {
				t.Errorf("active by pool %v, want kv %d and nokv %d", byPool, tc.wantKV, tc.wantN)
			}
			if got := h.held(GateDepotKVCold); got != tc.wantHeld {
				t.Errorf("depot-kv-cold held = %v, want %v", got, tc.wantHeld)
			}
		})
	}
}

// TestDepotHTTPGateHoldsAllPools: with depot.http.enabled the gate
// depot-http holds all pools, also a pool with depot.http: false
// (FR-DEPOT-012, Spec 6.7 gate table, KT-06; M2 Q-22 (a), plan C-2/C-6).
func TestDepotHTTPGateHoldsAllPools(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.Pools = []config.Pool{
			{Name: "nodepot", Queues: []string{config.QueueMain}, Class: "m", MaxConcurrentJobs: 6, Depot: config.PoolDepot{KV: "off"}},
		}
	})
	h.depot.httpDown = true
	h.q.add("t1", 1, "main")
	h.pass()
	if got := h.q.activeCount(); got != 0 {
		t.Errorf("active = %d with depot-http down, want 0", got)
	}
	if !h.held(GateDepotHTTP) {
		t.Error("depot-http not held for a pool with depot.http: false")
	}
}

// fakeGovernor records the refresh calls and the claims that came before.
// waiting is the result of Waiting.
type fakeGovernor struct {
	q       *fakeQueue
	calls   [][]int64
	waiting []int64
	// claimsBefore is the number of claims before each call.
	claimsBefore []int
}

func (g *fakeGovernor) Waiting() []int64 { return g.waiting }

func (g *fakeGovernor) RefreshStale(_ context.Context, orgs []int64) {
	g.q.mu.Lock()
	defer g.q.mu.Unlock()
	g.calls = append(g.calls, orgs)
	g.claimsBefore = append(g.claimsBefore, len(g.q.filters))
}

type fakeStale struct {
	orgs  []int64
	err   error
	calls int
	skip  [][]int64
}

func (f *fakeStale) StaleOrgs(_ context.Context, skip []int64) ([]int64, error) {
	f.calls++
	f.skip = append(f.skip, skip)
	return f.orgs, f.err
}

// TestRefreshStaleBeforeClaim: before the claims of a pass, the dispatcher
// gives the governor the organizations with a due entry and a stale
// snapshot, at most MaxStaleOrgs (Spec 6.7 "At dispatch", FR-GOV-003; M2
// Q-46, Q-56). A failed read does not block the claim (Spec 6.9). No
// refresh runs while a gate of the scope all holds or the cluster cap is
// full, and none without a governor (monitoringEnabled false).
func TestRefreshStaleBeforeClaim(t *testing.T) {
	many := make([]int64, MaxStaleOrgs+3)
	for i := range many {
		many[i] = int64(i + 1)
	}
	cases := []struct {
		name      string
		orgs      []int64
		err       error
		close     func(h *harness)
		wantCalls int
		wantOrgs  int
		wantClaim bool
	}{
		{"stale orgs", []int64{1, 2}, nil, nil, 1, 2, true},
		{"no stale org", nil, nil, nil, 0, 0, true},
		{"more than the maximum", many, nil, nil, 1, MaxStaleOrgs, true},
		{"read fails", nil, errors.New("read failed"), nil, 0, 0, true},
		{"depot-http closed", []int64{1}, nil, func(h *harness) { h.depot.httpDown = true }, 0, 0, false},
		{"cluster cap full", []int64{1}, nil, func(h *harness) { h.cluster.schedulable = 0 }, 0, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			gov := &fakeGovernor{q: h.q}
			stale := &fakeStale{orgs: tc.orgs, err: tc.err}
			h.d.governor, h.d.stale = gov, stale
			if tc.close != nil {
				tc.close(h)
			}
			h.q.add("t1", 1, "main")
			h.pass()
			if len(gov.calls) != tc.wantCalls {
				t.Fatalf("RefreshStale calls %d, want %d", len(gov.calls), tc.wantCalls)
			}
			if tc.wantCalls > 0 {
				if len(gov.calls[0]) != tc.wantOrgs {
					t.Errorf("RefreshStale got %d orgs, want %d", len(gov.calls[0]), tc.wantOrgs)
				}
				if gov.claimsBefore[0] != 0 {
					t.Errorf("RefreshStale ran after %d claims, want before the first", gov.claimsBefore[0])
				}
			}
			if got := h.q.activeCount() == 1; got != tc.wantClaim {
				t.Errorf("claimed = %v, want %v", got, tc.wantClaim)
			}
		})
	}

	// Spec 6.7 "At dispatch" with "After a failed call": the read of the
	// stale organizations leaves out those whose call waits after a failed
	// call, so they do not take the slots of the others.
	h := newHarness(t, nil)
	gov := &fakeGovernor{q: h.q, waiting: []int64{4, 9}}
	stale := &fakeStale{orgs: []int64{1}}
	h.d.governor, h.d.stale = gov, stale
	h.q.add("t1", 1, "main")
	h.pass()
	if len(stale.skip) != 1 || !slices.Equal(stale.skip[0], []int64{4, 9}) {
		t.Errorf("StaleOrgs skip %v, want [[4 9]] (the waiting organizations)", stale.skip)
	}

	h = newHarness(t, nil)
	h.q.add("t1", 1, "main")
	h.pass() // no governor: no refresh, the claim runs
	if h.q.activeCount() != 1 {
		t.Error("without a governor the claim did not run")
	}
	if _, err := New(Options{Config: h.cfg, Queue: h.q, State: h.st, Starter: h.starter, Images: h.images,
		Checksums: h.sums, Cluster: h.cluster, Governor: &fakeGovernor{q: h.q}}); err == nil {
		t.Error("New with a Governor without StaleOrgs: no error")
	}
}

// TestColdGateCountsOnlyKVJobs: for a cold domain the dispatcher allows one
// active job (Spec 6.7 cold-L1 step 3), and the gate applies only in the
// passes of pools whose effective depot.kv is not off: "A pool without
// depot-kv does not wait" (Spec 6.7 "The rule has these details", Spec 4.9.2,
// M2 Q-4 (b)). A job of a pool without depot-kv that is already active does
// not count, so a cold tenant still gets one job of a pool with depot-kv. A
// job of a pool with depot-kv that is already active counts.
func TestColdGateCountsOnlyKVJobs(t *testing.T) {
	cases := []struct {
		name       string
		firstQueue string // the queue of the job that is active before the cold mark
		wantKV     int    // active jobs of the pool kv after the cold pass
	}{
		{"active job of a pool without depot-kv", "other", 1},
		{"active job of a pool with depot-kv", config.QueueMain, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(c *config.Config) {
				c.Tenants[0].MaxConcurrentJobs = 4
				c.Limits.TenantStartsPerMinute = 10
				c.Pools = []config.Pool{
					{Name: "kv", Queues: []string{config.QueueMain}, Class: "m", MaxConcurrentJobs: 6, Depot: config.PoolDepot{KV: "rw", HTTP: true, State: true}},
					{Name: "nokv", Queues: []string{"other"}, Class: "m", MaxConcurrentJobs: 6, Depot: config.PoolDepot{KV: "off"}},
				}
			})
			h.q.add("t1", 1, tc.firstQueue)
			h.pass()
			if got := h.q.activeCount(); got != 1 {
				t.Fatalf("warm pass: active = %d, want 1", got)
			}
			h.depot.cold["t1"] = true
			h.clock.Advance(time.Minute)
			h.q.add("t1", 1, config.QueueMain)
			h.q.add("t1", 1, config.QueueMain)
			h.pass()
			byPool := map[string]int{}
			for _, j := range h.q.active {
				byPool[j.pool]++
			}
			if byPool["kv"] != tc.wantKV {
				t.Errorf("active by pool %v, want kv %d", byPool, tc.wantKV)
			}
			if !h.held(GateDepotKVCold) {
				t.Error("depot-kv-cold not held")
			}
		})
	}
}

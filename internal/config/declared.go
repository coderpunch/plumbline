package config

import (
	"sort"
	"strings"
)

// DeclaredQueue is one queue of the `queues` section in the form that the
// reconcile of Spec 9.6 writes: worker_queue with declared = true.
type DeclaredQueue struct {
	Name        string
	Description string
	Locked      bool
}

// AssignmentKind is the kind of a queue assignment (Spec 9.6).
type AssignmentKind string

// The assignment kinds of Spec 9.6 (EE-127 to EE-130).
const (
	AssignmentOrg  AssignmentKind = "org"
	AssignmentRepo AssignmentKind = "repo"
)

// DeclaredAssignment is one entry of `assignments` in the form that the
// reconcile of Spec 9.6 writes: queue_assignment with declared = true.
type DeclaredAssignment struct {
	Kind AssignmentKind
	// Target is the organization, or <org>/<repo> for a repository, in
	// lower case: the column queue_assignment.target has
	// CHECK (target = lower(target)) (Spec 3.2.5).
	Target string
	Queue  string
}

// Declared is the parsed form of the declared objects of the file
// (Spec 9.6) for the database writer of the controller leader. The order
// is stable: queues in file order, then assignments by kind and target.
type Declared struct {
	Queues      []DeclaredQueue
	Assignments []DeclaredAssignment
}

// Declared returns the declared queues and assignments (Spec 9.6). The
// queue main is implicit and never in the list.
func (c *Config) Declared() Declared {
	var d Declared
	for _, q := range c.Queues {
		d.Queues = append(d.Queues, DeclaredQueue{Name: q.Name, Description: q.Description, Locked: q.Locked})
	}
	d.Assignments = append(d.Assignments, declaredAssignments(AssignmentOrg, c.Assignments.Orgs)...)
	d.Assignments = append(d.Assignments, declaredAssignments(AssignmentRepo, c.Assignments.Repos)...)
	return d
}

// declaredAssignments returns the assignments of one kind, sorted by the
// lower-case target (Spec 3.2.5 CHECK (target = lower(target))). CHK-19
// refuses two keys that differ only in case.
func declaredAssignments(kind AssignmentKind, m map[string]string) []DeclaredAssignment {
	out := make([]DeclaredAssignment, 0, len(m))
	for k, q := range m {
		out = append(out, DeclaredAssignment{Kind: kind, Target: strings.ToLower(k), Queue: q})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Target < out[j].Target })
	return out
}

// ExecPoolQueues returns the queues that an exec pool serves. An assignment
// through the API to such a queue gets 409 exec-pool-queue (Spec 9.6,
// TM-23). CHK-10 makes sure that these are declared queues.
func (c *Config) ExecPoolQueues() []string {
	set := map[string]bool{}
	for _, p := range c.Pools {
		if p.IsExecPool() {
			for _, q := range p.Queues {
				set[q] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for q := range set {
		out = append(out, q)
	}
	sort.Strings(out)
	return out
}

// PoolServes reports whether the pool claims jobs of the effective queue
// (Spec 9.6: all matches each queue).
func (p Pool) PoolServes(queue string) bool {
	for _, q := range p.Queues {
		if q == QueueAll || q == queue {
			return true
		}
	}
	return false
}

// EffectiveDepot returns the depot switches of the pool after the global
// switches: depot.kv.enabled, depot.http.enabled and depot.state.enabled
// false turn that part off for all pools (Spec 9.2). An exec pool keeps its
// own kv value, which CHK-10 limits to ro or off.
func (c *Config) EffectiveDepot(p Pool) PoolDepot {
	d := p.Depot
	if !c.Depot.KV.Enabled {
		d.KV = "off"
	}
	if !c.Depot.HTTP.Enabled {
		d.HTTP = false
	}
	if !c.Depot.State.Enabled {
		d.State = false
	}
	if !c.Depot.MergeConfidence.Enabled {
		d.MergeConfidence = false
	}
	return d
}

// TenantForOrg returns the tenant of an organization, or nil. An
// organization is in one tenant only (CHK-07).
func (c *Config) TenantForOrg(org string) *Tenant {
	for i := range c.Tenants {
		for _, o := range c.Tenants[i].Orgs {
			if strings.EqualFold(o, org) {
				return &c.Tenants[i]
			}
		}
	}
	return nil
}

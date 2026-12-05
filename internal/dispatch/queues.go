package dispatch

import (
	"fmt"
	"slices"
	"sort"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/queue"
)

// poolFilter returns the queue part of the claim filter of pool p
// (Spec 4.8.5, Spec 4.9.5): the queue list of the pool, or the flag all.
// The claim resolves the effective queue of each entry at the claim, not at
// the enqueue: repository assignment, then organization assignment, then
// main (EE-051, U-24). The dispatcher claims for a pool only entries whose
// effective queue the pool lists (EE-056).
func poolFilter(p config.Pool) queue.ClaimFilter {
	// Design choice: M3 Q-57: the claim records the dry-run mode of the pool.
	f := queue.ClaimFilter{Pool: p.Name, DryRun: p.DryRun == "full"}
	for _, q := range p.Queues {
		if q == config.QueueAll {
			f.AllQueues = true
			continue
		}
		if !slices.Contains(f.Queues, q) {
			f.Queues = append(f.Queues, q)
		}
	}
	return f
}

// QueueWarnings returns the start warnings of Spec 4.8.5 and Spec 4.8.6:
//
//   - a pool with all and a pool with a named queue both exist (no strict
//     queue isolation, Spec 4.8.5);
//   - a declared queue that no pool lists (Spec 4.8.6);
//   - a declared assignment to a queue that no pool lists (Spec 4.8.6).
//
// The jobs of a queue without a pool stay in the queue, as in EE (EE-057).
// The controller leader logs each warning at its start.
func QueueWarnings(cfg *config.Config) []string {
	var out []string
	allPool, namedPool := "", ""
	for _, p := range cfg.Pools {
		for _, q := range p.Queues {
			if q == config.QueueAll && allPool == "" {
				allPool = p.Name
			} else if q != config.QueueAll && namedPool == "" {
				namedPool = p.Name
			}
		}
	}
	if allPool != "" && namedPool != "" {
		out = append(out, fmt.Sprintf("pool %q lists all and pool %q lists a named queue: the pools overlap, so the queues are not strictly isolated", allPool, namedPool))
	}
	served := func(queue string) bool {
		for _, p := range cfg.Pools {
			if p.PoolServes(queue) {
				return true
			}
		}
		return false
	}
	for _, q := range cfg.Queues {
		if !served(q.Name) {
			out = append(out, fmt.Sprintf("declared queue %q has no pool: its jobs stay in the queue", q.Name))
		}
	}
	for _, a := range cfg.Declared().Assignments {
		if !served(a.Queue) {
			out = append(out, fmt.Sprintf("%s assignment %q names queue %q, which no pool lists: its jobs stay in the queue", a.Kind, a.Target, a.Queue))
		}
	}
	return out
}

// classesInUse returns the size classes of the pools (Spec 4.9.2: "a Pod of
// each size class in use").
//
// Design choice: the classes in use are the classes of the pools. A larger
// class of a repository rule can still get a refusal, which closes the gate
// again (Spec 4.9.2).
func classesInUse(pools []config.Pool) []string {
	set := map[string]bool{}
	for _, p := range pools {
		set[p.Class] = true
	}
	out := make([]string, 0, len(set))
	for c := range set {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

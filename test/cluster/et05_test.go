//go:build cluster

package cluster

import (
	"fmt"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// round is one ET-05 load: one job for each repository, sampled until each
// job ended.
type round struct {
	name       string
	clusterCap int       // min(clusterMaxJobs, ready Kata nodes x perNodeMaxJobs) (Spec 5.12.2)
	perNode    int       // perNodeMaxJobs
	kata       []string  // each Kata node, also a cordoned one
	cordoned   string    // "" in the first round
	cordonedAt time.Time // the time of the cordon
}

// run enqueues the jobs and samples the job Pods each 2 s. It returns the
// largest count of scheduled job Pods. Each breach of a cap is an error.
func (r round) run(t *testing.T, a api, k kube, repos []string) int {
	t.Helper()
	ids := make([]string, 0, len(repos))
	for _, repo := range repos {
		id := a.enqueue(t, repo)
		a.cancelAtEnd(t, id)
		ids = append(ids, id)
	}
	seen := map[string]bool{}
	fail := func(format string, args ...any) {
		if msg := fmt.Sprintf(format, args...); !seen[msg] {
			seen[msg] = true
			t.Errorf("%s: %s", r.name, msg)
		}
	}
	peak := 0
	open := slices.Clone(ids)
	err := waitFor(60*time.Minute, 2*time.Second, func() (bool, error) {
		total, scheduled, perNode := 0, 0, map[string]int{}
		for _, p := range k.pods(t, jobNS, "plumbline.h3x.cat/kind=job") {
			// A Pod in deletion belongs to an ended job: its claim is free.
			if p.DeletionTimestamp != nil || (p.Status.Phase != corev1.PodPending && p.Status.Phase != corev1.PodRunning) {
				continue
			}
			total++
			if p.Spec.NodeName == "" {
				continue
			}
			scheduled++
			perNode[p.Spec.NodeName]++
			if !slices.Contains(r.kata, p.Spec.NodeName) {
				fail("job Pod %s runs on %s, which is not a Kata node", p.Name, p.Spec.NodeName)
			}
			if r.cordoned != "" && p.Spec.NodeName == r.cordoned && p.CreationTimestamp.After(r.cordonedAt) {
				fail("job Pod %s started on the cordoned node %s", p.Name, r.cordoned)
			}
		}
		for n, c := range perNode {
			if c > r.perNode {
				fail("%d job Pods on node %s, cap %d", c, n, r.perNode)
			}
		}
		if total > r.clusterCap {
			fail("%d active job Pods, cluster cap %d", total, r.clusterCap)
		}
		peak = max(peak, scheduled)
		open = slices.DeleteFunc(open, func(id string) bool {
			d := a.job(t, id)
			if d.State != "finished" {
				return false
			}
			// Spec 5.12.2: with nodeTaintsPolicy Honor, no Pod waits for a
			// node until maxPending.
			if d.outcome() == "infra-failure" {
				fail("job %s ended with infra-failure", id)
			}
			return true
		})
		return len(open) == 0, nil
	})
	if err != nil {
		t.Fatalf("%s: %d jobs did not end: %v", r.name, len(open), err)
	}
	t.Logf("%s: peak of %d scheduled job Pods, cluster cap %d", r.name, peak, r.clusterCap)
	return peak
}

// TestET05PlacementAndCaps starts 8 jobs on the Kata nodes (ET-05, Spec
// 5.12.1, Spec 5.12.2). At most perNodeMaxJobs (2) run on each node, and at
// most min(clusterMaxJobs, ready Kata nodes x 2) run in the cluster. Then it
// cordons one Kata node and starts 8 jobs again: no job starts on that node,
// and the cluster cap drops to 4 on three Kata nodes. The controller must run
// on arm64 nodes without Kata.
func TestET05PlacementAndCaps(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	repos := sandboxRepos(t, 8)[:8]
	_, cfg := k.deployedConfig(t, systemNS)

	t.Run("controller on arm64", func(t *testing.T) {
		pods := k.pods(t, systemNS, "app.kubernetes.io/name=plumbline-controller")
		if len(pods) == 0 {
			t.Fatal("no controller Pod in plumbline-system")
		}
		for _, p := range pods {
			if p.Spec.NodeName == "" {
				t.Errorf("controller Pod %s is not scheduled", p.Name)
				continue
			}
			n := k.node(t, p.Spec.NodeName)
			if n.Labels["kubernetes.io/arch"] != "arm64" || n.Labels[kataLabel] == "true" {
				t.Errorf("controller Pod %s runs on %s (arch %q, Kata %q), want an arm64 node without Kata",
					p.Name, n.Name, n.Labels["kubernetes.io/arch"], n.Labels[kataLabel])
			}
		}
	})

	nodes := k.readyKataNodes(t)
	if len(nodes) < 2 {
		t.Fatalf("ET-05 needs at least 2 ready Kata nodes, found %v", nodes)
	}
	perNode, clusterMax := cfg.Limits.PerNodeMaxJobs, cfg.Limits.ClusterMaxJobs
	// The peak must pass the cap of one node, else the test does not show the
	// spread. README.md gives the caps of the sandbox tenant that allow it.
	minPeak := perNode + 1

	first := round{name: "all nodes", clusterCap: min(clusterMax, len(nodes)*perNode), perNode: perNode, kata: nodes}
	if peak := first.run(t, a, k, repos); peak < minPeak {
		t.Errorf("all nodes: peak %d < %d: the tenant cap, the pool cap or the start rate held the jobs below the cap of one node (README.md)", peak, minPeak)
	}

	cordon := getenvDefault(envCordonNode, nodes[len(nodes)-1])
	if !slices.Contains(nodes, cordon) {
		t.Fatalf("%s=%s is not a ready Kata node %v", envCordonNode, cordon, nodes)
	}
	k.must(t, "cordon", cordon)
	t.Cleanup(func() {
		if _, err := k.run(nil, "uncordon", cordon); err != nil {
			t.Errorf("uncordon %s: %v", cordon, err)
		}
	})
	second := round{name: "one node cordoned", clusterCap: min(clusterMax, (len(nodes)-1)*perNode), perNode: perNode,
		kata: nodes, cordoned: cordon, cordonedAt: time.Now()}
	if peak := second.run(t, a, k, repos); peak < minPeak {
		t.Errorf("one node cordoned: peak %d < %d (README.md)", peak, minPeak)
	}
}

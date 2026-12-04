//go:build cluster

package cluster

import (
	"encoding/json"
	"testing"
)

// mt10FreeMemory is the query of Spec 5.12.4: the allocatable memory of each
// Kata node minus the memory requests of its containers.
const mt10FreeMemory = `max by (node) (kube_node_status_allocatable{resource="memory", node=~"h3xsrv0[1-3]"})
- sum by (node) (kube_pod_container_resource_requests{resource="memory", node=~"h3xsrv0[1-3]"})`

// mt10Overhead is the Pod overhead of the Pods on each Kata node. The
// container series do not contain it (the inference of Spec 5.12.4).
const mt10Overhead = `sum by (node) (kube_pod_overhead_memory_bytes
  * on (namespace, pod) group_left (node) max by (namespace, pod, node) (kube_pod_info{node=~"h3xsrv0[1-3]"}))`

// TestMT10KataNodeCapacity records the free memory and disk of each Kata node
// before the pilot (MT-10, NFR-SCALE-004). It runs the query of Spec 5.12.4,
// subtracts the Pod overhead, and reads the available memory and root file
// system of each node from the kubelet summary. MT-10 is a measurement: the
// test fails only if a value of a ready Kata node is absent. The owner
// copies the logged table into the pilot record (README.md).
func TestMT10KataNodeCapacity(t *testing.T) {
	k := newKube(t)
	prom := need(t, envPromURL)[envPromURL]

	free := map[string]float64{}
	for _, s := range promQuery(t, prom, mt10FreeMemory) {
		free[s.Metric["node"]] = s.Value
	}
	overhead := map[string]float64{}
	for _, s := range promQuery(t, prom, mt10Overhead) {
		overhead[s.Metric["node"]] = s.Value
	}
	if len(overhead) == 0 {
		t.Log("kube_pod_overhead_memory_bytes has no series: the free memory below does not subtract the Pod overhead")
	}

	const gib = 1 << 30
	t.Logf("%-10s %22s %18s %24s %20s", "node", "free requests (GiB)", "overhead (GiB)", "kubelet memory free (GiB)", "root fs free (GiB)")
	for _, n := range k.readyKataNodes(t) {
		f, ok := free[n]
		if !ok {
			t.Errorf("node %s: the query of Spec 5.12.4 gives no value", n)
		}
		var sum struct {
			Node struct {
				Memory struct {
					AvailableBytes *float64 `json:"availableBytes"`
				} `json:"memory"`
				Fs struct {
					AvailableBytes *float64 `json:"availableBytes"`
				} `json:"fs"`
			} `json:"node"`
		}
		out := k.must(t, "get", "--raw", "/api/v1/nodes/"+n+"/proxy/stats/summary")
		if err := json.Unmarshal([]byte(out), &sum); err != nil {
			t.Fatalf("kubelet summary of %s: %v", n, err)
		}
		if sum.Node.Memory.AvailableBytes == nil || sum.Node.Fs.AvailableBytes == nil {
			t.Errorf("node %s: the kubelet summary has no available memory or root file system", n)
			continue
		}
		t.Logf("%-10s %22.2f %18.2f %24.2f %20.2f", n, (f-overhead[n])/gib, overhead[n]/gib,
			*sum.Node.Memory.AvailableBytes/gib, *sum.Node.Fs.AvailableBytes/gib)
	}
}

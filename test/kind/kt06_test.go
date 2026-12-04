//go:build kind

package kind

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// depotNS is the namespace of depot-kv and depot-http: the release
// plumbline with the api role (deploy/apps-values.yaml), the namespace of the
// default depot addresses (Spec 9.2).
const depotNS = "plumbline"

// counter reads one series of the leader metrics; a missing series is 0.
func counter(t *testing.T, series string) float64 {
	t.Helper()
	v, _ := metricValue(controllerMetrics(t), series)
	return v
}

// waitCounterAbove waits until the series of the leader is above min.
func waitCounterAbove(t *testing.T, series string, min float64, d time.Duration) {
	t.Helper()
	var last float64
	if err := waitFor(d, func() (bool, error) {
		last = counter(t, series)
		return last > min, nil
	}); err != nil {
		t.Fatalf("metric %s = %v, want above %v: %v", series, last, min, err)
	}
}

// depotKVPod returns the running depot-kv Pod.
func depotKVPod(t *testing.T) corev1.Pod {
	t.Helper()
	var pod corev1.Pod
	if err := waitFor(3*time.Minute, func() (bool, error) {
		out, err := kubectl(t, nil, "-n", depotNS, "get", "pods", "-l", "app.kubernetes.io/name=depot-kv", "-o", "json")
		if err != nil {
			return false, nil
		}
		var l corev1.PodList
		if err := json.Unmarshal([]byte(out), &l); err != nil {
			return false, err
		}
		for _, p := range l.Items {
			if p.DeletionTimestamp == nil && podReady(p) {
				pod = p
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		t.Fatalf("no ready depot-kv Pod: %v", err)
	}
	return pod
}

func podReady(p corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// TestKT06DepotHTTPGate is the depot-http half of KT-06 (Spec 13.2,
// Spec 6.7 "Dispatch gates of the depot", FR-DEPOT-012, ADR-027): with no
// replica of depot-http, every replica of the expected set fails 3 checks,
// the gate depot-http closes and holds all pools, also the pool default
// with depot.http false (M2 Q-22); with the replicas back, the job starts.
func TestKT06DepotHTTPGate(t *testing.T) {
	waitMetric(t, `plumbline_dispatch_held{gate="depot-http"}`, 0, 3*time.Minute)
	mustKubectl(t, "-n", depotNS, "scale", "statefulset/depot-http", "--replicas=0")
	restored := false
	restore := func() {
		mustKubectl(t, "-n", depotNS, "scale", "statefulset/depot-http", "--replicas=2")
		mustKubectl(t, "-n", depotNS, "rollout", "status", "statefulset/depot-http", "--timeout=180s")
		restored = true
	}
	t.Cleanup(func() {
		if !restored {
			restore()
		}
	})
	mustKubectl(t, "-n", depotNS, "wait", "--for=delete", "pod/depot-http-0", "pod/depot-http-1", "--timeout=120s")
	// 3 failed checks of each replica, each 10 s (Spec 6.7).
	waitMetric(t, `plumbline_dispatch_held{gate="depot-http"}`, 1, 2*time.Minute)

	id := enqueue(t, "kt/exit-0")
	t.Cleanup(func() { cancelAll([]string{id}) })
	until := time.Now().Add(30 * time.Second)
	for time.Now().Before(until) {
		if s := jobState(id); s != "pending" {
			t.Fatalf("job of the pool default while no depot-http replica is ready: state %s, want pending (gate depot-http)", s)
		}
		time.Sleep(2 * time.Second)
	}

	restore()
	// One replica passes one check: the gate opens (Spec 6.7).
	waitMetric(t, `plumbline_dispatch_held{gate="depot-http"}`, 0, 2*time.Minute)
	if h := waitHistory(t, id, 3*time.Minute); h.Outcome != "success" {
		t.Errorf("the held job after the gate opened: outcome %s, want success", h.Outcome)
	}
}

// TestKT06DepotKVRestart is the depot-kv half of KT-06 (Spec 13.2,
// Spec 6.3 "Per-job ACL user", Spec 6.7 cold-L1 rule, Spec 12.4.2;
// FR-GOV-006, NFR-DATA-004):
//   - the depot-kv Deployment of the chart runs with a read-only root file
//     system and the exec liveness check, and the check passes (no container
//     restart);
//   - a restart of depot-kv loses only cache data: the running job of the
//     pool depot keeps its row and its Pod and ends with success, and the
//     controller creates its Valkey user again (op recreate);
//   - after the restart (a new run_id) the domain kt-depot is cold: one
//     active job of the tenant until that first job ends.
func TestKT06DepotKVRestart(t *testing.T) {
	var dep appsv1.Deployment
	if err := json.Unmarshal([]byte(mustKubectl(t, "-n", depotNS, "get", "deployment", "depot-kv", "-o", "json")), &dep); err != nil {
		t.Fatal(err)
	}
	c := dep.Spec.Template.Spec.Containers[0]
	if c.SecurityContext == nil || c.SecurityContext.ReadOnlyRootFilesystem == nil || !*c.SecurityContext.ReadOnlyRootFilesystem {
		t.Errorf("depot-kv container %s: readOnlyRootFilesystem is not true (Spec 12.4.2)", c.Name)
	}
	if c.LivenessProbe == nil || c.LivenessProbe.Exec == nil {
		t.Errorf("depot-kv container %s: no exec liveness check (Spec 12.4.2)", c.Name)
	}
	old := depotKVPod(t)

	// A job of the pool depot runs with a Valkey user.
	first := enqueue(t, "kt-depot/kv-sleep-1")
	t.Cleanup(func() { cancelAll([]string{first}) })
	pod := waitRunning(t, first, 3*time.Minute)
	if sec := getSecret(t, "plumbline-job-"+first); sec == nil || !strings.Contains(string(sec.Data["env"]), "RENOVATE_REDIS_URL=") {
		t.Fatalf("the job of the pool depot has no RENOVATE_REDIS_URL in its Secret (Spec 6.3)")
	}
	restarts := counter(t, "plumbline_depot_kv_restarts_total")
	recreates := counter(t, `plumbline_depot_kv_acl_operations_total{op="recreate",result="ok"}`)

	mustKubectl(t, "-n", depotNS, "delete", "pod", old.Name, "--wait=false")
	waitCounterAbove(t, "plumbline_depot_kv_restarts_total", restarts, 3*time.Minute)
	// Spec 6.3: Valkey keeps no ACL change; the controller creates the user
	// of each active job again from its Secret.
	waitCounterAbove(t, `plumbline_depot_kv_acl_operations_total{op="recreate",result="ok"}`, recreates, 2*time.Minute)
	if p := getPod(t, "plumbline-job-"+first); p != nil && p.UID != pod.UID {
		t.Errorf("the job Pod of %s changed after the depot-kv restart", first)
	}
	if h := waitHistory(t, first, 3*time.Minute); h.Outcome != "success" || h.Attempts != 1 {
		t.Errorf("the job across the depot-kv restart: outcome %s attempts %d, want success 1", h.Outcome, h.Attempts)
	}

	// Cold-L1 (Spec 6.7): the end of a job that started before the mark
	// does not warm the domain; of two new jobs one runs, the other waits.
	ids := []string{enqueue(t, "kt-depot/kv-sleep-2"), enqueue(t, "kt-depot/kv-sleep-3")}
	t.Cleanup(func() { cancelAll(ids) })
	var runningID, waiting string
	if err := waitFor(3*time.Minute, func() (bool, error) {
		for i, id := range ids {
			if p := getPod(t, "plumbline-job-"+id); p != nil {
				runningID, waiting = id, ids[1-i]
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		t.Fatalf("no job of the cold domain started: %v", err)
	}
	waitMetric(t, `plumbline_dispatch_held{gate="depot-kv-cold"}`, 1, time.Minute)
	until := time.Now().Add(20 * time.Second)
	for time.Now().Before(until) && !strings.HasPrefix(jobState(runningID), "none") {
		if getPod(t, "plumbline-job-"+waiting) != nil {
			t.Fatalf("the second job of the cold domain kt-depot started while the first is active (Spec 6.7)")
		}
		time.Sleep(2 * time.Second)
	}
	if h := waitHistory(t, runningID, 3*time.Minute); h.Outcome != "success" {
		t.Errorf("the first job of the cold domain: outcome %s", h.Outcome)
	}
	// Step 4: the end of that first job makes the domain warm.
	if h := waitHistory(t, waiting, 4*time.Minute); h.Outcome != "success" {
		t.Errorf("the second job of the domain: outcome %s", h.Outcome)
	}

	// The exec liveness check of the new Pod passed: periodSeconds 60, and
	// more than 60 s have passed since the restart.
	now := depotKVPod(t)
	if now.UID == old.UID {
		t.Fatal("the depot-kv Pod did not change")
	}
	for _, cs := range now.Status.ContainerStatuses {
		if cs.RestartCount != 0 {
			t.Errorf("depot-kv container %s restarted %d times (liveness check, Spec 12.4.2)", cs.Name, cs.RestartCount)
		}
	}
}

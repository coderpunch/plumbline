//go:build kind

package kind

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The kind values of the caps (deploy/config.yaml.tmpl, Spec 5.12.2).
const (
	ktClusterMaxJobs = 5 // limits.clusterMaxJobs
	ktPerNodeMaxJobs = 2 // limits.perNodeMaxJobs
	ktStartsPerMin   = 6 // limits.tenantStartsPerMinute
	// holdTaint is the taint of TestKT02PendingPod. The dispatcher counts a
	// tainted node that is not cordoned as schedulable (Spec 5.12.2), so
	// the job Pod is created and stays Pending.
	holdTaint = "kt.plumbline.h3x.cat/hold=true:NoSchedule"
)

// --- Helpers of KT-02 ----------------------------------------------------------

// kataNodes returns the names of the nodes with the label of a Kata node.
func kataNodes(t *testing.T) []string {
	t.Helper()
	out := mustKubectl(t, "get", "nodes", "-l", "h3xinfra.io/kata-ci=true", "-o", "jsonpath={.items[*].metadata.name}")
	nodes := strings.Fields(out)
	slices.Sort(nodes)
	if len(nodes) != 3 {
		t.Fatalf("Kata nodes %v, want 3 (Spec 13.1.2; test/kind/cluster.yaml)", nodes)
	}
	return nodes
}

// podsWith returns the Pods of the job namespace with the label selector.
func podsWith(t *testing.T, selector string) []corev1.Pod {
	t.Helper()
	out := mustKubectl(t, "-n", jobNS, "get", "pods", "-l", selector, "-o", "json")
	var list corev1.PodList
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	return list.Items
}

func running(p corev1.Pod) bool {
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name == "renovate" && cs.State.Running != nil {
			return true
		}
	}
	return false
}

// prepareKT02 gives an idle dispatcher: no job row, no job Pod, three
// schedulable Kata nodes without the taint of this file.
func prepareKT02(t *testing.T) []string {
	t.Helper()
	nodes := kataNodes(t)
	for _, n := range nodes {
		_, _ = kubectl(t, nil, "uncordon", n)
		_, _ = kubectl(t, nil, "taint", "node", n, strings.TrimSuffix(holdTaint, "=true:NoSchedule")+"-")
	}
	if err := drain(); err != nil {
		t.Fatalf("the job table does not drain: %v", err)
	}
	if err := waitFor(3*time.Minute, func() (bool, error) {
		return len(podsWith(t, "plumbline.h3x.cat/kind=job")) == 0, nil
	}); err != nil {
		t.Fatalf("job Pods of an earlier test remain: %v", err)
	}
	waitMetric(t, `plumbline_kata_nodes{state="schedulable"}`, 3, time.Minute)
	return nodes
}

// cancelAll cancels the jobs that are still in the job table.
func cancelAll(ids []string) {
	for _, id := range ids {
		_, _, _ = apiCall(http.MethodPost, "/plumbline/v1/jobs/"+id+"/cancel", nil)
	}
}

// controllerMetrics reads /metrics of the leader through the API server
// proxy and returns the value of each series, keyed by the series text as
// written (name and labels).
func controllerMetrics(t *testing.T) map[string]float64 {
	t.Helper()
	pod, _ := leader(t)
	out, err := kubectl(t, nil, "get", "--raw", "/api/v1/namespaces/"+controllerNS+"/pods/"+pod+":9090/proxy/metrics")
	if err != nil {
		t.Fatalf("metrics of the leader %s: %v", pod, err)
	}
	m := map[string]float64{}
	for _, l := range strings.Split(out, "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		i := strings.LastIndexByte(l, ' ')
		if v, err := strconv.ParseFloat(l[i+1:], 64); err == nil {
			m[l[:i]] = v
		}
	}
	return m
}

// metricValue returns the value of a series given as name{label="value",...}
// with the labels in any order, and whether the series exists.
func metricValue(m map[string]float64, series string) (float64, bool) {
	want := seriesKey(series)
	for k, v := range m {
		if seriesKey(k) == want {
			return v, true
		}
	}
	return 0, false
}

func seriesKey(s string) string {
	name, labels, ok := strings.Cut(s, "{")
	if !ok {
		return s
	}
	parts := strings.Split(strings.TrimSuffix(labels, "}"), ",")
	slices.Sort(parts)
	return name + "{" + strings.Join(parts, ",") + "}"
}

func waitMetric(t *testing.T, series string, want float64, d time.Duration) {
	t.Helper()
	var last float64
	if err := waitFor(d, func() (bool, error) {
		v, ok := metricValue(controllerMetrics(t), series)
		last = v
		return ok && v == want, nil
	}); err != nil {
		t.Fatalf("metric %s = %v, want %v: %v", series, last, want, err)
	}
}

// queueList is GET /system/v1/jobs/queue (Spec 7.3.2, getJobQueue).
type queueJob struct {
	JobID         string  `json:"jobId"`
	Repository    string  `json:"repository"`
	QueueName     *string `json:"queueName"`
	PlumblinePool *string `json:"plumblinePool"`
}

func jobQueue(t *testing.T) (running, pending map[string]queueJob) {
	t.Helper()
	status, body, err := apiCall(http.MethodGet, "/system/v1/jobs/queue", nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET /system/v1/jobs/queue: %d %s %v", status, body, err)
	}
	var q struct {
		Running []queueJob `json:"running"`
		Pending []queueJob `json:"pending"`
	}
	if err := json.Unmarshal(body, &q); err != nil {
		t.Fatalf("job queue: %v", err)
	}
	running, pending = map[string]queueJob{}, map[string]queueJob{}
	for _, j := range q.Running {
		running[j.JobID] = j
	}
	for _, j := range q.Pending {
		pending[j.JobID] = j
	}
	return running, pending
}

// activeIDs splits ids by the state of the row: active and pending. A job
// without a row has ended.
func activeIDs(t *testing.T, ids []string) (active, pending []string) {
	t.Helper()
	for _, id := range ids {
		switch s := jobState(id); {
		case s == "pending":
			pending = append(pending, id)
		case s == "claimed", s == "starting", s == "running", s == "finishing":
			active = append(active, id)
		case strings.HasPrefix(s, "none: "):
		default:
			t.Errorf("job %s: state %s", id, s)
		}
	}
	return active, pending
}

// --- KT-02 -------------------------------------------------------------------

// TestKT02CapsAndQueue checks the cluster cap and the per-node cap (KT-02,
// Spec 5.12.2, Spec 4.9.3): with three ready Kata nodes the cap is
// min(clusterMaxJobs 5, 3 x 2) = 5, so of 6 long jobs 5 run and 1 stays
// pending; the topology spread puts at most 2 job Pods on each node. The
// pools whose check failed or ended with an error start nothing, and the
// pool default continues (gate config-check, Spec 4.9.2). The queue list
// shows the running and the pending jobs with their pool and queue (Spec
// 7.3.2). A cancel frees a slot, and the pending job then starts. The gate
// config-check of a pool whose check is pending or running, and the start of
// its job after passed, are in TestKT01ConfigCheckHoldGateAdopt.
func TestKT02CapsAndQueue(t *testing.T) {
	prepareKT02(t)
	repos := []string{"kt/sleep-1", "kt/sleep-2", "kt/sleep-3", "kt/sleep-4", "kt/sleep-5", "kt/sleep-6"}
	var ids []string
	for _, r := range repos {
		ids = append(ids, enqueue(t, r))
	}
	bad, errc := enqueue(t, "kt/check-failed"), enqueue(t, "kt/check-error")
	t.Cleanup(func() { cancelAll(append(ids, bad, errc)) })

	if err := waitFor(4*time.Minute, func() (bool, error) {
		n := 0
		for _, p := range podsWith(t, "plumbline.h3x.cat/kind=job") {
			if running(p) {
				n++
			}
		}
		return n == ktClusterMaxJobs, nil
	}); err != nil {
		t.Fatalf("%d job Pods do not run: %v", ktClusterMaxJobs, err)
	}
	// More passes of the dispatcher (poll 5 s): none may claim a 6th job.
	time.Sleep(12 * time.Second)

	active, pending := activeIDs(t, ids)
	if len(active) != ktClusterMaxJobs || len(pending) != 1 {
		t.Fatalf("active %d pending %d, want %d and 1 (cluster cap)", len(active), len(pending), ktClusterMaxJobs)
	}
	perNode := map[string]int{}
	pods := podsWith(t, "plumbline.h3x.cat/kind=job")
	for _, p := range pods {
		if !running(p) {
			t.Errorf("job Pod %s is not running (phase %s)", p.Name, p.Status.Phase)
		}
		perNode[p.Spec.NodeName]++
	}
	if len(pods) != ktClusterMaxJobs || len(perNode) != 3 {
		t.Errorf("%d job Pods on the nodes %v, want %d on 3 nodes", len(pods), perNode, ktClusterMaxJobs)
	}
	for n, c := range perNode {
		if c > ktPerNodeMaxJobs {
			t.Errorf("node %s has %d job Pods, more than the per-node cap %d", n, c, ktPerNodeMaxJobs)
		}
	}
	t.Logf("job Pods by node: %v", perNode)

	m := controllerMetrics(t)
	for series, want := range map[string]float64{
		`plumbline_job_capacity`:                       ktClusterMaxJobs,
		`plumbline_kata_nodes{state="ready"}`:          3,
		`plumbline_kata_nodes{state="schedulable"}`:    3,
		`plumbline_dispatch_held{gate="cluster-cap"}`:  1,
		`plumbline_dispatch_held{gate="config-check"}`: 1,
	} {
		if v, ok := metricValue(m, series); !ok || v != want {
			t.Errorf("metric %s = %v (present %v), want %v", series, v, ok, want)
		}
	}
	for _, id := range []string{bad, errc} {
		if s := jobState(id); s != "pending" {
			t.Errorf("job %s of a pool whose check is not passed: state %s, want pending", id, s)
		}
	}

	// The queue list (Spec 7.3.2): the running jobs with the queue at the
	// claim and the pool, the pending ones with the effective queue.
	run, pend := jobQueue(t)
	for _, id := range active {
		j, ok := run[id]
		if !ok || str(j.PlumblinePool) != "default" || str(j.QueueName) != "main" {
			t.Errorf("running list: job %s %+v (listed %v), want pool default, queue main", id, j, ok)
		}
	}
	for id, queue := range map[string]string{pending[0]: "main", bad: "kt-bad", errc: "kt-err"} {
		j, ok := pend[id]
		if !ok || str(j.QueueName) != queue || j.PlumblinePool != nil {
			t.Errorf("pending list: job %s %+v (listed %v), want queue %s and no pool", id, j, ok, queue)
		}
	}

	// A cancel frees one slot of the cap: the pending job starts.
	cancel(t, active[0])
	waitRunning(t, pending[0], 3*time.Minute)
	if a, _ := activeIDs(t, ids); len(a) > ktClusterMaxJobs {
		t.Errorf("%d active jobs after the cancel, cap %d", len(a), ktClusterMaxJobs)
	}
}

// TestKT02StartRate starts 10 short jobs at once and checks the start rate
// of the tenant (KT-02, Spec 4.9.3, ADR-009): a bucket of
// tenantStartsPerMinute starts that refills tenantStartsPerMinute starts
// each minute. Thus no interval [t1, t2] of claims may hold more than
// 6 + (t2 - t1) / 10 s claims, and the gate start-rate must hold.
func TestKT02StartRate(t *testing.T) {
	prepareKT02(t)
	var ids []string
	for i := 1; i <= 10; i++ {
		ids = append(ids, enqueue(t, fmt.Sprintf("kt/rate-%02d", i)))
	}
	t.Cleanup(func() { cancelAll(ids) })
	sawHeld := false
	done := func() bool {
		var n int
		if err := kt.db.QueryRow(context.Background(),
			`SELECT count(*) FROM plumbline.job_history WHERE id = ANY($1::uuid[])`, ids).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == len(ids)
	}
	if err := waitFor(6*time.Minute, func() (bool, error) {
		if v, _ := metricValue(controllerMetrics(t), `plumbline_dispatch_held{gate="start-rate"}`); v == 1 {
			sawHeld = true
		}
		return done(), nil
	}); err != nil {
		t.Fatalf("the 10 jobs do not end: %v", err)
	}
	for _, id := range ids {
		if h := waitHistory(t, id, time.Second); h.Outcome != "success" || h.Attempts != 1 {
			t.Errorf("job %s: outcome %s attempts %d", id, h.Outcome, h.Attempts)
		}
	}
	rows, err := kt.db.Query(context.Background(),
		`SELECT claimed_at FROM plumbline.job_attempt WHERE job_id = ANY($1::uuid[]) ORDER BY claimed_at`, ids)
	if err != nil {
		t.Fatal(err)
	}
	var claims []time.Time
	for rows.Next() {
		var c time.Time
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		claims = append(claims, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(claims) != len(ids) {
		t.Fatalf("%d claims, want %d", len(claims), len(ids))
	}
	// The claim time is the database clock; the bucket uses the controller
	// clock a few milliseconds later. One second of slack covers that.
	refill := time.Minute / ktStartsPerMin
	for i := range claims {
		for j := i + 1; j < len(claims); j++ {
			allowed := ktStartsPerMin + int((claims[j].Sub(claims[i])+time.Second)/refill)
			if n := j - i + 1; n > allowed {
				t.Errorf("claims %d to %d: %d claims in %s, the bucket allows %d", i, j, n, claims[j].Sub(claims[i]), allowed)
			}
		}
	}
	t.Logf("claims from the first: %v", offsets(claims))
	if span := claims[len(claims)-1].Sub(claims[0]); span < time.Duration(len(claims)-ktStartsPerMin)*refill-time.Second {
		t.Errorf("10 claims in %s: faster than the start rate", span)
	}
	if !sawHeld {
		t.Errorf("plumbline_dispatch_held{gate=\"start-rate\"} was never 1")
	}
}

func offsets(ts []time.Time) []string {
	out := make([]string, len(ts))
	for i, c := range ts {
		out[i] = c.Sub(ts[0]).Round(100 * time.Millisecond).String()
	}
	return out
}

// TestKT02CordonSpread cordons one Kata node (KT-02, Spec 5.12.2, Spec
// 10.2). The dispatcher counts 2 schedulable nodes, so the cap is 4, and the
// topology spread with nodeTaintsPolicy Honor puts 2 job Pods on each other
// node and none Pending. Then the same 4 Pods with the default Ignore, in
// the namespace kt-infra: the cordoned node counts as a domain with 0 Pods,
// so only 1 Pod fits on each other node and 2 stay Pending (the inference
// of Spec 5.12.2 that M1 tests).
func TestKT02CordonSpread(t *testing.T) {
	nodes := prepareKT02(t)
	cordoned := nodes[2]
	mustKubectl(t, "cordon", cordoned)
	t.Cleanup(func() { _, _ = kubectl(t, nil, "uncordon", cordoned) })
	waitMetric(t, `plumbline_kata_nodes{state="schedulable"}`, 2, time.Minute)

	repos := []string{"kt/sleep-1", "kt/sleep-2", "kt/sleep-3", "kt/sleep-4", "kt/sleep-5"}
	// A check Pod of the pool errcheck (retries after 1, 5 and 15 minutes,
	// Spec 5.16.6) has the label of the spread and can come while the
	// scheduler places the job Pods. Then the placement is not that of 4 job
	// Pods alone, and the scenario runs again.
	for try := 1; ; try++ {
		var ids []string
		for _, r := range repos {
			ids = append(ids, enqueue(t, r))
		}
		sawCheck := false
		err := waitFor(4*time.Minute, func() (bool, error) {
			if len(podsWith(t, "plumbline.h3x.cat/kind=validate")) > 0 {
				sawCheck = true
			}
			n := 0
			for _, p := range podsWith(t, "plumbline.h3x.cat/kind=job") {
				if running(p) {
					n++
				}
			}
			return n == 2*ktPerNodeMaxJobs, nil
		})
		if err != nil {
			cancelAll(ids)
			t.Fatalf("4 job Pods do not run with one node cordoned: %v (pods %v)", err, podNodes(podsWith(t, "plumbline.h3x.cat/kind=job")))
		}
		time.Sleep(12 * time.Second)
		if len(podsWith(t, "plumbline.h3x.cat/kind=validate")) > 0 {
			sawCheck = true
		}
		if sawCheck && try < 3 {
			t.Logf("try %d: a check Pod was present during the placement; again", try)
			cancelAll(ids)
			prepareKT02Cordoned(t, cordoned)
			continue
		}
		t.Cleanup(func() { cancelAll(ids) })
		active, pending := activeIDs(t, ids)
		if len(active) != 2*ktPerNodeMaxJobs || len(pending) != 1 {
			t.Errorf("active %d pending %d, want 4 and 1 (cap 2 nodes x 2)", len(active), len(pending))
		}
		pods := podsWith(t, "plumbline.h3x.cat/kind=job")
		perNode := podNodes(pods)
		for _, p := range pods {
			if p.Status.Phase != corev1.PodRunning {
				t.Errorf("job Pod %s: phase %s, want Running (nodeTaintsPolicy Honor)", p.Name, p.Status.Phase)
			}
		}
		if perNode[cordoned] != 0 || perNode[nodes[0]] != 2 || perNode[nodes[1]] != 2 {
			t.Errorf("job Pods by node %v, want 2 on %s and %s and 0 on the cordoned %s", perNode, nodes[0], nodes[1], cordoned)
		}
		if v, _ := metricValue(controllerMetrics(t), `plumbline_job_capacity`); v != 2*ktPerNodeMaxJobs {
			t.Errorf("plumbline_job_capacity %v, want 4", v)
		}
		cancelAll(ids)
		break
	}

	// The same spread with nodeTaintsPolicy unset (Ignore), outside the job
	// namespace and its admission policy.
	spreadPods(t, nil, cordoned, nodes)
}

// prepareKT02Cordoned waits for an idle dispatcher with the cordon kept.
func prepareKT02Cordoned(t *testing.T, cordoned string) {
	t.Helper()
	if err := drain(); err != nil {
		t.Fatal(err)
	}
	if err := waitFor(3*time.Minute, func() (bool, error) {
		return len(podsWith(t, "plumbline.h3x.cat/kind=job")) == 0, nil
	}); err != nil {
		t.Fatal(err)
	}
	mustKubectl(t, "cordon", cordoned)
}

func podNodes(pods []corev1.Pod) map[string]int {
	out := map[string]int{}
	for _, p := range pods {
		out[p.Spec.NodeName]++
	}
	return out
}

// spreadPods creates 4 Pods in kt-infra with the RuntimeClass kata-ci and the
// topology spread of the job Pod, with the given nodeTaintsPolicy, and checks
// the placement of Spec 10.2 for the default Ignore: one Pod on each node
// that is not cordoned, and 2 Pods Pending.
func spreadPods(t *testing.T, policy *corev1.NodeInclusionPolicy, cordoned string, nodes []string) {
	t.Helper()
	const ns, label = "kt-infra", "kt-spread-ignore"
	rc := "kata-ci"
	user := int64(12021)
	yes := true
	t.Cleanup(func() { _, _ = kubectl(t, nil, "-n", ns, "delete", "pods", "-l", "kt="+label, "--wait=false") })
	for i := range 4 {
		p := corev1.Pod{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-%d", label, i), Namespace: ns, Labels: map[string]string{"kt": label}},
			Spec: corev1.PodSpec{
				RuntimeClassName:              &rc,
				TerminationGracePeriodSeconds: new(int64),
				AutomountServiceAccountToken:  new(bool),
				SecurityContext:               &corev1.PodSecurityContext{RunAsUser: &user, RunAsNonRoot: &yes},
				TopologySpreadConstraints: []corev1.TopologySpreadConstraint{{
					MaxSkew: 1, TopologyKey: "kubernetes.io/hostname", WhenUnsatisfiable: corev1.DoNotSchedule,
					NodeTaintsPolicy: policy,
					LabelSelector:    &metav1.LabelSelector{MatchLabels: map[string]string{"kt": label}},
				}},
				Containers: []corev1.Container{{
					Name: "sleep", Image: kt.jobImage, ImagePullPolicy: corev1.PullIfNotPresent,
					Command: []string{"/bin/sleep", "600"},
				}},
			},
		}
		b, _ := json.Marshal(p)
		if _, err := kubectl(t, b, "create", "-f", "-"); err != nil {
			t.Fatal(err)
		}
	}
	get := func() []corev1.Pod {
		out := mustKubectl(t, "-n", ns, "get", "pods", "-l", "kt="+label, "-o", "json")
		var list corev1.PodList
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			t.Fatal(err)
		}
		return list.Items
	}
	unschedulable := func(p corev1.Pod) bool {
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
				return true
			}
		}
		return false
	}
	var pods []corev1.Pod
	if err := waitFor(time.Minute, func() (bool, error) {
		pods = get()
		decided := 0
		for _, p := range pods {
			if p.Spec.NodeName != "" || unschedulable(p) {
				decided++
			}
		}
		return decided == 4, nil
	}); err != nil {
		t.Fatalf("the scheduler did not place the 4 Pods: %v", err)
	}
	time.Sleep(5 * time.Second) // a later try of the scheduler must not change it
	pods = get()
	perNode := podNodes(pods)
	if perNode[""] != 2 || perNode[nodes[0]] != 1 || perNode[nodes[1]] != 1 || perNode[cordoned] != 0 {
		t.Errorf("nodeTaintsPolicy Ignore with %s cordoned: Pods by node %v, want 1 on %s, 1 on %s and 2 Pending",
			cordoned, perNode, nodes[0], nodes[1])
	}
	t.Logf("nodeTaintsPolicy Ignore: Pods by node %v (\"\" is Pending)", perNode)
}

// TestKT02PendingPod keeps the job Pod Pending (KT-02, Spec 5.1.5 step 8,
// Spec 5.12.2, FR-DISP-007): a NoSchedule taint on each Kata node, which the
// dispatcher does not see, so it claims and creates the Pod. After maxPending
// the controller stops the attempt as infra-failure, revokes the token and
// deletes the Pod; the retry runs when the nodes have room again (Spec 5.10.2).
func TestKT02PendingPod(t *testing.T) {
	nodes := prepareKT02(t)
	maxPending := ktConfig(t).Limits.MaxPending
	for _, n := range nodes {
		mustKubectl(t, "taint", "node", n, holdTaint, "--overwrite")
	}
	untaint := func() {
		for _, n := range nodes {
			_, _ = kubectl(t, nil, "taint", "node", n, strings.TrimSuffix(holdTaint, "=true:NoSchedule")+"-")
		}
	}
	t.Cleanup(untaint)

	id := enqueue(t, "kt/pending")
	name := "plumbline-job-" + id
	t.Cleanup(func() { cancelAll([]string{id}) })
	if err := waitFor(2*time.Minute, func() (bool, error) {
		p := getPod(t, name)
		if p == nil {
			return false, nil
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		t.Fatalf("the job Pod is not Pending as Unschedulable: %v (state %s)", err, jobState(id))
	}
	if v, _ := metricValue(controllerMetrics(t), `plumbline_kata_nodes{state="schedulable"}`); v != 3 {
		t.Errorf("schedulable Kata nodes %v with the taint, want 3 (Spec 5.12.2 counts the unschedulable flag only)", v)
	}

	// Attempt 1 ends at maxPending.
	type end struct {
		Claimed, Ended time.Time
		Outcome        string
		K8sReason      *string
	}
	var e end
	if err := waitFor(maxPending+2*time.Minute, func() (bool, error) {
		err := kt.db.QueryRow(context.Background(), `
SELECT claimed_at, ended_at, outcome, k8s_reason FROM plumbline.job_attempt
 WHERE job_id = $1 AND attempt = 1 AND ended_at IS NOT NULL AND outcome IS NOT NULL`, id).Scan(&e.Claimed, &e.Ended, &e.Outcome, &e.K8sReason)
		if err != nil {
			return false, nil
		}
		return true, nil
	}); err != nil {
		t.Fatalf("attempt 1 does not end after maxPending %s: %v (state %s)", maxPending, err, jobState(id))
	}
	untaint()
	if e.Outcome != "infra-failure" {
		t.Errorf("attempt 1: outcome %s (k8s %s), want infra-failure (Spec 5.9.3 rule 4)", e.Outcome, str(e.K8sReason))
	}
	if d := e.Ended.Sub(e.Claimed); d < maxPending {
		t.Errorf("attempt 1 ended %s after the claim, before maxPending %s", d, maxPending)
	}
	t.Logf("attempt 1: %s after the claim, k8s reason %s", e.Ended.Sub(e.Claimed).Round(time.Second), str(e.K8sReason))
	// Spec 5.5.3: the token of attempt 1 is revoked.
	tokens := mintsFor(t, "pending")
	if len(tokens) == 0 {
		t.Fatalf("no mint for kt/pending")
	}
	if err := waitFor(time.Minute, func() (bool, error) {
		var v struct{ Valid bool }
		fakeGet(t, "/_fake/token?value="+tokens[0], &v)
		return !v.Valid, nil
	}); err != nil {
		t.Errorf("the token of attempt 1 is not revoked after maxPending: %v", err)
	}

	// The retry runs on a node without the taint.
	h := waitHistory(t, id, 4*time.Minute)
	at := attempts(t, id)
	if h.Outcome != "success" || h.Attempts != 2 || len(at) != 2 || str(at[0].Outcome) != "infra-failure" {
		t.Errorf("after the retry: outcome %s attempts %d rows %d (first %s), want success after one infra-failure",
			h.Outcome, h.Attempts, len(at), func() string {
				if len(at) > 0 {
					return str(at[0].Outcome)
				}
				return "-"
			}())
	}
	waitGone(t, name, 90*time.Second)
}

// TestKT02QuotaRefusal fills the ResourceQuota plumbline-jobs with two
// running jobs (KT-02, Spec 5.1.5, Spec 5.12.3, Spec 4.9.2, ADR-026). The API
// answer of a create is 403 with the text "exceeded quota". The dispatcher,
// with its gate quota open, claims a third job; the create is refused, and
// the controller releases the claim: the row is pending again, attempts does
// not grow, the token is revoked and no Pod or Secret stays. The gate quota
// closes and stays closed while the quota is full, and it opens when the
// quota has room: the job then starts.
func TestKT02QuotaRefusal(t *testing.T) {
	prepareKT02(t)
	patch := func(pods string) {
		mustKubectl(t, "-n", jobNS, "patch", "resourcequota", "plumbline-jobs", "--type", "merge",
			"-p", `{"spec":{"hard":{"pods":"`+pods+`"}}}`)
		if err := waitFor(30*time.Second, func() (bool, error) {
			return mustKubectl(t, "-n", jobNS, "get", "resourcequota", "plumbline-jobs", "-o", "jsonpath={.status.hard.pods}") == pods, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	full := []string{enqueue(t, "kt/sleep-1"), enqueue(t, "kt/sleep-2")}
	t.Cleanup(func() { cancelAll(full) })
	for _, id := range full {
		waitRunning(t, id, 3*time.Minute)
	}
	// Fill the quota: hard pods = the 2 job Pods. A check Pod that comes
	// meanwhile only makes used larger than hard.
	patch("2")
	restored := false
	t.Cleanup(func() {
		if !restored {
			patch("8")
		}
	})
	if err := waitFor(30*time.Second, func() (bool, error) {
		used, _ := strconv.Atoi(mustKubectl(t, "-n", jobNS, "get", "resourcequota", "plumbline-jobs", "-o", "jsonpath={.status.used.pods}"))
		return used >= 2, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Spec 5.1.5 (inference checked here): the answer of the API server.
	b, _ := json.Marshal(exactJobPod(t, "kt02-quota-0123456789"))
	_, err := kubectl(t, b, "--v=6", "create", "--dry-run=server", "-o", "name", "-f", "-")
	if err == nil || !strings.Contains(err.Error(), "403 Forbidden") || !strings.Contains(err.Error(), "exceeded quota") {
		t.Errorf("create with a full quota: %v, want 403 with the text exceeded quota", err)
	}

	before, _ := metricValue(controllerMetrics(t), `plumbline_dispatch_total{pool="default",result="released"}`)
	mintsBefore := len(mintsFor(t, "quota"))
	id := enqueue(t, "kt/quota")
	t.Cleanup(func() { cancelAll([]string{id}) })
	waitMetric(t, `plumbline_dispatch_held{gate="quota"}`, 1, 90*time.Second)

	// The claim was released: pending, attempts 0, no attempt row, a delay.
	check := func(stage string) {
		t.Helper()
		var state string
		var n int
		var wait time.Duration
		if err := kt.db.QueryRow(context.Background(),
			`SELECT state, attempts, (not_before - now())::interval FROM plumbline.job WHERE id = $1`, id).Scan(&state, &n, &wait); err != nil {
			t.Fatal(err)
		}
		if state != "pending" || n != 0 || len(attempts(t, id)) != 0 {
			t.Errorf("%s: state %s attempts %d rows %d, want pending 0 0", stage, state, n, len(attempts(t, id)))
		}
		if getPod(t, "plumbline-job-"+id) != nil || getSecret(t, "plumbline-job-"+id) != nil {
			t.Errorf("%s: a Pod or Secret of the released job exists", stage)
		}
	}
	check("after the refusal")
	m := controllerMetrics(t)
	after, _ := metricValue(m, `plumbline_dispatch_total{pool="default",result="released"}`)
	if after-before != 1 {
		t.Errorf("plumbline_dispatch_total{result=\"released\"} grew by %v, want 1", after-before)
	}
	tokens := mintsFor(t, "quota")
	if len(tokens) <= mintsBefore {
		t.Errorf("no mint for the claim of kt/quota (Spec 5.1.5: the mint comes before the create)")
	}
	for _, tok := range tokens {
		var v struct{ Valid bool }
		fakeGet(t, "/_fake/token?value="+tok, &v)
		if v.Valid {
			t.Errorf("a token of kt/quota is valid after the release (Spec 5.5.3)")
		}
	}

	// The gate stays closed while the quota is full, past the 30 s delay
	// of the row and the 30 s hold of the gate: no second refusal.
	time.Sleep(40 * time.Second)
	check("40 s later")
	m = controllerMetrics(t)
	if v, _ := metricValue(m, `plumbline_dispatch_held{gate="quota"}`); v != 1 {
		t.Errorf("gate quota %v while the quota is full, want 1 (closed)", v)
	}
	if v, _ := metricValue(m, `plumbline_dispatch_total{pool="default",result="released"}`); v != after {
		t.Errorf("the closed gate quota let a claim through: released %v -> %v", after, v)
	}

	// Room in the quota: the gate opens and the job runs once.
	patch("8")
	restored = true
	h := waitHistory(t, id, 3*time.Minute)
	if h.Outcome != "success" || h.Attempts != 1 {
		t.Errorf("after the quota has room: outcome %s attempts %d, want success 1", h.Outcome, h.Attempts)
	}
	waitMetric(t, `plumbline_dispatch_held{gate="quota"}`, 0, time.Minute)
}

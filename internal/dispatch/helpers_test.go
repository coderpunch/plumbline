package dispatch

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

var testFence = queue.Fence{Lease: "controller", Holder: "pod/0123456789abcdef", Epoch: 7}

// fakeClock is a Clock that moves only with Advance.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fakeJob is one entry of fakeQueue.
type fakeJob struct {
	id     uuid.UUID
	tenant string
	org    int64
	queue  string // effective queue
	pool   string // set at the claim
	reason string
	added  time.Time     // AddedAt of the claim; zero gives no times
	wait   time.Duration // ClaimedAt - AddedAt
}

// fakeQueue is a Claimer in memory. Claim applies the filter as the claim
// statement of Spec 3.3.5 does (tenants, held organizations, queues).
type fakeQueue struct {
	mu       sync.Mutex
	pending  []*fakeJob
	active   []*fakeJob
	filters  []queue.ClaimFilter
	counts   int
	claimErr error
	countErr error
}

func (q *fakeQueue) add(tenant string, org int64, queueName string) uuid.UUID {
	q.mu.Lock()
	defer q.mu.Unlock()
	j := &fakeJob{id: uuid.New(), tenant: tenant, org: org, queue: queueName}
	q.pending = append(q.pending, j)
	return j.id
}

func (q *fakeQueue) ActiveCounts(context.Context, pgx.Tx) (queue.Counts, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.counts++
	if q.countErr != nil {
		return queue.Counts{}, q.countErr
	}
	c := queue.Counts{Total: len(q.active), ByTenant: map[string]int{}, ByPool: map[string]int{}}
	for _, j := range q.active {
		c.ByTenant[j.tenant]++
		c.ByPool[j.pool]++
	}
	return c, nil
}

func (q *fakeQueue) Claim(_ context.Context, f queue.Fence, c queue.ClaimFilter) (*queue.Claimed, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.filters = append(q.filters, c)
	if q.claimErr != nil {
		return nil, q.claimErr
	}
	for i, j := range q.pending {
		if !slices.Contains(c.Tenants, j.tenant) || slices.Contains(c.HeldOrgs, j.org) {
			continue
		}
		if !c.AllQueues && !slices.Contains(c.Queues, j.queue) {
			continue
		}
		q.pending = slices.Delete(q.pending, i, i+1)
		j.pool = c.Pool
		q.active = append(q.active, j)
		c := &queue.Claimed{JobID: j.id, OrgID: j.org, TenantID: j.tenant, Queue: j.queue, Attempt: 1, Reason: j.reason}
		if !j.added.IsZero() {
			c.AddedAt, c.ClaimedAt = j.added, j.added.Add(j.wait)
		}
		return c, nil
	}
	return nil, nil
}

// release puts an active job back to pending (the release of Spec 3.3.14).
func (q *fakeQueue) release(id uuid.UUID, back bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, j := range q.active {
		if j.id == id {
			q.active = slices.Delete(q.active, i, i+1)
			if back {
				j.pool = ""
				q.pending = append(q.pending, j)
			}
			return
		}
	}
}

func (q *fakeQueue) activeCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.active)
}

func (q *fakeQueue) countCalls() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.counts
}

// fakeStarter returns the results in order, then StartOK. A release result
// puts the job back to pending in the fake queue, as Starter.Start does.
type fakeStarter struct {
	q       *fakeQueue
	mu      sync.Mutex
	results []StartResult
	err     error
	calls   []string // pools
	// onStart, when set, runs at each start with its context, before the
	// lock.
	onStart func(ctx context.Context)
}

func (s *fakeStarter) Start(ctx context.Context, _ queue.Fence, job *queue.Claimed, pool string) (StartResult, error) {
	if s.onStart != nil {
		s.onStart(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, pool)
	if s.err != nil {
		return 0, s.err
	}
	r := StartOK
	if len(s.results) > 0 {
		r, s.results = s.results[0], s.results[1:]
	}
	switch r {
	case StartReleasedQuota, StartReleasedAPI:
		s.q.release(job.JobID, true)
	case StartFailed, StartEnded:
		s.q.release(job.JobID, false)
	}
	return r, nil
}

// fakeState returns state; with q set, ActiveTenantPool comes from the
// active jobs of the fake queue, as the state read of PGState gives it.
type fakeState struct {
	mu    sync.Mutex
	state State
	err   error
	sums  map[string]string
	q     *fakeQueue
}

func (s *fakeState) Read(_ context.Context, checksums map[string]string) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sums = checksums
	st := s.state
	if s.q != nil {
		s.q.mu.Lock()
		st.ActiveTenantPool = map[TenantPool]int{}
		for _, j := range s.q.active {
			st.ActiveTenantPool[TenantPool{Tenant: j.tenant, Pool: j.pool}]++
		}
		s.q.mu.Unlock()
	}
	return st, s.err
}

type fakeCluster struct {
	ready, schedulable int
	quota              *corev1.ResourceQuota
}

func (c *fakeCluster) KataNodes() (int, int)        { return c.ready, c.schedulable }
func (c *fakeCluster) Quota() *corev1.ResourceQuota { return c.quota }

type fakeImages map[string]bool

func (f fakeImages) Supported(pool string) bool { return f[pool] }

type fakeChecksums map[string]string

func (f fakeChecksums) Checksum(pool string) (string, bool) {
	s, ok := f[pool]
	return s, ok
}

type fakeDepot struct {
	httpDown, kvDown bool
	cold             map[string]bool
}

func (f *fakeDepot) HTTPReady() bool    { return !f.httpDown }
func (f *fakeDepot) KVDown() bool       { return f.kvDown }
func (f *fakeDepot) Cold(t string) bool { return f.cold[t] }

// harness is one dispatcher with fakes. The default is one tenant t1 (cap
// 2), one pool default (class m, queue main, cap 6), 3 schedulable Kata
// nodes, a passed configuration check and a supported image.
type harness struct {
	t       *testing.T
	cfg     *config.Config
	d       *Dispatcher
	q       *fakeQueue
	st      *fakeState
	starter *fakeStarter
	cluster *fakeCluster
	images  fakeImages
	sums    fakeChecksums
	depot   *fakeDepot
	clock   *fakeClock
	m       *metrics.Controller
}

func testConfig() *config.Config {
	c := config.Defaults()
	c.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"org1"}, MaxConcurrentJobs: 2}}
	c.Pools = []config.Pool{{Name: "default", Queues: []string{config.QueueMain}, Class: "m", MaxConcurrentJobs: 6}}
	return c
}

func newHarness(t *testing.T, mutate func(*config.Config)) *harness {
	t.Helper()
	cfg := testConfig()
	if mutate != nil {
		mutate(cfg)
	}
	h := &harness{t: t, cfg: cfg, q: &fakeQueue{}, cluster: &fakeCluster{ready: 3, schedulable: 3},
		images: fakeImages{}, sums: fakeChecksums{}, depot: &fakeDepot{cold: map[string]bool{}}, clock: newFakeClock()}
	h.starter = &fakeStarter{q: h.q}
	h.st = &fakeState{state: State{PoolChecks: map[string]model.PoolCheckState{}, Active: map[PoolState]int{}}, q: h.q}
	for _, p := range cfg.Pools {
		h.images[p.Name] = true
		h.sums[p.Name] = "sum-" + p.Name
		h.st.state.PoolChecks[p.Name] = model.PoolCheckPassed
	}
	m, err := metrics.NewController(prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	h.d, err = New(Options{Config: cfg, Queue: h.q, State: h.st, Starter: h.starter, Images: h.images,
		Checksums: h.sums, Cluster: h.cluster, Depot: h.depot, Metrics: m, Clock: h.clock,
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) pass() {
	h.t.Helper()
	if err := h.d.pass(context.Background(), testFence); err != nil {
		h.t.Fatalf("pass: %v", err)
	}
}

// held reads plumbline_dispatch_held{gate}.
func (h *harness) held(gate string) bool {
	return metricValue(h.t, h.m.DispatchHeld.WithLabelValues(gate)) == 1
}

// heldGates returns the gates whose metric is 1.
func (h *harness) heldGates() []string {
	var out []string
	for _, g := range Gates {
		if h.held(g) {
			out = append(out, g)
		}
	}
	return out
}

func (h *harness) dispatched(pool, result string) float64 {
	return metricValue(h.t, h.m.Dispatch.WithLabelValues(pool, result))
}

// metricValue reads the value of one gauge or counter.
func metricValue(t *testing.T, c prometheus.Collector) float64 {
	t.Helper()
	ch := make(chan prometheus.Metric, 1)
	c.Collect(ch)
	var pb dto.Metric
	if err := (<-ch).Write(&pb); err != nil {
		t.Fatal(err)
	}
	if pb.Gauge != nil {
		return pb.Gauge.GetValue()
	}
	return pb.Counter.GetValue()
}

// quotaWithFree returns the quota of Spec 5.12.3 with room for free Pods of
// class m.
func quotaWithFree(t *testing.T, free int) *corev1.ResourceQuota {
	t.Helper()
	hard := corev1.ResourceList{
		corev1.ResourcePods:                     resource.MustParse("8"),
		corev1.ResourceRequestsCPU:              resource.MustParse("6"),
		corev1.ResourceLimitsCPU:                resource.MustParse("15"),
		corev1.ResourceRequestsMemory:           resource.MustParse("28416Mi"),
		corev1.ResourceLimitsMemory:             resource.MustParse("28416Mi"),
		corev1.ResourceRequestsEphemeralStorage: resource.MustParse("12Gi"),
		corev1.ResourceLimitsEphemeralStorage:   resource.MustParse("72Gi"),
	}
	n, err := PodNeeds(config.DefaultClasses()["m"], DefaultOverhead())
	if err != nil {
		t.Fatal(err)
	}
	used := corev1.ResourceList{}
	for name, h := range hard {
		u := h.DeepCopy()
		need := n[name]
		for range free {
			u.Sub(need)
		}
		if u.Sign() < 0 {
			u = resource.MustParse("0")
		}
		used[name] = u
	}
	return &corev1.ResourceQuota{Status: corev1.ResourceQuotaStatus{Hard: hard, Used: used}}
}

// countSeries counts the series of a metric vector.
func countSeries(c prometheus.Collector) int {
	ch := make(chan prometheus.Metric, 100)
	c.Collect(ch)
	close(ch)
	n := 0
	for range ch {
		n++
	}
	return n
}

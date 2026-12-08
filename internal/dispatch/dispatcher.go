package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// Loop timings (Spec 4.9.1, ADR-004).
const (
	// DefaultPoll is the poll of the claim loop, the fallback of NOTIFY
	// plumbline_jobs (ADR-004).
	DefaultPoll = 5 * time.Second
	// listenFirstBackoff is the first wait before LISTEN runs again after
	// a connection error; it doubles up to the poll interval. This is the
	// back-off pattern of prototype:internal/pgqueue (finishWithRetry,
	// Spec 2.8.3); the finalize retry itself is in queue.PG.Finalize.
	listenFirstBackoff = time.Second
	// countTimeout bounds the count query of one pass.
	// Design choice: Spec 3.3.12 gives no timeout for it; it is
	// queue.WriteTimeout.
	countTimeout = queue.WriteTimeout
	// StartGrace is the time that a start in flight keeps a live context
	// after the end of the term context (Spec 3.4.2: "At a graceful stop,
	// the leader stops new claims, waits for a claim in flight, and then
	// releases the lease").
	//
	// Design choice: leader.CreateMargin (5 s). After the stop the lease
	// checks of the start fail (Spec 5.10.5): the start creates no more
	// objects and releases the claim. The grace only bounds the calls in
	// flight (a mint, a create), so a call that does not answer cannot hold
	// the stop. A start that runs longer gets an ended context and ends as
	// at the lease end. The fence still guards each write.
	StartGrace = leader.CreateMargin
)

// Options are the inputs of New. Config, Queue, State, Starter, Images,
// Checksums and Cluster are required.
type Options struct {
	Config    *config.Config
	Queue     Claimer
	State     StateReader
	Starter   Starter
	Images    Images
	Checksums Checksums
	Cluster   Cluster
	// Depot is the state of the depot gates; nil gives NoDepot (M1).
	Depot Depot
	// Governor refreshes the GET /rate_limit snapshots of the
	// organizations of StaleOrgs before the claims of a pass (Spec 6.7 "At
	// dispatch", FR-GOV-003; M2 Q-46). nil (monitoringEnabled false) gives
	// no refresh.
	Governor RateGovernor
	// StaleOrgs reads the organizations of that refresh: PGState with
	// StaleAfter. Required with Governor.
	StaleOrgs StaleOrgReader
	// KubeAPI is the gate kube-api, shared with the lifecycle controller,
	// which reports its other calls with Observe. nil gives a new gate.
	KubeAPI *KubeAPIGate
	// Probe is the probe of the closed gate kube-api: NamespaceProbe. nil
	// gives no probe: the gate then stays closed after it closed.
	Probe func(context.Context) error
	// Listen wakes the loop at NOTIFY plumbline_jobs: PoolListener. nil
	// gives the poll alone.
	Listen   Listener
	Metrics  *metrics.Controller // nil gives metrics on a private registry
	Clock    Clock               // nil gives the real clock
	Log      *slog.Logger        // nil gives slog.Default()
	Poll     time.Duration       // 0 gives DefaultPoll
	Overhead *Overhead           // nil gives DefaultOverhead()
}

// Dispatcher is the dispatcher of the controller leader (Spec 4.9): the
// claim loop with its gates and caps. It creates no Pod: each claimed entry
// goes to the Starter (Spec 5.1.5).
type Dispatcher struct {
	cfg       *config.Config
	pools     []config.Pool
	needs     map[string]corev1.ResourceList // size class -> Pod need (Spec 5.6.2)
	q         Claimer
	state     StateReader
	starter   Starter
	images    Images
	checksums Checksums
	cluster   Cluster
	depot     Depot
	governor  RateGovernor
	stale     StaleOrgReader
	kube      *KubeAPIGate
	probe     func(context.Context) error
	listen    Listener
	m         *metrics.Controller
	clock     Clock
	log       *slog.Logger
	poll      time.Duration
	// startGrace is StartGrace; a test makes it shorter.
	startGrace time.Duration

	wake chan struct{}

	// The state of one term; only the loop goroutine of Run uses it.
	quota       *QuotaGate
	rate        *startRate
	contentOrgs map[string]bool    // org label values of plumbline_github_content_creations
	activeExtra map[PoolState]bool // series of plumbline_jobs_active of pools outside the YAML file
}

// New checks the options and returns a dispatcher.
func New(o Options) (*Dispatcher, error) {
	if o.Config == nil || o.Queue == nil || o.State == nil || o.Starter == nil || o.Images == nil ||
		o.Checksums == nil || o.Cluster == nil {
		return nil, errors.New("dispatch: Config, Queue, State, Starter, Images, Checksums and Cluster are required")
	}
	if o.Governor != nil && o.StaleOrgs == nil {
		return nil, errors.New("dispatch: a Governor needs StaleOrgs")
	}
	d := &Dispatcher{
		cfg: o.Config, q: o.Queue, state: o.State, starter: o.Starter, images: o.Images,
		checksums: o.Checksums, cluster: o.Cluster, depot: o.Depot, governor: o.Governor, stale: o.StaleOrgs,
		kube: o.KubeAPI, probe: o.Probe,
		listen: o.Listen, m: o.Metrics, clock: o.Clock, log: o.Log, poll: o.Poll, startGrace: StartGrace,
		wake: make(chan struct{}, 1), contentOrgs: map[string]bool{},
	}
	if d.depot == nil {
		d.depot = NoDepot{}
	}
	if d.clock == nil {
		d.clock = realClock{}
	}
	if d.kube == nil {
		d.kube = NewKubeAPIGate(d.clock)
	}
	if d.log == nil {
		d.log = slog.Default()
	}
	if d.poll <= 0 {
		d.poll = DefaultPoll
	}
	if d.m == nil {
		m, err := metrics.NewController(prometheus.NewRegistry())
		if err != nil {
			return nil, err
		}
		d.m = m
	}
	ov := DefaultOverhead()
	if o.Overhead != nil {
		ov = *o.Overhead
	}
	d.needs = map[string]corev1.ResourceList{}
	for _, p := range o.Config.Pools {
		if p.Class == "" {
			p.Class = o.Config.Limits.DefaultClass
		}
		if _, ok := d.needs[p.Class]; !ok {
			c, ok := o.Config.Limits.Classes[p.Class]
			if !ok {
				return nil, fmt.Errorf("dispatch: pool %q has the class %q, which limits.classes does not define", p.Name, p.Class)
			}
			n, err := PodNeeds(c, ov)
			if err != nil {
				return nil, err
			}
			d.needs[p.Class] = n
		}
		d.pools = append(d.pools, p)
	}
	d.quota = NewQuotaGate(d.clock)
	d.rate = newStartRate(d.clock, o.Config.Limits.TenantStartsPerMinute)
	return d, nil
}

// KubeAPI returns the gate kube-api, for the lifecycle controller.
func (d *Dispatcher) KubeAPI() *KubeAPIGate { return d.kube }

// Wake starts a pass soon (Spec 4.9.1): after an enqueue (NOTIFY
// plumbline_jobs), after a Pod event that ends an active entry, and at the
// end of a hold. It never blocks.
func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run is the claim loop of one leader term (Spec 4.9.1). The controller
// calls it from leader.Handler.Lead with the fence of the term. It runs a
// pass at once (the new leader starts a pass after its lease take, Spec
// 4.9.6), then at each wake-up and each poll. It returns nil when ctx ends,
// and queue.ErrNotLeader when the fence failed: the process lost the lease
// and the dispatch stops (Spec 4.9.5).
func (d *Dispatcher) Run(ctx context.Context, f queue.Fence) error {
	// A new term starts with empty start-rate windows and an open gate quota
	// (Spec 4.9.3; the quota status is read again in each pass).
	d.quota = NewQuotaGate(d.clock)
	d.rate = newStartRate(d.clock, d.cfg.Limits.TenantStartsPerMinute)

	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
		// A plain gauge keeps its value at a lease loss; a later take on
		// this replica must not export the age of a job of the old term
		// before its first pass (PlumblineJobStuck, Spec 10.5.1).
		d.m.JobsOldestActive.Set(0)
	}()
	if d.listen != nil {
		wg.Go(func() { d.listenLoop(ctx) })
	}
	if d.probe != nil {
		wg.Go(func() { d.probeLoop(ctx) })
	}
	ticker := time.NewTicker(d.poll)
	defer ticker.Stop()
	for {
		if err := d.pass(ctx, f); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-d.wake:
		}
	}
}

// listenLoop keeps LISTEN plumbline_jobs open and wakes the loop at each
// notification. After a connection error it wakes the loop (a notification
// can be lost) and tries again with a back-off; the poll covers the gap
// (ADR-004).
func (d *Dispatcher) listenLoop(ctx context.Context) {
	backoff := listenFirstBackoff
	for {
		err := d.listen(ctx, func(channel, _ string) {
			if channel == queue.ChannelJobs {
				d.Wake()
			}
		})
		if ctx.Err() != nil {
			return
		}
		d.log.Warn("dispatch: LISTEN plumbline_jobs ended; the poll continues", "error", errText(err), "retry", backoff)
		d.Wake()
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		backoff = min(backoff*2, d.poll)
	}
}

// probeLoop sends the probe of the closed gate kube-api each
// KubeAPIProbeEvery (Spec 4.9.2) and wakes the loop when the gate opens.
func (d *Dispatcher) probeLoop(ctx context.Context) {
	ticker := time.NewTicker(KubeAPIProbeEvery / 10)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if d.kube.Probe(ctx, d.countedProbe) {
			d.log.Info("dispatch: the gate kube-api opened after a good probe")
			d.Wake()
		}
	}
}

// countedProbe sends the probe (the namespace read of NamespaceProbe) and
// counts it in plumbline_kube_requests_total (Spec 10.4.5).
func (d *Dispatcher) countedProbe(ctx context.Context) error {
	err := d.probe(ctx)
	CountKubeRequest(d.m, KubeVerbGet, "namespaces", err)
	return err
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// passCounts are the active entries of one pass, updated in memory after
// each claim (Spec 4.9.1).
type passCounts struct {
	total    int
	byPool   map[string]int
	byTenant map[string]int
	// kvByTenant counts the active jobs of each tenant in the pools whose
	// effective depot.kv is not off (kvPools), for the cold-L1 rule
	// (Spec 6.7 step 3).
	kvByTenant map[string]int
	kvPools    map[string]bool
}

func (c *passCounts) add(pool, tenant string, n int) {
	c.total += n
	c.byPool[pool] += n
	c.byTenant[tenant] += n
	if c.kvPools[pool] {
		c.kvByTenant[tenant] += n
	}
}

// pass is one pass of Spec 4.9.1. It returns an error only when the fence
// failed (queue.ErrNotLeader); other errors end the pass with a log line,
// and the next wake-up or poll tries again.
func (d *Dispatcher) pass(ctx context.Context, f queue.Fence) error {
	held := map[string]bool{}
	defer d.setHeld(held)

	// The gauges of the active jobs and the cluster (Spec 10.4.5) come
	// before the gates: active jobs continue while a gate of the scope
	// "all" holds (Spec 4.9.2, Spec 10.1.2), and PlumblineJobStuck reads
	// plumbline_jobs_oldest_active_seconds (Spec 10.5.1).
	capacity := d.capacity()
	checksums := map[string]string{}
	for _, p := range d.pools {
		if sum, ok := d.checksums.Checksum(p.Name); ok {
			checksums[p.Name] = sum
		}
	}
	st, stErr := d.state.Read(ctx, checksums)
	if stErr == nil {
		d.setActive(st.Active)
		d.m.JobsOldestActive.Set(st.OldestActive)
		d.setConfigChecks(st.PoolChecks)
	}

	// The gates of the scope "all" (Spec 4.9.2): the dispatcher does not
	// run the claim (Spec 4.9.5).
	//
	// Design choice: while one of them holds, the pass evaluates no other
	// gate, so the other gates show 0.
	if !d.cfg.Process.DispatchEnabled {
		held[GatePaused] = true
		return nil
	}
	if !d.depot.HTTPReady() {
		held[GateDepotHTTP] = true
		return nil
	}
	if !d.kube.Open() {
		held[GateKubeAPI] = true
		return nil
	}
	if stErr != nil {
		d.log.Warn("dispatch: state read failed; no claim in this pass", "error", stErr.Error())
		return nil
	}

	// Step 1: the active entries by pool and tenant (Spec 3.3.5).
	cctx, cancel := context.WithTimeout(ctx, countTimeout)
	counts, err := d.q.ActiveCounts(cctx, nil)
	cancel()
	if err != nil {
		d.log.Warn("dispatch: count query failed; no claim in this pass", "error", err.Error())
		return nil
	}
	c := passCounts{total: counts.Total, byPool: map[string]int{}, byTenant: map[string]int{},
		kvByTenant: map[string]int{}, kvPools: map[string]bool{}}
	for k, v := range counts.ByPool {
		c.byPool[k] = v
	}
	for k, v := range counts.ByTenant {
		c.byTenant[k] = v
	}
	// The cold-L1 rule applies only in the passes of pools whose effective
	// depot.kv is not off, and only their active jobs count against a cold
	// tenant (Spec 6.7 cold-L1 details; M2 Q-4).
	//
	// Design choice: these counts come from the state read above, not from
	// the count query of Spec 3.3.5, which has no split by tenant and pool.
	// Only this dispatcher makes active rows, so a job end between the two
	// reads can only make the count too high, which holds and never lets
	// more than one job through.
	kvPool := make([]bool, len(d.pools))
	for i, p := range d.pools {
		kvPool[i] = d.cfg.EffectiveDepot(p).KV != "off"
		c.kvPools[p.Name] = kvPool[i]
	}
	for k, v := range st.ActiveTenantPool {
		if c.kvPools[k.Pool] {
			c.kvByTenant[k.Tenant] += v
		}
	}

	// Step 2: the cluster cap (Spec 4.9.3, Spec 5.12.2) is capacity above.

	// Organization gates: rate-hold (a WHERE condition of the claim) and
	// content-limit (the list of the held organizations, Spec 4.9.5).
	if st.RateHold {
		held[GateRateHold] = true
	}
	heldOrgs := d.contentHolds(st.Content)
	if len(heldOrgs) > 0 {
		held[GateContentLimit] = true
	}

	// The pool gates: job-image, config-check and quota (Spec 4.9.2).
	q := d.cluster.Quota()
	if !d.quota.Open() {
		needs := make([]corev1.ResourceList, 0, len(d.needs))
		for _, cl := range classesInUse(d.pools) {
			needs = append(needs, d.needs[cl])
		}
		d.quota.Update(q, needs)
	}
	usable := make([]bool, len(d.pools))
	for i, p := range d.pools {
		switch {
		case !d.images.Supported(p.Name):
			held[GateJobImage] = true
		case !st.PoolChecks[p.Name].GateOpen():
			held[GateConfigCheck] = true
		case !d.quota.Allows(q, d.needs[p.Class]):
			held[GateQuota] = true
		default:
			usable[i] = true
		}
	}

	if c.total >= capacity {
		held[GateClusterCap] = true
		return nil
	}

	// Spec 6.7 "At dispatch": before the claims, read the snapshot of each
	// organization with a due entry and a stale snapshot. A hold that the
	// refresh writes applies to the claims of this pass (a WHERE condition
	// of the claim).
	//
	// Design choice: the refresh runs only when a claim can follow (after
	// the gates of the scope all and the cluster cap), and the gauge of the
	// gate rate-hold shows such a hold from the next pass.
	d.refreshStale(ctx)

	// Steps 3 to 5: claim one entry for each pool with a free slot, in YAML
	// order, until no pool has a free slot or no entry is claimable.
	for {
		claimed := false
		for i, p := range d.pools {
			if !usable[i] {
				continue
			}
			if c.total >= capacity {
				held[GateClusterCap] = true
				return nil
			}
			if c.byPool[p.Name] >= p.MaxConcurrentJobs {
				held[GatePoolCap] = true
				usable[i] = false
				continue
			}
			tenants := d.passingTenants(&c, held, kvPool[i])
			if len(tenants) == 0 {
				usable[i] = false
				continue
			}
			if ctx.Err() != nil {
				return nil // Spec 3.4.2: no new claim after the stop
			}
			filter := poolFilter(p)
			filter.Tenants = tenants
			filter.HeldOrgs = heldOrgs
			job, err := d.q.Claim(ctx, f, filter)
			if errors.Is(err, queue.ErrNotLeader) {
				d.log.Warn("dispatch: the fence failed; the dispatch stops")
				return err
			}
			if err != nil {
				d.log.Warn("dispatch: claim failed; no more claims in this pass", "pool", p.Name, "error", err.Error())
				return nil
			}
			if job == nil {
				usable[i] = false
				continue
			}
			claimed = true
			d.m.Dispatch.WithLabelValues(p.Name, resultClaimed).Inc()
			d.observeWait(p.Name, job)
			c.add(p.Name, job.TenantID, 1)
			d.rate.take(job.TenantID)
			if stop, err := d.start(ctx, f, job, p, &c, &usable[i]); stop {
				if err == nil && !d.kube.Open() {
					held[GateKubeAPI] = true
				}
				return err
			}
			for j, other := range d.pools {
				if !d.quota.Allows(q, d.needs[other.Class]) {
					usable[j] = false
					held[GateQuota] = true
				}
			}
		}
		if !claimed {
			return nil
		}
	}
}

// observeWait exports the job wait time, the seconds from the enqueue to
// the claim: plumbline_job_wait_time and plumbline_job_wait_seconds{pool,
// queue_type} (Spec 10.4.5, EE-205). Both times come from the database
// clock. A claim without the times (zero values) is not observed.
func (d *Dispatcher) observeWait(pool string, job *queue.Claimed) {
	if job.AddedAt.IsZero() || job.ClaimedAt.IsZero() {
		return
	}
	// Design choice: a negative difference (a manual edit of added_at)
	// counts as 0 s.
	w := max(job.ClaimedAt.Sub(job.AddedAt).Seconds(), 0)
	d.m.JobWaitTime.Observe(w)
	d.m.JobWaitSeconds.WithLabelValues(pool, model.Reason(job.Reason).MetricQueueType()).Observe(w)
}

// start hands one claimed entry to the Starter and applies the result to the
// gates and the counts. stop is true if the pass must end; err is
// queue.ErrNotLeader if the fence failed.
func (d *Dispatcher) start(ctx context.Context, f queue.Fence, job *queue.Claimed, p config.Pool,
	c *passCounts, usable *bool) (stop bool, err error) {
	sctx, done := startContext(ctx, d.startGrace)
	res, err := d.starter.Start(sctx, f, job, p.Name)
	done()
	if err != nil {
		if errors.Is(err, queue.ErrNotLeader) {
			d.log.Warn("dispatch: the fence failed in the start; the dispatch stops", "job_id", job.JobID.String())
			return true, err
		}
		// Design choice: the state of the entry is not known; the pass
		// ends and the next pass reads the counts again.
		d.log.Warn("dispatch: start failed", "job_id", job.JobID.String(), "pool", p.Name, "error", err.Error())
		return true, nil
	}
	if label, ok := res.dispatchResult(); ok {
		d.m.Dispatch.WithLabelValues(p.Name, label).Inc()
	}
	switch res {
	case StartOK:
		d.kube.Observe(nil)
	case StartReleasedQuota:
		// Spec 4.9.2: the refusal closes the gate quota. The entry is
		// pending again with not_before 30 s ahead.
		d.quota.Refused()
		c.add(p.Name, job.TenantID, -1)
		d.rate.refund(job.TenantID)
		// Design choice: the pool claims no more in this pass, so a lagging
		// quota status does not give a row of refusals.
		*usable = false
		d.log.Info("dispatch: the ResourceQuota refused a create; the gate quota closes", "job_id", job.JobID.String(), "pool", p.Name)
	case StartReleasedAPI:
		d.kube.Failed()
		c.add(p.Name, job.TenantID, -1)
		d.rate.refund(job.TenantID)
		if !d.kube.Open() {
			d.log.Warn("dispatch: 3 failed calls to the API server in a row; the gate kube-api closes")
			return true, nil
		}
	case StartFailed, StartEnded:
		c.add(p.Name, job.TenantID, -1)
	}
	return false, nil
}

// startContext returns the context of one start (Spec 3.4.2, Spec 5.1.5):
// it does not end with the term context, so a graceful stop waits for the
// start in flight instead of cutting its mint or its creates off. It ends
// grace after the end of the term context, or when done is called.
func startContext(term context.Context, grace time.Duration) (ctx context.Context, done context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(term))
	stop := context.AfterFunc(term, func() {
		t := time.NewTimer(grace)
		defer t.Stop()
		select {
		case <-t.C:
			cancel()
		case <-ctx.Done():
		}
	})
	return ctx, func() {
		stop()
		cancel()
	}
}

// capacity is the effective cluster cap: min(limits.clusterMaxJobs,
// schedulable Kata nodes x limits.perNodeMaxJobs) (Spec 4.9.3, ADR-006).
// It also sets plumbline_job_capacity and plumbline_kata_nodes.
func (d *Dispatcher) capacity() int {
	ready, schedulable := d.cluster.KataNodes()
	capacity := min(d.cfg.Limits.ClusterMaxJobs, schedulable*d.cfg.Limits.PerNodeMaxJobs)
	d.m.JobCapacity.Set(float64(capacity))
	d.m.KataNodes.WithLabelValues("ready").Set(float64(ready))
	d.m.KataNodes.WithLabelValues("schedulable").Set(float64(schedulable))
	return capacity
}

// refreshStale runs the refresh of Spec 6.7 "At dispatch" through the
// governor. The organizations whose call waits after a failed call are left
// out before the limit of MaxStaleOrgs: they send no call, so they must not
// take the slots of the other stale organizations. A failed read of the
// organizations is logged and does not block the claims (Spec 6.9).
func (d *Dispatcher) refreshStale(ctx context.Context) {
	if d.governor == nil {
		return
	}
	orgs, err := d.stale.StaleOrgs(ctx, d.governor.Waiting())
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("dispatch: reading the organizations with a stale rate-limit snapshot failed", "error", err.Error())
		}
		return
	}
	if len(orgs) > MaxStaleOrgs {
		orgs = orgs[:MaxStaleOrgs]
	}
	if len(orgs) > 0 {
		d.governor.RefreshStale(ctx, orgs)
	}
}

// passingTenants returns the tenants that pass the tenant cap, the start
// rate and, in the pass of a pool with depot-kv (kv), the cold-L1 rule
// (Spec 4.9.1 step 3, Spec 4.9.2, Spec 6.7). The cold rule counts only the
// active jobs of the pools with depot-kv: a cold tenant gets one such job,
// and a job of a pool without depot-kv neither waits nor holds it.
func (d *Dispatcher) passingTenants(c *passCounts, held map[string]bool, kv bool) []string {
	down := d.depot.KVDown()
	out := make([]string, 0, len(d.cfg.Tenants))
	for _, t := range d.cfg.Tenants {
		active := c.byTenant[t.ID]
		limit := t.MaxConcurrentJobs
		if down {
			// Spec 6.9: depot-kv down gives the tenant cap times
			// depot.kv.downTenantCapFactor, at least 1.
			limit = max(1, int(float64(limit)*d.cfg.Depot.KV.DownTenantCapFactor))
		}
		switch {
		case active >= limit:
			held[GateTenantCap] = true
		case !d.rate.allow(t.ID):
			held[GateStartRate] = true
		case kv && c.kvByTenant[t.ID] >= 1 && d.depot.Cold(t.ID):
			held[GateDepotKVCold] = true
		default:
			out = append(out, t.ID)
		}
	}
	return out
}

// contentHolds returns the organizations that the gate content-limit holds:
// a sum at or above the threshold in the window of 60 s or of 3600 s
// (Spec 6.7). It also sets plumbline_github_content_creations.
func (d *Dispatcher) contentHolds(content []OrgContent) []int64 {
	cc := d.cfg.RateLimits.GitHub.ContentCreation
	perMinute := float64(cc.PerMinute) * cc.SlowDownAt
	perHour := float64(cc.PerHour) * cc.SlowDownAt
	var heldOrgs []int64
	seen := map[string]bool{}
	for _, o := range content {
		if float64(o.LastMinute) >= perMinute || float64(o.LastHour) >= perHour {
			heldOrgs = append(heldOrgs, o.OrgID)
		}
		d.m.GitHubContentCreations.WithLabelValues(o.Org, "1m").Set(float64(o.LastMinute))
		d.m.GitHubContentCreations.WithLabelValues(o.Org, "1h").Set(float64(o.LastHour))
		seen[o.Org] = true
	}
	// The gate ends without an action when old jobs leave the window: the
	// series of such an organization go away.
	for org := range d.contentOrgs {
		if !seen[org] {
			d.m.GitHubContentCreations.DeleteLabelValues(org, "1m")
			d.m.GitHubContentCreations.DeleteLabelValues(org, "1h")
		}
	}
	d.contentOrgs = seen
	return heldOrgs
}

// setHeld sets plumbline_dispatch_held for each gate (Spec 10.4.5).
//
// Design choice: a gate "holds dispatch" while it is closed for at least
// one scope (one pool, tenant or organization, or all) in the last pass.
func (d *Dispatcher) setHeld(held map[string]bool) {
	for _, g := range Gates {
		v := 0.0
		if held[g] {
			v = 1
		}
		d.m.DispatchHeld.WithLabelValues(g).Set(v)
	}
}

// activeStates are the values of the label state of plumbline_jobs_active.
var activeStates = []model.JobState{model.JobClaimed, model.JobStarting, model.JobRunning, model.JobFinishing}

// setActive sets plumbline_jobs_active{pool,state} (Spec 10.4.5): one
// series for each pool of the YAML file and each active state, and one for
// each other pool that has active entries (a pool of an earlier
// configuration). The series of such a pool go away when it has none.
func (d *Dispatcher) setActive(active map[PoolState]int) {
	extra := map[PoolState]bool{}
	for _, p := range d.pools {
		for _, s := range activeStates {
			d.m.JobsActive.WithLabelValues(p.Name, string(s)).Set(float64(active[PoolState{Pool: p.Name, State: s}]))
		}
	}
	for k, n := range active {
		if d.isPool(k.Pool) {
			continue
		}
		d.m.JobsActive.WithLabelValues(k.Pool, string(k.State)).Set(float64(n))
		extra[k] = true
	}
	for k := range d.activeExtra {
		if !extra[k] {
			d.m.JobsActive.DeleteLabelValues(k.Pool, string(k.State))
		}
	}
	d.activeExtra = extra
}

func (d *Dispatcher) isPool(name string) bool {
	for _, p := range d.pools {
		if p.Name == name {
			return true
		}
	}
	return false
}

// setConfigChecks sets plumbline_config_check_state of each pool with a row
// of its current checksum (Spec 5.16.7).
func (d *Dispatcher) setConfigChecks(states map[string]model.PoolCheckState) {
	for _, p := range d.pools {
		if s, ok := states[p.Name]; ok {
			d.m.SetConfigCheckState(p.Name, string(s))
		}
	}
}

package dispatch

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
)

// The gate values of the metric plumbline_dispatch_held (Spec 4.9.2,
// Spec 10.4.5). The gates time, repository and repository state hold one
// entry or one repository; they are WHERE conditions of the claim and set no
// metric (Spec 4.9.2). The gate leader is the lease itself: only Run, which
// the controller leader calls with its fence for its term, dispatches
// (ADR-004), and each claim runs behind that fence (Spec 4.9.5).
const (
	GateClusterCap   = "cluster-cap"
	GatePoolCap      = "pool-cap"
	GateTenantCap    = "tenant-cap"
	GateStartRate    = "start-rate"
	GateRateHold     = "rate-hold"
	GateContentLimit = "content-limit"
	GateDepotHTTP    = "depot-http"
	GateDepotKVCold  = "depot-kv-cold"
	GateJobImage     = "job-image"
	GateConfigCheck  = "config-check"
	GateKubeAPI      = "kube-api"
	GateQuota        = "quota"
	GatePaused       = "paused"
)

// Gates lists the gate values in the order of Spec 10.4.5.
var Gates = []string{
	GateClusterCap, GatePoolCap, GateTenantCap, GateStartRate, GateRateHold, GateContentLimit,
	GateDepotHTTP, GateDepotKVCold, GateJobImage, GateConfigCheck, GateKubeAPI, GateQuota, GatePaused,
}

// Timings of the gates kube-api and quota (Spec 4.9.2, ADR-026; values initial).
const (
	KubeAPIFailuresToClose = 3                // failed calls in a row that close the gate kube-api
	KubeAPIProbeEvery      = 10 * time.Second // probe interval while the gate kube-api is closed
	QuotaHoldAfterRefusal  = 30 * time.Second // the gate quota stays closed at least this long after a refusal
	// Design choice: Spec 4.9.2 gives no timeout for the probe; it is half
	// of the probe interval, so one probe ends before the next is due.
	kubeProbeTimeout = 5 * time.Second
)

// Clock is the time source of the gates; tests use a fake clock.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// IsAPIUnavailable reports whether err is a failed call to the Kubernetes API
// server in the sense of Spec 4.9.2 and Spec 5.1.5: a timeout, a connection
// error, or an answer 429 or 5xx (ADR-026). The lifecycle controller uses it
// to tell the release case "API server not available" apart.
func IsAPIUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var nerr net.Error
	if errors.As(err, &nerr) {
		return true
	}
	if apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) || apierrors.IsTooManyRequests(err) {
		return true
	}
	var st apierrors.APIStatus
	if errors.As(err, &st) {
		return st.Status().Code >= 500
	}
	return false
}

// IsQuotaRefusal reports whether err is a refusal of the ResourceQuota: an
// answer 403 with a status message that contains "exceeded quota"
// (Spec 5.1.5, ADR-026).
func IsQuotaRefusal(err error) bool {
	if !apierrors.IsForbidden(err) {
		return false
	}
	var st apierrors.APIStatus
	return errors.As(err, &st) && strings.Contains(st.Status().Message, "exceeded quota")
}

// KubeAPIGate is the gate kube-api (Spec 4.9.2, ADR-026). It closes after
// KubeAPIFailuresToClose failed calls in a row to the Kubernetes API server.
// While it is closed, the dispatcher sends one probe each KubeAPIProbeEvery;
// one good probe opens it. It is safe for concurrent use: the lifecycle
// controller reports its other calls with Observe.
type KubeAPIGate struct {
	clock Clock

	mu        sync.Mutex
	failures  int
	closed    bool
	lastProbe time.Time
}

// NewKubeAPIGate returns an open gate. A nil clock is the real clock.
func NewKubeAPIGate(clock Clock) *KubeAPIGate {
	if clock == nil {
		clock = realClock{}
	}
	return &KubeAPIGate{clock: clock}
}

// Observe counts one call to the API server. A failed call (IsAPIUnavailable)
// counts towards the close; each other result is an answer and ends the row
// of failures. An answer does not open a closed gate: only a probe does. A
// call that this process cancelled itself (context.Canceled, also inside the
// *url.Error of client-go) is neither: Spec 4.9.2 counts only a timeout, a
// connection error, or an answer 429 or 5xx.
func (g *KubeAPIGate) Observe(err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	if IsAPIUnavailable(err) {
		g.Failed()
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failures = 0
}

// Failed counts one failed call. The third in a row closes the gate.
func (g *KubeAPIGate) Failed() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failures++
	if !g.closed && g.failures >= KubeAPIFailuresToClose {
		g.closed = true
		// The first probe comes one probe interval after the close.
		g.lastProbe = g.clock.Now()
	}
}

// Open reports whether the gate is open.
func (g *KubeAPIGate) Open() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.closed
}

// ProbeDue reports whether the gate is closed and its next probe is due.
func (g *KubeAPIGate) ProbeDue() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed && !g.clock.Now().Before(g.lastProbe.Add(KubeAPIProbeEvery))
}

// Probe runs probe if a probe is due and opens the gate if the API server
// answered. It reports whether the gate opened. A probe that this process
// cancelled (ctx ended, or context.Canceled) does not open the gate.
//
// Design choice: a probe is good when the API server answered, also with an
// error status below 500 other than 429 (for example 403): the gate is about
// the availability of the server (Spec 10.1.2), not about the namespace.
func (g *KubeAPIGate) Probe(ctx context.Context, probe func(context.Context) error) bool {
	if !g.ProbeDue() {
		return false
	}
	g.mu.Lock()
	g.lastProbe = g.clock.Now()
	g.mu.Unlock()
	pctx, cancel := context.WithTimeout(ctx, kubeProbeTimeout)
	err := probe(pctx)
	cancel()
	if IsAPIUnavailable(err) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	opened := g.closed
	g.closed = false
	g.failures = 0
	return opened
}

// QuotaGate is the gate quota (Spec 4.9.2, Spec 5.12.3, ADR-026). It closes
// when the ResourceQuota refuses a Secret or a Pod create. While it is
// closed, a pool claims only if a Pod of its size class fits hard - used of
// the ResourceQuota status. It opens when the status shows room for a Pod of
// each size class in use and QuotaHoldAfterRefusal passed after the last
// refusal. The dispatcher loop is its only user.
type QuotaGate struct {
	clock       Clock
	closed      bool
	lastRefusal time.Time
}

// NewQuotaGate returns an open gate. A nil clock is the real clock.
func NewQuotaGate(clock Clock) *QuotaGate {
	if clock == nil {
		clock = realClock{}
	}
	return &QuotaGate{clock: clock}
}

// Refused closes the gate: the ResourceQuota refused a create.
func (g *QuotaGate) Refused() {
	g.closed = true
	g.lastRefusal = g.clock.Now()
}

// Open reports whether the gate is open.
func (g *QuotaGate) Open() bool { return !g.closed }

// Update opens a closed gate if the status of q has room for each Pod of
// needs and the hold time after the last refusal passed. A nil q (no status
// read yet) keeps the gate closed.
func (g *QuotaGate) Update(q *corev1.ResourceQuota, needs []corev1.ResourceList) {
	if !g.closed || q == nil || g.clock.Now().Before(g.lastRefusal.Add(QuotaHoldAfterRefusal)) {
		return
	}
	for _, n := range needs {
		if !Fits(q, n) {
			return
		}
	}
	g.closed = false
}

// Allows reports whether a pool with the Pod need n may claim: always while
// the gate is open, else only if n fits the status of q.
func (g *QuotaGate) Allows(q *corev1.ResourceQuota, n corev1.ResourceList) bool {
	if !g.closed {
		return true
	}
	return q != nil && Fits(q, n)
}

// startRate is the gate start-rate of each tenant (Spec 4.9.2, Spec 4.9.3,
// ADR-009): a sliding window of one minute in the memory of the leader. It
// keeps the start times of each tenant and allows a start only while fewer
// than perMinute starts are in the last minute, as the gate table of
// Spec 4.9.2 says. A new term starts with empty windows (design decision of
// Spec 4.9.3).
type startRate struct {
	clock     Clock
	perMinute int
	starts    map[string][]time.Time
}

// startRateWindow is the length of the window of the gate start-rate
// (Spec 4.9.2: "in the last minute").
const startRateWindow = time.Minute

func newStartRate(clock Clock, perMinute int) *startRate {
	return &startRate{clock: clock, perMinute: perMinute, starts: map[string][]time.Time{}}
}

// recent drops the start times of the tenant that are one minute old or
// older and returns the rest, oldest first.
func (s *startRate) recent(tenant string) []time.Time {
	now := s.clock.Now()
	ts := s.starts[tenant]
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= startRateWindow {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(s.starts, tenant)
		return nil
	}
	s.starts[tenant] = ts
	return ts
}

// allow reports whether the tenant has fewer than perMinute starts in the
// last minute.
func (s *startRate) allow(tenant string) bool { return len(s.recent(tenant)) < s.perMinute }

// take records one start of the tenant now.
func (s *startRate) take(tenant string) {
	s.starts[tenant] = append(s.recent(tenant), s.clock.Now())
}

// refund removes the start of a released claim: the newest start time of the
// tenant, which take recorded for that claim just before the start.
//
// Design choice: a release did not start a job (Spec 5.1.5), so it does not
// use up a start of the tenant.
func (s *startRate) refund(tenant string) {
	ts := s.recent(tenant)
	if len(ts) == 0 {
		return
	}
	if len(ts) == 1 {
		delete(s.starts, tenant)
		return
	}
	s.starts[tenant] = ts[:len(ts)-1]
}

// Overhead is the Pod overhead of the RuntimeClass kata-ci (Spec 5.6.2).
type Overhead struct {
	CPU    resource.Quantity
	Memory resource.Quantity
}

// DefaultOverhead is the overhead of kata-ci: 500m CPU and 640Mi memory
// (Spec 5.1.1, Spec 5.6.2).
func DefaultOverhead() Overhead {
	return Overhead{CPU: resource.MustParse("500m"), Memory: resource.MustParse("640Mi")}
}

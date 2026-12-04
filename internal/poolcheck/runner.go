package poolcheck

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// Initial timings (Spec 5.16.5, Spec 5.16.6, Spec 5.10.2, Spec 10.1.2).
const (
	// DefaultCreateRetry is the new try of a create that the quota or the
	// API server refused (Spec 5.16.5: 30 s, initial).
	DefaultCreateRetry = 30 * time.Second
	// DefaultCleanupWait is the limit of the wait until the Pod and the
	// Secret are gone (Spec 5.10.2: 60 s, initial).
	DefaultCleanupWait = 60 * time.Second
	// DefaultCleanupRepeat is the repeat of the delete after that limit
	// (Spec 5.10.2: 30 s, initial).
	DefaultCleanupRepeat = 30 * time.Second
	// DefaultPoll is the period of the loop. Pod events wake it earlier.
	// Design choice: Spec 5.16 gives no period; it is the poll of the
	// dispatcher (dispatch.DefaultPoll).
	DefaultPoll = dispatch.DefaultPoll
	// DefaultEndMargin is added to the deadline of 300 s and maxPending for
	// the limit of a Pod that never ends (see openEnd).
	DefaultEndMargin = 60 * time.Second
)

// DefaultRetries are the delays of the retries of the state error: 1, 5 and
// 15 minutes (Spec 5.16.6, initial). After the third retry the state stays
// error.
func DefaultRetries() []time.Duration {
	return []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}
}

// checkSelector selects the check Pods and Secrets (Spec 5.16.4).
var checkSelector = jobpod.LabelName + "=" + jobpod.NameValue + "," + jobpod.LabelKind + "=" + jobpod.KindValidate

// Timings are the timings of the runner. A zero field gets its default.
type Timings struct {
	Poll          time.Duration   // DefaultPoll
	CreateRetry   time.Duration   // DefaultCreateRetry
	Retries       []time.Duration // nil gives DefaultRetries(); an empty list gives no retry
	CleanupWait   time.Duration   // DefaultCleanupWait
	CleanupRepeat time.Duration   // DefaultCleanupRepeat
	// EndAfter is the limit for a Pod that never ends; zero gives the
	// deadline of the check Pod + limits.maxPending + DefaultEndMargin.
	EndAfter time.Duration
}

// LeaseClock is the part of leader.Elector that the runner uses before a
// Pod create: the lease must be valid with leader.CreateMargin (Spec 5.10.5).
type LeaseClock interface {
	ValidFor(margin time.Duration) bool
}

// APIObserver counts the calls to the Kubernetes API for the gate kube-api:
// *dispatch.KubeAPIGate (Dispatcher.KubeAPI()).
type APIObserver interface {
	Observe(err error)
}

// Options are the inputs of New. Config, Builder, Client, Fencer and Images
// are required.
type Options struct {
	Config  *config.Config
	Builder *jobconfig.Builder
	// Platform is the platform configuration of the adapter for the
	// repository jobconfig.CheckRepository, with the token
	// jobconfig.Redacted (Spec 5.16.2).
	Platform platform.JobPlatformConfig
	Client   kubernetes.Interface
	Fencer   leader.Fencer
	// Images is the image check of Spec 5.3.2: a pool whose image does not
	// pass gets no check (Spec 5.16.2). The runner asks again at each pass,
	// so a pool that was not checked yet gets its check later.
	Images  dispatch.Images
	Lease   LeaseClock          // nil: no lease clock check before a create
	KubeAPI APIObserver         // nil: the calls are not counted
	Metrics *metrics.Controller // nil gives metrics on a private registry
	Log     *slog.Logger        // nil gives slog.Default()
	Timings Timings
	// ProcessStart is the start of the controller process (Spec 5.16.6: "A
	// replica counts as started at its process start"). The controller
	// makes the Runner at its first lease take, which for a standby is
	// later than its process start. Zero gives the time of New.
	ProcessStart time.Time
}

// Runner runs the configuration checks of the pools (Spec 5.16). New
// computes the pool checksums; Rebuild computes them again after a new bot
// identity (Spec 5.16.2); Run is the check loop of one leader term.
type Runner struct {
	cfg     *config.Config
	builder *jobconfig.Builder
	client  kubernetes.Interface
	fencer  leader.Fencer
	images  dispatch.Images
	lease   LeaseClock
	kube    APIObserver
	m       *metrics.Controller
	log     *slog.Logger
	t       Timings
	sums    *Checksums
	running atomic.Bool
	wake    chan struct{} // wakes the loop of Run

	mu    sync.Mutex
	pools []poolInput // replaced as a whole by Rebuild, never changed in place
	gen   int64       // counts the computations of the checksums

	// startedGen is the gen whose start actions of Spec 5.16.3 ran in this
	// process; -1 before the first adoption. The first term of the process
	// resets only the error rows that ended before started (a standby that
	// takes the lease continues the retries, Spec 5.16.6); a later gen (new
	// checksums) resets each error row of the current checksums.
	startedGen atomic.Int64
	started    time.Time // the process start: Options.ProcessStart
}

// New checks the options and computes the checksum of each pool (Spec
// 5.16.2: at each start).
func New(o Options) (*Runner, error) {
	if o.Config == nil || o.Builder == nil || o.Client == nil || o.Fencer == nil || o.Images == nil {
		return nil, errors.New("poolcheck: Config, Builder, Client, Fencer and Images are required")
	}
	if _, ok := o.Config.Limits.Classes["s"]; !ok {
		return nil, errors.New("poolcheck: limits.classes has no class s; a check Pod has the class s (Spec 5.16.4)")
	}
	r := &Runner{
		cfg: o.Config, builder: o.Builder, client: o.Client, fencer: o.Fencer, images: o.Images, lease: o.Lease,
		kube: o.KubeAPI, m: o.Metrics, log: o.Log, t: o.Timings, sums: &Checksums{}, wake: make(chan struct{}, 1),
	}
	r.startedGen.Store(-1)
	if r.started = o.ProcessStart; r.started.IsZero() {
		r.started = time.Now()
	}
	if r.log == nil {
		r.log = slog.Default()
	}
	r.log = r.log.With("component", "poolcheck")
	if r.m == nil {
		m, err := metrics.NewController(prometheus.NewRegistry())
		if err != nil {
			return nil, err
		}
		r.m = m
	}
	if r.t.Poll <= 0 {
		r.t.Poll = DefaultPoll
	}
	if r.t.CreateRetry <= 0 {
		r.t.CreateRetry = DefaultCreateRetry
	}
	if r.t.Retries == nil {
		r.t.Retries = DefaultRetries()
	}
	if r.t.CleanupWait <= 0 {
		r.t.CleanupWait = DefaultCleanupWait
	}
	if r.t.CleanupRepeat <= 0 {
		r.t.CleanupRepeat = DefaultCleanupRepeat
	}
	if r.t.EndAfter <= 0 {
		r.t.EndAfter = time.Duration(jobpod.CheckDeadlineSeconds)*time.Second + o.Config.Limits.MaxPending + DefaultEndMargin
	}
	r.compute(o.Platform)
	return r, nil
}

// compute computes the checksums of the pools with the platform
// configuration plat and reports whether a checksum changed.
func (r *Runner) compute(plat platform.JobPlatformConfig) bool {
	pools, failed := computePools(r.cfg, r.builder, plat)
	for pool, err := range failed {
		r.log.Error("the pool gets no configuration check; its gate config-check stays closed", "pool", pool, "error", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen > 0 && samePools(r.pools, pools) {
		return false
	}
	r.pools = pools
	r.gen++
	r.sums.set(pools)
	return true
}

// samePools reports whether a and b have the same pools and checksums.
func samePools(a, b []poolInput) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].name != b[i].name || a[i].sum != b[i].sum {
			return false
		}
	}
	return true
}

// current returns the pools of the last computation and its gen.
func (r *Runner) current() ([]poolInput, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pools, r.gen
}

// Rebuild computes the pool checksums again with the platform configuration
// plat (Spec 5.16.2, D-5). The controller calls it in the same epoch of the
// lease controller when App Sync stores a new bot user ID or bot login: the
// fixed keys username and gitAuthor hold them (Spec 5.4.1). When a checksum
// changed, the gate config-check of the pool waits for a check of the new
// checksum, and the loop of Run runs the start table of Spec 5.16.3 for the
// new checksums. It reports whether a checksum changed. It is safe for
// concurrent use with Run.
func (r *Runner) Rebuild(plat platform.JobPlatformConfig) bool {
	if !r.compute(plat) {
		return false
	}
	r.log.Info("the pool checksums were computed again after a new bot identity")
	r.poke()
	return true
}

func (r *Runner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Checksums returns the pool checksums for the dispatcher (dispatch.Options.Checksums).
func (r *Runner) Checksums() *Checksums { return r.sums }

// Run is the check loop of one leader term with the fence f. The controller
// calls it from leader.Handler.Lead. The first Run of the process, and the
// loop after each Rebuild, do the start actions of Spec 5.16.3; each Run
// does the adoption of Spec 5.16.6.
// It returns nil when ctx ends and an error that wraps leader.ErrNotLeader
// when a fenced transaction failed: the process lost the lease.
func (r *Runner) Run(ctx context.Context, f leader.Fence) error {
	if !r.running.CompareAndSwap(false, true) {
		return errors.New("poolcheck: Run is already running")
	}
	defer r.running.Store(false)

	factory := informers.NewSharedInformerFactoryWithOptions(r.client, 0,
		informers.WithNamespace(jobpod.Namespace),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = checkSelector }))
	podInformer := factory.Core().V1().Pods()
	inf := podInformer.Informer()
	if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { r.poke() },
		UpdateFunc: func(any, any) { r.poke() },
		DeleteFunc: func(any) { r.poke() },
	}); err != nil {
		return err
	}
	ictx, cancel := context.WithCancel(ctx)
	defer factory.Shutdown()
	defer cancel()
	factory.Start(ictx.Done())
	if !cache.WaitForCacheSync(ictx.Done(), inf.HasSynced) {
		return nil // ctx ended
	}

	t := newTerm(r, f, podInformer.Lister().Pods(jobpod.Namespace))
	ticker := time.NewTicker(r.t.Poll)
	defer ticker.Stop()
	adopted := false
	for {
		var err error
		if adopted {
			if _, gen := r.current(); gen != t.gen {
				// Spec 5.16.3: the start table runs again after each new
				// computation of the checksums.
				adopted = false
			}
		}
		if !adopted {
			if err = t.adopt(ctx); err == nil {
				adopted = true
			}
		}
		if adopted {
			err = t.pass(ctx)
		}
		if err != nil {
			if errors.Is(err, leader.ErrNotLeader) {
				return err
			}
			if ctx.Err() != nil {
				return nil
			}
			r.log.Warn("configuration check pass failed; next try at the next poll", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-r.wake:
		}
	}
}

// fenced runs fn in a fenced transaction of the term.
func (r *Runner) fenced(ctx context.Context, f leader.Fence, fn func(pgx.Tx) error) error {
	return r.fencer.WithFence(ctx, f, fn)
}

// observe counts one Kubernetes API call of the runner in
// plumbline_kube_requests_total (Spec 10.4.5) and reports it to the gate
// kube-api (Spec 4.9.2).
func (r *Runner) observe(verb, resource string, err error) {
	dispatch.CountKubeRequest(r.m, verb, resource, err)
	if r.kube != nil {
		r.kube.Observe(err)
	}
}

// setMetric sets plumbline_config_check_state of the pool (Spec 5.16.7).
func (r *Runner) setMetric(pool string, s model.PoolCheckState) {
	r.m.SetConfigCheckState(pool, string(s))
}

// retryDelay is the delay of the next retry after an error of the attempt
// number attempts (Spec 5.16.6): 1, 5, 15 minutes; ok is false after the
// third retry.
func (r *Runner) retryDelay(attempts int) (time.Duration, bool) {
	i := max(attempts, 1) - 1
	if i >= len(r.t.Retries) {
		return 0, false
	}
	return r.t.Retries[i], true
}

// errorf wraps an error with the pool for the log.
func errorf(pool, what string, err error) error {
	return fmt.Errorf("poolcheck: pool %s: %s: %w", pool, what, err)
}

package poolcheck

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
}

// Runner runs the configuration checks of the pools (Spec 5.16). New
// computes the pool checksums one time; Run is the check loop of one leader
// term.
type Runner struct {
	cfg     *config.Config
	client  kubernetes.Interface
	fencer  leader.Fencer
	images  dispatch.Images
	lease   LeaseClock
	kube    APIObserver
	m       *metrics.Controller
	log     *slog.Logger
	t       Timings
	pools   []poolInput
	sums    *Checksums
	running atomic.Bool
	started atomic.Bool // the start actions of Spec 5.16.3 ran in this process
}

// New checks the options and computes the checksum of each pool (Spec
// 5.16.2: at each start only).
func New(o Options) (*Runner, error) {
	if o.Config == nil || o.Builder == nil || o.Client == nil || o.Fencer == nil || o.Images == nil {
		return nil, errors.New("poolcheck: Config, Builder, Client, Fencer and Images are required")
	}
	if _, ok := o.Config.Limits.Classes["s"]; !ok {
		return nil, errors.New("poolcheck: limits.classes has no class s; a check Pod has the class s (Spec 5.16.4)")
	}
	r := &Runner{
		cfg: o.Config, client: o.Client, fencer: o.Fencer, images: o.Images, lease: o.Lease,
		kube: o.KubeAPI, m: o.Metrics, log: o.Log, t: o.Timings,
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
	pools, failed := computePools(o.Config, o.Builder, o.Platform)
	r.pools = pools
	r.sums = &Checksums{sums: map[string]string{}}
	for _, p := range r.pools {
		r.sums.sums[p.name] = p.sum
	}
	for pool, err := range failed {
		r.log.Error("the pool gets no configuration check; its gate config-check stays closed", "pool", pool, "error", err)
	}
	return r, nil
}

// Checksums returns the pool checksums for the dispatcher (dispatch.Options.Checksums).
func (r *Runner) Checksums() *Checksums { return r.sums }

// Run is the check loop of one leader term with the fence f. The controller
// calls it from leader.Handler.Lead. The first Run of the process does the
// start actions of Spec 5.16.3; each Run does the adoption of Spec 5.16.6.
// It returns nil when ctx ends and an error that wraps leader.ErrNotLeader
// when a fenced transaction failed: the process lost the lease.
func (r *Runner) Run(ctx context.Context, f leader.Fence) error {
	if !r.running.CompareAndSwap(false, true) {
		return errors.New("poolcheck: Run is already running")
	}
	defer r.running.Store(false)

	wake := make(chan struct{}, 1)
	poke := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	factory := informers.NewSharedInformerFactoryWithOptions(r.client, 0,
		informers.WithNamespace(jobpod.Namespace),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = checkSelector }))
	podInformer := factory.Core().V1().Pods()
	inf := podInformer.Informer()
	if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { poke() },
		UpdateFunc: func(any, any) { poke() },
		DeleteFunc: func(any) { poke() },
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
		case <-wake:
		}
	}
}

// fenced runs fn in a fenced transaction of the term.
func (r *Runner) fenced(ctx context.Context, f leader.Fence, fn func(pgx.Tx) error) error {
	return r.fencer.WithFence(ctx, f, fn)
}

func (r *Runner) observe(err error) {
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

package poolcheck

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

const (
	testImage   = "ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	hostRulesFn = "/etc/plumbline/secrets/tenants/coderpunch/host-rules.json"
	ghcrToken   = "ghp_readonlyGHCRtoken0123456789"
)

// baseYAML has two pools, so that a test can check that the pools are
// independent.
const baseYAML = `schemaVersion: 1
platform:
  type: github
  endpoint: https://api.github.com/
github:
  appId: 123456
tenants:
  - id: coderpunch
    orgs: [coderpunch]
    hostRulesFile: ` + hostRulesFn + `
pools:
  - name: default
    class: m
    image: ` + testImage + `
  - name: canary
    class: m
    image: ` + testImage + `
limits:
  clusterMaxJobs: 6
`

// changedYAML has a new layer in the pool default: a new checksum.
var changedYAML = strings.Replace(baseYAML, "  - name: default\n    class: m\n",
	"  - name: default\n    class: m\n    renovateConfig: {onboarding: false}\n", 1)

type memFS map[string]string

func (m memFS) read(p string) ([]byte, error) {
	s, ok := m[p]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	return []byte(s), nil
}

func baseFiles() memFS {
	return memFS{hostRulesFn: `[{"matchHost":"ghcr.io","username":"coderpunch-owner","password":"` + ghcrToken + `"}]`}
}

func checkPlatform() platform.JobPlatformConfig {
	return platform.JobPlatformConfig{
		Platform:  "github",
		Endpoint:  "https://api.github.com/",
		Username:  "coderpunch-plumbline[bot]",
		GitAuthor: "coderpunch-plumbline[bot] <BOT_USER_ID+coderpunch-plumbline[bot]@users.noreply.github.com>",
	}
}

// loadConfig loads yaml with the loader of internal/config and returns the
// configuration and its builder.
func loadConfig(t *testing.T, yaml string, files memFS) (*config.Config, *jobconfig.Builder) {
	t.Helper()
	files["/etc/plumbline/config.yaml"] = yaml
	cfg, problems := config.LoadWith("/etc/plumbline/config.yaml", config.Options{
		Role:     config.RoleCheck,
		Getenv:   func(string) string { return "" },
		Environ:  []string{},
		ReadFile: files.read,
	})
	if cfg == nil {
		t.Fatalf("config load: %v", problems)
	}
	b, err := jobconfig.New(cfg, files.read)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, b
}

type images map[string]bool

func (i images) Supported(pool string) bool { return i == nil || i[pool] }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// testTimings are short timings for the tests. An empty Retries list gives
// no retry.
func testTimings() Timings {
	return Timings{
		Poll:          10 * time.Millisecond,
		CreateRetry:   60 * time.Millisecond,
		Retries:       []time.Duration{50 * time.Millisecond, 50 * time.Millisecond, 50 * time.Millisecond},
		CleanupWait:   time.Second,
		CleanupRepeat: 100 * time.Millisecond,
	}
}

// env is one scratch database, a fake clientset and a lease of the
// controller.
type env struct {
	db     *queuetest.Env
	pool   *pgxpool.Pool
	fencer leader.PoolFencer
	fence  leader.Fence
	client *fake.Clientset

	mu        sync.Mutex
	createErr func(kind, name string) error // refusal of a create, or nil
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := queuetest.New(t)
	pool := db.Pool(dbtest.RoleController)
	v := &env{db: db, pool: pool, fencer: leader.PoolFencer{Pool: pool}, client: fake.NewClientset()}
	v.fence = db.Lease(pool, leader.LeaseController)
	// The fake API server sets no UID; the owner patch needs one.
	v.client.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		ca := a.(k8stesting.CreateAction)
		v.mu.Lock()
		refuse := v.createErr
		v.mu.Unlock()
		meta := ca.GetObject().(metav1.Object)
		if refuse != nil {
			if err := refuse(a.GetResource().Resource, meta.GetName()); err != nil {
				return true, nil, err
			}
		}
		meta.SetUID(types.UID(uuid.NewString()))
		return false, nil, nil
	})
	return v
}

func (v *env) refuseCreates(f func(kind, name string) error) {
	v.mu.Lock()
	v.createErr = f
	v.mu.Unlock()
}

// newLease ends the lease and takes it again: a leader change.
func (v *env) newLease(t *testing.T) leader.Fence {
	t.Helper()
	v.db.ExpireLease(leader.LeaseController)
	v.fence = v.db.Lease(v.pool, leader.LeaseController)
	return v.fence
}

func (v *env) runner(t *testing.T, yaml string, tm Timings, m *metrics.Controller) *Runner {
	t.Helper()
	cfg, b := loadConfig(t, yaml, baseFiles())
	return v.runnerFor(t, cfg, b, tm, m)
}

func (v *env) runnerFor(t *testing.T, cfg *config.Config, b *jobconfig.Builder, tm Timings, m *metrics.Controller) *Runner {
	t.Helper()
	r, err := New(Options{Config: cfg, Builder: b, Platform: checkPlatform(), Client: v.client, Fencer: v.fencer,
		Images: images(nil), Metrics: m, Log: quiet(), Timings: tm})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// run starts Run in a goroutine. stop cancels it and returns its error.
func run(t *testing.T, r *Runner, f leader.Fence) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx, f) }()
	stop = sync.OnceValue(func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			return errors.New("Run did not return after the cancel")
		}
	})
	t.Cleanup(func() { _ = stop() })
	return stop
}

// waitFor polls cond until it is true or 10 s passed.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type rowView struct {
	state    model.PoolCheckState
	attempts int
	exit     *int
	message  *string
}

func (v *env) row(t *testing.T, pool, sum string) (rowView, bool) {
	t.Helper()
	var rv rowView
	err := v.db.Admin.QueryRow(context.Background(), `SELECT state, attempts, exit_code, message
  FROM plumbline.pool_check WHERE pool = $1 AND config_checksum = $2`, pool, sum).
		Scan(&rv.state, &rv.attempts, &rv.exit, &rv.message)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return rv, false
		}
		t.Fatal(err)
	}
	return rv, true
}

// waitRow waits until the row has the state and the attempts.
func (v *env) waitRow(t *testing.T, pool, sum string, state model.PoolCheckState, attempts int) rowView {
	t.Helper()
	var rv rowView
	waitFor(t, "row "+pool+" "+string(state), func() bool {
		var ok bool
		rv, ok = v.row(t, pool, sum)
		return ok && rv.state == state && rv.attempts == attempts
	})
	return rv
}

// waitNoRow waits until the row is gone (D-4).
func (v *env) waitNoRow(t *testing.T, pool, sum string) {
	t.Helper()
	waitFor(t, "no row "+pool+" "+sum[:8], func() bool { _, ok := v.row(t, pool, sum); return !ok })
}

// blockPodDelete refuses the delete of the Pod name until the returned flag
// is false.
func (v *env) blockPodDelete(name string) *atomic.Bool {
	var block atomic.Bool
	block.Store(true)
	v.client.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if block.Load() && a.(k8stesting.DeleteAction).GetName() == name {
			return true, nil, errors.New("test: the delete waits")
		}
		return false, nil, nil
	})
	return &block
}

func (v *env) pod(name string) (*corev1.Pod, bool) {
	p, err := v.client.CoreV1().Pods(jobpod.Namespace).Get(context.Background(), name, metav1.GetOptions{})
	return p, err == nil
}

func (v *env) secret(name string) (*corev1.Secret, bool) {
	s, err := v.client.CoreV1().Secrets(jobpod.Namespace).Get(context.Background(), name, metav1.GetOptions{})
	return s, err == nil
}

func (v *env) waitPod(t *testing.T, name string) *corev1.Pod {
	t.Helper()
	var p *corev1.Pod
	waitFor(t, "Pod "+name, func() bool {
		var ok bool
		p, ok = v.pod(name)
		return ok
	})
	return p
}

// waitGone waits until the Pod and the Secret of name are gone.
func (v *env) waitGone(t *testing.T, name string) {
	t.Helper()
	waitFor(t, "delete of "+name, func() bool {
		_, p := v.pod(name)
		_, s := v.secret(name)
		return !p && !s
	})
}

// setStatus writes the status of the Pod name.
func (v *env) setStatus(t *testing.T, name string, st corev1.PodStatus) {
	t.Helper()
	p, ok := v.pod(name)
	if !ok {
		t.Fatalf("Pod %s does not exist", name)
	}
	p.Status = st
	if _, err := v.client.CoreV1().Pods(jobpod.Namespace).UpdateStatus(context.Background(), p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// endPod ends the container renovate of the Pod with the exit code and the
// termination message.
func (v *env) endPod(t *testing.T, name string, exit int32, msg string) {
	t.Helper()
	phase := corev1.PodSucceeded
	if exit != 0 {
		phase = corev1.PodFailed
	}
	v.setStatus(t, name, corev1.PodStatus{Phase: phase, ContainerStatuses: []corev1.ContainerStatus{{
		Name: jobpod.ContainerName, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exit, Message: msg}},
	}}})
}

// stays checks that cond holds for d.
func stays(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if !cond() {
			t.Fatalf("%s changed", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func gauge(t *testing.T, m *metrics.Controller, pool, state string) float64 {
	t.Helper()
	var d dto.Metric
	if err := m.ConfigCheckState.WithLabelValues(pool, state).Write(&d); err != nil {
		t.Fatal(err)
	}
	return d.GetGauge().GetValue()
}

func counter(t *testing.T, m *metrics.Controller, pool, result string) float64 {
	t.Helper()
	var d dto.Metric
	if err := m.Dispatch.WithLabelValues(pool, result).Write(&d); err != nil {
		t.Fatal(err)
	}
	return d.GetCounter().GetValue()
}

// kubeRequests reads plumbline_kube_requests_total{verb,resource,code}.
func kubeRequests(t *testing.T, m *metrics.Controller, verb, resource, code string) float64 {
	t.Helper()
	var d dto.Metric
	if err := m.KubeRequests.WithLabelValues(verb, resource, code).Write(&d); err != nil {
		t.Fatal(err)
	}
	return d.GetCounter().GetValue()
}

func newMetrics(t *testing.T) *metrics.Controller {
	t.Helper()
	m, err := metrics.NewController(prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// quotaErr is the refusal of the ResourceQuota (Spec 5.1.5, ADR-026).
func quotaErr(kind, name string) error {
	return apierrors.NewForbidden(schema.GroupResource{Resource: kind}, name, errors.New("exceeded quota: plumbline-jobs, requested: pods=1, used: pods=6, limited: pods=6"))
}

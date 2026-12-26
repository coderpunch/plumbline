package governance

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/gauges"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform"
	ghclient "github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
)

// The installations of the fake GitHub: acme and beta.
const (
	instAcme = 101
	instBeta = 102
)

// record is one log line of the recorder.
type record struct {
	msg   string
	attrs map[string]any
}

// recorder is a slog handler that keeps the lines.
type recorder struct {
	mu    sync.Mutex
	lines []record
}

func (r *recorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *recorder) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *recorder) WithGroup(string) slog.Handler            { return r }
func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	l := record{msg: rec.Message, attrs: map[string]any{}}
	rec.Attrs(func(a slog.Attr) bool {
		l.attrs[a.Key] = a.Value.Any()
		return true
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, l)
	return nil
}

// find returns the lines with the message msg.
func (r *recorder) find(msg string) []record {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []record
	for _, l := range r.lines {
		if l.msg == msg {
			out = append(out, l)
		}
	}
	return out
}

// env is one scratch database with the orgs acme and beta, the fake GitHub
// and the GitHub client of the controller (IT-14: "Feed GET /rate_limit
// answers from the fake GitHub").
type env struct {
	t          *testing.T
	e          *queuetest.Env
	ctrl       *pgxpool.Pool
	fence      leader.Fence
	gh         *fakegh.Server
	limiter    platform.RateLimiter
	reg        *prometheus.Registry
	m          *metrics.Controller
	acme, beta int64
	log        *recorder
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := queuetest.New(t)
	ctrl := e.Pool(dbtest.RoleController)
	en := &env{t: t, e: e, ctrl: ctrl, fence: e.Lease(ctrl, leader.LeaseController), log: &recorder{}}
	en.acme, en.beta = e.Org("t1", "acme"), e.Org("t1", "beta")
	e.Exec(`UPDATE plumbline.org SET installation_id = $2 WHERE id = $1`, en.acme, instAcme)
	e.Exec(`UPDATE plumbline.org SET installation_id = $2 WHERE id = $1`, en.beta, instBeta)
	en.gh = fakegh.New(t, fakegh.Config{Installations: []fakegh.Installation{{ID: instAcme, Account: "acme"}, {ID: instBeta, Account: "beta"}}})
	fac, err := ghclient.NewFactory(ghclient.Options{Endpoint: en.gh.Endpoint(), HTTPClient: en.gh.Client()})
	if err != nil {
		t.Fatal(err)
	}
	en.limiter, err = fac.NewRateLimiter(platform.ControllerCredentials{GitHubAppID: en.gh.AppID(), GitHubAppKeyFile: en.gh.WriteKeyFile(t, t.TempDir())})
	if err != nil {
		t.Fatal(err)
	}
	en.reg = prometheus.NewRegistry()
	if en.m, err = metrics.NewController(en.reg); err != nil {
		t.Fatal(err)
	}
	en.m.TakeLease(en.fence.Epoch, metrics.LeaderSets{})
	return en
}

// defaults is rateLimits.github of Spec 9.2.
func defaults() config.GitHubRateLimits {
	return config.Defaults().RateLimits.GitHub
}

func (en *env) governor(cfg config.GitHubRateLimits, mutate func(*Options)) *Governor {
	en.t.Helper()
	o := Options{Config: cfg, DB: en.ctrl, Fencer: leader.PoolFencer{Pool: en.ctrl}, Fence: en.fence,
		Limiter: en.limiter, Gauges: gauges.NewController(en.m), Log: slog.New(en.log)}
	if mutate != nil {
		mutate(&o)
	}
	g, err := New(en.t.Context(), o)
	if err != nil {
		en.t.Fatal(err)
	}
	en.t.Cleanup(g.Wait)
	return g
}

// hold returns org.rate_hold_until, or the zero time.
func (en *env) hold(org int64) time.Time {
	en.t.Helper()
	var until *time.Time
	en.e.Scan(`SELECT rate_hold_until FROM plumbline.org WHERE id = $1`, []any{org}, &until)
	if until == nil {
		return time.Time{}
	}
	return *until
}

// stored returns the stored core remaining of org, or -1 without a row.
func (en *env) stored(org int64) int64 {
	en.t.Helper()
	return en.e.Int(`SELECT coalesce((SELECT (snapshot->'resources'->'core'->>'remaining')::bigint
  FROM plumbline.rate_limit_snapshot WHERE org_id = $1), -1)`, org)
}

// gauge returns the value of one series of name and whether it exists.
func (en *env) gauge(name string, labels map[string]string) (float64, bool) {
	en.t.Helper()
	mfs, err := en.reg.Gather()
	if err != nil {
		en.t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			if labelsMatch(m, labels) {
				return m.GetGauge().GetValue(), true
			}
		}
	}
	return 0, false
}

func labelsMatch(m *dto.Metric, want map[string]string) bool {
	if len(m.GetLabel()) != len(want) {
		return false
	}
	for _, l := range m.GetLabel() {
		if want[l.GetName()] != l.GetValue() {
			return false
		}
	}
	return true
}

// TestLowHold is IT-14 "the hold at 10 %" (FR-GOV-004, FR-GOV-005, Spec 6.7):
// a refresh stores the snapshot of the organization and sets the gauges; core
// or graphql at 10 % or less of its limit holds the organization until the
// reset, with the log line "rate-limit hold" and the EE low-budget warning;
// 11 % does not hold; a later snapshot never makes the hold shorter.
func TestLowHold(t *testing.T) {
	en := newEnv(t)
	g := en.governor(defaults(), nil)
	ctx := t.Context()
	reset := time.Now().Add(40 * time.Minute).Truncate(time.Second)

	// beta at 11 %: no hold, snapshot stored, gauges set.
	en.gh.SetRateLimit(instBeta, fakegh.RateLimitBody(5000, 550, 5000, reset.Unix(), reset.Unix()))
	if err := g.Refresh(ctx, en.beta); err != nil {
		t.Fatal(err)
	}
	if h := en.hold(en.beta); !h.IsZero() {
		t.Errorf("beta at 11 %%: hold until %v, want none", h)
	}
	if got := en.stored(en.beta); got != 550 {
		t.Errorf("stored core remaining of beta %d, want 550", got)
	}
	if v, ok := en.gauge("plumbline_github_rate_remaining", map[string]string{"org": "beta", "resource": "core"}); !ok || v != 550 {
		t.Errorf("plumbline_github_rate_remaining{beta,core} = %v (exists %v), want 550", v, ok)
	}
	if v, _ := en.gauge("plumbline_rate_hold_active", map[string]string{"org": "beta"}); v != 0 {
		t.Errorf("plumbline_rate_hold_active{beta} = %v, want 0", v)
	}

	// acme core at 10 %: hold until the reset of core.
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 500, 5000, reset.Unix(), reset.Add(time.Hour).Unix()))
	if err := g.Refresh(ctx, en.acme); err != nil {
		t.Fatal(err)
	}
	if h := en.hold(en.acme); !h.Equal(reset) {
		t.Errorf("acme at 10 %%: hold until %v, want %v", h, reset)
	}
	if v, _ := en.gauge("plumbline_rate_hold_active", map[string]string{"org": "acme"}); v != 1 {
		t.Errorf("plumbline_rate_hold_active{acme} = %v, want 1", v)
	}
	holds := en.log.find("rate-limit hold")
	if len(holds) != 1 || holds[0].attrs["org"] != "acme" || holds[0].attrs["reason"] != ReasonLowCore {
		t.Errorf("hold lines %+v, want one for acme with reason low-core", holds)
	}
	warns := en.log.find("GitHub rate limit low")
	if len(warns) != 1 {
		t.Fatalf("low-budget warnings %+v, want one (acme)", warns)
	}
	for _, k := range []string{"org", "orgName", "installationId", "limit", "used", "remaining", "reset", "remainingPercent", "thresholdPercent"} {
		if _, ok := warns[0].attrs[k]; !ok {
			t.Errorf("the low-budget warning has no field %s (Spec 6.7 EE fields): %v", k, warns[0].attrs)
		}
	}

	// acme graphql low with a later reset: the hold becomes longer.
	later := reset.Add(20 * time.Minute)
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 4000, 100, reset.Unix(), later.Unix()))
	if err := g.Refresh(ctx, en.acme); err != nil {
		t.Fatal(err)
	}
	if h := en.hold(en.acme); !h.Equal(later) {
		t.Errorf("acme graphql low: hold until %v, want %v", h, later)
	}
	if holds := en.log.find("rate-limit hold"); len(holds) != 2 || holds[1].attrs["reason"] != ReasonLowGraphQL {
		t.Errorf("hold lines %+v, want a second one with reason low-graphql", holds)
	}

	// A good snapshot does not end the hold, and an earlier low reset does
	// not shorten it (Spec 6.7: the UPDATE only extends).
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 0, 5000, reset.Unix(), reset.Unix()))
	if err := g.Refresh(ctx, en.acme); err != nil {
		t.Fatal(err)
	}
	if h := en.hold(en.acme); !h.Equal(later) {
		t.Errorf("after an earlier low reset: hold until %v, want %v", h, later)
	}
	if n := len(en.log.find("rate-limit hold")); n != 2 {
		t.Errorf("%d hold lines, want 2: a write that does not extend logs nothing", n)
	}
}

// TestHoldDisabled is IT-14 for the switch of FR-GOV-004 (Spec 6.7, M2
// Q-54): holdEnabled false gives the EE behavior, a snapshot and the
// low-budget warning but no low hold and no secondary hold.
func TestHoldDisabled(t *testing.T) {
	en := newEnv(t)
	cfg := defaults()
	cfg.HoldEnabled = false
	g := en.governor(cfg, nil)
	reset := time.Now().Add(time.Hour).Unix()
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 10, 10, reset, reset))
	if err := g.Refresh(t.Context(), en.acme); err != nil {
		t.Fatal(err)
	}
	job := uuid.New()
	g.SecondaryHold(t.Context(), job, en.acme, CLIRateLimitExceeded)
	g.AfterJob(job, en.acme, instAcme)
	g.Wait()
	if h := en.hold(en.acme); !h.IsZero() {
		t.Errorf("holdEnabled false: hold until %v, want none", h)
	}
	if got := en.stored(en.acme); got != 10 {
		t.Errorf("stored core remaining %d, want 10", got)
	}
	if n := len(en.log.find("GitHub rate limit low")); n != 2 {
		t.Errorf("%d low-budget warnings, want 2 (EE warns; the refresh and the refresh after the job)", n)
	}
}

// TestRefreshFailure is IT-14 "the refresh" with a failed call (Spec 6.9:
// "Dispatch continues; the last snapshot stays"): the stored snapshot and
// the gauges keep the last values, the hold is unchanged, and the error is
// logged without the token.
func TestRefreshFailure(t *testing.T) {
	en := newEnv(t)
	g := en.governor(defaults(), nil)
	reset := time.Now().Add(time.Hour).Unix()
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 3000, 5000, reset, reset))
	if err := g.Refresh(t.Context(), en.acme); err != nil {
		t.Fatal(err)
	}
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 1, 5000, reset, reset))
	en.gh.SetRateLimitStatus(http.StatusForbidden, "")
	if err := g.Refresh(t.Context(), en.acme); err == nil {
		t.Fatal("Refresh with a 403 answer: no error")
	}
	if got := en.stored(en.acme); got != 3000 {
		t.Errorf("stored core remaining %d, want the last value 3000", got)
	}
	if v, _ := en.gauge("plumbline_github_rate_remaining", map[string]string{"org": "acme", "resource": "core"}); v != 3000 {
		t.Errorf("gauge %v, want the last value 3000", v)
	}
	if h := en.hold(en.acme); !h.IsZero() {
		t.Errorf("hold until %v after a failed call, want none", h)
	}
	fails := en.log.find("GET /rate_limit failed; the last snapshot stays")
	if len(fails) != 1 || fails[0].attrs["org"] != "acme" {
		t.Fatalf("failure lines %+v, want one for acme", fails)
	}
	if text, _ := fails[0].attrs["error"].(string); strings.Contains(text, "ghs_") || strings.Contains(text, "Bearer") {
		t.Errorf("the failure line shows a token: %q", text)
	}
}

// TestSecondaryHold is IT-14 for the secondary limit (Spec 6.7 "Secondary
// limits"): a job with cli_result rate-limit-exceeded holds the
// organization for secondaryHold with the reason secondary; the hold is
// committed when SecondaryHold returns, so the lifecycle can write it before
// the slot of the job is free (M2 round 3); the refresh after the job runs
// too (FR-GOV-005). secondaryHold 0s turns off only the secondary hold;
// monitoringEnabled false keeps it and reads no snapshot. The line
// "rate-limit hold" has the base fields org and job_id of the job that
// caused the hold (Spec 6.7, Spec 10.6; M2 Q-53).
func TestSecondaryHold(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*config.GitHubRateLimits)
		wantHold   bool
		wantCalls  int
		cliResult  string
		wantReason string
	}{
		{"rate-limit-exceeded", nil, true, 1, CLIRateLimitExceeded, ReasonSecondary},
		{"other result", nil, false, 1, "done", ""},
		{"secondaryHold 0s", func(c *config.GitHubRateLimits) { c.SecondaryHold = 0 }, false, 1, CLIRateLimitExceeded, ""},
		{"monitoring off", func(c *config.GitHubRateLimits) { c.MonitoringEnabled = false }, true, 0, CLIRateLimitExceeded, ReasonSecondary},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t)
			cfg := defaults()
			if tc.mutate != nil {
				tc.mutate(&cfg)
			}
			g := en.governor(cfg, nil)
			start := time.Now()
			jobID := uuid.New()
			g.SecondaryHold(t.Context(), jobID, en.acme, tc.cliResult)
			h := en.hold(en.acme) // before AfterJob and Wait: SecondaryHold is synchronous
			g.AfterJob(jobID, en.acme, instAcme)
			g.Wait()
			if tc.wantHold {
				if h.Before(start.Add(cfg.SecondaryHold-time.Second)) || h.After(time.Now().Add(cfg.SecondaryHold+time.Second)) {
					t.Errorf("hold until %v, want about now + %v", h, cfg.SecondaryHold)
				}
				holds := en.log.find("rate-limit hold")
				if len(holds) != 1 || holds[0].attrs["reason"] != tc.wantReason || holds[0].attrs["org"] != "acme" {
					t.Errorf("hold lines %+v, want one for acme with reason %s", holds, tc.wantReason)
				} else if holds[0].attrs["job_id"] != jobID.String() {
					// Spec 6.7: the hold line has the base field job_id
					// where a job caused it (Spec 10.6, M2 Q-53).
					t.Errorf("hold line %+v, want job_id %s of the job that caused the hold", holds[0], jobID)
				}
			} else if !h.IsZero() {
				t.Errorf("hold until %v, want none", h)
			}
			if got := en.gh.RateLimitCalls(instAcme); got != tc.wantCalls {
				t.Errorf("GET /rate_limit calls after the job %d, want %d", got, tc.wantCalls)
			}
		})
	}
}

// TestSecondaryHoldDoesNotShorten: a secondary hold never makes a longer
// low hold shorter (Spec 6.7: the hold UPDATE only extends).
func TestSecondaryHoldDoesNotShorten(t *testing.T) {
	en := newEnv(t)
	g := en.governor(defaults(), nil)
	long := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	en.e.Exec(`UPDATE plumbline.org SET rate_hold_until = $2 WHERE id = $1`, en.acme, long)
	g.SecondaryHold(t.Context(), uuid.New(), en.acme, CLIRateLimitExceeded)
	if h := en.hold(en.acme); !h.Equal(long) {
		t.Errorf("hold until %v, want the longer %v", h, long)
	}
}

// blockingLimiter holds each call until release is closed.
type blockingLimiter struct {
	inner   platform.RateLimiter
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (b *blockingLimiter) RateLimit(ctx context.Context, inst platform.InstallationRef) (platform.RateLimitSnapshot, error) {
	if b.calls.Add(1) == 1 {
		close(b.started)
	}
	<-b.release
	return b.inner.RateLimit(ctx, inst)
}

// TestSingleFlight is the rule of Spec 6.7 "After each job end" (M2 Q-59):
// one call for each organization runs at a time, a second request during a
// call joins it, and a job end never waits for the call.
func TestSingleFlight(t *testing.T) {
	en := newEnv(t)
	bl := &blockingLimiter{inner: en.limiter, started: make(chan struct{}), release: make(chan struct{})}
	g := en.governor(defaults(), func(o *Options) { o.Limiter = bl })
	done := make(chan struct{})
	go func() {
		g.AfterJob(uuid.New(), en.acme, instAcme)
		g.AfterJob(uuid.New(), en.acme, instAcme)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("AfterJob waited for the GET /rate_limit call")
	}
	<-bl.started
	stale := make(chan struct{})
	go func() {
		g.RefreshStale(t.Context(), []int64{en.acme})
		close(stale)
	}()
	time.Sleep(100 * time.Millisecond) // let the joins reach the flight
	close(bl.release)
	<-stale
	g.Wait()
	// The first AfterJob runs the call; the second one and RefreshStale
	// join it, or start a new call after it ended. Never more than one call
	// at a time; here at most two in total.
	if got := bl.calls.Load(); got < 1 || got > 2 {
		t.Errorf("%d calls, want 1 or 2", got)
	}
	if got := en.gh.RateLimitCalls(instAcme); int32(got) != bl.calls.Load() {
		t.Errorf("fake calls %d, limiter calls %d", got, bl.calls.Load())
	}
}

// TestRefreshStale is IT-14 "the stale read" on the governor side
// (FR-GOV-003): RefreshStale reads each given organization, at most
// dispatch.MaxStaleOrgs, and a failed call does not block the others.
func TestRefreshStale(t *testing.T) {
	en := newEnv(t)
	g := en.governor(defaults(), nil)
	en.gh.SetRateLimitStatus(http.StatusForbidden, "") // one of the two calls fails
	g.RefreshStale(t.Context(), []int64{en.acme, en.beta})
	stored := 0
	for _, o := range []int64{en.acme, en.beta} {
		if en.stored(o) >= 0 {
			stored++
		}
	}
	if stored != 1 {
		t.Errorf("%d stored snapshots, want 1 (one call failed)", stored)
	}
	if a, b := en.gh.RateLimitCalls(instAcme), en.gh.RateLimitCalls(instBeta); a != 1 || b != 1 {
		t.Errorf("calls acme %d, beta %d, want 1 each", a, b)
	}

	ids := make([]int64, 0, dispatch.MaxStaleOrgs+5)
	for range dispatch.MaxStaleOrgs + 5 {
		ids = append(ids, en.acme)
	}
	lim := &countingLimiter{}
	g2 := en.governor(defaults(), func(o *Options) { o.Limiter = lim })
	g2.RefreshStale(t.Context(), ids)
	if lim.calls < 1 || lim.calls > dispatch.MaxStaleOrgs {
		t.Errorf("%d calls for %d organizations, want 1 to %d", lim.calls, len(ids), dispatch.MaxStaleOrgs)
	}
}

// TestStaleFence: a governor of an old term writes nothing (Spec 3.4.3).
func TestStaleFence(t *testing.T) {
	en := newEnv(t)
	en.e.ExpireLease(leader.LeaseController)
	en.e.Lease(en.ctrl, leader.LeaseController)
	g := en.governor(defaults(), nil)
	if err := g.Refresh(t.Context(), en.acme); !errors.Is(err, leader.ErrNotLeader) {
		t.Fatalf("Refresh with the old fence: %v, want ErrNotLeader", err)
	}
	if got := en.stored(en.acme); got != -1 {
		t.Errorf("stored snapshot %d with the old fence, want none", got)
	}
}

// TestHoldLoop is IT-14 "the refresh" during a hold (Spec 6.7 "During a
// hold", M2 Q-55, Q-60): at its start the loop loads the gauges from the
// stored snapshots; it refreshes each held organization each interval; a
// timer at the earliest rate_hold_until wakes the dispatcher, and
// plumbline_rate_hold_active goes to 0 at the end of the hold.
func TestHoldLoop(t *testing.T) {
	en := newEnv(t)
	var wakes atomic.Int32
	g := en.governor(defaults(), func(o *Options) { o.Wake = func() { wakes.Add(1) } })
	g.every = 300 * time.Millisecond
	en.e.Exec(`INSERT INTO plumbline.rate_limit_snapshot (org_id, installation_id, snapshot, updated_at)
VALUES ($1, $2, '{"resources":{"core":{"limit":5000,"used":10,"remaining":4990,"reset":1}},"rate":{}}', now())`, en.beta, instBeta)
	en.e.Exec(`UPDATE plumbline.org SET rate_hold_until = now() + interval '2 seconds' WHERE id = $1`, en.acme)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- g.HoldLoop(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("HoldLoop: %v", err)
		}
	}()

	waitFor(t, "the stored snapshot of beta in the gauges", func() bool {
		v, ok := en.gauge("plumbline_github_rate_remaining", map[string]string{"org": "beta", "resource": "core"})
		return ok && v == 4990
	})
	waitFor(t, "the hold gauge of acme at 1", func() bool {
		v, _ := en.gauge("plumbline_rate_hold_active", map[string]string{"org": "acme"})
		return v == 1
	})
	waitFor(t, "a refresh of the held acme", func() bool { return en.gh.RateLimitCalls(instAcme) >= 1 })
	if en.gh.RateLimitCalls(instBeta) != 0 {
		t.Error("the loop refreshed beta, which has no hold")
	}
	waitFor(t, "the wake at the end of the hold", func() bool { return wakes.Load() >= 1 })
	waitFor(t, "the hold gauge of acme at 0", func() bool {
		v, ok := en.gauge("plumbline_rate_hold_active", map[string]string{"org": "acme"})
		return ok && v == 0
	})

	// A new hold wakes the loop at once (no wait for the interval).
	before := wakes.Load()
	en.gh.SetRateLimit(instBeta, fakegh.RateLimitBody(5000, 1, 5000, time.Now().Add(1500*time.Millisecond).Unix()+1, 0))
	if err := g.Refresh(t.Context(), en.beta); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the hold gauge of beta at 1", func() bool {
		v, _ := en.gauge("plumbline_rate_hold_active", map[string]string{"org": "beta"})
		return v == 1
	})
	waitFor(t, "the wake at the end of the hold of beta", func() bool { return wakes.Load() > before })
}

// slowLimiter holds the first GET /rate_limit until release, so that the end
// of a hold passes while HoldLoop refreshes the held organizations.
type slowLimiter struct {
	platform.RateLimiter
	release time.Time
	calls   atomic.Int32
}

func (l *slowLimiter) RateLimit(ctx context.Context, inst platform.InstallationRef) (platform.RateLimitSnapshot, error) {
	if l.calls.Add(1) == 1 {
		select {
		case <-ctx.Done():
			return platform.RateLimitSnapshot{}, ctx.Err()
		case <-time.After(time.Until(l.release)):
		}
	}
	return l.RateLimiter.RateLimit(ctx, inst)
}

// TestHoldLoopEndDuringRefresh (Spec 6.7 "During a hold": a timer at the
// earliest rate_hold_until wakes the dispatcher; review m5s4 integration):
// the hold of acme ends while the loop refreshes acme at a tick. The read
// after the refresh finds no hold and stops the timer, which drops its
// fire; the loop still wakes the dispatcher, once.
func TestHoldLoopEndDuringRefresh(t *testing.T) {
	en := newEnv(t)
	en.e.Exec(`UPDATE plumbline.org SET rate_hold_until = now() + interval '2 seconds' WHERE id = $1`, en.acme)
	lim := &slowLimiter{RateLimiter: en.limiter, release: en.hold(en.acme).Add(500 * time.Millisecond)}
	var wakes atomic.Int32
	g := en.governor(defaults(), func(o *Options) {
		o.Limiter = lim
		o.Wake = func() { wakes.Add(1) }
	})
	g.every = 100 * time.Millisecond

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- g.HoldLoop(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("HoldLoop: %v", err)
		}
	}()

	waitFor(t, "the wake at the end of the hold", func() bool { return wakes.Load() >= 1 })
	if lim.calls.Load() == 0 {
		t.Fatal("the loop sent no GET /rate_limit for the held acme")
	}
	// Three more ticks: the end of one hold gives one wake.
	time.Sleep(3 * g.every)
	if n := wakes.Load(); n != 1 {
		t.Errorf("%d wakes for the end of one hold, want 1", n)
	}
}

// TestHoldDisabledClearsStoredHolds (Spec 6.7 "Switches": holdEnabled false
// turns off the low hold and the secondary hold, the EE behavior; M2 Q-54):
// a hold that was written before the switch was turned off does not hold
// the organization. At the start of the term the hold loop clears the
// stored holds in one fenced write, so the claim query of Spec 6.7 takes
// the organization again and plumbline_rate_hold_active is 0. With
// holdEnabled true a stored hold stays.
func TestHoldDisabledClearsStoredHolds(t *testing.T) {
	cases := []struct {
		name      string
		enabled   bool
		wantHeld  bool
		wantGauge float64
	}{
		{"holdEnabled false clears", false, false, 0},
		{"holdEnabled true keeps", true, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t)
			cfg := defaults()
			cfg.HoldEnabled = tc.enabled
			g := en.governor(cfg, nil)
			until := time.Now().Add(time.Hour).Truncate(time.Second)
			en.e.Exec(`UPDATE plumbline.org SET rate_hold_until = $2 WHERE id = $1`, en.acme, until)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- g.HoldLoop(ctx) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("HoldLoop: %v", err)
				}
			}()
			waitFor(t, "the hold gauge of acme", func() bool {
				v, ok := en.gauge("plumbline_rate_hold_active", map[string]string{"org": "acme"})
				return ok && v == tc.wantGauge
			})
			// The organization part of the claim query of Spec 6.7.
			claimable := en.e.Int(`SELECT count(*) FROM plumbline.org o
 WHERE o.id = $1 AND (o.rate_hold_until IS NULL OR o.rate_hold_until <= now())`, en.acme)
			if held := claimable == 0; held != tc.wantHeld {
				t.Errorf("acme held by the claim query = %v, want %v (hold until %v)", held, tc.wantHeld, en.hold(en.acme))
			}
		})
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestMeasurePerJob is the line "rate-limit delta" of Spec 6.10 step 2 (M2
// Q-53, Q-57): with measurePerJob, the governor reads GET /rate_limit before
// the Pod create and after the Pod end and logs coreUsed and graphqlUsed
// with the base fields job_id and org; the line has neither value when a
// reset changed or without the snapshot before the Pod (a leader change).
// The snapshot before the Pod is not stored.
func TestMeasurePerJob(t *testing.T) {
	en := newEnv(t)
	cfg := defaults()
	cfg.MeasurePerJob = true
	g := en.governor(cfg, nil)
	ctx := t.Context()
	reset := time.Now().Add(time.Hour).Unix()

	job := uuid.New()
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 4000, 4900, reset, reset))
	g.BeforePod(ctx, job, en.acme, instAcme)
	if got := en.stored(en.acme); got != -1 {
		t.Errorf("BeforePod stored a snapshot (%d)", got)
	}
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 3650, 4880, reset, reset))
	g.AfterPod(ctx, job, en.acme, instAcme)

	reset2 := uuid.New()
	g.BeforePod(ctx, reset2, en.acme, instAcme)
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 4999, 4880, reset+3600, reset))
	g.AfterPod(ctx, reset2, en.acme, instAcme)

	adopted := uuid.New() // started before a leader change: no BeforePod
	g.AfterPod(ctx, adopted, en.acme, instAcme)

	lines := en.log.find("rate-limit delta")
	if len(lines) != 3 {
		t.Fatalf("%d delta lines, want 3: %+v", len(lines), lines)
	}
	byJob := map[string]record{}
	for _, l := range lines {
		byJob[l.attrs["job_id"].(string)] = l
	}
	if l := byJob[job.String()]; l.attrs["org"] != "acme" || l.attrs["coreUsed"] != int64(350) || l.attrs["graphqlUsed"] != int64(20) {
		t.Errorf("delta line %+v, want org acme, coreUsed 350, graphqlUsed 20", l.attrs)
	}
	for _, id := range []uuid.UUID{reset2, adopted} {
		l := byJob[id.String()]
		if _, ok := l.attrs["coreUsed"]; ok || l.attrs["org"] != "acme" {
			t.Errorf("delta line of %s %+v, want org acme and no values", id, l.attrs)
		}
		if _, ok := l.attrs["graphqlUsed"]; ok {
			t.Errorf("delta line of %s has graphqlUsed", id)
		}
	}
	if keys := slices.Sorted(maps.Keys(byJob[job.String()].attrs)); !slices.Equal(keys, []string{"coreUsed", "graphqlUsed", "job_id", "org"}) {
		t.Errorf("delta line fields %v", keys)
	}
}

// govClock is a clock that a test moves.
type govClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *govClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *govClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// TestRefreshBackoff (Spec 4.1.2: the client "obeys Retry-After"; Spec
// 4.1.1: ErrRateLimited carries the reset time and "Callers decide on
// retries"; Spec 6.7: GET /rate_limit "can count against your secondary rate
// limit"; Spec 6.9): after a rate-limit answer the governor sends no GET
// /rate_limit for the organization before the reset time of the answer,
// from any caller (the dispatch refresh, the refresh after a job, the
// measurement); after another failure it waits refreshBackoff. The skipped
// calls log no new warning. A good answer ends the wait.
func TestRefreshBackoff(t *testing.T) {
	en := newEnv(t)
	clock := &govClock{t: time.Now()}
	cfg := defaults()
	cfg.MeasurePerJob = true
	g := en.governor(cfg, func(o *Options) { o.Now = clock.now })
	ctx := t.Context()
	reset := time.Now().Add(time.Hour).Unix()
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 3000, 5000, reset, reset))

	// A secondary limit: 403 with Retry-After 120.
	en.gh.SetRateLimitStatus(http.StatusForbidden, "120")
	if err := g.Refresh(ctx, en.acme); !errors.Is(err, platform.ErrRateLimited) {
		t.Fatalf("Refresh with a 403 and Retry-After: %v, want ErrRateLimited", err)
	}
	try := func() {
		_ = g.Refresh(ctx, en.acme)
		g.RefreshStale(ctx, []int64{en.acme})
		g.AfterJob(uuid.New(), en.acme, instAcme)
		g.Wait()
		job := uuid.New()
		g.BeforePod(ctx, job, en.acme, instAcme)
		g.AfterPod(ctx, job, en.acme, instAcme)
	}
	// Spec 6.7 "At dispatch": the organization in its wait is left out of
	// the stale read (Waiting); the other one is not.
	if w := g.Waiting(); !slices.Equal(w, []int64{en.acme}) {
		t.Errorf("Waiting = %v, want [%d]", w, en.acme)
	}
	clock.add(110 * time.Second)
	try()
	if got := en.gh.RateLimitCalls(instAcme); got != 1 {
		t.Fatalf("%d GET /rate_limit calls before the Retry-After time, want 1", got)
	}
	if n := len(en.log.find("GET /rate_limit failed; the last snapshot stays")); n != 1 {
		t.Errorf("%d failure lines, want 1: a skipped call logs no warning", n)
	}
	if got := en.stored(en.acme); got != -1 {
		t.Errorf("stored snapshot %d, want none", got)
	}
	clock.add(15 * time.Second) // past the Retry-After time
	if w := g.Waiting(); len(w) != 0 {
		t.Errorf("Waiting after the Retry-After time = %v, want none", w)
	}
	if err := g.Refresh(ctx, en.acme); err != nil {
		t.Fatalf("Refresh after the Retry-After time: %v", err)
	}
	if got := en.gh.RateLimitCalls(instAcme); got != 2 {
		t.Fatalf("%d calls after the Retry-After time, want 2", got)
	}

	// Another failure (403 without a rate-limit header): refreshBackoff.
	en.gh.SetRateLimitStatus(http.StatusForbidden, "")
	if err := g.Refresh(ctx, en.acme); err == nil || errors.Is(err, platform.ErrRateLimited) {
		t.Fatalf("Refresh with a plain 403: %v", err)
	}
	clock.add(refreshBackoff - time.Second)
	try()
	if got := en.gh.RateLimitCalls(instAcme); got != 3 {
		t.Fatalf("%d calls during refreshBackoff, want 3", got)
	}
	clock.add(2 * time.Second)
	if err := g.Refresh(ctx, en.acme); err != nil {
		t.Fatalf("Refresh after refreshBackoff: %v", err)
	}
	if w := g.Waiting(); len(w) != 0 {
		t.Errorf("Waiting after a good answer = %v, want none", w)
	}
	// A good answer ends the wait: the next call goes out at once.
	if err := g.Refresh(ctx, en.acme); err != nil {
		t.Fatal(err)
	}
	if got := en.gh.RateLimitCalls(instAcme); got != 5 {
		t.Fatalf("%d calls, want 5", got)
	}
	// The other organization is not held back.
	if err := g.Refresh(ctx, en.beta); err != nil {
		t.Fatal(err)
	}
}

// TestMeasureNoStaleSnapshot (Spec 6.10 step 2: "A job attempt without a Pod
// gets no line"; M2 Q-57: no values without a valid snapshot before the Pod
// of this attempt): the snapshot of an attempt that ended without a Pod is
// never used by a later attempt of the same job, also when the BeforePod of
// that later attempt fails; DropBefore forgets it.
func TestMeasureNoStaleSnapshot(t *testing.T) {
	en := newEnv(t)
	cfg := defaults()
	cfg.MeasurePerJob = true
	g := en.governor(cfg, nil)
	ctx := t.Context()
	reset := time.Now().Add(time.Hour).Unix()
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 4000, 4900, reset, reset))

	// Attempt 1 reads the snapshot; its Pod create is refused (no AfterPod).
	// Attempt 2 of the same job: its BeforePod fails (the read of the
	// organization ends with the context), the Pod runs, AfterPod reads.
	job := uuid.New()
	g.BeforePod(ctx, job, en.acme, instAcme)
	done, cancel := context.WithCancel(ctx)
	cancel()
	g.BeforePod(done, job, en.acme, instAcme)
	en.gh.SetRateLimit(instAcme, fakegh.RateLimitBody(5000, 3400, 4880, reset, reset))
	g.AfterPod(ctx, job, en.acme, instAcme)

	// DropBefore: the end of an attempt without a Pod.
	dropped := uuid.New()
	g.BeforePod(ctx, dropped, en.acme, instAcme)
	g.DropBefore(dropped)
	g.AfterPod(ctx, dropped, en.acme, instAcme)

	lines := en.log.find("rate-limit delta")
	if len(lines) != 2 {
		t.Fatalf("%d delta lines, want 2: %+v", len(lines), lines)
	}
	for _, l := range lines {
		if _, ok := l.attrs["coreUsed"]; ok {
			t.Errorf("delta line %+v has values from the snapshot of an earlier attempt", l.attrs)
		}
		if _, ok := l.attrs["graphqlUsed"]; ok {
			t.Errorf("delta line %+v has graphqlUsed", l.attrs)
		}
	}
}

// slowFencer delays each fenced transaction by delay before it runs.
type slowFencer struct {
	inner leader.Fencer
	delay time.Duration
}

func (f slowFencer) WithFence(ctx context.Context, fence leader.Fence, fn func(pgx.Tx) error) error {
	time.Sleep(f.delay)
	return f.inner.WithFence(ctx, fence, fn)
}

// TestSecondaryHoldBeforeReturn (Spec 6.7 "Secondary limits": the
// controller holds the organization when it reads rate-limit-exceeded; Spec
// 3.3.7: the job end wakes the dispatcher): with a slow fenced transaction,
// SecondaryHold returns only after the hold is committed. The lifecycle
// calls it before the write that frees the slot of the job, so no claim of
// the organization can come between the job end and the hold (M2 round 3).
func TestSecondaryHoldBeforeReturn(t *testing.T) {
	en := newEnv(t)
	cfg := defaults()
	g := en.governor(cfg, func(o *Options) {
		o.Fencer = slowFencer{inner: o.Fencer, delay: 300 * time.Millisecond}
	})
	start := time.Now()
	g.SecondaryHold(t.Context(), uuid.New(), en.acme, CLIRateLimitExceeded)
	if h := en.hold(en.acme); h.Before(start.Add(cfg.SecondaryHold - time.Second)) {
		t.Fatalf("hold until %v right after SecondaryHold, want about now + %v", h, cfg.SecondaryHold)
	}
}

package governance

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/gauges"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/lifecycle"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform"
)

// The governor is the rate seam of the dispatcher and the lifecycle
// (M2 plan Sections 2.6 and 2.7).
var (
	_ dispatch.RateGovernor = (*Governor)(nil)
	_ lifecycle.Governance  = (*Governor)(nil)
)

func res(limit, remaining int, reset int64) platform.RateLimitResource {
	return platform.RateLimitResource{Limit: limit, Used: limit - remaining, Remaining: remaining, Reset: reset}
}

// TestHoldUntil checks the hold rule of Spec 6.7 (FR-GOV-004): a hold while
// core or graphql is at or below lowPercent of its limit, until the later
// reset of the low resources; no hold for a reset in the past, a missing
// resource or a limit of 0.
func TestHoldUntil(t *testing.T) {
	now := time.Unix(1_764_417_000, 0)
	coreReset, gqlReset := now.Add(30*time.Minute).Unix(), now.Add(45*time.Minute).Unix()
	snap := func(core, gql platform.RateLimitResource) Snapshot {
		return Snapshot{Resources: map[string]platform.RateLimitResource{"core": core, "graphql": gql}}
	}
	cases := []struct {
		name       string
		s          Snapshot
		lowPercent int
		until      int64
		reason     string
	}{
		{"core at 10 %", snap(res(5000, 500, coreReset), res(5000, 5000, gqlReset)), 10, coreReset, ReasonLowCore},
		{"core at 10.02 %", snap(res(5000, 501, coreReset), res(5000, 5000, gqlReset)), 10, 0, ""},
		{"graphql at 5 %", snap(res(5000, 4000, coreReset), res(5000, 250, gqlReset)), 10, gqlReset, ReasonLowGraphQL},
		{"both low: the later reset", snap(res(5000, 0, coreReset), res(5000, 1, gqlReset)), 10, gqlReset, ReasonLowGraphQL},
		{"both low, core later", snap(res(5000, 0, gqlReset), res(5000, 1, coreReset)), 10, gqlReset, ReasonLowCore},
		{"reset in the past", snap(res(5000, 0, now.Add(-time.Second).Unix()), res(5000, 5000, gqlReset)), 10, 0, ""},
		{"reset now", snap(res(5000, 0, now.Unix()), res(5000, 5000, gqlReset)), 10, 0, ""},
		{"limit 0", snap(res(0, 0, coreReset), res(5000, 5000, gqlReset)), 10, 0, ""},
		{"no resources", Snapshot{}, 10, 0, ""},
		{"lowPercent 0, remaining 0", snap(res(5000, 0, coreReset), res(5000, 5000, gqlReset)), 0, coreReset, ReasonLowCore},
		{"lowPercent 0, remaining 1", snap(res(5000, 1, coreReset), res(5000, 5000, gqlReset)), 0, 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			until, reason := HoldUntil(tc.s, tc.lowPercent, now)
			var want time.Time
			if tc.until != 0 {
				want = time.Unix(tc.until, 0)
			}
			if !until.Equal(want) || reason != tc.reason {
				t.Errorf("HoldUntil = %v %q, want %v %q", until, reason, want, tc.reason)
			}
		})
	}
}

// TestDelta checks the values of the line "rate-limit delta" (Spec 6.10
// step 2, M2 Q-57): the used budget of core and graphql, and no values
// when the reset of either resource changed or a resource is missing.
func TestDelta(t *testing.T) {
	before := Snapshot{Resources: map[string]platform.RateLimitResource{"core": res(5000, 4000, 100), "graphql": res(5000, 4900, 200)}}
	cases := []struct {
		name          string
		after         Snapshot
		core, graphql int
		ok            bool
	}{
		{"same window", Snapshot{Resources: map[string]platform.RateLimitResource{"core": res(5000, 3700, 100), "graphql": res(5000, 4850, 200)}}, 300, 50, true},
		{"core reset changed", Snapshot{Resources: map[string]platform.RateLimitResource{"core": res(5000, 4990, 101), "graphql": res(5000, 4850, 200)}}, 0, 0, false},
		{"graphql reset changed", Snapshot{Resources: map[string]platform.RateLimitResource{"core": res(5000, 3700, 100), "graphql": res(5000, 4999, 201)}}, 0, 0, false},
		{"graphql missing", Snapshot{Resources: map[string]platform.RateLimitResource{"core": res(5000, 3700, 100)}}, 0, 0, false},
	}
	for _, tc := range cases {
		core, gql, ok := Delta(before, tc.after)
		if core != tc.core || gql != tc.graphql || ok != tc.ok {
			t.Errorf("%s: Delta = %d %d %v, want %d %d %v", tc.name, core, gql, ok, tc.core, tc.graphql, tc.ok)
		}
	}
}

// countingLimiter counts the calls; it must not be called in these tests.
type countingLimiter struct {
	mu    sync.Mutex
	calls int
}

func (l *countingLimiter) RateLimit(context.Context, platform.InstallationRef) (platform.RateLimitSnapshot, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	return platform.RateLimitSnapshot{}, nil
}

func newUnitGovernor(t *testing.T, cfg config.GitHubRateLimits, lim platform.RateLimiter) *Governor {
	t.Helper()
	m, err := metrics.NewController(prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(t.Context(), Options{Config: cfg, DB: noDB{}, Fencer: noFencer{}, Limiter: lim,
		Gauges: gauges.NewController(m), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// TestSwitchesOff checks the switches of Spec 6.7 (M2 Q-54) without a
// database: monitoringEnabled false reads no snapshot at dispatch and after
// a job; measurePerJob false reads none around the Pod; holdEnabled false
// writes no secondary hold (noDB fails each read, so any database use would
// show as a call of the limiter after the read or as a panic).
func TestSwitchesOff(t *testing.T) {
	lim := &countingLimiter{}
	g := newUnitGovernor(t, config.GitHubRateLimits{MonitoringEnabled: false, HoldEnabled: false, SecondaryHold: 5 * time.Minute}, lim)
	g.RefreshStale(t.Context(), []int64{1, 2})
	g.SecondaryHold(t.Context(), [16]byte{1}, 1, CLIRateLimitExceeded)
	g.AfterJob([16]byte{1}, 1, 101)
	g.Wait()
	g.BeforePod(t.Context(), [16]byte{1}, 1, 101)
	g.AfterPod(t.Context(), [16]byte{1}, 1, 101)
	if lim.calls != 0 {
		t.Errorf("GET /rate_limit calls %d, want 0", lim.calls)
	}
}

// TestNewRequiresInputs: New refuses a governor without its inputs.
func TestNewRequiresInputs(t *testing.T) {
	if _, err := New(t.Context(), Options{}); err == nil {
		t.Error("New without DB, Fencer, Limiter and Gauges: no error")
	}
}

// noDB fails each read.
type noDB struct{}

func (noDB) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, errNoDB }
func (noDB) QueryRow(context.Context, string, ...any) pgx.Row        { return errRow{} }

type errRow struct{}

func (errRow) Scan(...any) error { return errNoDB }

// noFencer fails each fenced transaction.
type noFencer struct{}

func (noFencer) WithFence(context.Context, leader.Fence, func(pgx.Tx) error) error { return errNoDB }

var errNoDB = errors.New("no database in this test")

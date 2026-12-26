package governance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/gauges"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/platform"
)

// Timings of the refresh (Spec 6.7 "The refresh has these rules").
const (
	// CallTimeout is the deadline of one GET /rate_limit call (Spec 6.7:
	// "Each call has a deadline of 10 s").
	CallTimeout = 10 * time.Second
	// HoldRefreshEvery is the refresh of each held organization (Spec 6.7
	// "During a hold": each 5 min, a constant of the code; M2 Q-55).
	HoldRefreshEvery = 5 * time.Minute
	// writeTimeout bounds the fenced writes of one refresh or hold.
	// Design choice: Spec 6.7 gives no value; it is the 10 s of the other
	// short statements of the controller (queue.WriteTimeout).
	writeTimeout = 10 * time.Second
	// refreshBackoff is the wait after a failed GET /rate_limit call that
	// is not a rate-limit answer (see rateLimit).
	//
	// Design choice: Spec 6.7 and Spec 6.9 give no value. One minute: the
	// dispatcher passes (each 5 s and at each wake) and the job ends then
	// do not call again at once, and the snapshot is still read again well
	// inside the HoldRefreshEvery of a held organization.
	refreshBackoff = time.Minute
	// minWakeWait is the shortest wait of the hold-end timer, so that a
	// clock difference between the controller and PostgreSQL cannot make
	// the loop spin. The dispatcher polls each 5 s anyway (ADR-004).
	minWakeWait = time.Second
)

// Querier is the read side of a database pool (*pgxpool.Pool, pgx.Tx).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Options are the inputs of New. Config, DB, Fencer, Limiter and Gauges are
// required.
type Options struct {
	// Config is rateLimits.github (Spec 9.2).
	Config config.GitHubRateLimits
	// DB reads as the role plumbline_controller (Spec 3.2.12).
	DB Querier
	// Fencer and Fence guard each write of the term (Spec 3.4.3).
	Fencer leader.Fencer
	Fence  leader.Fence
	// Limiter calls GET /rate_limit with the cached installation token of
	// the controller (Spec 6.7, Spec 6.13: internal/httpx DoWithRetry, the
	// context deadline bounds the total wait).
	Limiter platform.RateLimiter
	// Gauges sets the rate-limit gauges of Spec 10.4.5.
	Gauges *gauges.Controller
	// Wake starts a dispatch pass at the end of a hold (Spec 6.7: "A timer
	// at the earliest rate_hold_until wakes the dispatcher"):
	// Dispatcher.Wake. nil gives no wake; the poll of the dispatcher covers
	// it (ADR-004).
	Wake func()
	Now  func() time.Time // nil gives time.Now
	Log  *slog.Logger     // nil gives slog.Default()
}

// Governor is the rate governance of one leader term (Spec 6.7). It
// implements dispatch.RateGovernor and lifecycle.Governance. It is safe for
// concurrent use.
type Governor struct {
	cfg     config.GitHubRateLimits
	db      Querier
	fencer  leader.Fencer
	fence   leader.Fence
	limiter platform.RateLimiter
	gauges  *gauges.Controller
	wake    func()
	now     func() time.Time
	log     *slog.Logger
	term    context.Context
	every   time.Duration // HoldRefreshEvery; a test makes it shorter

	flight  singleflight.Group // one GET /rate_limit for each organization at a time
	wg      sync.WaitGroup     // the work of AfterJob
	changed chan struct{}      // a hold was written: HoldLoop reads the holds again

	mu     sync.Mutex
	before map[uuid.UUID]Snapshot // measurePerJob: the snapshot before the Pod create
	// notBefore is, for each organization, the time before which no GET
	// /rate_limit call goes out after a failed call (rateLimit).
	notBefore map[int64]time.Time
}

// New returns the governor of the term whose context is term. The work of
// AfterJob ends with term; Wait waits for it.
func New(term context.Context, o Options) (*Governor, error) {
	if term == nil || o.DB == nil || o.Fencer == nil || o.Limiter == nil || o.Gauges == nil {
		return nil, errors.New("governance: the term context, DB, Fencer, Limiter and Gauges are required")
	}
	g := &Governor{
		cfg: o.Config, db: o.DB, fencer: o.Fencer, fence: o.Fence, limiter: o.Limiter, gauges: o.Gauges,
		wake: o.Wake, now: o.Now, log: o.Log, term: term, every: HoldRefreshEvery,
		changed: make(chan struct{}, 1), before: map[uuid.UUID]Snapshot{}, notBefore: map[int64]time.Time{},
	}
	if g.wake == nil {
		g.wake = func() {}
	}
	if g.now == nil {
		g.now = time.Now
	}
	if g.log == nil {
		g.log = slog.Default()
	}
	return g, nil
}

// Wait waits for the work that AfterJob started. The controller role calls
// it at the end of the term.
func (g *Governor) Wait() { g.wg.Wait() }

// The statements of the governor. They run as plumbline_controller.
const (
	// orgSQL reads one organization that can run jobs: an org row with an
	// installation that is enabled, not suspended and not removed.
	orgSQL = `SELECT name, installation_id FROM plumbline.org
 WHERE id = $1 AND installation_id IS NOT NULL AND enabled AND NOT suspended AND removed_at IS NULL`

	// snapshotSQL stores the snapshot of one organization (Spec 6.7: table
	// rate_limit_snapshot(org_id, snapshot jsonb, updated_at)).
	snapshotSQL = `INSERT INTO plumbline.rate_limit_snapshot (org_id, installation_id, snapshot, updated_at)
VALUES ($1, $2, $3, now())
ON CONFLICT (org_id) DO UPDATE SET installation_id = EXCLUDED.installation_id,
  snapshot = EXCLUDED.snapshot, updated_at = EXCLUDED.updated_at`

	// holdSQL writes a hold into the organization row; it never makes a
	// hold shorter (Spec 6.7, verbatim with the schema name).
	holdSQL = `UPDATE plumbline.org
   SET rate_hold_until = $2
 WHERE id = $1
   AND (rate_hold_until IS NULL OR rate_hold_until < $2)`

	// holdReadSQL reads the hold of one organization after a write.
	holdReadSQL = `SELECT rate_hold_until FROM plumbline.org WHERE id = $1`

	// clearHoldsSQL removes every stored hold (Spec 6.7 "Switches":
	// holdEnabled false; see clearHolds).
	clearHoldsSQL = `UPDATE plumbline.org SET rate_hold_until = NULL WHERE rate_hold_until IS NOT NULL`

	// holdsSQL reads the hold of each organization that can run jobs.
	holdsSQL = `SELECT id, name, rate_hold_until FROM plumbline.org
 WHERE installation_id IS NOT NULL AND enabled AND NOT suspended AND removed_at IS NULL
 ORDER BY id`
)

// errNoOrg is the result of org for an organization that cannot run jobs.
var errNoOrg = errors.New("governance: the organization has no active installation")

type org struct {
	id           int64
	name         string
	installation int64
}

func (g *Governor) org(ctx context.Context, id int64) (org, error) {
	o := org{id: id}
	err := g.db.QueryRow(ctx, orgSQL, id).Scan(&o.name, &o.installation)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, errNoOrg
	}
	return o, err
}

// Refresh reads GET /rate_limit for one organization, stores the snapshot,
// sets the gauges and writes the low hold (Spec 6.7, FR-GOV-003 to
// FR-GOV-005). One call for each organization runs at a time: a second
// request during a call joins it (Spec 6.7 "After each job end"; M2 Q-59).
// The call has its own deadline of CallTimeout and runs in the term
// context, so a caller that stops waiting does not stop it for the others.
// A failed call keeps the last snapshot (Spec 6.9); the error is logged
// and returned. After a failed call no call goes out for the organization
// until its wait ends (rateLimit); such a refresh returns errWait without a
// log line. An organization without an active installation is no error: it
// is skipped.
func (g *Governor) Refresh(ctx context.Context, orgID int64) error {
	ch := g.flight.DoChan(strconv.FormatInt(orgID, 10), func() (any, error) {
		return nil, g.refresh(orgID)
	})
	select {
	case r := <-ch:
		return r.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *Governor) refresh(orgID int64) error {
	if g.term.Err() != nil {
		return g.term.Err()
	}
	ctx, cancel := context.WithTimeout(g.term, CallTimeout)
	o, err := g.org(ctx, orgID)
	if err != nil {
		cancel()
		if errors.Is(err, errNoOrg) {
			return nil
		}
		g.log.Warn("reading the organization for GET /rate_limit failed", "org_id", orgID, "error", err.Error())
		return err
	}
	s, err := g.rateLimit(ctx, o)
	cancel()
	if err != nil {
		if g.term.Err() == nil && !errors.Is(err, errWait) {
			g.log.Warn("GET /rate_limit failed; the last snapshot stays", "org", o.name, "error", err.Error())
		}
		return err
	}
	g.warnLow(o, s)
	return g.store(o, s)
}

// errWait is the error of a GET /rate_limit call that rateLimit did not
// send: an earlier call of the organization failed and its wait has not
// ended. It is not logged again.
var errWait = errors.New("governance: GET /rate_limit waits after a failed call")

// rateLimit sends GET /rate_limit for the organization, unless an earlier
// call of the organization failed and its wait has not ended (Spec 4.1.2:
// the client "obeys Retry-After"; Spec 4.1.1: ErrRateLimited carries the
// reset time and "Callers decide on retries"; Spec 6.7: the call "can count
// against your secondary rate limit"). Every caller goes through it: the
// refresh at dispatch, after a job and during a hold, and the measurement
// of Spec 6.10. A failed call keeps the last snapshot (Spec 6.9).
//
// Design choice: after a rate-limit answer (platform.RateLimitedError) the
// wait ends at its reset time: Retry-After of a secondary limit, else
// X-RateLimit-Reset. After any other failure, and after a rate-limit answer
// whose reset has passed, it is refreshBackoff. A call that ended because
// the caller's context was cancelled sets no wait. A good answer ends the
// wait.
func (g *Governor) rateLimit(ctx context.Context, o org) (Snapshot, error) {
	now := g.now()
	g.mu.Lock()
	until, waiting := g.notBefore[o.id]
	g.mu.Unlock()
	if waiting && now.Before(until) {
		return Snapshot{}, fmt.Errorf("%w until %s", errWait, until.UTC().Format(time.RFC3339))
	}
	s, err := g.limiter.RateLimit(ctx, platform.InstallationRef{ID: o.installation, Account: o.name})
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case err == nil:
		delete(g.notBefore, o.id)
	case errors.Is(err, context.Canceled):
	default:
		until := now.Add(refreshBackoff)
		var rl *platform.RateLimitedError
		if errors.As(err, &rl) && rl.Reset.After(now) {
			until = rl.Reset
		}
		g.notBefore[o.id] = until
	}
	return s, err
}

// Waiting implements dispatch.RateGovernor: the organizations whose GET
// /rate_limit call waits after a failed call (rateLimit). Such a call is
// not sent, so the refresh at dispatch leaves them out before it applies
// its limit of dispatch.MaxStaleOrgs (Spec 6.7 "At dispatch" and "After a
// failed call", FR-GOV-003).
func (g *Governor) Waiting() []int64 {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []int64
	for id, until := range g.notBefore {
		if now.Before(until) {
			out = append(out, id)
		}
	}
	return out
}

// warnLow logs the low-budget warning of EE (Spec 6.7 table "Low
// threshold"): the percentage of core that remains is at or below
// lowPercent. The line has the base field org of Spec 10.6 and the EE
// fields (M2 Q-53).
func (g *Governor) warnLow(o org, s Snapshot) {
	core, ok := s.Resources["core"]
	if !ok || core.Limit <= 0 || core.Remaining*100 > g.cfg.LowPercent*core.Limit {
		return
	}
	g.log.Warn("GitHub rate limit low", "org", o.name,
		"orgName", o.name, "installationId", o.installation, "limit", core.Limit, "used", core.Used,
		"remaining", core.Remaining, "reset", core.Reset,
		"remainingPercent", float64(core.Remaining)*100/float64(core.Limit), "thresholdPercent", g.cfg.LowPercent)
}

// store writes the snapshot and, with holdEnabled, the low hold of HoldUntil
// in one fenced transaction, then sets the gauges (Spec 6.7). The hold needs
// monitoringEnabled: without it no snapshot is read at all.
func (g *Governor) store(o org, s Snapshot) error {
	body, err := json.Marshal(s)
	if err != nil {
		return err
	}
	now := g.now()
	var until time.Time
	reason := ""
	if g.cfg.HoldEnabled {
		until, reason = HoldUntil(s, g.cfg.LowPercent, now)
	}
	ctx, cancel := context.WithTimeout(g.term, writeTimeout)
	defer cancel()
	written := false
	var end *time.Time
	err = g.fencer.WithFence(ctx, g.fence, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, snapshotSQL, o.id, o.installation, body); err != nil {
			return err
		}
		if !until.IsZero() {
			tag, err := tx.Exec(ctx, holdSQL, o.id, until)
			if err != nil {
				return err
			}
			written = tag.RowsAffected() == 1
		}
		return tx.QueryRow(ctx, holdReadSQL, o.id).Scan(&end)
	})
	if err != nil {
		g.writeFailed("storing the rate-limit snapshot failed; the last snapshot stays", o, err)
		return err
	}
	g.gauges.SetRateSnapshot(o.name, s)
	g.gauges.SetRateHold(o.name, end != nil && end.After(now))
	if written {
		g.log.Warn("rate-limit hold", "org", o.name, "reason", reason, "until", until.UTC())
		g.holdsChanged()
	}
	return nil
}

func (g *Governor) writeFailed(msg string, o org, err error) {
	if g.term.Err() != nil {
		return
	}
	if errors.Is(err, leader.ErrNotLeader) {
		g.log.Warn(msg+": the fence failed", "org", o.name)
		return
	}
	g.log.Warn(msg, "org", o.name, "error", err.Error())
}

// holdsChanged tells HoldLoop to read the holds again. It never blocks.
func (g *Governor) holdsChanged() {
	select {
	case g.changed <- struct{}{}:
	default:
	}
}

// SecondaryHold implements lifecycle.Governance (Spec 6.7 "Secondary
// limits"): for the CLI result rate-limit-exceeded of the job jobID, with
// holdEnabled and a secondaryHold above 0s, it holds the organization for
// rateLimits.github.secondaryHold. It returns when the hold is committed or
// its write failed: the lifecycle calls it before the write that frees the
// slot of the job (Finalize or Retry), so no claim can take that slot for
// the organization before the hold (Spec 6.7 "Secondary limits"; the
// asynchronous part of M2 Q-59 is only the GET /rate_limit call of
// AfterJob). The write has the deadline writeTimeout, never makes a longer
// hold shorter, and is logged and not returned when it fails. The line
// "rate-limit hold" has the base fields org and job_id: the job caused the
// hold (Spec 6.7, Spec 10.6; M2 Q-53).
func (g *Governor) SecondaryHold(ctx context.Context, jobID uuid.UUID, orgID int64, cliResult string) {
	if cliResult != CLIRateLimitExceeded || !g.cfg.HoldEnabled || g.cfg.SecondaryHold <= 0 || g.term.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	o, err := g.org(ctx, orgID)
	if err != nil {
		if !errors.Is(err, errNoOrg) && g.term.Err() == nil {
			g.log.Warn("reading the organization for the secondary hold failed", "org_id", orgID, "error", err.Error())
		}
		return
	}
	now := g.now()
	until := now.Add(g.cfg.SecondaryHold)
	written := false
	var end *time.Time
	err = g.fencer.WithFence(ctx, g.fence, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, holdSQL, o.id, until)
		if err != nil {
			return err
		}
		written = tag.RowsAffected() == 1
		return tx.QueryRow(ctx, holdReadSQL, o.id).Scan(&end)
	})
	if err != nil {
		g.writeFailed("writing the secondary hold failed", o, err)
		return
	}
	g.gauges.SetRateHold(o.name, end != nil && end.After(now))
	if written {
		g.log.Warn("rate-limit hold", "org", o.name, "job_id", jobID.String(), "reason", ReasonSecondary, "until", until.UTC())
		g.holdsChanged()
	}
}

// RefreshStale implements dispatch.RateGovernor (Spec 6.7 "At dispatch",
// FR-GOV-003): before a claim, it reads the snapshot of each given
// organization, at most dispatch.MaxStaleOrgs, at the same time (design
// choice M2 Q-56: the calls run at the same time, so a pass waits at most
// about one deadline). Each call has its
// deadline of CallTimeout. A failed call keeps the last snapshot and does not
// block the claim (Spec 6.9). With monitoringEnabled false it does nothing.
func (g *Governor) RefreshStale(ctx context.Context, orgIDs []int64) {
	if !g.cfg.MonitoringEnabled {
		return
	}
	if len(orgIDs) > dispatch.MaxStaleOrgs {
		orgIDs = orgIDs[:dispatch.MaxStaleOrgs]
	}
	var wg sync.WaitGroup
	for _, id := range orgIDs {
		wg.Go(func() { _ = g.Refresh(ctx, id) })
	}
	wg.Wait()
}

// AfterJob implements lifecycle.Governance (Spec 6.7 "After each job end",
// FR-GOV-005). It returns at once; with monitoringEnabled the refresh of
// the snapshot runs after the conclude in the term context (M2 Q-59). It
// can make a hold longer. The secondary hold is SecondaryHold. jobID and
// installationID are not used: the organization row gives the installation
// of the call, and the refresh is shared with the other callers of the
// organization (single flight).
//
// Design choice: the low hold that the refresh after the job writes does
// not log job_id. The budget, not one job, causes the hold (Spec 6.7:
// job_id "where a job caused it").
func (g *Governor) AfterJob(_ uuid.UUID, orgID, _ int64) {
	if g.term.Err() != nil || !g.cfg.MonitoringEnabled {
		return
	}
	g.wg.Go(func() { _ = g.Refresh(g.term, orgID) })
}

// BeforePod implements lifecycle.Governance (Spec 6.10 step 2): with
// measurePerJob, it reads GET /rate_limit just before the Pod create and
// keeps the snapshot in memory only (Spec 6.10: "The controller does not
// store the snapshot before the Pod create").
//
// Design choice: the measurement depends only on measurePerJob, not on
// monitoringEnabled; it stores no snapshot and writes no hold.
func (g *Governor) BeforePod(ctx context.Context, jobID uuid.UUID, orgID, _ int64) {
	if !g.cfg.MeasurePerJob {
		return
	}
	// M2 Q-57: a snapshot of an earlier attempt of the job (one that ended
	// without a Pod) is never used, also when this read fails.
	g.DropBefore(jobID)
	s, _, err := g.measure(ctx, orgID)
	if err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.before[jobID] = s
}

// DropBefore implements lifecycle.Governance (Spec 6.10 step 2: "A job
// attempt without a Pod gets no line"): it forgets the snapshot that
// BeforePod read for an attempt that ended without a Pod, so that no later
// attempt of the job measures against it (M2 Q-57).
func (g *Governor) DropBefore(jobID uuid.UUID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.before, jobID)
}

// AfterPod implements lifecycle.Governance (Spec 6.10 step 2): with
// measurePerJob, it reads GET /rate_limit just after the Pod end and logs
// one line "rate-limit delta" with the base fields job_id and org and the
// values coreUsed and graphqlUsed. The line has neither value without a
// snapshot before the Pod (a leader change, a failed call), after a failed
// call, or when reset of core or graphql changed (M2 Q-57).
func (g *Governor) AfterPod(ctx context.Context, jobID uuid.UUID, orgID, _ int64) {
	if !g.cfg.MeasurePerJob {
		return
	}
	g.mu.Lock()
	before, ok := g.before[jobID]
	delete(g.before, jobID)
	g.mu.Unlock()
	after, o, err := g.measure(ctx, orgID)
	attrs := []any{"job_id", jobID.String()}
	if o.name != "" {
		attrs = append(attrs, "org", o.name)
	}
	if ok && err == nil {
		if core, graphql, ok := Delta(before, after); ok {
			attrs = append(attrs, "coreUsed", core, "graphqlUsed", graphql)
		}
	}
	g.log.Info("rate-limit delta", attrs...)
}

// measure reads GET /rate_limit for the measurement of Spec 6.10.
func (g *Governor) measure(ctx context.Context, orgID int64) (Snapshot, org, error) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	o, err := g.org(ctx, orgID)
	if err != nil {
		if !errors.Is(err, errNoOrg) {
			g.log.Warn("reading the organization for the rate-limit delta failed", "org_id", orgID, "error", err.Error())
		}
		return Snapshot{}, org{}, err
	}
	s, err := g.rateLimit(ctx, o)
	if err != nil {
		if !errors.Is(err, errWait) {
			g.log.Warn("GET /rate_limit for the rate-limit delta failed", "org", o.name, "error", err.Error())
		}
		return Snapshot{}, o, err
	}
	return s, o, nil
}

// Delta returns the used budget of core and graphql between two snapshots
// (Spec 6.10 step 2). ok is false when a resource is missing in one of them
// or its reset changed: the line then has neither value (M2 Q-57).
func Delta(before, after Snapshot) (coreUsed, graphqlUsed int, ok bool) {
	used := [2]int{}
	for i, name := range []string{"core", "graphql"} {
		b, okB := before.Resources[name]
		a, okA := after.Resources[name]
		if !okB || !okA || a.Reset != b.Reset {
			return 0, 0, false
		}
		used[i] = a.Used - b.Used
	}
	return used[0], used[1], true
}

// HoldLoop is the hold part of the term (Spec 6.7 "During a hold"). At its
// start it loads the rate-limit gauges from the stored snapshots (M2 Q-47).
// Each HoldRefreshEvery it refreshes each held organization (with
// monitoringEnabled). A timer at the earliest rate_hold_until wakes the
// dispatcher (M2 Q-60), and plumbline_rate_hold_active follows the holds.
// With holdEnabled false it first clears the stored holds (clearHolds).
// It returns nil when ctx ends.
func (g *Governor) HoldLoop(ctx context.Context) error {
	cleared := g.cfg.HoldEnabled || g.clearHolds(ctx)
	if err := g.gauges.LoadRate(ctx, g.db, g.now()); err != nil && ctx.Err() == nil {
		g.log.Warn("loading the rate-limit gauges failed", "error", err.Error())
	}
	tick := time.NewTicker(g.every)
	defer tick.Stop()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var held []int64
	var armed time.Time // the hold end of the running timer; zero without one
	for {
		if !cleared {
			cleared = g.clearHolds(ctx)
		}
		ids, next, err := g.syncHolds(ctx)
		switch {
		case err == nil:
			held = ids
			// The timer changes only with the earliest hold end, so the
			// reads at each tick and each new hold do not move it.
			if !next.Equal(armed) {
				// A hold end that passed while the loop refreshed at a
				// tick fired the timer without a receive, and Stop drops
				// that fire. So the loop wakes the dispatcher here (Spec
				// 6.7 "During a hold").
				if !armed.IsZero() && !armed.After(g.now()) {
					g.wake()
				}
				timer.Stop()
				armed = next
				if !next.IsZero() {
					timer.Reset(max(next.Sub(g.now()), minWakeWait))
				}
			}
		case ctx.Err() == nil:
			g.log.Warn("reading the rate-limit holds failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if g.cfg.MonitoringEnabled {
				g.refreshAll(ctx, held)
			}
		case <-timer.C:
			// A hold that is still in the database after its end (a clock
			// difference) arms the timer again after minWakeWait.
			armed = time.Time{}
			g.wake()
		case <-g.changed:
		}
	}
}

// clearHolds removes the stored holds of all organizations in one fenced
// write and reports whether the write was done. HoldLoop calls it at the
// start of a term with holdEnabled false, and again at each turn of the
// loop until it succeeds.
//
// Design choice: Spec 6.7 "Switches" says that holdEnabled false turns off
// the low hold and the secondary hold (the EE behavior), but the claim
// query of Spec 6.7 applies each stored rate_hold_until. A hold written
// before the switch was turned off would hold the organization until its
// old end (up to the reset, about 1 h), with plumbline_rate_hold_active 1.
// No code writes a hold while the switch is off, so one clear for each term
// is enough. With monitoringEnabled false and holdEnabled true no hold is
// cleared: the secondary hold stays, and the row does not keep the reason.
func (g *Governor) clearHolds(ctx context.Context) bool {
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	var n int64
	err := g.fencer.WithFence(wctx, g.fence, func(tx pgx.Tx) error {
		tag, err := tx.Exec(wctx, clearHoldsSQL)
		n = tag.RowsAffected()
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			if errors.Is(err, leader.ErrNotLeader) {
				g.log.Warn("clearing the stored rate-limit holds failed: the fence failed")
			} else {
				g.log.Warn("clearing the stored rate-limit holds failed", "error", err.Error())
			}
		}
		return false
	}
	if n > 0 {
		g.log.Info("rate-limit holds cleared: rateLimits.github.holdEnabled is false", "orgs", n)
	}
	return true
}

// refreshAll refreshes the given organizations at the same time.
func (g *Governor) refreshAll(ctx context.Context, ids []int64) {
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() { _ = g.Refresh(ctx, id) })
	}
	wg.Wait()
}

// syncHolds reads the hold of each organization, sets
// plumbline_rate_hold_active, and returns the held organizations and the
// earliest end of a hold.
func (g *Governor) syncHolds(ctx context.Context) ([]int64, time.Time, error) {
	rows, err := g.db.Query(ctx, holdsSQL)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()
	now := g.now()
	active := map[string]bool{}
	var held []int64
	var next time.Time
	for rows.Next() {
		var id int64
		var name string
		var until *time.Time
		if err := rows.Scan(&id, &name, &until); err != nil {
			return nil, time.Time{}, err
		}
		on := until != nil && until.After(now)
		active[name] = on
		if on {
			held = append(held, id)
			if next.IsZero() || until.Before(next) {
				next = *until
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, time.Time{}, err
	}
	g.gauges.ApplyRateHolds(active)
	return held, next, nil
}

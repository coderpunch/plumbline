// Package appsync is App Sync of the controller leader (Spec 4.2, Spec 4.3):
// it reads the installations and the repositories of the GitHub App
// through platform.Discoverer and writes the org and repo rows, with the
// repository filter, the repository rules, forks, suspend and unsuspend,
// removal and the redelivery of failed webhook deliveries. It also runs the
// start-up tasks of Spec 4.2.7.
//
// GitLab and Bitbucket Data Center (Spec 4.1.7, Spec 4.2.9) are M7: New
// refuses them; their discovery comes as a second Sync implementation
// behind the same task handler.
package appsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/scheduler"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// Options are the dependencies of a Syncer.
type Options struct {
	Config     *config.Config
	Discoverer platform.Discoverer
	// Redeliverer holds the delivery calls of Spec 4.2.6 (GitHub only). nil
	// turns the redelivery step off.
	Redeliverer github.Redeliverer
	Fencer      leader.Fencer
	// Queue must also implement queue.OrgPurger (*queue.PG does).
	Queue   queue.Queue
	Tasks   queue.Tasks
	Metrics *metrics.Controller // optional
	// JobsEnqueued is plumbline_jobs_enqueued_total of metrics.Common,
	// curried with the role (labels reason, result; Spec 10.4.2, EE-045).
	// Optional.
	JobsEnqueued *prometheus.CounterVec
	Log          *slog.Logger
	// OnBot is called after App Sync stored a new bot identity in the
	// platform row (Spec 4.1.2 step 3). The controller computes the pool
	// checksums again in the same epoch (Spec 5.16.2, D-5). nil: no call.
	OnBot func(platform.Bot)
	// Outbox writes the typed events of App Sync (org.installed,
	// org.uninstalled, job.queued, job.finished; Spec 7.9) in the
	// transaction of the change. nil writes none.
	Outbox *events.Outbox
	// Now and Jitter are the clock and the random start spread; tests set
	// them. Jitter returns a uniform random duration in [0, max].
	Now    func() time.Time
	Jitter func(limit time.Duration) time.Duration
}

// Syncer runs App Sync for GitHub (Spec 4.2.2).
type Syncer struct {
	o        Options
	purger   queue.OrgPurger
	filter   *rules.Filter
	resolver *rules.Resolver
}

// New returns a Syncer. It refuses a platform other than github: the
// discovery of Spec 4.2.9 is M7.
func New(o Options) (*Syncer, error) {
	if o.Config == nil || o.Discoverer == nil || o.Fencer == nil || o.Queue == nil || o.Tasks == nil {
		return nil, errors.New("appsync: Config, Discoverer, Fencer, Queue and Tasks are required")
	}
	purger, ok := o.Queue.(queue.OrgPurger)
	if !ok {
		return nil, errors.New("appsync: the Queue does not implement queue.OrgPurger")
	}
	if t := o.Config.Platform.Type; t != "" && t != string(platform.KindGitHub) {
		return nil, fmt.Errorf("appsync: platform %q (Spec 4.2.9): %w", t, platform.ErrNotAvailable)
	}
	f, err := rules.NewFilter(o.Config.Sync.AutodiscoverFilter)
	if err != nil {
		return nil, fmt.Errorf("appsync: sync.autodiscoverFilter: %w", err)
	}
	r, err := rules.NewResolver(o.Config.RepositoryRules)
	if err != nil {
		return nil, fmt.Errorf("appsync: %w", err)
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Jitter == nil {
		o.Jitter = scheduler.Jitter
	}
	return &Syncer{o: o, purger: purger, filter: f, resolver: r}, nil
}

// Request is the scope and the trigger of one App Sync.
type Request struct {
	// Installations limits steps 4 to 8 to these installations (a scoped
	// task app-sync:<installation ID>, or a child of the mode batch). nil
	// means all installations.
	Installations []int64
	// FromWebhook gives the reason repositories-added (Spec 4.2.4).
	FromWebhook bool
	// Startup marks the start-up sync of Spec 4.2.7: with
	// sync.enqueueOnStartup = disabled it enqueues no job.
	Startup bool
	// FireAt is the fire time of a cron fire of the scheduler app-sync: the
	// periodic sync. It writes last_scheduling (step 9), makes the children
	// of the mode batch and runs the redelivery of Spec 4.2.6.
	FireAt *time.Time
	// ParentFireAt is the fire time of the parent of a child of the mode
	// batch (Spec 4.2.5), and TaskID the ID of the child task. They decide
	// whether the child ends the App Sync of that fire (complete).
	ParentFireAt *time.Time
	TaskID       string
}

func (r Request) scoped() bool { return r.Installations != nil }

func (r Request) inScope(id int64) bool {
	if !r.scoped() {
		return true
	}
	for _, x := range r.Installations {
		if x == id {
			return true
		}
	}
	return false
}

// Result counts the work of one sync.
type Result struct {
	Installations int // installations in the list
	Unassigned    []string
	NewOrgs       int
	RemovedOrgs   int
	Repositories  int // repositories in the lists of the synced installations
	NewRepos      int
	RemovedRepos  int
	Enqueued      int
	Purged        int
	Cancels       int
	Children      int // child tasks of the mode batch
	Redelivered   int
}

// orgRow is one org row of an installation.
type orgRow struct {
	id             int64
	name           string
	installationID int64
	suspended      bool
	removed        bool
}

// syncRun is the state of one sync.
type syncRun struct {
	s    *Syncer
	ctx  context.Context
	f    leader.Fence
	req  Request
	res  *Result
	log  *slog.Logger
	errs []error
	// pending holds the enqueue results of the open fenced transaction;
	// they count only after it committed (withFence).
	pending []enqueued
	// purged counts the rows that the purges of the open transaction of
	// orgChange moved; they count in Result.Purged only after the commit.
	purged int
}

// enqueued is the result of one enqueue: the labels reason and result of
// plumbline_jobs_enqueued_total (Spec 10.4.2).
type enqueued struct {
	reason model.Reason
	change string
}

// Handle is the handler of the app-sync task (Spec 4.10.2).
func (s *Syncer) Handle(ctx context.Context, r tasks.Run) error {
	if r.Fence == nil {
		return tasks.Permanent(errors.New("appsync: app-sync runs only on the controller leader"))
	}
	var p tasks.AppSyncPayload
	if err := tasks.Decode(r.Task.Payload, &p); err != nil {
		return tasks.Permanent(err)
	}
	req := Request{FromWebhook: p.FromWebhook, Startup: p.Startup, FireAt: p.FireAt, Installations: p.Installations,
		ParentFireAt: p.ParentFireAt, TaskID: r.Task.ID}
	if p.InstallationID != 0 {
		req.Installations = append(req.Installations, p.InstallationID)
	}
	_, err := s.Sync(ctx, *r.Fence, req)
	return err
}

// Sync runs one App Sync (Spec 4.2.2). Steps 1 to 3 cover all
// installations; steps 4 to 8 apply to each installation of the scope, one
// after the other. A failed list never removes repositories: the
// installation keeps its rows, the other installations go on, and Sync
// returns an error so that the task retries (Spec 4.10.3).
func (s *Syncer) Sync(ctx context.Context, f leader.Fence, req Request) (Result, error) {
	start := s.o.Now()
	var res Result
	run := &syncRun{s: s, ctx: ctx, f: f, req: req, res: &res, log: s.o.Log.With("component", "appsync")}
	err := run.do()
	if err == nil && len(run.errs) > 0 {
		err = errors.Join(run.errs...)
	}
	if s.o.Metrics != nil {
		mode := s.o.Config.Sync.Mode
		if mode == "" {
			mode = "bulk"
		}
		s.o.Metrics.AppSyncDuration.WithLabelValues(mode).Observe(s.o.Now().Sub(start).Seconds())
		if err == nil && run.complete() {
			s.o.Metrics.AppSyncLastSuccess.Set(float64(s.o.Now().Unix()))
		}
	}
	if err != nil {
		return res, err
	}
	run.log.Info("appsync: done", "installations", res.Installations, "newOrgs", res.NewOrgs, "removedOrgs", res.RemovedOrgs,
		"repositories", res.Repositories, "newRepos", res.NewRepos, "removedRepos", res.RemovedRepos,
		"enqueued", res.Enqueued, "purged", res.Purged, "cancels", res.Cancels)
	return res, nil
}

// complete reports whether this sync, which ended without errors, ends one
// App Sync of all installations: the end that
// plumbline_app_sync_last_success_timestamp_seconds shows (Spec 10.4.5,
// Spec 10.5.1 PlumblineAppSyncStale).
//
// Design choice: Spec 10.4.5 says "End of the last App Sync without
// errors" and does not name the syncs that count. An unscoped sync counts
// (the periodic sync of the mode bulk, the start-up sync and its retry
// task). A scoped sync of some installations (a webhook sync) does not.
// The periodic parent of the mode batch (Spec 4.2.5) that inserted
// children does not: the App Sync of its fire ends when its last child
// ends while no child of that fire failed (fireComplete). LastSuccess
// applies the same rule to task_history.
func (r *syncRun) complete() bool {
	switch {
	case r.res.Children > 0:
		return false
	case r.req.ParentFireAt != nil:
		return r.fireComplete()
	default:
		return !r.req.scoped()
	}
}

// fireComplete reports whether this child of the mode batch is the last
// child of its parent fire, and no child of that fire failed. A failed read
// only logs: the gauge then stays, and LastSuccess reads the end at the
// next lease take.
func (r *syncRun) fireComplete() bool {
	var open bool
	err := r.fenced(func(tx pgx.Tx) error {
		return tx.QueryRow(r.ctx, fireOpenSQL, string(model.TaskAppSync), r.req.TaskID, *r.req.ParentFireAt).Scan(&open)
	})
	if err != nil {
		r.log.Warn("appsync: the other children of the batch fire are not known", "error", err)
		return false
	}
	return !open
}

func (r *syncRun) fenced(fn func(tx pgx.Tx) error) error {
	return r.withFence(r.ctx, fn)
}

// withFence runs fn in a fenced transaction. The enqueues of fn count in
// Result.Enqueued and plumbline_jobs_enqueued_total only if the
// transaction committed, so a rolled-back transaction or a lost fence
// counts nothing (Spec 10.4.2).
func (r *syncRun) withFence(ctx context.Context, fn func(tx pgx.Tx) error) error {
	r.pending = r.pending[:0]
	err := r.s.o.Fencer.WithFence(ctx, r.f, fn)
	if err == nil {
		r.res.Enqueued += len(r.pending)
		if m := r.s.o.JobsEnqueued; m != nil {
			for _, e := range r.pending {
				m.WithLabelValues(string(e.reason), e.change).Inc()
			}
		}
	}
	r.pending = r.pending[:0]
	return err
}

// fail records the error of one installation; a failed fence stops the sync.
func (r *syncRun) fail(err error) error {
	if errors.Is(err, leader.ErrNotLeader) || r.ctx.Err() != nil {
		return err
	}
	r.errs = append(r.errs, err)
	return nil
}

func (r *syncRun) do() error {
	cfg := r.s.o.Config
	// Step 1: all pages of GET /app/installations. A failed page fails the
	// whole task before any removal.
	list, err := r.s.o.Discoverer.ListInstallations(r.ctx)
	if err != nil {
		return fmt.Errorf("appsync: list installations: %w", err)
	}
	r.res.Installations = len(list)
	if len(list) > 0 {
		r.botIdentity()
	}
	orgs, err := r.loadOrgs()
	if err != nil {
		return err
	}
	// Step 2, and the rule for an installation without a tenant (ADR-026).
	type item struct {
		inst platform.Installation
		org  *orgRow
		new  bool
	}
	var (
		items       []item
		ids, orgIDs []int64
	)
	listed := map[int64]bool{} // installation IDs of the assigned installations
	kept := map[int64]bool{}   // org rows that step 2 wrote
	for _, in := range list {
		t := cfg.TenantForOrg(in.Ref.Account)
		if t == nil {
			r.res.Unassigned = append(r.res.Unassigned, in.Ref.Account)
			continue
		}
		listed[in.Ref.ID] = true
		o, isNew, err := r.upsertOrg(in, t.ID, orgs[in.Ref.ID])
		if err != nil {
			return err
		}
		items = append(items, item{inst: in, org: o, new: isNew})
		ids, orgIDs = append(ids, in.Ref.ID), append(orgIDs, o.id)
		kept[o.id] = true
	}
	sort.Strings(r.res.Unassigned)
	if r.s.o.Metrics != nil {
		r.s.o.Metrics.AppSyncUnassigned.WithLabelValues().Set(float64(len(r.res.Unassigned)))
	}
	if len(r.res.Unassigned) > 0 {
		r.log.Warn("appsync: installations whose account is in no tenants[].orgs list; no org row is written",
			"accounts", strings.Join(r.res.Unassigned, ","), "count", len(r.res.Unassigned))
	}
	// Step 3: each org row whose installation is not in the list, or whose
	// account left all tenant lists, gets the removal steps (Spec 4.3.5).
	for _, o := range orgs {
		if listed[o.installationID] || kept[o.id] || o.removed {
			continue
		}
		if err := r.removeOrg(o); err != nil {
			return err
		}
	}
	if err := r.cancelRemovedOrgs(); err != nil {
		return err
	}
	if err := r.packageDeleteFailed(r.deleteLeftoverPackages(), "appsync: leftover package index rows not deleted; a later sync deletes them"); err != nil {
		return err
	}
	if !r.req.scoped() && r.req.FireAt != nil && cfg.Sync.Mode == "batch" {
		if err := r.batchChildren(ids, orgIDs); err != nil {
			return err
		}
	} else {
		// Steps 4 to 8 for each installation of the scope.
		for _, it := range items {
			if !r.req.inScope(it.inst.Ref.ID) {
				continue
			}
			if err := r.installation(it.inst, it.org, it.new); err != nil {
				if err := r.fail(err); err != nil {
					return err
				}
			}
		}
	}
	if len(r.errs) > 0 {
		return nil
	}
	// Step 9 (EE-031) for a cron fire of the scheduler app-sync.
	if r.req.FireAt != nil {
		if err := r.fenced(func(tx pgx.Tx) error {
			_, err := tx.Exec(r.ctx, lastSchedulingSQL, string(model.SchedulerAppSync), *r.req.FireAt)
			return err
		}); err != nil {
			return err
		}
		if !r.req.scoped() && cfg.Sync.RedeliverFailed && r.s.o.Redeliverer != nil {
			n, err := r.s.redeliver(r.ctx, r.f)
			r.res.Redelivered = n
			if err != nil {
				if errors.Is(err, leader.ErrNotLeader) {
					return err
				}
				// Design choice: a failed redelivery step does not fail the
				// sync; the next periodic sync lists the deliveries again.
				r.log.Warn("appsync: redelivery of failed deliveries stopped", "error", err)
			}
		}
	}
	return nil
}

// botIdentity repeats step 3 of the start checks of Spec 4.1.2 after the
// first installation exists: it writes the bot identity into the platform
// row if the row has none. A failure only logs: the event map then has no
// bot ID, and the next sync tries again.
func (r *syncRun) botIdentity() {
	var needed bool
	err := r.fenced(func(tx pgx.Tx) error {
		err := tx.QueryRow(r.ctx, botNeededSQL).Scan(&needed)
		if errors.Is(err, pgx.ErrNoRows) {
			needed = false
			return nil
		}
		return err
	})
	if err != nil || !needed {
		return
	}
	bot, err := r.s.o.Discoverer.Bot(r.ctx)
	if err != nil {
		r.log.Warn("appsync: bot identity not resolved", "error", err)
		return
	}
	var stored bool
	if err := r.fenced(func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.ctx, botSQL, bot.UserID, bot.Login)
		stored = tag.RowsAffected() == 1
		return err
	}); err != nil {
		r.log.Warn("appsync: bot identity not written", "error", err)
		return
	}
	if stored && r.s.o.OnBot != nil {
		r.s.o.OnBot(bot)
	}
}

func (r *syncRun) loadOrgs() (map[int64]*orgRow, error) {
	out := map[int64]*orgRow{}
	err := r.fenced(func(tx pgx.Tx) error {
		rows, err := tx.Query(r.ctx, orgsSQL)
		if err != nil {
			return err
		}
		var o orgRow
		_, err = pgx.ForEachRow(rows, []any{&o.id, &o.name, &o.installationID, &o.suspended, &o.removed}, func() error {
			c := o
			out[c.installationID] = &c
			return nil
		})
		return err
	})
	return out, err
}

// upsertOrg is step 2: a new installation gets an org row with the tenant
// that names its account. isNew marks the installation as new for step 7.
func (r *syncRun) upsertOrg(in platform.Installation, tenant string, cur *orgRow) (*orgRow, bool, error) {
	if in.AccountID == 0 {
		return nil, false, fmt.Errorf("appsync: installation %d (%s) has no account ID", in.Ref.ID, in.Ref.Account)
	}
	key := strconv.FormatInt(in.AccountID, 10) // Spec 3.2.4: the account ID as text
	var sel *string
	if in.RepositorySelection != "" {
		sel = &in.RepositorySelection
	}
	o := &orgRow{name: in.Ref.Account, installationID: in.Ref.ID}
	isNew := false
	err := r.fenced(func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.ctx, tenantSQL, tenant); err != nil {
			return err
		}
		if cur != nil {
			o.id, o.suspended = cur.id, cur.suspended
			isNew = cur.removed
		} else {
			err := tx.QueryRow(r.ctx, orgByKeySQL, key).Scan(&o.id, &o.suspended)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				suspended := in.SuspendedAt != nil
				if err := tx.QueryRow(r.ctx, orgInsertSQL, tenant, key, in.Ref.Account, in.Ref.ID, sel, suspended).Scan(&o.id); err != nil {
					return err
				}
				o.suspended = suspended
				isNew = true
				return r.orgEvent(tx, events.TypeOrgInstalled, o.id)
			case err != nil:
				return err
			}
			isNew = true // a reinstall: the installation is new to Plumbline
		}
		// Spec 6.3 rule I9, Spec 4.2.2: a move to another tenant deletes the
		// repository caches of the organization in this transaction. The
		// lock of the repo rows orders the move with the repository cache
		// uploads (design choice M2 Q-43, orgRepoLockSQL).
		if _, err := tx.Exec(r.ctx, orgRepoLockSQL, o.id, tenant); err != nil {
			return err
		}
		if _, err := tx.Exec(r.ctx, orgCacheTenantSQL, o.id, tenant); err != nil {
			return err
		}
		tag, err := tx.Exec(r.ctx, orgUpdateSQL, o.id, tenant, key, in.Ref.Account, in.Ref.ID, sel)
		// Spec 7.9: only a reinstall (a new installation_id) or the return
		// of a removed row writes org.installed (Design choice: M5 Q-46).
		// isNew is the guard: orgUpdateSQL also changes the row of a known
		// installation for a rename, a new repository_selection or a
		// tenant move, and these write no event.
		if err != nil || !isNew || tag.RowsAffected() == 0 {
			return err
		}
		return r.orgEvent(tx, events.TypeOrgInstalled, o.id)
	})
	if err != nil {
		return nil, false, fmt.Errorf("appsync: org of installation %d (%s): %w", in.Ref.ID, in.Ref.Account, err)
	}
	if isNew {
		r.res.NewOrgs++
		r.log.Info("appsync: new installation", "installation", in.Ref.ID, "org", in.Ref.Account, "tenant", tenant)
	}
	return o, isNew, nil
}

// removeOrg: Spec 4.3.5 "Installation not in the list": org.removed_at =
// now, and each repository of the organization gets the removal effect.
// The system stop of the active jobs follows in cancelRemovedOrgs.
func (r *syncRun) removeOrg(o *orgRow) error {
	var removed []int64
	err := r.orgChange(o, func(tx pgx.Tx) error {
		removed = removed[:0]
		rows, err := tx.Query(r.ctx, repoRemoveAllSQL, o.id)
		if err != nil {
			return err
		}
		var id int64
		if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
			removed = append(removed, id)
			return nil
		}); err != nil {
			return err
		}
		if err := r.lockPending(tx, o.id, true); err != nil {
			return err
		}
		ct, err := tx.Exec(r.ctx, orgRemoveSQL, o.id)
		if err != nil {
			return err
		}
		if ct.RowsAffected() > 0 {
			// Spec 7.9: org.uninstalled when the removal changed the row.
			if err := r.orgEvent(tx, events.TypeOrgUninstalled, o.id); err != nil {
				return err
			}
		}
		return r.purge(tx, o.id)
	})
	if err != nil {
		return fmt.Errorf("appsync: removal of org %s: %w", o.name, err)
	}
	r.res.RemovedRepos += len(removed)
	r.res.RemovedOrgs++
	r.log.Info("appsync: installation removed", "installation", o.installationID, "org", o.name)
	return r.packageDeleteFailed(r.deletePackages(removed), "appsync: package index rows of the removed installation not deleted; a later sync deletes them",
		"installation", o.installationID, "org", o.name)
}

// cancelRemovedOrgs requests the system stop with the reason removed for
// each removed organization that still has an active job without a
// job_cancel row (Spec 4.3.5 "Installation not in the list", Spec 3.3.9).
//
// Design choice: the request runs at each sync, not only at the sync that
// removed the organization. The removal and the request are two fenced
// transactions; if the request fails, the task retries (Spec 4.10.3), and
// the retried sync finds the organization already removed. ON CONFLICT DO
// NOTHING of the request makes the repeat safe.
func (r *syncRun) cancelRemovedOrgs() error {
	var ids []int64
	if err := r.fenced(func(tx pgx.Tx) error {
		ids = ids[:0]
		rows, err := tx.Query(r.ctx, removedOrgsActiveSQL)
		if err != nil {
			return err
		}
		var id int64
		_, err = pgx.ForEachRow(rows, []any{&id}, func() error {
			ids = append(ids, id)
			return nil
		})
		return err
	}); err != nil {
		return fmt.Errorf("appsync: active jobs of removed organizations: %w", err)
	}
	for _, id := range ids {
		if err := r.systemCancel(queue.SystemCancelOrg, id, model.CancelRequestRemoved); err != nil {
			return err
		}
	}
	return nil
}

// orgChange runs fn in one fenced transaction: an App Sync change of the
// org row of o that purges the pending jobs of o (removal, suspend, step 8).
//
// Design choice (Spec 3.4.3, Spec 3.3.5): the claim locks the job row,
// then the tenant row, then the org row. fn locks the pending job rows that
// its purge moves (lockPending) before it changes the org row, in the same
// order as the claim. Thus a claim that holds such a job row and waits for
// the org row does not deadlock with App Sync: App Sync waits for the
// short claim, and then the row is no longer pending. A job row that
// becomes pending after lockPending (an enqueue, a release) and that a
// claim takes before the purge can still cause a deadlock (SQLSTATE
// 40P01). PostgreSQL then ends one of the two transactions; if it ends this
// one, orgChange runs fn once again in a new fenced transaction, so that
// the deadlock does not use up an attempt of the app-sync task
// (Spec 4.10.3). fn must give the same result when it runs again: it sets
// its results and does not add to them.
func (r *syncRun) orgChange(o *orgRow, fn func(tx pgx.Tx) error) error {
	err := r.orgChangeOnce(fn)
	if isDeadlock(err) {
		r.log.Warn("appsync: deadlock with a concurrent transaction; the transaction runs again",
			"org", o.name, "error", err)
		err = r.orgChangeOnce(fn)
	}
	return err
}

func (r *syncRun) orgChangeOnce(fn func(tx pgx.Tx) error) error {
	r.purged = 0
	err := r.fenced(fn)
	if err == nil {
		r.res.Purged += r.purged
	}
	r.purged = 0
	return err
}

// isDeadlock reports a deadlock_detected error of PostgreSQL (SQLSTATE 40P01).
func isDeadlock(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == sqlstateDeadlock
}

const sqlstateDeadlock = "40P01"

// lockPending locks the pending job rows of the organization orgID that the
// purge of tx can move: with all, every pending row of the organization
// (see orgChange).
func (r *syncRun) lockPending(tx pgx.Tx, orgID int64, all bool) error {
	_, err := tx.Exec(r.ctx, pendingLockSQL, orgID, all)
	return err
}

// purge runs queue.PurgeOrg in the fenced transaction tx of orgChange
// (Spec 4.3.1, Spec 4.3.4, Spec 4.3.5).
func (r *syncRun) purge(tx pgx.Tx, orgID int64) error {
	n, err := r.s.purger.PurgeOrg(r.ctx, r.f, tx, orgID, model.SystemAppSync)
	if err != nil {
		return err
	}
	r.purged += n
	return nil
}

func (r *syncRun) systemCancel(scope string, id int64, reason model.CancelRequestReason) error {
	n, err := r.s.o.Queue.RequestSystemCancel(r.ctx, r.f, scope, id, string(reason))
	if err != nil {
		return fmt.Errorf("appsync: system cancel of %s %d: %w", scope, id, err)
	}
	r.res.Cancels += n
	return nil
}

// enqueueAllowed reports whether this sync may enqueue jobs: the start-up
// sync with sync.enqueueOnStartup = disabled enqueues none (Spec 4.2.7).
func (r *syncRun) enqueueAllowed() bool {
	return !(r.req.Startup && r.s.o.Config.Sync.EnqueueOnStartup == "disabled")
}

// enqueue adds one App Sync entry with not_before = now + random(0,
// schedulers.spread) (Spec 4.2.4, Spec 4.7.2). tx is the transaction of
// withFence, which counts the result after the commit.
//
// vulnerable is repo.vulnerable_at IS NOT NULL: the remediate boost of
// Spec 4.6 for a schedule-* reason (Design choice: M5 Q-85).
func (r *syncRun) enqueue(ctx context.Context, tx pgx.Tx, repoID int64, fullName string, reason model.Reason, vulnerable bool) error {
	res := r.s.resolver.Resolve(fullName)
	er, err := r.s.o.Queue.Enqueue(ctx, tx, queue.EnqueueRequest{
		RepoID: repoID, Reason: string(reason),
		Priority:    rules.Priority(r.s.o.Config, reason, rules.OrgOf(fullName), res.PriorityOffset, vulnerable),
		Delay:       r.s.o.Jitter(r.s.o.Config.Schedulers.Spread),
		RequestedBy: model.SystemAppSync,
	})
	if err != nil {
		return fmt.Errorf("enqueue of %s: %w", fullName, err)
	}
	r.pending = append(r.pending, enqueued{reason: reason, change: er.Change})
	return nil
}

// installation runs steps 4 to 8 for one installation.
func (r *syncRun) installation(in platform.Installation, o *orgRow, isNew bool) error {
	log := r.log.With("installation", in.Ref.ID, "org", in.Ref.Account)
	// Step 4: suspend (Spec 4.3.4). No token is minted.
	if in.SuspendedAt != nil {
		var changed bool
		err := r.orgChange(o, func(tx pgx.Tx) error {
			if err := r.lockPending(tx, o.id, true); err != nil {
				return err
			}
			ct, err := tx.Exec(r.ctx, orgSuspendSQL, o.id)
			if err != nil {
				return err
			}
			changed = ct.RowsAffected() > 0
			return r.purge(tx, o.id)
		})
		if err != nil {
			return err
		}
		if changed {
			log.Info("appsync: installation suspended")
		}
		return r.systemCancel(queue.SystemCancelOrg, o.id, model.CancelRequestSuspend)
	}
	// Step 5: unsuspend: each enabled repository gets a job with reason
	// unsuspend (Spec 4.3.4).
	//
	// Design choice: the enqueue runs in short fenced transactions of
	// scheduler.BatchSize repositories (Spec 3.4.3), before the transaction
	// that clears org.suspended. A failure between them leaves the flag set,
	// so the next sync repeats the unsuspend (the enqueue is an upsert), and
	// no unsuspend entry is lost. The dispatcher skips the organization until
	// the flag is clear.
	if o.suspended {
		if r.enqueueAllowed() {
			if err := r.enqueueAll(&o.id, model.ReasonUnsuspend); err != nil {
				return err
			}
		}
		if err := r.fenced(func(tx pgx.Tx) error {
			_, err := tx.Exec(r.ctx, orgUnsuspendSQL, o.id)
			return err
		}); err != nil {
			return err
		}
		o.suspended = false
		log.Info("appsync: installation unsuspended")
	}
	if !isNew {
		// Spec 4.2.4 "an installation that is new to Plumbline".
		//
		// Design choice: the installation is also new while no complete
		// repository list of its organization ended at or after
		// org.installed_at (org.repos_listed_at, which step 8 sets): the
		// sync that inserted the row, or wrote the row of a reinstall, ended
		// before the end of step 7, or a batch child runs after the parent
		// wrote the row. An installation that Plumbline knows is not new
		// after one complete list, also when the list had no repository or
		// all its repositories are removed.
		if err := r.fenced(func(tx pgx.Tx) error {
			return tx.QueryRow(r.ctx, orgNewSQL, o.id).Scan(&isNew)
		}); err != nil {
			return err
		}
	}
	reason := model.ReasonRepositoriesAddedSync
	switch {
	case isNew:
		reason = model.ReasonInstalled
	case r.req.FromWebhook:
		reason = model.ReasonRepositoriesAdded
	}
	// Steps 6 and 7: all pages of GET /installation/repositories with a
	// token of metadata: read; each page is one fenced transaction.
	seen := []string{}
	err := r.s.o.Discoverer.ListRepositories(r.ctx, in.Ref, func(page []platform.Repository) error {
		return r.fenced(func(tx pgx.Tx) error {
			for _, repo := range page {
				seen = append(seen, strconv.FormatInt(repo.PlatformID, 10))
				if err := r.upsertRepo(tx, o, repo, reason, log); err != nil {
					return err
				}
			}
			return nil
		})
	})
	if err != nil {
		// Data-safety rule of Spec 4.2.2: no step 8 after a failed list.
		return fmt.Errorf("appsync: repositories of installation %d (%s): %w", in.Ref.ID, in.Ref.Account, err)
	}
	r.res.Repositories += len(seen)
	// Step 8: each repo row of the installation that is not in the list is
	// removed (Spec 4.3.5), and each removed repository with an active job
	// gets the system stop with the reason removed.
	//
	// Design choice: the stop covers each removed repository of the
	// organization with an active job without a job_cancel row, not only
	// the rows that this sync removed: the removal and the request are two
	// fenced transactions, and the sync that retries a failed request
	// (Spec 4.10.3) finds the row already removed (see cancelRemovedOrgs).
	var (
		removed    []string
		removedIDs []int64
		cancel     []int64
	)
	err = r.orgChange(o, func(tx pgx.Tx) error {
		removed, removedIDs, cancel = removed[:0], removedIDs[:0], cancel[:0]
		rows, err := tx.Query(r.ctx, repoRemoveSQL, o.id, seen)
		if err != nil {
			return err
		}
		var (
			id   int64
			name string
		)
		if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error {
			removed, removedIDs = append(removed, name), append(removedIDs, id)
			return nil
		}); err != nil {
			return err
		}
		rows, err = tx.Query(r.ctx, removedReposActiveSQL, o.id)
		if err != nil {
			return err
		}
		if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
			cancel = append(cancel, id)
			return nil
		}); err != nil {
			return err
		}
		if err := r.lockPending(tx, o.id, false); err != nil {
			return err
		}
		if _, err := tx.Exec(r.ctx, orgEnabledSQL, o.id); err != nil {
			return err
		}
		// The list of steps 6 and 7 is complete: the installation is known
		// (Spec 4.2.4, see orgNewSQL).
		if _, err := tx.Exec(r.ctx, orgListedSQL, o.id); err != nil {
			return err
		}
		// Excluded, archived, disabled and removed repositories lose their pending entry.
		return r.purge(tx, o.id)
	})
	if err != nil {
		return err
	}
	for _, name := range removed {
		log.Info("appsync: repository removed", "repo", name)
	}
	r.res.RemovedRepos += len(removed)
	for _, id := range cancel {
		if err := r.systemCancel(queue.SystemCancelRepo, id, model.CancelRequestRemoved); err != nil {
			return err
		}
	}
	return r.packageDeleteFailed(r.deletePackages(removedIDs), "appsync: package index rows of removed repositories not deleted; a later sync deletes them",
		"installation", in.Ref.ID, "org", in.Ref.Account)
}

// disabled returns the disabled_reason of a repository, or "" if it is
// enabled (Spec 4.2.3 enabled, Spec 4.3). Forks are never disabled (Spec 4.3.3).
func (s *Syncer) disabled(repo platform.Repository, res rules.Resolved) model.DisabledReason {
	switch {
	case repo.Archived:
		return model.DisabledArchived
	case repo.Disabled:
		return model.DisabledByPlatform
	case !s.filter.Selects(repo.FullName):
		return model.DisabledByFilter
	case res.Disabled():
		return model.DisabledByRule
	}
	return ""
}

// upsertRepo is step 7 for one repository.
func (r *syncRun) upsertRepo(tx pgx.Tx, o *orgRow, repo platform.Repository, reason model.Reason, log *slog.Logger) error {
	if !model.ValidRepoName(repo.FullName, false) {
		// Spec 3.2.4 repo.full_name: App Sync logs and skips such a name.
		log.Warn("appsync: repository name refused; the repository is skipped", "platformId", repo.PlatformID)
		return nil
	}
	res := r.s.resolver.Resolve(repo.FullName)
	dr := r.s.disabled(repo, res)
	var (
		drArg  *string
		branch *string
	)
	if dr != "" {
		v := string(dr)
		drArg = &v
	}
	if repo.DefaultBranch != "" {
		branch = &repo.DefaultBranch
	}
	name := repo.FullName[strings.LastIndex(repo.FullName, "/")+1:]
	var (
		id                int64
		inserted, oldArch bool
		oldState, oldName string
		oldOrg            int64
	)
	err := tx.QueryRow(r.ctx, repoUpsertSQL, o.id, strconv.FormatInt(repo.PlatformID, 10), repo.FullName, name,
		dr == "", drArg, repo.Fork, repo.Archived, repo.Private, branch,
	).Scan(&id, &inserted, &oldState, &oldName, &oldArch, &oldOrg)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // no change
	}
	if err != nil {
		return fmt.Errorf("upsert of %s: %w", repo.FullName, err)
	}
	// Spec 6.3 rule I9, Spec 4.2.2: a transfer to an organization of another
	// tenant deletes the repository cache in this transaction. The upsert
	// holds the repo row until the commit, so an upload that reads the row
	// FOR SHARE commits before this DELETE or reads the new tenant after the
	// commit (design choice M2 Q-43).
	if !inserted && oldOrg != o.id {
		if _, err := tx.Exec(r.ctx, repoCacheTenantSQL, id, oldOrg, o.id); err != nil {
			return fmt.Errorf("repository cache of %s: %w", repo.FullName, err)
		}
	}
	// A repository is new if the database did not have it, or if it is new
	// under its current name: re-added, renamed, transferred or unarchived
	// (Spec 4.2.4).
	isNew := inserted || oldState == string(model.RepoRemoved) || oldName != repo.FullName || (oldArch && !repo.Archived)
	if !isNew {
		return nil
	}
	r.res.NewRepos++
	if dr != "" || o.suspended || !r.enqueueAllowed() {
		return nil
	}
	// A repository of step 7 gets a reason that is not schedule-*: the
	// remediate boost of Spec 4.6 does not apply.
	return r.enqueue(r.ctx, tx, id, repo.FullName, reason, false)
}

// enqueueAll enqueues each enabled repository of the organization orgID,
// or of all organizations for nil, with the reason. It reads the list in
// one fenced transaction, then enqueues it in fenced transactions of
// scheduler.BatchSize repositories, each under queue.EnqueueTimeout: a
// fenced transaction must be short, because the renewal of the leader
// waits for it (Spec 3.4.3, Spec 3.3.12; Spec 4.4.5 step 3 for the
// start-up enqueue of Spec 4.2.7). A failed batch stops the loop; the
// batches before it stay committed.
func (r *syncRun) enqueueAll(orgID *int64, reason model.Reason) error {
	type rr struct {
		id         int64
		name       string
		vulnerable bool
	}
	var list []rr
	if err := r.fencedTimeout(queue.WriteTimeout, func(ctx context.Context, tx pgx.Tx) error {
		list = list[:0]
		rows, err := tx.Query(ctx, enabledReposSQL, orgID)
		if err != nil {
			return err
		}
		var x rr
		_, err = pgx.ForEachRow(rows, []any{&x.id, &x.name, &x.vulnerable}, func() error {
			list = append(list, x)
			return nil
		})
		return err
	}); err != nil {
		return err
	}
	for start := 0; start < len(list); start += scheduler.BatchSize {
		batch := list[start:min(start+scheduler.BatchSize, len(list))]
		err := r.fencedTimeout(queue.EnqueueTimeout, func(ctx context.Context, tx pgx.Tx) error {
			for _, x := range batch {
				if err := r.enqueue(ctx, tx, x.id, x.name, reason, x.vulnerable); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// fencedTimeout runs fn in a fenced transaction under the call timeout d
// (Spec 3.3.12).
func (r *syncRun) fencedTimeout(d time.Duration, fn func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(r.ctx, d)
	defer cancel()
	return r.withFence(ctx, func(tx pgx.Tx) error { return fn(ctx, tx) })
}

// batchChildren inserts one child app-sync task for each group of
// sync.batchSize installations (Spec 4.2.5, U-41). Each child names the
// fire of the parent (tasks.AppSyncPayload.ParentFireAt).
func (r *syncRun) batchChildren(ids, orgIDs []int64) error {
	size := max(r.s.o.Config.Sync.BatchSize, 1)
	return r.fenced(func(tx pgx.Tx) error {
		for i := 0; i < len(ids); i += size {
			group := ids[i:min(i+size, len(ids))]
			var org *int64
			if len(group) == 1 {
				org = &orgIDs[i]
			}
			if _, _, err := r.s.o.Tasks.Add(r.ctx, tx, tasks.AppSyncBatchChild(group, org, *r.req.FireAt)); err != nil {
				return err
			}
			r.res.Children++
		}
		return nil
	})
}

// orgEvent writes the event typ (org.installed or org.uninstalled) of the
// organization orgID in tx, with the fields of the org row (Spec 7.9
// "Writers of the outbox"; Design choice: M5 Q-46). It reads the row only
// when the outbox takes typed events.
func (r *syncRun) orgEvent(tx pgx.Tx, typ string, orgID int64) error {
	if !r.s.o.Outbox.Enabled() {
		return nil
	}
	var d events.OrgInstallation
	if err := tx.QueryRow(r.ctx, orgEventSQL, orgID).Scan(&d.InstallationID, &d.RepositorySelection); err != nil {
		return err
	}
	return r.s.o.Outbox.WriteForOrg(r.ctx, tx, typ, orgID, d)
}

// leftoverBatches is the largest number of batches of
// pkgindex.DeleteBatch usages that deleteLeftoverPackages deletes in one
// sync (Spec 3.6.2). Design choice: M5 Q-20: 100 batches are 100000 usages,
// the cap of one repository (Spec 7.7), so one sync deletes at least the
// rows of one repository and its run stays bounded.
const leftoverBatches = 100

// deletePackages deletes the package index rows of the removed
// repositories ids after the removal committed, in batches of
// pkgindex.DeleteBatch usages, each in its own fenced transaction, until a
// batch deletes no row (Spec 7.7 "Index writes", ADR-039, Spec 3.4.3;
// Design choice: M5 Q-20). A failed batch leaves rows that
// deleteLeftoverPackages of a later sync deletes.
func (r *syncRun) deletePackages(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	for {
		var n int64
		if err := r.fenced(func(tx pgx.Tx) error {
			var err error
			n, err = pkgindex.DeleteRepos(r.ctx, tx, ids)
			return err
		}); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
	}
}

// deleteLeftoverPackages deletes, at each sync, the package index rows of
// removed repositories: the rows of a deletePackages call that failed, so
// a retried sync needs no list of the removal (Spec 3.6.2; Design choice:
// M5 Q-20). It runs batches of pkgindex.DeleteBatch usages, each in its own
// fenced transaction, at most leftoverBatches in one sync.
func (r *syncRun) deleteLeftoverPackages() error {
	for range leftoverBatches {
		var n int64
		if err := r.fenced(func(tx pgx.Tx) error {
			ct, err := tx.Exec(r.ctx, removedPackagesSQL, pkgindex.DeleteBatch)
			n = ct.RowsAffected()
			return err
		}); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
	}
	return nil
}

// packageDeleteFailed handles the error of a package delete after a
// removal committed: a lost fence or an ended run stops the sync; any
// other error is a warning and the sync goes on, because
// deleteLeftoverPackages of a later sync deletes the rows and the package
// reads skip them until then (Spec 3.6.2 "a failed run is repaired by a
// later one", Spec 7.7; Design choice: M5 Q-20). The removal, its counts
// and the system stop of Spec 4.3.5 do not depend on it.
func (r *syncRun) packageDeleteFailed(err error, msg string, args ...any) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, leader.ErrNotLeader) || r.ctx.Err() != nil {
		return err
	}
	r.log.Warn(msg, append(args, "error", err)...)
	return nil
}

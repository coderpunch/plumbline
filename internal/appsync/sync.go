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

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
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
	Log     *slog.Logger
	// OnBot is called after App Sync stored a new bot identity in the
	// platform row (Spec 4.1.2 step 3). The controller computes the pool
	// checksums again in the same epoch (Spec 5.16.2, D-5). nil: no call.
	OnBot func(platform.Bot)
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
	req := Request{FromWebhook: p.FromWebhook, Startup: p.Startup, FireAt: p.FireAt, Installations: p.Installations}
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
		if err == nil {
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

func (r *syncRun) fenced(fn func(tx pgx.Tx) error) error {
	return r.s.o.Fencer.WithFence(r.ctx, r.f, fn)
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
		r.s.o.Metrics.AppSyncUnassigned.Set(float64(len(r.res.Unassigned)))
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
				r.log.Warn("appsync: redelivery of failed deliveries stopped", "err", err)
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
		r.log.Warn("appsync: bot identity not resolved", "err", err)
		return
	}
	var stored bool
	if err := r.fenced(func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.ctx, botSQL, bot.UserID, bot.Login)
		stored = tag.RowsAffected() == 1
		return err
	}); err != nil {
		r.log.Warn("appsync: bot identity not written", "err", err)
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
				return nil
			case err != nil:
				return err
			}
			isNew = true // a reinstall: the installation is new to Plumbline
		}
		_, err := tx.Exec(r.ctx, orgUpdateSQL, o.id, tenant, key, in.Ref.Account, in.Ref.ID, sel)
		return err
	})
	if err != nil {
		return nil, false, fmt.Errorf("appsync: org of installation %d (%s): %w", in.Ref.ID, in.Ref.Account, err)
	}
	if isNew {
		r.res.NewOrgs++
		r.log.Info("appsync: new installation", "installation", in.Ref.ID, "account", in.Ref.Account, "tenant", tenant)
	}
	return o, isNew, nil
}

// removeOrg: Spec 4.3.5 "Installation not in the list": org.removed_at =
// now, and each repository of the organization gets the removal effect;
// each active job gets a system stop with the reason removed (Spec 4.3.4).
func (r *syncRun) removeOrg(o *orgRow) error {
	err := r.fenced(func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.ctx, orgRemoveSQL, o.id); err != nil {
			return err
		}
		ct, err := tx.Exec(r.ctx, repoRemoveAllSQL, o.id)
		if err != nil {
			return err
		}
		r.res.RemovedRepos += int(ct.RowsAffected())
		return r.purge(tx, o.id)
	})
	if err != nil {
		return fmt.Errorf("appsync: removal of org %s: %w", o.name, err)
	}
	r.res.RemovedOrgs++
	r.log.Info("appsync: installation removed", "installation", o.installationID, "account", o.name)
	return r.systemCancel(queue.SystemCancelOrg, o.id, model.CancelRequestRemoved)
}

// purge runs queue.PurgeOrg in the fenced transaction tx of the
// organization change (Spec 4.3.1, Spec 4.3.4, Spec 4.3.5).
func (r *syncRun) purge(tx pgx.Tx, orgID int64) error {
	n, err := r.s.purger.PurgeOrg(r.ctx, r.f, tx, orgID, model.SystemAppSync)
	if err != nil {
		return err
	}
	r.res.Purged += n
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
// schedulers.spread) (Spec 4.2.4, Spec 4.7.2).
func (r *syncRun) enqueue(ctx context.Context, tx pgx.Tx, repoID int64, fullName string, reason model.Reason) error {
	res := r.s.resolver.Resolve(fullName)
	_, err := r.s.o.Queue.Enqueue(ctx, tx, queue.EnqueueRequest{
		RepoID: repoID, Reason: string(reason),
		Priority:    rules.Priority(r.s.o.Config, reason, res.PriorityOffset, false),
		Delay:       r.s.o.Jitter(r.s.o.Config.Schedulers.Spread),
		RequestedBy: model.SystemAppSync,
	})
	if err != nil {
		return fmt.Errorf("enqueue of %s: %w", fullName, err)
	}
	r.res.Enqueued++
	return nil
}

// installation runs steps 4 to 8 for one installation.
func (r *syncRun) installation(in platform.Installation, o *orgRow, isNew bool) error {
	log := r.log.With("installation", in.Ref.ID, "account", in.Ref.Account)
	// Step 4: suspend (Spec 4.3.4). No token is minted.
	if in.SuspendedAt != nil {
		var changed bool
		err := r.fenced(func(tx pgx.Tx) error {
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
		// Design choice: the installation is also new while no repo row of
		// its organization was installed at or after org.installed_at: the
		// sync that inserted the row, or wrote the row of a reinstall,
		// failed before step 7, or a batch child runs after the parent wrote
		// the row. An installation that Plumbline knows, whose repositories
		// are all removed, is not new: it has rows from before.
		var has bool
		if err := r.fenced(func(tx pgx.Tx) error {
			return tx.QueryRow(r.ctx, orgHasReposSinceInstallSQL, o.id).Scan(&has)
		}); err != nil {
			return err
		}
		isNew = !has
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
	// Step 8: each repo row of the installation that is not in the list is removed (Spec 4.3.5).
	var removed []int64
	err = r.fenced(func(tx pgx.Tx) error {
		removed = removed[:0]
		rows, err := tx.Query(r.ctx, repoRemoveSQL, o.id, seen)
		if err != nil {
			return err
		}
		var (
			id   int64
			name string
		)
		if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error {
			removed = append(removed, id)
			log.Info("appsync: repository removed", "repository", name)
			return nil
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(r.ctx, orgEnabledSQL, o.id); err != nil {
			return err
		}
		// Excluded, archived, disabled and removed repositories lose their pending entry.
		return r.purge(tx, o.id)
	})
	if err != nil {
		return err
	}
	r.res.RemovedRepos += len(removed)
	for _, id := range removed {
		if err := r.systemCancel(queue.SystemCancelRepo, id, model.CancelRequestRemoved); err != nil {
			return err
		}
	}
	return nil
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
	)
	err := tx.QueryRow(r.ctx, repoUpsertSQL, o.id, strconv.FormatInt(repo.PlatformID, 10), repo.FullName, name,
		dr == "", drArg, repo.Fork, repo.Archived, repo.Private, branch,
	).Scan(&id, &inserted, &oldState, &oldName, &oldArch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // no change
	}
	if err != nil {
		return fmt.Errorf("upsert of %s: %w", repo.FullName, err)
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
	return r.enqueue(r.ctx, tx, id, repo.FullName, reason)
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
		id   int64
		name string
	}
	var list []rr
	if err := r.fencedTimeout(queue.WriteTimeout, func(ctx context.Context, tx pgx.Tx) error {
		list = list[:0]
		rows, err := tx.Query(ctx, enabledReposSQL, orgID)
		if err != nil {
			return err
		}
		var x rr
		_, err = pgx.ForEachRow(rows, []any{&x.id, &x.name}, func() error {
			list = append(list, x)
			return nil
		})
		return err
	}); err != nil {
		return err
	}
	for start := 0; start < len(list); start += scheduler.BatchSize {
		batch := list[start:min(start+scheduler.BatchSize, len(list))]
		n := 0
		err := r.fencedTimeout(queue.EnqueueTimeout, func(ctx context.Context, tx pgx.Tx) error {
			n = 0
			for _, x := range batch {
				if err := r.enqueue(ctx, tx, x.id, x.name, reason); err != nil {
					return err
				}
				n++
			}
			return nil
		})
		if err != nil {
			r.res.Enqueued -= n // rolled back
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
	return r.s.o.Fencer.WithFence(ctx, r.f, func(tx pgx.Tx) error { return fn(ctx, tx) })
}

// batchChildren inserts one child app-sync task for each group of
// sync.batchSize installations (Spec 4.2.5, U-41).
func (r *syncRun) batchChildren(ids, orgIDs []int64) error {
	size := max(r.s.o.Config.Sync.BatchSize, 1)
	return r.fenced(func(tx pgx.Tx) error {
		for i := 0; i < len(ids); i += size {
			group := ids[i:min(i+size, len(ids))]
			var org *int64
			if len(group) == 1 {
				org = &orgIDs[i]
			}
			if _, _, err := r.s.o.Tasks.Add(r.ctx, tx, tasks.AppSyncBatchChild(group, org)); err != nil {
				return err
			}
			r.res.Children++
		}
		return nil
	})
}

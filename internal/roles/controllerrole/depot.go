package controllerrole

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/kvadmin"
	"github.com/coderpunch/plumbline/internal/depot/replicas"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/governance"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/lifecycle"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// tlsEndpointDepotKV is the endpoint label of
// plumbline_tls_certificate_expiry_timestamp_seconds for the admin
// connection to depot-kv (Spec 10.4.2, M2 Q-8).
const tlsEndpointDepotKV = "depot-kv"

// depotParts are the depot parts of the controller (Spec 6.7, Spec 10.1.3).
// A part whose switch is off is nil: no connection, no probe, no series.
type depotParts struct {
	// kvAdmin is the admin connection to depot-kv (Spec 6.2); nil with
	// depot.kv.enabled false.
	kvAdmin *kvadmin.Client
	// kv is the depot-kv monitor of the leader term (INFO, down, cold-L1,
	// ACL reconcile); nil with depot.kv.enabled false.
	kv *kvadmin.Monitor
	// http is the probe of the depot-http replicas (gate depot-http); nil
	// with depot.http.enabled false.
	http *replicas.Prober
	// kvCert exports the expiry of the certificate that depot-kv sends; nil
	// with depot.kv.enabled false.
	kvCert *kvCertExpiry
}

// kvCertExpiry is plumbline_tls_certificate_expiry_timestamp_seconds
// {endpoint="depot-kv"}: the certificate that depot-kv sends, reported by
// the controller (Spec 10.4.2, M2 Q-8, Spec 11.8.5 rule 5).
//
// Design choice (Spec 10.4.2, Spec 10.5 PlumblineTlsCertificateExpiring):
// the series belongs to the leader term, as the plumbline_depot_kv_* series
// (Spec 10.4.5). Only the leader sends commands to depot-kv, so only the
// leader makes new TLS handshakes; a standby would export the certificate of
// its last term for ever, and the min of the alert would pick that stale
// value after a renewal. The value is set after each good INFO read of the
// term: a good read proves that the wire reaches the running depot-kv, and
// that wire made its handshake with the certificate of that run (depot-kv
// restarts at each renewal, Spec 11, which breaks the older wires). The
// series is removed at the end of the term.
type kvCertExpiry struct {
	// notAfter is the expiry of the certificate of the last handshake
	// (kvadmin.Client.PeerNotAfter); ok is false before the first one.
	notAfter func() (time.Time, bool)
	// gauge is Common.TLSCertExpiry (curried with the role).
	gauge *prometheus.GaugeVec
}

// observe sets the series from the last handshake.
func (k *kvCertExpiry) observe() {
	if na, ok := k.notAfter(); ok {
		k.gauge.WithLabelValues(tlsEndpointDepotKV).Set(float64(na.Unix()))
	}
}

// clear removes the series (end of the term).
func (k *kvCertExpiry) clear() { k.gauge.DeleteLabelValues(tlsEndpointDepotKV) }

// certAdmin is the kvadmin.Admin of the monitor: each good INFO read also
// sets the certificate expiry series (kvCertExpiry).
type certAdmin struct {
	kvadmin.Admin
	cert *kvCertExpiry
}

// Info implements kvadmin.Admin.
func (a certAdmin) Info(ctx context.Context) (kvadmin.Info, error) {
	info, err := a.Admin.Info(ctx)
	if err == nil {
		a.cert.observe()
	}
	return info, err
}

// newDepotParts makes the depot parts of the configuration. It does no I/O
// besides the read of server.internalCaFile. certExpiry is
// Common.TLSCertExpiry of the process; reach is
// kvadmin.MonitorOptions.Reachable (reachableDomains).
func newDepotParts(cfg *config.Config, readFile func(string) ([]byte, error), dial replicas.DialFunc,
	active kvadmin.ActiveLister, users kvadmin.JobUsers, reach func(context.Context) (map[string]struct{}, error),
	c *controller, certExpiry *prometheus.GaugeVec) (depotParts, error) {
	var d depotParts
	if cfg.Depot.KV.Enabled {
		o, err := kvadmin.ConfigOptions(cfg, readFile)
		if err != nil {
			return d, err
		}
		d.kvAdmin = kvadmin.New(o)
		d.kvCert = &kvCertExpiry{notAfter: d.kvAdmin.PeerNotAfter, gauge: certExpiry}
		d.kv, err = kvadmin.NewMonitor(kvMonitorOptions(cfg, certAdmin{Admin: d.kvAdmin, cert: d.kvCert}, active, users, reach, c))
		if err != nil {
			return d, err
		}
	} else {
		// Spec 10.4.5: with depot.kv.enabled false the controller exports
		// no plumbline_depot_kv_* series.
		c.m.DisableDepotKV()
	}
	if cfg.Depot.HTTP.Enabled {
		set, err := replicas.Expected(cfg)
		if err != nil {
			return d, err
		}
		d.http = replicas.NewProber(replicas.ProberOptions{
			Set: set, RootCAs: replicas.FileCA(string(cfg.Server.InternalCAFile), readFile), Dial: dial,
		})
	}
	return d, nil
}

// kvMonitorOptions are the options of the depot-kv monitor. The cold mark
// covers the known domains of the configuration (jobconfig.KnownDomainIDs,
// M2 Q-11), and reach then keeps only the domains that a repository can
// reach (Spec 6.3: a trust domain is a set of repositories; Spec 6.7 step
// 4: a domain without a repository never gets "that first job").
//
// Spec 6.7 cold-L1 details (the cold mark covers the reachable domains):
// the cross product of Q-11 stays the set of the purge API and the purge
// handler only.
func kvMonitorOptions(cfg *config.Config, admin kvadmin.Admin, active kvadmin.ActiveLister, users kvadmin.JobUsers,
	reach func(context.Context) (map[string]struct{}, error), c *controller) kvadmin.MonitorOptions {
	return kvadmin.MonitorOptions{
		Admin: admin, Active: active, JobUsers: users, KV: cfg.Depot.KV,
		Domains: jobconfig.KnownDomainIDs(cfg), Reachable: reach, Metrics: c.m, Log: c.log.With("component", "depot-kv"),
	}
}

// reachableReposSQL lists the tenant and the full name of each repository
// that the claim can select a job of: the repository and organization
// conditions of the claim (queue claimSQL, Spec 4.9.5).
const reachableReposSQL = `SELECT o.tenant_id, r.full_name
  FROM plumbline.repo r
  JOIN plumbline.org  o ON o.id = r.org_id
 WHERE r.state = 'installed' AND r.enabled
   AND o.enabled AND NOT o.suspended`

// querier is the read of reachableDomains; *pgxpool.Pool implements it.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// tenantRepo is one row of reachableReposSQL.
type tenantRepo struct{ tenant, repo string }

// reachableDomains returns kvadmin.MonitorOptions.Reachable: the trust
// domains of the repositories that a job can be claimed for, each
// DomainID(tenant, CredentialSetFiles(repo)) as the lifecycle computes it
// for the job (Spec 6.3).
//
// Design choice: a disabled repository, and a repository of a disabled or
// suspended organization, gets no job, so its domain is not reachable. Such
// a repository that becomes selectable after the mark gives a warm domain;
// the gate still holds its tenant while another domain of the tenant is
// cold (Spec 6.7 details).
func reachableDomains(db querier, b *jobconfig.Builder) func(context.Context) (map[string]struct{}, error) {
	return func(ctx context.Context) (map[string]struct{}, error) {
		rows, err := db.Query(ctx, reachableReposSQL)
		if err != nil {
			return nil, err
		}
		repos, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (tenantRepo, error) {
			var r tenantRepo
			err := row.Scan(&r.tenant, &r.repo)
			return r, err
		})
		if err != nil {
			return nil, err
		}
		return domainsOf(b, repos), nil
	}
}

// domainsOf returns the trust domain of each repository (Spec 6.3).
func domainsOf(b *jobconfig.Builder, repos []tenantRepo) map[string]struct{} {
	out := map[string]struct{}{}
	for _, r := range repos {
		out[jobconfig.DomainID(r.tenant, b.CredentialSetFiles(r.repo))] = struct{}{}
	}
	return out
}

// kvUsers is lifecycle.Options.KV: the monitor, or an untyped nil with
// depot.kv.enabled false (M1 behaviour, no Valkey user).
func (d depotParts) kvUsers() lifecycle.KVUsers {
	if d.kv == nil {
		return nil
	}
	return d.kv
}

// resetTerm starts the depot-kv state of a term at the lease take
// (kvadmin.Monitor.ResetTerm); nothing with depot.kv.enabled false.
func (d depotParts) resetTerm() {
	if d.kv != nil {
		d.kv.ResetTerm()
	}
}

// coldAfterStartup returns the start-up tasks of the term (steps D and E of
// Spec 4.2.7) followed by the cold mark of the term
// (kvadmin.Monitor.MarkTermCold) when they succeed; startup itself with
// depot.kv.enabled false.
//
// Spec 6.7 cold-L1 details: "With depot.kv.coldStart.enabled: true, all
// domains are cold from the start of a leader term until the first good
// INFO read". runTerm starts the parts of step F only after the start-up
// tasks return, so the mark happens before the first dispatch pass, whatever
// part of step F runs first (review finding m2r4-kv-KV-R4-1). Spec 6.7
// cold-L1 details: "The controller sets the cold mark of a term when the
// start-up tasks end, before step F"; not at the lease take, because the
// start-up App Sync has no time bound, and depot.kv.coldStart.maxWait
// counted from the take could make every domain warm before the first
// dispatch pass.
func (d depotParts) coldAfterStartup(startup func(context.Context, leader.Term) error) func(context.Context, leader.Term) error {
	if d.kv == nil {
		return startup
	}
	return func(ctx context.Context, term leader.Term) error {
		if err := startup(ctx, term); err != nil || ctx.Err() != nil {
			return err
		}
		d.kv.MarkTermCold()
		return nil
	}
}

// purgeAdmin is kvadmin.PurgeOptions.Admin: an untyped nil with
// depot.kv.enabled false, so the handler refuses each task (M2 Q-10).
func (d depotParts) purgeAdmin() kvadmin.Admin {
	if d.kvAdmin == nil {
		return nil
	}
	return d.kvAdmin
}

// gates is the dispatch.Depot of the controller (DH-09 of the M2 plan): the
// gate depot-http from the replica probe and the depot-kv rules (KVDown,
// Cold) from the monitor. A part that is off keeps its gate open, as
// dispatch.NoDepot.
func (d depotParts) gates() dispatch.Depot { return depotGates{http: d.http, kv: d.kv} }

type depotGates struct {
	http *replicas.Prober
	kv   *kvadmin.Monitor
}

// HTTPReady implements dispatch.Depot (Spec 6.7: fail closed while every
// replica failed 3 checks in a row, and until the first round of a term).
func (g depotGates) HTTPReady() bool { return g.http == nil || g.http.Ready() }

// KVDown implements dispatch.Depot (Spec 6.9: fail open).
func (g depotGates) KVDown() bool { return g.kv != nil && g.kv.KVDown() }

// Cold implements dispatch.Depot (Spec 6.7 cold-L1 rule).
func (g depotGates) Cold(tenant string) bool { return g.kv != nil && g.kv.Cold(tenant) }

// termParts are the depot parts of one leader term (step F of Spec 4.2.7):
// the depot-kv monitor and the depot-http probe. Each returns nil when the
// term ends. The depot-kv part removes the series of the depot-kv
// certificate at the end (kvCertExpiry).
//
// Design choice: the monitor starts with the other parts of step F, in no
// order with the dispatcher. The cold state of the term start (Spec 6.7) is
// set before step F starts (coldAfterStartup), so the first claim never
// reads the cold state of the earlier term; the monitor only narrows it and
// reads INFO. The probe keeps the gate depot-http closed until its first
// round.
func (d depotParts) termParts() []termPart {
	var parts []termPart
	if d.kv != nil {
		parts = append(parts, termPart{"depot-kv", func(ctx context.Context) error {
			if d.kvCert != nil {
				defer d.kvCert.clear()
			}
			return d.kv.Run(ctx)
		}})
	}
	if d.http != nil {
		parts = append(parts, termPart{"depot-http-probe", func(ctx context.Context) error {
			d.http.Run(ctx)
			return nil
		}})
	}
	return parts
}

// purgeHandler is the handler of the task depot-kv-purge (Spec 4.10.2,
// Spec 6.5).
func (c *controller) purgeHandler() tasks.Handler {
	return kvadmin.PurgeHandler(kvadmin.PurgeOptions{
		Admin: c.depot.purgeAdmin(), Known: jobconfig.KnownDomainIDs(c.cfg), Fencer: c.fencer,
		Log: c.log.With("component", "depot-kv"),
	})
}

// secretUsers is the kvadmin.JobUsers of the ACL reconcile: the job Secrets
// with the access of the read-only rules of Spec 6.3 for the pool, the
// tenant and the repository of the job.
func secretUsers(c *controller) kvadmin.SecretUsers {
	return kvadmin.SecretUsers{Kube: c.kube, Access: func(j queue.ActiveJob) (string, error) {
		return c.builder.KVAccess(j.Pool, j.TenantID, j.RepoFullName)
	}}
}

// termGovernor holds the governor of the running leader term (Spec 6.7).
// The dispatcher and the lifecycle controller live longer than one term, so
// they get this holder; between two terms every call does nothing.
type termGovernor struct {
	g atomic.Pointer[governance.Governor]
}

var (
	_ dispatch.RateGovernor = (*termGovernor)(nil)
	_ lifecycle.Governance  = (*termGovernor)(nil)
)

// RefreshStale implements dispatch.RateGovernor.
func (t *termGovernor) RefreshStale(ctx context.Context, orgIDs []int64) {
	if g := t.g.Load(); g != nil {
		g.RefreshStale(ctx, orgIDs)
	}
}

// Waiting implements dispatch.RateGovernor.
func (t *termGovernor) Waiting() []int64 {
	if g := t.g.Load(); g != nil {
		return g.Waiting()
	}
	return nil
}

// SecondaryHold implements lifecycle.Governance.
func (t *termGovernor) SecondaryHold(ctx context.Context, jobID uuid.UUID, orgID int64, cliResult string) {
	if g := t.g.Load(); g != nil {
		g.SecondaryHold(ctx, jobID, orgID, cliResult)
	}
}

// AfterJob implements lifecycle.Governance.
func (t *termGovernor) AfterJob(jobID uuid.UUID, orgID, installationID int64) {
	if g := t.g.Load(); g != nil {
		g.AfterJob(jobID, orgID, installationID)
	}
}

// BeforePod implements lifecycle.Governance.
func (t *termGovernor) BeforePod(ctx context.Context, jobID uuid.UUID, orgID, installationID int64) {
	if g := t.g.Load(); g != nil {
		g.BeforePod(ctx, jobID, orgID, installationID)
	}
}

// DropBefore implements lifecycle.Governance.
func (t *termGovernor) DropBefore(jobID uuid.UUID) {
	if g := t.g.Load(); g != nil {
		g.DropBefore(jobID)
	}
}

// AfterPod implements lifecycle.Governance.
func (t *termGovernor) AfterPod(ctx context.Context, jobID uuid.UUID, orgID, installationID int64) {
	if g := t.g.Load(); g != nil {
		g.AfterPod(ctx, jobID, orgID, installationID)
	}
}

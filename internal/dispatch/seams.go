package dispatch

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// Claimer is the part of queue.Queue that the dispatcher uses: the count
// query and the claim of Spec 3.3.5. *queue.PG implements it.
type Claimer interface {
	ActiveCounts(ctx context.Context, tx pgx.Tx) (queue.Counts, error)
	Claim(ctx context.Context, f queue.Fence, c queue.ClaimFilter) (*queue.Claimed, error)
}

// StateReader reads the database state of one pass that the count query
// does not give: the configuration checks, the content-creation sums, the
// rate holds and the active entries by pool and state. PGState implements it.
type StateReader interface {
	Read(ctx context.Context, checksums map[string]string) (State, error)
}

// State is the result of StateReader.Read.
type State struct {
	// PoolChecks holds the state of the pool_check row of the current
	// checksum of each pool. A pool without such a row is absent.
	PoolChecks map[string]model.PoolCheckState
	// Content holds the content-creation sums of each organization with a
	// job that ended in the last hour (Spec 6.7).
	Content []OrgContent
	// RateHold is true while the hold of Spec 6.7 applies to an organization.
	RateHold bool
	// Active counts the active entries by pool and state (Spec 10.4.5).
	Active map[PoolState]int
	// ActiveTenantPool counts the active entries by tenant and pool, for
	// the cold-L1 rule (Spec 6.7 step 3): only the active jobs of the pools
	// whose effective depot.kv is not off count against a cold tenant.
	ActiveTenantPool map[TenantPool]int
	// OldestActive is the age in seconds of the oldest active entry, 0
	// without one: plumbline_jobs_oldest_active_seconds (Spec 10.4.5,
	// PlumblineJobStuck of Spec 10.5.2).
	OldestActive float64
}

// OrgContent is the content-creation sum of one organization in the two
// windows of Spec 6.7.
type OrgContent struct {
	OrgID      int64
	Org        string // org.name, the value of the label org
	LastMinute int
	LastHour   int
}

// TenantPool is the key of State.ActiveTenantPool.
type TenantPool struct {
	Tenant string
	Pool   string
}

// PoolState is the key of State.Active.
type PoolState struct {
	Pool  string
	State model.JobState
}

// Images is the result of the image check of Spec 5.3.2 (U-38) for the
// gate job-image: Supported is false for a pool that the controller marked
// image-refused or did not check yet.
type Images interface {
	Supported(pool string) bool
}

// Checksums gives the current pool checksum of Spec 5.16.2 for the gate
// config-check. ok is false while the checksum of the pool is not known.
type Checksums interface {
	Checksum(pool string) (sum string, ok bool)
}

// Depot is the state of the depot gates (Spec 6.7, Spec 6.9). The depot is
// milestone M2; NoDepot keeps its gates open while the depot is off.
type Depot interface {
	// HTTPReady is false while all replicas of depot-http failed 3 checks
	// in a row: the gate depot-http holds all dispatch (fail closed).
	HTTPReady() bool
	// KVDown is true after 2 failed INFO reads of depot-kv in a row: the
	// tenant cap is then multiplied by depot.kv.downTenantCapFactor, at
	// least 1 (fail open).
	KVDown() bool
	// Cold is true while a trust domain of the tenant is cold after a new
	// Valkey run_id (gate depot-kv-cold): the tenant gets one active job.
	// The dispatcher applies it only in the passes of pools whose effective
	// depot.kv is not off (design choice: M2 Q-4).
	Cold(tenant string) bool
}

// RateGovernor refreshes the GET /rate_limit snapshot of the given
// organizations before a claim (FR-GOV-003, Spec 6.7 "at dispatch"; design
// choice M2 Q-46). It writes any hold itself; it logs its errors and never
// returns them, so a failed read never blocks the dispatch (Spec 6.9). Nil
// when rateLimits.github.monitoringEnabled is false (no refresh).
type RateGovernor interface {
	RefreshStale(ctx context.Context, orgIDs []int64)
	// Waiting returns the organizations whose GET /rate_limit call waits
	// after a failed call (Spec 6.7 "After a failed call"): no call goes
	// out for them, so StaleOrgs leaves them out before its limit of
	// MaxStaleOrgs (Spec 6.7 "At dispatch").
	Waiting() []int64
}

// NoDepot is the Depot of a fleet without a depot (depot.*.enabled false, or
// M1): all depot gates are open.
type NoDepot struct{}

func (NoDepot) HTTPReady() bool  { return true }
func (NoDepot) KVDown() bool     { return false }
func (NoDepot) Cold(string) bool { return false }

// Cluster is the Kubernetes state of the caps and of the gate quota.
// InformerCluster implements it with client-go informers.
type Cluster interface {
	// KataNodes counts the Kata nodes (label h3xinfra.io/kata-ci=true):
	// ready has the condition Ready=True; schedulable is ready and not
	// unschedulable (Spec 5.12.2).
	KataNodes() (ready, schedulable int)
	// Quota returns the ResourceQuota plumbline-jobs from the watch, or nil.
	Quota() *corev1.ResourceQuota
}

// Listener runs LISTEN on the channel plumbline_jobs and calls wake for each
// notification until ctx ends (I-06). It returns nil when ctx ends, else the
// error of the connection.
type Listener func(ctx context.Context, wake func(channel, payload string)) error

// PoolListener is the Listener of a pgx pool (queue.Listen).
func PoolListener(pool *pgxpool.Pool) Listener {
	return func(ctx context.Context, wake func(channel, payload string)) error {
		return queue.Listen(ctx, pool, wake, queue.ChannelJobs)
	}
}

package e2e

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// claimInFlightSQL counts the backends of one application_name that have
// the claim statement of Spec 3.3.5 open in a transaction that can still
// commit. pg_stat_activity keeps the text of the last query of an idle
// backend, so the state filter is part of the check. The text of the claim
// is longer than track_activity_query_size (1024 bytes): its FOR UPDATE ...
// SKIP LOCKED is cut off, so the check matches the start of the statement,
// which is verbatim Spec 3.3.5.
const claimInFlightSQL = `SELECT count(*) FROM pg_stat_activity
 WHERE application_name = $1 AND query LIKE 'WITH candidate AS%'
   AND state IN ('active', 'idle in transaction')`

// claimBlockedSQL counts the claims of one application_name that wait on a
// lock.
const claimBlockedSQL = `SELECT count(*) FROM pg_stat_activity
 WHERE application_name = $1 AND query LIKE 'WITH candidate AS%'
   AND state = 'active' AND wait_event_type = 'Lock'`

// countingClaimer counts the claims of the dispatcher that have not
// returned yet.
type countingClaimer struct {
	dispatch.Claimer
	started  atomic.Int64
	inFlight atomic.Int64
}

func (c *countingClaimer) Claim(ctx context.Context, f queue.Fence, cf queue.ClaimFilter) (*queue.Claimed, error) {
	c.started.Add(1)
	c.inFlight.Add(1)
	defer c.inFlight.Add(-1)
	return c.Claimer.Claim(ctx, f, cf)
}

// releaseProbe is the lease store of the old leader. At the release it
// records the claims of the process that have not returned and, once the
// release has passed, the claims of the process that the database still
// has open.
type releaseProbe struct {
	*leader.PGStore
	claims  *countingClaimer
	admin   *pgx.Conn // a superuser connection of its own: reads pg_stat_activity
	appName string

	mu       sync.Mutex
	releases int
	inFlight int64 // claims of the client not returned at the release
	open     int64 // claims open in the database after the release
	err      error
}

func (s *releaseProbe) Release(ctx context.Context, f leader.Fence) error {
	inFlight := s.claims.inFlight.Load()
	err := s.PGStore.Release(ctx, f)
	// The release waits for the FOR SHARE lock of the fence of each claim
	// transaction (Spec 3.4.3). The backend reports its new state just after
	// the abort that released that lock, so the read can retry for 2 s.
	var open int64
	var qerr error
	for deadline := time.Now().Add(2 * time.Second); ; {
		qerr = s.admin.QueryRow(context.WithoutCancel(ctx), claimInFlightSQL, s.appName).Scan(&open)
		if qerr != nil || open == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.mu.Lock()
	s.releases++
	s.inFlight, s.open, s.err = inFlight, open, qerr
	s.mu.Unlock()
	return err
}

// dispatchLead is the leader.Handler of one replica: the dispatcher of the
// term (the step F part "dispatcher" of the controller role).
type dispatchLead struct {
	d   *dispatch.Dispatcher
	err chan error
}

func (h dispatchLead) Lead(ctx context.Context, term leader.Term) {
	h.err <- h.d.Run(ctx, term.Fence)
}

// recordStarter takes each claimed job as started (Spec 5.1.5).
type recordStarter struct{ jobs chan *queue.Claimed }

func (s recordStarter) Start(_ context.Context, _ queue.Fence, job *queue.Claimed, _ string) (dispatch.StartResult, error) {
	s.jobs <- job
	return dispatch.StartOK, nil
}

type oneChecksum struct{}

func (oneChecksum) Checksum(string) (string, bool) { return "it05", true }

type threeKataNodes struct{}

func (threeKataNodes) KataNodes() (int, int)        { return 3, 3 }
func (threeKataNodes) Quota() *corev1.ResourceQuota { return nil }

// appPool is a pool of the role plumbline_controller with the
// application_name name, so that pg_stat_activity tells the replicas apart.
func appPool(t *testing.T, url, name string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dbtest.URLAs(t, url, "plumbline_controller"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = name
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// TestStopWaitsForInFlightClaim is the port of the prototype test of the
// same name (IT-05; Spec 13.1.4, Spec 3.7.8, Spec 3.4.2, Spec 3.3.5): a
// graceful stop of the leader while its claim waits on a lock of the table
// job. The leader releases the lease only after the claim ended: at the
// release no claim of the process is in flight and the database has no
// claim of the old leader open that can still commit. The job stays
// pending without an attempt, and the next leader (epoch + 1) claims it
// exactly once.
func TestStopWaitsForInFlightClaim(t *testing.T) {
	t.Parallel()
	e := queuetest.New(t)
	ctx := context.Background()
	const appA, appB = "plumbline-it05-a", "plumbline-it05-b"
	poolA := appPool(t, e.URL, appA)
	poolB := appPool(t, e.URL, appB)

	org := e.Org("t1", "org1")
	repo := e.Repo(org, "org1/a")
	e.Exec(`INSERT INTO plumbline.pool_check (pool, config_checksum, state) VALUES ('default', 'it05', 'passed')`)
	cfg := config.Defaults()
	cfg.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"org1"}, MaxConcurrentJobs: 2}}
	cfg.Pools = []config.Pool{{Name: "default", Queues: []string{config.QueueMain}, Class: "m", MaxConcurrentJobs: 2}}

	// Test choice: a lock_timeout of 60 s keeps the claim of the old leader
	// blocked until the stop; with the 2 s of Spec 3.4.1 the claim could end
	// by itself before the stop.
	fencerA := leader.PoolFencer{Pool: poolA, LockTimeout: time.Minute}
	if _, err := queue.New(poolA, fencerA).Enqueue(ctx, nil, queue.EnqueueRequest{
		RepoID: repo, Reason: string(model.ReasonAPIRequest), Priority: 50}); err != nil {
		t.Fatal(err)
	}
	var jobID string
	var attempts0 int64
	e.Scan(`SELECT id::text, attempts FROM plumbline.job WHERE repo_id = $1`, []any{repo}, &jobID, &attempts0)

	timings := leader.Timings{TTL: 15 * time.Second, RenewEvery: 5 * time.Second,
		TakeEvery: 200 * time.Millisecond, LockTimeout: 2 * time.Second}
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	defer func() {
		if t.Failed() {
			t.Logf("component log:\n%s", logs.String())
		}
	}()
	replica := func(pool *pgxpool.Pool, fencer leader.PoolFencer, store leader.Store, claims *countingClaimer,
		name string) (*leader.LeaseElector, dispatchLead, recordStarter) {
		t.Helper()
		log := log.With("replica", name)
		claims.Claimer = queue.New(pool, fencer)
		starts := recordStarter{jobs: make(chan *queue.Claimed, 4)}
		d, err := dispatch.New(dispatch.Options{
			Config: cfg, Queue: claims, State: dispatch.PGState{Pool: pool}, Starter: starts,
			Images: allImages{}, Checksums: oneChecksum{}, Cluster: threeKataNodes{},
			Listen: dispatch.PoolListener(pool), Poll: 100 * time.Millisecond, Log: log,
		})
		if err != nil {
			t.Fatal(err)
		}
		holder, err := leader.NewHolder(name)
		if err != nil {
			t.Fatal(err)
		}
		el, err := leader.NewElector(leader.ElectorConfig{Store: store, Lease: leader.LeaseController,
			Holder: holder, Timings: timings, Log: log})
		if err != nil {
			t.Fatal(err)
		}
		return el, dispatchLead{d: d, err: make(chan error, 4)}, starts
	}

	// The lock of the table job blocks the claim UPDATE ... FOR UPDATE SKIP
	// LOCKED; the plain reads of the pass still run.
	lockConn := dbtest.Conn(t, e.URL)
	lockTx, err := lockConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback(ctx) }()
	if _, err := lockTx.Exec(ctx, `LOCK TABLE plumbline.job IN EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	claimsA := &countingClaimer{}
	probe := &releaseProbe{PGStore: leader.NewStore(poolA), claims: claimsA, admin: dbtest.Conn(t, e.URL), appName: appA}
	elA, leadA, startsA := replica(poolA, fencerA, probe, claimsA, "controller-a")
	ctxA, stopA := context.WithCancel(ctx)
	defer stopA()
	runA := make(chan error, 1)
	go func() { runA <- elA.Run(ctxA, leadA) }()
	eventually(t, 20*time.Second, "the claim of the leader waits on the table lock", func() bool {
		return e.Int(claimBlockedSQL, appA) > 0
	})
	fA, ok := elA.Current()
	if !ok {
		t.Fatal("replica a does not lead while its claim runs")
	}

	// The graceful stop (SIGTERM, Spec 3.4.2).
	stopA()
	select {
	case err := <-runA:
		if err != nil {
			t.Fatalf("elector Run of the old leader: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the elector of the old leader did not return after the stop")
	}
	if err := <-leadA.err; err != nil {
		t.Errorf("dispatcher Run of the old leader: %v", err)
	}

	probe.mu.Lock()
	releases, inFlight, open, perr := probe.releases, probe.inFlight, probe.open, probe.err
	probe.mu.Unlock()
	switch {
	case releases != 1:
		t.Errorf("the old leader released the lease %d times, want 1", releases)
	case perr != nil:
		t.Errorf("read of pg_stat_activity at the release: %v", perr)
	case inFlight != 0:
		t.Errorf("%d claims of the old leader were in flight at the release, want 0", inFlight)
	case open != 0:
		t.Errorf("the database had %d claims of the old leader open after the release, want 0", open)
	}
	if claimsA.started.Load() == 0 {
		t.Error("the old leader started no claim")
	}
	var holder string
	var epoch int64
	var released bool
	e.Scan(`SELECT holder, epoch, expires_at <= now() FROM plumbline.leader_lease WHERE name = 'controller'`, nil,
		&holder, &epoch, &released)
	if holder != fA.Holder || epoch != fA.Epoch || !released {
		t.Errorf("lease after the stop: %s epoch %d released %v, want the released lease of %s epoch %d",
			holder, epoch, released, fA.Holder, fA.Epoch)
	}

	// The claim of the old leader cannot commit once the lock ends.
	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case j := <-startsA.jobs:
		t.Fatalf("the old leader started job %s", j.JobID)
	default:
	}
	var state string
	var attempts int64
	e.Scan(`SELECT state, attempts FROM plumbline.job WHERE id = $1`, []any{jobID}, &state, &attempts)
	if state != "pending" || attempts != attempts0 {
		t.Errorf("job after the stop: state %s attempts %d, want pending with %d attempts", state, attempts, attempts0)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.job_attempt WHERE job_id = $1`, jobID); n != 0 {
		t.Errorf("%d job_attempt rows after the stop, want 0", n)
	}

	// The next leader takes the lease at once and claims the job one time.
	claimsB := &countingClaimer{}
	elB, leadB, startsB := replica(poolB, leader.PoolFencer{Pool: poolB}, leader.NewStore(poolB), claimsB, "controller-b")
	ctxB, stopB := context.WithCancel(ctx)
	runB := make(chan error, 1)
	go func() { runB <- elB.Run(ctxB, leadB) }()
	defer func() {
		stopB()
		<-runB
	}()
	select {
	case j := <-startsB.jobs:
		if j.JobID.String() != jobID {
			t.Errorf("the new leader claimed job %s, want %s", j.JobID, jobID)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the new leader did not claim the job")
	}
	fB, ok := elB.Current()
	if !ok || fB.Epoch != fA.Epoch+1 {
		t.Errorf("new leader fence %+v (leads %v), want epoch %d", fB, ok, fA.Epoch+1)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.job_attempt WHERE job_id = $1`, jobID); n != 1 {
		t.Errorf("%d job_attempt rows after the claim of the new leader, want 1", n)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.job_attempt WHERE job_id = $1 AND claimed_epoch = $2`, jobID, fA.Epoch+1); n != 1 {
		t.Errorf("the job_attempt row does not have the epoch %d of the new leader", fA.Epoch+1)
	}
	e.Scan(`SELECT state, attempts FROM plumbline.job WHERE id = $1`, []any{jobID}, &state, &attempts)
	if state != "claimed" || attempts != attempts0+1 {
		t.Errorf("job after the claim of the new leader: state %s attempts %d, want claimed with %d", state, attempts, attempts0+1)
	}
}

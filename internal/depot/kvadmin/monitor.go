package kvadmin

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// ActiveLister lists the active jobs (Spec 10.1.3: the ACL reconcile reads
// them after ACL USERS). *queue.PG implements it.
type ActiveLister interface {
	ListActive(ctx context.Context) ([]queue.ActiveJob, error)
}

// JobUser is the Valkey user of an active job as its job Secret holds it.
type JobUser struct {
	DomainID string
	Access   string // jobconfig.KVReadWrite or jobconfig.KVReadOnly
	Password string // secret
}

// JobUsers reads the Valkey user of an active job from its job Secret
// plumbline-job-<jobId> (Spec 6.3: the controller reads each password from
// the Secret that it wrote itself). ok is false when the Secret does not
// exist or has no RENOVATE_REDIS_URL. SecretUsers implements it.
type JobUsers interface {
	JobUser(ctx context.Context, job queue.ActiveJob) (u JobUser, ok bool, err error)
}

// MonitorOptions are the inputs of NewMonitor. Admin, Active and JobUsers
// are required.
type MonitorOptions struct {
	Admin    Admin
	Active   ActiveLister
	JobUsers JobUsers
	// KV is depot.kv: jobCommands, infoInterval and coldStart.
	KV config.DepotKV
	// Domains are the known trust domains (jobconfig.KnownDomainIDs): the
	// cold-L1 rule marks all of them cold (Spec 6.7 step 2). Reachable then
	// narrows the mark.
	Domains map[string]struct{}
	// Reachable returns the trust domains that a repository can reach now
	// (Spec 6.3: a trust domain is a set of repositories). After each cold
	// mark the monitor ends the cold state of each marked domain that is not
	// in the answer and has no job yet: no job can come for it, so it would
	// keep its tenant cold until depot.kv.coldStart.maxWait (Spec 6.7 step
	// 4). Nil, or an error, keeps the whole mark. The read is bounded by
	// CallTimeout.
	//
	// Spec 6.7 cold-L1 details (the controller marks the known domains,
	// then reads the repositories): the mark itself stays synchronous on
	// Domains, so the dispatcher never sees a domain warm that is about to
	// be marked; the narrow only makes domains warm.
	Reachable func(ctx context.Context) (map[string]struct{}, error)
	// Metrics: nil gives the metrics on a private registry.
	Metrics *metrics.Controller
	// Log: nil gives slog.Default().
	Log *slog.Logger
	// Now: nil gives time.Now. The tests use a fake clock.
	Now func() time.Time
	// CallTimeout bounds each Valkey command; 0 gives DefaultCallTimeout.
	CallTimeout time.Duration
}

// DefaultCallTimeout bounds one Valkey command of the monitor. Design
// choice: Spec 6.7 gives no value; a read must end well inside the INFO
// interval (initial 30 s).
const DefaultCallTimeout = 5 * time.Second

// downAfter is the count of failed INFO reads in a row after which depot-kv
// is down (Spec 6.7 gate table, Spec 10.1.3).
const downAfter = 2

// Monitor is the depot-kv state of one controller leader term (Spec 6.7,
// Spec 10.1.3, Spec 10.4.5): the INFO read each depot.kv.infoInterval with
// its metrics, the down state, the cold-L1 state of each trust domain, the
// ACL reconcile and the re-create of the users after a Valkey restart. It
// implements lifecycle.KVUsers (Down, Create, Delete, JobEnded, Started) and the
// depot-kv half of dispatch.Depot (KVDown, Cold).
//
// The state lives in the memory of the leader (Spec 6.7): Run starts it
// fresh at each term.
type Monitor struct {
	o   MonitorOptions
	now func() time.Time
	log *slog.Logger
	m   *metrics.Controller

	mu    sync.Mutex
	fails int    // failed INFO reads in a row
	down  bool   // Spec 6.7: 2 failed reads in a row; one good read ends it
	runID string // run_id of the last good read in this term; "" before
	cold  map[string]*coldDomain
	// ended are the jobs whose user the lifecycle deleted (Delete) in this
	// term: the reconcile does not create their user again, also while the
	// row is still starting or running (Spec 6.3: the user ends in the same
	// step as the token revoke; the lifecycle writes finishing after it). A
	// new attempt of the job (Create) leaves the set; the reconcile drops
	// each job that is no longer active.
	ended map[uuid.UUID]bool
}

// coldDomain is the cold state of one trust domain (Spec 6.7 cold-L1 rule).
type coldDomain struct {
	since time.Time // the cold mark; warm after depot.kv.coldStart.maxWait
	// jobs are the jobs that the dispatcher started for the domain after
	// the mark (Create, or Started while depot-kv is down); the end of one
	// of them makes the domain warm (Spec 6.7 step 4). The end of a job
	// that started before the mark does not.
	//
	// Design choice: a set, not one ID. The gate allows one active job for
	// each cold tenant, so the set normally has one job; a job that the
	// controller released before its Pod started never ends with a
	// conclude, and the next job of the domain then still warms it.
	jobs map[uuid.UUID]bool
}

// NewMonitor checks the options and returns a Monitor.
func NewMonitor(o MonitorOptions) (*Monitor, error) {
	if o.Admin == nil || o.Active == nil || o.JobUsers == nil {
		return nil, errors.New("kvadmin: Admin, Active and JobUsers are required")
	}
	if o.Metrics == nil {
		m, err := metrics.NewController(prometheus.NewRegistry())
		if err != nil {
			return nil, err
		}
		o.Metrics = m
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.CallTimeout <= 0 {
		o.CallTimeout = DefaultCallTimeout
	}
	if o.KV.InfoInterval <= 0 {
		o.KV.InfoInterval = 30 * time.Second
	}
	return &Monitor{o: o, now: o.Now, log: o.Log, m: o.Metrics, cold: map[string]*coldDomain{}, ended: map[uuid.UUID]bool{}}, nil
}

// Run is the depot-kv part of one leader term. It starts the state of the
// term, reads INFO at once and then each depot.kv.infoInterval, and returns
// nil when ctx ends. At the end it removes the depot-kv series of the term
// (Spec 10.4.5: a standby exports none).
func (m *Monitor) Run(ctx context.Context) error {
	m.startTerm()
	if m.o.KV.ColdStart.Enabled {
		m.narrowCold(ctx)
	}
	defer m.m.ResetDepotKV()
	t := time.NewTicker(m.o.KV.InfoInterval)
	defer t.Stop()
	for {
		m.Tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// startTerm resets the state at a lease take. With
// depot.kv.coldStart.enabled, all domains are cold from the start of the
// term until the first good INFO read (design decision, ADR-036); the first
// read of the term then only records the run_id, so that the job started in
// that time keeps its place as "that first job" (Spec 6.7 step 4).
func (m *Monitor) startTerm() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fails, m.down, m.runID = 0, false, ""
	m.cold = map[string]*coldDomain{}
	m.ended = map[uuid.UUID]bool{}
	if m.o.KV.ColdStart.Enabled {
		m.markColdLocked()
	}
}

func (m *Monitor) markColdLocked() {
	now := m.now()
	for d := range m.o.Domains {
		m.cold[d] = &coldDomain{since: now, jobs: map[uuid.UUID]bool{}}
	}
}

// narrowCold ends the cold state of each cold domain that no repository
// can reach (MonitorOptions.Reachable) and that has no job since the mark.
// A domain with a job keeps its state until that job ends (Spec 6.7 step
// 4).
func (m *Monitor) narrowCold(ctx context.Context) {
	if m.o.Reachable == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, m.o.CallTimeout)
	reach, err := m.o.Reachable(cctx)
	cancel()
	if err != nil {
		m.log.Warn("the cold-L1 rule could not read the trust domains of the repositories: each known domain stays cold until its first job ends or depot.kv.coldStart.maxWait",
			"error", err.Error())
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for d, c := range m.cold {
		if _, ok := reach[d]; !ok && len(c.jobs) == 0 {
			delete(m.cold, d)
		}
	}
}

// Tick is one INFO read with its reconcile (Spec 6.3, Spec 6.7, Spec
// 10.1.3). Run calls it; the tests call it directly.
func (m *Monitor) Tick(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, m.o.CallTimeout)
	info, err := m.o.Admin.Info(cctx)
	cancel()
	if err != nil {
		m.failedRead(err)
		return
	}
	m.mu.Lock()
	wasDown := m.down
	restart := m.runID != "" && m.runID != info.RunID
	m.fails, m.down, m.runID = 0, false, info.RunID
	m.mu.Unlock()
	m.m.SetDepotKVInfo(info.DepotKVInfo)
	if wasDown {
		m.log.Info("depot-kv is up again")
	}
	if restart {
		// Spec 6.3 "New Valkey run_id": Valkey keeps no ACL change after a
		// restart. The reconcile creates the users of the active jobs again,
		// then the cold-L1 rule applies.
		m.m.DepotKVRestarts.Inc()
		m.log.Warn("depot-kv restarted: new run_id")
	}
	m.reconcile(ctx)
	if restart && m.o.KV.ColdStart.Enabled {
		m.mu.Lock()
		m.markColdLocked()
		m.mu.Unlock()
		m.narrowCold(ctx)
	}
}

func (m *Monitor) failedRead(err error) {
	m.mu.Lock()
	m.fails++
	becameDown := m.fails >= downAfter && !m.down
	if m.fails >= downAfter {
		m.down = true
	}
	down := m.down
	m.mu.Unlock()
	if down {
		m.m.SetDepotKVDown()
	}
	if becameDown {
		m.log.Warn("depot-kv is down: jobs start without RENOVATE_REDIS_URL", "error", err.Error())
	} else if !down {
		m.log.Info("the depot-kv INFO read failed", "error", err.Error())
	}
}

// reconcile is the ACL reconcile of Spec 6.3 and Spec 10.1.3, after a good
// INFO read: ACL USERS first, then the active jobs, so that a job that
// starts between the two reads keeps its user. It deletes each plb-job-*
// user without an active job and creates again each missing user of a
// starting or running job whose Secret has RENOVATE_REDIS_URL, with the
// password of that Secret. It creates no user for a claimed job without a
// Secret or for a finishing job.
func (m *Monitor) reconcile(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, m.o.CallTimeout)
	users, err := m.o.Admin.Users(cctx)
	cancel()
	if err != nil {
		m.log.Warn("the depot-kv ACL reconcile could not read ACL USERS", "error", err.Error())
		return
	}
	have := map[string]bool{}
	for _, u := range users {
		if strings.HasPrefix(u, UserPrefix) {
			have[u] = true
		}
	}
	// Spec 10.4.5: the count of the plb-job-* names in the last answer.
	m.m.DepotKVACLUsers.WithLabelValues().Set(float64(len(have)))

	active, err := m.o.Active.ListActive(ctx)
	if err != nil {
		m.log.Warn("the depot-kv ACL reconcile could not read the active jobs", "error", err.Error())
		return
	}
	keep := map[string]bool{}
	isActive := map[uuid.UUID]bool{}
	for _, j := range active {
		keep[UserName(j.JobID)] = true
		isActive[j.JobID] = true
	}
	m.mu.Lock()
	for id := range m.ended {
		if !isActive[id] {
			delete(m.ended, id)
		}
	}
	m.mu.Unlock()
	for u := range have {
		if keep[u] {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, m.o.CallTimeout)
		err := m.o.Admin.DelUser(cctx, u)
		cancel()
		m.count("delete", err)
		if err != nil {
			// Spec 10.6 rule 2: the line names the job of the user (Spec 6.3:
			// plb-job-<jobId>); a name without a job ID has no job_id.
			args := []any{"valkey_user", u, "error", err.Error()}
			if id, perr := uuid.Parse(strings.TrimPrefix(u, UserPrefix)); perr == nil {
				args = append([]any{"job_id", id.String()}, args...)
			}
			m.log.Warn("the depot-kv ACL reconcile could not delete a user", args...)
		}
	}
	for _, j := range active {
		if (j.State != model.JobStarting && j.State != model.JobRunning) || have[UserName(j.JobID)] {
			continue
		}
		m.recreate(ctx, j)
	}
}

// recreate creates the user of an active job again from its Secret. It skips
// a job whose user the lifecycle deleted (Delete) in this term: the job has
// ended, and its row becomes finishing just after the delete (Spec 6.3).
// A Delete that reaches Valkey during the ACL SETUSER can come before it, so
// the user is deleted again when the job ended meanwhile.
func (m *Monitor) recreate(ctx context.Context, j queue.ActiveJob) {
	if m.jobEnded(j.JobID) {
		return
	}
	u, ok, err := m.o.JobUsers.JobUser(ctx, j)
	if err != nil {
		m.log.Warn("the depot-kv ACL reconcile could not read the job Secret", "job_id", j.JobID.String(), "error", err.Error())
		return
	}
	if !ok {
		return
	}
	rules, err := UserRules(u.DomainID, u.Access, m.o.KV.JobCommands, PasswordHash(u.Password))
	if err == nil {
		cctx, cancel := context.WithTimeout(ctx, m.o.CallTimeout)
		err = m.o.Admin.SetUser(cctx, UserName(j.JobID), rules)
		cancel()
	}
	m.count("recreate", err)
	if err != nil {
		m.log.Warn("the depot-kv ACL reconcile could not create a user again", "job_id", j.JobID.String(), "error", err.Error())
		return
	}
	if m.jobEnded(j.JobID) {
		cctx, cancel := context.WithTimeout(ctx, m.o.CallTimeout)
		err := m.o.Admin.DelUser(cctx, UserName(j.JobID))
		cancel()
		m.count("delete", err)
		if err != nil {
			m.log.Warn("the depot-kv ACL reconcile could not delete the user of an ended job", "job_id", j.JobID.String(), "error", err.Error())
		}
	}
}

// jobEnded reports whether the lifecycle deleted the user of the job in this
// term (Delete) and no new attempt created it since (Create).
func (m *Monitor) jobEnded(id uuid.UUID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ended[id]
}

// count adds one ACL operation to plumbline_depot_kv_acl_operations_total.
func (m *Monitor) count(op string, err error) {
	result := "ok"
	if err != nil {
		result = "error"
	}
	m.m.DepotKVACLOperations.WithLabelValues(op, result).Inc()
}

// Down is true while depot-kv is down: 2 failed INFO reads in a row, until
// one good read (Spec 6.7, Spec 10.1.3). lifecycle.KVUsers.
func (m *Monitor) Down() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.down
}

// KVDown is Down for dispatch.Depot: the tenant cap times
// depot.kv.downTenantCapFactor (Spec 6.9).
func (m *Monitor) KVDown() bool { return m.Down() }

// Cold is true while one or more trust domains of the tenant are cold (Spec
// 6.7 cold-L1 rule: the gate works for each tenant). A domain whose cold
// mark is older than depot.kv.coldStart.maxWait becomes warm here.
// dispatch.Depot.
func (m *Monitor) Cold(tenant string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	cold := false
	for d, c := range m.cold {
		if now.Sub(c.since) >= m.o.KV.ColdStart.MaxWait {
			delete(m.cold, d)
			m.log.Info("trust domain warm after depot.kv.coldStart.maxWait", "domain", d)
			continue
		}
		if tenantOf(d) == tenant {
			cold = true
		}
	}
	return cold
}

// tenantOf returns the tenant of a domain ID: the part before ".cs<hex>"
// (Spec 6.3).
func tenantOf(domainID string) string {
	t, _, _ := strings.Cut(domainID, ".")
	return t
}

// Create sends ACL SETUSER for the job user of the domain (Spec 6.3 "Per-job
// ACL user", Spec 5.1.5 step 4): the rules of UserRules with the SHA-256 of
// password. Valkey never gets the plain password, and no log line or error
// holds it or its hash. A job created while its domain is cold is "that
// first job" of Spec 6.7 step 4. lifecycle.KVUsers.
func (m *Monitor) Create(ctx context.Context, jobID uuid.UUID, domainID, access, password string) error {
	rules, err := UserRules(domainID, access, m.o.KV.JobCommands, PasswordHash(password))
	if err == nil {
		m.mu.Lock()
		delete(m.ended, jobID) // a new attempt: the reconcile keeps its user
		if c, ok := m.cold[domainID]; ok {
			c.jobs[jobID] = true
		}
		m.mu.Unlock()
		err = m.o.Admin.SetUser(ctx, UserName(jobID), rules)
	}
	m.count("create", err)
	return err
}

// Delete sends ACL DELUSER plb-job-<jobId> (Spec 6.3). A missing user is no
// error. A failed delete gets no own retry: the next reconcile deletes the
// user (Spec 10.1.3). From the call on, the reconcile does not create the
// user again (recreate), although the row of the job stays starting or
// running until the lifecycle writes finishing. lifecycle.KVUsers.
func (m *Monitor) Delete(ctx context.Context, jobID uuid.UUID) error {
	m.mu.Lock()
	m.ended[jobID] = true
	m.mu.Unlock()
	err := m.o.Admin.DelUser(ctx, UserName(jobID))
	m.count("delete", err)
	return err
}

// JobEnded reports the end of a job of the domain. The domain becomes warm
// when the job started for it after the cold mark (Spec 6.7 step 4); the
// end of a job that started before the mark changes nothing (C-2 of the M2
// plan).
// lifecycle.KVUsers.
func (m *Monitor) JobEnded(jobID uuid.UUID, domainID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.cold[domainID]; ok && c.jobs[jobID] {
		delete(m.cold, domainID)
		m.log.Info("trust domain warm: its first job after the cold mark ended", "domain", domainID, "job_id", jobID.String())
	}
}

// Started records a job that the dispatcher started for the domain while
// depot-kv is down: it has no Valkey user and no ACL call is sent, but it is
// "that first job" of a cold domain (Spec 6.7 cold-L1 rule step 4 and its
// details), so its end (JobEnded) makes the domain warm. lifecycle.KVUsers.
func (m *Monitor) Started(jobID uuid.UUID, domainID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.cold[domainID]; ok {
		c.jobs[jobID] = true
	}
}

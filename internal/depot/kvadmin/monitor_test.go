package kvadmin

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/lifecycle"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// The Monitor is the KV part of the lifecycle and the depot-kv half of the
// dispatcher seam (M2 plan Section 2.6, 2.7).
var (
	_ lifecycle.KVUsers = (*Monitor)(nil)
	_ interface {
		KVDown() bool
		Cold(string) bool
	} = (*Monitor)(nil)
	_ dispatch.Depot = struct {
		httpReady
		*Monitor
	}{}
)

type httpReady struct{}

func (httpReady) HTTPReady() bool { return true }

type fakeActive struct {
	mu    sync.Mutex
	jobs  []queue.ActiveJob
	err   error
	onGet func()
}

func (a *fakeActive) ListActive(context.Context) ([]queue.ActiveJob, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.onGet != nil {
		a.onGet()
	}
	return slices.Clone(a.jobs), a.err
}

func (a *fakeActive) set(jobs ...queue.ActiveJob) {
	a.mu.Lock()
	a.jobs = jobs
	a.mu.Unlock()
}

// fakeUsers is the JobUsers of fake Secrets: the users by job ID.
type fakeUsers map[uuid.UUID]JobUser

func (f fakeUsers) JobUser(_ context.Context, j queue.ActiveJob) (JobUser, bool, error) {
	u, ok := f[j.JobID]
	return u, ok, nil
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type rig struct {
	mon    *Monitor
	fake   *Fake
	active *fakeActive
	users  fakeUsers
	m      *metrics.Controller
	reg    *prometheus.Registry
	clock  *fakeClock
	logs   *bytes.Buffer
}

func testKV(coldStart bool) config.DepotKV {
	return config.DepotKV{
		Enabled: true, JobCommands: config.DefaultJobCommands(), InfoInterval: 30 * time.Second,
		ColdStart: config.ColdStart{Enabled: coldStart, MaxWait: 15 * time.Minute},
	}
}

func newRig(t *testing.T, kv config.DepotKV, domains ...string) *rig {
	t.Helper()
	reg := prometheus.NewRegistry()
	m, err := metrics.NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	m.TakeLease(1, metrics.LeaderSets{})
	r := &rig{fake: NewFake(), active: &fakeActive{}, users: fakeUsers{}, m: m, reg: reg,
		clock: &fakeClock{t: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}, logs: &bytes.Buffer{}}
	ds := map[string]struct{}{}
	for _, d := range domains {
		ds[d] = struct{}{}
	}
	r.mon, err = NewMonitor(MonitorOptions{
		Admin: r.fake, Active: r.active, JobUsers: r.users, KV: kv, Domains: ds, Metrics: m,
		Log: slog.New(slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug})), Now: r.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.mon.ResetTerm()
	r.mon.MarkTermCold()
	return r
}

// families returns the names of the depot-kv metric families with a series.
func (r *rig) kvFamilies(t *testing.T) []string {
	t.Helper()
	mfs, err := r.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, mf := range mfs {
		if strings.HasPrefix(mf.GetName(), "plumbline_depot_kv_") && len(mf.GetMetric()) > 0 {
			out = append(out, mf.GetName())
		}
	}
	return out
}

func (r *rig) gauge(t *testing.T, name string) float64 {
	t.Helper()
	mfs, err := r.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() == name && len(mf.GetMetric()) == 1 {
			m := mf.GetMetric()[0]
			switch {
			case m.GetGauge() != nil:
				return m.GetGauge().GetValue()
			case m.GetCounter() != nil:
				return m.GetCounter().GetValue()
			}
		}
	}
	t.Fatalf("no single series %s", name)
	return 0
}

func (r *rig) ops(op, result string) float64 {
	return value(r.m.DepotKVACLOperations.WithLabelValues(op, result))
}

// value reads a counter or a gauge.
func value(m prometheus.Metric) float64 {
	var d dto.Metric
	if err := m.Write(&d); err != nil {
		return -1
	}
	if d.GetCounter() != nil {
		return d.GetCounter().GetValue()
	}
	return d.GetGauge().GetValue()
}

func job(state model.JobState) queue.ActiveJob {
	return queue.ActiveJob{JobID: uuid.New(), State: state, TenantID: "coderpunch", Pool: "default"}
}

// Spec 10.4.5: no depot-kv gauge before the first INFO read; one good read
// sets up=1, the memory gauges and the raw Valkey counters.
func TestMonitorFirstRead(t *testing.T) {
	r := newRig(t, testKV(false))
	for _, f := range r.kvFamilies(t) {
		if f != "plumbline_depot_kv_acl_operations_total" && f != "plumbline_depot_kv_restarts_total" {
			t.Errorf("series %s before the first INFO read", f)
		}
	}
	r.fake.SetValues(metrics.DepotKVInfo{UsedMemory: 100, MaxMemory: 1000, EvictedKeys: 3,
		EvictedClients: 2, RejectedConnections: 5, KeyspaceHits: 40, KeyspaceMisses: 10})
	r.mon.Tick(context.Background())
	for name, want := range map[string]float64{
		"plumbline_depot_kv_up": 1, "plumbline_depot_kv_used_memory_bytes": 100, "plumbline_depot_kv_maxmemory_bytes": 1000,
		"plumbline_depot_kv_evicted_keys_total": 3, "plumbline_depot_kv_keyspace_hits_total": 40,
		"plumbline_depot_kv_evicted_clients_total": 2, "plumbline_depot_kv_rejected_connections_total": 5,
		"plumbline_depot_kv_keyspace_misses_total": 10, "plumbline_depot_kv_acl_users": 0,
	} {
		if got := r.gauge(t, name); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	if got := value(r.m.DepotKVRestarts); got != 0 {
		t.Errorf("restarts after the first sight = %v, want 0", got)
	}
	if r.mon.Down() || r.mon.KVDown() {
		t.Error("down after a good read")
	}
}

// Spec 6.7 gate table, Spec 10.1.3, Spec 10.4.5 (M2 Q-14): down after 2
// failed INFO reads in a row, up after one good read; while down, up is 0,
// the other series keep their value and the reconcile does nothing.
func TestMonitorDownAndUp(t *testing.T) {
	r := newRig(t, testKV(false))
	ctx := context.Background()
	r.fake.SetValues(metrics.DepotKVInfo{UsedMemory: 100})
	r.mon.Tick(ctx)
	r.fake.ResetCalls()
	r.fake.SetDown(true)
	r.mon.Tick(ctx)
	if r.mon.Down() {
		t.Error("down after one failed read")
	}
	if got := r.gauge(t, "plumbline_depot_kv_up"); got != 1 {
		t.Errorf("up after one failed read = %v, want 1", got)
	}
	r.mon.Tick(ctx)
	if !r.mon.Down() || !r.mon.KVDown() {
		t.Fatal("not down after 2 failed reads")
	}
	if got := r.gauge(t, "plumbline_depot_kv_up"); got != 0 {
		t.Errorf("up while down = %v, want 0", got)
	}
	if got := r.gauge(t, "plumbline_depot_kv_used_memory_bytes"); got != 100 {
		t.Errorf("used memory while down = %v, want the last value 100", got)
	}
	for _, c := range r.fake.Calls() {
		if c != "INFO" {
			t.Errorf("call %q while depot-kv is down: the reconcile must do nothing", c)
		}
	}
	r.fake.SetDown(false)
	r.mon.Tick(ctx)
	if r.mon.Down() {
		t.Error("still down after one good read")
	}
	if got := r.gauge(t, "plumbline_depot_kv_up"); got != 1 {
		t.Errorf("up after the good read = %v", got)
	}
}

// Spec 10.4.5: a depot-kv that is down from the start of the term exports
// up=0 after 2 failed reads (alert PlumblineDepotKvDown).
func TestMonitorDownFromStart(t *testing.T) {
	r := newRig(t, testKV(false))
	r.fake.SetDown(true)
	r.mon.Tick(context.Background())
	if slices.Contains(r.kvFamilies(t), "plumbline_depot_kv_up") {
		t.Error("up series after one failed read")
	}
	r.mon.Tick(context.Background())
	if got := r.gauge(t, "plumbline_depot_kv_up"); got != 0 {
		t.Errorf("up = %v, want 0", got)
	}
}

// Spec 6.3 and Spec 10.1.3 (M2 Q-6, Q-13): the reconcile sends ACL USERS
// before it reads the active jobs, deletes each plb-job-* user without an
// active job, keeps the admin and the users of active jobs in any state, and
// creates again the missing user of a starting or running job whose Secret
// has RENOVATE_REDIS_URL, never of a claimed job without a Secret or of a
// finishing job. acl_users counts the plb-job-* names of ACL USERS.
func TestMonitorReconcile(t *testing.T) {
	r := newRig(t, testKV(false))
	running, starting, finishing, claimed, noSecret := job(model.JobRunning), job(model.JobStarting), job(model.JobFinishing), job(model.JobClaimed), job(model.JobRunning)
	keepFinishing := job(model.JobFinishing)
	orphanID := uuid.New()
	orphan := UserName(orphanID)
	r.fake.AddUser(orphan)
	r.fake.AddUser("plb-job-not-a-uuid")
	r.fake.AddUser(UserName(keepFinishing.JobID))
	r.users[running.JobID] = JobUser{DomainID: "coderpunch", Access: jobconfig.KVReadWrite, Password: "pw-running"}
	r.users[starting.JobID] = JobUser{DomainID: "coderpunch.cs0123456789ab", Access: jobconfig.KVReadOnly, Password: "pw-starting"}
	r.users[finishing.JobID] = JobUser{DomainID: "coderpunch", Access: jobconfig.KVReadWrite, Password: "pw-finishing"}
	r.users[claimed.JobID] = JobUser{DomainID: "coderpunch", Access: jobconfig.KVReadWrite, Password: "pw-claimed"}
	var usersCalls int
	r.active.onGet = func() {
		usersCalls = slices.Index(r.fake.Calls(), "ACL USERS")
	}
	r.active.set(running, starting, finishing, claimed, noSecret, keepFinishing)
	r.mon.Tick(context.Background())

	if usersCalls < 0 {
		t.Error("the active jobs were read before ACL USERS")
	}
	if got := r.gauge(t, "plumbline_depot_kv_acl_users"); got != 3 {
		t.Errorf("acl_users = %v, want the 3 plb-job-* names of the ACL USERS answer", got)
	}
	for _, u := range []string{orphan, "plb-job-not-a-uuid"} {
		if _, ok := r.fake.User(u); ok {
			t.Errorf("user %s without an active job is not deleted", u)
		}
	}
	for _, u := range []string{"plumbline-admin", UserName(keepFinishing.JobID)} {
		if _, ok := r.fake.User(u); !ok {
			t.Errorf("user %s is deleted", u)
		}
	}
	rules, ok := r.fake.User(UserName(running.JobID))
	if !ok || strings.Join(rules, " ") != "on resetpass #"+PasswordHash("pw-running")+" resetkeys ~plb:coderpunch:* resetchannels -@all +get +set +del +ping" {
		t.Errorf("running job user: %v %v", ok, rules)
	}
	rules, ok = r.fake.User(UserName(starting.JobID))
	if !ok || rules[4] != "%R~plb:coderpunch.cs0123456789ab:*" {
		t.Errorf("starting job user: %v %v", ok, rules)
	}
	for _, j := range []queue.ActiveJob{finishing, claimed, noSecret} {
		if _, ok := r.fake.User(UserName(j.JobID)); ok {
			t.Errorf("a user was created for the %s job %v", j.State, j.JobID)
		}
	}
	if got := r.ops("recreate", "ok"); got != 2 {
		t.Errorf("recreate ok = %v, want 2", got)
	}
	if got := r.ops("delete", "ok"); got != 2 {
		t.Errorf("delete ok = %v, want 2", got)
	}

	// A failed delete gets no own retry; the next reconcile deletes it.
	// Spec 10.6 rule 2: the warning names the job (job_id) and its user.
	r.fake.AddUser(orphan)
	r.fake.FailDelUser(true)
	r.logs.Reset()
	r.mon.Tick(context.Background())
	if got := r.ops("delete", "error"); got != 1 {
		t.Errorf("delete error = %v, want 1", got)
	}
	if l := r.logs.String(); !strings.Contains(l, `"job_id":"`+orphanID.String()+`"`) || !strings.Contains(l, `"valkey_user":"`+orphan+`"`) {
		t.Errorf("the failed delete warning has no job_id and valkey_user: %s", l)
	}
	r.fake.FailDelUser(false)
	r.mon.Tick(context.Background())
	if _, ok := r.fake.User(orphan); ok {
		t.Error("the next reconcile did not delete the user")
	}
}

// Spec 6.3 "New Valkey run_id", Spec 6.9: after a restart the controller
// creates the users of the active jobs again with the password of the job
// Secret, counts plumbline_depot_kv_restarts_total and then applies the
// cold-L1 rule.
func TestMonitorRestart(t *testing.T) {
	r := newRig(t, testKV(true), "coderpunch")
	ctx := context.Background()
	j := job(model.JobRunning)
	r.users[j.JobID] = JobUser{DomainID: "coderpunch", Access: jobconfig.KVReadWrite, Password: "pw"}
	r.active.set(j)
	r.mon.Tick(ctx)
	r.clock.add(20 * time.Minute) // the term-start mark ends by maxWait
	if r.mon.Cold("coderpunch") {
		t.Fatal("still cold after maxWait")
	}
	r.fake.Restart("run-2")
	r.mon.Tick(ctx)
	if got := value(r.m.DepotKVRestarts); got != 1 {
		t.Errorf("restarts = %v, want 1", got)
	}
	rules, ok := r.fake.User(UserName(j.JobID))
	if !ok || rules[2] != "#"+PasswordHash("pw") {
		t.Errorf("the user was not created again with the Secret password: %v %v", ok, rules)
	}
	if !r.mon.Cold("coderpunch") {
		t.Error("the tenant is not cold after the restart")
	}
	calls := r.fake.Calls()
	if i := slices.Index(calls, "ACL SETUSER "+UserName(j.JobID)); i < 0 || i < slices.Index(calls, "ACL USERS") {
		t.Errorf("calls %v", calls)
	}
}

// Spec 6.7 cold-L1 rule (M2 Q-4 (b), C-2): with coldStart all domains are
// cold from the start of the term; the gate works per tenant; a domain
// becomes warm when the job started for it after the mark ends, or after
// maxWait; the end of a job that started before the mark does not warm it.
func TestMonitorCold(t *testing.T) {
	r := newRig(t, testKV(true), "coderpunch", "coderpunch.cs0123456789ab", "other")
	ctx := context.Background()
	if !r.mon.Cold("coderpunch") || !r.mon.Cold("other") {
		t.Fatal("not cold from the start of the term")
	}
	if r.mon.Cold("unknown") {
		t.Error("a tenant without a domain is cold")
	}
	before := uuid.New() // a job that started before the mark
	r.mon.Tick(ctx)      // first sight: no new mark
	if !r.mon.Cold("coderpunch") {
		t.Fatal("warm after the first read")
	}

	first := uuid.New()
	if err := r.mon.Create(ctx, first, "coderpunch", jobconfig.KVReadWrite, "pw1"); err != nil {
		t.Fatal(err)
	}
	r.mon.JobEnded(before, "coderpunch")
	if !r.mon.Cold("coderpunch") {
		t.Error("the end of a job of before the mark made the domain warm (C-2)")
	}
	r.mon.JobEnded(first, "other")
	if !r.mon.Cold("other") {
		t.Error("the end of a job of another domain made the domain warm")
	}
	r.mon.JobEnded(first, "coderpunch")
	if !r.mon.Cold("coderpunch") {
		t.Error("the tenant is warm while its second domain is cold")
	}
	second := uuid.New()
	if err := r.mon.Create(ctx, second, "coderpunch.cs0123456789ab", jobconfig.KVReadOnly, "pw2"); err != nil {
		t.Fatal(err)
	}
	r.mon.JobEnded(second, "coderpunch.cs0123456789ab")
	if r.mon.Cold("coderpunch") {
		t.Error("the tenant is cold after the first job of each domain ended")
	}
	if !r.mon.Cold("other") {
		t.Error("tenant other is warm without a job")
	}
	r.clock.add(15 * time.Minute)
	if r.mon.Cold("other") {
		t.Error("tenant other is cold after depot.kv.coldStart.maxWait")
	}
}

// C-6: after a restart, a job that started before the new run_id and ends
// after it does not warm the domain; the job started after the mark does.
func TestMonitorColdAfterRestartIgnoresOldJob(t *testing.T) {
	r := newRig(t, testKV(true), "coderpunch")
	ctx := context.Background()
	old := uuid.New()
	r.mon.Tick(ctx)
	r.clock.add(15 * time.Minute)
	if err := r.mon.Create(ctx, old, "coderpunch", jobconfig.KVReadWrite, "pw"); err != nil {
		t.Fatal(err)
	}
	if r.mon.Cold("coderpunch") {
		t.Fatal("cold before the restart")
	}
	r.fake.Restart("run-2")
	r.mon.Tick(ctx)
	r.mon.JobEnded(old, "coderpunch")
	if !r.mon.Cold("coderpunch") {
		t.Fatal("the end of a job of before the restart made the domain warm")
	}
	next := uuid.New()
	if err := r.mon.Create(ctx, next, "coderpunch", jobconfig.KVReadWrite, "pw"); err != nil {
		t.Fatal(err)
	}
	r.mon.JobEnded(next, "coderpunch")
	if r.mon.Cold("coderpunch") {
		t.Error("the end of the first job after the mark did not warm the domain")
	}
}

// Spec 6.7: with depot.kv.coldStart.enabled false no domain is ever cold.
func TestMonitorColdStartOff(t *testing.T) {
	r := newRig(t, testKV(false), "coderpunch")
	if r.mon.Cold("coderpunch") {
		t.Error("cold at the term start")
	}
	r.mon.Tick(context.Background())
	r.fake.Restart("run-2")
	r.mon.Tick(context.Background())
	if r.mon.Cold("coderpunch") {
		t.Error("cold after a restart")
	}
}

// Spec 6.3 (M2 Q-5): Create sends the rules with the SHA-256 of the
// password and counts the operation; a failed ACL SETUSER returns an error
// and counts create/error; Delete counts and a missing user is no error. No
// log line and no error holds the password or its hash (Spec 10.6 rule 5).
func TestMonitorCreateDelete(t *testing.T) {
	r := newRig(t, testKV(false), "coderpunch")
	ctx := context.Background()
	id := uuid.New()
	pw, err := jobconfig.NewKVPassword()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.mon.Create(ctx, id, "coderpunch", jobconfig.KVReadWrite, pw); err != nil {
		t.Fatal(err)
	}
	rules, _ := r.fake.User(UserName(id))
	if slices.Contains(rules, pw) || rules[2] != "#"+PasswordHash(pw) {
		t.Errorf("rules %v", rules)
	}
	r.fake.FailSetUser(true)
	err = r.mon.Create(ctx, uuid.New(), "coderpunch", jobconfig.KVReadWrite, pw)
	if err == nil {
		t.Fatal("a failed ACL SETUSER gives no error")
	}
	if strings.Contains(err.Error(), pw) || strings.Contains(err.Error(), PasswordHash(pw)) {
		t.Errorf("the error holds the password or its hash: %v", err)
	}
	if err := r.mon.Create(ctx, uuid.New(), "a*", jobconfig.KVReadWrite, pw); !errors.Is(err, ErrInvalidDomain) {
		t.Errorf("bad domain: %v", err)
	}
	if got, want := [2]float64{r.ops("create", "ok"), r.ops("create", "error")}, [2]float64{1, 2}; got != want {
		t.Errorf("create ok, error = %v, want %v", got, want)
	}
	if err := r.mon.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := r.mon.Delete(ctx, id); err != nil {
		t.Errorf("delete of a missing user: %v", err)
	}
	if _, ok := r.fake.User(UserName(id)); ok {
		t.Error("the user is not deleted")
	}
	if got := r.ops("delete", "ok"); got != 2 {
		t.Errorf("delete ok = %v", got)
	}
	// The reconcile with a Secret password and a failure: the logs hold
	// neither the password nor its hash.
	j := job(model.JobRunning)
	r.users[j.JobID] = JobUser{DomainID: "coderpunch", Access: jobconfig.KVReadWrite, Password: pw}
	r.active.set(j)
	r.mon.Tick(ctx)
	if got := r.ops("recreate", "error"); got != 1 {
		t.Errorf("recreate error = %v, want 1", got)
	}
	logs := r.logs.String()
	if logs == "" || strings.Contains(logs, pw) || strings.Contains(logs, PasswordHash(pw)) {
		t.Errorf("logs hold the password or its hash (or are empty): %s", logs)
	}
}

// Spec 10.4.5: at the end of a term the replica removes the depot-kv gauges
// and the three raw counters.
func TestMonitorRunEndsTerm(t *testing.T) {
	r := newRig(t, testKV(true), "coderpunch")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- r.mon.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(r.kvFamilies(t), "plumbline_depot_kv_up") {
		if time.Now().After(deadline) {
			t.Fatal("no INFO read after Run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, f := range r.kvFamilies(t) {
		if f != "plumbline_depot_kv_acl_operations_total" && f != "plumbline_depot_kv_restarts_total" {
			t.Errorf("series %s after the term end", f)
		}
	}
}

// NewMonitor needs its three sources.
func TestNewMonitorRequires(t *testing.T) {
	if _, err := NewMonitor(MonitorOptions{Admin: NewFake()}); err == nil {
		t.Error("NewMonitor without Active and JobUsers works")
	}
}

// Spec 6.3 "ACL reconcile" row: the reconcile never creates the user of a
// job whose user the end step deleted in this leader term. The lifecycle
// part of a term starts before the start-up tasks and so before Run (step
// F): ResetTerm at the lease take starts the term state, and the Delete of
// a conclude in the start-up phase belongs to the term. Spec 6.3 "depot-kv
// down" row, Spec 6.7: down is 2 failed INFO reads of the monitor of this
// term, so the down state of the earlier term ends at the take.
func TestMonitorResetTermKeepsStartupDelete(t *testing.T) {
	r := newRig(t, testKV(true), "coderpunch")
	ctx := context.Background()

	// The earlier term ends with depot-kv down.
	r.fake.SetDown(true)
	r.mon.Tick(ctx)
	r.mon.Tick(ctx)
	if !r.mon.Down() {
		t.Fatal("depot-kv is not down after 2 failed reads")
	}
	r.fake.SetDown(false)

	// The next lease take: the lifecycle adopts the running job J, its
	// container ends during the start-up App Sync, and markFinishing fails,
	// so the row stays running and its Secret stays.
	r.mon.ResetTerm()
	if r.mon.Down() {
		t.Error("the down state of the earlier term survives the lease take")
	}
	j := job(model.JobRunning)
	r.users[j.JobID] = JobUser{DomainID: "coderpunch", Access: jobconfig.KVReadWrite, Password: "pw-j"}
	r.active.set(j)
	if err := r.mon.Delete(ctx, j.JobID); err != nil {
		t.Fatal(err)
	}
	r.fake.ResetCalls()

	// Step F: Run starts with its first INFO read and reconcile.
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- r.mon.Run(rctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(r.fake.Calls(), "ACL USERS") {
		if time.Now().After(deadline) {
			t.Fatal("no reconcile after Run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if slices.Contains(r.fake.Calls(), "ACL SETUSER "+UserName(j.JobID)) {
		t.Errorf("the reconcile created again the user of a job that the end step deleted in this term: %v", r.fake.Calls())
	}
	if _, ok := r.fake.User(UserName(j.JobID)); ok {
		t.Error("the user of the ended job exists")
	}
}

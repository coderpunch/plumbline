package kvadmin

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// staleUsers is a JobUsers of fake Secrets that can fail the read of one job.
type staleUsers struct {
	mu    sync.Mutex
	users fakeUsers
	fail  map[uuid.UUID]bool
	reads []uuid.UUID
}

func (s *staleUsers) JobUser(_ context.Context, j queue.ActiveJob) (JobUser, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads = append(s.reads, j.JobID)
	if s.fail[j.JobID] {
		return JobUser{}, false, errors.New("kvadmin test: the Secret read failed")
	}
	u, ok := s.users[j.JobID]
	return u, ok, nil
}

// staleRig is newRig with the JobUsers staleUsers.
func staleRig(t *testing.T) (*rig, *staleUsers) {
	t.Helper()
	r := newRig(t, testKV(false))
	su := &staleUsers{users: fakeUsers{}, fail: map[uuid.UUID]bool{}}
	mon, err := NewMonitor(MonitorOptions{
		Admin: r.fake, Active: r.active, JobUsers: su, KV: r.mon.o.KV, Metrics: r.m,
		Log: slog.New(slog.NewJSONHandler(r.logs, nil)), Now: r.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	mon.ResetTerm()
	mon.MarkTermCold()
	r.mon = mon
	return r, su
}

// downNow makes the monitor see depot-kv down: 2 failed INFO reads in a row
// (Spec 6.7, Spec 10.1.3).
func (r *rig) downNow(t *testing.T) {
	t.Helper()
	r.fake.SetDown(true)
	r.mon.Tick(context.Background())
	r.mon.Tick(context.Background())
	if !r.mon.Down() {
		t.Fatal("depot-kv is not down after 2 failed INFO reads")
	}
}

// Spec 6.3 "Per-job ACL user", rows "depot-kv down" ("The end of a job
// sends no ACL DELUSER. The first ACL reconcile after the outage deletes the
// user.") and "Pod end, ... release, retry" (each attempt ends its user);
// rule I2 (the user exists only while the job exists) and "Residual risk"
// (the per-job user limits the password to the life of the job). Review
// finding m2r5 E2E-R5-01: attempt 1 has a user and ends while depot-kv is
// down (no DELUSER); attempt 2 of the same job is claimed while depot-kv is
// still down, so it gets no user and its Secret has no RENOVATE_REDIS_URL.
// The first good read after the outage deletes the user of attempt 1 (its
// name is the name of the job), although the job is active again, and does
// not create it again.
func TestMonitorReconcileDeletesUserOfEarlierAttempt(t *testing.T) {
	r, _ := staleRig(t)
	j := job(model.JobRunning)
	if err := r.mon.Create(context.Background(), j.JobID, "coderpunch", jobconfig.KVReadWrite, "pw-attempt-1"); err != nil {
		t.Fatal(err)
	}
	r.active.set(j)
	r.downNow(t)
	// Attempt 1 ends (no Delete: depot-kv is down); the dispatcher claims
	// attempt 2 (no Create: depot-kv is down). The row is running again
	// and the Secret of attempt 2 has no RENOVATE_REDIS_URL.
	r.mon.Started(j.JobID, "coderpunch")
	j.Attempt = 2
	r.active.set(j)
	r.fake.SetDown(false)
	r.mon.Tick(context.Background())

	if _, ok := r.fake.User(UserName(j.JobID)); ok {
		t.Fatal("the user of attempt 1 outlives the outage: the first reconcile after it does not delete it")
	}
	if got := r.ops("delete", "ok"); got != 1 {
		t.Errorf(`delete ok = %v, want 1 (op="delete")`, got)
	}
	r.mon.Tick(context.Background())
	if _, ok := r.fake.User(UserName(j.JobID)); ok {
		t.Error("the reconcile created the user again for a job whose Secret has no RENOVATE_REDIS_URL")
	}
	if got := r.ops("recreate", "ok") + r.ops("recreate", "error"); got != 0 {
		t.Errorf("recreate = %v, want 0", got)
	}
}

// Spec 6.3 ACL reconcile: the reconcile keeps the user of an active job in
// each case where it cannot be sure that the attempt has no user of its own:
// the Secret has RENOVATE_REDIS_URL, the Secret read fails, the job is
// claimed (Spec 5.1.5: ACL SETUSER comes before the job Secret) or
// finishing, or this monitor created the user of a new attempt after the
// ACL USERS read (its Secret can come after the read of the active jobs).
func TestMonitorReconcileKeepsUserOfCurrentAttempt(t *testing.T) {
	r, su := staleRig(t)
	withURL, readErr, claimed, finishing, starting, late := job(model.JobRunning), job(model.JobRunning),
		job(model.JobClaimed), job(model.JobFinishing), job(model.JobStarting), job(model.JobRunning)
	su.users[withURL.JobID] = JobUser{DomainID: "coderpunch", Access: jobconfig.KVReadWrite, Password: "pw-url"}
	su.users[starting.JobID] = JobUser{DomainID: "coderpunch", Access: jobconfig.KVReadOnly, Password: "pw-starting"}
	su.fail[readErr.JobID] = true
	for _, j := range []queue.ActiveJob{withURL, readErr, claimed, finishing, starting, late} {
		r.fake.AddUser(UserName(j.JobID))
	}
	// A new attempt of the job late gets its user after the ACL USERS read
	// and before its Secret exists.
	r.active.onGet = func() {
		if err := r.mon.Create(context.Background(), late.JobID, "coderpunch", jobconfig.KVReadWrite, "pw-late"); err != nil {
			t.Error(err)
		}
	}
	r.active.set(withURL, readErr, claimed, finishing, starting, late)
	r.mon.Tick(context.Background())

	for name, j := range map[string]queue.ActiveJob{
		"Secret with RENOVATE_REDIS_URL": withURL, "Secret read error": readErr, "claimed": claimed,
		"finishing": finishing, "starting with RENOVATE_REDIS_URL": starting, "created after ACL USERS": late,
	} {
		if _, ok := r.fake.User(UserName(j.JobID)); !ok {
			t.Errorf("%s: the reconcile deleted the user", name)
		}
	}
	if got := r.ops("delete", "ok") + r.ops("delete", "error"); got != 0 {
		t.Errorf("delete = %v, want 0", got)
	}
	su.mu.Lock()
	reads := su.reads
	su.mu.Unlock()
	for _, id := range reads {
		if id == claimed.JobID || id == finishing.JobID {
			t.Errorf("the reconcile read the Secret of the %v job: only starting and running jobs are checked", id)
		}
	}
	if l := r.logs.String(); !strings.Contains(l, readErr.JobID.String()) {
		t.Errorf("no warning names the job whose Secret read failed: %s", l)
	}
}

// Spec 6.3 "depot-kv down": while depot-kv is down the reconcile does
// nothing, also for the user of an earlier attempt.
func TestMonitorReconcileNothingWhileDown(t *testing.T) {
	r, _ := staleRig(t)
	j := job(model.JobRunning)
	r.fake.AddUser(UserName(j.JobID))
	r.active.set(j)
	r.downNow(t)
	if _, ok := r.fake.User(UserName(j.JobID)); !ok {
		t.Error("the user was deleted while depot-kv is down")
	}
}

package kvadmin

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/model"
)

// Spec 6.7 cold-L1 rule step 4 and its details, Spec 5.1.5 step 4 failure
// row (M2 Q-5 fail open): "that first job" is the job that the dispatcher
// started for the domain after the cold mark. A job whose ACL SETUSER
// failed still starts and runs, so its end makes the domain warm. A Create
// refused before SETUSER (a bad domain) records no job.
func TestMonitorColdFailedSetUserWarms(t *testing.T) {
	r := newRig(t, testKV(true), "coderpunch")
	ctx := context.Background()
	r.mon.Tick(ctx)
	r.fake.FailSetUser(true)
	first := uuid.New()
	if err := r.mon.Create(ctx, first, "coderpunch", jobconfig.KVReadWrite, "pw"); err == nil {
		t.Fatal("a failed ACL SETUSER gives no error")
	}
	if !r.mon.Cold("coderpunch") {
		t.Fatal("warm before the end of the first job")
	}
	r.mon.JobEnded(first, "coderpunch")
	if r.mon.Cold("coderpunch") {
		t.Error("the end of the first job after the mark did not warm the domain after a failed ACL SETUSER")
	}
}

// Spec 6.7 cold-L1 rule step 4 and its details, Spec 6.9 depot-kv down: a
// job that the dispatcher started for a cold domain while depot-kv was down
// gets no Valkey user (no ACL SETUSER), but it is "that first job": the
// lifecycle reports it with Started, and its end makes the domain warm. The
// end of a job that was not reported changes nothing.
func TestMonitorColdDownJobWarms(t *testing.T) {
	r := newRig(t, testKV(true), "coderpunch")
	ctx := context.Background()
	r.fake.SetDown(true)
	r.mon.Tick(ctx)
	r.mon.Tick(ctx)
	if !r.mon.Down() {
		t.Fatal("not down after 2 failed reads")
	}
	r.fake.ResetCalls()
	first := uuid.New()
	r.mon.Started(first, "coderpunch")
	if calls := r.fake.Calls(); len(calls) != 0 {
		t.Errorf("Started sent %v to Valkey, want nothing", calls)
	}
	r.mon.JobEnded(uuid.New(), "coderpunch")
	if !r.mon.Cold("coderpunch") {
		t.Fatal("the end of a job that was not reported made the domain warm")
	}
	r.mon.JobEnded(first, "coderpunch")
	if r.mon.Cold("coderpunch") {
		t.Error("the end of the job started while depot-kv was down did not warm the domain")
	}
}

// setUserHook is an Admin whose ACL SETUSER runs a hook just before Valkey
// gets it.
type setUserHook struct {
	*Fake
	before func(user string)
}

func (s setUserHook) SetUser(ctx context.Context, user string, rules []string) error {
	s.before(user)
	return s.Fake.SetUser(ctx, user, rules)
}

// Spec 6.3 "Per-job ACL user": the user ends in the same step as the token
// revoke, and the reconcile never creates a user for a finishing job. The
// lifecycle deletes the user (Delete) before it writes the row finishing;
// a reconcile in between still reads the row as running. It must not create
// the user of that ended job again. A new attempt of the job (Create) gets
// its user back after a Valkey restart.
func TestMonitorReconcileSkipsDeletedUser(t *testing.T) {
	r := newRig(t, testKV(false), "coderpunch")
	ctx := context.Background()
	r.mon.Tick(ctx)
	j := job(model.JobRunning)
	r.users[j.JobID] = JobUser{DomainID: "coderpunch", Access: jobconfig.KVReadWrite, Password: "pw"}
	r.active.set(j)
	if err := r.mon.Create(ctx, j.JobID, "coderpunch", jobconfig.KVReadWrite, "pw"); err != nil {
		t.Fatal(err)
	}
	if err := r.mon.Delete(ctx, j.JobID); err != nil {
		t.Fatal(err)
	}
	r.mon.Tick(ctx) // the row is still running: markFinishing has not committed
	if _, ok := r.fake.User(UserName(j.JobID)); ok {
		t.Fatal("the reconcile created the user of a job whose user the lifecycle deleted")
	}
	if got := r.ops("recreate", "ok"); got != 0 {
		t.Errorf("recreate ok = %v, want 0", got)
	}

	// A new attempt of the same job: its user is created again after a
	// Valkey restart.
	if err := r.mon.Create(ctx, j.JobID, "coderpunch", jobconfig.KVReadWrite, "pw"); err != nil {
		t.Fatal(err)
	}
	r.fake.Restart("run-2")
	r.mon.Tick(ctx)
	if _, ok := r.fake.User(UserName(j.JobID)); !ok {
		t.Fatal("the reconcile did not create the user of the new attempt again")
	}

	// A Delete whose ACL DELUSER reaches Valkey just before the ACL SETUSER
	// of the re-create: the reconcile deletes the user that it has just
	// created again.
	r.mon.o.Admin = setUserHook{Fake: r.fake, before: func(user string) {
		if user == UserName(j.JobID) {
			_ = r.mon.Delete(ctx, j.JobID)
		}
	}}
	r.fake.Restart("run-3")
	r.mon.Tick(ctx)
	if _, ok := r.fake.User(UserName(j.JobID)); ok {
		t.Fatal("the user that the reconcile created during the Delete stays")
	}
}

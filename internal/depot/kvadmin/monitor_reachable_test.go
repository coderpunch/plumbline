package kvadmin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/jobconfig"
)

// reachable returns a MonitorOptions.Reachable that gives the domains ds.
func reachable(ds ...string) func(context.Context) (map[string]struct{}, error) {
	return func(context.Context) (map[string]struct{}, error) {
		out := map[string]struct{}{}
		for _, d := range ds {
			out[d] = struct{}{}
		}
		return out, nil
	}
}

// Spec 6.7 cold-L1 rule step 2 and step 4, Spec 6.3 (a trust domain is a
// set of repositories), M2 Q-4 (b): the mark covers the known domains
// (jobconfig.KnownDomainIDs, M2 Q-11: each tenant crossed with each rule
// with hostRulesFiles), but a known domain that no repository can reach
// never gets "that first job". The monitor ends its cold state at once, so
// a tenant becomes warm when the first job of its real domain ends, and not
// only after depot.kv.coldStart.maxWait (review findings m2r3-kv-KV-R3-1
// and m2r3-rate-RG3-1).
func TestMonitorColdOnlyReachableDomains(t *testing.T) {
	const csX = ".cs0123456789ab"
	ctx := context.Background()
	t.Run("term start", func(t *testing.T) {
		// Tenants a and b; one rule with hostRulesFiles matches only
		// repositories of a, and it matches every repository of a.
		r := newRig(t, testKV(true), "a", "b", "a"+csX, "b"+csX)
		r.mon.o.Reachable = reachable("a"+csX, "b")
		r.mon.narrowCold(ctx)
		if !r.mon.Cold("a") || !r.mon.Cold("b") {
			t.Fatal("a tenant with a reachable domain is warm before its first job")
		}
		jb := uuid.New()
		if err := r.mon.Create(ctx, jb, "b", jobconfig.KVReadWrite, "pw"); err != nil {
			t.Fatal(err)
		}
		r.mon.JobEnded(jb, "b")
		if r.mon.Cold("b") {
			t.Error("tenant b is still cold after the first job of its only reachable domain ended (b.cs… has no repository)")
		}
		if !r.mon.Cold("a") {
			t.Error("tenant a is warm before the first job of a.cs… ended")
		}
		ja := uuid.New()
		if err := r.mon.Create(ctx, ja, "a"+csX, jobconfig.KVReadWrite, "pw"); err != nil {
			t.Fatal(err)
		}
		r.mon.JobEnded(ja, "a"+csX)
		if r.mon.Cold("a") {
			t.Error("tenant a is still cold after the first job of a.cs… ended (the bare domain a has no repository)")
		}
	})
	t.Run("new run_id", func(t *testing.T) {
		r := newRig(t, testKV(true), "a", "b", "a"+csX, "b"+csX)
		r.mon.o.Reachable = reachable("b")
		r.mon.Tick(ctx) // first read of the term: keeps the term-start mark
		r.mon.narrowCold(ctx)
		jb := uuid.New()
		if err := r.mon.Create(ctx, jb, "b", jobconfig.KVReadWrite, "pw"); err != nil {
			t.Fatal(err)
		}
		r.mon.JobEnded(jb, "b")
		if r.mon.Cold("b") || r.mon.Cold("a") {
			t.Fatal("cold after the first narrow")
		}
		r.fake.Restart("run-2")
		r.mon.Tick(ctx)
		if !r.mon.Cold("b") {
			t.Fatal("tenant b is warm after a new run_id")
		}
		if r.mon.Cold("a") {
			t.Error("tenant a without a reachable domain is cold after a new run_id")
		}
		jb2 := uuid.New()
		if err := r.mon.Create(ctx, jb2, "b", jobconfig.KVReadWrite, "pw"); err != nil {
			t.Fatal(err)
		}
		r.mon.JobEnded(jb2, "b")
		if r.mon.Cold("b") {
			t.Error("tenant b is still cold after its first job after the new run_id ended")
		}
	})
	t.Run("a job recorded before the narrow keeps its domain", func(t *testing.T) {
		// A domain that already has "that first job" stays cold until the
		// job ends, also when the read of the repositories missed it.
		r := newRig(t, testKV(true), "a", "a"+csX)
		j := uuid.New()
		if err := r.mon.Create(ctx, j, "a"+csX, jobconfig.KVReadWrite, "pw"); err != nil {
			t.Fatal(err)
		}
		r.mon.o.Reachable = reachable()
		r.mon.narrowCold(ctx)
		if !r.mon.Cold("a") {
			t.Fatal("the narrow ended the cold state of a domain whose first job runs")
		}
		r.mon.JobEnded(j, "a"+csX)
		if r.mon.Cold("a") {
			t.Error("tenant a is still cold after the first job ended")
		}
	})
	t.Run("read error keeps every mark", func(t *testing.T) {
		// Fail closed: without the repository read, each known domain stays
		// cold until its first job ends or maxWait (Spec 6.7 step 4).
		r := newRig(t, testKV(true), "a", "a"+csX)
		r.mon.o.Reachable = func(context.Context) (map[string]struct{}, error) {
			return nil, errors.New("database down")
		}
		r.mon.narrowCold(ctx)
		j := uuid.New()
		if err := r.mon.Create(ctx, j, "a", jobconfig.KVReadWrite, "pw"); err != nil {
			t.Fatal(err)
		}
		r.mon.JobEnded(j, "a")
		if !r.mon.Cold("a") {
			t.Error("tenant a is warm although a.cs… kept its mark")
		}
		if !strings.Contains(r.logs.String(), "database down") {
			t.Error("the failed read of the reachable domains is not logged")
		}
		r.clock.add(15 * time.Minute)
		if r.mon.Cold("a") {
			t.Error("tenant a is still cold after depot.kv.coldStart.maxWait")
		}
	})
	t.Run("nil keeps the known domains", func(t *testing.T) {
		r := newRig(t, testKV(true), "a", "a"+csX)
		r.mon.narrowCold(ctx)
		j := uuid.New()
		if err := r.mon.Create(ctx, j, "a", jobconfig.KVReadWrite, "pw"); err != nil {
			t.Fatal(err)
		}
		r.mon.JobEnded(j, "a")
		if !r.mon.Cold("a") {
			t.Error("without Reachable a known domain lost its mark")
		}
	})
}

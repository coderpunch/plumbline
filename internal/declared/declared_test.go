package declared

import (
	"context"
	"errors"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

func cfgWith(queues []config.Queue, orgs, repos map[string]string) *config.Config {
	c := config.Defaults()
	c.Tenants = []config.Tenant{{ID: "coderpunch", Orgs: []string{"coderpunch"}}}
	c.Queues = queues
	c.Assignments = config.Assignments{Orgs: orgs, Repos: repos}
	c.Pools = []config.Pool{{Name: "default", Queues: []string{"main"}}, {Name: "big", Queues: []string{"large"}}}
	return c
}

// TestReconcile: Spec 9.6 "Reconcile at start" and Spec 4.8.4, as the role
// controller behind the fence: step 1 upserts the declared queues (the file
// wins over an API queue of the same name), step 2 the assignments, step 3
// deletes a declared queue that left the file if the delete rules allow it
// and else keeps it as an API-managed queue, step 4 deletes a declared
// assignment that left the file, step 5 writes one audit row for each
// change, and a run without a difference writes nothing.
func TestReconcile(t *testing.T) {
	ctx := context.Background()
	e := queuetest.New(t)
	pool := e.Pool(dbtest.RoleController)
	fencer := leader.PoolFencer{Pool: pool}
	f := e.Lease(pool, leader.LeaseController)

	// An API queue with the name of a declared queue, and an API assignment.
	e.Exec(`INSERT INTO plumbline.worker_queue (name, description, locked) VALUES ('large', 'api', false)`)
	e.Exec(`INSERT INTO plumbline.worker_queue (name) VALUES ('apiq')`)

	c := cfgWith(
		[]config.Queue{{Name: "large", Description: "Repositories with large lock files", Locked: true},
			{Name: "canary", Description: "", Locked: false}},
		map[string]string{"Coderpunch": "canary"},
		map[string]string{"coderpunch/h3xinfra-apps": "large", "coderpunch/app": "main", "coderpunch/x": "nope"})
	res, err := Reconcile(ctx, fencer, f, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tenants != 1 || res.QueuesCreated != 1 || res.QueuesUpdated != 1 || res.AssignmentsSet != 3 || len(res.Skipped) != 1 {
		t.Fatalf("first reconcile: %+v", res)
	}
	var desc string
	var locked, declared bool
	e.Scan(`SELECT description, locked, declared FROM plumbline.worker_queue WHERE name = 'large'`, nil, &desc, &locked, &declared)
	if desc != "Repositories with large lock files" || !locked || !declared {
		t.Errorf("large: %q %v %v; the file must win", desc, locked, declared)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.queue_assignment WHERE declared AND target = 'coderpunch' AND scope = 'org'`); n != 1 {
		t.Errorf("the org assignment must be stored in lower case: %d", n)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.audit_log WHERE actor = 'system:config' AND actor_kind = 'system'`); n != 5 {
		t.Errorf("audit rows: %d, want 5 (2 queues, 3 assignments)", n)
	}
	var details string
	e.Scan(`SELECT details::text FROM plumbline.audit_log WHERE action = 'queue.update' AND target = 'queue:large'`, nil, &details)
	if details != `{"locked": true, "declared": true, "description": "Repositories with large lock files"}` {
		t.Errorf("queue.update details %s", details)
	}

	// A second run without a difference writes nothing.
	res, err = Reconcile(ctx, fencer, f, c, nil)
	if err != nil || res.Changed() {
		t.Fatalf("second reconcile: %+v, %v", res, err)
	}

	// The queue canary and the org assignment leave the file; a pending job
	// of a repository in the queue large exists.
	org := e.Org("coderpunch", "coderpunch")
	repo := e.Repo(org, "coderpunch/h3xinfra-apps")
	e.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority) VALUES (gen_random_uuid(), $1, 'api-request', 130)`, repo)
	c2 := cfgWith([]config.Queue{{Name: "large", Description: "Repositories with large lock files", Locked: true}},
		nil, map[string]string{"coderpunch/h3xinfra-apps": "large", "coderpunch/app": "main"})
	res, err = Reconcile(ctx, fencer, f, c2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.AssignmentsCleared != 1 || res.QueuesDeleted != 1 || res.QueuesReleased != 0 {
		t.Fatalf("third reconcile: %+v", res)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.worker_queue WHERE name = 'canary'`); n != 0 {
		t.Error("canary must be deleted: not locked, no assignment, no pending entry")
	}

	// large leaves the file; it is locked, so the EE delete rules keep it (U-21).
	c3 := cfgWith(nil, nil, nil)
	res, err = Reconcile(ctx, fencer, f, c3, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.AssignmentsCleared != 2 || res.QueuesReleased != 1 || res.QueuesDeleted != 0 {
		t.Fatalf("fourth reconcile: %+v", res)
	}
	e.Scan(`SELECT declared FROM plumbline.worker_queue WHERE name = 'large'`, nil, &declared)
	if declared {
		t.Error("large must stay as an API-managed queue (declared = false)")
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.worker_queue WHERE name IN ('main', 'apiq')`); n != 2 {
		t.Error("main and the API queue must stay")
	}

	// A fence of an old epoch writes nothing.
	e.ExpireLease(leader.LeaseController)
	_ = e.Lease(pool, leader.LeaseController)
	if _, err := Reconcile(ctx, fencer, f, c, nil); !errors.Is(err, leader.ErrNotLeader) {
		t.Errorf("old fence: %v", err)
	}
}

// Package declared writes the declared objects of the YAML file into the
// database at each lease take of the controller leader (Spec 9.6, Spec
// 4.8.4, Spec 3.4.6, ADR-016): the worker queues of `queues` and the
// assignments of `assignments`, marked declared, and the tenant rows of
// `tenants`.
package declared

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
)

// The SQL of the reconcile. Spec 9.6 gives the steps but no statements.
const (
	tenantSQL = `INSERT INTO plumbline.tenant (id) VALUES ($1) ON CONFLICT (id) DO NOTHING`

	// queueUpsertSQL: step 1. The WHERE clause makes a step without a
	// difference write nothing (Spec 9.6). RETURNING old gives the values
	// before the change (PostgreSQL 18); old.name is NULL for an insert.
	queueUpsertSQL = `INSERT INTO plumbline.worker_queue AS q (name, description, locked, declared)
VALUES ($1, $2, $3, true)
ON CONFLICT (name) DO UPDATE
   SET description = EXCLUDED.description, locked = EXCLUDED.locked, declared = true, updated_at = now()
 WHERE (q.description, q.locked, q.declared) IS DISTINCT FROM (EXCLUDED.description, EXCLUDED.locked, true)
RETURNING old.name IS NULL AS inserted, coalesce(old.description, '') AS description,
          coalesce(old.locked, false) AS locked, coalesce(old.declared, false) AS declared`

	queueExistsSQL = `SELECT EXISTS (SELECT 1 FROM plumbline.worker_queue WHERE name = $1)`

	// assignmentUpsertSQL: step 2.
	assignmentUpsertSQL = `INSERT INTO plumbline.queue_assignment AS a (scope, target, queue_name, declared)
VALUES ($1, $2, $3, true)
ON CONFLICT (scope, target) DO UPDATE
   SET queue_name = EXCLUDED.queue_name, declared = true, updated_at = now()
 WHERE (a.queue_name, a.declared) IS DISTINCT FROM (EXCLUDED.queue_name, true)
RETURNING old.scope IS NULL AS inserted`

	// staleAssignmentsSQL: step 4. $1 and $2 are the declared targets of
	// the file for each scope.
	staleAssignmentsSQL = `DELETE FROM plumbline.queue_assignment
 WHERE declared
   AND NOT ((scope = 'org' AND target = ANY($1::text[])) OR (scope = 'repo' AND target = ANY($2::text[])))
RETURNING scope, target, queue_name`

	// staleQueuesSQL: step 3. The EE delete rules (U-21, Spec 4.8.3): the
	// queue is not locked, no assignment names it, and no pending entry
	// has it as its effective queue. main is never deleted.
	staleQueuesSQL = `SELECT q.name, q.locked,
       EXISTS (SELECT 1 FROM plumbline.queue_assignment a WHERE a.queue_name = q.name) AS assigned,
       EXISTS (SELECT 1 FROM plumbline.job j
                 JOIN plumbline.repo_effective_queue e ON e.repo_id = j.repo_id
                WHERE j.state = 'pending' AND e.queue_name = q.name) AS in_use
  FROM plumbline.worker_queue q
 WHERE q.declared AND q.name <> 'main' AND NOT (q.name = ANY($1::text[]))
 ORDER BY q.name
   FOR UPDATE OF q`

	deleteQueueSQL  = `DELETE FROM plumbline.worker_queue WHERE name = $1`
	releaseQueueSQL = `UPDATE plumbline.worker_queue SET declared = false, updated_at = now() WHERE name = $1`

	// orgNameSQL and repoNameSQL give the stored name of an assignment
	// target for its audit row (Spec 8.3, ADR-036, ADR-037): a row that is
	// not removed first, then the highest id. The same queries as the API
	// (restapi orgByNameSQL, repoByNameSQL), so both writers give one target.
	orgNameSQL = `SELECT name FROM plumbline.org WHERE name_lower = lower($1)
 ORDER BY (removed_at IS NOT NULL), id DESC LIMIT 1`
	repoNameSQL = `SELECT full_name FROM plumbline.repo WHERE full_name_lower = lower($1)
 ORDER BY (removed_at IS NOT NULL), id DESC LIMIT 1`

	// auditSQL: step 5, one row for each change (Spec 8.3 audit catalogue:
	// actor system:config, actor_kind system).
	auditSQL = `INSERT INTO plumbline.audit_log (actor, actor_kind, action, target, result, details)
VALUES ('system:config', 'system', $1, $2, 'ok', $3::jsonb)`
)

// Result counts the changes of one reconcile.
type Result struct {
	Tenants            int // tenant rows inserted
	QueuesCreated      int
	QueuesUpdated      int
	QueuesDeleted      int
	QueuesReleased     int // kept as API-managed queues (declared = false)
	AssignmentsSet     int
	AssignmentsCleared int
	// Skipped lists the declared assignments whose queue does not exist.
	Skipped []config.DeclaredAssignment
}

// Changed reports whether the reconcile wrote anything.
func (r Result) Changed() bool {
	return r.Tenants+r.QueuesCreated+r.QueuesUpdated+r.QueuesDeleted+r.QueuesReleased+
		r.AssignmentsSet+r.AssignmentsCleared > 0
}

// Reconcile runs the steps of Spec 9.6 "Reconcile at start" in one fenced
// transaction of the leader (Spec 4.2.7 step C). It also writes the tenant
// rows of the file (Spec 3.4.6). It logs a warning for each declared queue
// and each declared assignment that names a queue no pool lists (Spec 4.8.6).
//
// Design choice: Spec 9.6 orders the queue delete (step 3) before the
// assignment delete (step 4). The reconcile runs step 4 first, so that an
// assignment that leaves the file together with its queue does not keep
// the queue as an API-managed queue. The result is otherwise the same.
func Reconcile(ctx context.Context, fencer leader.Fencer, f leader.Fence, cfg *config.Config, log *slog.Logger) (Result, error) {
	if log == nil {
		log = slog.Default()
	}
	d := cfg.Declared()
	var res Result
	err := fencer.WithFence(ctx, f, func(tx pgx.Tx) error {
		res = Result{}
		r := &reconciler{ctx: ctx, tx: tx, log: log, res: &res}
		return r.run(cfg, d)
	})
	if err != nil {
		return Result{}, err
	}
	warnWithoutPool(cfg, d, log)
	return res, nil
}

type reconciler struct {
	ctx context.Context
	tx  pgx.Tx
	log *slog.Logger
	res *Result
}

func (r *reconciler) run(cfg *config.Config, d config.Declared) error {
	for _, t := range cfg.Tenants {
		ct, err := r.tx.Exec(r.ctx, tenantSQL, t.ID)
		if err != nil {
			return fmt.Errorf("declared: tenant %s: %w", t.ID, err)
		}
		r.res.Tenants += int(ct.RowsAffected())
	}
	names := make([]string, 0, len(d.Queues))
	for _, q := range d.Queues {
		names = append(names, q.Name)
		if err := r.upsertQueue(q); err != nil {
			return err
		}
	}
	var orgs, repos []string
	for _, a := range d.Assignments {
		if a.Kind == config.AssignmentOrg {
			orgs = append(orgs, a.Target)
		} else {
			repos = append(repos, a.Target)
		}
		if err := r.upsertAssignment(a); err != nil {
			return err
		}
	}
	if err := r.clearAssignments(orgs, repos); err != nil {
		return err
	}
	return r.dropQueues(names)
}

// upsertQueue is step 1: the file wins over an API queue with the same name.
func (r *reconciler) upsertQueue(q config.DeclaredQueue) error {
	var (
		inserted, oldLocked, oldDeclared bool
		oldDesc                          string
	)
	err := r.tx.QueryRow(r.ctx, queueUpsertSQL, q.Name, q.Description, q.Locked).
		Scan(&inserted, &oldDesc, &oldLocked, &oldDeclared)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // no difference
	}
	if err != nil {
		return fmt.Errorf("declared: queue %s: %w", q.Name, err)
	}
	details := map[string]any{}
	action := "queue.update"
	if inserted {
		action = "queue.create"
		details = map[string]any{"description": q.Description, "locked": q.Locked, "declared": true}
		r.res.QueuesCreated++
	} else {
		if oldDesc != q.Description {
			details["description"] = q.Description
		}
		if oldLocked != q.Locked {
			details["locked"] = q.Locked
		}
		if !oldDeclared {
			details["declared"] = true
		}
		r.res.QueuesUpdated++
	}
	r.log.Info("declared: queue written", "queue", q.Name, "action", action)
	return r.audit(action, "queue:"+q.Name, details)
}

// upsertAssignment is step 2. An assignment to a queue that does not exist
// cannot be written (foreign key of queue_assignment); it is skipped with a
// warning. (Design choice: the load warns about such a queue name, Spec 9.2
// pools[].queues; the reconcile must not fail the lease take for it.)
func (r *reconciler) upsertAssignment(a config.DeclaredAssignment) error {
	var exists bool
	if err := r.tx.QueryRow(r.ctx, queueExistsSQL, a.Queue).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		r.log.Warn("declared: the assignment names a queue that does not exist; it is not written",
			"scope", a.Kind, "target", a.Target, "queue", a.Queue)
		r.res.Skipped = append(r.res.Skipped, a)
		return nil
	}
	var inserted bool
	err := r.tx.QueryRow(r.ctx, assignmentUpsertSQL, string(a.Kind), a.Target, a.Queue).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("declared: assignment %s %s: %w", a.Kind, a.Target, err)
	}
	r.res.AssignmentsSet++
	target, err := r.assignmentTarget(string(a.Kind), a.Target)
	if err != nil {
		return err
	}
	return r.audit("assignment.set", target, map[string]any{"queue": a.Queue})
}

// clearAssignments is step 4: a declared assignment that left the file goes.
func (r *reconciler) clearAssignments(orgs, repos []string) error {
	rows, err := r.tx.Query(r.ctx, staleAssignmentsSQL, nonNil(orgs), nonNil(repos))
	if err != nil {
		return err
	}
	type gone struct{ scope, target, queue string }
	var (
		list []gone
		g    gone
	)
	if _, err := pgx.ForEachRow(rows, []any{&g.scope, &g.target, &g.queue}, func() error {
		list = append(list, g)
		return nil
	}); err != nil {
		return err
	}
	for _, g := range list {
		r.res.AssignmentsCleared++
		r.log.Info("declared: assignment left the file and was deleted", "scope", g.scope, "target", g.target)
		target, err := r.assignmentTarget(g.scope, g.target)
		if err != nil {
			return err
		}
		if err := r.audit("assignment.clear", target, map[string]any{"queue": g.queue}); err != nil {
			return err
		}
	}
	return nil
}

// dropQueues is step 3.
func (r *reconciler) dropQueues(names []string) error {
	rows, err := r.tx.Query(r.ctx, staleQueuesSQL, nonNil(names))
	if err != nil {
		return err
	}
	type stale struct {
		name                    string
		locked, assigned, inUse bool
	}
	var list []stale
	var s stale
	if _, err := pgx.ForEachRow(rows, []any{&s.name, &s.locked, &s.assigned, &s.inUse}, func() error {
		list = append(list, s)
		return nil
	}); err != nil {
		return err
	}
	for _, q := range list {
		if !q.locked && !q.assigned && !q.inUse {
			if _, err := r.tx.Exec(r.ctx, deleteQueueSQL, q.name); err != nil {
				return err
			}
			r.res.QueuesDeleted++
			r.log.Info("declared: queue left the file and was deleted", "queue", q.name)
			if err := r.audit("queue.delete", "queue:"+q.name, map[string]any{}); err != nil {
				return err
			}
			continue
		}
		if _, err := r.tx.Exec(r.ctx, releaseQueueSQL, q.name); err != nil {
			return err
		}
		r.res.QueuesReleased++
		r.log.Warn("declared: queue left the file; the delete rules keep it as an API-managed queue",
			"queue", q.name, "locked", q.locked, "assigned", q.assigned, "pendingJobs", q.inUse)
		if err := r.audit("queue.update", "queue:"+q.name, map[string]any{"declared": false}); err != nil {
			return err
		}
	}
	return nil
}

// assignmentTarget is the audit target of an assignment (Spec 8.3):
// org:<stored org.name> or repo:<stored repo.full_name> when the row exists,
// else the lower-case key of queue_assignment.target.
//
// Design choice: without a row the reconcile has only the lower-case key
// (the load lower-cases the keys of the file, Spec 9.2 assignments), so
// that key is "the spelling of the request" of Spec 8.3.
func (r *reconciler) assignmentTarget(scope, target string) (string, error) {
	query := orgNameSQL
	if scope == string(config.AssignmentRepo) {
		query = repoNameSQL
	}
	var stored string
	err := r.tx.QueryRow(r.ctx, query, target).Scan(&stored)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return scope + ":" + target, nil
	case err != nil:
		return "", fmt.Errorf("declared: audit target %s %s: %w", scope, target, err)
	}
	return scope + ":" + stored, nil
}

func (r *reconciler) audit(action, target string, details map[string]any) error {
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = r.tx.Exec(r.ctx, auditSQL, action, target, string(b))
	return err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// warnWithoutPool logs the warnings of Spec 4.8.6: a declared queue or an
// assignment whose queue no pool lists. Its jobs stay in the queue.
func warnWithoutPool(cfg *config.Config, d config.Declared, log *slog.Logger) {
	served := func(q string) bool {
		for _, p := range cfg.Pools {
			if p.PoolServes(q) {
				return true
			}
		}
		return false
	}
	for _, q := range d.Queues {
		if !served(q.Name) {
			log.Warn("declared: no pool lists the declared queue; its jobs stay in the queue (EE-057)", "queue", q.Name)
		}
	}
	for _, a := range d.Assignments {
		if !served(a.Queue) {
			log.Warn("declared: no pool lists the queue of the assignment; its jobs stay in the queue (EE-057)",
				"scope", a.Kind, "target", a.Target, "queue", a.Queue)
		}
	}
	if !served(model.MainQueue) && len(cfg.Pools) > 0 {
		log.Warn("declared: no pool lists the queue main", "queue", model.MainQueue)
	}
}

package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
)

// The 8 worker queue operations of M3 (Spec 7.3.3, Spec 4.8.1 to 4.8.4,
// EE-123 to EE-130). Each change runs in one transaction that locks the
// worker_queue row (or the queue_assignment row of a clear) with FOR UPDATE
// before its checks. Each successful call of the 7 operations that change
// state writes one audit row ok, also a call that changes nothing, with only
// the changed fields in details (Spec 8.3); listWorkerQueues writes none.
// A call that changes a row also writes one queue.changed event in the same
// transaction (Spec 7.3.3, Spec 7.9). The event is written in the core
// function that the REST operation and the Queues screen of the Web UI
// share (Spec 8.6, ADR-038); a call that changes no row writes no event.

// WorkerQueue is the OA schema WorkerQueue (OA:L2404-L2420). description is
// always a string; an empty description is "" (Spec 7.3.3).
type WorkerQueue struct {
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Locked      bool                 `json:"locked"`
	Jobs        WorkerQueueJobCounts `json:"jobs"`
}

// WorkerQueueJobCounts is the OA schema WorkerQueueJobCounts
// (OA:L2391-L2403).
type WorkerQueueJobCounts struct {
	Pending int64 `json:"pending"`
	Running int64 `json:"running"`
}

// CreateWorkerQueueRequest is the OA schema CreateWorkerQueueRequest
// (OA:L2421-L2431) with additionalProperties false (Spec 7.2).
type CreateWorkerQueueRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

// UpdateWorkerQueueRequest is the OA schema UpdateWorkerQueueRequest
// (OA:L2432-L2443): additionalProperties false, minProperties 1.
type UpdateWorkerQueueRequest struct {
	Description *string `json:"description"`
	Locked      *bool   `json:"locked"`
}

// AssignQueueRequest is the OA schemas AssignOrgQueueRequest and
// AssignRepoQueueRequest (OA:L2444-L2462): {"queue": "<name>"} with
// additionalProperties false. The two schemas differ only in the values
// that they allow (Spec 4.8.2).
type AssignQueueRequest struct {
	Queue *string `json:"queue"`
}

// The OA messages of a refused queue value of the assign operations
// (OA:L590-L598, OA:L675-L683; Spec 7.3.3 "The assign operations use the
// OA message").
const (
	MessageOrgQueueValue  = "Queue value must be a valid queue name matching /^[a-z0-9_-]{1,64}$/; disallowed values: main, all, null"
	MessageRepoQueueValue = "Queue value must be a valid queue name matching /^[a-z0-9_-]{1,64}$/ or main; disallowed values: all, null"
)

// repoQueueReserved is the OA message of all and null on assignRepoQueue
// (OA:L679, "Queue value cannot be 'null' for repository assignment").
func repoQueueReserved(v string) string {
	return "Queue value cannot be '" + v + "' for repository assignment; disallowed values: all, null"
}

// The messages of the other answers of the queue operations.
//
// Design choice: OA gives no message for these answers; the codes of Spec
// 7.2 carry the meaning.
const (
	MessageQueueNotFound     = "the worker queue does not exist"
	MessageQueueExists       = "a worker queue with this name exists"
	MessageQueueLocked       = "the worker queue is locked; set locked to false before the delete"
	MessageQueueAssigned     = "an organization or repository assignment names the worker queue"
	MessageQueueInUse        = "a pending job has the worker queue as its effective queue"
	MessageQueueDeclared     = "the configuration file declares this worker queue"
	MessageAssignDeclared    = "the configuration file declares this assignment"
	MessageExecPoolQueue     = "the queue belongs to a pool that allows commands; only the configuration file can assign it"
	MessageQueueOrgNotFound  = "the database has no organization with this name"
	MessageReservedQueueName = "main, all and null are reserved queue names"
	MessageInvalidQueueName  = "the queue name must match ^[a-z0-9_-]{1,64}$"
)

// MaxQueueDescriptionBytes is the bound of a queue description (Spec 7.3.3).
const MaxQueueDescriptionBytes = 1024

// reservedQueueName reports main, all and null (Spec 4.8.1).
func reservedQueueName(s string) bool {
	return s == config.QueueMain || s == config.QueueAll || s == config.QueueNull
}

// validQueueName reports the queue name pattern ^[a-z0-9_-]{1,64}$ (Spec
// 4.8.1, OA QueueName).
func validQueueName(s string) bool { return queueTargetRe.MatchString(s) }

// checkDescription applies the description rule of Spec 7.3.3: at most 1024
// bytes, no U+0000 and no other control character of C0 (U+0001 to U+001F)
// or C1 (U+007F to U+009F), except tab and line feed; else 400 invalid-body.
func checkDescription(d string) error {
	if len(d) > MaxQueueDescriptionBytes {
		return apierr.Newf(apierr.CodeInvalidBody, "description is longer than %d bytes", MaxQueueDescriptionBytes)
	}
	for _, r := range d {
		if r == '\t' || r == '\n' {
			continue
		}
		if r <= 0x1f || (r >= 0x7f && r <= 0x9f) {
			return apierr.New(apierr.CodeInvalidBody, "description has a control character")
		}
	}
	return nil
}

// decodeQueueBody decodes a request body of the queue operations strictly
// (Spec 7.2): an unknown field, a body that is not a JSON object, and the
// value null for a field give 400 invalid-body. JSON Schema gives null no
// meaning for these string and boolean fields; encoding/json would read it
// as an absent field.
func decodeQueueBody(c *call, v any) error {
	body, err := readBody(c.r)
	if err != nil {
		return err
	}
	if err := apierr.DecodeStrictBytes(body, v); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return apierr.New(apierr.CodeInvalidBody, "invalid JSON body")
	}
	for k, val := range raw {
		if bytes.Equal(bytes.TrimSpace(val), []byte("null")) {
			return apierr.Newf(apierr.CodeInvalidBody, "invalid JSON body: field %s must not be null", k)
		}
	}
	return nil
}

// queueNameParam checks the path parameter {queueName} of updateWorkerQueue
// and deleteWorkerQueue (Spec 7.3.3): main, all and null get 400
// reserved-queue-name; a value that fails the pattern gets 400
// invalid-parameter. It sets the audit target queue:<name> first (Spec 8.3).
func queueNameParam(c *call) (string, error) {
	name, err := decodeSegment(c.params[0])
	if err != nil {
		return "", apierr.New(apierr.CodeInvalidParameter, MessageInvalidQueueName)
	}
	return name, checkQueueName(c, name)
}

// checkQueueName applies the rules of queueNameParam to a decoded queue
// name, after it sets the audit target (Spec 8.3).
func checkQueueName(c *call, name string) error {
	c.target = queueTarget(name)
	if reservedQueueName(name) {
		return apierr.New(apierr.CodeReservedQueueName, MessageReservedQueueName)
	}
	if !validQueueName(name) {
		return apierr.New(apierr.CodeInvalidParameter, MessageInvalidQueueName)
	}
	return nil
}

// decodeSegment decodes one escaped path segment one time (Spec 7.2 rule 1).
func decodeSegment(s string) (string, error) { return url.PathUnescape(s) }

// noContent answers 204 without a body after a change that err did not
// fail (the change committed).
func noContent(c *call, err error) error {
	if err != nil {
		return err
	}
	c.w.WriteHeader(http.StatusNoContent)
	return nil
}

// configDeclaresQueue reports whether the loaded configuration file
// declares the queue name (Spec 7.3.3, Spec 4.8.4: declared means the row
// has declared = true, or the loaded file declares it).
func (h *Handler) configDeclaresQueue(name string) bool {
	return slices.ContainsFunc(h.cfg.Queues, func(q config.Queue) bool { return q.Name == name })
}

// configDeclaresAssignment reports whether the loaded configuration file
// declares an assignment of kind for target (an organization, or
// <org>/<repo>); the keys compare without case (Spec 3.2.5, CHK-19).
func (h *Handler) configDeclaresAssignment(kind config.AssignmentKind, target string) bool {
	m := h.cfg.Assignments.Orgs
	if kind == config.AssignmentRepo {
		m = h.cfg.Assignments.Repos
	}
	for k := range m {
		if strings.EqualFold(k, target) {
			return true
		}
	}
	return false
}

// execPoolQueue reports whether a pool that allows commands serves the
// queue (Spec 4.8.5, TM-23).
func (h *Handler) execPoolQueue(name string) bool {
	return slices.Contains(h.cfg.ExecPoolQueues(), name)
}

// listQueuesSQL is the list of listWorkerQueues (Spec 7.3.3, Spec 4.8.1):
// main first, with locked true and description "" whatever the row holds,
// then the named queues by name. jobs.pending counts the pending jobs by
// their effective queue at request time; jobs.running counts the active
// jobs by their queue at dequeue time. $1 is the name filter, or NULL.
const listQueuesSQL = `WITH p AS (
  SELECT eq.queue_name, count(*) AS n
    FROM plumbline.job j
    JOIN plumbline.repo_effective_queue eq ON eq.repo_id = j.repo_id
   WHERE j.state = 'pending'
   GROUP BY eq.queue_name),
r AS (
  SELECT queue_at_dequeue AS queue_name, count(*) AS n
    FROM plumbline.job
   WHERE state <> 'pending' AND queue_at_dequeue IS NOT NULL
   GROUP BY queue_at_dequeue)
SELECT q.name,
       CASE WHEN q.name = 'main' THEN '' ELSE q.description END,
       q.name = 'main' OR q.locked,
       coalesce(p.n, 0), coalesce(r.n, 0)
  FROM plumbline.worker_queue q
  LEFT JOIN p ON p.queue_name = q.name
  LEFT JOIN r ON r.queue_name = q.name
 WHERE $1::text[] IS NULL OR q.name = ANY($1::text[])
 ORDER BY q.name <> 'main', q.name COLLATE "C"`

// listWorkerQueues is GET /system/v1/queues (EE-123, Spec 7.3.3). An
// unknown name gives no row (OA:L455-L461); a name that fails the pattern
// gets 400 invalid-parameter.
func (h *Handler) listWorkerQueues(c *call) error {
	var filter any
	if names, ok := c.r.URL.Query()["name"]; ok {
		for _, n := range names {
			if !validQueueName(n) {
				return apierr.New(apierr.CodeInvalidParameter, "name: "+MessageInvalidQueueName)
			}
		}
		filter = names
	}
	out, err := h.listQueues(c, filter)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// listQueues reads the worker queues of listWorkerQueues; filter is the
// list of names, or nil for all queues: the core of the REST operation and
// of the Queues screen of the UI (M4 Q-1).
func (h *Handler) listQueues(c *call, filter any) ([]WorkerQueue, error) {
	out := []WorkerQueue{}
	err := h.readTx(c.ctx(), func(tx pgx.Tx) error {
		rows, err := tx.Query(c.ctx(), listQueuesSQL, filter)
		if err != nil {
			return err
		}
		var q WorkerQueue
		_, err = pgx.ForEachRow(rows, []any{&q.Name, &q.Description, &q.Locked, &q.Jobs.Pending, &q.Jobs.Running},
			func() error {
				out = append(out, q)
				return nil
			})
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// The statements of the queue changes.
const (
	queueLockSQL   = `SELECT description, locked, declared FROM plumbline.worker_queue WHERE name = $1 FOR UPDATE`
	queueInsertSQL = `INSERT INTO plumbline.worker_queue (name, description, locked, declared)
VALUES ($1, $2, true, false) ON CONFLICT (name) DO NOTHING`
	queueUpdateSQL   = `UPDATE plumbline.worker_queue SET description = $2, locked = $3, updated_at = now() WHERE name = $1`
	queueAssignedSQL = `SELECT EXISTS (SELECT 1 FROM plumbline.queue_assignment WHERE queue_name = $1)`
	queueInUseSQL    = `SELECT EXISTS (SELECT 1 FROM plumbline.job j
  JOIN plumbline.repo_effective_queue eq ON eq.repo_id = j.repo_id
 WHERE j.state = 'pending' AND eq.queue_name = $1)`
	queueDeleteSQL = `DELETE FROM plumbline.worker_queue WHERE name = $1`
)

// queueRow is the locked worker_queue row of a change.
type queueRow struct {
	Description string
	Locked      bool
	Declared    bool
}

// lockQueue reads the worker_queue row with FOR UPDATE (Spec 7.3.3), or nil.
func lockQueue(ctx context.Context, tx pgx.Tx, name string) (*queueRow, error) {
	var q queueRow
	err := tx.QueryRow(ctx, queueLockSQL, name).Scan(&q.Description, &q.Locked, &q.Declared)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &q, nil
}

// createWorkerQueue is POST /system/v1/queues (EE-124, Spec 7.3.3). The new
// queue has locked true (OA:L416-L418); the answer is 201 without a body,
// with Location. A name that the configuration file declares gets 409
// declared-in-config; else an existing queue gets 409 queue-exists.
func (h *Handler) createWorkerQueue(c *call) error {
	var req CreateWorkerQueueRequest
	if err := decodeQueueBody(c, &req); err != nil {
		return err
	}
	name, err := h.createQueue(c, req)
	if err != nil {
		return err
	}
	c.w.Header().Set("Location", queuesPrefix+name)
	c.w.WriteHeader(http.StatusCreated)
	return nil
}

// createQueue runs createWorkerQueue for a decoded body and returns the
// name of the new queue: the core of the REST operation and of the queue
// create of the UI (M4 Q-1).
func (h *Handler) createQueue(c *call, req CreateWorkerQueueRequest) (string, error) {
	if req.Name == nil {
		return "", apierr.New(apierr.CodeInvalidBody, "the body is missing a required field: name")
	}
	name := *req.Name
	c.target = queueTarget(name)
	if reservedQueueName(name) {
		return "", apierr.New(apierr.CodeReservedQueueName, MessageReservedQueueName)
	}
	if !validQueueName(name) {
		return "", apierr.New(apierr.CodeInvalidBody, "name: "+MessageInvalidQueueName)
	}
	desc := ""
	if req.Description != nil {
		desc = *req.Description
	}
	if err := checkDescription(desc); err != nil {
		return "", err
	}
	ctx := c.ctx()
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		if h.configDeclaresQueue(name) {
			return apierr.New(apierr.CodeDeclaredInConfig, MessageQueueDeclared)
		}
		row, err := lockQueue(ctx, tx, name)
		if err != nil {
			return err
		}
		if row != nil && row.Declared {
			return apierr.New(apierr.CodeDeclaredInConfig, MessageQueueDeclared)
		}
		if row != nil {
			return apierr.New(apierr.CodeQueueExists, MessageQueueExists)
		}
		tag, err := tx.Exec(ctx, queueInsertSQL, name, desc)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			// A concurrent create won the insert after the lock read.
			return apierr.New(apierr.CodeQueueExists, MessageQueueExists)
		}
		if err := h.queueChanged(ctx, tx, name, events.QueueCreated, nil); err != nil {
			return err
		}
		// Design choice: the fields of a new queue are its changes, as in
		// the queue.create row of the reconcile of Spec 9.6 (declared stays
		// false, the default, so it is not a change).
		return h.audit(ctx, tx, c, auditOK, map[string]any{"description": desc, "locked": true})
	})
	if err != nil {
		return "", err
	}
	return name, nil
}

// updateWorkerQueue is PATCH /system/v1/queues/{queueName} (EE-125, Spec
// 7.3.3). The body has one or more of description and locked; an empty
// description clears it. An unknown queue gets 404 queue-not-found; a
// declared queue gets 409 declared-in-config.
//
// Design choice: the path checks come before the body checks; Spec 7.3.3
// gives the order only for the assign and clear operations.
func (h *Handler) updateWorkerQueue(c *call) error {
	name, err := queueNameParam(c)
	if err != nil {
		return err
	}
	var req UpdateWorkerQueueRequest
	if err := decodeQueueBody(c, &req); err != nil {
		return err
	}
	return noContent(c, h.updateQueue(c, name, req))
}

// updateQueue runs updateWorkerQueue for a checked name and a decoded body:
// the core of the REST operation and of the queue change of the UI (M4
// Q-1).
func (h *Handler) updateQueue(c *call, name string, req UpdateWorkerQueueRequest) error {
	if req.Description == nil && req.Locked == nil {
		return apierr.New(apierr.CodeInvalidBody, "the body must have description or locked")
	}
	if req.Description != nil {
		if err := checkDescription(*req.Description); err != nil {
			return err
		}
	}
	ctx := c.ctx()
	return h.inTx(ctx, func(tx pgx.Tx) error {
		row, err := lockQueue(ctx, tx, name)
		if err != nil {
			return err
		}
		if row == nil {
			return apierr.New(apierr.CodeQueueNotFound, MessageQueueNotFound)
		}
		if row.Declared || h.configDeclaresQueue(name) {
			return apierr.New(apierr.CodeDeclaredInConfig, MessageQueueDeclared)
		}
		details := map[string]any{}
		desc, locked := row.Description, row.Locked
		if req.Description != nil && *req.Description != desc {
			desc = *req.Description
			details["description"] = desc
		}
		if req.Locked != nil && *req.Locked != locked {
			locked = *req.Locked
			details["locked"] = locked
		}
		if len(details) > 0 {
			if _, err := tx.Exec(ctx, queueUpdateSQL, name, desc, locked); err != nil {
				return err
			}
			if err := h.queueChanged(ctx, tx, name, events.QueueUpdated, nil); err != nil {
				return err
			}
		}
		return h.audit(ctx, tx, c, auditOK, details)
	})
}

// deleteWorkerQueue is DELETE /system/v1/queues/{queueName} (EE-126, Spec
// 7.3.3, Spec 4.8.3, U-21). The checks run in this order in one
// transaction, and the first code that applies is the answer: locked
// (queue-locked), assigned (queue-assigned), in use by a pending job
// (queue-in-use), declared (declared-in-config).
func (h *Handler) deleteWorkerQueue(c *call) error {
	name, err := queueNameParam(c)
	if err != nil {
		return err
	}
	return noContent(c, h.deleteQueue(c, name))
}

// deleteQueue runs deleteWorkerQueue for a checked name: the core of the
// REST operation and of the queue delete of the UI (M4 Q-1).
func (h *Handler) deleteQueue(c *call, name string) error {
	ctx := c.ctx()
	return h.inTx(ctx, func(tx pgx.Tx) error {
		row, err := lockQueue(ctx, tx, name)
		if err != nil {
			return err
		}
		if row == nil {
			return apierr.New(apierr.CodeQueueNotFound, MessageQueueNotFound)
		}
		if row.Locked {
			return apierr.New(apierr.CodeQueueLocked, MessageQueueLocked)
		}
		var assigned, inUse bool
		if err := tx.QueryRow(ctx, queueAssignedSQL, name).Scan(&assigned); err != nil {
			return err
		}
		if assigned {
			return apierr.New(apierr.CodeQueueAssigned, MessageQueueAssigned)
		}
		// Spec 7.3.3: a guard; the effective queue of a pending entry other
		// than main comes from an assignment, so this normally finds nothing.
		if err := tx.QueryRow(ctx, queueInUseSQL, name).Scan(&inUse); err != nil {
			return err
		}
		if inUse {
			return apierr.New(apierr.CodeQueueInUse, MessageQueueInUse)
		}
		if row.Declared || h.configDeclaresQueue(name) {
			return apierr.New(apierr.CodeDeclaredInConfig, MessageQueueDeclared)
		}
		if _, err := tx.Exec(ctx, queueDeleteSQL, name); err != nil {
			return err
		}
		if err := h.queueChanged(ctx, tx, name, events.QueueDeleted, nil); err != nil {
			return err
		}
		// Design choice: a delete changes no field of the catalogue
		// (description, locked, declared), so details is {}.
		return h.audit(ctx, tx, c, auditOK, nil)
	})
}

// The statements of the assignments (Spec 3.2.5: target is the lower-case
// organization name or full repository name).
const (
	orgByNameSQL = `SELECT name, id FROM plumbline.org WHERE name_lower = lower($1)
 ORDER BY (removed_at IS NOT NULL), id DESC LIMIT 1`
	repoByNameSQL = `SELECT full_name, removed_at IS NOT NULL, id FROM plumbline.repo WHERE full_name_lower = lower($1)
 ORDER BY (removed_at IS NOT NULL), id DESC LIMIT 1`
	assignmentLockSQL = `SELECT queue_name, declared FROM plumbline.queue_assignment
 WHERE scope = $1 AND target = $2 FOR UPDATE`
	// assignmentUpsertSQL never changes a declared row: a reconcile that
	// commits a declared row after the lock read gives no row here.
	assignmentUpsertSQL = `INSERT INTO plumbline.queue_assignment (scope, target, queue_name) VALUES ($1, $2, $3)
ON CONFLICT (scope, target) DO UPDATE SET queue_name = EXCLUDED.queue_name, updated_at = now()
 WHERE NOT plumbline.queue_assignment.declared`
	assignmentDeleteSQL = `DELETE FROM plumbline.queue_assignment WHERE scope = $1 AND target = $2 AND NOT declared`
)

// assignTarget is the object of an assign or clear operation after its
// path and lookup steps.
type assignTarget struct {
	kind   config.AssignmentKind
	target string // queue_assignment.target: lower case
	name   string // the stored organization name or full repository name
	id     int64  // the org or repo row
}

// assignBody reads the body of an assign operation (Spec 7.3.3 check 1):
// a reserved or bad value gets 400 with the OA message, the code
// reserved-queue-name or invalid-body. repo allows main.
func assignBody(c *call, repo bool) (string, error) {
	msg := MessageOrgQueueValue
	if repo {
		msg = MessageRepoQueueValue
	}
	var req AssignQueueRequest
	if err := decodeQueueBody(c, &req); err != nil {
		return "", err
	}
	if req.Queue == nil {
		return "", apierr.New(apierr.CodeInvalidBody, msg)
	}
	return *req.Queue, checkAssignQueue(*req.Queue, repo)
}

// checkAssignQueue applies the value rules of assignBody to the queue q.
func checkAssignQueue(q string, repo bool) error {
	msg := MessageOrgQueueValue
	if repo {
		msg = MessageRepoQueueValue
	}
	switch {
	case repo && (q == config.QueueAll || q == config.QueueNull):
		return apierr.New(apierr.CodeReservedQueueName, repoQueueReserved(q))
	case !repo && reservedQueueName(q):
		return apierr.New(apierr.CodeReservedQueueName, msg)
	case !validQueueName(q):
		return apierr.New(apierr.CodeInvalidBody, msg)
	}
	return nil
}

// orgPath splits the path of assignOrgQueue and clearOrgQueue. The target
// function of the route (targetOrg) has set the audit target before the
// authorization; the lookup in the transaction sets it again.
func orgPath(c *call) (string, error) {
	return SplitOrgQueue(c.params[0])
}

// repoPath is orgPath for assignRepoQueue and clearRepoQueue (targetRepo).
func repoPath(c *call) (string, error) {
	org, repo, err := SplitOrgRepoQueue(c.params[0])
	if err != nil {
		return "", err
	}
	return org + "/" + repo, nil
}

// storedOrgName returns the stored name of the organization row of org
// (Spec 8.3 target org:<org>), or "" when no row has it. The read runs
// outside a transaction, before the authorization and the body checks.
//
// Design choice: a failed read gives "" (the spelling of the request); the
// operation reads the row again in its transaction and answers that fault.
func (h *Handler) storedOrgName(ctx context.Context, org string) string {
	var (
		stored string
		id     int64
	)
	if h.pool == nil || !isText(org) || h.pool.QueryRow(ctx, orgByNameSQL, org).Scan(&stored, &id) != nil {
		return ""
	}
	return stored
}

// storedRepoName is storedOrgName for repo.full_name (Spec 8.3 target
// repo:<org>/<repo>); a removed row also gives its name.
func (h *Handler) storedRepoName(ctx context.Context, full string) string {
	var (
		stored  string
		removed bool
		id      int64
	)
	if h.pool == nil || !isText(full) || h.pool.QueryRow(ctx, repoByNameSQL, full).Scan(&stored, &removed, &id) != nil {
		return ""
	}
	return stored
}

// lookupOrgTarget finds the organization of an org assignment: 404
// org-not-found only when no row exists; a removed organization keeps its
// row and stays assignable (Spec 7.3.3).
func lookupOrgTarget(ctx context.Context, tx pgx.Tx, c *call, org string) (assignTarget, error) {
	var (
		stored string
		id     int64
	)
	err := tx.QueryRow(ctx, orgByNameSQL, org).Scan(&stored, &id)
	if errors.Is(err, pgx.ErrNoRows) {
		return assignTarget{}, apierr.New(apierr.CodeOrgNotFound, MessageQueueOrgNotFound)
	}
	if err != nil {
		return assignTarget{}, err
	}
	c.target = orgTarget(stored, org)
	return assignTarget{kind: config.AssignmentOrg, target: strings.ToLower(stored), name: stored, id: id}, nil
}

// lookupRepoTarget finds the repository of a repo assignment: a repository
// without a row, or with a removed_at time, gets 404 repo-not-installed
// (Spec 7.3.3).
func lookupRepoTarget(ctx context.Context, tx pgx.Tx, c *call, full string) (assignTarget, error) {
	var (
		stored  string
		removed bool
		id      int64
	)
	err := tx.QueryRow(ctx, repoByNameSQL, full).Scan(&stored, &removed, &id)
	if errors.Is(err, pgx.ErrNoRows) {
		return assignTarget{}, apierr.New(apierr.CodeRepoNotInstalled, MessageRepoNotInstalled)
	}
	if err != nil {
		return assignTarget{}, err
	}
	c.target = repoTarget(stored, full)
	if removed {
		return assignTarget{}, apierr.New(apierr.CodeRepoNotInstalled, MessageRepoNotInstalled)
	}
	return assignTarget{kind: config.AssignmentRepo, target: strings.ToLower(stored), name: stored, id: id}, nil
}

// assign runs the checks 3 to 6 of an assign operation and the upsert
// (Spec 7.3.3): the queue (404 queue-not-found, its row locked FOR UPDATE),
// a declared assignment (409 declared-in-config), a queue of an exec pool
// (409 exec-pool-queue, TM-23). The audit row has queue when the assignment
// changed.
func (h *Handler) assign(ctx context.Context, tx pgx.Tx, c *call, t assignTarget, queueName string) error {
	row, err := lockQueue(ctx, tx, queueName)
	if err != nil {
		return err
	}
	if row == nil {
		return apierr.New(apierr.CodeQueueNotFound, MessageQueueNotFound)
	}
	var (
		cur      string
		declared bool
		exists   = true
	)
	err = tx.QueryRow(ctx, assignmentLockSQL, string(t.kind), t.target).Scan(&cur, &declared)
	if errors.Is(err, pgx.ErrNoRows) {
		exists = false
	} else if err != nil {
		return err
	}
	if declared || h.configDeclaresAssignment(t.kind, t.target) {
		return apierr.New(apierr.CodeDeclaredInConfig, MessageAssignDeclared)
	}
	if h.execPoolQueue(queueName) {
		return apierr.New(apierr.CodeExecPoolQueue, MessageExecPoolQueue)
	}
	details := map[string]any{}
	if !exists || cur != queueName {
		tag, err := tx.Exec(ctx, assignmentUpsertSQL, string(t.kind), t.target, queueName)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apierr.New(apierr.CodeDeclaredInConfig, MessageAssignDeclared)
		}
		details["queue"] = queueName
		if err := h.queueChanged(ctx, tx, queueName, events.QueueAssigned, &t); err != nil {
			return err
		}
	}
	return h.audit(ctx, tx, c, auditOK, details)
}

// clear runs the declared check of a clear operation and the delete (Spec
// 7.3.3): 204 also without an assignment; a declared assignment gets 409
// declared-in-config. The audit row has the queue of the removed
// assignment, or {} if none existed.
func (h *Handler) clear(ctx context.Context, tx pgx.Tx, c *call, t assignTarget) error {
	var (
		cur      string
		declared bool
	)
	err := tx.QueryRow(ctx, assignmentLockSQL, string(t.kind), t.target).Scan(&cur, &declared)
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if declared || h.configDeclaresAssignment(t.kind, t.target) {
		return apierr.New(apierr.CodeDeclaredInConfig, MessageAssignDeclared)
	}
	details := map[string]any{}
	if exists {
		tag, err := tx.Exec(ctx, assignmentDeleteSQL, string(t.kind), t.target)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apierr.New(apierr.CodeDeclaredInConfig, MessageAssignDeclared)
		}
		details["queue"] = cur
		if err := h.queueChanged(ctx, tx, cur, events.QueueCleared, &t); err != nil {
			return err
		}
	}
	return h.audit(ctx, tx, c, auditOK, details)
}

// assignOrgQueue is PATCH /system/v1/orgs/{org}/queue (EE-127, Spec 7.3.3):
// a named queue only. Check order: body, path, organization, queue,
// declared assignment, exec pool.
func (h *Handler) assignOrgQueue(c *call) error {
	org, pathErr := orgPath(c)
	q, err := assignBody(c, false)
	if err != nil {
		return err
	}
	c.details = map[string]any{"queue": q}
	if pathErr != nil {
		return pathErr
	}
	return noContent(c, h.assignOrg(c, org, q))
}

// assignOrg runs the organization lookup and the assign of assignOrgQueue
// for a checked organization and queue: the core of the REST operation and
// of the queue assignment of the UI (M4 Q-1).
func (h *Handler) assignOrg(c *call, org, q string) error {
	ctx := c.ctx()
	return h.inTx(ctx, func(tx pgx.Tx) error {
		t, err := lookupOrgTarget(ctx, tx, c, org)
		if err != nil {
			return err
		}
		return h.assign(ctx, tx, c, t, q)
	})
}

// clearOrgQueue is DELETE /system/v1/orgs/{org}/queue (EE-128, Spec 7.3.3).
func (h *Handler) clearOrgQueue(c *call) error {
	org, err := orgPath(c)
	if err != nil {
		return err
	}
	return noContent(c, h.clearOrg(c, org))
}

// clearOrg is the core of clearOrgQueue (M4 Q-1).
func (h *Handler) clearOrg(c *call, org string) error {
	ctx := c.ctx()
	return h.inTx(ctx, func(tx pgx.Tx) error {
		t, err := lookupOrgTarget(ctx, tx, c, org)
		if err != nil {
			return err
		}
		return h.clear(ctx, tx, c, t)
	})
}

// assignRepoQueue is PATCH /system/v1/repos/{orgRepo}/queue (EE-129, Spec
// 7.3.3): a named queue or main; main is an explicit assignment, not a
// clear (OA:L645-L651).
func (h *Handler) assignRepoQueue(c *call) error {
	full, pathErr := repoPath(c)
	q, err := assignBody(c, true)
	if err != nil {
		return err
	}
	c.details = map[string]any{"queue": q}
	if pathErr != nil {
		return pathErr
	}
	return noContent(c, h.assignRepo(c, full, q))
}

// assignRepo is the core of assignRepoQueue (M4 Q-1).
func (h *Handler) assignRepo(c *call, full, q string) error {
	ctx := c.ctx()
	return h.inTx(ctx, func(tx pgx.Tx) error {
		t, err := lookupRepoTarget(ctx, tx, c, full)
		if err != nil {
			return err
		}
		return h.assign(ctx, tx, c, t, q)
	})
}

// clearRepoQueue is DELETE /system/v1/repos/{orgRepo}/queue (EE-130, Spec
// 7.3.3): routing then falls back to the organization assignment, then to
// main (OA:L703).
func (h *Handler) clearRepoQueue(c *call) error {
	full, err := repoPath(c)
	if err != nil {
		return err
	}
	return noContent(c, h.clearRepo(c, full))
}

// clearRepo is the core of clearRepoQueue (M4 Q-1).
func (h *Handler) clearRepo(c *call, full string) error {
	ctx := c.ctx()
	return h.inTx(ctx, func(tx pgx.Tx) error {
		t, err := lookupRepoTarget(ctx, tx, c, full)
		if err != nil {
			return err
		}
		return h.clear(ctx, tx, c, t)
	})
}

// queueChanged writes the event queue.changed of a worker queue operation
// that changed a row, in its transaction tx (Spec 7.9 "Writers of the
// outbox"). For assigned and cleared, t is the organization or repository:
// event_key, org and repository and data.target come from its row;
// otherwise event_key is the queue name and the event has no organization
// and no repository (Spec 7.9 row layout). No event has a jobId.
func (h *Handler) queueChanged(ctx context.Context, tx pgx.Tx, queueName, action string, t *assignTarget) error {
	d := events.QueueChanged{Queue: queueName, Action: action}
	if t == nil {
		return h.outbox.WriteKeyed(ctx, tx, events.TypeQueueChanged, queueName, d)
	}
	name := t.name
	d.Target = &name
	if t.kind == config.AssignmentRepo {
		return h.outbox.WriteForRepo(ctx, tx, events.TypeQueueChanged, t.id, nil, d)
	}
	return h.outbox.WriteForOrg(ctx, tx, events.TypeQueueChanged, t.id, d)
}

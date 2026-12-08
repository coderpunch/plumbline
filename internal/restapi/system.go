package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// MessageResponse is the OA schema MessageResponse (OA:L2337-L2343).
type MessageResponse struct {
	Message string `json:"message"`
}

// MessageSyncEnqueued is the answer of requestAppSync (OA:L104-L108).
const MessageSyncEnqueued = "sync task successfully enqueued"

// requestAppSync is POST /system/v1/sync (EE-114, Spec 7.3.2): one task
// app-sync with executor controller; a waiting task app-sync:all absorbs
// it through its dedup key. Both cases answer 200. The audit row
// sync.request commits with the task (Spec 8.3).
func (h *Handler) requestAppSync(c *call) error {
	ctx := c.ctx()
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		if _, _, err := h.tasks.Add(ctx, tx, tasks.AppSync(model.TaskReasonAPIRequest, tasks.AppSyncPayload{}, nil)); err != nil {
			return err
		}
		return h.audit(ctx, tx, c, auditOK, nil)
	})
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, MessageResponse{Message: MessageSyncEnqueued})
	return nil
}

// AddJobRequest is the OA schema AddJobRequest (OA:L2310-L2336) with
// additionalProperties false (Spec 7.2).
type AddJobRequest struct {
	Repository      *string  `json:"repository"`
	CheckedBranches []string `json:"checkedBranches"`
}

// EnqueueJobOptions is the OA schema EnqueueJobOptions (OA:L2296-L2309) with
// additionalProperties false (Spec 7.2).
type EnqueueJobOptions struct {
	CheckedBranches []string `json:"checkedBranches"`
}

// EnqueueJobResponse is the OA schema EnqueueJobResponse (OA:L2469-L2488).
type EnqueueJobResponse struct {
	Message string `json:"message"`
	JobID   string `json:"jobId"`
	Status  string `json:"status"`
	Change  string `json:"change"`
}

// The messages of the enqueue answers (Spec 7.3.2, OA:L166-L224).
const (
	MessageMissingRepository = "Request body is missing a required field: repository"
	MessageRepoNotInstalled  = "installation does not include the given repository"
	MessageJobInserted       = "Job added to queue and is pending."
	MessageJobUpdated        = "Existing job updated and is pending."
	MessageJobUnchanged      = "Job already pending."
	// MessageBranchesNotArray is the 400 invalid-body of a checkedBranches
	// value null (Spec 7.2: OA gives the field type array without null).
	MessageBranchesNotArray = "checkedBranches must be an array"
)

// enqueueRepoJob is POST /system/v1/jobs/add (EE-116, Spec 7.3.2).
func (h *Handler) enqueueRepoJob(c *call) error {
	body, err := readBody(c.r)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return apierr.New(apierr.CodeInvalidBody, MessageMissingRepository)
	}
	var req AddJobRequest
	if err := apierr.DecodeStrictBytes(body, &req); err != nil {
		return err
	}
	if req.Repository == nil || *req.Repository == "" {
		return apierr.New(apierr.CodeInvalidBody, MessageMissingRepository)
	}
	// Spec 7.3.2 rules 1 and 2: a name that no row can have (Spec 3.2.4),
	// for example one segment, is a repository that is not in the
	// database, so it gets the 404 of rule 2 from the lookup, not a 400.
	return h.writeEnqueue(c, *req.Repository, req.CheckedBranches, nullBranches(body), nil)
}

// enqueueRepoJobScopes are the scopes of enqueueRepoJobPublic (Spec 7.3.1
// row 19, Spec 8.4): repo:write or org:write on the repository.
var enqueueRepoJobScopes = []auth.Scope{auth.ScopeRepoWrite, auth.ScopeOrgWrite}

// enqueueRepoJobPublic is POST /api/v1/repos/{orgRepo}/-/jobs/run (EE-131,
// Spec 7.3.4). The body is optional: empty, {} or EnqueueJobOptions. It
// needs repo:write or org:write on the repository (Spec 8.4): the static
// grants of the principal or the platform RBAC of the Authorizer; a lookup
// that the platform does not answer gives rbac-unavailable (authorize). An
// operation that needs only RBAC scopes writes no audit row (Spec 8.3).
func (h *Handler) enqueueRepoJobPublic(c *call) error {
	orgRepo, _, err := SplitOrgRepo(c.params[0], repoPrefix)
	if err != nil {
		return err
	}
	org, repo := splitOrgRepoName(orgRepo)
	if err := h.authorize(c, auth.Requirement{AnyOf: enqueueRepoJobScopes, Org: org, Repo: repo}); err != nil {
		return err
	}
	body, err := readBody(c.r)
	if err != nil {
		return err
	}
	var opts EnqueueJobOptions
	null := false
	if len(bytes.TrimSpace(body)) > 0 {
		if err := apierr.DecodeStrictBytes(body, &opts); err != nil {
			return err
		}
		null = nullBranches(body)
	}
	return h.writeEnqueue(c, orgRepo, opts.CheckedBranches, null, enqueueRepoJobScopes)
}

// holdsEveryName reports whether p holds one scope of anyOf on every name:
// a static grant on * (the server API secret has org:write@*). Spec 8.4
// "List filters": only such a caller gets 404 for a name that has no row; a
// static grant for one name, or a scope from the platform, gives 403, so
// the answer does not show whether a private repository exists.
func holdsEveryName(p *auth.Principal, anyOf []auth.Scope) bool {
	w := &auth.Principal{}
	for _, g := range p.Grants {
		if g.Org == auth.Any && (g.Repo == "" || g.Repo == auth.Any) {
			w.Grants = append(w.Grants, g)
		}
	}
	for _, s := range anyOf {
		repo := auth.Any
		if s == auth.ScopeOrgRead || s == auth.ScopeOrgWrite {
			repo = ""
		}
		if auth.Holds(w, s, auth.Any, repo) {
			return true
		}
	}
	return false
}

// splitOrgRepoName returns the organization (all segments but the last)
// and the repository name (the last segment) of a full name (Spec 8.3:
// "the last segment is always the repository").
func splitOrgRepoName(fullName string) (org, repo string) {
	i := strings.LastIndex(fullName, "/")
	if i < 0 {
		return fullName, ""
	}
	return fullName[:i], fullName[i+1:]
}

// readBody reads a request body up to BodyLimit (Spec 7.1). The body that
// limitBody wraps in http.MaxBytesReader gives *http.MaxBytesError above
// the limit; both paths give body-too-large.
func readBody(r *http.Request) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, BodyLimit+1))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge || len(b) > BodyLimit {
		return nil, errBodyTooLarge()
	}
	if err != nil {
		return nil, &apierr.Error{Code: apierr.CodeInvalidBody, Message: "the request body could not be read", Err: err}
	}
	return b, nil
}

// errBodyTooLarge is the answer to a body above BodyLimit (Spec 7.1).
func errBodyTooLarge() error {
	return apierr.Newf(apierr.CodeBodyTooLarge, "the request body is above the limit of %d bytes", BodyLimit)
}

// repoLookupSQL finds a repository by its full name, case-insensitively
// (Spec 7.2 rule 6). An installed row wins over a removed one.
const repoLookupSQL = `SELECT r.id, r.full_name, (r.removed_at IS NOT NULL OR o.removed_at IS NOT NULL), o.suspended,
       NOT r.enabled
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE r.full_name_lower = lower($1)
 ORDER BY (r.removed_at IS NOT NULL), r.id DESC
 LIMIT 1`

// repoRef is a repository that a request names.
type repoRef struct {
	ID        int64
	FullName  string
	Removed   bool
	Suspended bool
	// Disabled is enabled = false (Spec 3.2.4): an enqueue refuses it (Spec
	// 4.7.2, Spec 7.3.2 rule 2).
	Disabled bool
}

// storableRepoRe is the CHECK of repo.full_name (migration 0001, Spec
// 3.2.4): segments of [A-Za-z0-9._-], at least two, none of them "." or
// "..".
var storableRepoRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+$`)

// storableRepoName reports whether a repo row can have the name. The audit
// target of a 404 repo-not-installed uses the spelling of the request only
// for such a name; any other name gives the target NULL (Spec 8.3).
func storableRepoName(name string) bool {
	if !storableRepoRe.MatchString(name) {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// lookupRepo returns the repository, or nil if no row has the name.
func lookupRepo(ctx context.Context, q pgx.Tx, name string) (*repoRef, error) {
	if !isText(name) {
		// A name from the body or the query that no row can have: no row
		// (Spec 7.3.2 rule 2, Spec 7.3.4; M3 round 3 RPT-02).
		return nil, nil
	}
	var r repoRef
	err := q.QueryRow(ctx, repoLookupSQL, name).Scan(&r.ID, &r.FullName, &r.Removed, &r.Suspended, &r.Disabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// The bounds of checkedBranches (Spec 7.3.2 rule 1, Spec 7.3.4, Spec
// 11.5.5 TM-22). They are the bounds of the stored list (Spec 3.3.2) and of
// config.json of the job (Spec 5.4.1), so they live in internal/model.
const (
	MaxCheckedBranches = model.MaxCheckedBranches
	MaxBranchBytes     = model.MaxBranchBytes
)

// nullBranches reports a checkedBranches value null in a body that
// apierr.DecodeStrictBytes accepted. encoding/json reads null as an absent
// list, but OA AddJobRequest and EnqueueJobOptions give the field type
// array without null, so null fails the schema (Spec 7.2 invalid-body).
//
// Design choice: the check is local to the two enqueue operations, as in
// decodeQueueBody; apierr.DecodeStrictBytes keeps null for the fields of
// other bodies (M3 review M3R2-API-01).
func nullBranches(body []byte) bool {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return false
	}
	v, ok := raw["checkedBranches"]
	return ok && bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}

// checkBranches refuses a checkedBranches list outside the bounds with 400
// invalid-body, before the enqueue (Spec 7.3.2 rule 1): PostgreSQL text
// refuses a NUL byte, and the controller copies the list into config.json
// of the job.
func checkBranches(branches []string) error {
	if len(branches) > MaxCheckedBranches {
		return apierr.Newf(apierr.CodeInvalidBody, "checkedBranches has more than %d items", MaxCheckedBranches)
	}
	for i, b := range branches {
		switch {
		case b == "":
			return apierr.Newf(apierr.CodeInvalidBody, "checkedBranches[%d] is empty", i)
		case len(b) > MaxBranchBytes:
			return apierr.Newf(apierr.CodeInvalidBody, "checkedBranches[%d] is longer than %d bytes", i, MaxBranchBytes)
		case !model.ValidCheckedBranch(b):
			return apierr.Newf(apierr.CodeInvalidBody, "checkedBranches[%d] has a control character", i)
		}
	}
	return nil
}

// enqueue runs the rules 2 to 4 of enqueueRepoJob (Spec 7.3.2) for the
// repository name: 404 repo-not-installed for an unknown or removed
// repository, a state other than installed or enabled = false (Spec
// 4.7.2), 404 installation-suspended for a suspended installation, else the
// enqueue upsert of Spec 3.3.2 with the reason (below), the priority of
// Spec 4.6 (130, ADR-021) and not_before now(). The answer always names the
// pending entry. The audit row job.enqueue of the System operation commits
// with the upsert (Spec 8.3).
//
// anyOf are the scopes of a scoped operation (row 19), nil for the System
// operation: a caller of the scoped operation that does not hold them on
// every name gets 403 for a name without a row, not 404 (Spec 8.4 "List
// filters"). null is a checkedBranches value null (nullBranches): 400
// invalid-body, as a bad list.
//
// reason is api-request for the two REST operations and web-ui for the
// actions Run job and Create/Rebase of the UI (Spec 8.6, FR-UI-008); the
// priority of Spec 4.6 and the label reason of
// plumbline_jobs_enqueued_total follow it (Spec 10.4.2).
func (h *Handler) enqueue(c *call, name string, branches []string, null bool, anyOf []auth.Scope, reason model.Reason) (queue.EnqueueResult, error) {
	ctx := c.ctx()
	err := checkBranches(branches)
	if null {
		err = apierr.New(apierr.CodeInvalidBody, MessageBranchesNotArray)
	}
	if err != nil {
		// Spec 8.3: the target is set before the error check, so the failed
		// row of the System operation names the repository; Spec 7.3.2: the
		// 400 comes before the lookup of rule 2, also for an unknown name.
		if c.rt != nil && c.rt.audit != "" {
			c.target = repoTarget(h.storedRepoName(ctx, name), name)
		}
		return queue.EnqueueResult{}, err
	}
	var res queue.EnqueueResult
	err = h.inTx(ctx, func(tx pgx.Tx) error {
		ref, err := lookupRepo(ctx, tx, name)
		if err != nil {
			return err
		}
		if ref == nil {
			if anyOf != nil && !holdsEveryName(c.p, anyOf) {
				return errForbidden{}
			}
			if storableRepoName(name) {
				c.target = "repo:" + name
			}
			return apierr.New(apierr.CodeRepoNotInstalled, MessageRepoNotInstalled)
		}
		c.target = "repo:" + ref.FullName
		if ref.Removed || ref.Disabled {
			return apierr.New(apierr.CodeRepoNotInstalled, MessageRepoNotInstalled)
		}
		if ref.Suspended {
			return apierr.New(apierr.CodeInstallationSuspended, MessageRepoNotInstalled)
		}
		res, err = h.queue.Enqueue(ctx, tx, queue.EnqueueRequest{
			RepoID:          ref.ID,
			Reason:          string(reason),
			Priority:        h.priority(reason, ref.FullName),
			CheckedBranches: branches,
			RequestedBy:     c.p.Subject,
		})
		if err != nil {
			return err
		}
		return h.audit(ctx, tx, c, auditOK, map[string]any{"jobId": res.JobID.String(), "enqueueResult": res.Change})
	})
	if err != nil {
		return queue.EnqueueResult{}, err
	}
	if h.metrics.Common != nil {
		h.metrics.Common.JobsEnqueued.WithLabelValues(string(reason), res.Change).Inc()
	}
	return res, nil
}

// writeEnqueue runs enqueue with the reason api-request and writes the
// EnqueueJobResponse of Spec 7.3.2: 201 for a new pending entry, else 200.
func (h *Handler) writeEnqueue(c *call, name string, branches []string, null bool, anyOf []auth.Scope) error {
	res, err := h.enqueue(c, name, branches, null, anyOf, model.ReasonAPIRequest)
	if err != nil {
		return err
	}
	status, msg := http.StatusOK, MessageJobUnchanged
	switch res.Change {
	case queue.ChangeInserted:
		status, msg = http.StatusCreated, MessageJobInserted
	case queue.ChangeUpdated:
		msg = MessageJobUpdated
	}
	h.writeJSON(c, status, EnqueueJobResponse{
		Message: msg, JobID: res.JobID.String(), Status: model.JobPending.ActiveJobStatus(), Change: res.Change,
	})
	return nil
}

// getPrometheusMetrics is GET /metrics on port 8080 (EE-113, Spec 7.3.7):
// no authentication; the Plumbline and Go runtime metrics in the
// Prometheus text format. The role wiring sets Metrics.Gatherer; without
// one the answer is a 500.
func (h *Handler) getPrometheusMetrics(c *call) error {
	g := h.metrics.Gatherer
	if g == nil {
		return errors.New("restapi: GET /metrics without a gatherer")
	}
	promhttp.HandlerFor(g, promhttp.HandlerOpts{}).ServeHTTP(c.w, c.r)
	return nil
}

// Task is the OA schema Task (OA:L2770-L2831): TaskExternal or
// TaskInternal with addedAt and attempts (Spec 4.10.4).
type Task struct {
	ID       string `json:"id"` // always a string (EE-096)
	Action   string `json:"action"`
	Priority int    `json:"priority"`
	Reason   string `json:"reason"`
	Type     string `json:"type"`
	orgFields
	Repositories []string `json:"repositories"`
	AddedAt      Time     `json:"addedAt"`
	Attempts     int      `json:"attempts"`
}

// orgFields are the fields of the OA schema OrganizationBase
// (OA:L2579-L2595). A NULL column is absent.
type orgFields struct {
	OrganizationName    *string `json:"organizationName,omitempty"`
	InstallationID      *int64  `json:"installationId,omitempty"`
	Suspended           *bool   `json:"suspended,omitempty"`
	RepositorySelection *string `json:"repositorySelection,omitempty"`
}

// queuePageSize is the page of getTaskQueue and getJobQueue: 100 items at
// most (OA:L332-L337, OA:L351).
const queuePageSize = 100

// taskQueueSQL lists the open tasks in claim order: priority, highest
// first, then addedAt (Spec 7.2 keyset (priority, added_at, id)).
//
// Design choice: "open" are the rows of table task, pending and running;
// a finished task is in task_history. The id compares in the collation C,
// so the order does not depend on the database locale.
//
// Design choice: an external task with no org row (the app-sync task of a
// new installation, Spec 4.2.2) has no organizationName, which OA
// TaskExternal requires (OA:L2596-L2604, L2795-L2808); the view shows it
// with type internal, which TaskInternal allows without an organization.
// Spec 4.10.4 maps the org fields only from the org row.
const taskQueueSQL = `SELECT t.id, t.action, t.priority, t.reason,
       CASE WHEN t.type = 'external' AND o.id IS NULL THEN 'internal' ELSE t.type::text END,
       t.repositories, t.added_at, t.attempts,
       o.name, o.installation_id, o.suspended, o.repository_selection
  FROM plumbline.task t
  LEFT JOIN plumbline.org o ON o.id = t.org_id
 WHERE ($1::int IS NULL
        OR (-t.priority, t.added_at, t.id COLLATE "C") > (-$1::int, $2::timestamptz, $3::text COLLATE "C"))
 ORDER BY -t.priority, t.added_at, t.id COLLATE "C"
 LIMIT $4`

// getTaskQueue is GET /system/v1/tasks/queue (EE-120, Spec 7.3.2, Spec
// 4.10.4) with the extension query parameter cursor.
func (h *Handler) getTaskQueue(c *call) error {
	const op = "getTaskQueue"
	var args = []any{nil, nil, nil, queuePageSize + 1}
	if cur := c.r.URL.Query().Get("cursor"); cur != "" {
		k, err := DecodeCursor(cur, op, "", 3)
		if err != nil {
			return err
		}
		p, err1 := strconv.Atoi(k[0])
		t, err2 := parseCursorTime(k[1])
		if err1 != nil || err2 != nil {
			return apierr.New(apierr.CodeInvalidCursor, MessageInvalidCursor)
		}
		args = []any{p, t, k[2], queuePageSize + 1}
	}
	rows, err := h.pool.Query(c.ctx(), taskQueueSQL, args...)
	if err != nil {
		return err
	}
	out := []Task{}
	for rows.Next() {
		var (
			t     Task
			added time.Time
		)
		if err := rows.Scan(&t.ID, &t.Action, &t.Priority, &t.Reason, &t.Type, &t.Repositories, &added, &t.Attempts,
			&t.OrganizationName, &t.InstallationID, &t.Suspended, &t.RepositorySelection); err != nil {
			rows.Close()
			return err
		}
		t.AddedAt = Time(added)
		if t.Repositories == nil {
			t.Repositories = []string{}
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(out) > queuePageSize {
		last := out[queuePageSize-1]
		SetNextPage(c.w.Header(), c.r, EncodeCursor(op, "", []string{
			strconv.Itoa(last.Priority), formatCursorTime(time.Time(last.AddedAt)), last.ID,
		}))
		out = out[:queuePageSize]
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// Job is the OA schema Job (OA:L2607-L2626) with the extension field
// plumblinePool (Spec 7.3.2) and plumblineOutcome (Spec 7.2), which is
// null for an active job.
type Job struct {
	JobID      string  `json:"jobId"`
	Repository string  `json:"repository"`
	Priority   int     `json:"priority"`
	Reason     string  `json:"reason"`
	QueueName  *string `json:"queueName,omitempty"`
	orgFields
	AddedAt          Time    `json:"addedAt"`
	StartedAt        *Time   `json:"startedAt,omitempty"`
	LastAlive        *Time   `json:"lastAlive,omitempty"`
	Attempts         int     `json:"attempts"`
	PlumblinePool    *string `json:"plumblinePool"`
	PlumblineOutcome *string `json:"plumblineOutcome"`
}

// JobQueue is the OA schema JobQueue (OA:L2832-L2845).
type JobQueue struct {
	Running []Job `json:"running"`
	Pending []Job `json:"pending"`
}

// activeJobSelect selects the Job fields of the active rows (Spec 7.3.2):
// queueName is the effective queue for pending, the queue at dequeue time
// for the other states (U-24). g, k1 and k2 are the keyset of getJobQueue.
//
// The pending group sorts by order_at, the age of the claim order (Spec
// 4.9.4 step 4); addedAt stays added_at, the real enqueue time (Spec 3.3).
//
// Design choice: the running list is by startedAt, and a claimed or
// starting job that has no startedAt yet sorts by its claimed_at.
const activeJobSelect = `SELECT j.id, r.full_name, j.priority, j.reason,
       CASE WHEN j.state = 'pending' THEN eq.queue_name ELSE j.queue_at_dequeue END,
       o.name, o.installation_id, o.suspended, o.repository_selection,
       j.added_at, j.started_at, j.last_alive, j.attempts, j.pool,
       CASE WHEN j.state = 'pending' THEN 1 ELSE 0 END AS g,
       CASE WHEN j.state = 'pending' THEN -j.priority ELSE 0 END AS k1,
       CASE WHEN j.state = 'pending' THEN j.order_at ELSE coalesce(j.started_at, j.claimed_at) END AS k2
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
  JOIN plumbline.org o ON o.id = r.org_id
  LEFT JOIN plumbline.repo_effective_queue eq ON eq.repo_id = j.repo_id`

// jobQueueSQL is the page of getJobQueue (Spec 7.2 keyset (group,
// priority, order_at, id)): the active jobs by startedAt, then the pending
// jobs in the claim order of Spec 4.9.4 by priority and age (order_at).
//
// Design choice: the claim order of Spec 4.9.4 also has the tenant and
// organization round robin, which changes with each claim; the page order
// leaves it out and uses the stable keyset of the table of Spec 7.2.
const jobQueueSQL = `SELECT * FROM (` + activeJobSelect + `) q
 WHERE ($1::int IS NULL OR (g, k1, k2, id) > ($1::int, $2::int, $3::timestamptz, $4::uuid))
 ORDER BY g, k1, k2, id
 LIMIT $5`

// getJobQueue is GET /system/v1/jobs/queue (EE-121, Spec 7.3.2): the lists
// running and pending with at most 100 jobs together, with the extension
// query parameter cursor.
func (h *Handler) getJobQueue(c *call) error {
	const op = "getJobQueue"
	args := []any{nil, nil, nil, nil, queuePageSize + 1}
	if cur := c.r.URL.Query().Get("cursor"); cur != "" {
		k, err := DecodeCursor(cur, op, "", 4)
		if err != nil {
			return err
		}
		g, err1 := strconv.Atoi(k[0])
		k1, err2 := strconv.Atoi(k[1])
		k2, err3 := parseCursorTime(k[2])
		id, err4 := uuid.Parse(k[3])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return apierr.New(apierr.CodeInvalidCursor, MessageInvalidCursor)
		}
		args = []any{g, k1, k2, id, queuePageSize + 1}
	}
	rows, err := h.pool.Query(c.ctx(), jobQueueSQL, args...)
	if err != nil {
		return err
	}
	type keyed struct {
		job   Job
		g, k1 int
		k2    time.Time
	}
	var list []keyed
	for rows.Next() {
		var k keyed
		j, err := scanJob(rows, &k.g, &k.k1, &k.k2)
		if err != nil {
			rows.Close()
			return err
		}
		k.job = j
		list = append(list, k)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(list) > queuePageSize {
		last := list[queuePageSize-1]
		SetNextPage(c.w.Header(), c.r, EncodeCursor(op, "", []string{
			strconv.Itoa(last.g), strconv.Itoa(last.k1), formatCursorTime(last.k2), last.job.JobID,
		}))
		list = list[:queuePageSize]
	}
	out := JobQueue{Running: []Job{}, Pending: []Job{}}
	for _, k := range list {
		if k.g == 0 {
			out.Running = append(out.Running, k.job)
		} else {
			out.Pending = append(out.Pending, k.job)
		}
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// scanJob scans one row of activeJobSelect; extra receives the keyset
// columns.
func scanJob(rows pgx.Rows, extra ...any) (Job, error) {
	var (
		j     Job
		id    uuid.UUID
		added time.Time
		start *time.Time
		alive *time.Time
	)
	dest := []any{&id, &j.Repository, &j.Priority, &j.Reason, &j.QueueName,
		&j.OrganizationName, &j.InstallationID, &j.Suspended, &j.RepositorySelection,
		&added, &start, &alive, &j.Attempts, &j.PlumblinePool}
	if err := rows.Scan(append(dest, extra...)...); err != nil {
		return Job{}, err
	}
	j.JobID = id.String()
	j.AddedAt = Time(added)
	j.StartedAt = timePtr(start)
	j.LastAlive = timePtr(alive)
	return j, nil
}

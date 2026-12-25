// Package tasks is the task runner of Plumbline: the task actions and task
// types of Spec 4.10.2, their dedup keys and payloads, and the claim, renew
// and complete loop of Spec 4.10.3 on queue.Tasks (EE-048, ADR-004).
//
// The executors are the roles api and controller. The runner of the
// controller runs only on the leader, and its claim and result writes run
// behind the fence of the term (Spec 4.10.3, ADR-005, U-19). The runner of
// the api role needs no leader.
package tasks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// Fixed dedup keys of Spec 4.10.2.
const (
	KeyAppSyncAll    = "app-sync:all"
	KeyPurge         = "purge"
	KeyRollupRepair  = "rollup-repair"
	KeyRetention     = "retention"
	KeyLogExpire     = "log-expire"
	KeySessionExpire = "session-expire"
	KeyRemediateScan = "remediate-scan"
)

// AppSyncKey is the dedup key of an app-sync task: app-sync:all for all
// installations, app-sync:<installation ID> for one (Spec 4.10.2). A webhook
// sync uses the key of its installation, so a periodic sync never absorbs
// it (Spec 4.10.2).
func AppSyncKey(installationID int64) string {
	if installationID == 0 {
		return KeyAppSyncAll
	}
	return "app-sync:" + strconv.FormatInt(installationID, 10)
}

// AppSyncBatchKey is the dedup key of a child app-sync task of the mode
// batch (Spec 4.2.5): app-sync:batch:<id>[,<id>...] in the order of the
// group, also for a group of one.
//
// Design choice: Spec 4.10.2 gives no key for a batch child. A child is
// part of the periodic sync, and "a periodic sync never absorbs a webhook
// sync" (Spec 4.10.2). The key app-sync:<installation ID> of a child of one
// installation would absorb the webhook sync of that installation, which
// then loses fromWebhook: true (Spec 4.2.4). Thus, each child key has the
// prefix app-sync:batch:.
func AppSyncBatchKey(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return "app-sync:batch:" + strings.Join(parts, ",")
}

// WebhookReconcileKey is the dedup key of a webhook-reconcile task (M7).
func WebhookReconcileKey(repoID int64) string {
	return "webhook-reconcile:" + strconv.FormatInt(repoID, 10)
}

// IngestKey is the dedup key of an ingest task (Spec 4.10.2).
func IngestKey(jobID string) string { return "ingest:" + jobID }

// PackageFanoutKey is the dedup key of a package-fanout task (Spec 4.10.2;
// Design choice: M5 Q-35): package-fanout:<Plumbline-Request-Id>.
func PackageFanoutKey(requestID string) string { return "package-fanout:" + requestID }

// DepotKVPurgeKey is the dedup key of a depot-kv-purge task (M2).
func DepotKVPurgeKey(domainID string) string { return "depot-kv-purge:" + domainID }

// M1Actions are the task actions of milestone M1 (Spec 13.4.3): App Sync,
// the scheduler fires, the purge of the System API, the cleanups and the
// result ingest. The other actions are later milestones: rollup-repair (M3
// reports), depot-kv-purge (M2), remediate-scan and package-fanout (M5) and
// webhook-reconcile (M7). Their handlers register through the same Handler
// interface.
var M1Actions = []model.TaskAction{
	model.TaskAppSync, model.TaskScheduleFire, model.TaskPurge, model.TaskRetention,
	model.TaskLogExpire, model.TaskSessionExpire, model.TaskIngest,
}

// M2Actions are the task actions of milestone M2 (Spec 13.4.4): the M1
// actions and depot-kv-purge (Spec 4.10.2, Spec 7.4). The controller role
// passes them as Config.Required once it registers the purge handler.
var M2Actions = append(append([]model.TaskAction(nil), M1Actions...), model.TaskDepotKVPurge)

// M3Actions are the task actions of milestone M3 (Spec 13.4.5): the M2
// actions and rollup-repair (Spec 3.6.4, Spec 7.6). The controller role
// passes them as Config.Required once it registers the repair handler.
var M3Actions = append(append([]model.TaskAction(nil), M2Actions...), model.TaskRollupRepair)

// APIActionsM5 are the task actions of the executor api at milestone M5
// (Spec 13.4.7, Spec 4.10.2, I-07): the M4 api actions (purge, log-expire,
// session-expire, ingest) plus package-fanout and remediate-scan. The api
// role passes them as Config.Required once it registers both handlers.
var APIActionsM5 = []model.TaskAction{
	model.TaskPurge, model.TaskLogExpire, model.TaskSessionExpire, model.TaskIngest,
	model.TaskPackageFanout, model.TaskRemediateScan,
}

// PackageFanoutPayload is the payload of a package-fanout task (Spec
// 4.10.2, Spec 7.7 package job trigger). The column task.repositories stays
// empty: a fan-out can name 10000 repositories (Design choice: M5 Q-35).
type PackageFanoutPayload struct {
	// RepoIDs are the repo.id values that the trigger matched, in its order.
	RepoIDs []int64 `json:"repoIds"`
	// RequestedBy is the actor of the trigger; each job gets it in
	// requested_by.
	RequestedBy string `json:"requestedBy"`
	// Done is the checkpoint of the handler: the number of RepoIDs that
	// committed batches enqueued. A retry, or a worker that takes the task
	// after an expired lease, starts there (Design choice: M5 Q-36).
	Done int `json:"done,omitempty"`
}

// PackageFanout is the task of the package job trigger (Spec 7.7, Spec
// 4.10.2; Design choice: M5 Q-35): reason api-request, the key
// package-fanout:<Plumbline-Request-Id>, the priority of the action (40).
// orgID nil gives type internal (the system path, enqueueSystemPackageJobs);
// else type external with that org_id (one organization,
// enqueueOrgPackageJobs). The trigger inserts no task without a match.
func PackageFanout(orgID *int64, repoIDs []int64, requestID, requestedBy string) (queue.NewTask, error) {
	if requestID == "" {
		return queue.NewTask{}, errors.New("package-fanout: no request ID")
	}
	if len(repoIDs) == 0 {
		return queue.NewTask{}, errors.New("package-fanout: no repository")
	}
	for _, id := range repoIDs {
		if id <= 0 {
			return queue.NewTask{}, fmt.Errorf("package-fanout: repository ID %d", id)
		}
	}
	typ := model.TaskExternal
	if orgID == nil {
		typ = model.TaskInternal
	}
	n := newTask(model.TaskPackageFanout, typ, model.TaskReasonAPIRequest, PackageFanoutKey(requestID),
		PackageFanoutPayload{RepoIDs: repoIDs, RequestedBy: requestedBy})
	n.OrgID = orgID
	return n, nil
}

// DepotKVPurgePayload is the payload of a depot-kv-purge task: {"domain":
// "<domainId>"} (Spec 4.10.2, Spec 7.4).
type DepotKVPurgePayload struct {
	Domain string `json:"domain"`
}

// DepotKVPurge is the task of POST /plumbline/v1/depot/kv/purge (Spec
// 4.10.2): type internal, executor controller, reason api-request, the key
// depot-kv-purge:<domainId> and the priority of the action (70). The caller
// checks the domain ID first (Spec 7.4: pattern and known domain).
func DepotKVPurge(domain string) queue.NewTask {
	return newTask(model.TaskDepotKVPurge, model.TaskInternal, model.TaskReasonAPIRequest,
		DepotKVPurgeKey(domain), DepotKVPurgePayload{Domain: domain})
}

// AppSyncPayload is the payload of an app-sync task (Spec 4.2.1, Spec 4.2.2,
// Spec 4.2.5).
//
// Design choice: Spec 4.2.1 names only fromWebhook. The other keys are the
// scope (one installation, or the group of a batch child), the start-up
// flag of Spec 4.2.7 for a retry of the start-up sync, and the keys
// scheduler and fireAt that the fire transaction of Spec 3.4.4 writes for a
// cron fire of the scheduler app-sync.
type AppSyncPayload struct {
	InstallationID int64      `json:"installationId,omitempty"`
	Installations  []int64    `json:"installations,omitempty"`
	FromWebhook    bool       `json:"fromWebhook,omitempty"`
	Startup        bool       `json:"startup,omitempty"`
	Scheduler      string     `json:"scheduler,omitempty"`
	FireAt         *time.Time `json:"fireAt,omitempty"`
	// ParentFireAt is the fire time of the periodic parent task of a
	// child of the mode batch (Spec 4.2.5). It groups the children of one
	// fire for plumbline_app_sync_last_success_timestamp_seconds (Spec
	// 10.4.5).
	//
	// Design choice: Spec 4.2.5 gives no payload for a child.
	ParentFireAt *time.Time `json:"parentFireAt,omitempty"`
}

// FirePayload is the payload of the task of a fire (Spec 3.4.4):
// jsonb_build_object('scheduler', name, 'fireAt', fire_at).
type FirePayload struct {
	Scheduler model.SchedulerName `json:"scheduler"`
	FireAt    time.Time           `json:"fireAt"`
}

// PurgePayload is the payload of a purge task (Spec 4.7.6).
//
// Design choice: Spec 4.7.6 gives no payload; requestedBy is the actor that
// the history rows get in requested_by.
//
// Design choice: Purge stores only requestedBy, because the plumbline-api
// binary of the release before decodes the payload strictly and runs the
// same task (Spec 3.7.5 step 4, Spec 10.7.2). The task derives the
// audit_log.actor_kind of the jobs.purge row from the actor form of Spec 8.3
// (purgeActor). ActorKind is read but never written, so a later release can
// write it once the release before reads it (M3 Q-34).
type PurgePayload struct {
	RequestedBy string `json:"requestedBy,omitempty"`
	ActorKind   string `json:"actorKind,omitempty"`
}

// Decode decodes a task payload strictly: an unknown key is an error.
func Decode(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("task payload: %w", err)
	}
	return nil
}

func encode(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		// The payload types hold only numbers, strings, booleans and times.
		panic(err)
	}
	return b
}

// newTask fills the executor and the initial priority of the action (Spec 4.10.2).
func newTask(a model.TaskAction, typ model.TaskType, reason, key string, payload any) queue.NewTask {
	n := queue.NewTask{
		Executor: a.Executor(), Type: typ, Action: a, Reason: reason,
		Priority: a.Priority(), DedupKey: key,
	}
	if payload != nil {
		n.Payload = encode(payload)
	}
	return n
}

// AppSync is the task insert of an app-sync task (Spec 4.10.2): type
// internal for all installations with the key app-sync:all; type external
// for one installation, with the org ID of its row if the row exists, and
// the key app-sync:<installation ID>. reason is a trigger of Spec 4.10.1.
func AppSync(reason string, p AppSyncPayload, orgID *int64) queue.NewTask {
	if p.InstallationID == 0 {
		return newTask(model.TaskAppSync, model.TaskInternal, reason, KeyAppSyncAll, p)
	}
	n := newTask(model.TaskAppSync, model.TaskExternal, reason, AppSyncKey(p.InstallationID), p)
	n.OrgID = orgID
	return n
}

// WebhookAppSync is the app-sync task of a lifecycle webhook or of a
// webhook for an unknown repository of a known installation (Spec 4.2.1):
// one installation, fromWebhook true, reason webhook. The inbox map of
// plumbline-api inserts it.
func WebhookAppSync(installationID int64, orgID *int64) queue.NewTask {
	return AppSync(model.TaskReasonWebhook, AppSyncPayload{InstallationID: installationID, FromWebhook: true}, orgID)
}

// AppSyncBatchChild is a child app-sync task of the mode batch (Spec
// 4.2.5) of the parent fire fireAt: reason parent-task; type external for
// a group of one installation, else internal. The payload carries fireAt
// as parentFireAt, at the microsecond precision of timestamptz.
func AppSyncBatchChild(ids []int64, orgID *int64, fireAt time.Time) queue.NewTask {
	fire := fireAt.UTC().Truncate(time.Microsecond)
	if len(ids) == 1 {
		n := AppSync(model.TaskReasonParentTask, AppSyncPayload{InstallationID: ids[0], ParentFireAt: &fire}, orgID)
		n.DedupKey = AppSyncBatchKey(ids)
		return n
	}
	return newTask(model.TaskAppSync, model.TaskInternal, model.TaskReasonParentTask, AppSyncBatchKey(ids),
		AppSyncPayload{Installations: ids, ParentFireAt: &fire})
}

// Purge is the purge task of POST /system/v1/jobs/purge (Spec 4.7.6, EE-115).
// requestedBy is the Subject of the requester; its form gives the audit
// actor kind (Spec 8.3, PurgePayload). A request that merges into a waiting
// task keeps the payload of that task (Spec 4.10.2 dedup), so its row covers
// the merged request.
func Purge(requestedBy string) queue.NewTask {
	return newTask(model.TaskPurge, model.TaskInternal, model.TaskReasonAPIRequest, KeyPurge,
		PurgePayload{RequestedBy: requestedBy})
}

// Ingest is the ingest task of a job upload (Spec 4.10.2, Spec 7.6).
func Ingest(jobID string, orgID *int64, repositories []string, payload any) queue.NewTask {
	n := newTask(model.TaskIngest, model.TaskExternal, model.TaskReasonAPIRequest, IngestKey(jobID), payload)
	n.OrgID = orgID
	n.Repositories = repositories
	return n
}

// Fixed is the task of an action with a fixed key and without a scope:
// rollup-repair, retention, log-expire, session-expire and remediate-scan
// (Spec 4.10.2). It returns false for another action.
func Fixed(a model.TaskAction, reason string) (queue.NewTask, bool) {
	keys := map[model.TaskAction]string{
		model.TaskRollupRepair:  KeyRollupRepair,
		model.TaskRetention:     KeyRetention,
		model.TaskLogExpire:     KeyLogExpire,
		model.TaskSessionExpire: KeySessionExpire,
		model.TaskRemediateScan: KeyRemediateScan,
		model.TaskPurge:         KeyPurge,
	}
	k, ok := keys[a]
	if !ok {
		return queue.NewTask{}, false
	}
	return newTask(a, model.TaskInternal, reason, k, nil), true
}

// FixedKey returns the fixed dedup key of an action, or "" for an action
// whose key has a scope (Spec 4.10.2). The fire transaction of a cleanup or
// repair scheduler uses it (Spec 3.4.4).
func FixedKey(a model.TaskAction) string {
	if a == model.TaskAppSync {
		return KeyAppSyncAll
	}
	n, ok := Fixed(a, model.TaskReasonCron)
	if !ok {
		return ""
	}
	return n.DedupKey
}

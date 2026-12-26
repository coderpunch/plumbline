package metrics

import (
	"net/http"

	"github.com/coderpunch/plumbline/internal/model"
)

// Fixed label values that the catalogue of Spec 10.4 gives. ZeroInit makes
// the counter series of these sets at the start of a role or at a lease take
// (Spec 10.4.1). The sets that the code or the YAML file gives (pools, sinks,
// schedulers, ...) come from the caller; see APISets and LeaderSets.

// Roles are the values of the label role (Spec 10.4.7).
var Roles = []string{"webhook", "api", "controller", "depot-http"}

var (
	dbErrorKinds   = []string{"connect", "query", "serialization"} // Spec 10.4.2
	enqueueResults = []string{"inserted", "updated", "unchanged"}  // Spec 10.4.2, EE-045
	refusedReasons = []string{RefusedTotal, RefusedAddress}        // Spec 10.4.2, Spec 7.1

	// Spec 10.4.3.
	webhookResults = []string{"accepted", "duplicate", "bad-signature", "too-large", "bad-request", "unavailable"}

	// Spec 10.4.4.
	taskRetried      = "retried" // a failure that is not final; the other results are model.TaskResults
	ingestKinds      = []string{"log", "report", "repo-cache", "stats"}
	ingestResults    = []string{"stored", "kept-old", "too-large", "invalid", "unauthorized", "conflict", "error"}
	hitMiss          = []string{"hit", "miss"}
	authSchemes      = []string{"server-secret", "api-key", "platform-token", "ui-session", "job-token"}
	authResults      = []string{"ok", "denied", "invalid"}
	rbacCaches       = []string{"identity", "scope"}
	graphqlEndpoints = []string{"system", "org", "repo"}
	graphqlResults   = []string{"ok", "error", "rejected-depth", "rejected-cost"}
	streamRaw        = StreamRaw
	streamTyped      = StreamTyped

	// Spec 10.4.5.
	leaseController   = "controller" // leader.LeaseController; not imported, the package leader pulls in pgx
	schedulerResults  = []string{"fired", "duplicate", "replayed", "skipped"}
	dispatchResults   = []string{"claimed", "pod-created", "released", "create-failed"}
	retryCauses       = []string{"infra-failure", "access-token-error"}
	tokenOps          = []string{"mint", "revoke"}
	tokenResults      = []string{"ok", "expired", "error"}
	logCaptureKinds   = []string{"follow", "store"}
	aclOps            = []string{"create", "delete", "recreate"}
	configCheckStates = []string{"pending", "running", "passed", "failed", "error"} // Spec 10.4.7, Spec 5.16

	// Design choice: Spec 10.4.5 gives the op values of
	// plumbline_depot_kv_acl_operations_total but not its result values.
	// They are ok and error, as for plumbline_token_operations_total.
	aclResults = []string{"ok", "error"}

	// Spec 10.4.6.
	purgeScopes = []string{"url", "host"}
)

// The values of the label reason of plumbline_http_connections_refused_total
// (Spec 10.4.2): the limit of the listener or the limit of one client address
// (Spec 7.1 "Connection limits").
const (
	RefusedTotal   = "total"
	RefusedAddress = "address"
)

// The values of the labels stream and sink of the event metrics (Spec
// 10.4.4, Spec 7.9). The package events has the same names (a test checks
// it); the package metrics does not import it, because events pulls in pgx.
const (
	StreamRaw   = "raw"
	StreamTyped = "typed"
	SinkLog     = "log"
	SinkHTTP    = "http"
	SinkKafka   = "kafka"
)

// RemediateScanResults are the values of the label result of
// plumbline_remediate_scans_total (Spec 10.4.4, 10.4.7): success,
// first-scan (each ecosystem of the run was a first scan, so step 6
// enqueued nothing; the re-drive of step 8 can still enqueue, Spec 4.11.3)
// and failed (each failed attempt).
var RemediateScanResults = []string{"success", "first-scan", "failed"}

// taskActions are the values of the label action of plumbline_tasks_total
// for one executor: the actions of model.TaskActions that the executor runs
// (Spec 4.10.2, D-12).
func taskActions(e model.TaskExecutor) []string {
	var out []string
	for _, a := range model.TaskActions {
		if a.Executor() == e {
			out = append(out, string(a))
		}
	}
	return out
}

// MethodOther is the value of the label method of the HTTP metrics for a
// method outside the standard set.
const MethodOther = "other"

// MethodLabel returns the value of the label method of
// plumbline_http_requests_total and plumbline_http_request_duration_seconds:
// the method for GET, HEAD, POST, PUT, DELETE, PATCH and OPTIONS, and other
// for every other method. net/http accepts any token as a method, and the
// listeners count a request before its authentication, so the raw method
// would let a client (a job on port 8444, Spec 10.10.14) add series without
// bound (Spec 10.4.1: a fixed set; a job cannot add label values).
func MethodLabel(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodDelete, http.MethodPatch, http.MethodOptions:
		return m
	}
	return MethodOther
}

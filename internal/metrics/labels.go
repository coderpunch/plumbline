package metrics

// Fixed label values that the catalogue of Spec 10.4 gives. ZeroInit makes
// the counter series of these sets at the start of a role or at a lease take
// (Spec 10.4.1). The sets that the code or the YAML file gives (pools, sinks,
// schedulers, ...) come from the caller; see APISets and LeaderSets.

// Roles are the values of the label role (Spec 10.4.7).
var Roles = []string{"webhook", "api", "controller", "depot-http"}

var (
	dbErrorKinds   = []string{"connect", "query", "serialization"} // Spec 10.4.2
	enqueueResults = []string{"inserted", "updated", "unchanged"}  // Spec 10.4.2, EE-045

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
	streamRaw        = "raw"
	streamTyped      = "typed"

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

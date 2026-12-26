package metrics

// This file is the catalogue of Spec 10.4 as data. Each row of the tables of
// Spec 10.4.2 to Spec 10.4.6 is one def with the exact name, type, labels and
// help text (the column "Meaning" without the Markdown marks). The test
// TestCatalogueMatchesSpec parses the tables of the specification file and
// fails when this file and the specification differ (UT-21).

// kind is the metric type of the column "Type".
type kind int

const (
	kindCounter kind = iota
	kindGauge
	kindHistogram
	kindSummary
)

// def is one row of the catalogue.
type def struct {
	name    string
	kind    kind
	labels  []string
	help    string
	buckets []float64 // histograms only; nil means prometheus.DefBuckets (Spec 10.4.7)
}

// gi is one gibibyte, the unit of the size buckets of Spec 10.4.7.
const gi = 1 << 30

// Buckets of Spec 10.4.7 (initial). All other duration histograms use the
// default buckets of prometheus/client_golang.
var (
	jobDurationBuckets = []float64{30, 60, 120, 300, 600, 900, 1200, 1800, 2400, 3000}
	jobWaitBuckets     = []float64{1, 5, 10, 30, 60, 300, 900, 1800, 3600, 7200, 14400}
	podStartBuckets    = []float64{1, 2, 5, 10, 20, 30, 60, 120, 300}
	peakDiskBuckets    = []float64{1 * gi, 2 * gi, 4 * gi, 8 * gi, 12 * gi, 18 * gi, 24 * gi}
)

// jobWaitObjectives are the quantiles 0.5, 0.9 and 0.99 of the summary
// plumbline_job_wait_time (Spec 10.4.5, EE-205).
//
// Design choice: the spec gives the quantiles but not their allowed errors;
// these are the usual client_golang values.
var jobWaitObjectives = map[float64]float64{0.5: 0.05, 0.9: 0.01, 0.99: 0.001}

// commonDefs holds the rows of Spec 10.4.2: the metrics of all roles.
var commonDefs = []def{
	{name: "plumbline_build_info", kind: kindGauge, labels: []string{"role", "version", "revision", "go_version"},
		help: "Version of the binary"},
	{name: "plumbline_config_info", kind: kindGauge, labels: []string{"role", "config_sha256"},
		help: "SHA-256 of the configuration file that the role read at start. All roles must show the same value (Section 12.2.6)."},
	{name: "plumbline_http_requests_total", kind: kindCounter, labels: []string{"role", "listener", "route", "method", "code"},
		help: "HTTP requests. route is the route template, not the path. method is GET, HEAD, POST, PUT, DELETE, PATCH, OPTIONS or other; a client cannot add a value (Section 10.4.1)."},
	{name: "plumbline_http_request_duration_seconds", kind: kindHistogram, labels: []string{"role", "listener", "route", "method"},
		help: "HTTP request time"},
	{name: "plumbline_http_connections_refused_total", kind: kindCounter, labels: []string{"role", "listener", "reason"},
		help: "Connections above the connection limit of a listener (Section 7.1). The role closed them before it read a request. reason is total or address."},
	{name: "plumbline_db_pool_connections", kind: kindGauge, labels: []string{"role", "state"},
		help: "Database connections (idle, used)"},
	{name: "plumbline_db_errors_total", kind: kindCounter, labels: []string{"role", "kind"},
		help: "Database errors (connect, query, serialization)"},
	{name: "plumbline_schema_version", kind: kindGauge, labels: []string{"role"},
		help: "Schema version that the role reads from schema_migrations"},
	{name: "plumbline_tls_certificate_expiry_timestamp_seconds", kind: kindGauge, labels: []string{"role", "endpoint"},
		help: "Expiry of a TLS certificate. A server role reports its own certificate. The controller reports the certificate that depot-kv sends."},
	{name: "plumbline_jobs_enqueued_total", kind: kindCounter, labels: []string{"role", "reason", "result"},
		help: "Enqueue results (inserted, updated, unchanged, EE-045)"},
	{name: "plumbline_github_requests_total", kind: kindCounter, labels: []string{"role", "endpoint", "code"},
		help: "Calls of the control plane to the GitHub API. endpoint is the route template."},
	{name: "plumbline_leader", kind: kindGauge, labels: []string{"lease"},
		help: "1 on the replica that holds the lease (controller or events)"},
}

// webhookDefs holds the rows of Spec 10.4.3: the metrics of plumbline-webhook.
var webhookDefs = []def{
	{name: "plumbline_webhook_deliveries_total", kind: kindCounter, labels: []string{"platform", "event", "result"},
		help: "Deliveries by result: accepted, duplicate, bad-signature, too-large, bad-request, unavailable"},
}

// apiDefs holds the rows of Spec 10.4.4: the metrics of plumbline-api. plumbline_job_peak_memory_bytes is
// not here: the catalogue says that version 1 does not export it.
var apiDefs = []def{
	{name: "plumbline_queue_size", kind: kindGauge, labels: []string{"queue_type"},
		help: "Jobs in each queue type"},
	{name: "plumbline_queue_max_wait", kind: kindGauge, labels: []string{"queue_type"},
		help: "Age in seconds of the oldest entry of each queue type"},
	{name: "plumbline_worker_queue_size", kind: kindGauge, labels: []string{"queue", "schedule", "status"},
		help: "Jobs by worker queue, queue type and status (pending, running)"},
	{name: "plumbline_worker_queue_max_wait", kind: kindGauge, labels: []string{"queue", "schedule"},
		help: "Age in seconds of the oldest pending job by worker queue and queue type"},
	{name: "plumbline_worker_queue_pools", kind: kindGauge, labels: []string{"queue"},
		help: "Number of pools that list the queue. 0 means that no pool serves it."},
	{name: "plumbline_repositories", kind: kindGauge, labels: []string{"status"},
		help: "Repositories by status, with the internal status new"},
	{name: "plumbline_webhook_last_valid_timestamp_seconds", kind: kindGauge, labels: []string{"platform"},
		help: "Time of the last delivery with a valid signature: platform.last_valid_webhook_at, read with the queue gauges (Section 4.5). The series is absent while the column is NULL."},
	{name: "plumbline_webhook_inbox_backlog", kind: kindGauge,
		help: "Inbox rows without processed_at"},
	{name: "plumbline_webhook_inbox_oldest_seconds", kind: kindGauge,
		help: "Age of the oldest inbox row without processed_at"},
	{name: "plumbline_task_queue_size", kind: kindGauge, labels: []string{"type", "executor"},
		help: "Tasks that wait"},
	{name: "plumbline_tasks_total", kind: kindCounter, labels: []string{"type", "action", "result"},
		help: "Tasks by result: success, failed and cancelled as in task_history.result (Section 3.2), and retried for a failure that is not final. type is task.type and action is task.action (Section 4.10)"},
	{name: "plumbline_task_duration_seconds", kind: kindHistogram, labels: []string{"type", "action"},
		help: "Task run time"},
	{name: "plumbline_retention_deleted_total", kind: kindCounter, labels: []string{"target"},
		help: "Rows or log objects that a cleanup of plumbline-api deleted. target: log (the log objects of the task log-expire), ui_session and api_key (the task session-expire), webhook_inbox (the inbox cleanup of Section 3.6). The series of each target exists with 0 from the start."},
	{name: "plumbline_retention_last_success_timestamp_seconds", kind: kindGauge, labels: []string{"task"},
		help: "End of the last cleanup of this replica without errors. task: log-expire, session-expire, inbox-cleanup (the hourly delete of the inbox worker, which has no task row). The series of a task is absent until the first such cleanup of the replica."},
	{name: "plumbline_ingest_total", kind: kindCounter, labels: []string{"kind", "result"},
		help: "Job uploads. kind: log, report, repo-cache, stats. result: stored, kept-old, too-large (413 upload-too-large), invalid (400 invalid-body, 415, and 422 content-sha256-mismatch), unauthorized (401), conflict (409, for example attempt-not-active), error. Section 7.5 gives the codes."},
	{name: "plumbline_ingest_bytes_total", kind: kindCounter, labels: []string{"kind"},
		help: "Bytes of the accepted uploads"},
	{name: "plumbline_repo_cache_requests_total", kind: kindCounter, labels: []string{"result"},
		help: "Repository cache reads of jobs (hit, miss)"},
	{name: "plumbline_job_peak_disk_bytes", kind: kindHistogram, labels: []string{"class"}, buckets: peakDiskBuckets,
		help: "Work disk use at the end of the run: job_result.disk_used_bytes, the largest usedBytes of the stats upload. plumbline-api observes it at the upload (Section 7.5). It is a lower bound of the peak, because the CLI deletes its clone before the wrapper measures (Section 5.3.5)."},
	{name: "plumbline_job_disk_warnings_total", kind: kindCounter, labels: []string{"class"},
		help: "Disk use above the warning threshold"},
	{name: "plumbline_job_upstream_requests_total", kind: kindCounter, labels: []string{"host"},
		help: "Upstream requests that the CLI statistics report, by host (I-08)"},
	{name: "plumbline_job_http_revalidated_total", kind: kindCounter, labels: []string{"host"},
		help: "304 answers that the CLI used again, from HTTP cache statistics (Section 6.10)"},
	{name: "plumbline_job_datasource_cache_total", kind: kindCounter, labels: []string{"datasource", "registry_host", "action"},
		help: "L1 actions hit, miss, set, skip, from Datasource cache statistics (Section 6.10)"},
	{name: "plumbline_auth_requests_total", kind: kindCounter, labels: []string{"scheme", "result"},
		help: "Authentication checks. scheme: the Principal.Kind values of Section 8.1 (server-secret, api-key, platform-token, ui-session) and job-token. result: ok, denied, invalid."},
	{name: "plumbline_rbac_cache_requests_total", kind: kindCounter, labels: []string{"cache", "result"},
		help: "RBAC cache use (identity, scope; hit, miss)"},
	{name: "plumbline_ui_sessions", kind: kindGauge,
		help: "Sessions that did not expire"},
	{name: "plumbline_graphql_requests_total", kind: kindCounter, labels: []string{"endpoint", "result"},
		help: "GraphQL requests. endpoint: system, org, repo. result: ok, error, rejected-depth, rejected-cost."},
	{name: "plumbline_events_backlog", kind: kindGauge, labels: []string{"stream", "sink"},
		help: "Events that wait for a sink"},
	{name: "plumbline_events_oldest_undelivered_seconds", kind: kindGauge, labels: []string{"stream", "sink"},
		help: "Age of the oldest event that waits for a sink"},
	{name: "plumbline_events_published_total", kind: kindCounter, labels: []string{"stream", "sink"},
		help: "Published events (raw, typed)"},
	{name: "plumbline_events_dropped_total", kind: kindCounter, labels: []string{"stream", "sink"},
		help: "Lost events that the publisher drops: chunks with raw_pending that it skips after the 7-day bound (stream=\"raw\"), poison items, and the items of a sink that is no longer configured. The controller counts the rows and chunks that the cleanup deletes (Section 10.4.5)."},
	{name: "plumbline_events_sink_errors_total", kind: kindCounter, labels: []string{"sink", "code"},
		help: "Failed deliveries to a sink"},
	{name: "plumbline_remediate_scans_total", kind: kindCounter, labels: []string{"result"},
		help: "Results of the remediate-scan tasks"},
	{name: "plumbline_suspect_push_total", kind: kindCounter,
		help: "Suspect pushes that the inbox worker saw: a push of the Plumbline bot to a default branch that is not the merge of a pull request of the bot (Section 11.5, Section 4.5, ADR-034). The series exists with 0 from the start."},
}

// controllerDefs holds the rows of Spec 10.4.5: the metrics of the plumbline-controller leader.
var controllerDefs = []def{
	{name: "plumbline_leader_epoch", kind: kindGauge, labels: []string{"lease"},
		help: "Epoch of the lease that this replica holds"},
	{name: "plumbline_leader_changes_total", kind: kindCounter, labels: []string{"lease"},
		help: "Lease takes by this replica"},
	{name: "plumbline_scheduler_fires_total", kind: kindCounter, labels: []string{"scheduler", "result"},
		help: "Cron fires. result: fired, duplicate, replayed, skipped."},
	{name: "plumbline_scheduler_next_fire_timestamp_seconds", kind: kindGauge, labels: []string{"scheduler"},
		help: "Next due time of each cron"},
	{name: "plumbline_app_sync_last_success_timestamp_seconds", kind: kindGauge,
		help: "End of the last App Sync without errors. At each lease take, the leader sets it from the newest app-sync row with result success in task_history. The start-up App Sync also writes such a row (Section 4.2.7)."},
	{name: "plumbline_app_sync_duration_seconds", kind: kindHistogram, labels: []string{"mode"},
		help: "App Sync time (bulk, batch)"},
	{name: "plumbline_appsync_unassigned_installations", kind: kindGauge,
		help: "Installations of the last App Sync of the current lease term whose account is in no tenants[].orgs list. App Sync makes no org row for them (ADR-026, Section 4.2). The gauge has no series until the first App Sync of the term."},
	{name: "plumbline_job_wait_time", kind: kindSummary,
		help: "Seconds from enqueue to the claim. Quantiles 0.5, 0.9, 0.99."},
	{name: "plumbline_job_wait_seconds", kind: kindHistogram, labels: []string{"pool", "queue_type"}, buckets: jobWaitBuckets,
		help: "Same value as a histogram"},
	{name: "plumbline_dispatch_total", kind: kindCounter, labels: []string{"pool", "result"},
		help: "Dispatch steps: claimed, pod-created, released (a quota refusal or an API server that is not available) and create-failed (an admission denial or an object that is not valid). Section 10.1.2 gives the three create cases (ADR-026)."},
	{name: "plumbline_dispatch_held", kind: kindGauge, labels: []string{"gate"},
		help: "1 while a gate holds dispatch. Gates: cluster-cap, pool-cap, tenant-cap, start-rate, rate-hold, content-limit, depot-http, depot-kv-cold, job-image, config-check, kube-api, quota, paused."},
	{name: "plumbline_config_check_state", kind: kindGauge, labels: []string{"pool", "state"},
		help: "State of the configuration check of the current checksum of each pool (Section 5.16, ADR-025). One series for each pool and state. The series of the current state is 1."},
	{name: "plumbline_job_capacity", kind: kindGauge,
		help: "Effective cluster cap"},
	{name: "plumbline_kata_nodes", kind: kindGauge, labels: []string{"state"},
		help: "Kata nodes (ready, schedulable)"},
	{name: "plumbline_jobs_active", kind: kindGauge, labels: []string{"pool", "state"},
		help: "Active jobs (claimed, starting, running, finishing)"},
	{name: "plumbline_jobs_oldest_active_seconds", kind: kindGauge,
		help: "Age of the oldest active job"},
	{name: "plumbline_job_pod_pending_seconds", kind: kindHistogram, labels: []string{"pool"}, buckets: podStartBuckets,
		help: "Pod create to container start (T1)"},
	{name: "plumbline_job_startup_seconds", kind: kindHistogram, labels: []string{"pool"}, buckets: podStartBuckets,
		help: "Pod create to the first CLI log line (T1)"},
	{name: "plumbline_job_info", kind: kindGauge, labels: []string{"job_pod", "job_id", "class"},
		help: "One series for each active job that has a Pod. job_pod is the name of the job Pod. The series ends when the job ends. The recording rules of Section 10.4.9 join it with the kubelet series of the Pod (ADR-031)."},
	{name: "plumbline_jobs_total", kind: kindCounter, labels: []string{"pool", "reason", "outcome"},
		help: "Finished jobs. outcome is the Plumbline outcome of Section 5.9."},
	{name: "plumbline_job_flags_total", kind: kindCounter, labels: []string{"flag"},
		help: "Finished jobs that have an outcome flag: child-oom, logged-errors, ingest-timeout, no-report (ADR-026, Section 5.9). A job with two flags counts in two series."},
	{name: "plumbline_job_duration_seconds", kind: kindHistogram, labels: []string{"pool", "class", "outcome"}, buckets: jobDurationBuckets,
		help: "Job run time"},
	{name: "plumbline_job_wrapper_input_refused_total", kind: kindCounter, labels: []string{"pool"},
		help: "Jobs whose wrapper refused the job input with exit code 80 (rule 10 of Section 5.9.3, ADR-035). The series of each pool exists with 0 from the start."},
	{name: "plumbline_job_retries_total", kind: kindCounter, labels: []string{"pool", "cause"},
		help: "Retries (infra-failure, access-token-error)"},
	{name: "plumbline_repo_infra_failure_repeats_total", kind: kindCounter, labels: []string{"pool"},
		help: "One increase each time a repository gets its second infrastructure failure in a row (ADR-022)"},
	{name: "plumbline_token_operations_total", kind: kindCounter, labels: []string{"op", "result"},
		help: "Token mints and revokes of this process (mint, revoke; ok, expired, error). Each replica exports it, also without the lease. The series exist with 0 from the start of the role."},
	{name: "plumbline_github_rate_remaining", kind: kindGauge, labels: []string{"org", "resource"},
		help: "Last GET /rate_limit value (core, graphql)"},
	{name: "plumbline_github_rate_limit", kind: kindGauge, labels: []string{"org", "resource"},
		help: "Limit of the same snapshot"},
	{name: "plumbline_github_rate_reset_timestamp_seconds", kind: kindGauge, labels: []string{"org", "resource"},
		help: "Reset time of the same snapshot"},
	{name: "plumbline_rate_hold_active", kind: kindGauge, labels: []string{"org"},
		help: "1 while the budget hold applies"},
	{name: "plumbline_github_content_creations", kind: kindGauge, labels: []string{"org", "window"},
		help: "Content-creation count in the window (1m, 1h)"},
	{name: "plumbline_host_rule_value", kind: kindGauge, labels: []string{"host", "option"},
		help: "Last computed value of a host-rule option, for example concurrentRequestLimit (Section 6.7)"},
	{name: "plumbline_kube_requests_total", kind: kindCounter, labels: []string{"verb", "resource", "code"},
		help: "Kubernetes API calls of the controller"},
	{name: "plumbline_log_capture_bytes_total", kind: kindCounter,
		help: "Bytes of stdout that the controller stored"},
	{name: "plumbline_log_capture_errors_total", kind: kindCounter, labels: []string{"kind"},
		help: "Log capture errors (follow, store)"},
	{name: "plumbline_depot_kv_up", kind: kindGauge,
		help: "1 if the last INFO read worked"},
	{name: "plumbline_depot_kv_used_memory_bytes", kind: kindGauge,
		help: "Valkey used_memory"},
	{name: "plumbline_depot_kv_maxmemory_bytes", kind: kindGauge,
		help: "Valkey maxmemory"},
	{name: "plumbline_depot_kv_evicted_keys_total", kind: kindCounter,
		help: "Valkey evicted_keys"},
	{name: "plumbline_depot_kv_evicted_clients_total", kind: kindCounter,
		help: "Valkey evicted_clients: connections that Valkey closed at maxmemory-clients"},
	{name: "plumbline_depot_kv_rejected_connections_total", kind: kindCounter,
		help: "Valkey rejected_connections: connections that Valkey refused at maxclients"},
	{name: "plumbline_depot_kv_keyspace_hits_total", kind: kindCounter,
		help: "Valkey keyspace_hits"},
	{name: "plumbline_depot_kv_keyspace_misses_total", kind: kindCounter,
		help: "Valkey keyspace_misses"},
	{name: "plumbline_depot_kv_restarts_total", kind: kindCounter,
		help: "Changes of the Valkey run_id"},
	{name: "plumbline_depot_kv_acl_users", kind: kindGauge,
		help: "Per-job ACL users"},
	{name: "plumbline_depot_kv_acl_operations_total", kind: kindCounter, labels: []string{"op", "result"},
		help: "ACL operations (create, delete, recreate)"},
	{name: "plumbline_retention_deleted_total", kind: kindCounter, labels: []string{"target"},
		help: "Rows that the task retention deleted. target: the tables of the controller cleanups of Section 3.6. Section 10.4.4 gives the targets of plumbline-api."},
	{name: "plumbline_retention_last_success_timestamp_seconds", kind: kindGauge, labels: []string{"task"},
		help: "End of the last cleanup without errors. task: retention. Section 10.4.4 gives the tasks of plumbline-api."},
	{name: "plumbline_tasks_total", kind: kindCounter, labels: []string{"type", "action", "result"},
		help: "Tasks of the executor controller by action and result. Examples of action are app-sync, schedule-fire and retention (Section 4.10). The names, the labels and the values are those of Section 10.4.4."},
	{name: "plumbline_task_duration_seconds", kind: kindHistogram, labels: []string{"type", "action"},
		help: "Run time of the tasks of the executor controller, as in Section 10.4.4"},
	{name: "plumbline_events_dropped_total", kind: kindCounter, labels: []string{"stream", "sink"},
		help: "Lost events that the history cleanup deletes: event_outbox rows that still named the sink in pending_sinks (stream=\"typed\"), and chunks with raw_pending that the publisher never reached (stream=\"raw\", sink=\"kafka\", Section 3.6)"},
	{name: "plumbline_db_table_bytes", kind: kindGauge, labels: []string{"table"},
		help: "pg_total_relation_size of each table of the schema plumbline, read each 10 min (initial) with the query of Section 3.9.2"},
}

// depotHTTPDefs holds the rows of Spec 10.4.6: the metrics of depot-http.
var depotHTTPDefs = []def{
	{name: "plumbline_depot_http_requests_total", kind: kindCounter, labels: []string{"host", "result"},
		help: "Client requests. result: hit, miss, revalidated, stale, coalesced, bypass, negative, refused, error. error is a client request that ended with 502 or 504 (Section 6.10). refused also counts a request with a credential header, which gets 400 credentials-not-allowed (ADR-030). A request whose client goes away before depot-http answers is not counted. (Design decision.)"},
	{name: "plumbline_depot_http_bytes_total", kind: kindCounter, labels: []string{"host", "result"},
		help: "Bytes sent to clients"},
	{name: "plumbline_depot_http_upstream_requests_total", kind: kindCounter, labels: []string{"host", "code"},
		help: "Requests to upstreams"},
	{name: "plumbline_depot_http_upstream_duration_seconds", kind: kindHistogram, labels: []string{"host"},
		help: "Upstream request time"},
	{name: "plumbline_depot_http_upstream_inflight", kind: kindGauge, labels: []string{"host"},
		help: "Upstream requests in flight"},
	{name: "plumbline_depot_http_budget_wait_seconds", kind: kindHistogram, labels: []string{"host"},
		help: "Wait time in the per-host budget for misses"},
	{name: "plumbline_depot_http_cache_bytes", kind: kindGauge,
		help: "Bytes on the cache volume"},
	{name: "plumbline_depot_http_cache_limit_bytes", kind: kindGauge,
		help: "Configured cache size"},
	{name: "plumbline_depot_http_evictions_total", kind: kindCounter,
		help: "Entries that the LRU deleted"},
	{name: "plumbline_depot_http_purges_total", kind: kindCounter, labels: []string{"scope"},
		help: "Admin deletes of cache entries (url, host)"},
	{name: "plumbline_mc_proxy_requests_total", kind: kindCounter, labels: []string{"path", "code"},
		help: "Merge Confidence proxy requests (OD-4). path: availability, json, refused."},
	{name: "plumbline_mc_proxy_coalesced_total", kind: kindCounter,
		help: "Requests that joined a request in flight (single flight)"},
	{name: "plumbline_mc_proxy_upstream_duration_seconds", kind: kindHistogram,
		help: "Request time to the Mend API"},
}

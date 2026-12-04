package metrics

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/model"
)

// API holds the metrics of plumbline-api (Spec 10.4.4). The queue gauges
// are computed from the database at each scrape; the caller sets them.
// plumbline_job_peak_memory_bytes has no field: version 1 does not export
// it (Spec 10.4.4, ADR-031).
type API struct {
	QueueSize               *prometheus.GaugeVec // queue_type
	QueueMaxWait            *prometheus.GaugeVec // queue_type
	WorkerQueueSize         *prometheus.GaugeVec // queue, schedule, status
	WorkerQueueMaxWait      *prometheus.GaugeVec // queue, schedule
	WorkerQueuePools        *prometheus.GaugeVec // queue
	Repositories            *prometheus.GaugeVec // status
	WebhookLastValid        *prometheus.GaugeVec // platform; delete the series while the column is NULL
	WebhookInboxBacklog     prometheus.Gauge
	WebhookInboxOldest      prometheus.Gauge
	TaskQueueSize           *prometheus.GaugeVec     // type, executor
	Tasks                   *prometheus.CounterVec   // type, action, result
	TaskDuration            *prometheus.HistogramVec // type, action
	RetentionDeleted        *prometheus.CounterVec   // target (D-14)
	RetentionLastSuccess    *prometheus.GaugeVec     // task (D-14); no series until the first cleanup without errors
	Ingest                  *prometheus.CounterVec   // kind, result
	IngestBytes             *prometheus.CounterVec   // kind
	RepoCacheRequests       *prometheus.CounterVec   // result
	JobPeakDisk             *prometheus.HistogramVec // class
	JobDiskWarnings         *prometheus.CounterVec   // class
	JobUpstreamRequests     *prometheus.CounterVec   // host
	JobHTTPRevalidated      *prometheus.CounterVec   // host
	JobDatasourceCache      *prometheus.CounterVec   // datasource, registry_host, action
	AuthRequests            *prometheus.CounterVec   // scheme, result
	RBACCacheRequests       *prometheus.CounterVec   // cache, result
	UISessions              prometheus.Gauge
	GraphQLRequests         *prometheus.CounterVec // endpoint, result
	EventsBacklog           *prometheus.GaugeVec   // stream, sink
	EventsOldestUndelivered *prometheus.GaugeVec   // stream, sink
	EventsPublished         *prometheus.CounterVec // stream, sink
	EventsDropped           *prometheus.CounterVec // stream (always "raw" here), sink
	EventsSinkErrors        *prometheus.CounterVec // sink, code
	RemediateScans          *prometheus.CounterVec // result
	SuspectPush             prometheus.Counter
}

// APISets are the fixed label sets of plumbline-api that the YAML file or
// the code gives (Spec 10.4.1).
type APISets struct {
	Sinks                []string // the configured event sinks
	RemediateScanResults []string // the results of the remediate-scan task
	RetentionTargets     []string // the targets of the cleanups of plumbline-api (Spec 10.4.4): retention.APITargets
}

// NewAPI registers the metrics of plumbline-api on reg and makes the series
// of each counter with a fixed label set with 0 (Spec 10.4.1).
func NewAPI(reg prometheus.Registerer, sets APISets) (*API, error) {
	b := newBuilder(apiDefs)
	m := &API{
		QueueSize:               b.gaugeVec("plumbline_queue_size"),
		QueueMaxWait:            b.gaugeVec("plumbline_queue_max_wait"),
		WorkerQueueSize:         b.gaugeVec("plumbline_worker_queue_size"),
		WorkerQueueMaxWait:      b.gaugeVec("plumbline_worker_queue_max_wait"),
		WorkerQueuePools:        b.gaugeVec("plumbline_worker_queue_pools"),
		Repositories:            b.gaugeVec("plumbline_repositories"),
		WebhookLastValid:        b.gaugeVec("plumbline_webhook_last_valid_timestamp_seconds"),
		WebhookInboxBacklog:     b.gauge("plumbline_webhook_inbox_backlog"),
		WebhookInboxOldest:      b.gauge("plumbline_webhook_inbox_oldest_seconds"),
		TaskQueueSize:           b.gaugeVec("plumbline_task_queue_size"),
		Tasks:                   b.counterVec("plumbline_tasks_total"),
		TaskDuration:            b.histogramVec("plumbline_task_duration_seconds"),
		RetentionDeleted:        b.counterVec("plumbline_retention_deleted_total"),
		RetentionLastSuccess:    b.gaugeVec("plumbline_retention_last_success_timestamp_seconds"),
		Ingest:                  b.counterVec("plumbline_ingest_total"),
		IngestBytes:             b.counterVec("plumbline_ingest_bytes_total"),
		RepoCacheRequests:       b.counterVec("plumbline_repo_cache_requests_total"),
		JobPeakDisk:             b.histogramVec("plumbline_job_peak_disk_bytes"),
		JobDiskWarnings:         b.counterVec("plumbline_job_disk_warnings_total"),
		JobUpstreamRequests:     b.counterVec("plumbline_job_upstream_requests_total"),
		JobHTTPRevalidated:      b.counterVec("plumbline_job_http_revalidated_total"),
		JobDatasourceCache:      b.counterVec("plumbline_job_datasource_cache_total"),
		AuthRequests:            b.counterVec("plumbline_auth_requests_total"),
		RBACCacheRequests:       b.counterVec("plumbline_rbac_cache_requests_total"),
		UISessions:              b.gauge("plumbline_ui_sessions"),
		GraphQLRequests:         b.counterVec("plumbline_graphql_requests_total"),
		EventsBacklog:           b.gaugeVec("plumbline_events_backlog"),
		EventsOldestUndelivered: b.gaugeVec("plumbline_events_oldest_undelivered_seconds"),
		EventsPublished:         b.counterVec("plumbline_events_published_total"),
		EventsDropped:           b.counterVec("plumbline_events_dropped_total"),
		EventsSinkErrors:        b.counterVec("plumbline_events_sink_errors_total"),
		RemediateScans:          b.counterVec("plumbline_remediate_scans_total"),
		SuspectPush:             b.counter("plumbline_suspect_push_total"),
	}
	if err := b.register(reg); err != nil {
		return nil, err
	}
	classes := strs(model.SizeClasses)
	ZeroInit(m.Tasks, strs(model.TaskTypes), taskActions(model.ExecutorAPI), append(strs(model.TaskResults), taskRetried))
	ZeroInit(m.RetentionDeleted, sets.RetentionTargets)
	ZeroInit(m.Ingest, ingestKinds, ingestResults)
	ZeroInit(m.IngestBytes, ingestKinds)
	ZeroInit(m.RepoCacheRequests, hitMiss)
	ZeroInit(m.JobDiskWarnings, classes)
	ZeroInit(m.AuthRequests, authSchemes, authResults)
	ZeroInit(m.RBACCacheRequests, rbacCaches, hitMiss)
	ZeroInit(m.GraphQLRequests, graphqlEndpoints, graphqlResults)
	ZeroInit(m.EventsPublished, []string{streamRaw, streamTyped}, sets.Sinks)
	ZeroInit(m.EventsDropped, []string{streamRaw}, sets.Sinks)
	ZeroInit(m.RemediateScans, sets.RemediateScanResults)
	return m, nil
}

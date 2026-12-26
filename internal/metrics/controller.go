package metrics

import (
	"slices"
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/model"
)

// Controller holds the metrics of plumbline-controller (Spec 10.4.5). They
// are registered at the start of the role. The leader metrics are exported
// only while this replica holds the lease controller; TakeLease and
// LoseLease switch the export. A standby exports only the metrics of all
// roles, plumbline_leader and TokenOperations: the token operations of the
// process are no leader series (D-13), because a revoke in back-off goes on
// after a lease loss (Spec 5.5.3).
type Controller struct {
	gate  *gate
	reset []interface{ Reset() } // the gauges of the leader view, cleared at a lease loss

	LeaderEpoch             *prometheus.GaugeVec // lease
	LeaderChanges           *prometheus.CounterVec
	SchedulerFires          *prometheus.CounterVec // scheduler, result
	SchedulerNextFire       *prometheus.GaugeVec   // scheduler
	AppSyncLastSuccess      prometheus.Gauge
	AppSyncDuration         *prometheus.HistogramVec // mode
	AppSyncUnassigned       *prometheus.GaugeVec     // no labels; no series until the first App Sync of the term, cleared at a lease loss (Spec 10.4.5, Spec 10.1.1 rule 8)
	JobWaitTime             prometheus.Summary
	JobWaitSeconds          *prometheus.HistogramVec // pool, queue_type
	Dispatch                *prometheus.CounterVec   // pool, result
	DispatchHeld            *prometheus.GaugeVec     // gate
	ConfigCheckState        *prometheus.GaugeVec     // pool, state; use SetConfigCheckState
	JobCapacity             prometheus.Gauge
	KataNodes               *prometheus.GaugeVec // state
	JobsActive              *prometheus.GaugeVec // pool, state
	JobsOldestActive        prometheus.Gauge
	JobPodPending           *prometheus.HistogramVec // pool
	JobStartup              *prometheus.HistogramVec // pool
	JobInfo                 *prometheus.GaugeVec     // job_pod, job_id, class; delete the series when the job ends
	Jobs                    *prometheus.CounterVec   // pool, reason, outcome
	JobFlags                *prometheus.CounterVec   // flag
	JobDuration             *prometheus.HistogramVec // pool, class, outcome
	JobRetries              *prometheus.CounterVec   // pool, cause
	RepoInfraFailureRepeats *prometheus.CounterVec   // pool
	TokenOperations         *prometheus.CounterVec   // op, result; exported also without the lease (D-13)
	GitHubRateRemaining     *prometheus.GaugeVec     // org, resource
	GitHubRateLimit         *prometheus.GaugeVec     // org, resource
	GitHubRateReset         *prometheus.GaugeVec     // org, resource
	RateHoldActive          *prometheus.GaugeVec     // org
	GitHubContentCreations  *prometheus.GaugeVec     // org, window
	HostRuleValue           *prometheus.GaugeVec     // host, option
	KubeRequests            *prometheus.CounterVec   // verb, resource, code
	LogCaptureBytes         prometheus.Counter
	LogCaptureErrors        *prometheus.CounterVec // kind
	// The depot-kv gauges have no series until the first INFO read sets
	// them (SetDepotKVInfo; Spec 10.4.5 "1 if the last INFO read worked"):
	// without depot-kv, max(plumbline_depot_kv_up) < 1 is empty and
	// PlumblineDepotKvDown does not fire (Spec 10.5.1). The three INFO
	// counters (evicted keys, keyspace hits and misses) are the collector
	// kv; SetDepotKVInfo sets them (M2 Q-7).
	DepotKVUp            *prometheus.GaugeVec // no labels
	DepotKVUsedMemory    *prometheus.GaugeVec // no labels
	DepotKVMaxMemory     *prometheus.GaugeVec // no labels
	DepotKVRestarts      prometheus.Counter
	DepotKVACLUsers      *prometheus.GaugeVec     // no labels
	DepotKVACLOperations *prometheus.CounterVec   // op, result
	RetentionDeleted     *prometheus.CounterVec   // target
	RetentionLastSuccess *prometheus.GaugeVec     // task
	EventsDropped        *prometheus.CounterVec   // stream, sink: typed rows; raw chunks with the raw stream on (M5 Q-40)
	DBTableBytes         *prometheus.GaugeVec     // table
	Tasks                *prometheus.CounterVec   // type, action, result (D-2, D-12: the labels of Spec 10.4.4)
	TaskDuration         *prometheus.HistogramVec // type, action
	WrapperInputRefused  *prometheus.CounterVec   // pool (Spec 5.9.3 rule 10)

	kv            *kvCounters
	kvOff         bool // DisableDepotKV: depot.kv.enabled is false
	hostMu        sync.Mutex
	hostRuleHosts map[string]bool // the allowed host labels of HostRuleValue (M2 Q-52)
}

// LeaderSets are the fixed label sets of the controller that the YAML file
// or the code gives (Spec 10.4.1).
type LeaderSets struct {
	Pools            []string // the pool names of the YAML file
	Schedulers       []string // the scheduler_state names: the global schedulers and the rule schedulers (Spec 3.2.8, Spec 4.4.7)
	Sinks            []string // the configured sinks that take typed events (events.TypedSinks)
	RawStream        bool     // events.RawStreamOn: the controller also counts the raw chunks that the history cleanup deleted with raw_pending (M5 Q-40, C-16)
	RetentionTargets []string // the targets of the cleanups (Spec 3.6)
}

// NewController registers the metrics of plumbline-controller on reg. The
// leader metrics stay hidden until TakeLease. TokenOperations is exported
// from the start, with the series of its fixed label sets at 0 (Spec 10.4.1,
// Spec 10.4.5).
func NewController(reg prometheus.Registerer) (*Controller, error) {
	b := newBuilder(controllerDefs)
	m := &Controller{
		LeaderEpoch:             b.gaugeVec("plumbline_leader_epoch"),
		LeaderChanges:           b.counterVec("plumbline_leader_changes_total"),
		SchedulerFires:          b.counterVec("plumbline_scheduler_fires_total"),
		SchedulerNextFire:       b.gaugeVec("plumbline_scheduler_next_fire_timestamp_seconds"),
		AppSyncLastSuccess:      b.gauge("plumbline_app_sync_last_success_timestamp_seconds"),
		AppSyncDuration:         b.histogramVec("plumbline_app_sync_duration_seconds"),
		AppSyncUnassigned:       b.unsetGauge("plumbline_appsync_unassigned_installations"),
		JobWaitTime:             b.summary("plumbline_job_wait_time", jobWaitObjectives),
		JobWaitSeconds:          b.histogramVec("plumbline_job_wait_seconds"),
		Dispatch:                b.counterVec("plumbline_dispatch_total"),
		DispatchHeld:            b.gaugeVec("plumbline_dispatch_held"),
		ConfigCheckState:        b.gaugeVec("plumbline_config_check_state"),
		JobCapacity:             b.gauge("plumbline_job_capacity"),
		KataNodes:               b.gaugeVec("plumbline_kata_nodes"),
		JobsActive:              b.gaugeVec("plumbline_jobs_active"),
		JobsOldestActive:        b.gauge("plumbline_jobs_oldest_active_seconds"),
		JobPodPending:           b.histogramVec("plumbline_job_pod_pending_seconds"),
		JobStartup:              b.histogramVec("plumbline_job_startup_seconds"),
		JobInfo:                 b.gaugeVec("plumbline_job_info"),
		Jobs:                    b.counterVec("plumbline_jobs_total"),
		JobFlags:                b.counterVec("plumbline_job_flags_total"),
		JobDuration:             b.histogramVec("plumbline_job_duration_seconds"),
		JobRetries:              b.counterVec("plumbline_job_retries_total"),
		RepoInfraFailureRepeats: b.counterVec("plumbline_repo_infra_failure_repeats_total"),
		TokenOperations:         b.counterVec("plumbline_token_operations_total"),
		GitHubRateRemaining:     b.gaugeVec("plumbline_github_rate_remaining"),
		GitHubRateLimit:         b.gaugeVec("plumbline_github_rate_limit"),
		GitHubRateReset:         b.gaugeVec("plumbline_github_rate_reset_timestamp_seconds"),
		RateHoldActive:          b.gaugeVec("plumbline_rate_hold_active"),
		GitHubContentCreations:  b.gaugeVec("plumbline_github_content_creations"),
		HostRuleValue:           b.gaugeVec("plumbline_host_rule_value"),
		KubeRequests:            b.counterVec("plumbline_kube_requests_total"),
		LogCaptureBytes:         b.counter("plumbline_log_capture_bytes_total"),
		LogCaptureErrors:        b.counterVec("plumbline_log_capture_errors_total"),
		DepotKVUp:               b.unsetGauge("plumbline_depot_kv_up"),
		DepotKVUsedMemory:       b.unsetGauge("plumbline_depot_kv_used_memory_bytes"),
		DepotKVMaxMemory:        b.unsetGauge("plumbline_depot_kv_maxmemory_bytes"),
		DepotKVRestarts:         b.counter("plumbline_depot_kv_restarts_total"),
		DepotKVACLUsers:         b.unsetGauge("plumbline_depot_kv_acl_users"),
		DepotKVACLOperations:    b.counterVec("plumbline_depot_kv_acl_operations_total"),
		RetentionDeleted:        b.counterVec("plumbline_retention_deleted_total"),
		RetentionLastSuccess:    b.gaugeVec("plumbline_retention_last_success_timestamp_seconds"),
		EventsDropped:           b.counterVec("plumbline_events_dropped_total"),
		DBTableBytes:            b.gaugeVec("plumbline_db_table_bytes"),
		Tasks:                   b.counterVec("plumbline_tasks_total"),
		TaskDuration:            b.histogramVec("plumbline_task_duration_seconds"),
		WrapperInputRefused:     b.counterVec("plumbline_job_wrapper_input_refused_total"),
		kv: &kvCounters{
			evicted:  b.constDesc("plumbline_depot_kv_evicted_keys_total", kindCounter),
			clients:  b.constDesc("plumbline_depot_kv_evicted_clients_total", kindCounter),
			rejected: b.constDesc("plumbline_depot_kv_rejected_connections_total", kindCounter),
			hits:     b.constDesc("plumbline_depot_kv_keyspace_hits_total", kindCounter),
			misses:   b.constDesc("plumbline_depot_kv_keyspace_misses_total", kindCounter),
		},
	}
	b.add(m.kv)
	b.checkAllUsed()
	// D-13: the token operations count the work of the process, not of the
	// term; Prometheus sums the replicas (Spec 10.4.5).
	process := prometheus.Collector(m.TokenOperations)
	m.gate = &gate{cs: slices.DeleteFunc(b.cs, func(c prometheus.Collector) bool { return c == process })}
	if err := reg.Register(m.gate); err != nil {
		return nil, err
	}
	if err := reg.Register(process); err != nil {
		return nil, err
	}
	ZeroInit(m.TokenOperations, tokenOps, tokenResults)
	// Design choice: the gauge vectors that describe the view of the leader
	// (active jobs, gates, rate snapshots, ...) are cleared at a lease loss,
	// so a later take on the same replica does not export old values before
	// its first update. The gauges without labels keep their last value.
	m.reset = []interface{ Reset() }{
		m.LeaderEpoch, m.SchedulerNextFire, m.DispatchHeld, m.ConfigCheckState, m.KataNodes,
		m.JobsActive, m.JobInfo, m.GitHubRateRemaining, m.GitHubRateLimit, m.GitHubRateReset,
		m.RateHoldActive, m.GitHubContentCreations, m.HostRuleValue, m.RetentionLastSuccess, m.DBTableBytes,
		m.AppSyncUnassigned,
	}
	return m, nil
}

// TakeLease starts the export of the leader metrics after a take of the
// lease controller with the given epoch. It counts the take, sets the epoch
// and makes the series of each counter with a fixed label set with 0 (Spec
// 10.4.1: "The controller makes its leader series at each lease take").
// Existing series keep their values.
func (m *Controller) TakeLease(epoch int64, sets LeaderSets) {
	pools := sets.Pools
	ZeroInit(m.LeaderChanges, []string{leaseController})
	ZeroInit(m.SchedulerFires, sets.Schedulers, schedulerResults)
	ZeroInit(m.Dispatch, pools, dispatchResults)
	ZeroInit(m.Jobs, pools, strs(model.Reasons), strs(model.Outcomes))
	ZeroInit(m.JobFlags, strs(model.Flags))
	ZeroInit(m.JobRetries, pools, retryCauses)
	ZeroInit(m.RepoInfraFailureRepeats, pools)
	ZeroInit(m.LogCaptureErrors, logCaptureKinds)
	if !m.kvOff {
		ZeroInit(m.DepotKVACLOperations, aclOps, aclResults)
	}
	ZeroInit(m.RetentionDeleted, sets.RetentionTargets)
	ZeroInit(m.EventsDropped, []string{streamTyped}, sets.Sinks)
	if sets.RawStream {
		ZeroInit(m.EventsDropped, []string{streamRaw}, []string{SinkKafka})
	}
	ZeroInit(m.Tasks, strs(model.TaskTypes), taskActions(model.ExecutorController), append(strs(model.TaskResults), taskRetried))
	ZeroInit(m.WrapperInputRefused, pools)
	m.LeaderEpoch.WithLabelValues(leaseController).Set(float64(epoch))
	m.gate.on.Store(true)
	m.LeaderChanges.WithLabelValues(leaseController).Inc()
}

// LoseLease stops the export of the leader metrics after a step-down or a
// lost renewal (Spec 3.4.2).
func (m *Controller) LoseLease() {
	m.gate.on.Store(false)
	for _, r := range m.reset {
		r.Reset()
	}
	m.ResetDepotKV()
}

// SetConfigCheckState sets the series of the pool to 1 for state and to 0 for
// the other four states: one series for each pool and state, and the series
// of the current state is 1 (Spec 10.4.5, Spec 5.16).
func (m *Controller) SetConfigCheckState(pool, state string) {
	for _, s := range configCheckStates {
		v := 0.0
		if s == state {
			v = 1
		}
		m.ConfigCheckState.WithLabelValues(pool, s).Set(v)
	}
}

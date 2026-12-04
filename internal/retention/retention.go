// Package retention holds the retention and cleanup statements of Spec 3.6.
//
// The controller task retention (scheduler history-cleanup) runs
// RunController behind the leader fence; each batch is one fenced
// transaction (Spec 3.6.3). plumbline-api runs SessionExpire (task
// session-expire), LogExpire (task log-expire) and InboxCleanup (the inbox
// worker, each hour). The callers count the results in
// plumbline_retention_deleted_total and
// plumbline_retention_last_success_timestamp_seconds (Recorder) and in
// plumbline_events_dropped_total (Spec 10.4.4, Spec 10.4.5).
package retention

import (
	"github.com/coderpunch/plumbline/internal/config"
)

// BatchSize is the batch of the cleanup deletes (Spec 3.6.3, initial). The
// statements carry it as the literal LIMIT 1000 of the spec.
const BatchSize = 1000

// LogExpireBatch is the LIMIT of the log-expire select (Spec 3.6.3).
const LogExpireBatch = 100

// Settings are the retention values of Spec 3.6.1 and Spec 9.2.
//
// Design choice: the spec SQL writes the defaults of the keys
// retention.liveLogChunkDays (2 days), retention.eventOutboxDays (7 days),
// retention.auditDays (365 days), retention.removedRepoCacheDays (30 days)
// and retention.webhookInboxDays (7 days) as literals; the statements here
// take the configured value with make_interval(days => ...). The bounds
// without a key stay literals: the 7 days of raw_pending and scheduler_fire,
// the 1 day of job_token and job_cancel, the 90 days of api_key and the 1
// hour of a job_artifact in the state writing.
type Settings struct {
	HistoryDays          int // retention.historyDays, initial 120 (EE-103)
	JobLogDays           int // retention.jobLogDays, initial 30 (EE-102)
	LiveLogChunkDays     int // retention.liveLogChunkDays, initial 2
	EventOutboxDays      int // retention.eventOutboxDays, initial 7
	AuditDays            int // retention.auditDays, initial 365
	RemovedRepoCacheDays int // retention.removedRepoCacheDays, initial 30
	WebhookInboxDays     int // retention.webhookInboxDays, initial 7
	// PoolChecksums are the configuration checksums that the pools use now
	// ($3 of the pool_check cleanup): their rows stay (Spec 3.6.3).
	PoolChecksums []string
}

// DefaultSettings returns the initial values of Spec 3.6.1 and Spec 9.2.
func DefaultSettings() Settings {
	return Settings{
		HistoryDays: 120, JobLogDays: 30, LiveLogChunkDays: 2, EventOutboxDays: 7,
		AuditDays: 365, RemovedRepoCacheDays: 30, WebhookInboxDays: 7,
	}
}

// FromConfig returns the settings of the section retention (Spec 9.2).
func FromConfig(c config.Retention) Settings {
	return Settings{
		HistoryDays: c.HistoryDays, JobLogDays: c.JobLogDays, LiveLogChunkDays: c.LiveLogChunkDays,
		EventOutboxDays: c.EventOutboxDays, AuditDays: c.AuditDays,
		RemovedRepoCacheDays: c.RemovedRepoCacheDays, WebhookInboxDays: c.WebhookInboxDays,
	}
}

// valid reports whether all day values are positive (the min 1 of Spec 9.2).
func (s Settings) valid() bool {
	return s.HistoryDays > 0 && s.JobLogDays > 0 && s.LiveLogChunkDays > 0 && s.EventOutboxDays > 0 &&
		s.AuditDays > 0 && s.RemovedRepoCacheDays > 0 && s.WebhookInboxDays > 0
}

// Targets: the values of the label target of plumbline_retention_deleted_total.
// They are the table names, and "log" for the log objects of log-expire.
const (
	TargetJobHistory    = "job_history"
	TargetJobAttempt    = "job_attempt"
	TargetJobResult     = "job_result"
	TargetTaskHistory   = "task_history"
	TargetJobArtifact   = "job_artifact"
	TargetJobLogChunk   = "job_log_chunk"
	TargetJobToken      = "job_token"
	TargetJobCancel     = "job_cancel"
	TargetSchedulerFire = "scheduler_fire"
	TargetPoolCheck     = "pool_check"
	TargetEventOutbox   = "event_outbox"
	TargetAuditLog      = "audit_log"
	TargetRepoCache     = "repo_cache"
	TargetRepo          = "repo"
	TargetOrg           = "org"
	TargetUISession     = "ui_session"
	TargetAPIKey        = "api_key"
	TargetWebhookInbox  = "webhook_inbox"
	TargetLog           = "log"
)

// ControllerTargets lists the targets of RunController in their order.
var ControllerTargets = []string{
	TargetJobHistory, TargetJobAttempt, TargetJobResult, TargetTaskHistory, TargetJobArtifact,
	TargetJobLogChunk, TargetJobToken, TargetJobCancel, TargetSchedulerFire, TargetPoolCheck,
	TargetEventOutbox, TargetAuditLog, TargetRepoCache, TargetRepo, TargetOrg,
}

// APITargets lists the targets of the cleanups of plumbline-api: the
// series of plumbline_retention_deleted_total that the api role makes with 0
// at its start (Spec 10.4.4, D-14).
var APITargets = []string{TargetUISession, TargetAPIKey, TargetWebhookInbox, TargetLog}

// Result is the result of one cleanup run.
type Result struct {
	// Deleted counts the deleted rows (or log objects) of each target.
	Deleted map[string]int64
	// LostRaw counts the deleted job_log_chunk rows with raw_pending: lost
	// events of the raw stream (Spec 3.6.3, Spec 7.9).
	LostRaw int64
	// LostTyped counts, for each sink, the deleted event_outbox rows that
	// still named the sink in pending_sinks: lost events of the typed stream.
	LostTyped map[string]int64
}

func newResult() Result {
	return Result{Deleted: map[string]int64{}, LostTyped: map[string]int64{}}
}

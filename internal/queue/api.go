// Package queue is the job queue and the task queue of Plumbline on
// PostgreSQL (Spec 3.3, ADR-003, ADR-004).
//
// This file is the contract: the Go interfaces of Spec 3.3.12 with their
// request and result types. Spec 3.3.12 gives them in the package store;
// Spec 2.8.2 puts the queue SQL in the package queue, so they are here.
// The SQL of Spec 3.3.2 to Spec 3.3.14 is in the implementation.
//
// The prototype in-memory queue is gone (Spec 2.8.3: drop the code, keep the
// tests as test vectors). Its tests are in testdata/*.go.orig.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
)

// Fence identifies the current leader. Each leader write checks it (Section 3.4.3).
//
// Design choice: the type is defined in the package leader, which takes the
// lease; this alias keeps the name queue.Fence of Spec 3.3.12.
type Fence = leader.Fence

// ErrNotLeader is the error of a fenced call whose fence failed (Spec 3.4.3).
var ErrNotLeader = leader.ErrNotLeader

// Notification channels (Spec 3.3.2, Spec 3.3.9, Spec 3.3.10, Spec 3.3.11, I-06).
const (
	// ChannelJobs wakes the dispatcher. Payloads "enqueue" and "cancel".
	ChannelJobs = "plumbline_jobs"
	// ChannelTasks wakes the task workers. The payload is the executor.
	ChannelTasks = "plumbline_tasks"
	// ChannelInbox wakes the inbox workers of plumbline-api. Empty payload.
	ChannelInbox = "plumbline_inbox"
)

// Call timeouts (Spec 3.3.12, initial values of the prototype).
const (
	EnqueueTimeout        = 10 * time.Second
	ClaimTimeout          = 15 * time.Second
	FinalizeTimeout       = 10 * time.Second // for each attempt
	WriteTimeout          = 10 * time.Second // other writes
	RetentionBatchTimeout = 60 * time.Second
)

// Finalize retry (Spec 3.3.7): 5 attempts, back-off from 1 s, doubling.
const (
	FinalizeAttempts     = 5
	FinalizeFirstBackoff = time.Second
)

type EnqueueRequest struct {
	RepoID          int64
	Reason          string // a model.Reason value (Spec 4.6)
	Priority        int
	CheckedBranches []string // at most model.MaxCheckedBranches items, each model.ValidCheckedBranch (Spec 3.3.2 $5); else ErrInvalid
	Delay           time.Duration
	RequestedBy     string
	TriggerRef      string
}

type EnqueueResult struct {
	JobID  uuid.UUID
	Change string // "inserted", "updated" or "unchanged"
}

// Values of EnqueueResult.Change: the EE change of Spec 3.3.2 (EE-045).
const (
	ChangeInserted  = "inserted"  // HTTP 201
	ChangeUpdated   = "updated"   // HTTP 200
	ChangeUnchanged = "unchanged" // HTTP 200
)

type ClaimFilter struct {
	Pool      string
	Queues    []string
	AllQueues bool
	Tenants   []string
	HeldOrgs  []int64 // organizations that the content-creation gate holds ($6)
	// DryRun is pools[].dryRun: full of the pool; the claim writes it to
	// job_attempt.dry_run (M3 Q-57; migration 0002, Spec 3.2.14).
	DryRun bool
}

type Claimed struct {
	JobID           uuid.UUID
	RepoID, OrgID   int64
	TenantID        string
	Reason          string
	Priority        int
	Attempt         int
	CheckedBranches []string
	Queue           string
	LogKey          string
	// AddedAt is job.added_at, the time of the enqueue, and ClaimedAt is
	// job.claimed_at, both from the database clock. ClaimedAt - AddedAt is
	// the job wait time of plumbline_job_wait_time and
	// plumbline_job_wait_seconds (Spec 10.4.5, EE-205).
	AddedAt   time.Time
	ClaimedAt time.Time
}

// Counts holds the active jobs (state <> 'pending') from the count query of
// Spec 3.3.5: GROUPING SETS ((tenant_id), (pool), ()).
//
// Design choice: Spec 3.3.12 names the type but gives no fields.
type Counts struct {
	Total    int
	ByTenant map[string]int
	ByPool   map[string]int
}

// JobTokenRow is the job_token row of a job API token (Spec 3.3.6, step 3 of
// Spec 5.1.5). It commits before the Secret create.
//
// Design choice: Spec 3.3.6 has the INSERT, but the Go block of Spec 3.3.12
// has no method for it; Queue.AddJobToken carries it.
type JobTokenRow struct {
	TokenHash [32]byte      // $7: SHA-256 of the 256 random bits; never the token
	JobID     uuid.UUID     // $1
	Attempt   int           // $8
	RepoID    int64         // $9
	TenantID  string        // $10
	TTL       time.Duration // $11: maxPending + activeDeadlineSeconds + the grace (Spec 5.6)
}

// Starting is the write "Secret and Pod created" (Spec 3.3.6). It also runs
// at adoption for a claimed row whose Pod exists (Spec 5.10.6).
//
// Design choice: Spec 3.3.12 names the type but gives no fields; they are the
// parameters of Spec 3.3.6.
type Starting struct {
	JobID           uuid.UUID       // $1
	Attempt         int             // $8
	PodName         string          // $2
	ImageDigest     string          // $3
	RenovateVersion string          // $4
	ValkeyUser      string          // $5: plb-job-<jobId>
	TokenExpiresAt  time.Time       // $6: expiry of the GitHub job token
	SizeClass       model.SizeClass // $12
}

// Chunk is one flush of the stdout of one job: fenced transactions that
// insert the rows and set job.last_alive to the last_time of the newest row
// (Spec 3.3.6, Spec 5.11).
//
// Design choice: Spec 3.3.12 names the type but gives no fields. One Chunk
// holds all rows of a flush, because "one flush stores all chunks that wait".
type Chunk struct {
	JobID   uuid.UUID
	Attempt int
	Rows    []ChunkRow // in seq order; at least one
}

// ChunkRow is one row of job_log_chunk (Spec 3.2.9).
type ChunkRow struct {
	Seq        int
	Data       []byte // zstd frame
	RawBytes   int
	LineCount  int
	FirstTime  time.Time
	LastTime   time.Time
	RawPending bool
}

// Final is the input of the finalize transaction (Spec 3.3.7). The values
// $2 to $9 come from the status map of Spec 5.9.
//
// Design choice: Spec 3.3.12 names the type but gives no fields; they are the
// parameters of Spec 3.3.7.
type Final struct {
	JobID       uuid.UUID         // $1
	Outcome     model.Outcome     // $2
	Termination model.Termination // $3: EE TerminationSummary
	ErrName     string            // $4: "" gives NULL
	ErrMessage  string            // $5: trusted text only, at most 1024 characters (Spec 5.9.5); "" gives NULL
	RepoStatus  model.RepoStatus  // $6: "" leaves repo.status unchanged
	ExitCode    *int              // $7: nil for a lost Pod
	K8sReason   string            // $8: "" gives NULL
	DurationMS  *int64            // $9
	PeakMemory  *int64            // $10: NULL in version 1 (ADR-031)
	PeakDisk    *int64            // $11: job_result.disk_used_bytes
	Flags       []string          // $12: model.Flag values; empty, never nil in SQL
	RetriedInto *uuid.UUID        // $13: set only in case B of a retry (Spec 3.3.8)
}

// RetryRequest is the input of a retry (Spec 3.3.8). The row is finishing or
// claimed. Case A puts it back to pending; case B merges it into the
// follow-up entry and finalizes it with Final and RetriedInto set.
//
// Design choice: Spec 3.3.12 names the type but gives no fields; they are the
// parameters of Spec 3.3.8.
type RetryRequest struct {
	Final           Final         // outcome, exit code, k8s reason and flags of the attempt; the history row of case B
	RepoID          int64         // $3 of case A, $1 of the merge
	Attempt         int           // $7: the attempt that ended
	Delay           time.Duration // $2: none for infra-failure, 60 s for access-token-error (Spec 5.10.2)
	Priority        int           // the merge keeps the higher priority
	Reason          string        // the reason of the higher priority wins
	CheckedBranches []string      // merged into the follow-up entry
}

// Scope values of RequestSystemCancel (Spec 3.3.9).
const (
	SystemCancelOrg  = "org"
	SystemCancelRepo = "repo"
)

// Queue is the job queue. The roles in brackets may call each method.
type Queue interface {
	Enqueue(ctx context.Context, tx pgx.Tx, r EnqueueRequest) (EnqueueResult, error) // [api, controller]
	ActiveCounts(ctx context.Context, tx pgx.Tx) (Counts, error)                     // [controller]
	Claim(ctx context.Context, f Fence, c ClaimFilter) (*Claimed, error)             // [controller]
	// Release puts a claimed job back to pending (Section 3.3.14). followUp is set if case B ran.
	Release(ctx context.Context, f Fence, id uuid.UUID, quota bool) (followUp *uuid.UUID, err error) // [controller]
	// AddJobToken inserts the job_token row before the Secret create (Spec 3.3.6). [controller]
	// Design choice: not in the Go block of Spec 3.3.12; see JobTokenRow.
	AddJobToken(ctx context.Context, f Fence, t JobTokenRow) error
	MarkStarting(ctx context.Context, f Fence, s Starting) error // [controller]
	MarkRunning(ctx context.Context, f Fence, id uuid.UUID, attempt int, at time.Time, node string) error
	// StoreChunk stores a flush (Spec 3.3.6). After an error the first rows
	// can be stored. [controller]
	StoreChunk(ctx context.Context, f Fence, c Chunk) error
	MarkFinishing(ctx context.Context, f Fence, id uuid.UUID, exit *int, reason string, grace time.Duration) error
	Finalize(ctx context.Context, f Fence, r Final) error // [controller]
	Retry(ctx context.Context, f Fence, r RetryRequest) (followUp *uuid.UUID, err error)
	CancelPending(ctx context.Context, id uuid.UUID, actor string) (bool, error) // [api, controller]
	RequestCancel(ctx context.Context, id uuid.UUID, actor string) error         // [api], reason "user"
	// RequestSystemCancel asks for the stop of each active job of one organization or repository.
	// scope is "org" or "repo". reason is "suspend" or "removed" (Section 3.3.9).
	RequestSystemCancel(ctx context.Context, f Fence, scope string, id int64, reason string) (int, error) // [controller]
	PurgePending(ctx context.Context, actor string) (int, error)                                          // [api]
	// PurgePendingTx runs the purge SQL of Spec 3.3.9 in tx, so that the
	// caller writes its audit row in the same transaction (Design choice: M3
	// Q-34). PurgePending calls it in its own transaction. [api]
	PurgePendingTx(ctx context.Context, tx pgx.Tx, actor string) (int64, error)
}

// ErrCancelRequested is the error of Release and Retry for a job with a
// cancel request (Spec 3.3.9, Spec 5.10.1): the row stays active, because
// the job ends with the outcome cancelled and gets no retry. The error is a
// *CancelRequestedError; CancelRequestOf gives the reason. The caller ends
// the job with rule 1 or rule 2 of Spec 5.9.3 and Finalize.
//
// Design choice: Spec 3.3.12 has no error for this case. Without the check,
// the row would go back to pending with its request: the claim never takes
// such a row (Spec 3.3.5), and every later enqueue of the repository would
// merge into it.
var ErrCancelRequested = errors.New("queue: the job has a cancel request")

// ErrNoJobRow is the error of RequestCancel for a job that has no row in
// plumbline.job: it ended (or never existed) after the caller read its
// state. No request row is inserted. The caller reads the state again
// (Spec 7.5: 409 job-finished).
var ErrNoJobRow = errors.New("queue: the job has no row in plumbline.job")

// CancelRequestedError carries the reason of the job_cancel row. It matches
// ErrCancelRequested with errors.Is.
type CancelRequestedError struct {
	Reason model.CancelRequestReason
}

func (e *CancelRequestedError) Error() string {
	return ErrCancelRequested.Error() + " (reason " + string(e.Reason) + ")"
}

func (e *CancelRequestedError) Unwrap() error { return ErrCancelRequested }

// CancelRequestOf returns the reason of a cancel request error.
func CancelRequestOf(err error) (model.CancelRequestReason, bool) {
	var e *CancelRequestedError
	if errors.As(err, &e) {
		return e.Reason, true
	}
	return "", false
}

// PendingCancelResolver ends the pending rows that have a cancel request
// (Spec 3.3.9, Spec 5.10.1). plumbline-api reads the state and inserts the
// request without a row lock (it cannot lock an active row, Spec 3.2.12),
// so a request can land on a row that a retry or a release has just put
// back to pending. The claim never takes such a row (Spec 3.3.5). The
// controller runs this at each cancel scan. [controller]
//
// Design choice: Spec 3.3.12 has no method for it; *PG implements it.
type PendingCancelResolver interface {
	// ResolvePendingCancels runs, in one fenced transaction, the cancel of a
	// pending job (Spec 3.3.9) with the actor of the request for each such
	// row and deletes its request. It returns the number of rows ended.
	ResolvePendingCancels(ctx context.Context, f Fence) (int, error)
}

// ActiveJob is one active row of job (state <> 'pending'), as the controller
// reads it for adoption (Spec 3.4.6, Spec 5.10.6) and for the cancel and
// finalize steps (Spec 5.10.1).
//
// Design choice: Spec 3.3.12 has no read of the active rows; ActiveReader is
// the seam for it. The fields are the columns of Spec 3.2.6 that these steps need.
type ActiveJob struct {
	JobID           uuid.UUID
	RepoID, OrgID   int64
	TenantID        string
	RepoFullName    string
	InstallationID  int64 // 0 if the organization has none (GitLab, Bitbucket DC)
	Reason          string
	Priority        int
	State           model.JobState
	Attempt         int // job.attempts: the current attempt
	CheckedBranches []string
	ClaimedEpoch    int64
	Pool            string
	Queue           string // queue_at_dequeue
	SizeClass       model.SizeClass
	LogKey          string
	PodName         string
	NodeName        string
	ValkeyUser      string
	TokenExpiresAt  *time.Time
	StartedAt       *time.Time
	LastAlive       *time.Time
	FinishingAt     *time.Time
	PodExitCode     *int
	PodReason       string
	// Cancel is the reason of the job_cancel row, or "" if none.
	Cancel model.CancelRequestReason
}

// ActiveReader reads the active jobs for the controller. [controller]
type ActiveReader interface {
	// ListActive returns every active row with its cancel request.
	ListActive(ctx context.Context) ([]ActiveJob, error)
	// GetActive returns one active row, or nil if the job is not active.
	GetActive(ctx context.Context, id uuid.UUID) (*ActiveJob, error)
}

// NewTask is a task insert (Spec 3.2.7, Spec 3.3.10, Spec 4.10.1).
//
// Design choice: Spec 3.3.12 names the type but gives no fields; they are the
// columns of table task that an insert sets.
type NewTask struct {
	Executor     model.TaskExecutor
	Type         model.TaskType
	Action       model.TaskAction
	Reason       string // cron, startup, api-request, webhook, parent-task; a scheduler name for schedule-fire
	Priority     int
	OrgID        *int64
	Repositories []string
	Payload      json.RawMessage // JSON object; nil gives '{}'
	DedupKey     string          // "" gives NULL
	Delay        time.Duration   // not_before = now() + Delay
}

// Task is one claimed row of table task (Spec 3.2.7).
type Task struct {
	ID           string
	Executor     model.TaskExecutor
	Type         model.TaskType
	Action       model.TaskAction
	Reason       string
	Priority     int
	OrgID        *int64
	Repositories []string
	Payload      json.RawMessage
	DedupKey     string
	State        model.TaskState
	AddedAt      time.Time
	NotBefore    time.Time
	Attempts     int
	ClaimedBy    string
	LeaseUntil   time.Time
	LastError    string
}

// Task queue settings (Spec 4.10.3, initial values).
const (
	TaskLease           = 60 * time.Second
	TaskRenewEvery      = 20 * time.Second
	TaskMaxAttempts     = 3
	TaskFirstRetryDelay = 30 * time.Second
	TaskMaxRetryDelay   = 15 * time.Minute
)

// Tasks is the task queue (EE-048).
type Tasks interface {
	Add(ctx context.Context, tx pgx.Tx, t NewTask) (id string, added bool, err error)
	// Claim takes no task of an action in except (Spec 4.10.3, ADR-040).
	Claim(ctx context.Context, executor, holder string, lease time.Duration, except ...string) (*Task, error)
	Renew(ctx context.Context, id, holder string, lease time.Duration) (bool, error)
	// Fail runs the failure statement below maxAttempts, else Complete with "failed".
	Fail(ctx context.Context, id, holder, errText string, maxAttempts int) (final bool, err error)
	Complete(ctx context.Context, id, holder, result, errText string) error
	// Fenced returns the task queue whose Claim, Renew, Fail and Complete run
	// behind the fence f. Workers of plumbline-controller use it: "The claim
	// and the result write check the leader epoch" (Spec 4.10.3, ADR-005, U-19).
	// Design choice: Spec 3.3.12 has no fence on Tasks.
	Fenced(f Fence) Tasks
}

// JobResultRow holds the scalar columns of one job_result row that the
// finalize step reads (Spec 3.3.7, Spec 5.9.1): the columns that
// plumbline_controller may select (Spec 3.2.12). plumbline-api writes the
// row; its values are untrusted and scoped to one repository.
//
// Design choice: Spec 3.3.12 has no read of job_result; ResultReader is the
// seam for it. A NULL column gives nil.
type JobResultRow struct {
	JobID            uuid.UUID
	Attempt          int
	RepoID           int64
	ExitCodeReported *int
	CLIStatus        string // "" for NULL
	CLIResult        string // "" for NULL
	DurationMS       *int64
	ReportPresent    bool
	DebugLogPresent  bool
	RepoCacheStored  bool
	DiskUsedBytes    *int64 // $11 of the finalize (Spec 3.3.7)
	ContentCreated   *int
	ReceivedAt       time.Time
}

// ResultReader reads job_result for the controller. [controller]
type ResultReader interface {
	// JobResult returns the row of one attempt, or nil if the ingest has not
	// written it (yet).
	JobResult(ctx context.Context, id uuid.UUID, attempt int) (*JobResultRow, error)
}

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/semaphore"
	"k8s.io/client-go/kubernetes"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/credprovider"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
)

// Launcher is the job side of the plumbline-controller leader (Spec 5.1.7).
type Launcher interface {
	// Launch mints the credentials, creates the Secret and the Pod,
	// patches the owner reference and moves the job to "starting".
	Launch(ctx context.Context, job ClaimedJob) error
	// Cancel revokes the credentials, then deletes the Pod with its grace period.
	Cancel(ctx context.Context, jobID string, why CancelReason) error
	// Finalize revokes, waits for job_result, classifies, writes history and deletes the Pod.
	Finalize(ctx context.Context, jobID string) (Classification, error)
	// Adopt runs after each lease take (Section 5.10).
	Adopt(ctx context.Context, epoch int64) error
}

// ClaimedJob is one claimed job (Spec 5.1.7).
//
// Design choice: the fields of Spec 5.1.7, then the values of the claim
// that the retry and the finalize need (Spec 3.3.8): the repository, the
// organization, the priority, the queue and the log key.
type ClaimedJob struct {
	ID              string // lower case; see Section 5.2.1
	Epoch           int64  // leader epoch of the claim
	Tenant          string
	Pool            string
	SizeClass       string // "s", "m" or "l"
	Repository      string // "<org>/<repo>"
	InstallationID  int64
	Reason          string // EE job reason, ADR-021
	Attempt         int    // 1 for the first claim
	CheckedBranches []string

	RepoID   int64
	OrgID    int64
	Priority int
	Queue    string
	LogKey   string
	// TimeoutMinutes is the effective jobTimeoutMinutes (Spec 5.6.3).
	TimeoutMinutes int
}

// CancelReason is why the controller stops an active job (Spec 5.1.7). It
// is model.CancelReason, so that the closed set has one definition.
type CancelReason = model.CancelReason

// The values of Spec 5.1.7.
const (
	CancelByUser     = model.CancelByUser     // API or UI; job_cancel reason "user"
	CancelMaxPending = model.CancelMaxPending // Section 5.1.6
	CancelNodeLost   = model.CancelNodeLost   // Section 5.10
	CancelSystem     = model.CancelSystem     // App Sync; job_cancel reason "suspend" or "removed" (Section 4.3)
)

// Classification is the result of the status map (Spec 5.9.6).
type Classification = jobpod.Classification

// Errors of the Launcher methods.
var (
	// ErrUnknownJob: the job is not active under this leader term.
	ErrUnknownJob = errors.New("lifecycle: the job is not tracked in this term")
	// ErrNotEnded: Finalize of a job whose container has not ended.
	ErrNotEnded = errors.New("lifecycle: the job container has not ended")
	// ErrEnding: another step already ends the job.
	ErrEnding = errors.New("lifecycle: the job is already ending")
	// ErrReleasedQuota and ErrReleasedAPI: Launch released the claim
	// (Spec 3.3.14); ErrStartFailed: Launch ended the job with an outcome.
	ErrReleasedQuota = errors.New("lifecycle: released for the quota")
	ErrReleasedAPI   = errors.New("lifecycle: released, the API server did not answer")
	ErrStartFailed   = errors.New("lifecycle: the start failed; the job ended")
)

// Queue is the part of the job queue that the controller writes and reads.
// *queue.PG implements it. Each write takes the fence of the term.
type Queue interface {
	Release(ctx context.Context, f queue.Fence, id uuid.UUID, quota bool) (*uuid.UUID, error)
	AddJobToken(ctx context.Context, f queue.Fence, t queue.JobTokenRow) error
	MarkStarting(ctx context.Context, f queue.Fence, s queue.Starting) error
	MarkRunning(ctx context.Context, f queue.Fence, id uuid.UUID, attempt int, at time.Time, node string) error
	StoreChunk(ctx context.Context, f queue.Fence, c queue.Chunk) error
	MarkFinishing(ctx context.Context, f queue.Fence, id uuid.UUID, exit *int, reason string, grace time.Duration) error
	Finalize(ctx context.Context, f queue.Fence, r queue.Final) error
	Retry(ctx context.Context, f queue.Fence, r queue.RetryRequest) (*uuid.UUID, error)
	queue.ActiveReader
	queue.ResultReader
}

// Facts are the reads of internal/queue/ingestwait.go. *queue.PG
// implements it.
type Facts interface {
	// IngestPending: a task with dedup key 'ingest:<jobId>' waits or runs.
	IngestPending(ctx context.Context, jobID uuid.UUID) (bool, error)
	// InfraInARow: infra-failure outcomes of the repository just before now.
	InfraInARow(ctx context.Context, repoID int64) (int, error)
	// RepositorySelection: org.repository_selection, or "".
	RepositorySelection(ctx context.Context, orgID int64) (string, error)
}

// BotSource gives the bot account of the App (Spec 5.4.1: username and
// gitAuthor). platform.Discoverer implements it.
type BotSource interface {
	Bot(ctx context.Context) (platform.Bot, error)
}

// AfterJob is the rule of the value always after a job end (Spec 4.4.2).
// *scheduler.Scheduler implements it.
type AfterJob interface {
	AfterJobEnd(ctx context.Context, f queue.Fence, repoID int64, startedAt time.Time) (model.Reason, error)
}

// KVUsers is the depot-kv part of the lifecycle (Spec 5.1.5 step 4, Spec
// 6.3 "Per-job ACL user", Spec 6.7 cold-L1 rule). The depot-kv monitor of
// internal/depot/kvadmin implements it. A nil KVUsers keeps the M1
// behaviour: no Valkey user, no RENOVATE_REDIS_URL.
type KVUsers interface {
	// Down is true while depot-kv is down (Spec 6.7, Spec 6.9): the job
	// then gets no Valkey user and no RENOVATE_REDIS_URL (fail open).
	Down() bool
	// Create sends ACL SETUSER plb-job-<jobId> for the domain with the
	// access jobconfig.KVReadOnly or jobconfig.KVReadWrite and the SHA-256
	// of password (Spec 6.3). It never logs the password.
	Create(ctx context.Context, jobID uuid.UUID, domainID, access, password string) error
	// Delete sends ACL DELUSER plb-job-<jobId> (Spec 6.3). A missing user
	// is no error.
	Delete(ctx context.Context, jobID uuid.UUID) error
	// JobEnded reports the end of the job of the domain (Spec 6.7 step 4:
	// a cold domain becomes warm when the one job dispatched for it after
	// the cold mark ends). The job ID lets the monitor ignore a job that
	// started before the mark (C-2 of the M2 plan, design choice M2 Q-4).
	JobEnded(jobID uuid.UUID, domainID string)
	// Started reports a job that the dispatcher started for the domain
	// while depot-kv is down (Down true). The job gets no Valkey user and
	// no ACL call, but it is still "that first job" of Spec 6.7 step 4 for
	// a cold domain, so its end (JobEnded) makes the domain warm, as after
	// a failed ACL SETUSER (Spec 6.7 cold-L1 rule details).
	Started(jobID uuid.UUID, domainID string)
}

// Governance is the rate part of the lifecycle (Spec 6.7, Spec 6.10 step 2).
// The governor of internal/governance implements it. A nil Governance does
// nothing. No GET /rate_limit call blocks the conclude of a job (design
// choice M2 Q-59); only the database write of SecondaryHold does.
type Governance interface {
	// SecondaryHold runs at each end of an attempt with the CLI result of
	// job_result ("" without a row), before the write that frees the slot
	// of the job (Finalize or Retry). For rate-limit-exceeded it holds the
	// organization (Spec 6.7 "Secondary limits") and returns when the hold
	// is committed or its write failed, so no claim takes the freed slot
	// for the organization before the hold. jobID is the job that ended:
	// the line "rate-limit hold" has it (Spec 6.7, Spec 10.6).
	SecondaryHold(ctx context.Context, jobID uuid.UUID, orgID int64, cliResult string)
	// AfterJob runs after each job end: the refresh of the GET /rate_limit
	// snapshot of the organization (Spec 6.7 "After each job end"). It
	// returns at once.
	AfterJob(jobID uuid.UUID, orgID, installationID int64)
	// BeforePod and AfterPod read GET /rate_limit before the Pod create and
	// after the container end while rateLimits.github.measurePerJob is
	// true; AfterPod logs the line "rate-limit delta" (Spec 6.10 step 2).
	BeforePod(ctx context.Context, jobID uuid.UUID, orgID, installationID int64)
	AfterPod(ctx context.Context, jobID uuid.UUID, orgID, installationID int64)
	// DropBefore forgets the snapshot that BeforePod read for an attempt
	// that ends without a Pod (Spec 6.10 step 2: "A job attempt without a
	// Pod gets no line"), so a later attempt of the same job never measures
	// against it (design choice M2 Q-57).
	DropBefore(jobID uuid.UUID)
}

// Waker wakes the dispatcher when a job ends (Spec 3.3.7). *dispatch.Dispatcher
// implements it.
type Waker interface {
	Wake()
}

// LogSource follows the log of the container renovate of a job Pod with
// follow=true and timestamps=true (Spec 5.11.1, ADR-023). since is the
// sinceTime; the zero time reads from the Pod start. PodLogs implements it.
// The controller role passes the PodLogs of NewPodLogs.
type LogSource interface {
	Follow(ctx context.Context, namespace, pod string, since time.Time) (io.ReadCloser, error)
}

// ChunkResume gives the seq of the next stdout chunk, the time of the last
// stored line and the bytes of the stored text of an attempt after a leader
// change (Spec 5.11.1). The seq counts across all attempts of the job (Spec
// 7.4: an event id names one line of the job, also after a retry); the time
// and the bytes are of the attempt.
type ChunkResume func(ctx context.Context, jobID uuid.UUID, attempt int) (nextSeq int, last time.Time, stored int64, err error)

// PoolResume is the ChunkResume of a database pool (logstore.Resume).
func PoolResume(db logstore.DB) ChunkResume {
	return func(ctx context.Context, jobID uuid.UUID, attempt int) (int, time.Time, int64, error) {
		return logstore.Resume(ctx, db, jobID, attempt)
	}
}

// Timings are the fixed timers of Spec 5.1.6, Spec 5.5.3 and Spec 5.10 that
// have no setting of Spec 9.2. A zero field gives the initial value. Tests
// shorten them.
type Timings struct {
	RevokeFirstBackoff time.Duration // 5 s: first wait of the revoke retry (Spec 5.5.3)
	RevokeMaxBackoff   time.Duration // 60 s: longest wait of the revoke retry (Spec 5.5.3)
	SecondRead         time.Duration // 5 s: second read after Error with exit code 137 (Spec 5.9.3)
	NodeLostAfter      time.Duration // 120 s: node Ready not True (Spec 5.10.4)
	AccessTokenRetry   time.Duration // 60 s: retry delay after access-token-error (Spec 5.10.2)
	DeleteWait         time.Duration // 60 s: wait for the delete of the old objects before a retry (Spec 5.10.2)
	HoldRepeat         time.Duration // 30 s: delete repeat in the hold cleanup (Spec 5.10.2)
	CancelPoll         time.Duration // 5 s: poll of the cancel requests (ADR-004)
	Resync             time.Duration // 60 s: the resync of adoption (Spec 3.3.9)
	Tick               time.Duration // 1 s: the re-check of each job's timers
	IngestPoll         time.Duration // 500 ms: the poll of the ingest wait
	LogFlush           time.Duration // 1 s: one chunk flush each second, or each flushBytes (Spec 5.11.1)
	CaptureDrain       time.Duration // 10 s: wait for the last log lines after the container end
	DeadlineSlack      time.Duration // 60 s: the deadline backstop after activeDeadlineSeconds + grace
	GonePoll           time.Duration // 500 ms: the poll of the delete wait
}

// Design choice: Spec 5.1.6 gives no value for the resync, the tick, the
// polls, the drain and the backstop; these are initial values of this package.
func (t Timings) withDefaults() Timings {
	def := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&t.RevokeFirstBackoff, 5*time.Second)
	def(&t.RevokeMaxBackoff, 60*time.Second)
	def(&t.SecondRead, 5*time.Second)
	def(&t.NodeLostAfter, 120*time.Second)
	def(&t.AccessTokenRetry, 60*time.Second)
	def(&t.DeleteWait, 60*time.Second)
	def(&t.HoldRepeat, 30*time.Second)
	def(&t.CancelPoll, 5*time.Second)
	def(&t.Resync, 60*time.Second)
	def(&t.Tick, time.Second)
	def(&t.IngestPoll, 500*time.Millisecond)
	def(&t.LogFlush, time.Second)
	def(&t.CaptureDrain, 10*time.Second)
	def(&t.DeadlineSlack, 60*time.Second)
	def(&t.GonePoll, 500*time.Millisecond)
	return t
}

// Options are the inputs of New.
//
// Required: Config, Queue, Facts, Kube, Issuer and Bot. The other fields
// have defaults:
//
//   - Builder: jobconfig.New(Config, ReadFile).
//   - Credentials: credprovider.Static{ReadFile} (the tenant files and the
//     credential sets of Spec 6.3).
//   - ReadFile: os.ReadFile; it reads the tenant files (config.ReadTenantSecrets)
//     and server.internalCaFile at each dispatch (Spec 5.5.1, ADR-027).
//   - Logs: PodLogs(Kube), the pods/log stream.
//   - Resume: no stored chunk. The wiring passes PoolResume(pool).
//   - Listen: no LISTEN; the poll of Timings.CancelPoll alone. The wiring
//     passes dispatch.PoolListener(pool).
//   - Scheduler and Wake: no call. The wiring passes the *scheduler.Scheduler
//     and, after dispatch.New, the dispatcher through SetWaker.
//   - KubeAPI: a new gate; the wiring passes the gate of the dispatcher, so
//     the calls of this package count for the gate kube-api (Spec 4.9.2).
//   - LeaseValid: always valid. The wiring passes leader.Elector.ValidFor:
//     a Pod create needs leader.CreateMargin of lease (Spec 5.10.5).
//   - Metrics: the metrics on a private registry.
//   - Log: slog.Default().
//   - Namespace: plumbline-jobs (Spec 5.2.1).
//   - Redact: no call. The wiring connects it to the redaction of the
//     component log (rolebase.RedactWriter, Spec 10.6 rule 5, D-8).
//   - KV: nil, no Valkey user (M1 behaviour). The wiring passes the
//     depot-kv monitor when depot.kv.enabled is true (M2).
//   - Governance: nil, no rate hook (M1 behaviour). The wiring passes the
//     governor of the term (M2).
type Options struct {
	Config      *config.Config
	Builder     *jobconfig.Builder
	Queue       Queue
	Facts       Facts
	Kube        kubernetes.Interface
	Logs        LogSource
	Issuer      platform.CredentialIssuer
	Bot         BotSource
	Credentials credprovider.Provider
	ReadFile    func(string) ([]byte, error)
	Resume      ChunkResume
	Listen      dispatch.Listener
	Scheduler   AfterJob
	Wake        Waker
	KubeAPI     *dispatch.KubeAPIGate
	LeaseValid  func(margin time.Duration) bool
	Metrics     *metrics.Controller
	Log         *slog.Logger
	Timings     Timings
	Namespace   string
	// Redact gets each token that the controller mints for a job, each job
	// API token, each line of the redact key of a job (its tenant secrets,
	// read at each dispatch, Spec 9.3), and the tokens and the redact key of
	// each adopted job, before the controller can log a line about the job
	// (D-8, Spec 10.6 rule 5). It must not keep the slice.
	Redact func(secret []byte)
	// KV is the depot-kv part (Spec 5.1.5 step 4); nil: none.
	KV KVUsers
	// Governance is the rate part (Spec 6.7, Spec 6.10); nil: none.
	Governance Governance
}

// New checks the options and returns the controller.
func New(o Options) (*Controller, error) {
	if o.Config == nil || o.Queue == nil || o.Facts == nil || o.Kube == nil || o.Issuer == nil || o.Bot == nil {
		return nil, errors.New("lifecycle: Config, Queue, Facts, Kube, Issuer and Bot are required")
	}
	if o.ReadFile == nil {
		o.ReadFile = os.ReadFile
	}
	if o.Builder == nil {
		b, err := jobconfig.New(o.Config, o.ReadFile)
		if err != nil {
			return nil, err
		}
		o.Builder = b
	}
	if o.Credentials == nil {
		o.Credentials = credprovider.Static{ReadFile: o.ReadFile}
	}
	if o.Logs == nil {
		o.Logs = PodLogs{Client: o.Kube}
	}
	if o.Resume == nil {
		o.Resume = func(context.Context, uuid.UUID, int) (int, time.Time, int64, error) { return 0, time.Time{}, 0, nil }
	}
	if o.KubeAPI == nil {
		o.KubeAPI = dispatch.NewKubeAPIGate(nil)
	}
	if o.LeaseValid == nil {
		o.LeaseValid = func(time.Duration) bool { return true }
	}
	if o.Metrics == nil {
		m, err := metrics.NewController(prometheus.NewRegistry())
		if err != nil {
			return nil, err
		}
		o.Metrics = m
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Namespace == "" {
		o.Namespace = jobpod.Namespace
	}
	if o.Redact == nil {
		o.Redact = func([]byte) {}
	}
	rr, err := rules.NewResolver(o.Config.RepositoryRules)
	if err != nil {
		return nil, fmt.Errorf("lifecycle: %w", err)
	}
	enc, err := logstore.NewChunkEncoder()
	if err != nil {
		return nil, fmt.Errorf("lifecycle: %w", err)
	}
	c := &Controller{
		o:         o,
		t:         o.Timings.withDefaults(),
		rules:     rr,
		jobs:      map[uuid.UUID]*jobState{},
		inflight:  map[uuid.UUID]bool{},
		logRoom:   semaphore.NewWeighted(captureBytes),
		logStores: semaphore.NewWeighted(captureStores),
		chunkEnc:  enc,
		wake:      o.Wake,
		revokes:   newRevokeSet(),
	}
	return c, nil
}

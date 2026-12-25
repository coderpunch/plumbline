package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// ContentTypeOpenAPI is the media type of GET /plumbline/v1/openapi.yaml.
//
// Design choice: application/yaml (RFC 9512).
const ContentTypeOpenAPI = "application/yaml"

// OpenAPIFile returns the contract file api/plumbline-v1.yaml (Spec 7.4).
// The package embeds a copy; a test checks that the copy equals the file.
func OpenAPIFile() []byte { return append([]byte(nil), openAPIFile...) }

// getOpenAPI is GET /plumbline/v1/openapi.yaml: no authentication and no
// switch (Spec 7.4).
func (h *Handler) getOpenAPI(c *call) error {
	hd := c.w.Header()
	hd.Set("Content-Type", ContentTypeOpenAPI)
	c.w.WriteHeader(http.StatusOK)
	if c.r.Method != http.MethodHead {
		_, _ = c.w.Write(openAPIFile)
	}
	return nil
}

// JobState values of the job detail (Spec 7.4): the job states and
// finished for a history row.
const JobStateFinished = "finished"

// JobDetail is the answer of GET /plumbline/v1/jobs/{jobId} (Spec 7.4 "Job
// detail"). A pointer field is null by the null rule of its row; no field
// is ever absent.
type JobDetail struct {
	JobID                 string          `json:"jobId"`
	Repository            string          `json:"repository"`
	OrganizationName      string          `json:"organizationName"`
	State                 string          `json:"state"`
	Status                string          `json:"status"`
	PlumblineOutcome      *string         `json:"plumblineOutcome"`
	Flags                 []string        `json:"flags"`
	Reason                string          `json:"reason"`
	Priority              int             `json:"priority"`
	CheckedBranches       []string        `json:"checkedBranches"`
	RequestedBy           *string         `json:"requestedBy"`
	TriggerRef            *string         `json:"triggerRef"`
	AddedAt               Time            `json:"addedAt"`
	NotBefore             *Time           `json:"notBefore"`
	ClaimedAt             *Time           `json:"claimedAt"`
	StartedAt             *Time           `json:"startedAt"`
	LastAlive             *Time           `json:"lastAlive"`
	CompletedAt           *Time           `json:"completedAt"`
	DurationMS            *int64          `json:"durationMs"`
	Attempts              int             `json:"attempts"`
	QueueName             *string         `json:"queueName"`
	Pool                  *string         `json:"pool"`
	SizeClass             *string         `json:"sizeClass"`
	ImageDigest           *string         `json:"imageDigest"`
	RenovateVersion       *string         `json:"renovateVersion"`
	PodName               *string         `json:"podName"`
	NodeName              *string         `json:"nodeName"`
	CancelRequested       bool            `json:"cancelRequested"`
	LogLocation           *string         `json:"logLocation"`
	ExitCode              *int            `json:"exitCode"`
	K8sReason             *string         `json:"k8sReason"`
	Error                 *ErrorObject    `json:"error"`
	RepositoryStatusAfter *string         `json:"repositoryStatusAfter"`
	RetriedInto           *string         `json:"retriedInto"`
	PeakDiskBytes         *int64          `json:"peakDiskBytes"`
	PeakMemoryBytes       *int64          `json:"peakMemoryBytes"` // always null in version 1 (ADR-031)
	Result                *JobResult      `json:"result"`
	ArtifactErrors        json.RawMessage `json:"artifactErrors"`
	AttemptList           []JobAttempt    `json:"attemptList"`
}

// JobResult is the field result of the job detail: the checked CLI data
// of the newest attempt (Spec 7.4).
type JobResult struct {
	CLIStatus        *string         `json:"cliStatus"`
	CLIResult        *string         `json:"cliResult"`
	ExitCodeReported *int            `json:"exitCodeReported"`
	ReportPresent    bool            `json:"reportPresent"`
	DebugLogPresent  bool            `json:"debugLogPresent"`
	RepoCacheStored  bool            `json:"repoCacheStored"`
	DiskUsedBytes    *int64          `json:"diskUsedBytes"`
	ContentCreated   *int            `json:"contentCreated"`
	HTTPRequests     json.RawMessage `json:"httpRequests"`
}

// JobAttempt is one entry of attemptList (Spec 7.4).
type JobAttempt struct {
	Attempt     int      `json:"attempt"`
	ClaimedAt   Time     `json:"claimedAt"`
	StartedAt   *Time    `json:"startedAt"`
	EndedAt     *Time    `json:"endedAt"`
	Pool        string   `json:"pool"`
	QueueName   string   `json:"queueName"`
	PodName     *string  `json:"podName"`
	NodeName    *string  `json:"nodeName"`
	Outcome     *string  `json:"outcome"`
	Flags       []string `json:"flags"`
	ExitCode    *int     `json:"exitCode"`
	K8sReason   *string  `json:"k8sReason"`
	LogLocation string   `json:"logLocation"`
}

// The reads of the job detail. The answer never has valkey_user,
// token_expires_at, claimed_epoch or the data of job_token (Spec 7.4).
const (
	activeDetailSQL = `SELECT j.id, r.full_name, o.name, j.state, j.reason, j.priority, j.checked_branches,
       j.requested_by, j.trigger_ref, j.added_at, j.not_before, j.claimed_at, j.started_at, j.last_alive,
       j.attempts, CASE WHEN j.state = 'pending' THEN eq.queue_name ELSE j.queue_at_dequeue END,
       j.pool, j.size_class, j.image_digest, j.renovate_version, j.pod_name, j.node_name, j.log_key,
       j.pod_exit_code, j.pod_reason,
       EXISTS (SELECT 1 FROM plumbline.job_cancel c WHERE c.job_id = j.id)
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
  JOIN plumbline.org o ON o.id = r.org_id
  LEFT JOIN plumbline.repo_effective_queue eq ON eq.repo_id = j.repo_id
 WHERE j.id = $1`

	historyDetailSQL = `SELECT h.id, r.full_name, o.name, h.reason, h.priority, h.checked_branches,
       h.requested_by, h.trigger_ref, h.added_at, h.claimed_at, h.started_at, h.last_alive, h.completed_at,
       h.attempts, h.queue_at_dequeue, h.pool, h.size_class, h.image_digest, h.renovate_version, h.log_key,
       h.outcome, h.termination, h.flags, h.error_name, h.error_message, h.repo_status_after,
       h.exit_code, h.k8s_reason, h.duration_ms, h.peak_disk_bytes, h.retried_into,
       EXISTS (SELECT 1 FROM plumbline.job_cancel c WHERE c.job_id = h.id)
  FROM plumbline.job_history h
  JOIN plumbline.repo r ON r.id = h.repo_id
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE h.id = $1`

	attemptsSQL = `SELECT attempt, claimed_at, started_at, ended_at, pool, queue_name, pod_name, node_name,
       outcome, flags, exit_code, k8s_reason, log_key
  FROM plumbline.job_attempt WHERE job_id = $1 ORDER BY attempt`

	resultSQL = `SELECT cli_status, cli_result, exit_code_reported, report_present, debug_log_present,
       repo_cache_stored, disk_used_bytes, content_created, http_requests, artifact_errors
  FROM plumbline.job_result WHERE job_id = $1 AND attempt = $2`
)

// parseJobID parses the path parameter jobId of the extension API.
func parseJobID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil || len(raw) != 36 {
		return uuid.Nil, apierr.New(apierr.CodeInvalidParameter, "jobId must be a UUID")
	}
	return id, nil
}

// errJobNotFound is the 404 of the extension job operations (Spec 7.4).
func errJobNotFound() *apierr.Error {
	return apierr.New(apierr.CodeJobNotFound, "no job has this ID")
}

// getJobDetail is GET /plumbline/v1/jobs/{jobId} (Spec 7.4 "Job detail").
// It needs repo:read or org:write on the repository of the job. podName
// and nodeName are null for a caller without system.
func (h *Handler) getJobDetail(c *call) error {
	id, err := parseJobID(c.params[0])
	if err != nil {
		return err
	}
	d, err := h.jobDetail(c, id, "")
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, d)
	return nil
}

// jobDetailScopes are the scopes of getJobDetail on the repository of the
// job (Spec 8.4).
var jobDetailScopes = []auth.Scope{auth.ScopeRepoRead, auth.ScopeOrgWrite}

// jobDetail reads the job detail of id and authorizes it on the repository
// of the job: the core of getJobDetail and of the Job log screen (Spec 8.6;
// M4 Q-1). orgRepo "" accepts the job of any repository; else a job of
// another repository is job-not-found, as for the log of the repository
// (EE-132). podName and nodeName are null for a caller without system.
func (h *Handler) jobDetail(c *call, id uuid.UUID, orgRepo string) (*JobDetail, error) {
	ctx := c.ctx()
	var d *JobDetail
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		d, err = readJobDetail(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	if d == nil || (orgRepo != "" && !strings.EqualFold(d.Repository, orgRepo)) {
		return nil, errJobNotFound()
	}
	org, repo := splitOrgRepoName(d.Repository)
	if err := h.authorize(c, auth.Requirement{AnyOf: jobDetailScopes, Org: org, Repo: repo}); err != nil {
		return nil, err
	}
	if !c.p.System {
		d.PodName, d.NodeName = nil, nil
		for i := range d.AttemptList {
			d.AttemptList[i].PodName, d.AttemptList[i].NodeName = nil, nil
		}
	}
	return d, nil
}

// readJobDetail reads the job row of an active job or the history row of
// a finished one (Spec 7.4), or nil.
func readJobDetail(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*JobDetail, error) {
	d, err := readActiveDetail(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if d == nil {
		if d, err = readHistoryDetail(ctx, tx, id); err != nil || d == nil {
			return nil, err
		}
	}
	if d.AttemptList, err = readAttempts(ctx, tx, id); err != nil {
		return nil, err
	}
	if d.State == JobStateFinished && len(d.AttemptList) > 0 {
		// The Pod and the node of a finished job come from its newest attempt.
		last := d.AttemptList[len(d.AttemptList)-1]
		d.PodName, d.NodeName = last.PodName, last.NodeName
	}
	if d.Attempts > 0 {
		if err := readResult(ctx, tx, id, d); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func readActiveDetail(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*JobDetail, error) {
	var (
		d                                  JobDetail
		jid                                uuid.UUID
		added                              time.Time
		notBefore, claimed, started, alive *time.Time
		state                              string
	)
	err := tx.QueryRow(ctx, activeDetailSQL, id).Scan(&jid, &d.Repository, &d.OrganizationName, &state, &d.Reason,
		&d.Priority, &d.CheckedBranches, &d.RequestedBy, &d.TriggerRef, &added, &notBefore, &claimed, &started, &alive,
		&d.Attempts, &d.QueueName, &d.Pool, &d.SizeClass, &d.ImageDigest, &d.RenovateVersion, &d.PodName, &d.NodeName,
		&d.LogLocation, &d.ExitCode, &d.K8sReason, &d.CancelRequested)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.JobID, d.State = jid.String(), state
	d.Status = model.JobState(state).ActiveJobStatus()
	d.Flags = []string{}
	d.AddedAt = Time(added)
	d.NotBefore, d.ClaimedAt, d.StartedAt, d.LastAlive = timePtr(notBefore), timePtr(claimed), timePtr(started), timePtr(alive)
	// The null rules of Spec 7.4 for the states before starting.
	switch model.JobState(state) {
	case model.JobPending:
		d.ClaimedAt, d.Pool, d.LogLocation = nil, nil, nil
		fallthrough
	case model.JobClaimed:
		d.SizeClass, d.ImageDigest, d.RenovateVersion, d.PodName, d.NodeName = nil, nil, nil, nil, nil
	}
	if d.CheckedBranches == nil {
		d.CheckedBranches = []string{}
	}
	return &d, nil
}

func readHistoryDetail(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*JobDetail, error) {
	var (
		d                            JobDetail
		jid                          uuid.UUID
		added, completed             time.Time
		claimed, started, alive      *time.Time
		outcome, termination         string
		errName, errMsg, statusAfter *string
		retried                      *uuid.UUID
	)
	err := tx.QueryRow(ctx, historyDetailSQL, id).Scan(&jid, &d.Repository, &d.OrganizationName, &d.Reason,
		&d.Priority, &d.CheckedBranches, &d.RequestedBy, &d.TriggerRef, &added, &claimed, &started, &alive, &completed,
		&d.Attempts, &d.QueueName, &d.Pool, &d.SizeClass, &d.ImageDigest, &d.RenovateVersion, &d.LogLocation,
		&outcome, &termination, &d.Flags, &errName, &errMsg, &statusAfter, &d.ExitCode, &d.K8sReason,
		&d.DurationMS, &d.PeakDiskBytes, &retried, &d.CancelRequested)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.JobID, d.State, d.Status = jid.String(), JobStateFinished, termination
	d.PlumblineOutcome = &outcome
	d.AddedAt = Time(added)
	d.ClaimedAt, d.StartedAt, d.LastAlive = timePtr(claimed), timePtr(started), timePtr(alive)
	ct := Time(completed)
	d.CompletedAt = &ct
	d.Error = errorObject(errName, errMsg)
	if statusAfter != nil {
		s := string(model.RepoStatus(*statusAfter).EEStatus())
		d.RepositoryStatusAfter = &s
	}
	if retried != nil {
		s := retried.String()
		d.RetriedInto = &s
	}
	if d.Flags == nil {
		d.Flags = []string{}
	}
	if d.CheckedBranches == nil {
		d.CheckedBranches = []string{}
	}
	return &d, nil
}

func readAttempts(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]JobAttempt, error) {
	rows, err := tx.Query(ctx, attemptsSQL, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobAttempt{}
	for rows.Next() {
		var (
			a              JobAttempt
			claimed        time.Time
			started, ended *time.Time
		)
		if err := rows.Scan(&a.Attempt, &claimed, &started, &ended, &a.Pool, &a.QueueName, &a.PodName, &a.NodeName,
			&a.Outcome, &a.Flags, &a.ExitCode, &a.K8sReason, &a.LogLocation); err != nil {
			return nil, err
		}
		a.ClaimedAt, a.StartedAt, a.EndedAt = Time(claimed), timePtr(started), timePtr(ended)
		if a.Flags == nil {
			a.Flags = []string{}
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// readResult fills result and artifactErrors from the job_result row of
// the newest attempt, and peakDiskBytes of an active job.
func readResult(ctx context.Context, tx pgx.Tx, id uuid.UUID, d *JobDetail) error {
	var (
		r         JobResult
		httpReq   []byte
		artifacts []byte
	)
	err := tx.QueryRow(ctx, resultSQL, id, d.Attempts).Scan(&r.CLIStatus, &r.CLIResult, &r.ExitCodeReported,
		&r.ReportPresent, &r.DebugLogPresent, &r.RepoCacheStored, &r.DiskUsedBytes, &r.ContentCreated, &httpReq, &artifacts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	r.HTTPRequests = json.RawMessage(`{}`)
	if len(httpReq) > 0 && string(httpReq) != "null" {
		r.HTTPRequests = httpReq
	}
	d.Result = &r
	if len(artifacts) > 0 && string(artifacts) != "null" {
		d.ArtifactErrors = artifacts
	}
	if d.State != JobStateFinished {
		d.PeakDiskBytes = r.DiskUsedBytes
	}
	return nil
}

// CancelResponse is the answer of a cancel (Spec 7.4 "Cancel").
type CancelResponse struct {
	JobID string `json:"jobId"`
	State string `json:"state"`
}

// The states of CancelResponse (Spec 7.4).
const (
	CancelStateCancelled = "cancelled"
	CancelStateRequested = "cancel-requested"
)

const cancelStateSQL = `SELECT j.state, r.full_name FROM plumbline.job j JOIN plumbline.repo r ON r.id = j.repo_id WHERE j.id = $1
UNION ALL
SELECT 'finished', r.full_name FROM plumbline.job_history h JOIN plumbline.repo r ON r.id = h.repo_id WHERE h.id = $1
LIMIT 1`

// cancelRounds bounds the retries of a cancel whose job changed its state
// between the read and the write (a claim of a pending job, or a finalize
// of an active job).
const cancelRounds = 3

// cancelJob is POST /plumbline/v1/jobs/{jobId}/cancel (Spec 7.4 "Cancel",
// Spec 5.10). It has no body. A pending job moves into history with
// outcome cancelled and EE status purged (200); an active job gets a
// cancel request and the controller stops its Pod (202); a finished job
// gets 409 job-finished; an unknown job 404 job-not-found. It needs
// repo:write or org:write on the repository of the job.
//
// Design choice: a second cancel of an active job answers 202 again; the
// request row exists once.
func (h *Handler) cancelJob(c *call) error {
	id, err := parseJobID(c.params[0])
	if err != nil {
		return err
	}
	res, err := h.cancel(c, id, "")
	if err != nil {
		return err
	}
	status := http.StatusAccepted
	if res.State == CancelStateCancelled {
		status = http.StatusOK
	}
	h.writeJSON(c, status, res)
	return nil
}

// cancelJobScopes are the scopes of cancelJob on the repository of the job
// (Spec 8.4).
var cancelJobScopes = []auth.Scope{auth.ScopeRepoWrite, auth.ScopeOrgWrite}

// cancel runs the cancel of Spec 7.4 for the job id: the core of cancelJob
// and of the Cancel action of the UI (Spec 8.6; M4 Q-1). orgRepo "" accepts
// the job of any repository; else a job of another repository is
// job-not-found (EE-132). The state of the answer is cancelled (200) or
// cancel-requested (202).
func (h *Handler) cancel(c *call, id uuid.UUID, orgRepo string) (CancelResponse, error) {
	ctx := c.ctx()
	for range cancelRounds {
		var state, repoName string
		err := h.pool.QueryRow(ctx, cancelStateSQL, id).Scan(&state, &repoName)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && orgRepo != "" && !strings.EqualFold(repoName, orgRepo)) {
			return CancelResponse{}, errJobNotFound()
		}
		if err != nil {
			return CancelResponse{}, err
		}
		org, repo := splitOrgRepoName(repoName)
		if err := h.authorize(c, auth.Requirement{AnyOf: cancelJobScopes, Org: org, Repo: repo}); err != nil {
			return CancelResponse{}, err
		}
		switch {
		case state == JobStateFinished:
			return CancelResponse{}, apierr.New(apierr.CodeJobFinished, "the job has ended")
		case state == string(model.JobPending):
			ok, err := h.queue.CancelPending(ctx, id, c.p.Subject)
			if err != nil {
				return CancelResponse{}, err
			}
			if !ok {
				continue // claimed or ended since the read
			}
			return CancelResponse{JobID: id.String(), State: CancelStateCancelled}, nil
		default:
			err := h.queue.RequestCancel(ctx, id, c.p.Subject)
			if errors.Is(err, queue.ErrNoJobRow) {
				continue // finalized since the read: the next read gives 409 (Spec 7.4)
			}
			if err != nil {
				return CancelResponse{}, err
			}
			return CancelResponse{JobID: id.String(), State: CancelStateRequested}, nil
		}
	}
	return CancelResponse{}, errors.New("restapi: the job changed its state in each round of the cancel")
}

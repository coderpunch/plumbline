package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

// Status is the OA schema Status (OA:L2730-L2769) with the extension field
// build (Spec 7.3.8).
type Status struct {
	BootTime        Time        `json:"bootTime"`
	Platform        string      `json:"platform"`
	Endpoint        string      `json:"endpoint"`
	App             StatusApp   `json:"app"`
	Scheduler       Scheduler   `json:"scheduler"`
	Webhooks        Webhooks    `json:"webhooks"`
	Jobs            JobsMeta    `json:"jobs"`
	RenovateVersion string      `json:"renovateVersion"`
	License         struct{}    `json:"license"` // {} (EE-250)
	Build           StatusBuild `json:"build"`
}

// StatusApp is the OA schema App (OA:L2720-L2729).
type StatusApp struct {
	RepositoryCount   int `json:"repositoryCount"`
	OrganizationCount int `json:"organizationCount"`
}

// CronMeta is the OA schema CronMeta (OA:L2503-L2511).
type CronMeta struct {
	Cron           string `json:"cron,omitempty"`
	LastScheduling *Time  `json:"lastScheduling"`
}

// Scheduler is the OA schema Scheduler (OA:L2512-L2527).
type Scheduler struct {
	AllJobs    CronMeta `json:"allJobs"`
	HotJobs    CronMeta `json:"hotJobs"`
	ColdJobs   CronMeta `json:"coldJobs"`
	CappedJobs CronMeta `json:"cappedJobs"`
	Sync       CronMeta `json:"sync"`
}

// Webhooks is Status.webhooks.
type Webhooks struct {
	LastValidWebhookReceived *Time `json:"lastValidWebhookReceived"`
}

// JobsMeta is the OA schema JobsMeta (OA:L2689-L2719).
type JobsMeta struct {
	History JobsHistory `json:"history"`
	Queue   JobsQueue   `json:"queue"`
}

// JobsHistory is JobsMeta.history.
type JobsHistory struct {
	Processed        int          `json:"processed"`
	LastEnqueueDate  *Time        `json:"lastEnqueueDate"`
	LastDispatchDate *Time        `json:"lastDispatchDate"`
	LastFinished     *FinishedJob `json:"lastFinished,omitempty"`
}

// JobsQueue is JobsMeta.queue.
type JobsQueue struct {
	Size       int   `json:"size"`
	InProgress []Job `json:"inProgress"`
}

// StatusBuild is the extension field build (Spec 7.2, Spec 7.3.8).
type StatusBuild struct {
	Version         string `json:"version"`
	Commit          string `json:"commit"`
	RenovateVersion string `json:"renovateVersion"`
	JobImageDigest  string `json:"jobImageDigest"`
}

// ErrorObject is the OA schema ErrorObject (OA:L2627-L2636).
type ErrorObject struct {
	Name    string `json:"name"`
	Message string `json:"message"`
}

// FinishedJob is the OA schema FinishedJob (OA:L2679-L2688): the Job
// fields, JobSummaryExtended and finishedAt, with plumblineOutcome.
type FinishedJob struct {
	JobID      string  `json:"jobId"`
	Repository string  `json:"repository"`
	Priority   int     `json:"priority"`
	Reason     string  `json:"reason"`
	QueueName  *string `json:"queueName,omitempty"`
	orgFields
	AddedAt          Time            `json:"addedAt"`
	StartedAt        *Time           `json:"startedAt,omitempty"`
	LastAlive        *Time           `json:"lastAlive,omitempty"`
	Attempts         int             `json:"attempts"`
	Status           string          `json:"status"`
	Err              *ErrorObject    `json:"err,omitempty"`
	ArtifactErrors   json.RawMessage `json:"artifactErrors,omitempty"`
	FinishedAt       Time            `json:"finishedAt"`
	PlumblineOutcome string          `json:"plumblineOutcome"`
}

// The global schedulers of the five CronMeta fields (Spec 7.3.8, Spec 3.2.8).
var statusSchedulers = []model.SchedulerName{
	model.SchedulerAll, model.SchedulerHot, model.SchedulerCold, model.SchedulerCapped, model.SchedulerAppSync,
}

const statusCountsSQL = `SELECT
  (SELECT count(*) FROM plumbline.repo WHERE removed_at IS NULL),
  (SELECT count(*) FROM plumbline.org WHERE removed_at IS NULL),
  (SELECT count(*) FROM plumbline.job WHERE state = 'pending'),
  (SELECT count(*) FROM plumbline.job_history WHERE completed_at >= $1),
  (SELECT max(t) FROM (SELECT max(added_at) AS t FROM plumbline.job
                       UNION ALL SELECT max(added_at) FROM plumbline.job_history) a),
  (SELECT max(t) FROM (SELECT max(started_at) AS t FROM plumbline.job
                       UNION ALL SELECT max(started_at) FROM plumbline.job_history) s),
  (SELECT last_valid_webhook_at FROM plumbline.platform WHERE id = 1)`

const statusSchedulersSQL = `SELECT name, cron, last_scheduling FROM plumbline.scheduler_state WHERE name = ANY($1)`

// lastFinishedSQL is the newest finished job (Spec 7.3.8) with the
// artifact errors of its last attempt.
const lastFinishedSQL = `SELECT h.id, r.full_name, h.priority, h.reason, h.queue_at_dequeue,
       o.name, o.installation_id, o.suspended, o.repository_selection,
       h.added_at, h.started_at, h.last_alive, h.attempts,
       h.termination, h.error_name, h.error_message, jr.artifact_errors, h.completed_at, h.outcome
  FROM plumbline.job_history h
  JOIN plumbline.repo r ON r.id = h.repo_id
  JOIN plumbline.org o ON o.id = r.org_id
  LEFT JOIN plumbline.job_result jr ON jr.job_id = h.id AND jr.attempt = h.attempts
 ORDER BY h.completed_at DESC, h.id DESC
 LIMIT 1`

// getStatus is GET /system/v1/status (EE-119, U-20, Spec 7.3.8). Each
// replica answers from PostgreSQL; bootTime and processed belong to the
// replica that answers.
func (h *Handler) getStatus(c *call) error {
	ctx := c.ctx()
	st := Status{
		BootTime: Time(h.boot),
		Platform: h.cfg.Platform.Type,
		Endpoint: string(h.cfg.Platform.Endpoint),
		Jobs:     JobsMeta{Queue: JobsQueue{InProgress: []Job{}}},
	}
	st.RenovateVersion, st.Build.JobImageDigest = defaultPoolImage(h.cfg.Pools)
	st.Build.Version, st.Build.Commit, st.Build.RenovateVersion = h.version, h.revision, st.RenovateVersion
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var lastEnq, lastDisp, lastHook *time.Time
		if err := tx.QueryRow(ctx, statusCountsSQL, h.boot).Scan(&st.App.RepositoryCount, &st.App.OrganizationCount,
			&st.Jobs.Queue.Size, &st.Jobs.History.Processed, &lastEnq, &lastDisp, &lastHook); err != nil {
			return err
		}
		st.Jobs.History.LastEnqueueDate = timePtr(lastEnq)
		st.Jobs.History.LastDispatchDate = timePtr(lastDisp)
		st.Webhooks.LastValidWebhookReceived = timePtr(lastHook)
		var err error
		if st.Scheduler, err = h.schedulers(ctx, tx); err != nil {
			return err
		}
		if st.Jobs.Queue.InProgress, err = inProgress(ctx, tx); err != nil {
			return err
		}
		st.Jobs.History.LastFinished, err = lastFinished(ctx, tx)
		return err
	})
	if err != nil {
		return err
	}
	apierr.WriteJSON(c.w, http.StatusOK, st)
	return nil
}

// schedulers reads cron and lastScheduling from scheduler_state (Spec
// 4.4). A scheduler without a row has the configured value and no time.
//
// Design choice: cron is the stored value as it is, also off or always;
// CronMeta.cron is an optional string.
func (h *Handler) schedulers(ctx context.Context, tx pgx.Tx) (Scheduler, error) {
	names := make([]string, len(statusSchedulers))
	for i, n := range statusSchedulers {
		names[i] = string(n)
	}
	s := h.cfg.Schedulers
	metas := map[string]*CronMeta{}
	out := Scheduler{
		AllJobs:    CronMeta{Cron: string(s.All)},
		HotJobs:    CronMeta{Cron: string(s.Hot)},
		ColdJobs:   CronMeta{Cron: string(s.Cold)},
		CappedJobs: CronMeta{Cron: string(s.Capped)},
		Sync:       CronMeta{Cron: string(h.cfg.Sync.Cron)},
	}
	metas[string(model.SchedulerAll)] = &out.AllJobs
	metas[string(model.SchedulerHot)] = &out.HotJobs
	metas[string(model.SchedulerCold)] = &out.ColdJobs
	metas[string(model.SchedulerCapped)] = &out.CappedJobs
	metas[string(model.SchedulerAppSync)] = &out.Sync
	rows, err := tx.Query(ctx, statusSchedulersSQL, names)
	if err != nil {
		return Scheduler{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			name, cron string
			last       *time.Time
		)
		if err := rows.Scan(&name, &cron, &last); err != nil {
			return Scheduler{}, err
		}
		if m := metas[name]; m != nil {
			m.Cron, m.LastScheduling = cron, timePtr(last)
		}
	}
	return out, rows.Err()
}

// inProgress returns the active jobs as Job (Spec 7.3.8 jobs.queue.inProgress).
func inProgress(ctx context.Context, tx pgx.Tx) ([]Job, error) {
	rows, err := tx.Query(ctx, `SELECT * FROM (`+activeJobSelect+`) q WHERE g = 0 ORDER BY k2, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		var g, k1 int
		var k2 time.Time
		j, err := scanJob(rows, &g, &k1, &k2)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// lastFinished returns the newest finished job as FinishedJob, or nil.
func lastFinished(ctx context.Context, tx pgx.Tx) (*FinishedJob, error) {
	var (
		f                FinishedJob
		id               uuid.UUID
		added, completed time.Time
		start, alive     *time.Time
		errName, errMsg  *string
		artifacts        []byte
	)
	err := tx.QueryRow(ctx, lastFinishedSQL).Scan(&id, &f.Repository, &f.Priority, &f.Reason, &f.QueueName,
		&f.OrganizationName, &f.InstallationID, &f.Suspended, &f.RepositorySelection,
		&added, &start, &alive, &f.Attempts, &f.Status, &errName, &errMsg, &artifacts, &completed, &f.PlumblineOutcome)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.JobID = id.String()
	f.AddedAt, f.FinishedAt = Time(added), Time(completed)
	f.StartedAt, f.LastAlive = timePtr(start), timePtr(alive)
	f.Err = errorObject(errName, errMsg)
	if len(artifacts) > 0 && string(artifacts) != "null" {
		f.ArtifactErrors = artifacts
	}
	return &f, nil
}

// errorObject is the job error {name, message} if the row has one.
func errorObject(name, msg *string) *ErrorObject {
	if name == nil {
		return nil
	}
	e := &ErrorObject{Name: *name}
	if msg != nil {
		e.Message = *msg
	}
	return e
}

// DefaultPool is the pool whose image gives Status.renovateVersion (Spec
// 5.3.2).
const DefaultPool = "default"

// cliVersionRe is the pattern of Status.renovateVersion (OA:L2754-L2757).
var cliVersionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+`)

// defaultPoolImage returns the CLI version and the digest of the image of
// the pool default (Spec 5.3.2, Spec 7.3.8).
//
// Design choice: plumbline-api does not read the registry; the controller
// checks that the tag of the reference equals the CLI version label
// (Spec 5.3.2 step 3), so the API takes the version from the tag
// (<version> or <version>-full) and the digest from "@". A configuration
// without a pool default uses its first pool.
func defaultPoolImage(pools []config.Pool) (version, digest string) {
	if len(pools) == 0 {
		return "", ""
	}
	p := pools[0]
	for _, q := range pools {
		if q.Name == DefaultPool {
			p = q
			break
		}
	}
	ref := p.Image
	if i := strings.Index(ref, "@"); i >= 0 {
		ref, digest = ref[:i], ref[i+1:]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		version = cliVersionRe.FindString(ref[i+1:])
	}
	return version, digest
}

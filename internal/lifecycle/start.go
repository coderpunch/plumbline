package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/credprovider"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobapi/jobtoken"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
)

// Start implements dispatch.Starter: the steps of Spec 5.1.5 after the
// claim. It reads the active row for the repository name, the
// installation and a cancel request, then launches the job.
//
// The results: StartOK (the job is starting), StartReleasedQuota and
// StartReleasedAPI (the release of Spec 3.3.14 ran), StartFailed (the job
// ended because the create was refused or its objects are not valid, the
// create-failed of Spec 10.4.5), StartEnded (the job ended before a create:
// a mint failure, a cancel, a build step that failed for a GitHub, database
// or file error, a second 409 of Spec 5.1.5, or the row left the state
// claimed).
// The error is queue.ErrNotLeader when the fence failed; the dispatcher
// then stops.
func (c *Controller) Start(ctx context.Context, f queue.Fence, cl *queue.Claimed, pool string) (dispatch.StartResult, error) {
	c.setInflight(cl.JobID, true)
	defer c.setInflight(cl.JobID, false)
	a, err := c.o.Queue.GetActive(ctx, cl.JobID)
	if err != nil {
		// Design choice: the row stays claimed; the resync of adoption maps
		// a claimed row without a Pod (Spec 5.10.6).
		return dispatch.StartEnded, err
	}
	if a == nil || a.State != model.JobClaimed {
		return dispatch.StartEnded, nil
	}
	job, err := c.claimedJob(cl, a, pool, f.Epoch)
	if err != nil {
		c.o.Log.Error("lifecycle: claimed job has no valid run values", "job_id", cl.JobID.String(), "error", err.Error())
		js := newJobState(job, cl.JobID)
		js.state = model.JobClaimed
		_, ferr := c.conclude(ctx, f, js, ending{pod: jobpod.PodFacts{NeverStarted: jobpod.NeverStartedCreateRefused}})
		return dispatch.StartFailed, ferr
	}
	return c.launch(ctx, f, job, a.Cancel)
}

// Launch implements Launcher. The job must carry the epoch of the running
// term.
func (c *Controller) Launch(ctx context.Context, job ClaimedJob) error {
	t := c.currentTerm()
	if t == nil || t.f.Epoch != job.Epoch {
		return queue.ErrNotLeader
	}
	id, err := model.ParseJobID(job.ID)
	if err != nil {
		return err
	}
	if job.SizeClass == "" || job.TimeoutMinutes == 0 {
		if p := c.poolOf(job.Pool); p != nil {
			class, minutes := c.runValues(*p, job.Repository)
			if job.SizeClass == "" {
				job.SizeClass = class
			}
			if job.TimeoutMinutes == 0 {
				job.TimeoutMinutes = minutes
			}
		}
	}
	c.setInflight(id.UUID(), true)
	defer c.setInflight(id.UUID(), false)
	res, err := c.launch(ctx, t.f, job, "")
	if err != nil {
		return err
	}
	switch res {
	case dispatch.StartReleasedQuota:
		return ErrReleasedQuota
	case dispatch.StartReleasedAPI:
		return ErrReleasedAPI
	case dispatch.StartFailed, dispatch.StartEnded:
		return ErrStartFailed
	}
	return nil
}

// claimedJob builds the ClaimedJob of a claim from the claim and the row.
func (c *Controller) claimedJob(cl *queue.Claimed, a *queue.ActiveJob, pool string, epoch int64) (ClaimedJob, error) {
	job := ClaimedJob{
		ID: cl.JobID.String(), Epoch: epoch, Tenant: cl.TenantID, Pool: pool,
		Repository: a.RepoFullName, InstallationID: a.InstallationID, Reason: cl.Reason,
		Attempt: cl.Attempt, CheckedBranches: cl.CheckedBranches, RepoID: cl.RepoID, OrgID: cl.OrgID,
		Priority: cl.Priority, Queue: cl.Queue, LogKey: cl.LogKey,
	}
	p := c.poolOf(pool)
	if p == nil {
		return job, fmt.Errorf("unknown pool %q", pool)
	}
	job.SizeClass, job.TimeoutMinutes = c.runValues(*p, a.RepoFullName)
	return job, nil
}

func (c *Controller) poolOf(name string) *config.Pool {
	for i := range c.o.Config.Pools {
		if c.o.Config.Pools[i].Name == name {
			return &c.o.Config.Pools[i]
		}
	}
	return nil
}

func (c *Controller) tenantOf(id string) (*config.Tenant, int) {
	for i := range c.o.Config.Tenants {
		if c.o.Config.Tenants[i].ID == id {
			return &c.o.Config.Tenants[i], i
		}
	}
	return nil, -1
}

// orgOf returns the organization part of "<org>/<repo>".
func orgOf(repo string) string {
	org, _, _ := strings.Cut(repo, "/")
	return org
}

// launch runs steps 2 to 7 of Spec 5.1.5 for one claimed job.
func (c *Controller) launch(ctx context.Context, f queue.Fence, job ClaimedJob, cancel model.CancelRequestReason) (dispatch.StartResult, error) {
	id, err := model.ParseJobID(job.ID)
	if err != nil {
		return dispatch.StartEnded, err
	}
	js := newJobState(job, id.UUID())
	js.state = model.JobClaimed
	log := c.o.Log.With("job_id", job.ID, "repo", job.Repository, "attempt", job.Attempt)

	// Spec 5.10.1: a cancel request for a claimed row stops the start steps.
	if cancel != "" {
		_, err := c.conclude(ctx, f, js, ending{ctrl: cancelFacts(cancel, "")})
		return dispatch.StartEnded, err
	}
	// Spec 5.10.5: the leader creates a Pod only while its lease is valid
	// with the margin of 5 s.
	if !c.o.LeaseValid(leader.CreateMargin) {
		return c.releaseNotLeader(ctx, f, js, false)
	}
	p := c.poolOf(job.Pool)
	t, tIdx := c.tenantOf(job.Tenant)
	if p == nil || t == nil {
		log.Error("lifecycle: the job has an unknown pool or tenant", "pool", job.Pool, "tenant", job.Tenant)
		_, err := c.conclude(ctx, f, js, ending{pod: jobpod.PodFacts{NeverStarted: jobpod.NeverStartedCreateRefused}})
		return dispatch.StartFailed, err
	}

	// Step 2: the job token, then the preset token (Spec 5.5.2, Spec 5.5.8).
	inst := platform.InstallationRef{ID: job.InstallationID, Account: orgOf(job.Repository)}
	repo := platform.Repository{FullName: job.Repository, Organization: orgOf(job.Repository)}
	tok, err := c.o.Issuer.MintJobToken(ctx, inst, repo, job.ID)
	if err != nil {
		return c.mintFailed(ctx, f, js, log, err)
	}
	c.o.Redact([]byte(tok.Value))
	c.o.Metrics.TokenOperations.WithLabelValues(opMint, resultOK).Inc()
	js.tokens = []platform.JobToken{tok}
	presets := jobconfig.PresetRepositories(*t, job.Repository)
	var preset platform.JobToken
	if len(presets) > 0 {
		preset, err = c.o.Issuer.MintPresetToken(ctx, inst, presets)
		if err != nil {
			// Spec 5.5.8: the controller revokes the job token.
			return c.mintFailed(ctx, f, js, log, err)
		}
		c.o.Redact([]byte(preset.Value))
		c.o.Metrics.TokenOperations.WithLabelValues(opMint, resultOK).Inc()
		js.tokens = append(js.tokens, preset)
	}

	// Step 3: the job API token; the row commits before the Secret (Spec 3.3.6).
	apiToken, hash, err := jobtoken.NewToken()
	if err != nil {
		return c.startInfra(ctx, f, js, log, "job API token", err, dispatch.StartEnded)
	}
	c.o.Redact([]byte(apiToken))
	deadline, err := jobpod.ActiveDeadlineSeconds(job.TimeoutMinutes)
	if err != nil {
		return c.startInfra(ctx, f, js, log, "deadline", err, dispatch.StartEnded)
	}
	// $11 of Spec 3.3.6: maxPending + activeDeadlineSeconds + the grace.
	// Design choice: "the grace" is limits.jobTokenGrace, the grace of the
	// job API token after the Pod end (Spec 5.5.1).
	ttl := c.o.Config.Limits.MaxPending + time.Duration(deadline)*time.Second + c.o.Config.Limits.JobTokenGrace
	if err := c.o.Queue.AddJobToken(ctx, f, queue.JobTokenRow{
		TokenHash: hash, JobID: js.id, Attempt: job.Attempt, RepoID: job.RepoID, TenantID: job.Tenant, TTL: ttl,
	}); err != nil {
		if ctx.Err() != nil {
			return c.releaseNotLeader(ctx, f, js, false) // the start context ended (Spec 3.4.2)
		}
		c.endCredentials(ctx, js)
		// Design choice: after a database error the row stays claimed; the
		// resync of adoption maps it (Spec 5.10.6).
		return dispatch.StartEnded, err
	}
	// Spec 5.10.1: a cancel request that arrived during the mints stops the
	// start steps.
	if stop, res, err := c.startStopped(ctx, f, js, log, false); stop {
		return res, err
	}

	// Step 4: the Valkey user, before the job Secret exists (Spec 6.3).
	kv := c.createKVUser(ctx, js, log)

	// The job configuration (Spec 5.4) and the objects (Spec 5.2).
	files, err := c.buildFiles(ctx, job, t, tIdx, p, tok, preset, presets, apiToken, kv)
	if err != nil {
		return c.startInfra(ctx, f, js, log, "job configuration", err, dispatch.StartEnded)
	}
	c.setHostRuleValues(files.HostRuleValues)
	js.secrets = redactLines(files.Redact)
	// Spec 10.6 rule 5: the job secrets that the controller made are known
	// secrets of the component log. The tenant files are read at each
	// dispatch (Spec 9.3), so a value rotated after the process start
	// reaches the redaction here.
	for _, v := range js.secrets {
		c.o.Redact(v)
	}
	secret, err := jobpod.BuildJobSecretData(job.ID, job.Tenant, job.Pool, files.SecretData())
	if err != nil {
		return c.startInfra(ctx, f, js, log, "job Secret", err, dispatch.StartFailed)
	}
	pod, err := jobpod.BuildJobPod(jobpod.JobPod{
		JobID: job.ID, Tenant: job.Tenant, Pool: job.Pool, Repository: job.Repository,
		Attempt: job.Attempt, Epoch: f.Epoch, Egress: p.Egress, Class: job.SizeClass,
		Size: c.o.Config.Limits.Classes[job.SizeClass], Image: p.Image,
		TimeoutMinutes: job.TimeoutMinutes, TerminationGrace: c.o.Config.Limits.JobTerminationGrace,
	})
	if err != nil {
		return c.startInfra(ctx, f, js, log, "job Pod", err, dispatch.StartFailed)
	}

	// Spec 5.10.5, Spec 3.4.2: a term that ended during the mints and the
	// build (a graceful stop, a step-down) creates no object; the claim is
	// released, so no adoption sees a claimed row without a Pod.
	if !c.o.LeaseValid(leader.CreateMargin) {
		return c.releaseNotLeader(ctx, f, js, false)
	}
	// Step 5: the Secret (Spec 5.2.6: the Secret comes first).
	if err := c.create(ctx, resSecrets, js, func() error {
		_, err := c.o.Kube.CoreV1().Secrets(c.o.Namespace).Create(ctx, secret, metav1.CreateOptions{})
		return err
	}); err != nil {
		return c.createFailed(ctx, f, js, log, resSecrets, err)
	}
	// Spec 6.10 step 2: with rateLimits.github.measurePerJob, the snapshot
	// just before the Pod create. It comes before the lease check, so the
	// time of its call does not eat the lease margin.
	if c.o.Governance != nil {
		js.mu.Lock()
		js.measured = true
		js.mu.Unlock()
		c.o.Governance.BeforePod(ctx, js.id, job.OrgID, job.InstallationID)
	}
	// Spec 5.10.5: check the lease again just before the Pod create.
	if !c.o.LeaseValid(leader.CreateMargin) {
		return c.releaseNotLeader(ctx, f, js, true)
	}
	// Spec 5.10.1: the last read of the cancel request before the Pod.
	if stop, res, err := c.startStopped(ctx, f, js, log, true); stop {
		return res, err
	}
	// Step 6: the Pod with its explicit name.
	var created *corev1.Pod
	if err := c.create(ctx, resPods, js, func() error {
		var err error
		created, err = c.o.Kube.CoreV1().Pods(c.o.Namespace).Create(ctx, pod, metav1.CreateOptions{})
		return err
	}); err != nil {
		if errors.Is(err, errLeaseMargin) || ctx.Err() != nil {
			// As the lease check before the Pod create above. A create whose
			// context ended is no answer of the API server (Spec 3.4.2).
			return c.releaseNotLeader(ctx, f, js, true)
		}
		c.endCredentials(ctx, js) // Spec 5.2: revoke before the delete of the Secret
		if derr := c.deleteSecret(ctx, js.podName); derr != nil {
			log.Warn("lifecycle: delete of the Secret after a failed Pod create failed", "error", derr.Error())
		}
		return c.createFailed(ctx, f, js, log, resPods, err)
	}
	js.createdAt = time.Now()
	js.podUID = created.UID // before the track: onPod reads it (ofAttempt)
	// Step 7: the owner patch. A failure is repaired by adoption (Spec 5.1.5).
	if err := c.patchOwner(ctx, created); err != nil {
		log.Warn("lifecycle: owner patch of the Secret failed; adoption repairs it", "error", err.Error())
	}
	tt := c.track(js)
	if tt == nil {
		// Spec 5.10.5: the term of this start ended during the creates. The
		// Pod and the Secret exist; the adoption of the next term takes the
		// row with them and the tokens from the Secret (Spec 5.10.6).
		log.Warn("lifecycle: the term ended during the start; the next leader adopts the job")
		return dispatch.StartEnded, queue.ErrNotLeader
	}
	// The watch events of the Pod before the track reached no tracked job.
	c.refreshPod(ctx, tt, js, false)
	digest, version := imageParts(p.Image)
	st := queue.Starting{
		JobID: js.id, Attempt: job.Attempt, PodName: js.podName, ImageDigest: digest,
		RenovateVersion: version, TokenExpiresAt: tok.ExpiresAt, SizeClass: model.SizeClass(job.SizeClass),
	}
	if kv != nil {
		st.ValkeyUser = kv.Name // job.valkey_user (Spec 6.3)
	}
	err = c.o.Queue.MarkStarting(ctx, f, st)
	switch {
	case errors.Is(err, queue.ErrNotLeader):
		// The Pod exists; the new leader adopts the claimed row with its Pod.
		return dispatch.StartEnded, err
	case errors.Is(err, queue.ErrStateChanged):
		log.Warn("lifecycle: the job left the state claimed during the start")
	case err != nil:
		// Spec 3.3.6: the row stays claimed; the supervisor writes starting
		// again before the later state changes (see retryStarting).
		log.Warn("lifecycle: the write starting failed; the watch writes it again", "error", err.Error())
		js.mu.Lock()
		js.pendingStarting = &st
		js.mu.Unlock()
		js.poke()
		return dispatch.StartOK, nil
	}
	js.mu.Lock()
	if js.state == model.JobClaimed {
		js.state = model.JobStarting
	}
	js.mu.Unlock()
	js.poke()
	return dispatch.StartOK, nil
}

// retryStarting writes starting again after a failed write in launch
// (Spec 3.3.6: claimed -> starting before running and finishing). An
// answer ErrStateChanged can mean that the first write committed before
// its answer was lost: a read of the row then gives the state. It returns
// nil when nothing is pending or the state is known now.
func (c *Controller) retryStarting(ctx context.Context, f queue.Fence, js *jobState) error {
	js.mu.Lock()
	st := js.pendingStarting
	js.mu.Unlock()
	if st == nil {
		return nil
	}
	err := c.o.Queue.MarkStarting(ctx, f, *st)
	state := model.JobStarting
	switch {
	case errors.Is(err, queue.ErrStateChanged):
		a, gerr := c.o.Queue.GetActive(ctx, js.id)
		switch {
		case gerr != nil:
			err = gerr
		case a == nil:
			// Another step ended the row; nothing is left to write.
			state, err = model.JobClaimed, nil
		case a.State == model.JobClaimed:
			// Design choice: the row is claimed again although the write
			// answered "state changed"; try again at the next tick.
		default:
			state, err = a.State, nil
		}
	}
	if err != nil {
		if !errors.Is(err, queue.ErrNotLeader) {
			c.o.Log.Warn("lifecycle: the write starting failed again", "job_id", js.job.ID, "error", err.Error())
		}
		return err
	}
	js.mu.Lock()
	js.pendingStarting = nil
	if js.state == model.JobClaimed {
		js.state = state
	}
	js.mu.Unlock()
	return nil
}

// errLeaseMargin: the lease margin of Spec 5.10.5 ended during the wait of
// create before the second Pod create.
var errLeaseMargin = errors.New("lifecycle: the lease margin ended before the Pod create")

// create runs one create. An answer 409 means that an old object of the job
// exists: the controller deletes the old Pod and Secret, waits, and tries
// one more time; a second 409 is an error (Spec 5.1.5, Spec 5.10.2).
func (c *Controller) create(ctx context.Context, resource string, js *jobState, do func() error) error {
	err := do()
	c.observe(verbCreate, resource, err, false)
	if err == nil || classifyCreate(ctx, err, dispatch.IsQuotaRefusal, dispatch.IsAPIUnavailable) != createConflict {
		return err
	}
	c.o.Log.Warn("lifecycle: an old object of the job exists; delete and wait", "job_id", js.job.ID, "resource", resource)
	js.mu.Lock()
	js.conflict = true // a retry of the row waits until the old objects are gone (Spec 5.10.2)
	js.mu.Unlock()
	// The deletes of the old objects are direct calls, not deleteObjects:
	// they are not a delete of the Pod of this attempt, so a later delete of
	// the new Pod by another client stays rule 5 (Spec 5.9.3).
	if resource == resPods {
		// The Secret of this attempt exists already; only the old Pod goes.
		if err := c.deletePod(ctx, js.podName, nil); err != nil {
			return err
		}
	} else if err := errors.Join(c.deletePod(ctx, js.podName, nil), c.deleteSecret(ctx, js.podName)); err != nil {
		return err
	}
	if !c.waitGone(ctx, js, true, resource == resSecrets, c.t.DeleteWait, nil) {
		return fmt.Errorf("lifecycle: the old objects of the job are still there: %w", err)
	}
	// Spec 5.10.5: the delete and the wait can take up to DeleteWait, so the
	// lease is checked again just before the second Pod create.
	if resource == resPods && !c.o.LeaseValid(leader.CreateMargin) {
		return errLeaseMargin
	}
	err = do()
	c.observe(verbCreate, resource, err, false)
	return err
}

// createFailed handles a failed create of step 5 or 6 (Spec 5.1.5).
func (c *Controller) createFailed(ctx context.Context, f queue.Fence, js *jobState, log logger, resource string, err error) (dispatch.StartResult, error) {
	if ctx.Err() != nil {
		// The start context ended during the create (Spec 3.4.2): no answer
		// of the API server, so no release for the gates and no outcome.
		return c.releaseNotLeader(ctx, f, js, resource == resSecrets)
	}
	switch kind := classifyCreate(ctx, err, dispatch.IsQuotaRefusal, dispatch.IsAPIUnavailable); kind {
	case createQuota, createAPI:
		// Spec 5.1.5 failure table, steps 5 and 6: revoke the token, delete
		// the Secret, release the claim. After a failed Pod create the
		// caller deleted the Secret already. After a failed Secret create,
		// the API server can have stored the Secret although the answer was
		// a timeout or a cut connection, so it is deleted here. A failed
		// delete does not stop the release: the orphan sweep of the resync
		// deletes a Secret without a Pod (Spec 5.10.6).
		c.endCredentials(ctx, js)
		if resource == resSecrets {
			if derr := c.deleteSecret(ctx, js.podName); derr != nil {
				log.Warn("lifecycle: delete of the Secret after a failed Secret create failed", "error", derr.Error())
			}
		}
		follow, rerr := c.o.Queue.Release(ctx, f, js.id, kind == createQuota)
		if rerr != nil {
			return c.releaseCancelled(ctx, f, js, rerr)
		}
		res := dispatch.StartReleasedAPI
		if kind == createQuota {
			res = dispatch.StartReleasedQuota
			log.Info("lifecycle: the ResourceQuota refused the create; released", "resource", resource)
		} else {
			log.Warn("lifecycle: the API server did not answer the create; released", "resource", resource, "error", err.Error())
		}
		return res, c.releasedFollowUp(ctx, f, js, log, follow)
	case createConflict:
		// Spec 5.1.5: "A second 409 gives infra-failure." The old objects of
		// the job are still there after the delete and the wait. This is
		// no admission denial and no object that is not valid, so it is no
		// create-failed of Spec 10.4.5 (alert PlumblineJobPodCreateDenied):
		// Start reports StartEnded. Rule 4 keeps the retry.
		log.Warn("lifecycle: the old objects of the job are still there after the delete and the wait; infra-failure",
			"resource", resource, "error", err.Error())
		e := ending{pod: jobpod.PodFacts{NeverStarted: jobpod.NeverStartedCreateRefused}, message: err.Error()}
		if c.concludeInTerm(f, js, e) {
			return dispatch.StartEnded, nil
		}
		_, ferr := c.conclude(ctx, f, js, e)
		return dispatch.StartEnded, ferr
	}
	// An admission denial or an object that is not valid: a Plumbline bug
	// (alert PlumblineJobPodCreateDenied through plumbline_dispatch_total).
	log.Error("lifecycle: the API server refused the create", "resource", resource, "error", err.Error())
	_, ferr := c.conclude(ctx, f, js, ending{
		pod: jobpod.PodFacts{NeverStarted: jobpod.NeverStartedCreateRefused}, message: err.Error(),
	})
	return dispatch.StartFailed, ferr
}

// concludeInTerm runs conclude in a goroutine of the running term, for a
// claimed row whose create met an old object (Spec 5.10.2: "A retry of such
// a row uses the same delete and wait. The row stays claimed during the
// wait."). The hold cleanup has no time limit, so it must not block the
// dispatcher. The job is tracked during the wait, so the adoption leaves it
// alone. It reports false when no term of the job's epoch runs; the caller
// then concludes itself.
func (c *Controller) concludeInTerm(f queue.Fence, js *jobState, e ending) bool {
	js.mu.Lock()
	js.ending = true
	js.mu.Unlock()
	// The check of the term and the t.wg.Go are one section under c.mu, so
	// the Add never comes after the Wait of the term end.
	t := c.trackWith(js, func(t *term) {
		_, err := c.conclude(t.ctx, f, js, e)
		t.fail(err)
	})
	if t == nil {
		js.mu.Lock()
		js.ending = false
		js.mu.Unlock()
		return false
	}
	return true
}

// releasedFollowUp handles the answer of a release that ran case B
// (Spec 3.3.14, Spec 4.9.6): with a follow-up entry, the release finalized
// the job with infra-failure and wrote its history row. The job is then a
// finished job, so it counts as conclude counts one (plumbline_jobs_total
// and plumbline_repo_infra_failure_repeats_total, Spec 10.4.5), and the
// rule "always after the job end" runs. follow nil (case A, the row is
// pending again) does nothing. The error is queue.ErrNotLeader when the
// fence of the scheduler write failed.
func (c *Controller) releasedFollowUp(ctx context.Context, f queue.Fence, js *jobState, log logger, follow *uuid.UUID) error {
	if follow == nil {
		return nil
	}
	log.Info("lifecycle: the release merged the job into the follow-up entry; outcome infra-failure", "followUp", follow.String())
	// The history row of the release is the newest row of the repository,
	// so the infra-failures in a row before this job are one less.
	infra, err := c.o.Facts.InfraInARow(ctx, js.job.RepoID)
	if err != nil {
		log.Warn("lifecycle: read of the infra-failures in a row failed", "error", err.Error())
	}
	infra = max(infra-1, 0)
	o := model.OutcomeInfraFailure
	c.count(js, Classification{Outcome: o, EESummary: string(o.Termination()), ErrName: o.ErrName()}, infra, true)
	if c.o.Scheduler != nil {
		if _, err := c.o.Scheduler.AfterJobEnd(ctx, f, js.job.RepoID, time.Time{}); err != nil {
			log.Warn("lifecycle: the rule always after the job end failed", "error", err.Error())
			if errors.Is(err, queue.ErrNotLeader) {
				return err
			}
		}
	}
	c.wakeDispatcher()
	return nil
}

type logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

// mintFailed: rule 3 of Spec 5.9.3, outcome access-token-error with one
// retry after 60 s (Spec 5.10.2). The tokens minted so far are revoked. A
// token that failed a check of Spec 5.5.2 and whose revoke in the adapter
// failed comes in the error (MintedToken, github.TokenCheckError); it is
// revoked with the others, with the back-off of Spec 5.5.3.
func (c *Controller) mintFailed(ctx context.Context, f queue.Fence, js *jobState, log logger, err error) (dispatch.StartResult, error) {
	var checked interface{ MintedToken() platform.JobToken }
	if errors.As(err, &checked) {
		if t := checked.MintedToken(); t.Value != "" {
			c.o.Redact([]byte(t.Value))
			js.tokens = append(js.tokens, t)
		}
	}
	if ctx.Err() != nil {
		// The start context ended during the mint (Spec 3.4.2): no failure of
		// GitHub, so no mint error count and no outcome access-token-error.
		return c.releaseNotLeader(ctx, f, js, false)
	}
	c.o.Metrics.TokenOperations.WithLabelValues(opMint, resultError).Inc()
	log.Error("lifecycle: the token mint failed", "error", err.Error())
	_, ferr := c.conclude(ctx, f, js, ending{ctrl: jobpod.ControllerFacts{MintFailed: true}})
	return dispatch.StartEnded, ferr
}

// startInfra ends a claimed job whose start failed before the creates with
// infra-failure (rule 4). res is StartFailed only when an object of the job
// is not valid (the create-failed of Spec 10.4.5, a Plumbline bug); a step
// that failed for another cause (a GitHub or database error, an unreadable
// file) is StartEnded, with no dispatch count and no gate effect.
func (c *Controller) startInfra(ctx context.Context, f queue.Fence, js *jobState, log logger, what string, err error,
	res dispatch.StartResult) (dispatch.StartResult, error) {
	if ctx.Err() != nil {
		// The start context ended during the step (Spec 3.4.2): no build
		// failure.
		return c.releaseNotLeader(ctx, f, js, false)
	}
	log.Error("lifecycle: the start failed", "step", what, "error", err.Error())
	_, ferr := c.conclude(ctx, f, js, ending{pod: jobpod.PodFacts{NeverStarted: jobpod.NeverStartedCreateRefused}})
	return res, ferr
}

// startStopped reads the row again during the start steps (Spec 5.10.1:
// "A cancel request for a claimed row stops the start steps"). stop is true
// when the start must end: a cancel request (outcome cancelled) or a row
// that is no longer claimed. The tokens are revoked before the delete of
// the Secret (Spec 5.2); secret tells whether the Secret was created.
//
// Design choice: a failed read does not stop the start; the cancel scan
// after the track covers a cancel that this read missed.
func (c *Controller) startStopped(ctx context.Context, f queue.Fence, js *jobState, log logger, secret bool) (stop bool, res dispatch.StartResult, err error) {
	a, err := c.o.Queue.GetActive(ctx, js.id)
	if err != nil {
		log.Warn("lifecycle: read of the cancel request during the start failed; the cancel scan covers it", "error", err.Error())
		return false, dispatch.StartOK, nil
	}
	if a != nil && a.State == model.JobClaimed && a.Cancel == "" {
		return false, dispatch.StartOK, nil
	}
	if a == nil || a.State != model.JobClaimed {
		log.Warn("lifecycle: the job left the state claimed during the start")
		c.endCredentials(ctx, js)
		if secret {
			if derr := c.deleteSecret(ctx, js.podName); derr != nil {
				log.Warn("lifecycle: delete of the Secret failed", "error", derr.Error())
			}
		}
		return true, dispatch.StartEnded, nil
	}
	log.Info("lifecycle: a cancel request stops the start steps")
	// conclude revokes, then deletes the Secret (Spec 5.1.5 steps 12 and 14).
	_, err = c.conclude(ctx, f, js, ending{ctrl: cancelFacts(a.Cancel, "")})
	return true, dispatch.StartEnded, err
}

// releaseNotLeader: the lease is about to end, or the context of the start
// ended (the term ended: a graceful stop, a step-down, Spec 3.4.2). The
// controller revokes the tokens, deletes the Secret when secret is true
// (Spec 5.2: revoke first), releases the claim (Spec 3.3.14) and reports the
// fence error, so the dispatch stops. The row is then pending again with
// its attempts unchanged, not a claimed row that the next adoption ends
// with infra-failure (Spec 5.10.6). After the end of ctx these steps run on
// cleanupContext. A failed release leaves the row claimed for that
// adoption.
func (c *Controller) releaseNotLeader(ctx context.Context, f queue.Fence, js *jobState, secret bool) (dispatch.StartResult, error) {
	ctx, cancel := cleanupContext(ctx)
	defer cancel()
	c.endCredentials(ctx, js)
	if secret {
		if err := c.deleteSecret(ctx, js.podName); err != nil {
			c.o.Log.Warn("lifecycle: delete of the Secret at the lease end failed; the resync deletes it",
				"job_id", js.job.ID, "error", err.Error())
		}
	}
	follow, err := c.o.Queue.Release(ctx, f, js.id, false)
	if _, ok := queue.CancelRequestOf(err); ok {
		_, err = c.releaseCancelled(ctx, f, js, err)
	} else if err == nil {
		err = c.releasedFollowUp(ctx, f, js, c.o.Log.With("job_id", js.job.ID), follow)
	}
	if err != nil && !errors.Is(err, queue.ErrNotLeader) {
		c.o.Log.Warn("lifecycle: release at the lease end failed", "job_id", js.job.ID, "error", err.Error())
	}
	return dispatch.StartEnded, queue.ErrNotLeader
}

// startCleanupTimeout bounds the last steps of a start whose context ended:
// the delete of the Secret and the release (cleanupContext).
//
// Design choice: queue.WriteTimeout (10 s). The dispatcher runs a start on
// a context that the term end does not cancel at once (dispatch.StartGrace,
// Spec 3.4.2); a start that still runs after that grace ends as at the lease
// end, and its last writes get this time. The fence still guards them.
const startCleanupTimeout = queue.WriteTimeout

// cleanupContext returns ctx while it is live; after its end, a context
// without its cancel, bounded by startCleanupTimeout.
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx.Err() == nil {
		return ctx, func() {}
	}
	return context.WithTimeout(context.WithoutCancel(ctx), startCleanupTimeout)
}

// releaseCancelled handles an error of a release. A release of a job with a
// cancel request changes nothing (queue.ErrCancelRequested): the job ends
// with cancelled, rule 1 or 2 of Spec 5.9.3, and no retry (Spec 3.3.9,
// Spec 5.10.1: "A cancel request for a claimed row ends the job with
// cancelled before the Pod create"). Any other error is returned.
func (c *Controller) releaseCancelled(ctx context.Context, f queue.Fence, js *jobState, err error) (dispatch.StartResult, error) {
	req, ok := queue.CancelRequestOf(err)
	if !ok {
		return dispatch.StartFailed, err
	}
	_, ferr := c.conclude(ctx, f, js, ending{ctrl: cancelFacts(req, "")})
	return dispatch.StartEnded, ferr
}

// buildFiles makes the keys of the job Secret (Spec 5.2.5, Spec 5.4). The
// tenant files and the CA file are read at each dispatch (Spec 5.5.1,
// ADR-027).
func (c *Controller) buildFiles(ctx context.Context, job ClaimedJob, t *config.Tenant, tIdx int, p *config.Pool,
	tok, preset platform.JobToken, presets []string, apiToken string, kv *jobconfig.KVUser) (*jobconfig.Files, error) {
	ts, problems := config.ReadTenantSecrets(*t, fmt.Sprintf("tenants[%d]", tIdx), c.o.ReadFile)
	if err := config.Err(problems); err != nil {
		return nil, err
	}
	rules, err := c.o.Credentials.HostRules(ctx, credprovider.Request{
		Tenant: *t, RuleFiles: c.o.Builder.CredentialSetFiles(job.Repository), Repository: job.Repository,
	})
	if err != nil {
		return nil, err
	}
	ca, err := c.o.ReadFile(string(c.o.Config.Server.InternalCAFile))
	if err != nil {
		return nil, fmt.Errorf("server.internalCaFile: %w", err)
	}
	bot, err := c.botFor(ctx)
	if err != nil {
		return nil, fmt.Errorf("bot account: %w", err)
	}
	repo := platform.Repository{FullName: job.Repository, Organization: orgOf(job.Repository)}
	sel, err := c.o.Facts.RepositorySelection(ctx, job.OrgID)
	if err != nil {
		return nil, err
	}
	j := jobconfig.Job{
		ID: model.JobID(job.ID), Tenant: job.Tenant, Pool: p.Name, SizeClass: model.SizeClass(job.SizeClass),
		Repository: job.Repository, Reason: model.Reason(job.Reason), CheckedBranches: job.CheckedBranches,
		RepositorySelection: sel, InstallationJobs: c.installationJobs(job.InstallationID),
		Platform: c.o.Issuer.JobPlatformConfig(repo, bot, tok), JobToken: tok.Value,
		JobAPIToken: apiToken, CA: ca, Credentials: jobconfig.TenantCredentials(ts, rules), KV: kv,
	}
	if preset.Value != "" {
		j.PresetToken, j.PresetRepositories = preset.Value, presets
	}
	return c.o.Builder.Build(j)
}

// setHostRuleValues sets plumbline_host_rule_value{host,option} to the
// computed host-rule values of the config.json of a job (Spec 6.7, Spec
// 10.4.5), after each build of a job Secret. A configuration check Pod
// does not set it. The metrics map matchHost to its host name and an
// unknown host to "other" (design choice: M2 Q-52).
func (c *Controller) setHostRuleValues(vals []jobconfig.HostRuleValue) {
	for _, v := range vals {
		c.o.Metrics.SetHostRuleValue(v.Host, v.Option, v.Value)
	}
}

// redactLines splits the key redact into the exact values of the stdout
// redaction (Spec 5.11.1).
func redactLines(b []byte) [][]byte {
	var out [][]byte
	for _, l := range bytes.Split(b, []byte("\n")) {
		if len(l) > 0 {
			out = append(out, append([]byte(nil), l...))
		}
	}
	return out
}

// imageParts returns the digest and the CLI version of a pool image
// "ghcr.io/coderpunch/plumbline-job:<version>[-full]@sha256:<hex>".
//
// Design choice: the CLI version is the tag without "-full": the image
// check of Spec 5.3.2 makes the tag equal to the label
// plumbline.h3x.cat/renovate-version.
func imageParts(image string) (digest, version string) {
	ref, digest, _ := strings.Cut(image, "@")
	if i := strings.LastIndex(ref, ":"); i >= 0 && !strings.Contains(ref[i:], "/") {
		version = strings.TrimSuffix(ref[i+1:], "-full")
	}
	return digest, version
}

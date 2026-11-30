package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
// or file error, or the row left the state claimed).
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
		c.o.Log.Error("lifecycle: claimed job has no valid run values", "job", cl.JobID.String(), "error", err.Error())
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
	log := c.o.Log.With("job", job.ID, "repository", job.Repository, "attempt", job.Attempt)

	// Spec 5.10.1: a cancel request for a claimed row stops the start steps.
	if cancel != "" {
		_, err := c.conclude(ctx, f, js, ending{ctrl: cancelFacts(cancel, "")})
		return dispatch.StartEnded, err
	}
	// Spec 5.10.5: the leader creates a Pod only while its lease is valid
	// with the margin of 5 s.
	if !c.o.LeaseValid(leader.CreateMargin) {
		return c.releaseNotLeader(ctx, f, js)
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
		c.revokeTokens(ctx, js)
		// Design choice: after a database error the row stays claimed; the
		// resync of adoption maps it (Spec 5.10.6).
		return dispatch.StartEnded, err
	}
	// Spec 5.10.1: a cancel request that arrived during the mints stops the
	// start steps.
	if stop, res, err := c.startStopped(ctx, f, js, log, false); stop {
		return res, err
	}

	// The job configuration (Spec 5.4) and the objects (Spec 5.2).
	files, err := c.buildFiles(ctx, job, t, tIdx, p, tok, preset, presets, apiToken)
	if err != nil {
		return c.startInfra(ctx, f, js, log, "job configuration", err, dispatch.StartEnded)
	}
	js.secrets = redactLines(files.Redact)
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

	// Step 5: the Secret (Spec 5.2.6: the Secret comes first).
	if err := c.create(ctx, resSecrets, js, func() error {
		_, err := c.o.Kube.CoreV1().Secrets(c.o.Namespace).Create(ctx, secret, metav1.CreateOptions{})
		return err
	}); err != nil {
		return c.createFailed(ctx, f, js, log, resSecrets, err)
	}
	// Spec 5.10.5: check the lease again just before the Pod create.
	if !c.o.LeaseValid(leader.CreateMargin) {
		c.revokeTokens(ctx, js) // Spec 5.2: revoke before the delete of the Secret
		_ = c.deleteSecret(ctx, js.podName)
		return c.releaseNotLeader(ctx, f, js)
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
		c.revokeTokens(ctx, js) // Spec 5.2: revoke before the delete of the Secret
		if derr := c.deleteSecret(ctx, js.podName); derr != nil {
			log.Warn("lifecycle: delete of the Secret after a failed Pod create failed", "error", derr.Error())
		}
		return c.createFailed(ctx, f, js, log, resPods, err)
	}
	js.createdAt = time.Now()
	// Step 7: the owner patch. A failure is repaired by adoption (Spec 5.1.5).
	if err := c.patchOwner(ctx, created); err != nil {
		log.Warn("lifecycle: owner patch of the Secret failed; adoption repairs it", "error", err.Error())
	}
	c.track(js)
	digest, version := imageParts(p.Image)
	st := queue.Starting{
		JobID: js.id, Attempt: job.Attempt, PodName: js.podName, ImageDigest: digest,
		RenovateVersion: version, TokenExpiresAt: tok.ExpiresAt, SizeClass: model.SizeClass(job.SizeClass),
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
			c.o.Log.Warn("lifecycle: the write starting failed again", "job", js.job.ID, "error", err.Error())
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

// create runs one create. An answer 409 means that an old object of the job
// exists: the controller deletes the old Pod and Secret, waits, and tries
// one more time; a second 409 is an error (Spec 5.1.5, Spec 5.10.2).
func (c *Controller) create(ctx context.Context, resource string, js *jobState, do func() error) error {
	err := do()
	c.observe(verbCreate, resource, err, false)
	if err == nil || classifyCreate(err, dispatch.IsQuotaRefusal, dispatch.IsAPIUnavailable) != createConflict {
		return err
	}
	c.o.Log.Warn("lifecycle: an old object of the job exists; delete and wait", "job", js.job.ID, "resource", resource)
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
	err = do()
	c.observe(verbCreate, resource, err, false)
	return err
}

// createFailed handles a failed create of step 5 or 6 (Spec 5.1.5).
func (c *Controller) createFailed(ctx context.Context, f queue.Fence, js *jobState, log logger, resource string, err error) (dispatch.StartResult, error) {
	switch classifyCreate(err, dispatch.IsQuotaRefusal, dispatch.IsAPIUnavailable) {
	case createQuota:
		c.revokeTokens(ctx, js)
		if _, rerr := c.o.Queue.Release(ctx, f, js.id, true); rerr != nil {
			return c.releaseCancelled(ctx, f, js, rerr)
		}
		log.Info("lifecycle: the ResourceQuota refused the create; released", "resource", resource)
		return dispatch.StartReleasedQuota, nil
	case createAPI:
		c.revokeTokens(ctx, js)
		if _, rerr := c.o.Queue.Release(ctx, f, js.id, false); rerr != nil {
			return c.releaseCancelled(ctx, f, js, rerr)
		}
		log.Warn("lifecycle: the API server did not answer the create; released", "resource", resource, "error", err.Error())
		return dispatch.StartReleasedAPI, nil
	}
	// An admission denial or an object that is not valid: a Plumbline bug
	// (alert PlumblineJobPodCreateDenied through plumbline_dispatch_total).
	log.Error("lifecycle: the API server refused the create", "resource", resource, "error", err.Error())
	_, ferr := c.conclude(ctx, f, js, ending{
		pod: jobpod.PodFacts{NeverStarted: jobpod.NeverStartedCreateRefused}, message: err.Error(),
	})
	return dispatch.StartFailed, ferr
}

type logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

// mintFailed: rule 3 of Spec 5.9.3, outcome access-token-error with one
// retry after 60 s (Spec 5.10.2). The tokens minted so far are revoked.
func (c *Controller) mintFailed(ctx context.Context, f queue.Fence, js *jobState, log logger, err error) (dispatch.StartResult, error) {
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
		c.revokeTokens(ctx, js)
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

// releaseNotLeader: the lease is about to end. The controller releases the
// claim (Spec 3.3.14) and reports the fence error, so the dispatch stops.
func (c *Controller) releaseNotLeader(ctx context.Context, f queue.Fence, js *jobState) (dispatch.StartResult, error) {
	c.revokeTokens(ctx, js)
	_, err := c.o.Queue.Release(ctx, f, js.id, false)
	if _, ok := queue.CancelRequestOf(err); ok {
		_, err = c.releaseCancelled(ctx, f, js, err)
	}
	if err != nil && !errors.Is(err, queue.ErrNotLeader) {
		c.o.Log.Warn("lifecycle: release at the lease end failed", "job", js.job.ID, "error", err.Error())
	}
	return dispatch.StartEnded, queue.ErrNotLeader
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
	tok, preset platform.JobToken, presets []string, apiToken string) (*jobconfig.Files, error) {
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
		JobAPIToken: apiToken, CA: ca, Credentials: jobconfig.TenantCredentials(ts, rules),
	}
	if preset.Value != "" {
		j.PresetToken, j.PresetRepositories = preset.Value, presets
	}
	return c.o.Builder.Build(j)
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

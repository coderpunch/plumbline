package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// ending is the input of the end of one attempt.
type ending struct {
	pod     jobpod.PodFacts
	ctrl    jobpod.ControllerFacts
	reason  string // the Kubernetes reason: job.pod_reason and job_history.k8s_reason
	message string // trusted Kubernetes text for JobSummary.err.message (Spec 5.9.5)
	// waitIngest: the container ended, so the controller waits for the
	// ingest (Spec 5.1.5 step 13).
	waitIngest bool
	// noWait: the Pod counts as gone without a wait (a Pod on a lost node
	// after the force delete, Spec 5.10.2).
	noWait bool
}

// cancelFacts are the controller facts of a cancel: rule 1 for a request of
// a user, rule 2 for a system stop (Spec 5.9.3).
func cancelFacts(req model.CancelRequestReason, why CancelReason) jobpod.ControllerFacts {
	return jobpod.ControllerFacts{
		CancelledByUser:   req == model.CancelRequestUser || (req == "" && why == CancelByUser),
		CancelledBySystem: req.System() || (req == "" && why == CancelSystem),
	}
}

func intPtr(v *int32) *int {
	if v == nil {
		return nil
	}
	i := int(*v)
	return &i
}

// markFinishing writes "Pod ended" for a starting or running row
// (Spec 3.3.6). The job API token then lives limits.jobTokenGrace more.
func (c *Controller) markFinishing(ctx context.Context, f queue.Fence, js *jobState, exit *int, reason string) error {
	// A row whose write starting failed in launch gets it first, so the
	// finishing write (and the cut of job_token.expires_at) reaches it.
	if err := c.retryStarting(ctx, f, js); err != nil {
		return err
	}
	js.mu.Lock()
	st := js.state
	js.mu.Unlock()
	if st != model.JobStarting && st != model.JobRunning {
		return nil
	}
	err := c.o.Queue.MarkFinishing(ctx, f, js.id, exit, reason, c.o.Config.Limits.JobTokenGrace)
	if err != nil && !errors.Is(err, queue.ErrStateChanged) {
		return err
	}
	js.mu.Lock()
	js.state = model.JobFinishing
	js.mu.Unlock()
	return nil
}

// conclude ends one attempt: the revoke, the finishing write, the ingest
// wait, the status map, the delete of the Pod and the Secret, and the
// history row or the retry (Spec 5.1.5 steps 11 to 14, Spec 5.10.2). It
// returns queue.ErrNotLeader if the fence failed.
func (c *Controller) conclude(ctx context.Context, f queue.Fence, js *jobState, e ending) (Classification, error) {
	defer c.untrack(js)
	log := c.o.Log.With("job_id", js.job.ID, "repo", js.job.Repository, "attempt", js.job.Attempt)
	// Step 12: revoke and delete the Valkey user before the delete of the
	// Pod and the Secret. Spec 5.5.3: "Revoke at the container end". The
	// revoke comes before the database writes, so a write that fails (Spec
	// 4.9.6: PostgreSQL down) does not keep the tokens of an ended attempt
	// valid until a later adoption, which needs the database too.
	// takeTokens and takeKVUser make a second call (after stopJob) a no-op.
	c.endCredentials(ctx, js)
	c.podEnded(ctx, js)
	if err := c.markFinishing(ctx, f, js, intPtr(e.pod.ExitCode), e.reason); err != nil {
		// The Pod and the Secret stay; the adoption of the resync repairs
		// the row (Spec 3.3.7, Spec 5.10.6).
		return Classification{}, err
	}
	// The log stream of a Pod on a lost node does not end; no wait for it.
	c.drainCapture(js, !e.noWait && !e.pod.NodeLost)

	// Step 13: the ingest wait, then the status map.
	forClassify, row := c.waitResult(ctx, js, e.waitIngest)
	if bad := checkResult(row); len(bad) > 0 { // forClassify is row or nil
		log.Warn("lifecycle: job_result has values outside their range; they are not used", "columns", bad)
	}
	a, err := c.o.Queue.GetActive(ctx, js.id)
	if err != nil {
		return Classification{}, err
	}
	if a == nil {
		log.Warn("lifecycle: the job is no longer active; another step ended it")
		return Classification{}, queue.ErrStateChanged
	}
	if a.Attempt != js.job.Attempt {
		// Spec 5.10.5: only the objects of the current attempt are handled.
		// The row is at another attempt (this state is stale), so the Pod
		// and the Secret of that name and the row belong to it.
		log.Warn("lifecycle: the job is at another attempt; this end changes nothing", "row_attempt", a.Attempt)
		return Classification{}, queue.ErrStateChanged
	}
	cf := cancelFacts(a.Cancel, "")
	e.ctrl.CancelledByUser = e.ctrl.CancelledByUser || cf.CancelledByUser
	e.ctrl.CancelledBySystem = e.ctrl.CancelledBySystem || cf.CancelledBySystem
	infra, err := c.o.Facts.InfraInARow(ctx, js.job.RepoID)
	if err != nil {
		log.Warn("lifecycle: read of the infra-failures in a row failed", "error", err.Error())
	}
	e.ctrl.InfraInARow = infra
	var res *jobpod.JobResult
	if forClassify != nil {
		res = &jobpod.JobResult{
			FinishedLine: forClassify.CLIResult != "", CLIStatus: forClassify.CLIStatus,
			CLIResult: forClassify.CLIResult, ReportPresent: forClassify.ReportPresent,
		}
	}
	rule, cl := jobpod.ClassifyRule(e.pod, res, e.ctrl)
	retry := cl.Retry && js.job.Attempt <= cl.Outcome.Retries()
	log.Info("lifecycle: attempt ended", "rule", rule, "outcome", string(cl.Outcome), "retry", retry)
	if rule == jobpod.RuleWrapperInputRefused {
		// Spec 5.9.3 rule 10 (D-3): the alert PlumblineWrapperInputRefused
		// reads the counter.
		c.o.Metrics.WrapperInputRefused.WithLabelValues(js.job.Pool).Inc()
		log.Error("lifecycle: the wrapper refused the job input (exit code 80); this is a Plumbline bug")
	}

	// Step 14: delete the Pod and the Secret. A retry waits until both are
	// gone, because the next attempt uses the same names (ADR-026).
	if err := c.deleteObjects(ctx, js, nil); err != nil {
		log.Warn("lifecycle: delete of the job objects failed", "error", err.Error())
	}
	if retry && !e.noWait && c.podMayExist(js) {
		if !c.holdUntilGone(ctx, js, log) {
			return cl, ctx.Err()
		}
	}

	final := func(cl Classification) queue.Final {
		fin := queue.Final{
			JobID: js.id, Outcome: cl.Outcome, Termination: model.Termination(cl.EESummary), ErrName: cl.ErrName,
			RepoStatus: model.RepoStatus(cl.RepoStatus), ExitCode: intPtr(e.pod.ExitCode), K8sReason: e.reason,
			Flags: cl.Flags,
		}
		if cl.Outcome != model.OutcomeSuccess {
			fin.ErrMessage = trustedMessage(e.message)
		}
		if row != nil {
			fin.DurationMS, fin.PeakDisk = row.DurationMS, row.DiskUsedBytes
		}
		return fin
	}
	if c.o.Governance != nil {
		// Spec 6.7 "Secondary limits": the hold for rate-limit-exceeded is
		// committed before the write that frees the slot of the job, so no
		// dispatch pass can claim the next entry of the organization before
		// the hold (Spec 3.3.7: a pass can run at any time). The CLI result
		// comes from the newest job_result row read, also after an ingest
		// timeout.
		cli := ""
		if row != nil {
			cli = row.CLIResult
		}
		c.o.Governance.SecondaryHold(ctx, js.id, js.job.OrgID, cli)
	}
	finalized := true
	if retry {
		delay := time.Duration(0)
		if cl.Outcome == model.OutcomeAccessTokenError {
			delay = c.t.AccessTokenRetry
		}
		follow, err := c.o.Queue.Retry(ctx, f, queue.RetryRequest{
			Final: final(cl), RepoID: js.job.RepoID, Attempt: js.job.Attempt, Delay: delay,
			Priority: js.job.Priority, Reason: js.job.Reason, CheckedBranches: js.job.CheckedBranches,
		})
		if req, ok := queue.CancelRequestOf(err); ok {
			// Spec 3.3.9, Spec 5.10.1: a cancel request came during the end
			// steps. The job ends with cancelled (rule 1 or 2) and gets no
			// retry; the revoke and the deletes above stay.
			cf := cancelFacts(req, "")
			e.ctrl.CancelledByUser = e.ctrl.CancelledByUser || cf.CancelledByUser
			e.ctrl.CancelledBySystem = e.ctrl.CancelledBySystem || cf.CancelledBySystem
			rule, cl = jobpod.ClassifyRule(e.pod, res, e.ctrl)
			log.Info("lifecycle: a cancel request came before the retry; no retry", "rule", rule, "outcome", string(cl.Outcome))
			retry = false
		} else if err != nil {
			return cl, c.writeFailed(log, "retry", err)
		} else {
			finalized = follow != nil
			if !finalized {
				c.o.Metrics.JobRetries.WithLabelValues(js.job.Pool, string(cl.Outcome)).Inc()
			}
		}
	}
	if !retry {
		if err := c.o.Queue.Finalize(ctx, f, final(cl)); err != nil {
			return cl, c.writeFailed(log, "finalize", err)
		}
	}
	c.count(js, cl, infra, finalized)
	if c.o.Governance != nil {
		// Spec 6.7: the refresh of the snapshot after each job end. AfterJob
		// does not wait (design choice: M2 Q-59).
		c.o.Governance.AfterJob(js.id, js.job.OrgID, js.job.InstallationID)
	}
	if finalized && c.o.Scheduler != nil {
		js.mu.Lock()
		started := js.startedAt
		js.mu.Unlock()
		if _, err := c.o.Scheduler.AfterJobEnd(ctx, f, js.job.RepoID, started); err != nil {
			log.Warn("lifecycle: the rule always after the job end failed", "error", err.Error())
			if errors.Is(err, queue.ErrNotLeader) {
				return cl, err
			}
		}
	}
	c.wakeDispatcher()
	return cl, nil
}

// podEnded runs the depot hooks of the end of a job Pod (Spec 6.7, Spec
// 6.10 step 2) for an attempt that created a Pod or whose Pod the adoption
// found:
//
//   - Governance.AfterPod: with rateLimits.github.measurePerJob, the
//     snapshot just after the Pod end and the line "rate-limit delta".
//   - KVUsers.JobEnded with the trust domain of the Valkey user: a cold
//     domain becomes warm when its first job after the cold mark ends.
//
// Design choice: an attempt that ended before its Pod create (a mint or
// build failure, a refused create, a cancel of a claimed row) ran no CLI.
// It used no GitHub budget and filled no L1 entry, so it neither logs a
// delta nor makes its domain warm; the next job of the domain does
// (kvadmin.Monitor keeps each job of the cold domain).
func (c *Controller) podEnded(ctx context.Context, js *jobState) {
	js.mu.Lock()
	hadPod := !js.createdAt.IsZero()
	js.mu.Unlock()
	domain := js.takeKVDomain()
	if !hadPod {
		return
	}
	if c.o.Governance != nil {
		c.o.Governance.AfterPod(ctx, js.id, js.job.OrgID, js.job.InstallationID)
	}
	if c.o.KV != nil && domain != "" {
		c.o.KV.JobEnded(js.id, domain)
	}
}

func (c *Controller) writeFailed(log logger, what string, err error) error {
	if !errors.Is(err, queue.ErrNotLeader) {
		// Spec 3.3.7: adoption repairs a row whose finalize failed.
		log.Error("lifecycle: the "+what+" write failed; adoption repairs the row", "error", err.Error())
	}
	return err
}

// count updates the job metrics of Spec 10.4.5.
func (c *Controller) count(js *jobState, cl Classification, infra int, finalized bool) {
	m := c.o.Metrics
	pool := js.job.Pool
	if cl.Outcome == model.OutcomeInfraFailure && infra+1 >= 2 {
		// Design choice: each infra-failure from the second in a row on
		// counts, so a repository that keeps failing keeps the alert.
		m.RepoInfraFailureRepeats.WithLabelValues(pool).Inc()
		c.o.Log.Warn("lifecycle: the repository failed for infrastructure reasons twice in a row",
			"repo", js.job.Repository, "pool", pool)
	}
	if !finalized {
		return
	}
	m.Jobs.WithLabelValues(pool, js.job.Reason, string(cl.Outcome)).Inc()
	for _, fl := range cl.Flags {
		m.JobFlags.WithLabelValues(fl).Inc()
	}
	js.mu.Lock()
	started := js.startedAt
	js.mu.Unlock()
	if !started.IsZero() {
		m.JobDuration.WithLabelValues(pool, js.job.SizeClass, string(cl.Outcome)).Observe(time.Since(started).Seconds())
	}
}

// podMayExist: the attempt has or had a Pod. A claimed row normally has
// none; then the delete of the Secret is complete when the call returns
// (Spec 5.10.2). A create that got the answer 409 found an old Pod or
// Secret of the job: "A retry of such a row uses the same delete and wait.
// The row stays claimed during the wait." (Spec 5.10.2).
func (c *Controller) podMayExist(js *jobState) bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.state != model.JobClaimed || js.pod != nil || !js.createdAt.IsZero() || js.conflict
}

// deleteObjects deletes the Pod (grace nil: the grace of the Pod spec) and
// the Secret. The ownerReference is the backstop (Spec 5.1.5 step 14).
func (c *Controller) deleteObjects(ctx context.Context, js *jobState, grace *int64) error {
	js.mu.Lock()
	js.ourDelete = true
	js.mu.Unlock()
	perr := c.deletePod(ctx, js.podName, grace)
	serr := c.deleteSecret(ctx, js.podName)
	return errors.Join(perr, serr)
}

// waitGone polls until the Pod (if pod) and the Secret (if secret) are
// gone from the API, at most limit. It stops early with false when abort
// (if not nil) reports true.
func (c *Controller) waitGone(ctx context.Context, js *jobState, pod, secret bool, limit time.Duration, abort func() bool) bool {
	deadline := time.Now().Add(limit)
	for {
		if abort != nil && abort() {
			return false
		}
		gone := true
		if pod {
			p, err := c.getPod(ctx, js.podName)
			gone = err == nil && p == nil
		}
		if gone && secret {
			ok, err := c.secretGone(ctx, js.podName)
			gone = err == nil && ok
		}
		if gone {
			return true
		}
		if time.Now().After(deadline) || !sleep(ctx, c.t.GonePoll) {
			return false
		}
	}
}

// holdUntilGone waits for the delete before a retry: at most DeleteWait,
// then the hold cleanup repeats the deletes each HoldRepeat with a warning,
// without a time limit (Spec 5.10.2). A Pod on a lost node counts as gone
// after the force delete of Spec 5.10.4; checkNodes marks the job. It
// reports false if ctx ended.
func (c *Controller) holdUntilGone(ctx context.Context, js *jobState, log logger) bool {
	if c.waitGone(ctx, js, true, true, c.t.DeleteWait, js.isNodeLost) {
		return true
	}
	for ctx.Err() == nil {
		if js.isNodeLost() {
			if c.forceGone(ctx, js, log) {
				return true
			}
			if !sleep(ctx, c.t.HoldRepeat) {
				return false
			}
			continue
		}
		log.Warn("lifecycle: hold cleanup: the old Pod or Secret is still there; delete again")
		if err := c.deleteObjects(ctx, js, nil); err != nil {
			log.Warn("lifecycle: delete in the hold cleanup failed", "error", err.Error())
		}
		if c.waitGone(ctx, js, true, true, c.t.HoldRepeat, js.isNodeLost) {
			return true
		}
	}
	return false
}

// forceGone deletes the Pod of a job on a lost node with gracePeriodSeconds
// 0 and its Secret in the same step (Spec 5.10.2, Spec 5.10.4 step 2). The
// Pod counts as gone when the force delete succeeds or answers NotFound;
// the retry needs the Secret gone too ("The retry transaction of Section
// 3.3 runs only when both objects are gone", Spec 5.10.2).
func (c *Controller) forceGone(ctx context.Context, js *jobState, log logger) bool {
	perr, serr := c.forceDelete(ctx, js, log)
	if perr != nil || serr != nil {
		return false
	}
	log.Warn("lifecycle: the node of the job is lost; the Pod counts as gone after the force delete")
	return true
}

// forceDelete deletes the Pod with gracePeriodSeconds 0 and then the
// Secret (Spec 5.10.4 step 2). Each failure is logged and returned.
func (c *Controller) forceDelete(ctx context.Context, js *jobState, log logger) (perr, serr error) {
	js.mu.Lock()
	js.ourDelete = true
	js.mu.Unlock()
	zero := int64(0)
	if perr = c.deletePod(ctx, js.podName, &zero); perr != nil {
		log.Warn("lifecycle: force delete of the Pod on a lost node failed", "error", perr.Error())
	}
	if serr = c.deleteSecret(ctx, js.podName); serr != nil {
		log.Warn("lifecycle: delete of the Secret on a lost node failed", "error", serr.Error())
	}
	return perr, serr
}

// waitResult reads job_result (Spec 5.1.5 step 13). With wait, it polls
// until the row exists and no ingest task of the job waits or runs, at most
// limits.ingestTimeout. forClassify is nil after a timeout: the classifier
// then sees "no line" and "no result" (Spec 5.9.3). row is the newest row
// read, for the scalar columns of the history row.
//
// Design choice: a row without a finished ingest at the timeout counts as
// absent for the status map, so an ingest outage gives the flag
// ingest-timeout and does not change the repository status (Spec 5.9.3).
func (c *Controller) waitResult(ctx context.Context, js *jobState, wait bool) (forClassify, row *queue.JobResultRow) {
	deadline := time.Now().Add(c.o.Config.Limits.IngestTimeout)
	for {
		r, err := c.o.Queue.JobResult(ctx, js.id, js.job.Attempt)
		if err == nil && r != nil {
			row = r
			pending, perr := c.o.Facts.IngestPending(ctx, js.id)
			if perr == nil && !pending {
				return r, r
			}
		}
		if !wait {
			return row, row
		}
		if time.Now().After(deadline) || !sleep(ctx, c.t.IngestPoll) {
			return nil, row
		}
	}
}

// stopJob stops an active job from outside: a cancel (Spec 5.10.1),
// maxPending (Spec 5.1.6), a node loss (Spec 5.10.4) or the deadline
// backstop. It revokes first, then deletes the Pod.
func (c *Controller) stopJob(ctx context.Context, f queue.Fence, js *jobState, why CancelReason) (Classification, error) {
	js.mu.Lock()
	pod, running, req := js.pod, js.running, js.cancelReq
	js.mu.Unlock()
	var v podView
	if pod != nil {
		v = viewOf(pod)
	}
	log := c.o.Log.With("job_id", js.job.ID, "repo", js.job.Repository)
	// Step 1 of Spec 5.10.1 and Spec 5.10.4: from now on, the job cannot
	// write to GitHub.
	c.endCredentials(ctx, js)
	e := ending{reason: v.k8sReason(), message: v.message}
	nodeLost := why == CancelNodeLost
	switch why {
	case CancelNodeLost:
		e.pod = jobpod.PodFacts{ReachedRunning: running || v.started, NodeLost: true}
		e.reason = "NodeLost"
		// The hold of conclude repeats the force delete until it succeeds.
		js.mu.Lock()
		js.nodeLost = true
		js.mu.Unlock()
	case CancelMaxPending:
		e.pod = jobpod.PodFacts{NeverStarted: v.never}
		if e.pod.NeverStarted == "" {
			e.pod.NeverStarted = jobpod.NeverStartedMaxPending
		}
		if e.reason == "" {
			e.reason = "MaxPending"
		}
	case deadlineBackstop:
		// Design choice: the controller's own clock saw the deadline pass
		// without an end of the Pod; it maps rule 6 as Kubernetes would.
		e.pod = jobpod.PodFacts{ReachedRunning: true, Reason: jobpod.ReasonDeadlineExceeded}
		e.reason = jobpod.ReasonDeadlineExceeded
	default:
		e.ctrl = cancelFacts(req, why)
	}
	if err := c.markFinishing(ctx, f, js, nil, e.reason); err != nil {
		if errors.Is(err, queue.ErrNotLeader) {
			// The term ends; the next leader adopts the row (Spec 5.10.6).
			return Classification{}, err
		}
		// Design choice: a database error does not stop the stop. The
		// tokens are dead already; the Pod and the Secret go now, and
		// conclude writes finishing again. If that write fails too, its
		// untrack lets the resync adopt and repair the row (Spec 3.3.7,
		// Spec 5.10.6).
		log.Warn("lifecycle: the write finishing of a stop failed; the stop goes on", "error", err.Error())
	}
	if nodeLost {
		// Spec 5.10.4 step 2: the kubelet of a lost node cannot confirm a
		// normal delete. Spec 5.10.2: the Pod counts as gone only after the
		// force delete, and the Secret goes in the same step; else conclude
		// holds the retry and repeats the force delete.
		perr, serr := c.forceDelete(ctx, js, log)
		e.noWait = perr == nil && serr == nil
		return c.conclude(ctx, f, js, e)
	}
	js.mu.Lock()
	js.ourDelete = true
	js.mu.Unlock()
	if err := c.deletePod(ctx, js.podName, nil); err != nil {
		log.Warn("lifecycle: delete of the job Pod failed", "error", err.Error())
	}
	if c.podMayExist(js) {
		// The grace after the delete: the wrapper uploads the partial log
		// and exits with 143 (Spec 5.10.1). A Pod that is still there after
		// the grace and a margin is deleted with gracePeriodSeconds 0.
		limit := c.o.Config.Limits.JobTerminationGrace + graceMargin
		if !c.waitGone(ctx, js, true, false, limit, nil) && ctx.Err() == nil {
			zero := int64(0)
			_ = c.deletePod(ctx, js.podName, &zero)
		}
	}
	js.mu.Lock()
	if js.pod != nil {
		last := viewOf(js.pod)
		if e.pod.ExitCode == nil && why != CancelMaxPending {
			e.pod.ExitCode, e.pod.TermReason = last.exit, last.term
			e.pod.ReachedRunning = e.pod.ReachedRunning || last.started || js.running
		}
	}
	js.mu.Unlock()
	if err := c.deleteSecret(ctx, js.podName); err != nil {
		log.Warn("lifecycle: delete of the job Secret failed", "error", err.Error())
	}
	return c.conclude(ctx, f, js, e)
}

// deadlineBackstop is the internal stop reason of the deadline backstop.
const deadlineBackstop CancelReason = "deadline"

// graceMargin is the time after the termination grace before the force
// delete. Design choice: Spec 5.1.6 gives no value.
const graceMargin = 15 * time.Second

// Cancel implements Launcher: it asks the supervisor of the job to stop it
// and waits for the end.
func (c *Controller) Cancel(ctx context.Context, jobID string, why CancelReason) error {
	if !why.Valid() {
		return fmt.Errorf("lifecycle: cancel reason %q is not valid", why)
	}
	id, err := model.ParseJobID(jobID)
	if err != nil {
		return err
	}
	js := c.tracked(id.UUID())
	if js == nil {
		return ErrUnknownJob
	}
	js.mu.Lock()
	if js.stop == "" {
		js.stop = why
	}
	js.mu.Unlock()
	js.poke()
	select {
	case <-js.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Finalize implements Launcher for a job whose container ended: it runs
// steps 12 to 14 of Spec 5.1.5 now.
func (c *Controller) Finalize(ctx context.Context, jobID string) (Classification, error) {
	t := c.currentTerm()
	if t == nil {
		return Classification{}, queue.ErrNotLeader
	}
	id, err := model.ParseJobID(jobID)
	if err != nil {
		return Classification{}, err
	}
	js := c.tracked(id.UUID())
	if js == nil {
		return Classification{}, ErrUnknownJob
	}
	pod, err := c.getPod(ctx, js.podName)
	if err != nil {
		return Classification{}, err
	}
	if pod == nil || !viewOf(pod).ended {
		return Classification{}, ErrNotEnded
	}
	if !js.claimEnd() {
		return Classification{}, ErrEnding
	}
	js.mu.Lock()
	js.pod = pod
	js.mu.Unlock()
	return c.concludeEnded(ctx, t.f, js, pod)
}

// checkResult checks each range of the job_result scalars that the
// controller reads (Spec 11.5.5 TM-22: the api role writes the row, so the
// controller does not trust the ranges of its ingest; Spec 7.6 gives them).
// It sets a value outside its range to nil (NULL in the history row) and
// returns the names of these columns. The CHECK constraints of the table
// give only the lower bound 0. jobpod.ClassifyRule checks the enums.
func checkResult(r *queue.JobResultRow) []string {
	if r == nil {
		return nil
	}
	var bad []string
	if v := r.ExitCodeReported; v != nil && (*v < 0 || *v > model.MaxExitCode) {
		r.ExitCodeReported, bad = nil, append(bad, "exit_code_reported")
	}
	if v := r.DurationMS; v != nil && (*v < 0 || *v > model.MaxDurationMS) {
		r.DurationMS, bad = nil, append(bad, "duration_ms")
	}
	if v := r.DiskUsedBytes; v != nil && *v < 0 {
		r.DiskUsedBytes, bad = nil, append(bad, "disk_used_bytes")
	}
	if v := r.ContentCreated; v != nil && (*v < 0 || *v > model.MaxContentCreated) {
		r.ContentCreated, bad = nil, append(bad, "content_created")
	}
	return bad
}

package lifecycle

import (
	"context"
	"errors"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// jobSelector selects the job Pods (Spec 5.2.1, Spec 5.10.6): job adoption
// uses only the objects with the label plumbline.h3x.cat/kind=job.
var jobSelector = labels.SelectorFromSet(labels.Set{jobpod.LabelName: jobpod.NameValue, jobpod.LabelKind: jobpod.KindJob})

// Run is the lifecycle work of one leader term: the watch of the job Pods,
// the timers of Spec 5.1.6, the cancel loop and the node watch. It adopts
// the jobs of an old leader after the watch has synced (Spec 5.10.6) and
// again at each resync. The controller calls it from leader.Handler.Lead
// with the fence of the term, before the dispatcher runs. It returns nil
// when ctx ends, and queue.ErrNotLeader when a fenced write failed; each
// job then stays for the adoption of the next leader.
func (c *Controller) Run(ctx context.Context, f queue.Fence) error {
	podFactory := informers.NewSharedInformerFactoryWithOptions(c.o.Kube, 0, informers.WithNamespace(c.o.Namespace),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = jobSelector.String() }))
	nodeFactory := informers.NewSharedInformerFactoryWithOptions(c.o.Kube, 0,
		informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = dispatch.KataLabel + "=true" }))
	podInf := podFactory.Core().V1().Pods()
	nodeInf := nodeFactory.Core().V1().Nodes()
	if _, err := podInf.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { c.onPod(obj, false) },
		UpdateFunc: func(_, obj any) { c.onPod(obj, false) },
		DeleteFunc: func(obj any) { c.onPod(obj, true) },
	}); err != nil {
		return err
	}
	tctx, cancel := context.WithCancelCause(ctx)
	// The lister is set before the term is published: Start reads it from
	// another goroutine (refreshPod).
	t := &term{ctx: tctx, cancel: cancel, f: f, pods: podInf.Lister()}
	c.mu.Lock()
	c.term = t
	c.bot = nil // read the bot again in each term
	// Only the jobs of this term are tracked: skipLocked and the adoption see
	// no state of an earlier term (Spec 5.10.6).
	for id, js := range c.jobs {
		if js.job.Epoch != f.Epoch {
			c.dropLocked(id, js)
		}
	}
	c.mu.Unlock()
	defer func() {
		// closed first: from now on track, trackWith and runIn add no
		// goroutine to t.wg, so no Add comes concurrently with the Wait.
		c.mu.Lock()
		t.closed = true
		c.mu.Unlock()
		cancel(nil)
		t.wg.Wait()
		c.markAdopted(f.Epoch)
		c.mu.Lock()
		delete(c.adopted, f.Epoch)
		if c.term == t {
			c.term = nil
		}
		for id, js := range c.jobs {
			if js.job.Epoch == f.Epoch {
				c.dropLocked(id, js)
			}
		}
		c.mu.Unlock()
	}()

	nodes := nodeInf.Lister()
	podFactory.Start(tctx.Done())
	nodeFactory.Start(tctx.Done())
	defer podFactory.Shutdown()
	defer nodeFactory.Shutdown()
	if !cache.WaitForCacheSync(tctx.Done(), podInf.Informer().HasSynced, nodeInf.Informer().HasSynced) {
		return c.termErr(t)
	}
	if err := c.adopt(tctx, f); err != nil {
		t.fail(err)
		if errors.Is(err, queue.ErrNotLeader) {
			return c.termErr(t)
		}
		c.o.Log.Warn("lifecycle: adoption failed; the resync tries again", "error", err.Error())
	}
	c.markAdopted(f.Epoch)

	cancels := make(chan struct{}, 1)
	if c.o.Listen != nil {
		t.wg.Go(func() { c.listenLoop(tctx, cancels) })
	}
	poll := time.NewTicker(c.t.CancelPoll)
	defer poll.Stop()
	resync := time.NewTicker(c.t.Resync)
	defer resync.Stop()
	tick := time.NewTicker(c.t.Tick)
	defer tick.Stop()
	for {
		select {
		case <-tctx.Done():
			return c.termErr(t)
		case <-cancels:
			c.cancelScan(tctx, t)
		case <-poll.C:
			c.cancelScan(tctx, t)
		case <-resync.C:
			if err := c.adopt(tctx, f); err != nil {
				t.fail(err)
				if !errors.Is(err, queue.ErrNotLeader) {
					c.o.Log.Warn("lifecycle: resync failed", "error", err.Error())
				}
			}
		case <-tick.C:
			c.checkNodes(nodes)
		}
	}
}

func (c *Controller) termErr(t *term) error {
	if errors.Is(context.Cause(t.ctx), queue.ErrNotLeader) {
		return queue.ErrNotLeader
	}
	return nil
}

// listenLoop keeps LISTEN plumbline_jobs and signals a cancel scan at each
// payload 'cancel' (Spec 3.3.9). The poll covers a lost connection.
func (c *Controller) listenLoop(ctx context.Context, cancels chan<- struct{}) {
	for ctx.Err() == nil {
		err := c.o.Listen(ctx, func(_, payload string) {
			// PayloadResync: one cancel scan after each new LISTEN, because
			// a notification of the gap is lost (Spec 3.1.1).
			if payload == "cancel" || payload == queue.PayloadResync {
				select {
				case cancels <- struct{}{}:
				default:
				}
			}
		})
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.o.Log.Warn("lifecycle: LISTEN plumbline_jobs failed; the poll goes on", "error", err.Error())
		}
		if !sleep(ctx, c.t.CancelPoll) {
			return
		}
	}
}

// onPod is the event handler of the Pod watch: it stores the newest Pod in
// the state of its job and wakes the supervisor. A Pod of no tracked job is
// left to the resync (Spec 5.10.6). A Pod of another attempt of the job
// (the same name, Spec 5.10.2), and its delete, are dropped (ofAttempt).
func (c *Controller) onPod(obj any, deleted bool) {
	if tomb, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = tomb.Obj
	}
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return
	}
	id, err := model.ParseJobID(pod.Labels[jobpod.LabelJob])
	if err != nil {
		return
	}
	js := c.tracked(id.UUID())
	if js == nil || pod.Name != js.podName || !js.ofAttempt(pod) {
		return
	}
	js.mu.Lock()
	js.watched = true
	if deleted {
		js.gone = true
	} else {
		js.pod = pod.DeepCopy()
		js.gone = false
	}
	js.mu.Unlock()
	js.poke()
}

// refreshPod reads the Pod of a job that just became tracked from the
// informer store. onPod drops each event of a job that is not tracked yet,
// so a change between the Pod List of the adoption (or the Pod create of
// Start) and the track is otherwise lost: a terminal Pod gets no more
// events (Spec 5.10.6 table row 3, Spec 5.5.3: revoke at the container
// end). The informer updates its store before it calls the handlers, so the
// store is at least as new as each dropped event. An event that onPod
// stored after the track wins: it is at least as new as the store read.
//
// confirmGone is true at adoption: a Pod that the store does not have is
// read from the API (the store can be behind the direct List), and a Pod
// that the API does not have either is gone (rule 5 if no container end was
// seen). Start passes false: its Pod is new, and the store can still be
// without it, or still hold the Pod of the earlier attempt (Spec 5.10.2);
// its add event then comes to onPod. A Pod of another attempt counts as
// not in the store.
func (c *Controller) refreshPod(ctx context.Context, t *term, js *jobState, confirmGone bool) {
	pod, err := t.pods.Pods(c.o.Namespace).Get(js.podName)
	if err == nil && !js.ofAttempt(pod) {
		err = errOtherAttempt
	}
	gone := false
	if err != nil {
		if !confirmGone {
			return
		}
		if pod, err = c.getPod(ctx, js.podName); err != nil {
			c.o.Log.Warn("lifecycle: read of the Pod after the track failed; the watch goes on", "job_id", js.job.ID, "error", err.Error())
			return
		}
		if pod != nil && !js.ofAttempt(pod) {
			// Design choice: the API has a Pod of the job name from another
			// attempt; the watch decides (its add or delete event).
			return
		}
		gone = pod == nil
	}
	js.mu.Lock()
	if !js.watched {
		if gone {
			js.gone = true
		} else {
			js.pod = pod.DeepCopy()
		}
	}
	js.mu.Unlock()
	js.poke()
}

// errOtherAttempt marks a store Pod of another attempt (refreshPod).
var errOtherAttempt = errors.New("lifecycle: the Pod is of another attempt")

// cancelScan reads the cancel requests (Spec 5.10.1) and hands each one of
// a tracked job to its supervisor. It first ends the pending rows with a
// request (queue.PendingCancelResolver, Spec 3.3.9): a user request that
// landed on a row that a retry or a release put back to pending.
func (c *Controller) cancelScan(ctx context.Context, t *term) {
	// Design choice: an optional interface of the queue, so that the
	// Queue interface of this package stays as it is; *queue.PG has it.
	if r, ok := c.o.Queue.(queue.PendingCancelResolver); ok {
		if n, err := r.ResolvePendingCancels(ctx, t.f); err != nil {
			if errors.Is(err, queue.ErrNotLeader) {
				t.fail(err)
				return
			}
			c.o.Log.Warn("lifecycle: cancel of the pending rows with a cancel request failed", "error", err.Error())
		} else if n > 0 {
			c.o.Log.Info("lifecycle: cancelled pending rows with a cancel request", "count", n)
		}
	}
	rows, err := c.o.Queue.ListActive(ctx)
	if err != nil {
		c.o.Log.Warn("lifecycle: read of the cancel requests failed", "error", err.Error())
		return
	}
	for _, a := range rows {
		if a.Cancel == "" {
			continue
		}
		js := c.tracked(a.JobID)
		if js == nil {
			continue // a claimed row inside Start, or the resync maps it
		}
		why := CancelByUser
		if a.Cancel.System() {
			why = CancelSystem
		}
		js.mu.Lock()
		js.cancelReq = a.Cancel
		if js.stop == "" {
			js.stop = why
		}
		js.mu.Unlock()
		js.poke()
	}
}

// checkNodes finds the job Pods on a lost node: a Kata node whose Ready
// condition is not True for nodeLostAfter (Spec 5.10.4).
func (c *Controller) checkNodes(nodes corelisters.NodeLister) {
	c.mu.Lock()
	jobs := make([]*jobState, 0, len(c.jobs))
	for _, js := range c.jobs {
		jobs = append(jobs, js)
	}
	c.mu.Unlock()
	now := time.Now()
	for _, js := range jobs {
		js.mu.Lock()
		node := ""
		if js.pod != nil {
			node = js.pod.Spec.NodeName
		}
		known := js.nodeLost
		js.mu.Unlock()
		if node == "" || known {
			continue
		}
		n, err := nodes.Get(node)
		if err != nil || !nodeLost(n, now, c.t.NodeLostAfter) {
			continue
		}
		c.o.Log.Warn("lifecycle: the node of the job is lost", "job_id", js.job.ID, "node", node)
		// A job that already ends (the retry hold of Spec 5.10.2) reads
		// nodeLost; another job stops with CancelNodeLost, unless a stop
		// runs already.
		js.mu.Lock()
		js.nodeLost = true
		if js.stop == "" && !js.ending {
			js.stop = CancelNodeLost
		}
		js.mu.Unlock()
		js.poke()
	}
}

func nodeLost(n *corev1.Node, now time.Time, after time.Duration) bool {
	for _, cond := range n.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			return cond.Status != corev1.ConditionTrue && now.Sub(cond.LastTransitionTime.Time) >= after
		}
	}
	return false
}

// supervise drives one job until its end: running, the log capture, the
// timers and the end (Spec 5.1.5 steps 8 to 14). It runs in the term; when
// the term ends, it stops and leaves the job to the next leader.
func (c *Controller) supervise(t *term, js *jobState) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-t.ctx.Done():
			c.stopCapture(js)
			return
		case <-js.kick:
		case <-timer.C:
		}
		done, err := c.step(t, js)
		if err != nil {
			t.fail(err)
			if errors.Is(err, queue.ErrNotLeader) {
				c.stopCapture(js)
				return
			}
		}
		if done {
			return
		}
		timer.Reset(c.t.Tick)
	}
}

// step looks at the newest state of the job once. done is true at the end.
func (c *Controller) step(t *term, js *jobState) (done bool, err error) {
	ctx, f := t.ctx, t.f
	js.mu.Lock()
	pod, gone, ours, stop, running, isEnding := js.pod, js.gone, js.ourDelete, js.stop, js.running, js.ending
	created := js.createdAt
	js.mu.Unlock()
	if isEnding {
		return true, nil
	}
	if err := c.retryStarting(ctx, f, js); errors.Is(err, queue.ErrNotLeader) {
		return false, err
	}
	var v podView
	if pod != nil {
		v = viewOf(pod)
	}
	switch {
	case stop != "":
		if !js.claimEnd() {
			return true, nil
		}
		_, err := c.stopJob(ctx, f, js, stop)
		return true, ignoreStateChanged(err)
	case pod != nil && v.ended:
		if !js.claimEnd() {
			return true, nil
		}
		// Spec 3.3.6 "Container started": a short job can end before the
		// watch saw it run; the end status still names the start time.
		if v.started && !running {
			if err := c.markRunning(ctx, f, js, pod); err != nil {
				c.o.Log.Warn("lifecycle: mark running of an ended job", "job_id", js.job.ID, "error", err.Error())
			}
		}
		c.startCapture(t, js) // a short job can end before the watch saw it run
		_, err := c.concludeEnded(ctx, f, js, pod)
		return true, ignoreStateChanged(err)
	case gone:
		// Rule 5: another client deleted the Pod before the container ended.
		//
		// Design choice: a backstop for a Pod that this controller deleted
		// (ours) while no end of the job was claimed. Each delete of the Pod
		// of the attempt runs after claimEnd today, so this state is not
		// expected. Without the backstop the job would keep its slot until
		// the deadline backstop, or for ever if it never ran. The Pod
		// went away before its container end was seen: rule 5 maps it.
		if !js.claimEnd() {
			return true, nil
		}
		if ours {
			c.o.Log.Error("lifecycle: the job Pod is gone without an end of the job; rule 5 (backstop)", "job_id", js.job.ID)
		} else {
			c.o.Log.Warn("lifecycle: another client deleted the job Pod", "job_id", js.job.ID)
		}
		e := ending{pod: v.facts(running), reason: v.k8sReason(), message: v.message}
		e.pod.DeletedByOther = true
		_, err := c.conclude(ctx, f, js, e)
		return true, ignoreStateChanged(err)
	case pod != nil && v.started && !running:
		if err := c.markRunning(ctx, f, js, pod); err != nil {
			return false, err
		}
		c.startCapture(t, js)
	case !running && !created.IsZero() && time.Since(created) > c.o.Config.Limits.MaxPending:
		// Spec 5.1.5 step 8: not Running within maxPending.
		c.maxPending(ctx, js, pod)
	case running && c.pastDeadline(js):
		js.mu.Lock()
		js.stop = deadlineBackstop
		js.mu.Unlock()
		js.poke()
	case running && pod != nil:
		// An adopted job that runs: follow the log again from the last
		// stored line (Spec 5.10.6, Spec 5.11.1).
		c.startCapture(t, js)
	}
	return false, nil
}

// maxPending stops a job whose Pod is not Running within maxPending (Spec
// 5.1.5 step 8). The watch can be stale: while the API server is down, the
// informer keeps the last Pod it saw, and Job Pods continue on their nodes
// (Spec 10.1.2). So only a Pod that the API confirms as not started gets the
// stop, which revokes the tokens first. With the gate kube-api closed or a
// failed read, the next tick tries again. A read that shows the container
// started or the Pod gone hands the newest Pod to the next step (mark
// running, or rule 5). seen is the Pod of the watch that step saw.
//
// Design choice: Spec 5.1.5 step 8 does not say where "not Running" comes
// from; the API read before the stop keeps Spec 10.1.2 true for a Pod that
// started during an API outage.
func (c *Controller) maxPending(ctx context.Context, js *jobState, seen *corev1.Pod) {
	if !c.o.KubeAPI.Open() {
		return
	}
	live, err := c.getPod(ctx, js.podName)
	if err != nil {
		// Debug: during an API outage this repeats at each tick of each
		// pending job; the gate kube-api reports the outage.
		c.o.Log.Debug("lifecycle: read of the Pod after maxPending failed; the stop waits", "job_id", js.job.ID, "error", err.Error())
		return
	}
	js.mu.Lock()
	defer js.poke()
	defer js.mu.Unlock()
	if js.pod != seen || js.gone || js.stop != "" {
		return // the watch delivered a change after the read of step; step looks again
	}
	switch {
	case live == nil:
		js.gone = true
	case js.ofAttempt(live) && (viewOf(live).started || viewOf(live).ended):
		js.pod = live
	default:
		js.stop = CancelMaxPending
	}
}

func ignoreStateChanged(err error) error {
	if errors.Is(err, queue.ErrStateChanged) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// pastDeadline is the backstop of activeDeadlineSeconds: Kubernetes stops
// the Pod at the deadline (rule 6). If the Pod is still there after the
// deadline, the grace and DeadlineSlack, the controller stops it itself.
func (c *Controller) pastDeadline(js *jobState) bool {
	js.mu.Lock()
	started := js.startedAt
	js.mu.Unlock()
	if started.IsZero() || js.job.TimeoutMinutes <= 0 {
		return false
	}
	limit := time.Duration(js.job.TimeoutMinutes)*time.Minute + c.o.Config.Limits.JobTerminationGrace + c.t.DeadlineSlack
	return time.Since(started) > limit
}

// markRunning writes "Container started" with the node (Spec 3.3.6) and
// observes plumbline_job_pod_pending_seconds.
func (c *Controller) markRunning(ctx context.Context, f queue.Fence, js *jobState, pod *corev1.Pod) error {
	at := time.Now()
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name != jobpod.ContainerName {
			continue
		}
		switch {
		case cs.State.Running != nil && !cs.State.Running.StartedAt.IsZero():
			at = cs.State.Running.StartedAt.Time
		case cs.State.Terminated != nil && !cs.State.Terminated.StartedAt.IsZero():
			at = cs.State.Terminated.StartedAt.Time
		}
	}
	js.mu.Lock()
	state := js.state
	js.mu.Unlock()
	if state == model.JobClaimed {
		return nil // Start has not written starting yet; the next tick tries again
	}
	if state == model.JobStarting {
		err := c.o.Queue.MarkRunning(ctx, f, js.id, js.job.Attempt, at, pod.Spec.NodeName)
		if err != nil && !errors.Is(err, queue.ErrStateChanged) {
			return err
		}
	}
	js.mu.Lock()
	js.running = true
	if js.startedAt.IsZero() {
		js.startedAt = at
	}
	if js.state == model.JobStarting {
		js.state = model.JobRunning
	}
	created := js.createdAt
	js.mu.Unlock()
	if !created.IsZero() && state == model.JobStarting {
		c.o.Metrics.JobPodPending.WithLabelValues(js.job.Pool).Observe(at.Sub(created).Seconds())
	}
	return nil
}

// concludeEnded is the end of an attempt whose container ended (Spec 5.9.3):
// the second read after Error with 137, then the status map.
func (c *Controller) concludeEnded(ctx context.Context, f queue.Fence, js *jobState, pod *corev1.Pod) (Classification, error) {
	v := viewOf(pod)
	if v.needsSecondRead() && sleep(ctx, c.t.SecondRead) {
		if p, err := c.getPod(ctx, js.podName); err == nil && p != nil {
			v = viewOf(p)
			js.mu.Lock()
			js.pod = p
			js.mu.Unlock()
		}
	}
	js.mu.Lock()
	running := js.running
	js.mu.Unlock()
	return c.conclude(ctx, f, js, ending{
		pod: v.facts(running), reason: v.k8sReason(), message: v.message, waitIngest: v.exit != nil,
	})
}

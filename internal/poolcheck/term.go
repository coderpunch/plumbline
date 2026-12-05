package poolcheck

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	corelisters "k8s.io/client-go/listers/core/v1"

	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
)

// phase is the place of a check in the loop of the term.
type phase int

const (
	phaseIdle    phase = iota // passed, failed, or error after the last retry: nothing to do
	phaseWait                 // pending, or error with a retry: create at due
	phaseRunning              // the Pod exists and the row is running: watch it
)

// check is one pool_check row that the term works on.
type check struct {
	pool, sum, name string
	// current is true for the row of the current checksum of a pool of the
	// YAML file. Another row is a running row that the adoption found: it
	// ends with its Pod and gets no retry.
	current  bool
	in       *poolInput // current only
	known    bool       // the row exists
	state    model.PoolCheckState
	attempts int

	phase       phase
	due         time.Time // phaseWait: the earliest create
	since       time.Time // phaseRunning: the time of the Pod create
	seenRunning bool      // phaseRunning: the Pod was Running
}

// cleanup is the delete of the Pod and the Secret of one name and the wait
// until both are gone (Spec 5.16.5, as in Spec 5.10.2).
type cleanup struct {
	name, pool string
	since      time.Time
	deleted    bool      // both delete calls got an answer
	repeat     time.Time // the next repeat of the delete after the wait limit
}

// term is the state of one leader term. Only the loop goroutine of Run uses it.
type term struct {
	r        *Runner
	f        leader.Fence
	pods     corelisters.PodNamespaceLister
	pools    []poolInput // the pools of the computation gen
	gen      int64
	checks   map[string]*check // the current check of each pool, by pool name
	others   []*check
	cleanups map[string]*cleanup // by object name
	// prune is set when rows of old checksums can exist or a check Pod of
	// such a row ended (Spec 5.16.3, D-4); the next pass deletes them.
	prune bool
	// images are the image results that the term wrote into pool_state
	// (Spec 5.3.2 step 6), by pool; each adoption clears them.
	images map[string]dispatch.ImageResult
}

func newTerm(r *Runner, f leader.Fence, pods corelisters.PodNamespaceLister) *term {
	return &term{r: r, f: f, pods: pods, checks: map[string]*check{}, cleanups: map[string]*cleanup{},
		images: map[string]dispatch.ImageResult{}}
}

func checkName(sum string) string {
	n, _ := jobpod.CheckName(sum) // the builder gives a valid checksum
	return n
}

// adopt reads the rows, does the start actions of Spec 5.16.3 in the first
// term of the process and after each new computation of the checksums, and
// compares the check Pods and Secrets with the running rows (Spec 5.16.6).
func (t *term) adopt(ctx context.Context) error {
	r := t.r
	pools, gen := r.current()
	started := r.startedGen.Load()
	start := started != gen
	// Design choice: an error row that ended before this process started
	// counts as a row of an earlier start, also for a standby that takes the
	// lease long after its start; a row that ended later is a leader change.
	first := started == -1
	age := time.Since(r.started).Seconds()
	sums := make([]string, 0, len(pools))
	for _, p := range pools {
		sums = append(sums, p.sum)
	}
	var rows []row
	err := r.fenced(ctx, t.f, func(tx pgx.Tx) error {
		// Spec 5.16.3: the current checksum of each pool goes into
		// pool_state before the rows are read; the rows of removed pools go.
		if err := writePoolState(ctx, tx, r.cfg, pools); err != nil {
			return err
		}
		var err error
		if rows, err = readRows(ctx, tx, sums); err != nil {
			return err
		}
		if !start {
			return nil
		}
		for i := range rows {
			rw := &rows[i]
			if rw.state != model.PoolCheckError || !slices.Contains(sums, rw.sum) {
				continue
			}
			var tag pgconn.CommandTag
			var err error
			if first {
				tag, err = tx.Exec(ctx, resetErrorBeforeStartSQL, rw.pool, rw.sum, age)
			} else {
				tag, err = tx.Exec(ctx, resetErrorSQL, rw.pool, rw.sum)
			}
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				rw.state, rw.attempts = model.PoolCheckPending, 0
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	pods, err := r.client.CoreV1().Pods(jobpod.Namespace).List(ctx, metav1.ListOptions{LabelSelector: checkSelector})
	r.observe(dispatch.KubeVerbList, "pods", err)
	if err != nil {
		return err
	}
	secrets, err := r.client.CoreV1().Secrets(jobpod.Namespace).List(ctx, metav1.ListOptions{LabelSelector: checkSelector})
	r.observe(dispatch.KubeVerbList, "secrets", err)
	if err != nil {
		return err
	}
	if start {
		r.startedGen.Store(gen)
	}

	now := time.Now()
	t.pools, t.gen, t.prune = pools, gen, true
	t.checks, t.others = map[string]*check{}, nil
	t.images = map[string]dispatch.ImageResult{} // the upsert can reset an image result
	for i := range pools {
		p := &pools[i]
		c := &check{pool: p.name, sum: p.sum, name: checkName(p.sum), current: true, in: p,
			state: model.PoolCheckPending, phase: phaseWait, due: now}
		t.checks[p.name] = c
	}
	for _, rw := range rows {
		c := t.checks[rw.pool]
		if c == nil || c.sum != rw.sum {
			if rw.state != model.PoolCheckRunning {
				continue
			}
			c = &check{pool: rw.pool, sum: rw.sum, name: checkName(rw.sum)}
			t.others = append(t.others, c)
		}
		c.known, c.state, c.attempts = true, rw.state, rw.attempts
		switch rw.state {
		case model.PoolCheckPending:
			c.phase, c.due = phaseWait, now
		case model.PoolCheckError:
			// Spec 5.16.6: a leader change continues the retries from attempts.
			t.afterError(c, now.Add(-rw.finishedAge))
		case model.PoolCheckRunning:
			c.phase, c.since = phaseRunning, now.Add(-rw.startedAge)
		default: // passed, failed: no new check (Spec 5.16.3)
			c.phase = phaseIdle
		}
	}

	// Spec 5.16.6: the first row of the table that matches decides.
	podNames := map[string]bool{}
	adopted := map[string]bool{}
	for i := range pods.Items {
		pod := &pods.Items[i]
		podNames[pod.Name] = true
		if c := t.runningFor(pod); c != nil {
			adopted[pod.Name] = true
			t.r.log.Info("configuration check Pod adopted", "pool", c.pool, "pod", pod.Name)
			continue
		}
		t.r.log.Info("configuration check Pod without a running row: delete", "pod", pod.Name)
		t.addCleanup(ctx, pod.Name, pod.Labels[jobpod.LabelPool], now)
	}
	for i := range secrets.Items {
		s := &secrets.Items[i]
		switch {
		case !podNames[s.Name]:
			t.r.log.Info("configuration check Secret without a Pod: delete", "secret", s.Name)
			t.addCleanup(ctx, s.Name, s.Labels[jobpod.LabelPool], now)
		case adopted[s.Name] && len(s.OwnerReferences) == 0:
			for j := range pods.Items {
				if pods.Items[j].Name == s.Name {
					t.patchOwner(ctx, &pods.Items[j])
				}
			}
		}
	}
	for _, c := range t.all() {
		if c.phase == phaseRunning && !adopted[c.name] {
			// Spec 5.16.6: a running row without a Pod is an error "pod lost".
			if err := t.finish(ctx, c, ending{state: model.PoolCheckError, message: msgPodLost}, now); err != nil {
				return err
			}
		}
	}
	for _, p := range r.cfg.Pools {
		if c := t.checks[p.Name]; c != nil {
			r.setMetric(p.Name, c.state)
		} else {
			r.setMetric(p.Name, model.PoolCheckPending) // no checksum: no row (Spec 7.4: pending)
		}
	}
	return nil
}

// runningFor returns the check in phaseRunning that owns the Pod: the
// running row of its pool label whose checksum starts with the 16
// characters of the Pod name (Spec 5.16.6).
func (t *term) runningFor(pod *corev1.Pod) *check {
	for _, c := range t.all() {
		if c.phase == phaseRunning && c.pool == pod.Labels[jobpod.LabelPool] && c.name == pod.Name {
			return c
		}
	}
	return nil
}

// all returns the current checks and the others.
func (t *term) all() []*check {
	out := make([]*check, 0, len(t.checks)+len(t.others))
	for _, p := range t.pools {
		out = append(out, t.checks[p.name])
	}
	return append(out, t.others...)
}

// pass is one run of the loop: the waits of the deletes, the watch of each
// running Pod, and the creates that are due.
func (t *term) pass(ctx context.Context) error {
	now := time.Now()
	t.cleanupPass(ctx, now)
	for _, c := range t.all() {
		if c.phase != phaseRunning {
			continue
		}
		if err := t.watch(ctx, c, now); err != nil {
			return err
		}
	}
	t.others = slices.DeleteFunc(t.others, func(c *check) bool { return c.phase != phaseRunning })
	if err := t.writeImages(ctx); err != nil {
		return err
	}
	if t.prune {
		if err := t.pruneRows(ctx); err != nil {
			if errors.Is(err, leader.ErrNotLeader) {
				return err
			}
			t.r.log.Warn("configuration check: delete of old rows failed; new try at the next pass", "error", err)
		}
	}
	for _, p := range t.pools {
		c := t.checks[p.name]
		if c.phase != phaseWait || now.Before(c.due) || t.busy(c.pool) {
			continue
		}
		// Spec 5.16.2: a pool whose image does not pass the check of Spec
		// 5.3.2 gets no configuration check.
		if !t.r.images.Supported(c.pool) {
			continue
		}
		// Spec 5.10.5: a Pod create only while the lease is valid with the margin.
		if t.r.lease != nil && !t.r.lease.ValidFor(leader.CreateMargin) {
			continue
		}
		if err := t.create(ctx, c, now); err != nil {
			return err
		}
	}
	return nil
}

// pruneRows deletes, in one fenced transaction, each pool_check row whose
// checksum is not the current checksum of its pool and each row of a pool
// that the configuration does not have, once no check Pod of that row runs
// (Spec 5.16.3, D-4). A row is kept while its state is running, while its
// check is running in this term, and while the delete of its Pod and Secret
// waits. The cleanup of Spec 3.6 keeps its bound of 10 rows for each pool.
//
// Design choice: a pool of the configuration whose checksum could not be
// computed (see computePools) keeps its rows: its current checksum is not
// known.
func (t *term) pruneRows(ctx context.Context) error {
	current := map[string]string{}
	for _, p := range t.pools {
		current[p.name] = p.sum
	}
	configured := map[string]bool{}
	for _, p := range t.r.cfg.Pools {
		configured[p.Name] = true
	}
	live := map[string]bool{} // check names with objects or a running check
	for name := range t.cleanups {
		live[name] = true
	}
	for _, c := range t.all() {
		if c.phase == phaseRunning {
			live[c.name] = true
		}
	}
	stale := func(pool, sum string) bool {
		if !configured[pool] {
			return true
		}
		cur, ok := current[pool]
		return ok && cur != sum
	}
	var deleted int64
	err := t.r.fenced(ctx, t.f, func(tx pgx.Tx) error {
		rows, err := readIdleRows(ctx, tx)
		if err != nil {
			return err
		}
		deleted = 0
		for _, k := range rows {
			if !stale(k.pool, k.sum) || live[checkName(k.sum)] {
				continue
			}
			n, err := deleteIdleRow(ctx, tx, k.pool, k.sum)
			if err != nil {
				return err
			}
			deleted += n
		}
		return nil
	})
	if err != nil {
		return err
	}
	t.prune = false
	if deleted > 0 {
		t.r.log.Info("configuration check: rows of old checksums or removed pools deleted", "rows", deleted)
	}
	return nil
}

// busy reports whether a check object of the pool still exists: at most one
// check runs at a time for each pool (Spec 5.16.1).
func (t *term) busy(pool string) bool {
	for _, cl := range t.cleanups {
		if cl.pool == pool {
			return true
		}
	}
	for _, c := range t.others {
		if c.pool == pool && c.phase == phaseRunning {
			return true
		}
	}
	return false
}

// create makes the Secret and the Pod of one attempt (Spec 5.16.4: the
// order of Spec 5.2.6: Secret, Pod, then the patch) and writes running.
// It returns only a fence error.
func (t *term) create(ctx context.Context, c *check, now time.Time) error {
	r := t.r
	sec, err := jobpod.BuildCheckSecret(jobpod.CheckSecret{Pool: c.pool, Checksum: c.sum, Config: c.in.checkCfg})
	if err != nil {
		t.buildFailed(c, err, now)
		return nil
	}
	pod, err := jobpod.BuildCheckPod(jobpod.CheckPod{
		Pool: c.pool, Checksum: c.sum, Epoch: t.f.Epoch, Image: c.in.image,
		SizeS: r.cfg.Limits.Classes["s"], TerminationGrace: r.cfg.Limits.JobTerminationGrace,
	})
	if err != nil {
		t.buildFailed(c, err, now)
		return nil
	}
	if !c.known {
		// Spec 5.16.3: no row, insert a row with the state pending.
		var state model.PoolCheckState
		var attempts int
		err := r.fenced(ctx, t.f, func(tx pgx.Tx) error {
			var err error
			state, attempts, err = insertRow(ctx, tx, c.pool, c.sum)
			return err
		})
		if err != nil {
			return t.dbErr(c, "insert the row", err, now)
		}
		c.known, c.state, c.attempts = true, state, attempts
		r.setMetric(c.pool, c.state)
		if state != model.PoolCheckPending && state != model.PoolCheckError {
			c.phase = phaseIdle
			return nil
		}
	}

	secrets := r.client.CoreV1().Secrets(jobpod.Namespace)
	_, err = secrets.Create(ctx, sec, metav1.CreateOptions{})
	r.observe(dispatch.KubeVerbCreate, "secrets", err)
	if err != nil {
		t.createFailed(ctx, c, "Secret", err, now)
		return nil
	}
	// Spec 5.10.5: check the lease again just before the Pod create. The
	// cleanup deletes the Secret; busy keeps the pool until it is gone.
	if r.lease != nil && !r.lease.ValidFor(leader.CreateMargin) {
		r.log.Info("configuration check: the lease margin ended before the Pod create; new try later", "pool", c.pool)
		t.addCleanup(ctx, c.name, c.pool, now)
		c.due = now.Add(r.t.CreateRetry)
		return nil
	}
	created, err := r.client.CoreV1().Pods(jobpod.Namespace).Create(ctx, pod, metav1.CreateOptions{})
	r.observe(dispatch.KubeVerbCreate, "pods", err)
	if err != nil {
		t.createFailed(ctx, c, "Pod", err, now)
		return nil
	}
	t.patchOwner(ctx, created)

	var attempts int
	err = r.fenced(ctx, t.f, func(tx pgx.Tx) error {
		var err error
		attempts, err = markRunning(ctx, tx, c.pool, c.sum)
		return err
	})
	if err != nil {
		if errors.Is(err, leader.ErrNotLeader) {
			// The next leader deletes the Pod: it has no running row (Spec 5.16.6).
			return err
		}
		t.addCleanup(ctx, c.name, c.pool, now)
		return t.dbErr(c, "write running", err, now)
	}
	c.state, c.attempts = model.PoolCheckRunning, attempts
	c.phase, c.since, c.seenRunning = phaseRunning, now, false
	r.setMetric(c.pool, c.state)
	r.log.Info("configuration check started", "pool", c.pool, "pod", c.name, "attempt", attempts)
	return nil
}

// dbErr handles a database error of a write before the Pod watch: a fence
// error ends the term; another error gives a new try after CreateRetry.
func (t *term) dbErr(c *check, what string, err error, now time.Time) error {
	if errors.Is(err, leader.ErrNotLeader) {
		return err
	}
	t.r.log.Warn("configuration check: database write failed; new try later", "pool", c.pool, "step", what, "error", err)
	c.due = now.Add(t.r.t.CreateRetry)
	return nil
}

// buildFailed: the builder refused the objects. This is a Plumbline bug,
// as an object that is not valid (Spec 5.16.5): count create-failed and try
// again after CreateRetry.
func (t *term) buildFailed(c *check, err error, now time.Time) {
	t.r.log.Error("configuration check objects cannot be built", "pool", c.pool, "error", err)
	t.r.m.Dispatch.WithLabelValues(c.pool, "create-failed").Inc()
	c.due = now.Add(t.r.t.CreateRetry)
}

// createFailed is the table "Create failure of the Secret or the Pod" of
// Spec 5.16.5: delete the Secret, if it exists, and try again after
// CreateRetry. The row keeps its state and attempts; it never gets error
// for a create (ADR-025). An admission denial or an object that is not
// valid also counts the dispatch result create-failed of the pool.
//
// Design choice: an answer AlreadyExists (an object of an earlier attempt
// exists) deletes the Pod and the Secret of the name and waits until both
// are gone; it is not counted as create-failed. Each other refusal deletes
// the same two objects, which also covers a Pod that does not exist.
func (t *term) createFailed(ctx context.Context, c *check, kind string, err error, now time.Time) {
	log := t.r.log.With("pool", c.pool, "object", kind, "error", err)
	switch {
	case dispatch.IsQuotaRefusal(err):
		log.Info("configuration check create refused by the ResourceQuota; new try later")
	case dispatch.IsAPIUnavailable(err):
		log.Warn("configuration check create failed: the API server is not available; new try later")
	case apierrors.IsAlreadyExists(err):
		log.Warn("configuration check create: the object exists; delete and new try later")
	default:
		log.Error("configuration check create refused (admission denial or object not valid); new try later")
		t.r.m.Dispatch.WithLabelValues(c.pool, "create-failed").Inc()
	}
	t.addCleanup(ctx, c.name, c.pool, now)
	c.due = now.Add(t.r.t.CreateRetry)
}

// patchOwner sets the ownerReference of the Secret to the Pod (Spec 5.2.6).
// A failed patch is logged only: the controller deletes the Secret itself.
func (t *term) patchOwner(ctx context.Context, pod *corev1.Pod) {
	patch, err := jobpod.OwnerPatch(pod)
	if err == nil {
		_, err = t.r.client.CoreV1().Secrets(jobpod.Namespace).Patch(ctx, pod.Name, types.MergePatchType, patch, metav1.PatchOptions{})
		t.r.observe(dispatch.KubeVerbPatch, "secrets", err)
	}
	if err != nil {
		t.r.log.Warn("configuration check: ownerReference patch of the Secret failed", "secret", pod.Name, "error", err)
	}
}

// watch reads the Pod of a running check and writes the result when the
// attempt ended (Spec 5.16.5). It returns only a fence error.
func (t *term) watch(ctx context.Context, c *check, now time.Time) error {
	pod, err := t.pods.Get(c.name)
	if apierrors.IsNotFound(err) {
		// The cache can miss a Pod that was just created: ask the API server.
		pod, err = t.r.client.CoreV1().Pods(jobpod.Namespace).Get(ctx, c.name, metav1.GetOptions{})
		t.r.observe(dispatch.KubeVerbGet, "pods", err)
		if apierrors.IsNotFound(err) {
			return t.finish(ctx, c, ending{state: model.PoolCheckError, message: msgPodDeleted}, now)
		}
	}
	if err != nil {
		t.r.log.Warn("configuration check: Pod read failed", "pool", c.pool, "pod", c.name, "error", err)
		return nil
	}
	end, ended := podEnd(pod)
	if !ended {
		if pod.Status.Phase == corev1.PodRunning {
			c.seenRunning = true
		}
		end, ended = openEnd(pod, now.Sub(c.since), t.r.cfg.Limits.MaxPending, t.r.t.EndAfter, c.seenRunning)
	}
	if !ended {
		return nil
	}
	return t.finish(ctx, c, end, now)
}

// finish writes the result of the attempt in one fenced transaction (Spec
// 5.16.5), then deletes the Pod and the Secret and sets the retry of an
// error (Spec 5.16.6). It returns only a fence error; after another error
// the check stays running and the next pass writes again.
func (t *term) finish(ctx context.Context, c *check, end ending, now time.Time) error {
	r := t.r
	var attempts int
	err := r.fenced(ctx, t.f, func(tx pgx.Tx) error {
		var err error
		attempts, err = finish(ctx, tx, c.pool, c.sum, end)
		return err
	})
	switch {
	case errors.Is(err, leader.ErrNotLeader):
		return err
	case errors.Is(err, errRowChanged):
		r.log.Warn("configuration check: the row is no longer running; result dropped", "pool", c.pool, "state", end.state)
		c.phase = phaseIdle
		t.addCleanup(ctx, c.name, c.pool, now)
		return nil
	case err != nil:
		r.log.Warn("configuration check: result write failed; new try at the next pass", "pool", c.pool, "error", err)
		return nil
	}
	c.state, c.attempts = end.state, attempts
	log := r.log.With("pool", c.pool, "state", end.state, "attempt", attempts)
	if end.exit != nil {
		log = log.With("exit_code", *end.exit)
	}
	log.Info("configuration check ended")
	t.addCleanup(ctx, c.name, c.pool, now)
	c.phase = phaseIdle
	if !c.current {
		return nil
	}
	r.setMetric(c.pool, c.state)
	if end.state == model.PoolCheckError {
		t.afterError(c, now)
	}
	return nil
}

// afterError sets the retry of an error row whose attempt ended at ended
// (Spec 5.16.6). Only the row of the current checksum gets retries.
func (t *term) afterError(c *check, ended time.Time) {
	c.phase = phaseIdle
	if !c.current {
		return
	}
	if d, ok := t.r.retryDelay(c.attempts); ok {
		c.phase, c.due = phaseWait, ended.Add(d)
		return
	}
	t.r.log.Warn("configuration check: no retry left; the state stays error until the next start or a new checksum", "pool", c.pool, "attempts", c.attempts)
}

// addCleanup starts the delete of the Pod and the Secret of name.
func (t *term) addCleanup(ctx context.Context, name, pool string, now time.Time) {
	if _, ok := t.cleanups[name]; ok {
		return
	}
	cl := &cleanup{name: name, pool: pool, since: now, repeat: now.Add(t.r.t.CleanupWait)}
	t.cleanups[name] = cl
	cl.deleted = t.deleteObjects(ctx, name, nil)
}

// cleanupPass waits until the Pod and the Secret of each cleanup are gone
// (Spec 5.10.2). After the limit, it repeats the delete each CleanupRepeat
// and logs a warning at each repeat.
//
// Design choice: the repeats delete the Pod with gracePeriodSeconds 0, as for
// a lost node (Spec 5.10.4); a check Pod holds no secret value.
func (t *term) cleanupPass(ctx context.Context, now time.Time) {
	for name, cl := range t.cleanups {
		if !cl.deleted {
			cl.deleted = t.deleteObjects(ctx, name, nil)
		}
		if t.gone(ctx, name) {
			delete(t.cleanups, name)
			t.prune = true // the row of the objects can now go (Spec 5.16.3)
			continue
		}
		if now.Before(cl.repeat) {
			continue
		}
		t.r.log.Warn("configuration check objects still exist after the delete; delete again", "name", name, "since", cl.since)
		cl.deleted = t.deleteObjects(ctx, name, new(int64(0)))
		cl.repeat = now.Add(t.r.t.CleanupRepeat)
	}
}

// deleteObjects deletes the Pod and the Secret of name. It reports whether
// both calls got an answer (deleted or not found).
func (t *term) deleteObjects(ctx context.Context, name string, grace *int64) bool {
	ok := true
	err := t.r.client.CoreV1().Pods(jobpod.Namespace).Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: grace})
	t.r.observe(dispatch.KubeVerbDelete, "pods", err)
	if err != nil && !apierrors.IsNotFound(err) {
		t.r.log.Warn("configuration check Pod delete failed", "pod", name, "error", err)
		ok = false
	}
	err = t.r.client.CoreV1().Secrets(jobpod.Namespace).Delete(ctx, name, metav1.DeleteOptions{})
	t.r.observe(dispatch.KubeVerbDelete, "secrets", err)
	if err != nil && !apierrors.IsNotFound(err) {
		t.r.log.Warn("configuration check Secret delete failed", "secret", name, "error", err)
		ok = false
	}
	return ok
}

// gone reports whether the Pod and the Secret of name are gone from the
// Kubernetes API.
func (t *term) gone(ctx context.Context, name string) bool {
	_, err := t.r.client.CoreV1().Pods(jobpod.Namespace).Get(ctx, name, metav1.GetOptions{})
	t.r.observe(dispatch.KubeVerbGet, "pods", err)
	if !apierrors.IsNotFound(err) {
		return false
	}
	_, err = t.r.client.CoreV1().Secrets(jobpod.Namespace).Get(ctx, name, metav1.GetOptions{})
	t.r.observe(dispatch.KubeVerbGet, "secrets", err)
	return apierrors.IsNotFound(err)
}

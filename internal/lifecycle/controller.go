package lifecycle

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/semaphore"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	corelisters "k8s.io/client-go/listers/core/v1"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
)

// Controller is the lifecycle controller. It implements dispatch.Starter
// and Launcher. Start may run in the dispatcher goroutine while Run runs;
// all shared state is behind mu.
type Controller struct {
	o     Options
	t     Timings
	rules *rules.Resolver

	mu       sync.Mutex
	jobs     map[uuid.UUID]*jobState // the tracked jobs of the term
	inflight map[uuid.UUID]bool      // jobs inside Start: adoption leaves them alone
	term     *term
	wake     Waker
	bot      *platform.Bot
	adopted  map[int64]chan struct{} // by fence epoch; see Adopted
	// seq counts the changes of the in-memory state of the jobs: each start
	// and end of a Start or Launch and each untrack. While an adoption runs
	// (adopting > 0), touched holds the seq of the last change of each job;
	// see adoptSeq.
	seq      uint64
	adopting int
	touched  map[uuid.UUID]uint64
	// The parts that all log captures share (Spec 5.11.1): the room of
	// captureBytes for the text that they hold, the captureStores places for
	// a store, and the encoder of their chunks.
	logRoom   *semaphore.Weighted
	logStores *semaphore.Weighted
	chunkEnc  *logstore.ChunkEncoder
	// revokes tracks the revokes in back-off for StopRevokes (Spec 5.5.3).
	revokes *revokeSet
}

// Adopted returns a channel that is closed when Run of the term with this
// fence epoch has done its first adoption, or has ended. Spec 10.1.1 rule
// 7: after a take, the new leader attaches to each job Pod, "then it starts
// dispatch"; the role wiring starts the dispatcher after this channel.
//
// Design choice: a failed first adoption (not a fence failure) also closes
// the channel; the resync of Run repeats the adoption.
func (c *Controller) Adopted(epoch int64) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.adoptedLocked(epoch)
}

func (c *Controller) adoptedLocked(epoch int64) chan struct{} {
	if c.adopted == nil {
		c.adopted = map[int64]chan struct{}{}
	}
	ch, ok := c.adopted[epoch]
	if !ok {
		ch = make(chan struct{})
		c.adopted[epoch] = ch
	}
	return ch
}

// markAdopted closes the channel of Adopted for this epoch once.
func (c *Controller) markAdopted(epoch int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.adoptedLocked(epoch)
	select {
	case <-ch:
	default:
		close(ch)
	}
}

var (
	_ dispatch.Starter = (*Controller)(nil)
	_ Launcher         = (*Controller)(nil)
)

// term is one leader term of Run.
type term struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	f      queue.Fence
	// pods is the store of the Pod watch of the term (refreshPod).
	pods corelisters.PodLister
	wg   sync.WaitGroup
	// closed is set under Controller.mu when Run starts to end the term,
	// before t.wg.Wait. Each t.wg.Go from outside the goroutines of the term
	// (the dispatcher's Start, the adoption) runs under Controller.mu after a
	// check of closed, so no Add comes concurrently with or after the Wait.
	closed bool
}

// fail ends the term after a failed fence (Spec 3.4.3: the caller stops all
// leader work).
func (t *term) fail(err error) {
	if errors.Is(err, queue.ErrNotLeader) {
		t.cancel(queue.ErrNotLeader)
	}
}

// SetWaker sets the dispatcher to wake at each job end (Spec 3.3.7). The
// wiring calls it after dispatch.New, which takes the controller as its
// Starter.
func (c *Controller) SetWaker(w Waker) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wake = w
}

func (c *Controller) wakeDispatcher() {
	c.mu.Lock()
	w := c.wake
	c.mu.Unlock()
	if w != nil {
		w.Wake()
	}
}

// jobState is the in-memory state of one tracked job. The tokens live only
// here and in the job Secret, never in PostgreSQL (ADR-008).
type jobState struct {
	job     ClaimedJob
	id      uuid.UUID
	podName string
	// podUID is the UID of the Pod that Start created or that the adoption
	// found; empty while not known. Set before the job is tracked.
	podUID types.UID

	mu      sync.Mutex
	tokens  []platform.JobToken // the job token first, then the preset token
	secrets [][]byte            // the redact lines (Spec 5.11.1)
	// kvUser: the attempt has or can have the Valkey user plb-job-<jobId>;
	// endCredentials deletes it once (Spec 6.3).
	kvUser bool
	// kvDomain is the trust domain of the job that step 4 sent to
	// KVUsers.Create (also when the create failed) or, while depot-kv is
	// down, to KVUsers.Started, for KVUsers.JobEnded at the end of the Pod
	// (Spec 6.7 cold-L1 rule).
	kvDomain string
	// measured: Governance.BeforePod ran for the attempt; an end without a
	// Pod calls Governance.DropBefore once (dropBefore).
	measured bool
	state    model.JobState // the row state as this controller knows it
	// pendingStarting is the write starting that failed in launch; the
	// supervisor writes it again (Spec 3.3.6).
	pendingStarting *queue.Starting
	createdAt       time.Time   // Pod create, or the Pod creation time at adoption
	pod             *corev1.Pod // the newest Pod of the watch
	gone            bool        // the watch saw the delete of the Pod
	watched         bool        // onPod stored an event of the Pod (refreshPod)
	ourDelete       bool        // this controller deleted the Pod
	running         bool        // MarkRunning done (or the row was running)
	startedAt       time.Time
	stop            CancelReason // a stop that the supervisor must do
	nodeLost        bool         // checkNodes found the node of the Pod lost (Spec 5.10.4)
	conflict        bool         // a create got 409: an old object of the job existed (Spec 5.10.2)
	cancelReq       model.CancelRequestReason
	firstLine       time.Time
	capture         *capture
	ending          bool // one step ends the job; the others stay out
	done            chan struct{}

	kick chan struct{}
}

func newJobState(job ClaimedJob, id uuid.UUID) *jobState {
	return &jobState{
		job: job, id: id, podName: "plumbline-job-" + job.ID,
		kick: make(chan struct{}, 1), done: make(chan struct{}),
	}
}

// ofAttempt reports whether pod is the Pod of the tracked attempt. The
// next attempt uses the same Pod name (Spec 5.10.2), so a lagging watch can
// still deliver the Pod of the earlier attempt, or its delete; only the
// objects of the current attempt are handled (Spec 5.10.5). Each job Pod
// has the annotation of its attempt (Spec 5.2.2); once the UID of the Pod
// of this attempt is known, a Pod with another UID (an old object of the
// job) is no match either.
func (js *jobState) ofAttempt(pod *corev1.Pod) bool {
	if pod.Annotations[jobpod.AnnotAttempt] != strconv.Itoa(js.job.Attempt) {
		return false
	}
	return js.podUID == "" || pod.UID == js.podUID
}

func (js *jobState) poke() {
	select {
	case js.kick <- struct{}{}:
	default:
	}
}

// isNodeLost reports whether checkNodes found the node of the Pod lost.
func (js *jobState) isNodeLost() bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.nodeLost
}

// claimEnd reports whether the caller is the one step that ends the job.
func (js *jobState) claimEnd() bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	if js.ending {
		return false
	}
	js.ending = true
	return true
}

// takeTokens returns the tokens and forgets them, so each token is revoked once.
func (js *jobState) takeTokens() []platform.JobToken {
	js.mu.Lock()
	defer js.mu.Unlock()
	t := js.tokens
	js.tokens = nil
	return t
}

func (c *Controller) currentTerm() *term {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.term
}

func (c *Controller) tracked(id uuid.UUID) *jobState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.jobs[id]
}

// setInflight marks a job inside Start or Launch; the adoption leaves it
// alone. Each change counts as a change of the job for adoptSeq.
func (c *Controller) setInflight(id uuid.UUID, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if on {
		c.inflight[id] = true
	} else {
		delete(c.inflight, id)
	}
	c.touchLocked(id)
}

// touchLocked records a change of the in-memory state of the job. c.mu is held.
func (c *Controller) touchLocked(id uuid.UUID) {
	c.seq++
	if c.adopting > 0 {
		if c.touched == nil {
			c.touched = map[uuid.UUID]uint64{}
		}
		c.touched[id] = c.seq
	}
}

// adoptSeq starts one adoption and returns the seq before its snapshot of
// the active rows. The rows of the snapshot can be stale when the adoption
// acts on them: a Start can release a claim and the dispatcher claim the
// row again with the same attempt, or a conclude can retry the row and the
// dispatcher claim the next attempt (Spec 5.10.6: "Only the jobs of this
// term are tracked"; a claimed row inside Start is left alone). A job with
// a change after the snapshot (skipLocked) is left to the next resync. The
// caller calls adoptDone at the end.
func (c *Controller) adoptSeq() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.adopting++
	return c.seq
}

// adoptDone ends one adoption. touched is needed only while an adoption
// runs, so it stays bounded.
func (c *Controller) adoptDone() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.adopting--; c.adopting == 0 {
		clear(c.touched)
	}
}

// skipLocked reports whether the adoption with the snapshot at seq0 must
// leave the job alone: it is inside Start, tracked, or changed after the
// snapshot. c.mu is held.
func (c *Controller) skipLocked(id uuid.UUID, seq0 uint64) bool {
	return c.inflight[id] || c.jobs[id] != nil || c.touched[id] > seq0
}

func (c *Controller) skip(id uuid.UUID, seq0 uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.skipLocked(id, seq0)
}

// liveTermLocked returns the running term of the epoch, or nil when no term
// runs, it has another epoch (Spec 5.10.5) or it is closing. c.mu is held.
func (c *Controller) liveTermLocked(epoch int64) *term {
	t := c.term
	if t == nil || t.closed || t.f.Epoch != epoch {
		return nil
	}
	return t
}

// sameInfo reports whether js and o have the same series of plumbline_job_info.
func (js *jobState) sameInfo(o *jobState) bool {
	return js.podName == o.podName && js.job.ID == o.job.ID && js.job.SizeClass == o.job.SizeClass
}

// addLocked adds the job to the tracked jobs. c.mu is held.
func (c *Controller) addLocked(js *jobState) {
	c.jobs[js.id] = js
	c.o.Metrics.JobInfo.WithLabelValues(js.podName, js.job.ID, js.job.SizeClass).Set(1)
}

// track adds the job and starts its supervisor in the running term. It
// returns that term, or nil and adds nothing when no term runs or the term
// has another epoch than the job (Spec 5.10.5): a Start whose term ended
// during the creates must not leave a state without a supervisor, which
// would hide the row from the adoption of a later term (Spec 5.10.6).
func (c *Controller) track(js *jobState) *term {
	return c.trackWith(js, func(t *term) { c.supervise(t, js) })
}

// trackWith is track with run in place of the supervisor: the check of the
// term, the add and the t.wg.Go are one section under c.mu.
func (c *Controller) trackWith(js *jobState, run func(t *term)) *term {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.liveTermLocked(js.job.Epoch)
	if t == nil {
		return nil
	}
	c.addLocked(js)
	t.wg.Go(func() { run(t) })
	return t
}

// reserve adds a job of the adoption with the snapshot at seq0 to the
// tracked jobs of t, without a goroutine yet, unless skipLocked or the
// term is not t or is closing. The check and the add are one section under
// c.mu, so a Start that begins later sees the job tracked. runIn then starts
// the work of the job.
func (c *Controller) reserve(t *term, js *jobState, seq0 uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.liveTermLocked(js.job.Epoch) != t || c.skipLocked(js.id, seq0) {
		return false
	}
	c.addLocked(js)
	return true
}

// runIn starts run for a reserved job in t. When t is closing, it drops the
// job and reports false.
func (c *Controller) runIn(t *term, js *jobState, run func()) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.jobs[js.id] != js {
		return false
	}
	if c.term != t || t.closed {
		c.dropLocked(js.id, js)
		return false
	}
	t.wg.Go(run)
	return true
}

// dropLocked removes a tracked job without an end: its term ended. c.mu is held.
func (c *Controller) dropLocked(id uuid.UUID, js *jobState) {
	delete(c.jobs, id)
	c.o.Metrics.JobInfo.DeleteLabelValues(js.podName, js.job.ID, js.job.SizeClass)
}

// untrack removes the job at its end and ends its series of plumbline_job_info.
//
// Spec 10.4.5: the series ends when the job ends. A retry keeps the job ID
// and the Pod name, and the dispatcher can start the next attempt while
// the conclude of this one still runs (Spec 5.10.2). The next attempt is
// then tracked in place of js, and its series can have the labels of js.
// Thus, the series of js ends only if no tracked attempt has the same
// labels. The check and the delete are under c.mu, as the set in addLocked.
func (c *Controller) untrack(js *jobState) {
	c.mu.Lock()
	if c.jobs[js.id] == js {
		delete(c.jobs, js.id)
	}
	c.touchLocked(js.id)
	if cur := c.jobs[js.id]; cur == nil || !cur.sameInfo(js) {
		c.o.Metrics.JobInfo.DeleteLabelValues(js.podName, js.job.ID, js.job.SizeClass)
	}
	c.mu.Unlock()
	select {
	case <-js.done:
	default:
		close(js.done)
	}
}

// installationJobs is the number of tracked jobs of the installation plus
// the new job: the divisor of the installation scope (Spec 6.7).
//
// Design choice: the count comes from the jobs of this term in memory, not
// from a database read; adoption tracks each active job of the old leader.
func (c *Controller) installationJobs(inst int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 1
	for _, js := range c.jobs {
		if js.job.InstallationID == inst {
			n++
		}
	}
	return n
}

func (c *Controller) botFor(ctx context.Context) (platform.Bot, error) {
	c.mu.Lock()
	b := c.bot
	c.mu.Unlock()
	if b != nil {
		return *b, nil
	}
	nb, err := c.o.Bot.Bot(ctx)
	if err != nil {
		return platform.Bot{}, err
	}
	c.mu.Lock()
	c.bot = &nb
	c.mu.Unlock()
	return nb, nil
}

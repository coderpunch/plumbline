package lifecycle

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/dispatch"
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
	wg     sync.WaitGroup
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

	mu      sync.Mutex
	tokens  []platform.JobToken // the job token first, then the preset token
	secrets [][]byte            // the redact lines (Spec 5.11.1)
	state   model.JobState      // the row state as this controller knows it
	// pendingStarting is the write starting that failed in launch; the
	// supervisor writes it again (Spec 3.3.6).
	pendingStarting *queue.Starting
	createdAt       time.Time   // Pod create, or the Pod creation time at adoption
	pod             *corev1.Pod // the newest Pod of the watch
	gone            bool        // the watch saw the delete of the Pod
	ourDelete       bool        // this controller deleted the Pod
	running         bool        // MarkRunning done (or the row was running)
	startedAt       time.Time
	stop            CancelReason // a stop that the supervisor must do
	nodeLost        bool         // checkNodes found the node of the Pod lost (Spec 5.10.4)
	cancelReq       model.CancelRequestReason
	firstLine       time.Time
	capture         *capture
	ending          bool  // one step ends the job; the others stay out
	term            *term // the term whose supervisor drives the job
	done            chan struct{}

	kick chan struct{}
}

func newJobState(job ClaimedJob, id uuid.UUID) *jobState {
	return &jobState{
		job: job, id: id, podName: "plumbline-job-" + job.ID,
		kick: make(chan struct{}, 1), done: make(chan struct{}),
	}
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

func (c *Controller) busy(id uuid.UUID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inflight[id] || c.jobs[id] != nil
}

func (c *Controller) setInflight(id uuid.UUID, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if on {
		c.inflight[id] = true
	} else {
		delete(c.inflight, id)
	}
}

// track adds the job and starts its supervisor if a term runs. A job that
// Start adds before Run starts its term gets its supervisor at the start of
// the term.
func (c *Controller) track(js *jobState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.jobs[js.id] = js
	if c.term != nil {
		c.superviseLocked(c.term, js)
	}
	c.o.Metrics.JobInfo.WithLabelValues(js.podName, js.job.ID, js.job.SizeClass).Set(1)
}

// superviseLocked starts the supervisor of the job in the term t. c.mu is held.
func (c *Controller) superviseLocked(t *term, js *jobState) {
	js.mu.Lock()
	js.term = t
	js.mu.Unlock()
	t.wg.Go(func() { c.supervise(t, js) })
}

// supervisedIn reports whether the job has its supervisor in the term t.
func (js *jobState) supervisedIn(t *term) bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.term == t
}

// untrack removes the job at its end and ends its series of plumbline_job_info.
func (c *Controller) untrack(js *jobState) {
	c.mu.Lock()
	if c.jobs[js.id] == js {
		delete(c.jobs, js.id)
	}
	c.mu.Unlock()
	c.o.Metrics.JobInfo.DeleteLabelValues(js.podName, js.job.ID, js.job.SizeClass)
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

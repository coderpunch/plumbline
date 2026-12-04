package leader

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// ElectorConfig configures the lease loop of one lease row (Spec 3.4.1).
type ElectorConfig struct {
	Store   Store
	Lease   string // LeaseController or LeaseEvents
	Holder  string // NewHolder, made one time at the process start
	Timings Timings
	Log     *slog.Logger // nil: no log
	// OnTake runs after each take, before Lead starts; OnEnd runs after the
	// term ended and Lead returned. Both are optional. The roles use them for
	// plumbline_leader, plumbline_leader_epoch and the leader metrics view
	// (Spec 10.4).
	//
	// Design choice: hooks instead of a metrics dependency, so that the
	// package leader does not depend on the metrics of one role.
	OnTake func(Term)
	OnEnd  func(Fence)
}

// LeaseElector is the Elector of Spec 3.4.1 on a Store.
type LeaseElector struct {
	cfg     ElectorConfig
	log     *slog.Logger
	running atomic.Bool

	mu      sync.Mutex
	leading bool
	fence   Fence
	lastOK  time.Time // send time of the last take or renewal that passed (monotonic)
}

var _ Elector = (*LeaseElector)(nil)

// ErrElectorRunning is the error of a second Run while the first runs.
var ErrElectorRunning = errors.New("leader: the elector runs already")

// NewElector checks the configuration and returns the elector.
func NewElector(c ElectorConfig) (*LeaseElector, error) {
	if c.Store == nil {
		return nil, errors.New("leader: elector without a store")
	}
	if !ValidLeaseName(c.Lease) || !ValidHolder(c.Holder) {
		return nil, ErrInvalidLease
	}
	if !c.Timings.Valid() {
		return nil, errors.New("leader: lease timings not valid (all positive, renewEvery below ttl)")
	}
	log := c.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &LeaseElector{cfg: c, log: log.With("lease", c.Lease)}, nil
}

// Current implements Elector. It returns false also when the local step-down
// time passed and the loop has not ended the term yet (Spec 3.4.1).
func (e *LeaseElector) Current() (Fence, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.leading || !time.Now().Before(e.lastOK.Add(e.cfg.Timings.StepDown())) {
		return Fence{}, false
	}
	return e.fence, true
}

// ValidFor implements Elector: the lease is valid by the local monotonic
// clock until the send time of the last renewal that passed plus the TTL
// (Spec 3.4.2, Spec 5.10.5).
func (e *LeaseElector) ValidFor(margin time.Duration) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.leading && time.Now().Add(margin).Before(e.lastOK.Add(e.cfg.Timings.TTL))
}

// Run implements Elector. It returns nil when ctx ends.
func (e *LeaseElector) Run(ctx context.Context, h Handler) error {
	if !e.running.CompareAndSwap(false, true) {
		return ErrElectorRunning
	}
	defer e.running.Store(false)
	t := e.cfg.Timings
	first := true // Spec 3.4.6: the first take of the process
	for {
		if ctx.Err() != nil {
			return nil
		}
		sent := time.Now()
		tctx, cancel := context.WithTimeout(ctx, t.TakeEvery)
		tk, err := e.cfg.Store.Take(tctx, e.cfg.Lease, e.cfg.Holder, t.TTL)
		cancel()
		switch {
		case err != nil && ctx.Err() == nil:
			e.log.Warn("lease take failed", "error", err.Error())
		case tk != nil:
			term := Term{Take: *tk, Startup: StartupAllowed(first, *tk, t.TTL)}
			first = false
			e.lead(ctx, h, term, sent)
		}
		if !sleep(ctx, t.TakeEvery) {
			return nil
		}
	}
}

// lead runs one term: the handler in its own goroutine and the renewal loop
// here. sent is the send time of the take.
func (e *LeaseElector) lead(ctx context.Context, h Handler, term Term, sent time.Time) {
	t := e.cfg.Timings
	f := term.Fence
	e.mu.Lock()
	e.leading, e.fence, e.lastOK = true, f, sent
	e.mu.Unlock()
	e.log.Info("lease taken", "lease_epoch", f.Epoch, "startup", term.Startup)
	if e.cfg.OnTake != nil {
		e.cfg.OnTake(term)
	}

	termCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Lead(termCtx, term)
	}()

	lastOK := sent
	stepDown := time.NewTimer(time.Until(lastOK.Add(t.StepDown())))
	defer stepDown.Stop()
	// Spec 3.4.1, Spec 3.4.2: the renewals are counted from the send time
	// of the last take or renewal, not from the end of a slow take or of
	// OnTake. So each renewal gets one full interval before the step-down.
	// A zero or negative duration fires at once.
	renew := time.NewTimer(time.Until(lastOK.Add(t.RenewEvery)))
	defer renew.Stop()
	lost := false
	reason := ""
loop:
	for {
		select {
		case <-ctx.Done():
			reason = "stop"
			break loop
		case <-done:
			// Design choice: a handler that returns before its term ends
			// ends the term; the lease is released and the replica becomes
			// a follower.
			reason = "handler returned"
			break loop
		case <-stepDown.C:
			// Spec 3.4.1: no renewal passed within TTL minus one interval.
			reason = "step-down"
			break loop
		case <-renew.C:
			s := time.Now() // Spec 3.4.2: measure from the send time
			rctx, rcancel := context.WithDeadline(termCtx, lastOK.Add(t.StepDown()))
			_, ok, err := e.cfg.Store.Renew(rctx, f, t.TTL)
			rcancel()
			// The next renewal goes one interval after the send time of
			// this one, also after a failure.
			renew.Reset(time.Until(s.Add(t.RenewEvery)))
			if err != nil {
				if ctx.Err() == nil {
					e.log.Warn("lease renewal failed", "lease_epoch", f.Epoch, "error", err.Error())
				}
				continue
			}
			if !ok {
				// Spec 3.4.2: no row means that the replica lost the lease;
				// stop at once, do not wait for the step-down time.
				lost, reason = true, "lost"
				break loop
			}
			lastOK = s
			e.mu.Lock()
			e.lastOK = s
			e.mu.Unlock()
			stepDown.Reset(time.Until(s.Add(t.StepDown())))
		}
	}

	// Stop all leader work: first the local view, then the handler.
	e.mu.Lock()
	e.leading, e.fence = false, Fence{}
	e.mu.Unlock()
	cancel()
	<-done
	e.log.Info("lease term ended", "lease_epoch", f.Epoch, "reason", reason)
	if !lost {
		// Spec 3.4.2: release after the handler stopped, so that the standby
		// can take the lease at once. A release that fails or finds no row
		// is harmless: the lease then expires after its TTL.
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), t.RenewEvery)
		if err := e.cfg.Store.Release(rctx, f); err != nil {
			e.log.Warn("lease release failed", "lease_epoch", f.Epoch, "error", err.Error())
		}
		rcancel()
	}
	if e.cfg.OnEnd != nil {
		e.cfg.OnEnd(f)
	}
}

// sleep waits d or until ctx ends; it reports whether ctx is still live.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

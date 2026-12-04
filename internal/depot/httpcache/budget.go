package httpcache

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/coderpunch/plumbline/internal/config"
)

// ErrBudgetExceeded is the error of Acquire when the wait over the budget
// reached its end (Spec 6.6: then depot-http answers 429 budget-exceeded).
var ErrBudgetExceeded = errors.New("httpcache: the host budget wait reached depot.http.maxQueueWait")

// slotRetryAfter is the Retry-After of a request that waited for a
// concurrency slot until its end: the time to a free slot is not known.
//
// Design choice: 1 s, the minimum of Spec 6.6 ("Retry-After in whole
// seconds (at least 1)").
const slotRetryAfter = time.Second

// HostBudget is the Budget of Spec 6.6 "Per-host budgets": for each host a
// token bucket (requestsPerSecond, burst equal to the rate) and a
// concurrency cap (concurrency). Each replica enforces it alone. Only
// upstream requests call Acquire; hits take no token (FR-DEPOT-009).
type HostBudget struct {
	allow *Allowlist
	def   config.Budget
	now   func() time.Time

	mu    sync.Mutex
	hosts map[string]*hostLimiter
}

type hostLimiter struct {
	slots chan struct{}
	lim   *rate.Limiter // nil: no rate limit
}

// NewHostBudget returns the budgets of the allowlist; a host that is not on
// the allowlist gets def. now is the clock of the token buckets (the *At
// methods of rate.Limiter); nil is time.Now.
func NewHostBudget(a *Allowlist, def config.Budget, now func() time.Time) *HostBudget {
	if now == nil {
		now = time.Now
	}
	return &HostBudget{allow: a, def: def, now: now, hosts: map[string]*hostLimiter{}}
}

func (b *HostBudget) limiter(host string) *hostLimiter {
	b.mu.Lock()
	defer b.mu.Unlock()
	if l, ok := b.hosts[host]; ok {
		return l
	}
	bd := b.def
	if e := b.allow.Lookup(host); e != nil {
		bd = e.Budget
	}
	l := &hostLimiter{slots: make(chan struct{}, max(1, bd.Concurrency))}
	if bd.RequestsPerSecond > 0 {
		// Burst equal to the rate; a rate below 1 gets a burst of 1.
		l.lim = rate.NewLimiter(rate.Limit(bd.RequestsPerSecond), max(1, int(math.Ceil(bd.RequestsPerSecond))))
	}
	b.hosts[host] = l
	return l
}

// Acquire waits for a concurrency slot and then for a token of host until
// ctx ends. A token whose wait ends after the deadline of ctx is given back
// at once, and the answer carries that wait as retryAfter.
func (b *HostBudget) Acquire(ctx context.Context, host string) (func(), time.Duration, error) {
	l := b.limiter(host)
	// A free slot is taken first, also when ctx has ended: a select with
	// both cases ready picks one at random, so depot.http.maxQueueWait 0s
	// (a ctx that is done at once) would refuse about half of the requests
	// on a free budget. Spec 6.6 "Per-host budgets": the 429 comes only
	// after a wait over the budget.
	select {
	case l.slots <- struct{}{}:
	default:
		select {
		case l.slots <- struct{}{}:
		case <-ctx.Done():
			return nil, slotRetryAfter, ErrBudgetExceeded
		}
	}
	var once sync.Once
	release := func() { once.Do(func() { <-l.slots }) }
	if l.lim == nil {
		return release, 0, nil
	}
	now := b.now()
	r := l.lim.ReserveN(now, 1)
	if !r.OK() {
		release()
		return nil, slotRetryAfter, ErrBudgetExceeded
	}
	d := r.DelayFrom(now)
	if d <= 0 {
		return release, 0, nil
	}
	// The deadline of ctx is a wall-clock time; the delay of the bucket is
	// a duration, so a test clock of the buckets does not mix with it.
	if dl, ok := ctx.Deadline(); ok && d > time.Until(dl) {
		r.CancelAt(now)
		release()
		return nil, d, ErrBudgetExceeded
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return release, 0, nil
	case <-ctx.Done():
		r.CancelAt(b.now())
		release()
		return nil, max(slotRetryAfter, d), ErrBudgetExceeded
	}
}

var _ Budget = (*HostBudget)(nil)

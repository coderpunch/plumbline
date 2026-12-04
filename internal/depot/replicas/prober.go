package replicas

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// The rules of the dispatch gate depot-http (Spec 6.7 "Dispatch gates of the
// depot").
const (
	// ProbePeriod is the period of the /readyz checks (initial 10 s).
	ProbePeriod = 10 * time.Second
	// ProbeFailures is the number of failed checks in a row after which a
	// replica counts as down. The gate closes when each replica is down.
	ProbeFailures = 3
	// ProbeTimeout bounds one check. Design choice: Spec 6.7 gives no value;
	// one round must end inside one period.
	ProbeTimeout = 5 * time.Second
)

// ProbePath is the readiness path of port 8443 (Spec 6.6).
const ProbePath = "/readyz"

// ProberOptions are the settings of a Prober.
type ProberOptions struct {
	Set     Set
	RootCAs CAFunc
	// Dial is the test seam of the connection; nil is a net.Dialer.
	Dial DialFunc
	// Period and Timeout are test seams; 0 gives ProbePeriod and
	// ProbeTimeout.
	Period  time.Duration
	Timeout time.Duration
}

// Prober checks GET /readyz on port 8443 of each replica of the expected
// set and keeps the state of the gate depot-http (Spec 6.7):
//
//   - A replica without a DNS record, without an answer or with a status
//     other than 200 fails the check.
//   - The gate closes only when each replica of the expected set failed 3
//     checks in a row. It opens when one replica passes one check.
//   - The gate is closed from the start of Run (a leader term) until the
//     first round of checks ends.
//
// Design choice: M2 Q-21. At the start of Run each replica counts as failed
// 3 times. Thus the gate is open after the first round only when one
// replica passed, and a term whose first round fails stays closed.
//
// Only the leader runs the prober; the role wiring calls Run at each lease
// take with the context of the term.
type Prober struct {
	o ProberOptions

	open atomic.Bool

	mu       sync.Mutex
	failures []int // consecutive failures of each replica, by index
}

// NewProber returns a Prober with a closed gate. It does no I/O.
func NewProber(o ProberOptions) *Prober {
	if o.Period <= 0 {
		o.Period = ProbePeriod
	}
	if o.Timeout <= 0 {
		o.Timeout = ProbeTimeout
	}
	p := &Prober{o: o}
	p.reset()
	return p
}

// Ready reports whether the gate depot-http is open (dispatch.Depot.HTTPReady).
func (p *Prober) Ready() bool { return p.open.Load() }

func (p *Prober) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failures = make([]int, len(p.o.Set.Replicas))
	for i := range p.failures {
		p.failures[i] = ProbeFailures
	}
	p.open.Store(false)
}

// Run closes the gate, then runs one round at once and one round each
// period until ctx ends. At the end the gate is closed again: the next term
// starts closed.
func (p *Prober) Run(ctx context.Context) {
	p.reset()
	defer p.open.Store(false)
	t := time.NewTicker(p.o.Period)
	defer t.Stop()
	for {
		p.Round(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Round checks each replica in parallel once and updates the gate. A round
// that ends because ctx ended changes nothing.
func (p *Prober) Round(ctx context.Context) {
	reps := p.o.Set.Replicas
	passed := make([]bool, len(reps))
	var pool *x509.CertPool
	var caErr error = errors.New("replicas: no internal CA")
	if p.o.RootCAs != nil {
		pool, caErr = p.o.RootCAs()
	}
	if caErr == nil {
		var wg sync.WaitGroup
		for i, r := range reps {
			wg.Go(func() { passed[i] = p.check(ctx, pool, r) })
		}
		wg.Wait()
	}
	if ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	open := false
	for i, ok := range passed {
		if ok {
			p.failures[i] = 0
		} else if p.failures[i] < ProbeFailures {
			p.failures[i]++
		}
		if p.failures[i] < ProbeFailures {
			open = true
		}
	}
	p.open.Store(open)
}

// check is one GET /readyz of one replica; only 200 passes.
func (p *Prober) check(ctx context.Context, pool *x509.CertPool, r Replica) bool {
	t := newTransport(pool, r.Host, p.o.Dial)
	defer t.CloseIdleConnections()
	cctx, cancel := context.WithTimeout(ctx, p.o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, replicaURL(r, p.o.Set.MirrorPort, ProbePath), nil)
	if err != nil {
		return false
	}
	resp, err := t.RoundTrip(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == http.StatusOK
}

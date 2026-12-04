package leader

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeStore is a Store in memory with switches for the renewal result.
type fakeStore struct {
	mu        sync.Mutex
	epoch     int64
	held      bool
	prev      time.Time
	renewErr  error // returned by Renew while set
	renewLost bool  // Renew returns ok = false while set
	renews    int
	releases  []Fence
	takeDelay time.Duration
	// renewDelay is how long each Renew takes; a deadline before that
	// ends it with the context error.
	renewDelay time.Duration
	takeSent   []time.Time // send time of each Take
	renewSent  []time.Time // send time of each Renew
}

func (s *fakeStore) Take(_ context.Context, name, holder string, _ time.Duration) (*Take, error) {
	s.mu.Lock()
	s.takeSent = append(s.takeSent, time.Now())
	s.mu.Unlock()
	time.Sleep(s.takeDelay)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held {
		return nil, nil
	}
	s.held = true
	s.epoch++
	return &Take{Fence: Fence{Lease: name, Holder: holder, Epoch: s.epoch}, PreviousExpiry: s.prev, TakenAt: time.Now()}, nil
}

func (s *fakeStore) Renew(ctx context.Context, f Fence, _ time.Duration) (time.Time, bool, error) {
	s.mu.Lock()
	s.renews++
	s.renewSent = append(s.renewSent, time.Now())
	err, lost, delay := s.renewErr, s.renewLost, s.renewDelay
	s.mu.Unlock()
	if delay > 0 {
		select {
		case <-ctx.Done():
			return time.Time{}, false, ctx.Err()
		case <-time.After(delay):
		}
	}
	if err != nil {
		<-ctx.Done() // a renewal that hangs until its deadline
		return time.Time{}, false, err
	}
	if lost {
		s.mu.Lock()
		s.held = false
		s.mu.Unlock()
		return time.Time{}, false, nil
	}
	return time.Now().Add(time.Second), true, nil
}

func (s *fakeStore) Release(_ context.Context, f Fence) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releases = append(s.releases, f)
	s.held = false
	s.prev = time.Now()
	return nil
}

// recorder is a Handler that records its terms and checks that Lead
// returns before the next term starts.
type recorder struct {
	mu      sync.Mutex
	terms   []Term
	running int
	overlap bool
	started chan Term
	ended   chan Fence
}

func newRecorder() *recorder {
	return &recorder{started: make(chan Term, 16), ended: make(chan Fence, 16)}
}

func (r *recorder) Lead(ctx context.Context, term Term) {
	r.mu.Lock()
	r.running++
	if r.running > 1 {
		r.overlap = true
	}
	r.terms = append(r.terms, term)
	r.mu.Unlock()
	r.started <- term
	<-ctx.Done()
	time.Sleep(10 * time.Millisecond) // stop work in flight
	r.mu.Lock()
	r.running--
	r.mu.Unlock()
	r.ended <- term.Fence
}

func fastTimings() Timings {
	return Timings{TTL: 300 * time.Millisecond, RenewEvery: 50 * time.Millisecond, TakeEvery: 30 * time.Millisecond, LockTimeout: time.Second}
}

func startElector(t *testing.T, st Store, h Handler) (*LeaseElector, context.CancelFunc, chan error) {
	t.Helper()
	e, err := NewElector(ElectorConfig{Store: st, Lease: LeaseController, Holder: "pod/0123456789abcdef", Timings: fastTimings()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, h) }()
	return e, cancel, done
}

func waitTerm(t *testing.T, ch chan Term) Term {
	t.Helper()
	select {
	case tm := <-ch:
		return tm
	case <-time.After(5 * time.Second):
		t.Fatal("no term started")
	}
	return Term{}
}

func waitEnd(t *testing.T, ch chan Fence, within time.Duration) Fence {
	t.Helper()
	select {
	case f := <-ch:
		return f
	case <-time.After(within):
		t.Fatalf("the term did not end within %s", within)
	}
	return Fence{}
}

// TestElectorGracefulStop: a take starts Lead with the start-up flag of the
// first take; at the stop, Lead returns before the lease is released
// (Spec 3.4.1, Spec 3.4.2 graceful stop).
func TestElectorGracefulStop(t *testing.T) {
	st := &fakeStore{}
	h := newRecorder()
	e, cancel, done := startElector(t, st, h)
	term := waitTerm(t, h.started)
	if !term.Startup || term.Fence.Epoch != 1 {
		t.Fatalf("first term %+v, want start-up and epoch 1", term)
	}
	if f, ok := e.Current(); !ok || f != term.Fence {
		t.Fatalf("Current = %+v, %v", f, ok)
	}
	if !e.ValidFor(CreateMargin / 100) {
		t.Error("ValidFor a small margin is false during a term")
	}
	if e.ValidFor(time.Hour) {
		t.Error("ValidFor a margin longer than the TTL is true")
	}
	time.Sleep(200 * time.Millisecond) // several renewals
	cancel()
	waitEnd(t, h.ended, time.Second)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.renews < 2 {
		t.Errorf("renewals %d, want several", st.renews)
	}
	if len(st.releases) != 1 || st.releases[0] != term.Fence {
		t.Errorf("releases %+v, want the fence of the term", st.releases)
	}
	if _, ok := e.Current(); ok {
		t.Error("Current after the stop is true")
	}
}

// TestElectorLostLease: a renewal without a row ends the term at once,
// without waiting for the step-down; a new take later is not a start-up
// take (Spec 3.4.2, Spec 3.4.6).
func TestElectorLostLease(t *testing.T) {
	st := &fakeStore{}
	h := newRecorder()
	_, cancel, done := startElector(t, st, h)
	defer func() { cancel(); <-done }()
	waitTerm(t, h.started)
	st.mu.Lock()
	st.renewLost = true
	st.mu.Unlock()
	start := time.Now()
	waitEnd(t, h.ended, time.Second)
	if d := time.Since(start); d >= fastTimings().StepDown() {
		t.Errorf("term ended after %s; a lost lease must end it before the step-down %s", d, fastTimings().StepDown())
	}
	st.mu.Lock()
	st.renewLost = false
	released := len(st.releases)
	st.mu.Unlock()
	if released != 0 {
		t.Error("a lost lease was released")
	}
	second := waitTerm(t, h.started)
	if second.Startup || second.Fence.Epoch != 2 {
		t.Errorf("second term %+v, want no start-up and epoch 2", second)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.overlap {
		t.Error("two terms ran at the same time")
	}
}

// TestElectorStepDown: renewals that do not answer end the term at the
// local step-down time, TTL minus one renewal interval after the send time
// of the last renewal that passed (Spec 3.4.1, Spec 3.4.2).
func TestElectorStepDown(t *testing.T) {
	st := &fakeStore{}
	h := newRecorder()
	e, cancel, done := startElector(t, st, h)
	defer func() { cancel(); <-done }()
	waitTerm(t, h.started)
	st.mu.Lock()
	st.renewErr = errors.New("database unavailable")
	st.mu.Unlock()
	start := time.Now()
	waitEnd(t, h.ended, 2*time.Second)
	d := time.Since(start)
	tm := fastTimings()
	if d > tm.StepDown()+100*time.Millisecond {
		t.Errorf("step-down after %s, want at most %s", d, tm.StepDown())
	}
	if _, ok := e.Current(); ok {
		t.Error("Current after the step-down is true")
	}
	if e.ValidFor(0) {
		t.Error("ValidFor after the step-down is true")
	}
}

// TestElectorFirstRenewalAfterSlowTake: the renewals are counted from the
// send time of the take, not from the end of a slow take. The first renewal
// is sent one renewal interval after the take was sent, so it gets the full
// interval before the step-down, and a term survives renewals that take
// almost one interval (Spec 3.4.1, Spec 3.4.2, Spec 3.4.3).
func TestElectorFirstRenewalAfterSlowTake(t *testing.T) {
	tm := Timings{TTL: 600 * time.Millisecond, RenewEvery: 200 * time.Millisecond, TakeEvery: 200 * time.Millisecond, LockTimeout: time.Second}
	// The take waits behind the locks of the old leader for most of its
	// timeout; each renewal takes most of one interval.
	st := &fakeStore{takeDelay: 170 * time.Millisecond, renewDelay: 150 * time.Millisecond}
	h := newRecorder()
	e, err := NewElector(ElectorConfig{Store: st, Lease: LeaseController, Holder: "pod/0123456789abcdef", Timings: tm})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, h) }()
	defer func() { cancel(); <-done }()
	term := waitTerm(t, h.started)
	select {
	case f := <-h.ended:
		t.Fatalf("term %+v ended; a slow take and slow renewals must not end it", f)
	case <-time.After(1500 * time.Millisecond): // several renewals
	}
	if f, ok := e.Current(); !ok || f != term.Fence {
		t.Fatalf("Current = %+v, %v; want the term", f, ok)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.takeSent) != 1 || len(st.renewSent) < 3 {
		t.Fatalf("takes %d, renewals %d; want 1 take and several renewals", len(st.takeSent), len(st.renewSent))
	}
	const tolerance = 40 * time.Millisecond
	if d := st.renewSent[0].Sub(st.takeSent[0]); d > tm.RenewEvery+tolerance {
		t.Errorf("first renewal sent %s after the take, want at most %s", d, tm.RenewEvery)
	}
	for i := 1; i < len(st.renewSent); i++ {
		if d := st.renewSent[i].Sub(st.renewSent[i-1]); d > tm.RenewEvery+tolerance {
			t.Errorf("renewal %d sent %s after the one before, want at most %s", i, d, tm.RenewEvery)
		}
	}
}

// TestNewElectorChecks: the configuration checks.
func TestNewElectorChecks(t *testing.T) {
	good := ElectorConfig{Store: &fakeStore{}, Lease: LeaseController, Holder: "pod/0123456789abcdef", Timings: DefaultTimings()}
	if _, err := NewElector(good); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*ElectorConfig){
		"no store":    func(c *ElectorConfig) { c.Store = nil },
		"bad lease":   func(c *ElectorConfig) { c.Lease = "x" },
		"bad holder":  func(c *ElectorConfig) { c.Holder = "x" },
		"bad timings": func(c *ElectorConfig) { c.Timings.RenewEvery = c.Timings.TTL },
	} {
		c := good
		mod(&c)
		if _, err := NewElector(c); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	e, _ := NewElector(good)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := newRecorder()
	e.running.Store(true)
	if err := e.Run(ctx, h); !errors.Is(err, ErrElectorRunning) {
		t.Errorf("second Run = %v", err)
	}
}

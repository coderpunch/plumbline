package kvadmin

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/valkey-io/valkey-go"
)

// stubValkey is a connected valkey.Client for the connect tests; only Close
// runs.
type stubValkey struct {
	valkey.Client
	closed atomic.Bool
}

func (s *stubValkey) Close() { s.closed.Store(true) }

// slowConnect is a connect seam that blocks until release and counts its
// calls.
type slowConnect struct {
	calls   atomic.Int64
	release chan struct{}
	result  func() (valkey.Client, error)
}

func (s *slowConnect) connect(valkey.ClientOption) (valkey.Client, error) {
	s.calls.Add(1)
	<-s.release
	return s.result()
}

// Spec 5.1.5 step 4 and Spec 6.9 (fail open: a depot-kv that does not answer
// must not hold job starts): while one connect is in progress, concurrent
// callers do not queue for N connects; each call ends at its own deadline,
// and only one connect runs.
func TestConnBoundedByCallerContext(t *testing.T) {
	s := &slowConnect{release: make(chan struct{}), result: func() (valkey.Client, error) {
		return nil, errors.New("dial timeout")
	}}
	c := New(Options{Address: "depot-kv.plumbline.svc:6379"})
	c.newClient = s.connect

	const n = 6
	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			_, err := c.Info(ctx)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("%d concurrent calls took %v; each must end at its own deadline", n, d)
	}
	for err := range errs {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error %v, want the deadline of the call", err)
		}
	}
	if got := s.calls.Load(); got != 1 {
		t.Errorf("%d connects, want one shared connect", got)
	}

	// A call whose context is already done returns at once.
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Users(done); !errors.Is(err, context.Canceled) {
		t.Errorf("done context: %v", err)
	}

	// The connect fails: the next call connects again.
	close(s.release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		busy := c.dial != nil
		c.mu.Unlock()
		if !busy || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := c.Info(context.Background()); err == nil {
		t.Error("a failed connect gave no error")
	}
	if got := s.calls.Load(); got != 2 {
		t.Errorf("%d connects after a failed one, want 2", got)
	}
}

// The waiters of one connect share its client; Close during a connect
// closes the client that the connect makes.
func TestConnSharedAndClose(t *testing.T) {
	stub := &stubValkey{}
	s := &slowConnect{release: make(chan struct{}), result: func() (valkey.Client, error) { return stub, nil }}
	c := New(Options{Address: "depot-kv.plumbline.svc:6379"})
	c.newClient = s.connect

	var wg sync.WaitGroup
	got := make(chan valkey.Client, 3)
	for range 3 {
		wg.Go(func() {
			cl, err := c.conn(context.Background())
			if err != nil {
				t.Error(err)
			}
			got <- cl
		})
	}
	for s.calls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	close(s.release)
	wg.Wait()
	close(got)
	for cl := range got {
		if cl != stub {
			t.Errorf("client %v, want the shared client", cl)
		}
	}
	if s.calls.Load() != 1 {
		t.Errorf("%d connects", s.calls.Load())
	}

	// Close while a connect is in progress.
	stub2 := &stubValkey{}
	s2 := &slowConnect{release: make(chan struct{}), result: func() (valkey.Client, error) { return stub2, nil }}
	c.Close()
	if !stub.closed.Load() {
		t.Error("Close did not close the client")
	}
	c.newClient = s2.connect
	errc := make(chan error, 1)
	go func() {
		_, err := c.conn(context.Background())
		errc <- err
	}()
	for s2.calls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	c.Close()
	close(s2.release)
	if err := <-errc; err == nil {
		t.Error("a connect that Close overtook gave a client")
	}
	if !stub2.closed.Load() {
		t.Error("the client of a connect that Close overtook is not closed")
	}
}

package lifecycle

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
)

// Values of the labels of plumbline_token_operations_total (Spec 10.4.5).
const (
	opMint        = "mint"
	opRevoke      = "revoke"
	resultOK      = "ok"
	resultExpired = "expired"
	resultError   = "error"
)

// revokeCallTimeout bounds the first try of a revoke, which does not end
// with the caller's context.
//
// Design choice: 10 s. A revoke is one small DELETE call; a try that does
// not answer in 10 s goes on in the background (a timeout is a network
// error, Spec 5.5.3).
const revokeCallTimeout = 10 * time.Second

// revokeTokens revokes the job token and the preset token of the job (Spec
// 5.5.3, Spec 5.5.8): at the container end, on cancel, after maxPending, on
// node loss, before every retry and before every release. Each token is
// revoked once. The first try runs now, before the delete of the Pod and the
// Secret; a retry runs in the background and the job does not wait for it.
func (c *Controller) revokeTokens(ctx context.Context, js *jobState) {
	repo := platform.Repository{FullName: js.job.Repository, Organization: orgOf(js.job.Repository)}
	for _, t := range js.takeTokens() {
		c.revoke(ctx, repo, js.job.ID, t)
	}
}

// revoke makes one try and, on a network error or a 5xx answer, goes on in
// the background with a back-off from 5 s to 60 s until expires_at (Spec
// 5.5.3). The adapter counts 204 and 401 as done (nil). Each failed try
// counts plumbline_token_operations_total{op="revoke",result="error"}
// (alert PlumblineTokenRevokeFailed); a token that expires first counts
// result="expired". The process stop ends the retries (StopRevokes). The
// log never holds the token.
func (c *Controller) revoke(ctx context.Context, repo platform.Repository, jobID string, t platform.JobToken) {
	if t.Value == "" {
		return
	}
	// The first try does not end with the caller's context: at the term end
	// (a rollout, a step-down) that context is cancelled, and a cancelled
	// try would neither revoke the token nor be a GitHub failure (Spec 5.5.3:
	// result="error" counts the failed revokes). On the start path, no
	// Secret holds the token yet, so no later adoption can revoke it.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeCallTimeout)
	defer cancel()
	err := c.o.Issuer.RevokeJobToken(rctx, repo, jobID, t)
	if err == nil {
		c.o.Metrics.TokenOperations.WithLabelValues(opRevoke, resultOK).Inc()
		return
	}
	c.o.Metrics.TokenOperations.WithLabelValues(opRevoke, resultError).Inc()
	if !retryable(err) {
		c.o.Log.Error("lifecycle: token revoke failed", "job_id", jobID, "error", err.Error())
		return
	}
	c.o.Log.Warn("lifecycle: token revoke failed; it goes on in the background", "job_id", jobID, "error", err.Error())
	expires := t.ExpiresAt
	if expires.IsZero() {
		expires = time.Now().Add(time.Hour) // a token lives at most one hour (Spec 5.5.1)
	}
	// Design choice: the background revoke outlives the term (a new leader
	// cannot revoke a token whose Secret is gone); it ends at expires_at or
	// at the process stop (StopRevokes). Its tries still count in
	// plumbline_token_operations_total, which the replica exports also
	// without the lease (Spec 10.4.5, D-13).
	bg, stop, ok := c.revokes.start(expires)
	if !ok {
		c.abandonRevoke(jobID, expires)
		return
	}
	go func() {
		defer c.revokes.wg.Done()
		defer stop()
		c.revokeBackoff(bg, repo, jobID, t, expires)
	}()
}

func (c *Controller) revokeBackoff(ctx context.Context, repo platform.Repository, jobID string, t platform.JobToken, expires time.Time) {
	wait := c.t.RevokeFirstBackoff
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			c.revokeEnded(ctx, jobID, expires)
			return
		case <-c.revokes.last:
		case <-timer.C:
		}
		timer.Stop()
		last := c.revokes.stopping()
		err := c.o.Issuer.RevokeJobToken(ctx, repo, jobID, t)
		if err == nil {
			c.o.Metrics.TokenOperations.WithLabelValues(opRevoke, resultOK).Inc()
			return
		}
		if ctx.Err() != nil {
			c.revokeEnded(ctx, jobID, expires)
			return
		}
		c.o.Metrics.TokenOperations.WithLabelValues(opRevoke, resultError).Inc()
		if !retryable(err) {
			c.o.Log.Error("lifecycle: token revoke failed", "job_id", jobID, "error", err.Error())
			return
		}
		if last {
			c.abandonRevoke(jobID, expires)
			return
		}
		wait = min(wait*2, c.t.RevokeMaxBackoff)
	}
}

// revokeEnded handles a background revoke whose context ended: at
// expires_at the token is invalid anyway (result="expired"); at the end of
// the grace of StopRevokes the revoke is abandoned.
func (c *Controller) revokeEnded(ctx context.Context, jobID string, expires time.Time) {
	if errors.Is(context.Cause(ctx), errRevokesStopped) {
		c.abandonRevoke(jobID, expires)
		return
	}
	c.o.Metrics.TokenOperations.WithLabelValues(opRevoke, resultExpired).Inc()
	c.o.Log.Warn("lifecycle: token expired before its revoke passed", "job_id", jobID)
}

// abandonRevoke logs a revoke that the process stop ends before it passed
// (Spec 10.10.7). The token stays valid until expires_at: its Pod and its
// Secret are gone, so no later leader can adopt the job and revoke it.
//
// Design choice: no value of the label result of
// plumbline_token_operations_total (a fixed set, Spec 10.4.5); the failed
// tries already count result="error", and this line at Error level names
// the job and the expiry. It never holds the token.
func (c *Controller) abandonRevoke(jobID string, expires time.Time) {
	c.o.Log.Error("lifecycle: token revoke abandoned at process stop; the token stays valid until expires_at",
		"job_id", jobID, "expires_at", expires.UTC().Format(time.RFC3339))
}

// errRevokesStopped is the cause that ends the revokes in back-off at the
// end of the grace of StopRevokes.
var errRevokesStopped = errors.New("lifecycle: the process stops")

// revokeSet tracks the revokes in back-off of the process (Spec 5.5.3).
type revokeSet struct {
	mu      sync.Mutex
	wg      sync.WaitGroup
	stopped bool
	// last is closed by StopRevokes: each revoke in back-off makes its last
	// try at once.
	last chan struct{}
	// base is the parent context of each revoke in back-off; cancel ends it
	// with errRevokesStopped.
	base   context.Context
	cancel context.CancelCauseFunc
}

func newRevokeSet() *revokeSet {
	base, cancel := context.WithCancelCause(context.Background())
	return &revokeSet{last: make(chan struct{}), base: base, cancel: cancel}
}

// start adds a revoke in back-off whose context ends at expires. It
// reports false after StopRevokes: the process stops, so no retry starts.
func (s *revokeSet) start(expires time.Time) (context.Context, context.CancelFunc, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil, nil, false
	}
	s.wg.Add(1)
	ctx, cancel := context.WithDeadline(s.base, expires)
	return ctx, cancel, true
}

// stopping reports whether StopRevokes has started.
func (s *revokeSet) stopping() bool {
	select {
	case <-s.last:
		return true
	default:
		return false
	}
}

// StopRevokes ends the revokes in back-off at the process stop (Spec 5.5.3,
// Spec 10.10.7). The role wiring calls it after the leader work ended. Each
// revoke in back-off makes one last try at once; when ctx ends, the tries
// that still run are cancelled. StopRevokes returns when no revoke goroutine
// runs. Each revoke that did not pass is logged at Error level with job_id
// and expires_at (abandonRevoke). A first try that fails after StopRevokes
// starts no retry.
func (c *Controller) StopRevokes(ctx context.Context) {
	s := c.revokes
	s.mu.Lock()
	if !s.stopped {
		s.stopped = true
		close(s.last)
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		s.cancel(errRevokesStopped)
		<-done
	}
}

// retryable reports whether a revoke error is a network error or a 5xx
// answer (Spec 5.5.3). The GitHub adapter gives an *APIError with Retryable;
// an error without an answer is a network error.
func retryable(err error) bool {
	var r interface{ Retryable() bool }
	if errors.As(err, &r) {
		return r.Retryable()
	}
	return !errors.Is(err, context.Canceled)
}

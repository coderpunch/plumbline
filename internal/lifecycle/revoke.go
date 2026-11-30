package lifecycle

import (
	"context"
	"errors"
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
// result="expired". The log never holds the token.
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
	// cannot revoke a token whose Secret is gone); it ends at expires_at.
	bg, cancel := context.WithDeadline(context.WithoutCancel(ctx), expires)
	go func() {
		defer cancel()
		c.revokeBackoff(bg, repo, jobID, t)
	}()
}

func (c *Controller) revokeBackoff(ctx context.Context, repo platform.Repository, jobID string, t platform.JobToken) {
	wait := c.t.RevokeFirstBackoff
	for {
		if !sleep(ctx, wait) {
			c.o.Metrics.TokenOperations.WithLabelValues(opRevoke, resultExpired).Inc()
			c.o.Log.Warn("lifecycle: token expired before its revoke passed", "job_id", jobID)
			return
		}
		err := c.o.Issuer.RevokeJobToken(ctx, repo, jobID, t)
		if err == nil {
			c.o.Metrics.TokenOperations.WithLabelValues(opRevoke, resultOK).Inc()
			return
		}
		if ctx.Err() != nil {
			c.o.Metrics.TokenOperations.WithLabelValues(opRevoke, resultExpired).Inc()
			return
		}
		c.o.Metrics.TokenOperations.WithLabelValues(opRevoke, resultError).Inc()
		if !retryable(err) {
			c.o.Log.Error("lifecycle: token revoke failed", "job_id", jobID, "error", err.Error())
			return
		}
		wait = min(wait*2, c.t.RevokeMaxBackoff)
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

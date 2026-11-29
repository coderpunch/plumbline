package dispatch

import (
	"context"

	"github.com/coderpunch/plumbline/internal/queue"
)

// StartResult is the result of the run steps of Spec 5.1.5 for one claimed
// entry, as the dispatcher needs it for its gates and its counter
// plumbline_dispatch_total (Spec 4.9.2, Spec 4.9.6, Spec 10.4.5).
type StartResult int

const (
	StartOK            StartResult = iota // the job is starting
	StartReleasedQuota                    // released for the quota (gate quota closes)
	StartReleasedAPI                      // released, the API server did not answer (counts for the gate kube-api)
	StartFailed                           // the job ended (for example an admission denial); no gate effect
)

// Starter runs the steps of Spec 5.1.5 after the claim: mint, job token,
// Valkey user, Secret, Pod. The lifecycle controller implements it; the
// dispatcher creates no Pod. Start does the release of Spec 3.3.14 itself
// for the two release results.
type Starter interface {
	Start(ctx context.Context, f queue.Fence, job *queue.Claimed, pool string) (StartResult, error)
}

// String returns the name of r for logs.
func (r StartResult) String() string {
	switch r {
	case StartOK:
		return "ok"
	case StartReleasedQuota:
		return "released-quota"
	case StartReleasedAPI:
		return "released-api"
	case StartFailed:
		return "failed"
	}
	return "unknown"
}

// dispatchResult is the result label of plumbline_dispatch_total for r
// (Spec 10.4.5): pod-created, released or create-failed.
func (r StartResult) dispatchResult() string {
	switch r {
	case StartOK:
		return resultPodCreated
	case StartReleasedQuota, StartReleasedAPI:
		return resultReleased
	}
	return resultCreateFailed
}

// Values of the label result of plumbline_dispatch_total (Spec 10.4.5).
const (
	resultClaimed      = "claimed"
	resultPodCreated   = "pod-created"
	resultReleased     = "released"
	resultCreateFailed = "create-failed"
)

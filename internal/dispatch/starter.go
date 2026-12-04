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
	StartFailed                           // the create was refused (an admission denial or an object that is not valid); the job ended; no gate effect
	StartEnded                            // the job ended before a create (a mint failure, a cancel); no gate effect, no dispatch count
)

// Starter runs the steps of Spec 5.1.5 after the claim: mint, job token,
// Valkey user, Secret, Pod. The lifecycle controller implements it; the
// dispatcher creates no Pod. Start does the release of Spec 3.3.14 itself
// for the two release results. Its context ends StartGrace after the end
// of the term (Spec 3.4.2), so Start must check the lease itself before
// each create (Spec 5.10.5).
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
	case StartEnded:
		return "ended"
	}
	return "unknown"
}

// dispatchResult is the result label of plumbline_dispatch_total for r
// (Spec 10.4.5): pod-created, released or create-failed. StartEnded has no
// label: Spec 10.4.5 counts create-failed only for "an admission denial or
// an object that is not valid", the cause of PlumblineJobPodCreateDenied.
func (r StartResult) dispatchResult() (string, bool) {
	switch r {
	case StartOK:
		return resultPodCreated, true
	case StartReleasedQuota, StartReleasedAPI:
		return resultReleased, true
	case StartEnded:
		return "", false
	}
	return resultCreateFailed, true
}

// Values of the label result of plumbline_dispatch_total (Spec 10.4.5).
const (
	resultClaimed      = "claimed"
	resultPodCreated   = "pod-created"
	resultReleased     = "released"
	resultCreateFailed = "create-failed"
)

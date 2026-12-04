package tasks

import (
	"context"

	"github.com/coderpunch/plumbline/internal/queue"
)

// PurgeActor is the requested_by value of a purge without a requestedBy in
// its payload. (Design choice.)
const PurgeActor = "system:purge"

// PurgeHandler runs the purge task in plumbline-api (Spec 4.7.6, EE-049,
// U-17): it moves the pending entries of removed, disabled or suspended
// repositories into job_history with outcome purged. It never stops an
// active job.
type PurgeHandler struct {
	Queue queue.Queue
	// Done is called with the number of moved entries, for the audit row
	// jobs.purge of Spec 8.3 (optional).
	Done func(ctx context.Context, actor string, deleted int)
}

// Handle implements Handler.
func (h PurgeHandler) Handle(ctx context.Context, r Run) error {
	var p PurgePayload
	if err := Decode(r.Task.Payload, &p); err != nil {
		return Permanent(err)
	}
	actor := p.RequestedBy
	if actor == "" {
		actor = PurgeActor
	}
	n, err := h.Queue.PurgePending(ctx, actor)
	if err != nil {
		return err
	}
	if h.Done != nil {
		h.Done(ctx, actor, n)
	}
	return nil
}

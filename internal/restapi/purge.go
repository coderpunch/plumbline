package restapi

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/tasks"
)

// The purge operation of M3 (Spec 7.3.2, Spec 4.7.6).

// MessagePurgeEnqueued is the answer of purgeFailedJobs (OA:L131-L135).
const MessagePurgeEnqueued = "purge failed jobs task successfully enqueued"

// purgeFailedJobs is POST /system/v1/jobs/purge (EE-115, Spec 7.3.2): one
// task purge with executor api; a waiting task purge absorbs the request
// through its dedup key. Both cases answer 200 with the OA message. The
// task writes the audit row jobs.purge with the result ok and deleted in
// its purge transaction (tasks.AuditPurgeDone); the API writes only the
// rows denied (ServeHTTP) and failed (fail) at the call (Spec 8.3).
func (h *Handler) purgeFailedJobs(c *call) error {
	ctx := c.ctx()
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		_, _, err := h.tasks.Add(ctx, tx, tasks.Purge(c.p.Subject))
		return err
	})
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, MessageResponse{Message: MessagePurgeEnqueued})
	return nil
}

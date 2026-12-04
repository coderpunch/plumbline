package ingest

import (
	"time"

	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// TaskDelay is the not_before delay of the ingest task after an upload:
// 5 s (initial, Spec 7.5 "Ingest task").
const TaskDelay = 5 * time.Second

// Payload is the payload of the task ingest (Spec 4.10.2).
//
// Design choice: Spec 4.10.2 gives no payload. It names only the job: the
// dedup key ingest:<job ID> merges the uploads of all attempts of the job,
// so the task ingests each attempt that has uploads (Run).
type Payload struct {
	JobID string `json:"jobId"`
}

// Task is the ingest task that each upload of the job API inserts (Spec
// 7.5): executor api, type external, dedup key ingest:<job ID>, not_before
// now() + TaskDelay. A later upload finds the pending task and adds none.
func Task(jobID string, orgID int64, fullName string) queue.NewTask {
	n := tasks.Ingest(jobID, &orgID, []string{fullName}, Payload{JobID: jobID})
	n.Delay = TaskDelay
	return n
}

package queue

import "time"

// SetFinalizeBackoff shortens the finalize back-off for tests.
func (q *PG) SetFinalizeBackoff(d time.Duration) { q.finalizeBackoff = d }

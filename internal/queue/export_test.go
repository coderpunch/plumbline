package queue

import "time"

// SetFinalizeBackoff shortens the finalize back-off for tests.
func (q *PG) SetFinalizeBackoff(d time.Duration) { q.finalizeBackoff = d }

// SetListenTimings sets the reopen interval and the first back-off of the
// LISTEN connections that start from now on, and returns the restore.
func SetListenTimings(recycle, backoff time.Duration) (restore func()) {
	listeners.mu.Lock()
	defer listeners.mu.Unlock()
	r, b := listeners.recycle, listeners.backoff
	listeners.recycle, listeners.backoff = recycle, backoff
	return func() {
		listeners.mu.Lock()
		defer listeners.mu.Unlock()
		listeners.recycle, listeners.backoff = r, b
	}
}

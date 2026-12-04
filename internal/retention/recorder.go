package retention

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/model"
)

// Values of the label task of
// plumbline_retention_last_success_timestamp_seconds (Spec 10.4.4, Spec
// 10.4.5): the actions of the cleanup tasks, and inbox-cleanup for the
// hourly delete of the inbox worker, which has no task row.
const (
	TaskRetention     = string(model.TaskRetention)     // controller
	TaskLogExpire     = string(model.TaskLogExpire)     // plumbline-api
	TaskSessionExpire = string(model.TaskSessionExpire) // plumbline-api
	TaskInboxCleanup  = "inbox-cleanup"                 // plumbline-api
)

// Recorder counts the results of the cleanups in the retention metrics of
// Spec 10.4.4 and Spec 10.4.5 (D-14).
type Recorder struct {
	Deleted     *prometheus.CounterVec // plumbline_retention_deleted_total: target
	LastSuccess *prometheus.GaugeVec   // plumbline_retention_last_success_timestamp_seconds: task
	Now         func() time.Time       // nil means time.Now
}

// Done counts the deleted rows or log objects of each target of one run of
// task, also of a run that failed after some deletes: the deleted rows are
// gone. It sets the last-success time of task only when err is nil.
func (r Recorder) Done(task string, deleted map[string]int64, err error) {
	for target, n := range deleted {
		r.Deleted.WithLabelValues(target).Add(float64(n))
	}
	if err != nil {
		return
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	r.LastSuccess.WithLabelValues(task).Set(float64(now().Unix()))
}

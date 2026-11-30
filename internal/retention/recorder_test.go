package retention_test

import (
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/retention"
)

// TestRecorder (Spec 10.4.4, Spec 10.4.5, D-14): a cleanup run counts its
// deleted rows or log objects by target in plumbline_retention_deleted_total,
// also when the run fails after some deletes, and sets
// plumbline_retention_last_success_timestamp_seconds of its task only when it
// ends without errors.
func TestRecorder(t *testing.T) {
	deleted := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "plumbline_retention_deleted_total"}, []string{"target"})
	last := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "plumbline_retention_last_success_timestamp_seconds"}, []string{"task"})
	now := time.Unix(1_800_000_000, 0)
	r := retention.Recorder{Deleted: deleted, LastSuccess: last, Now: func() time.Time { return now }}

	r.Done(retention.TaskSessionExpire, map[string]int64{retention.TargetUISession: 3, retention.TargetAPIKey: 2}, nil)
	r.Done(retention.TaskLogExpire, map[string]int64{retention.TargetLog: 5}, errors.New("2 artifact objects not deleted"))
	r.Done(retention.TaskInboxCleanup, map[string]int64{retention.TargetWebhookInbox: 0}, nil)

	for target, want := range map[string]float64{
		retention.TargetUISession: 3, retention.TargetAPIKey: 2, retention.TargetLog: 5, retention.TargetWebhookInbox: 0,
	} {
		if got := value(t, deleted.WithLabelValues(target)); got != want {
			t.Errorf("deleted{target=%q} = %v, want %v", target, got, want)
		}
	}
	for task, want := range map[string]float64{
		retention.TaskSessionExpire: float64(now.Unix()), retention.TaskInboxCleanup: float64(now.Unix()),
	} {
		if got := value(t, last.WithLabelValues(task)); got != want {
			t.Errorf("last success{task=%q} = %v, want %v", task, got, want)
		}
	}
	// The failed log-expire run has no last-success series.
	ch := make(chan prometheus.Metric, 10)
	last.Collect(ch)
	close(ch)
	if n := len(ch); n != 2 {
		t.Errorf("%d last-success series, want 2 (no series for the failed %s)", n, retention.TaskLogExpire)
	}
}

// TestRetentionTasks (Spec 10.4.4, Spec 10.4.5, D-14): the task label values
// are the actions of the cleanup tasks (Spec 4.10), and inbox-cleanup for
// the hourly delete of the inbox worker, which has no task row.
func TestRetentionTasks(t *testing.T) {
	for got, want := range map[string]string{
		retention.TaskRetention: "retention", retention.TaskLogExpire: "log-expire",
		retention.TaskSessionExpire: "session-expire", retention.TaskInboxCleanup: "inbox-cleanup",
	} {
		if got != want {
			t.Errorf("task %q, want %q", got, want)
		}
	}
}

// value reads the value of one counter or gauge series.
func value(t *testing.T, m prometheus.Metric) float64 {
	t.Helper()
	var d dto.Metric
	if err := m.Write(&d); err != nil {
		t.Fatal(err)
	}
	if d.Counter != nil {
		return d.Counter.GetValue()
	}
	return d.Gauge.GetValue()
}

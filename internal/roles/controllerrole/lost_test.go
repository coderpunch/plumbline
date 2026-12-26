package controllerrole

import (
	"maps"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/retention"
)

// TestLostEvents: Spec 3.6.2 (event_outbox, job_log_chunk.raw_pending) and
// Spec 10.4.5 (plumbline_events_dropped_total of the controller; M5 Q-40,
// C-16): the retention counts the deleted entries of the sinks that take
// typed events in the configuration of the controller, and the deleted
// chunks with raw_pending only while the raw stream is on. An entry of a
// sink or a stream that the configuration no longer has is an item that a
// writer of the old configuration wrote after the start of each
// plumbline-api replica, so the bounded cleanup of Spec 7.9 "Configuration
// changes" did not reach it; it is not a loss (M5 review m5s3
// events-cleanup-rollout).
func TestLostEvents(t *testing.T) {
	res := retention.Result{LostTyped: map[string]int64{"log": 1, "http": 2, "kafka": 3}, LostRaw: 4}
	for _, c := range []struct {
		name string
		ev   config.Events
		want map[[2]string]int64
	}{
		{"sinks [http]", config.Events{Sinks: []string{"http"}, Typed: true},
			map[[2]string]int64{{"typed", "http"}: 2}},
		{"sinks [kafka] with the raw stream", config.Events{Sinks: []string{"kafka"}, Typed: true, RawStream: true},
			map[[2]string]int64{{"typed", "kafka"}: 3, {"raw", "kafka"}: 4}},
		{"sinks [kafka], raw stream only", config.Events{Sinks: []string{"kafka"}, RawStream: true},
			map[[2]string]int64{{"raw", "kafka"}: 4}},
		{"sinks [log http kafka], raw stream off", config.Events{Sinks: []string{"log", "http", "kafka"}, Typed: true},
			map[[2]string]int64{{"typed", "log"}: 1, {"typed", "http"}: 2, {"typed", "kafka"}: 3}},
		{"sinks [] (rawStream true has no sink)", config.Events{Sinks: []string{}, Typed: true, RawStream: true},
			map[[2]string]int64{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := lostEvents(c.ev, res); !maps.Equal(got, c.want) {
				t.Errorf("lost events %v, want %v", got, c.want)
			}
		})
	}
}

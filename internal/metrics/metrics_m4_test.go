package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// TestM4ZeroInit checks the zero-init rules of Spec 10.4.1 for the series
// that milestone M4 produces (M4 plan Section 2.10): the UI session
// authentications, the session gauge and the enqueues of the Web UI exist
// with 0 from the start of plumbline-api.
func TestM4ZeroInit(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	if _, err := NewCommon(reg, Info{Role: "api"}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAPI(reg, APISets{}); err != nil {
		t.Fatal(err)
	}
	checkZero(t, gather(t, reg), []zeroCase{
		{"plumbline_auth_requests_total", map[string]string{"scheme": "ui-session"}, len(authResults), 0},
		{"plumbline_jobs_enqueued_total", map[string]string{"reason": "web-ui"}, len(enqueueResults), 0},
		{"plumbline_ui_sessions", nil, 1, 0},
	})
}

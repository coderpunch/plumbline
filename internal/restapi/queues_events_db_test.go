package restapi

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// queueEventSinks takes typed events with the sinks log and http.
var queueEventSinks = config.Events{Sinks: []string{"log", "http"}, Typed: true}

// queueEvent is one queue.changed row in short form.
type queueEvent struct {
	key, org, repository, queue, action, target string
}

func queueEvents(t *testing.T, e *env) []queueEvent {
	t.Helper()
	var out []queueEvent
	for _, x := range queuetest.Events(t, e.Admin) {
		if x.Type != events.TypeQueueChanged {
			t.Fatalf("event type %s, want queue.changed", x.Type)
		}
		if x.JobID != "" || !slices.Equal(x.Sinks, []string{"log", "http"}) {
			t.Fatalf("event %+v: a queue event has no jobId, pending_sinks are the typed sinks", x)
		}
		target, ok := x.Data["target"]
		if !ok {
			t.Fatalf("event %+v: data has no member target (Spec 7.9 field rules: null)", x)
		}
		ts, _ := target.(string)
		out = append(out, queueEvent{x.Key, x.Org, x.Repository, x.Data["queue"].(string), x.Data["action"].(string), ts})
	}
	return out
}

// TestQueueChangedEvents: Spec 7.3.3, Spec 7.9 (Design choice: M5 Q-42):
// each worker queue operation that changes a row writes one queue.changed
// event in its transaction. A call that changes no row, or that is refused,
// writes no event; its audit row stays. event_key is the target for
// assigned and cleared (with org and repository), else the queue name
// (without org and repository, target null).
func TestQueueChangedEvents(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/a")
	o := testOptions(e.API, testConfig("strict"))
	o.Outbox = events.NewOutbox(queueEventSinks)
	h := New(o)
	steps := []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/system/v1/queues", `{"name":"large","description":"Large"}`, http.StatusCreated},
		{"POST", "/system/v1/queues", `{"name":"large"}`, http.StatusConflict},                // refused: no event
		{"PATCH", "/system/v1/queues/large", `{"description":"Large"}`, http.StatusNoContent}, // no change: no event
		{"PATCH", "/system/v1/queues/large", `{"description":"Big lock files"}`, http.StatusNoContent},
		{"PATCH", "/system/v1/orgs/CoderPunch/queue", `{"queue":"large"}`, http.StatusNoContent},
		{"PATCH", "/system/v1/orgs/coderpunch/queue", `{"queue":"large"}`, http.StatusNoContent}, // no change
		{"PATCH", "/system/v1/repos/coderpunch/a/queue", `{"queue":"main"}`, http.StatusNoContent},
		{"DELETE", "/system/v1/repos/coderpunch/a/queue", "", http.StatusNoContent},
		{"DELETE", "/system/v1/repos/coderpunch/a/queue", "", http.StatusNoContent}, // no assignment: no event
		{"DELETE", "/system/v1/orgs/coderpunch/queue", "", http.StatusNoContent},
		{"PATCH", "/system/v1/queues/large", `{"locked":false}`, http.StatusNoContent},
		{"DELETE", "/system/v1/queues/large", "", http.StatusNoContent},
		{"DELETE", "/system/v1/queues/large", "", http.StatusNotFound}, // refused: no event
	}
	for _, s := range steps {
		if w := do(h, s.method, s.path, s.body, authBearer); w.Code != s.status {
			t.Fatalf("%s %s: %d %s, want %d", s.method, s.path, w.Code, w.Body.String(), s.status)
		}
	}
	want := []queueEvent{
		{"large", "", "", "large", "created", ""},
		{"large", "", "", "large", "updated", ""},
		{"coderpunch", "coderpunch", "", "large", "assigned", "coderpunch"},
		{"coderpunch/a", "coderpunch", "coderpunch/a", "main", "assigned", "coderpunch/a"},
		{"coderpunch/a", "coderpunch", "coderpunch/a", "main", "cleared", "coderpunch/a"},
		{"coderpunch", "coderpunch", "", "large", "cleared", "coderpunch"},
		{"large", "", "", "large", "updated", ""},
		{"large", "", "", "large", "deleted", ""},
	}
	if got := queueEvents(t, e); !slices.Equal(got, want) {
		t.Fatalf("events\n got %+v\nwant %+v", got, want)
	}
	// The calls that changed nothing still wrote their audit rows.
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log WHERE result = 'ok' AND (action LIKE 'queue.%' OR action LIKE 'assignment.%')`); n != 11 {
		t.Errorf("%d audit rows of successful calls, want 11", n)
	}
}

// TestQueueChangedEventsFromUI: Spec 7.9, Spec 8.6 (M5 critic addition
// C-13): the Queues screen of the Web UI calls the same service function as
// the REST operation, so a change from the UI writes the same event.
func TestQueueChangedEventsFromUI(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/a")
	o := testOptions(e.API, testConfig("strict"))
	o.Outbox = events.NewOutbox(queueEventSinks)
	s := NewHandler(o).Service()
	ctx := context.Background()
	p := uiUser(auth.ActorKindOIDC, true)
	if _, err := s.CreateQueue(ctx, p, QueueInput{Name: "ui-q", Description: "UI"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AssignRepo(ctx, p, "coderpunch/a", "ui-q"); err != nil {
		t.Fatal(err)
	}
	if err := s.AssignRepo(ctx, p, "coderpunch/a", "ui-q"); err != nil { // no change
		t.Fatal(err)
	}
	if err := s.ClearRepo(ctx, p, "coderpunch/a"); err != nil {
		t.Fatal(err)
	}
	want := []queueEvent{
		{"ui-q", "", "", "ui-q", "created", ""},
		{"coderpunch/a", "coderpunch", "coderpunch/a", "ui-q", "assigned", "coderpunch/a"},
		{"coderpunch/a", "coderpunch", "coderpunch/a", "ui-q", "cleared", "coderpunch/a"},
	}
	if got := queueEvents(t, e); !slices.Equal(got, want) {
		t.Fatalf("events\n got %+v\nwant %+v", got, want)
	}
}

// TestQueueOperationsWithoutTypedSink: Spec 7.9: without a sink that takes
// typed events the operations write no event row.
func TestQueueOperationsWithoutTypedSink(t *testing.T) {
	e := newEnv(t)
	o := testOptions(e.API, testConfig("strict"))
	o.Outbox = events.NewOutbox(config.Events{Typed: true})
	h := New(o)
	if w := do(h, "POST", "/system/v1/queues", `{"name":"large"}`, authBearer); w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.event_outbox`); n != 0 {
		t.Errorf("%d event rows, want 0", n)
	}
}

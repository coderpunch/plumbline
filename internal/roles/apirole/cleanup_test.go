package apirole

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
	"github.com/coderpunch/plumbline/internal/retention"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// TestCleanupMetrics (Spec 10.4.4, D-14): the api role counts the rows and
// log objects of its cleanups in plumbline_retention_deleted_total by target
// (log-expire: log; session-expire: ui_session, api_key; the inbox cleanup:
// webhook_inbox). The series of each target exists with 0 from the start of
// the role. plumbline_retention_last_success_timestamp_seconds gets the end of
// each cleanup without errors by task; a failed run sets no time.
func TestCleanupMetrics(t *testing.T) {
	e := queuetest.New(t)
	pool := e.Pool(dbtest.RoleAPI)
	reg := prometheus.NewPedanticRegistry()
	am, err := metrics.NewAPI(reg, apiSets(config.Events{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range retention.APITargets {
		if got, ok := series(t, reg, "plumbline_retention_deleted_total", "target", target); !ok || got != 0 {
			t.Fatalf("deleted{target=%q} = %v, %v at the start; want 0 (Spec 10.4.1)", target, got, ok)
		}
	}

	e.Exec(`INSERT INTO plumbline.ui_session (id_hash, subject, mode, csrf_hash, expires_at)
VALUES (sha256('a'::bytea), 's', 'oidc', '\x00', now() - interval '1 minute'),
       (sha256('b'::bytea), 's', 'oidc', '\x00', now() - interval '1 minute')`)
	repo := e.Repo(e.Org("default", "acme"), "acme/a")
	for _, loc := range []string{"s3://b/1", "s3://b/2", "s3://b/fails"} {
		e.Exec(`INSERT INTO plumbline.job_artifact (job_id, attempt, repo_id, kind, store, location, encoding, state,
        created_at, expires_at, stored_at, sha256)
VALUES (gen_random_uuid(), 1, $1, 'debug-log', 's3', $2, 'zstd', 'stored', now() - interval '31 days',
        now() - interval '1 day', now(), '\x00'::bytea)`, repo, loc)
	}
	del := func(_ context.Context, _ string, _ int64, location string) error {
		if location == "s3://b/fails" {
			return errors.New("s3 unavailable")
		}
		return nil
	}
	now := time.Unix(1_800_000_000, 0)
	rec := recorder(am, func() time.Time { return now })
	h := cleanupHandlers(pool, del, rec)

	if err := h[model.TaskSessionExpire].Handle(context.Background(), tasks.Run{}); err != nil {
		t.Fatalf("session-expire: %v", err)
	}
	if err := h[model.TaskLogExpire].Handle(context.Background(), tasks.Run{}); err == nil {
		t.Fatal("log-expire: no error for the failed object delete")
	}
	inboxDone(rec)(1200, nil)

	for target, want := range map[string]float64{
		retention.TargetUISession: 2, retention.TargetAPIKey: 0, retention.TargetLog: 2, retention.TargetWebhookInbox: 1200,
	} {
		if got, _ := series(t, reg, "plumbline_retention_deleted_total", "target", target); got != want {
			t.Errorf("deleted{target=%q} = %v, want %v", target, got, want)
		}
	}
	for task, want := range map[string]bool{
		retention.TaskSessionExpire: true, retention.TaskInboxCleanup: true, retention.TaskLogExpire: false,
	} {
		got, ok := series(t, reg, "plumbline_retention_last_success_timestamp_seconds", "task", task)
		if ok != want || (ok && got != float64(now.Unix())) {
			t.Errorf("last success{task=%q} = %v (exists %v), want exists %v with %d", task, got, ok, want, now.Unix())
		}
	}
}

// series returns the value of the series of name whose label has value.
func series(t *testing.T, g prometheus.Gatherer, name, label, value string) (float64, bool) {
	t.Helper()
	mfs, err := g.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == label && lp.GetValue() == value {
					return metricValue(m), true
				}
			}
		}
	}
	return 0, false
}

func metricValue(m *dto.Metric) float64 {
	if m.GetCounter() != nil {
		return m.GetCounter().GetValue()
	}
	return m.GetGauge().GetValue()
}

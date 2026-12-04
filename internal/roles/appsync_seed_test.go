package roles_test

import (
	"context"
	"math"
	"regexp"
	"strconv"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/roles"
)

var lastSyncRE = regexp.MustCompile(`(?m)^plumbline_app_sync_last_success_timestamp_seconds(?:\{[^}]*\})? (\S+)$`)

// TestAppSyncLastSuccessAfterTake: Spec 10.4.5
// plumbline_app_sync_last_success_timestamp_seconds ("End of the last App
// Sync without errors") and Spec 10.5.1 PlumblineAppSyncStale. A new leader
// after a rolling update runs no start-up sync (Spec 10.1.1 rule 8); it
// reads the end of the last App Sync from the database at the take, so the
// gauge is not 0.
func TestAppSyncLastSuccessAfterTake(t *testing.T) {
	u := dbtest.New(t)
	admin := dbtest.Conn(t, u)
	f := newFixture(t, "")
	deps := func() roles.Deps {
		return roles.Deps{
			Config: f.load(t, config.RoleController), OpenPool: openAs(u, dbtest.RoleController, t),
			MigrateConnString: dbtest.URLAs(t, u, dbtest.RoleMigrate), Kube: fake.NewClientset(), Images: alwaysRefused{},
		}
	}
	value := func(r *running) float64 {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			_, body, _ := get(t, r.url("metrics", "/metrics"))
			if m := lastSyncRE.FindStringSubmatch(body); m != nil {
				if v, _ := strconv.ParseFloat(m[1], 64); v > 0 {
					return v
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("no App Sync success in the metrics of the leader")
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	rows := func() int {
		var n int
		if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM plumbline.task_history
 WHERE action = 'app-sync' AND result = 'success'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// The first leader runs the start-up App Sync (Spec 4.2.7 step D).
	first := start(t, config.RoleController, deps(), "metrics")
	waitBody(t, first.url("metrics", "/readyz"), 200, "ready")
	v1 := value(first)
	first.stop()
	if err := <-first.done; err != nil {
		t.Fatalf("the first controller stopped with %v", err)
	}
	first.done <- nil // for the cleanup of start
	if n := rows(); n != 1 {
		t.Fatalf("%d app-sync success rows after the start-up sync, want 1", n)
	}

	// The second leader takes the lease within one TTL of the release: no
	// start-up sync, the gauge shows the earlier success.
	second := start(t, config.RoleController, deps(), "metrics")
	waitBody(t, second.url("metrics", "/readyz"), 200, "ready")
	var end time.Time
	if err := admin.QueryRow(context.Background(), `SELECT max(completed_at) FROM plumbline.task_history
 WHERE action = 'app-sync' AND result = 'success'`).Scan(&end); err != nil {
		t.Fatal(err)
	}
	if v2 := value(second); v2 != float64(end.Unix()) || math.Abs(v2-v1) > 2 {
		t.Errorf("the new leader exports %v, want the earlier success %v (first leader %v)", v2, end.Unix(), v1)
	}
	if n := rows(); n != 1 {
		t.Errorf("%d app-sync rows: the second take ran a start-up sync", n)
	}
}
